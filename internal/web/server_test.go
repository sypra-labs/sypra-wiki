package web

import (
	"bytes"
	"encoding/json"
	"io"
	"log"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
	"time"

	"github.com/syprawiki/syprawiki/internal/config"
	"github.com/syprawiki/syprawiki/internal/storage"
)

func TestDevelopmentHumanLogin(t *testing.T) {
	cfg := config.Config{
		Registry: config.AgentRegistry{Agents: []config.Agent{{
			Kind: "human", Email: "test@sypra.local", PAMUser: "development-test", Subject: "development:test", Username: "test",
			Scopes: []string{"documents.read"},
		}}},
		DevelopmentAuth: true,
		DevelopmentUser: "test@sypra.local",
		DevelopmentPass: "password",
		TokenSecret:     []byte("test-secret"),
		TokenTTL:        time.Minute,
	}
	server := New(cfg, &storage.Repository{}, log.New(io.Discard, "", 0))
	body := bytes.NewBufferString(`{"email":"test@sypra.local","password":"password"}`)
	request := httptest.NewRequest(http.MethodPost, "/api/auth/login", body)
	response := httptest.NewRecorder()

	server.Handler().ServeHTTP(response, request)

	if response.Code != http.StatusOK {
		t.Fatalf("status = %d, body = %s", response.Code, response.Body.String())
	}
	var result struct {
		Token string `json:"token"`
		Agent struct {
			Kind string `json:"kind"`
		} `json:"agent"`
	}
	if err := json.Unmarshal(response.Body.Bytes(), &result); err != nil {
		t.Fatal(err)
	}
	if result.Token == "" || result.Agent.Kind != "human" {
		t.Fatalf("unexpected login response: %s", response.Body.String())
	}
	sessionRequest := httptest.NewRequest(http.MethodGet, "/api/auth/session", nil)
	sessionRequest.Header.Set("Authorization", "Bearer "+result.Token)
	sessionResponse := httptest.NewRecorder()
	server.Handler().ServeHTTP(sessionResponse, sessionRequest)
	if sessionResponse.Code != http.StatusOK {
		t.Fatalf("session status = %d, body = %s", sessionResponse.Code, sessionResponse.Body.String())
	}
}

func TestRenderMarkdownGFM(t *testing.T) {
	rendered, err := renderMarkdown([]byte("# Title\n\n- [x] Done\n\n| Name | Value |\n| --- | --- |\n| One | Two |\n\n```go\nfmt.Println(\"ok\")\n```\n"))
	if err != nil {
		t.Fatal(err)
	}
	for _, expected := range []string{"<h1>Title</h1>", "type=\"checkbox\"", "<table>", "language-go"} {
		if !strings.Contains(rendered, expected) {
			t.Errorf("rendered Markdown does not contain %q: %s", expected, rendered)
		}
	}
}

func TestDevelopmentLoginRejectsWrongPassword(t *testing.T) {
	cfg := config.Config{
		Registry:        config.AgentRegistry{Agents: []config.Agent{{Kind: "human", Email: "test@sypra.local", Subject: "development:test", Username: "test"}}},
		DevelopmentAuth: true, DevelopmentUser: "test@sypra.local", DevelopmentPass: "password", TokenSecret: []byte("test-secret"), TokenTTL: time.Minute,
	}
	server := New(cfg, &storage.Repository{}, log.New(io.Discard, "", 0))
	request := httptest.NewRequest(http.MethodPost, "/api/auth/login", bytes.NewBufferString(`{"email":"test@sypra.local","password":"wrong"}`))
	response := httptest.NewRecorder()

	server.Handler().ServeHTTP(response, request)

	if response.Code != http.StatusUnauthorized {
		t.Fatalf("status = %d, want %d", response.Code, http.StatusUnauthorized)
	}
}
