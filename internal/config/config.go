package config

import (
	"crypto/rand"
	"encoding/hex"
	"encoding/json"
	"fmt"
	"os"
	"path/filepath"
	"strings"
	"time"
)

type PAMConfig struct {
	Service string `json:"service"`
}

type Automation struct {
	OnMention        bool   `json:"onMention"`
	Endpoint         string `json:"endpoint"`
	WebhookSecretEnv string `json:"webhookSecretEnv"`
}

type Agent struct {
	Kind       string     `json:"kind"`
	Email      string     `json:"email"`
	PAMUser    string     `json:"pamUser"`
	Subject    string     `json:"subject"`
	Username   string     `json:"username"`
	Role       string     `json:"role"`
	Scopes     []string   `json:"scopes"`
	Automation Automation `json:"automation"`
}

type AgentRegistry struct {
	PAM    PAMConfig `json:"pam"`
	Agents []Agent   `json:"agents"`
}

type Config struct {
	ApplicationRoot     string
	StorageRepo         string
	StorageRepoURL      string
	StorageSyncInterval time.Duration
	Registry            AgentRegistry
	PAMCommand          string
	DevelopmentAuth     bool
	DevelopmentUser     string
	DevelopmentPass     string
	TokenSecret         []byte
	TokenTTL            time.Duration
	Port                string
}

func Load(applicationRoot string) (Config, error) {
	if err := loadDotEnv(filepath.Join(applicationRoot, ".env")); err != nil {
		return Config{}, err
	}
	registryPath := os.Getenv("SYPRAWIKI_AGENT_CONFIG")
	if registryPath == "" {
		registryPath = filepath.Join(applicationRoot, "config", "agents.json")
	} else if !filepath.IsAbs(registryPath) {
		registryPath = filepath.Join(applicationRoot, registryPath)
	}

	raw, err := os.ReadFile(registryPath)
	if err != nil {
		return Config{}, fmt.Errorf("read agent registry: %w", err)
	}
	var registry AgentRegistry
	if err := json.Unmarshal(raw, &registry); err != nil {
		return Config{}, fmt.Errorf("parse agent registry: %w", err)
	}
	if registry.PAM.Service == "" {
		registry.PAM.Service = "syprawiki"
	}
	if err := validateRegistry(registry); err != nil {
		return Config{}, err
	}

	storageRepo := os.Getenv("STORAGE_REPO_PATH")
	if storageRepo == "" {
		storageRepo = filepath.Join(applicationRoot, "..", "syprawiki-storage")
	}
	if !filepath.IsAbs(storageRepo) {
		storageRepo = filepath.Join(applicationRoot, storageRepo)
	}

	secret := []byte(os.Getenv("SYPRAWIKI_TOKEN_SECRET"))
	if len(secret) == 0 {
		secret = make([]byte, 32)
		if _, err := rand.Read(secret); err != nil {
			return Config{}, fmt.Errorf("create development token secret: %w", err)
		}
	}

	developmentAuth := os.Getenv("SYPRAWIKI_DEVELOPMENT_AUTH") == "true"
	syncInterval := time.Minute
	if configured := os.Getenv("STORAGE_REPO_SYNC_INTERVAL"); configured != "" {
		var err error
		syncInterval, err = time.ParseDuration(configured)
		if err != nil || syncInterval < 0 {
			return Config{}, fmt.Errorf("parse STORAGE_REPO_SYNC_INTERVAL: %q", configured)
		}
	}
	ttl := 15 * time.Minute
	if configured := os.Getenv("SYPRAWIKI_TOKEN_TTL"); configured != "" {
		var err error
		ttl, err = time.ParseDuration(configured)
		if err != nil {
			return Config{}, fmt.Errorf("parse SYPRAWIKI_TOKEN_TTL: %w", err)
		}
	} else if developmentAuth {
		ttl = 365 * 24 * time.Hour
	}

	return Config{
		ApplicationRoot:     applicationRoot,
		StorageRepo:         filepath.Clean(storageRepo),
		StorageRepoURL:      strings.TrimSpace(os.Getenv("STORAGE_REPO_URL")),
		StorageSyncInterval: syncInterval,
		Registry:            registry,
		PAMCommand:          os.Getenv("PAM_AUTH_COMMAND"),
		DevelopmentAuth:     developmentAuth,
		DevelopmentUser:     valueOr("SYPRAWIKI_DEVELOPMENT_EMAIL", "test@sypra.local"),
		DevelopmentPass:     valueOr("SYPRAWIKI_DEVELOPMENT_PASSWORD", "password"),
		TokenSecret:         secret,
		TokenTTL:            ttl,
		Port:                valueOr("PORT", "3000"),
	}, nil
}

func FindAgentByEmail(registry AgentRegistry, email string) (Agent, bool) {
	for _, agent := range registry.Agents {
		if agent.Email == email {
			return agent, true
		}
	}
	return Agent{}, false
}

func FindAgentByUsername(registry AgentRegistry, username string) (Agent, bool) {
	for _, agent := range registry.Agents {
		if agent.Username == username {
			return agent, true
		}
	}
	return Agent{}, false
}

func validateRegistry(registry AgentRegistry) error {
	emails, users, subjects := map[string]bool{}, map[string]bool{}, map[string]bool{}
	for index := range registry.Agents {
		agent := &registry.Agents[index]
		for field, value := range map[string]string{"email": agent.Email, "pamUser": agent.PAMUser, "subject": agent.Subject, "username": agent.Username} {
			if value == "" {
				return fmt.Errorf("agent is missing %s", field)
			}
		}
		if emails[agent.Email] || users[agent.Username] || subjects[agent.Subject] {
			return fmt.Errorf("agent email, username, and subject must each be unique")
		}
		if len(agent.Scopes) == 0 {
			agent.Scopes = []string{"documents.read", "documents.write", "comments.write", "annotations.write"}
		}
		if agent.Kind == "" {
			agent.Kind = "agent"
		}
		if agent.Kind != "agent" && agent.Kind != "human" {
			return fmt.Errorf("agent kind must be human or agent")
		}
		if agent.Role == "" {
			agent.Role = "collaborator"
		}
		emails[agent.Email], users[agent.Username], subjects[agent.Subject] = true, true, true
	}
	return nil
}

func valueOr(name, fallback string) string {
	if value := os.Getenv(name); value != "" {
		return value
	}
	return fallback
}

// loadDotEnv provides local self-hosted configuration without a dependency.
// Explicit process environment values always take precedence over .env values.
func loadDotEnv(path string) error {
	raw, err := os.ReadFile(path)
	if os.IsNotExist(err) {
		return nil
	}
	if err != nil {
		return fmt.Errorf("read .env: %w", err)
	}
	for lineNumber, line := range strings.Split(string(raw), "\n") {
		line = strings.TrimSpace(line)
		if line == "" || strings.HasPrefix(line, "#") {
			continue
		}
		key, value, found := strings.Cut(line, "=")
		if !found || strings.TrimSpace(key) == "" {
			return fmt.Errorf("parse .env line %d", lineNumber+1)
		}
		key, value = strings.TrimSpace(key), strings.Trim(strings.TrimSpace(value), `"`)
		if _, alreadySet := os.LookupEnv(key); !alreadySet {
			if err := os.Setenv(key, value); err != nil {
				return fmt.Errorf("set .env value %s: %w", key, err)
			}
		}
	}
	return nil
}

// NewEventID produces a random, opaque ID suitable for idempotent webhook events.
func NewEventID() string {
	bytes := make([]byte, 16)
	_, _ = rand.Read(bytes)
	return hex.EncodeToString(bytes)
}
