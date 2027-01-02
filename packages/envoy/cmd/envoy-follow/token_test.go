package main

import (
	"encoding/base64"
	"encoding/json"
	"os"
	"path/filepath"
	"testing"
	"time"
)

const testIssuer = "https://kubernetes.example.com"

func tokenFile(t *testing.T, account string) string {
	t.Helper()
	now := time.Now()
	claims, err := json.Marshal(map[string]any{"iss": testIssuer, "sub": account, "iat": now.Unix(), "exp": now.Add(time.Hour).Unix()})
	if err != nil {
		t.Fatal(err)
	}
	encode := base64.RawURLEncoding.EncodeToString
	file := filepath.Join(t.TempDir(), "token")
	if err := os.WriteFile(file, []byte(encode([]byte(`{"alg":"none"}`))+"."+encode(claims)+".unsigned\n"), 0o600); err != nil {
		t.Fatal(err)
	}
	return file
}
