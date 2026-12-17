package storage

import (
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"testing"

	"github.com/syprawiki/syprawiki/internal/auth"
)

func TestSafeDocumentPath(t *testing.T) {
	valid, err := SafeDocumentPath("projects/payments/architecture.md")
	if err != nil || valid == "" {
		t.Fatalf("SafeDocumentPath() = %q, %v", valid, err)
	}
	for _, value := range []string{"../secret.md", ".syprawiki/comments/a.json", "", "/absolute.md"} {
		if _, err := SafeDocumentPath(value); err == nil {
			t.Errorf("SafeDocumentPath(%q) succeeded", value)
		}
	}
}

func TestMetadataPathMirrorsDocumentPath(t *testing.T) {
	path, err := MetadataPath("annotations", "projects/payments/architecture.md")
	if err != nil {
		t.Fatal(err)
	}
	want := ".syprawiki/annotations/projects/payments/architecture.md.json"
	if got := filepathToSlash(path); got != want {
		t.Fatalf("MetadataPath() = %q, want %q", got, want)
	}
}

func filepathToSlash(value string) string {
	for index := range value {
		if value[index] == '\\' {
			value = value[:index] + "/" + value[index+1:]
		}
	}
	return value
}

func TestDocumentHistoryAndDiff(t *testing.T) {
	repositoryPath := t.TempDir()
	gitTest(t, repositoryPath, "init")
	gitTest(t, repositoryPath, "config", "user.name", "Test")
	gitTest(t, repositoryPath, "config", "user.email", "test@example.local")
	if err := os.WriteFile(filepath.Join(repositoryPath, "guide.md"), []byte("first\n"), 0o600); err != nil {
		t.Fatal(err)
	}
	gitTest(t, repositoryPath, "add", "guide.md")
	gitTest(t, repositoryPath, "commit", "-m", "Create guide")
	first := strings.TrimSpace(gitTest(t, repositoryPath, "rev-parse", "HEAD"))
	if err := os.WriteFile(filepath.Join(repositoryPath, "guide.md"), []byte("second\n"), 0o600); err != nil {
		t.Fatal(err)
	}
	gitTest(t, repositoryPath, "add", "guide.md")
	gitTest(t, repositoryPath, "commit", "-m", "Update guide")

	repository := Repository{Root: repositoryPath}
	history, err := repository.DocumentHistory("guide.md")
	if err != nil {
		t.Fatal(err)
	}
	if len(history) != 2 || history[0].Subject != "Update guide" {
		t.Fatalf("unexpected history: %#v", history)
	}
	historical, err := repository.ReadDocumentRevision("guide.md", first)
	if err != nil || string(historical) != "first\n" {
		t.Fatalf("ReadDocumentRevision() = %q, %v", historical, err)
	}
	diff, err := repository.DocumentDiff("guide.md", "")
	if err != nil || !strings.Contains(diff, "+second") || !strings.Contains(diff, "-first") {
		t.Fatalf("DocumentDiff() = %q, %v", diff, err)
	}
}

func TestImportAndCommitCreatesAndUpdatesDocument(t *testing.T) {
	repositoryPath := t.TempDir()
	gitTest(t, repositoryPath, "init")
	repository := Repository{Root: repositoryPath}
	actor := auth.Claims{Subject: "owner", Username: "owner"}

	if _, err := repository.ImportAndCommit("projects/payments/guide.md", []byte("# First\n"), actor); err != nil {
		t.Fatal(err)
	}
	if _, err := repository.ImportAndCommit("projects/payments/guide.md", []byte("# Updated\n"), actor); err != nil {
		t.Fatal(err)
	}
	raw, err := os.ReadFile(filepath.Join(repositoryPath, "projects", "payments", "guide.md"))
	if err != nil || string(raw) != "# Updated\n" {
		t.Fatalf("document = %q, %v", raw, err)
	}
	history, err := repository.DocumentHistory("projects/payments/guide.md")
	if err != nil || len(history) != 2 {
		t.Fatalf("history = %#v, %v", history, err)
	}
}

func TestEnsureReadyClonesAndPushesConfiguredRemote(t *testing.T) {
	remotePath := filepath.Join(t.TempDir(), "organization-docs.git")
	gitTest(t, filepath.Dir(remotePath), "init", "--bare", remotePath)

	seedPath := filepath.Join(t.TempDir(), "seed")
	gitTest(t, filepath.Dir(seedPath), "clone", remotePath, seedPath)
	if err := os.WriteFile(filepath.Join(seedPath, "guide.md"), []byte("# Guide\n"), 0o600); err != nil {
		t.Fatal(err)
	}
	gitTest(t, seedPath, "add", "guide.md")
	gitTest(t, seedPath, "-c", "user.name=Test", "-c", "user.email=test@example.local", "commit", "-m", "Create guide")
	gitTest(t, seedPath, "push", "origin", "HEAD:main")
	gitTest(t, filepath.Dir(remotePath), "--git-dir", remotePath, "symbolic-ref", "HEAD", "refs/heads/main")

	clonePath := filepath.Join(t.TempDir(), "storage")
	repository := Repository{Root: clonePath, RemoteURL: remotePath}
	if err := repository.EnsureReady(); err != nil {
		t.Fatal(err)
	}
	documents, err := repository.ListDocuments()
	if err != nil || len(documents) != 1 || documents[0] != "guide.md" {
		t.Fatalf("ListDocuments() = %#v, %v", documents, err)
	}
	if _, err := repository.ImportAndCommit("projects/payments/guide.md", []byte("# Payments\n"), auth.Claims{Subject: "owner", Username: "owner"}); err != nil {
		t.Fatal(err)
	}

	verificationPath := filepath.Join(t.TempDir(), "verification")
	gitTest(t, filepath.Dir(verificationPath), "clone", remotePath, verificationPath)
	content, err := os.ReadFile(filepath.Join(verificationPath, "projects", "payments", "guide.md"))
	if err != nil || strings.TrimSpace(string(content)) != "# Payments" {
		t.Fatalf("remote content = %q, %v", content, err)
	}
}

func TestRenameDocumentMovesCollaborationMetadata(t *testing.T) {
	repositoryPath := t.TempDir()
	gitTest(t, repositoryPath, "init")
	gitTest(t, repositoryPath, "config", "user.name", "Test")
	gitTest(t, repositoryPath, "config", "user.email", "test@example.local")
	writeTestFile(t, repositoryPath, "docs/old.md", "Old document\n")
	writeTestFile(t, repositoryPath, ".syprawiki/annotations/docs/old.md.json", `{"documentPath":"docs/old.md","annotations":[{"target":{"path":"docs/old.md"}}]}`)
	writeTestFile(t, repositoryPath, ".syprawiki/comments/docs/old.md.json", `{"documentPath":"docs/old.md","comments":[{"target":{"path":"docs/old.md"}}]}`)
	gitTest(t, repositoryPath, "add", ".")
	gitTest(t, repositoryPath, "commit", "-m", "Add document")

	repository := Repository{Root: repositoryPath}
	_, err := repository.RenameDocument("docs/old.md", "projects/payments/old.md", []byte("Renamed and updated\n"), auth.Claims{Subject: "owner", Username: "owner"})
	if err != nil {
		t.Fatal(err)
	}
	if _, err := os.Stat(filepath.Join(repositoryPath, "docs", "old.md")); !os.IsNotExist(err) {
		t.Fatalf("old document still exists: %v", err)
	}
	for _, path := range []string{
		".syprawiki/annotations/projects/payments/old.md.json",
		".syprawiki/comments/projects/payments/old.md.json",
	} {
		raw, err := os.ReadFile(filepath.Join(repositoryPath, filepath.FromSlash(path)))
		if err != nil {
			t.Fatalf("read %s: %v", path, err)
		}
		if strings.HasSuffix(path, ".json") && !strings.Contains(string(raw), "projects/payments/old.md") {
			t.Fatalf("metadata path was not rewritten: %s", raw)
		}
	}
	document, err := os.ReadFile(filepath.Join(repositoryPath, "projects", "payments", "old.md"))
	if err != nil || string(document) != "Renamed and updated\n" {
		t.Fatalf("renamed document = %q, %v", document, err)
	}
}

func TestCreateProject(t *testing.T) {
	repositoryPath := t.TempDir()
	gitTest(t, repositoryPath, "init")
	gitTest(t, repositoryPath, "config", "user.name", "Test")
	gitTest(t, repositoryPath, "config", "user.email", "test@example.local")
	repository := Repository{Root: repositoryPath}
	if _, err := repository.CreateProject("projects/payments", auth.Claims{Subject: "owner", Username: "owner"}); err != nil {
		t.Fatal(err)
	}
	raw, err := os.ReadFile(filepath.Join(repositoryPath, "projects", "payments", "README.md"))
	if err != nil || string(raw) != "# payments\n" {
		t.Fatalf("project README = %q, %v", raw, err)
	}
}

func writeTestFile(t *testing.T, root, path, content string) {
	t.Helper()
	absolutePath := filepath.Join(root, filepath.FromSlash(path))
	if err := os.MkdirAll(filepath.Dir(absolutePath), 0o750); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(absolutePath, []byte(content), 0o600); err != nil {
		t.Fatal(err)
	}
}

func gitTest(t *testing.T, directory string, args ...string) string {
	t.Helper()
	command := exec.Command("git", append([]string{"-C", directory}, args...)...)
	output, err := command.CombinedOutput()
	if err != nil {
		t.Fatalf("git %v: %v\n%s", args, err, output)
	}
	return string(output)
}
