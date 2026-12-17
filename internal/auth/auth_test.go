package auth

import (
	"testing"
	"time"

	"github.com/syprawiki/syprawiki/internal/config"
)

func TestTokenRoundTrip(t *testing.T) {
	agent := config.Agent{Subject: "pam:test:agent:1", Username: "claude", Role: "collaborator", Scopes: []string{"documents.read"}}
	token, err := CreateToken(agent, []byte("test-secret"), time.Minute)
	if err != nil {
		t.Fatalf("CreateToken() error = %v", err)
	}
	claims, err := VerifyToken(token, []byte("test-secret"))
	if err != nil {
		t.Fatalf("VerifyToken() error = %v", err)
	}
	if claims.Subject != agent.Subject || claims.Username != agent.Username || !HasScope(claims, "documents.read") {
		t.Fatalf("unexpected claims: %#v", claims)
	}
}

func TestTokenRejectsWrongSecret(t *testing.T) {
	token, err := CreateToken(config.Agent{Subject: "pam:test:agent:1", Username: "claude"}, []byte("one"), time.Minute)
	if err != nil {
		t.Fatal(err)
	}
	if _, err := VerifyToken(token, []byte("two")); err == nil {
		t.Fatal("VerifyToken() accepted a token signed by another secret")
	}
}
