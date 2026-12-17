package auth

import (
	"crypto/hmac"
	"crypto/sha256"
	"encoding/base64"
	"encoding/json"
	"errors"
	"os/exec"
	"strings"
	"time"

	"github.com/syprawiki/syprawiki/internal/config"
)

type Claims struct {
	Subject  string   `json:"sub"`
	Username string   `json:"username"`
	Role     string   `json:"role"`
	Scopes   []string `json:"scopes"`
	IssuedAt int64    `json:"iat"`
	Expires  int64    `json:"exp"`
}

func CreateToken(agent config.Agent, secret []byte, ttl time.Duration) (string, error) {
	now := time.Now()
	header, err := encodeJSON(map[string]string{"alg": "HS256", "typ": "JWT"})
	if err != nil {
		return "", err
	}
	payload, err := encodeJSON(Claims{
		Subject: agent.Subject, Username: agent.Username, Role: agent.Role, Scopes: agent.Scopes,
		IssuedAt: now.Unix(), Expires: now.Add(ttl).Unix(),
	})
	if err != nil {
		return "", err
	}
	signed := header + "." + payload
	return signed + "." + sign(signed, secret), nil
}

func VerifyToken(token string, secret []byte) (Claims, error) {
	parts := strings.Split(token, ".")
	if len(parts) != 3 || !hmac.Equal([]byte(parts[2]), []byte(sign(parts[0]+"."+parts[1], secret))) {
		return Claims{}, errors.New("invalid access token")
	}
	payload, err := base64.RawURLEncoding.DecodeString(parts[1])
	if err != nil {
		return Claims{}, errors.New("invalid access token payload")
	}
	var claims Claims
	if err := json.Unmarshal(payload, &claims); err != nil || claims.Subject == "" || claims.Username == "" || claims.Expires <= time.Now().Unix() {
		return Claims{}, errors.New("expired or malformed access token")
	}
	return claims, nil
}

func HasScope(claims Claims, required string) bool {
	for _, scope := range claims.Scopes {
		if scope == required {
			return true
		}
	}
	return false
}

// AuthenticatePAM invokes a deployment-owned bridge instead of embedding a
// platform-specific PAM implementation. The bridge receives one JSON object on stdin
// and exits successfully only after PAM accepts the supplied account.
func AuthenticatePAM(command, service, user, password string) error {
	if command == "" {
		return errors.New("PAM_AUTH_COMMAND is not configured")
	}
	parts := strings.Fields(command)
	if len(parts) == 0 {
		return errors.New("PAM_AUTH_COMMAND is invalid")
	}
	payload, err := json.Marshal(map[string]string{"service": service, "user": user, "password": password})
	if err != nil {
		return err
	}
	cmd := exec.Command(parts[0], parts[1:]...)
	cmd.Stdin = strings.NewReader(string(payload))
	if output, err := cmd.CombinedOutput(); err != nil {
		if len(output) > 0 {
			return errors.New("PAM authentication failed")
		}
		return errors.New("PAM bridge failed")
	}
	return nil
}

func encodeJSON(value any) (string, error) {
	raw, err := json.Marshal(value)
	return base64.RawURLEncoding.EncodeToString(raw), err
}

func sign(value string, secret []byte) string {
	mac := hmac.New(sha256.New, secret)
	_, _ = mac.Write([]byte(value))
	return base64.RawURLEncoding.EncodeToString(mac.Sum(nil))
}
