package main

import (
	"encoding/base64"
	"encoding/json"
	"os"
	"path/filepath"
	"testing"
	"time"
)

const (
	testPodAccount = "system:serviceaccount:legion:k8s-session"
	testPodUID     = "11111111-2222-3333-4444-555555555555"
	testPodService = "k8s-session"
)

func fakePodToken(t *testing.T, subject, podUID string) string {
	t.Helper()
	claims := map[string]any{
		"iss": "https://kubernetes.example/cluster",
		"aud": []string{"agent-secrets"},
		"sub": subject,
		"exp": time.Now().Add(time.Hour).Unix(),
	}
	if podUID != "" {
		claims["kubernetes.io"] = map[string]any{"pod": map[string]any{"uid": podUID}}
	}
	payload, err := json.Marshal(claims)
	if err != nil {
		t.Fatal(err)
	}
	enc := base64.RawURLEncoding
	return enc.EncodeToString([]byte(`{"alg":"RS256","typ":"JWT"}`)) + "." + enc.EncodeToString(payload) + ".c2ln"
}

func writePodToken(t *testing.T, token string) string {
	t.Helper()
	path := filepath.Join(t.TempDir(), "token")
	if err := os.WriteFile(path, []byte(token+"\n"), 0o600); err != nil {
		t.Fatal(err)
	}
	return path
}
