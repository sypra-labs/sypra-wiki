package storage

import (
	"encoding/json"
	"errors"
	"fmt"
	"os"
	"os/exec"
	"path/filepath"
	"sort"
	"strings"
	"sync"

	"github.com/syprawiki/syprawiki/internal/auth"
)

var documentExtensions = map[string]bool{
	".md": true, ".markdown": true, ".txt": true, ".adoc": true, ".asciidoc": true,
	".rst": true, ".html": true, ".htm": true, ".pdf": true, ".docx": true,
}

type Repository struct {
	Root      string
	RemoteURL string
	mu        sync.Mutex
}

type Revision struct {
	ID        string `json:"id"`
	Author    string `json:"author"`
	Email     string `json:"email"`
	Timestamp string `json:"timestamp"`
	Subject   string `json:"subject"`
}

func (r Repository) EnsureGitRepository() error {
	output, err := r.git("rev-parse", "--is-inside-work-tree")
	if err != nil || strings.TrimSpace(output) != "true" {
		return errors.New("configured storage repository is not a Git working tree")
	}
	return nil
}

// EnsureReady verifies a local storage repository or clones the configured
// remote into Root. A configured remote is fast-forwarded before serving it.
func (r *Repository) EnsureReady() error {
	r.mu.Lock()
	defer r.mu.Unlock()

	if r.RemoteURL != "" {
		if _, err := os.Stat(r.Root); errors.Is(err, os.ErrNotExist) {
			if err := os.MkdirAll(filepath.Dir(r.Root), 0o750); err != nil {
				return fmt.Errorf("create storage parent directory: %w", err)
			}
			if err := r.clone(); err != nil {
				return err
			}
		} else if err != nil {
			return fmt.Errorf("inspect storage repository: %w", err)
		}
	}
	if err := r.ensureGitRepository(); err != nil {
		return err
	}
	if r.RemoteURL == "" {
		return nil
	}
	remote, err := r.git("remote", "get-url", "origin")
	if err != nil {
		return errors.New("configured storage remote requires an origin remote")
	}
	if strings.TrimSpace(remote) != r.RemoteURL {
		return errors.New("configured storage remote does not match origin")
	}
	return r.pullFastForward()
}

func (r *Repository) ensureGitRepository() error {
	output, err := r.git("rev-parse", "--is-inside-work-tree")
	if err != nil || strings.TrimSpace(output) != "true" {
		return errors.New("configured storage repository is not a Git working tree")
	}
	return nil
}

func (r *Repository) clone() error {
	command := exec.Command("git", "clone", "--", r.RemoteURL, r.Root)
	if output, err := command.CombinedOutput(); err != nil {
		return fmt.Errorf("clone configured storage repository: %s", strings.TrimSpace(string(output)))
	}
	return nil
}

func (r Repository) ListDocuments() ([]string, error) {
	output, err := r.git("ls-files", "-z")
	if err != nil {
		return nil, err
	}
	var documents []string
	for _, file := range strings.Split(output, "\x00") {
		if file == "" || strings.HasPrefix(file, ".syprawiki/") || !IsDocumentPath(file) {
			continue
		}
		documents = append(documents, filepath.ToSlash(file))
	}
	sort.Strings(documents)
	return documents, nil
}

func (r Repository) ReadDocument(relativePath string) ([]byte, error) {
	path, err := SafeDocumentPath(relativePath)
	if err != nil {
		return nil, err
	}
	return os.ReadFile(filepath.Join(r.Root, path))
}

func (r Repository) ReadDocumentRevision(relativePath, revision string) ([]byte, error) {
	path, err := SafeDocumentPath(relativePath)
	if err != nil || !IsDocumentPath(path) {
		return nil, errors.New("unsupported document path")
	}
	if !validRevision(revision) {
		return nil, errors.New("invalid revision")
	}
	output, err := r.git("show", revision+":"+filepath.ToSlash(path))
	if err != nil {
		return nil, err
	}
	return []byte(output), nil
}

func (r Repository) DocumentHistory(documentPath string) ([]Revision, error) {
	path, err := SafeDocumentPath(documentPath)
	if err != nil || !IsDocumentPath(path) {
		return nil, errors.New("unsupported document path")
	}
	return r.historyForPaths(filepath.ToSlash(path))
}

func (r Repository) CollaborationHistory(documentPath string) ([]Revision, error) {
	annotations, err := MetadataPath("annotations", documentPath)
	if err != nil {
		return nil, err
	}
	comments, err := MetadataPath("comments", documentPath)
	if err != nil {
		return nil, err
	}
	return r.historyForPaths(filepath.ToSlash(annotations), filepath.ToSlash(comments))
}

func (r Repository) DocumentDiff(documentPath, revision string) (string, error) {
	path, err := SafeDocumentPath(documentPath)
	if err != nil || !IsDocumentPath(path) {
		return "", errors.New("unsupported document path")
	}
	if revision == "" {
		history, err := r.DocumentHistory(path)
		if err != nil {
			return "", err
		}
		if len(history) == 0 {
			return "", nil
		}
		revision = history[0].ID
	}
	if !validRevision(revision) {
		return "", errors.New("invalid revision")
	}
	return r.git("show", "--format=", "--unified=3", revision, "--", filepath.ToSlash(path))
}

func (r Repository) Revision() (string, error) {
	output, err := r.git("rev-parse", "HEAD")
	return strings.TrimSpace(output), err
}

// PullFastForward synchronizes a configured storage clone after a validated
// remote push notification. It deliberately refuses merge commits.
func (r *Repository) PullFastForward() error {
	r.mu.Lock()
	defer r.mu.Unlock()
	return r.pullFastForward()
}

func (r *Repository) pullFastForward() error {
	_, err := r.git("pull", "--ff-only")
	return err
}

func (r *Repository) syncBeforeWrite() error {
	if r.RemoteURL == "" {
		return nil
	}
	return r.pullFastForward()
}

func (r *Repository) synchronizeCommit() (string, error) {
	if r.RemoteURL != "" {
		branch, err := r.git("symbolic-ref", "--short", "HEAD")
		if err != nil {
			return "", errors.New("push storage repository: current branch is not available")
		}
		if _, err := r.git("push", "origin", "HEAD:"+strings.TrimSpace(branch)); err != nil {
			return "", fmt.Errorf("push storage repository: %w", err)
		}
	}
	return r.Revision()
}

func (r *Repository) ReadJSON(relativePath string, target any) (bool, error) {
	path, err := SafeMetadataPath(relativePath)
	if err != nil {
		return false, err
	}
	raw, err := os.ReadFile(filepath.Join(r.Root, path))
	if errors.Is(err, os.ErrNotExist) {
		return false, nil
	}
	if err != nil {
		return false, err
	}
	return true, jsonUnmarshal(raw, target)
}

func (r *Repository) WriteJSONAndCommit(relativePath string, data []byte, actor auth.Claims, message string) (string, error) {
	r.mu.Lock()
	defer r.mu.Unlock()
	if err := r.syncBeforeWrite(); err != nil {
		return "", err
	}

	path, err := SafeMetadataPath(relativePath)
	if err != nil {
		return "", err
	}
	absolutePath := filepath.Join(r.Root, path)
	if err := os.MkdirAll(filepath.Dir(absolutePath), 0o750); err != nil {
		return "", err
	}
	temporary := absolutePath + ".tmp"
	if err := os.WriteFile(temporary, data, 0o600); err != nil {
		return "", err
	}
	if err := os.Rename(temporary, absolutePath); err != nil {
		return "", err
	}
	if _, err := r.git("add", "--", filepath.ToSlash(path)); err != nil {
		return "", err
	}
	if err := r.commit(filepath.ToSlash(path), actor, message); err != nil {
		return "", err
	}
	return r.synchronizeCommit()
}

func (r *Repository) ImportAndCommit(destination string, content []byte, actor auth.Claims) (string, error) {
	r.mu.Lock()
	defer r.mu.Unlock()
	if err := r.syncBeforeWrite(); err != nil {
		return "", err
	}
	path, err := SafeDocumentPath(destination)
	if err != nil || !IsDocumentPath(path) {
		return "", errors.New("unsupported document path")
	}
	absolutePath := filepath.Join(r.Root, path)
	if err := os.MkdirAll(filepath.Dir(absolutePath), 0o750); err != nil {
		return "", err
	}
	if err := os.WriteFile(absolutePath, content, 0o640); err != nil {
		return "", err
	}
	if _, err := r.git("add", "--", filepath.ToSlash(path)); err != nil {
		return "", err
	}
	if err := r.commit(filepath.ToSlash(path), actor, "Import "+filepath.ToSlash(path)); err != nil {
		return "", err
	}
	return r.synchronizeCommit()
}

func (r *Repository) CreateProject(projectPath string, actor auth.Claims) (string, error) {
	r.mu.Lock()
	defer r.mu.Unlock()
	if err := r.syncBeforeWrite(); err != nil {
		return "", err
	}

	project, err := SafeProjectPath(projectPath)
	if err != nil {
		return "", err
	}
	absoluteProject := filepath.Join(r.Root, project)
	if _, err := os.Stat(absoluteProject); err == nil {
		return "", errors.New("project path already exists")
	} else if !errors.Is(err, os.ErrNotExist) {
		return "", err
	}
	if err := os.MkdirAll(absoluteProject, 0o750); err != nil {
		return "", err
	}
	readme := filepath.Join(project, "README.md")
	if err := os.WriteFile(filepath.Join(r.Root, readme), []byte("# "+filepath.Base(project)+"\n"), 0o640); err != nil {
		return "", err
	}
	if _, err := r.git("add", "--", filepath.ToSlash(readme)); err != nil {
		return "", err
	}
	if err := r.commit(filepath.ToSlash(readme), actor, "Create project "+filepath.ToSlash(project)); err != nil {
		return "", err
	}
	return r.synchronizeCommit()
}

func (r *Repository) RenameDocument(from, to string, content []byte, actor auth.Claims) (string, error) {
	r.mu.Lock()
	defer r.mu.Unlock()
	if err := r.syncBeforeWrite(); err != nil {
		return "", err
	}
	if err := r.ensureCleanWorktree(); err != nil {
		return "", err
	}

	fromPath, err := SafeDocumentPath(from)
	if err != nil || !IsDocumentPath(fromPath) {
		return "", errors.New("unsupported source document path")
	}
	toPath, err := SafeDocumentPath(to)
	if err != nil || !IsDocumentPath(toPath) {
		return "", errors.New("unsupported destination document path")
	}
	if filepath.ToSlash(fromPath) == filepath.ToSlash(toPath) {
		return "", errors.New("source and destination paths are the same")
	}
	if _, err := os.Stat(filepath.Join(r.Root, fromPath)); err != nil {
		return "", errors.New("source document does not exist")
	}
	if _, err := os.Stat(filepath.Join(r.Root, toPath)); err == nil {
		return "", errors.New("destination document already exists")
	} else if !errors.Is(err, os.ErrNotExist) {
		return "", err
	}

	oldAnnotations, _ := MetadataPath("annotations", fromPath)
	newAnnotations, _ := MetadataPath("annotations", toPath)
	oldComments, _ := MetadataPath("comments", fromPath)
	newComments, _ := MetadataPath("comments", toPath)
	for _, destination := range []string{newAnnotations, newComments} {
		if _, err := os.Stat(filepath.Join(r.Root, destination)); err == nil {
			return "", errors.New("destination collaboration metadata already exists")
		} else if !errors.Is(err, os.ErrNotExist) {
			return "", err
		}
	}

	if err := os.MkdirAll(filepath.Dir(filepath.Join(r.Root, toPath)), 0o750); err != nil {
		return "", err
	}
	if _, err := r.git("mv", "--", filepath.ToSlash(fromPath), filepath.ToSlash(toPath)); err != nil {
		return "", err
	}
	if content != nil {
		if err := os.WriteFile(filepath.Join(r.Root, toPath), content, 0o640); err != nil {
			return "", err
		}
	}
	for _, sidecar := range [][2]string{{oldAnnotations, newAnnotations}, {oldComments, newComments}} {
		oldPath, newPath := sidecar[0], sidecar[1]
		raw, err := os.ReadFile(filepath.Join(r.Root, oldPath))
		if errors.Is(err, os.ErrNotExist) {
			continue
		}
		if err != nil {
			return "", err
		}
		updated, err := rewriteSidecarDocumentPath(raw, filepath.ToSlash(toPath))
		if err != nil {
			return "", err
		}
		if err := os.MkdirAll(filepath.Dir(filepath.Join(r.Root, newPath)), 0o750); err != nil {
			return "", err
		}
		if _, err := r.git("mv", "--", filepath.ToSlash(oldPath), filepath.ToSlash(newPath)); err != nil {
			return "", err
		}
		if err := os.WriteFile(filepath.Join(r.Root, newPath), updated, 0o600); err != nil {
			return "", err
		}
	}
	if _, err := r.git("add", "-A"); err != nil {
		return "", err
	}
	if err := r.commitPaths(nil, actor, "Rename "+filepath.ToSlash(fromPath)+" to "+filepath.ToSlash(toPath)); err != nil {
		return "", err
	}
	return r.synchronizeCommit()
}

func (r Repository) git(args ...string) (string, error) {
	cmd := exec.Command("git", append([]string{"-C", r.Root}, args...)...)
	output, err := cmd.CombinedOutput()
	if err != nil {
		return "", fmt.Errorf("git %s: %s", strings.Join(args, " "), strings.TrimSpace(string(output)))
	}
	return string(output), nil
}

func (r Repository) historyForPaths(paths ...string) ([]Revision, error) {
	format := "%H%x1f%an%x1f%ae%x1f%aI%x1f%s%x1e"
	args := []string{"log", "--format=" + format, "--"}
	args = append(args, paths...)
	output, err := r.git(args...)
	if err != nil {
		return nil, err
	}
	revisions := []Revision{}
	for _, record := range strings.Split(output, "\x1e") {
		fields := strings.Split(strings.TrimSpace(record), "\x1f")
		if len(fields) != 5 {
			continue
		}
		revisions = append(revisions, Revision{ID: fields[0], Author: fields[1], Email: fields[2], Timestamp: fields[3], Subject: fields[4]})
	}
	return revisions, nil
}

func validRevision(value string) bool {
	if len(value) < 7 || len(value) > 64 {
		return false
	}
	for _, character := range value {
		if !(character >= '0' && character <= '9' || character >= 'a' && character <= 'f' || character >= 'A' && character <= 'F') {
			return false
		}
	}
	return true
}

func (r Repository) commit(path string, actor auth.Claims, message string) error {
	return r.commitPaths([]string{path}, actor, message)
}

func (r Repository) commitPaths(paths []string, actor auth.Claims, message string) error {
	author := fmt.Sprintf("%s <%s@agents.local>", actor.Username, actor.Username)
	args := []string{
		"-c", "user.name=" + actor.Username,
		"-c", "user.email=" + actor.Username + "@agents.local",
		"commit", "--author", author,
		"-m", message,
		"-m", "SypraWiki-Actor: " + actor.Subject,
		"-m", "SypraWiki-Username: " + actor.Username,
	}
	if len(paths) > 0 {
		args = append(args, "--")
		args = append(args, paths...)
	}
	_, err := r.git(args...)
	return err
}

func (r Repository) ensureCleanWorktree() error {
	status, err := r.git("status", "--porcelain")
	if err != nil {
		return err
	}
	if strings.TrimSpace(status) != "" {
		return errors.New("content repository has uncommitted changes")
	}
	return nil
}

func SafeDocumentPath(value string) (string, error) {
	if value == "" || filepath.IsAbs(value) || strings.HasPrefix(value, "/") || strings.HasPrefix(value, "\\") {
		return "", errors.New("a relative document path is required")
	}
	clean := filepath.Clean(value)
	if clean == "." || clean == ".." || strings.HasPrefix(clean, ".."+string(filepath.Separator)) || strings.HasPrefix(filepath.ToSlash(clean), ".syprawiki/") {
		return "", errors.New("invalid document path")
	}
	return clean, nil
}

func SafeMetadataPath(value string) (string, error) {
	if value == "" || filepath.IsAbs(value) || strings.HasPrefix(value, "/") || strings.HasPrefix(value, "\\") {
		return "", errors.New("a relative metadata path is required")
	}
	clean := filepath.Clean(value)
	if clean == "." || clean == ".." || strings.HasPrefix(clean, ".."+string(filepath.Separator)) {
		return "", errors.New("invalid metadata path")
	}
	normalized := filepath.ToSlash(clean)
	if !strings.HasPrefix(normalized, ".syprawiki/annotations/") && !strings.HasPrefix(normalized, ".syprawiki/comments/") {
		return "", errors.New("metadata must be an annotation or comment sidecar")
	}
	return clean, nil
}

func MetadataPath(kind, documentPath string) (string, error) {
	path, err := SafeDocumentPath(documentPath)
	if err != nil {
		return "", err
	}
	return filepath.Join(".syprawiki", kind, path+".json"), nil
}

func IsDocumentPath(path string) bool {
	return documentExtensions[strings.ToLower(filepath.Ext(path))]
}

func SafeProjectPath(value string) (string, error) {
	path, err := SafeDocumentPath(value)
	if err != nil {
		return "", err
	}
	normalized := filepath.ToSlash(path)
	if !strings.HasPrefix(normalized, "projects/") || normalized == "projects/" {
		return "", errors.New("project path must be beneath projects/")
	}
	return path, nil
}

func rewriteSidecarDocumentPath(raw []byte, documentPath string) ([]byte, error) {
	var sidecar map[string]any
	if err := json.Unmarshal(raw, &sidecar); err != nil {
		return nil, err
	}
	sidecar["documentPath"] = documentPath
	for _, collection := range []string{"annotations", "comments"} {
		items, _ := sidecar[collection].([]any)
		for _, item := range items {
			entry, _ := item.(map[string]any)
			target, _ := entry["target"].(map[string]any)
			if target != nil {
				target["path"] = documentPath
			}
		}
	}
	updated, err := json.MarshalIndent(sidecar, "", "  ")
	if err != nil {
		return nil, err
	}
	return append(updated, '\n'), nil
}

// Kept here to avoid a storage package dependency on the HTTP layer.
func jsonUnmarshal(raw []byte, value any) error {
	return json.Unmarshal(raw, value)
}
