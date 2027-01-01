package main

import (
	"encoding/json"
	"net/http"
	"net/url"
	"strings"
	"testing"
)

func (p *dispatchProcess) uploadBase(t *testing.T, ownerPath, name string) map[string]string {
	t.Helper()
	artifactID := p.documentNamed(t, ownerPath, name)
	if artifactID == "" {
		return nil
	}
	return map[string]string{"document": p.documentToken(t, artifactID)}
}

func (p *dispatchProcess) documentNamed(t *testing.T, ownerPath, name string) string {
	t.Helper()
	query := url.Values{"slug": {name}}
	if strings.Contains(ownerPath, "/projects/") {
		query.Set("issue", "none")
	}
	path := ownerPath + "?" + query.Encode()
	var listed struct {
		Items []struct {
			ID string `json:"id"`
		} `json:"items"`
	}
	if answer := p.call(t, http.MethodGet, path, "", http.StatusOK); json.Unmarshal(answer, &listed) != nil {
		t.Fatalf("decode the listing %s: %s", path, answer)
	}
	if len(listed.Items) == 0 {
		return ""
	}
	return listed.Items[0].ID
}

func (p *dispatchProcess) documentToken(t *testing.T, artifactID string) string {
	t.Helper()
	answer := p.call(t, http.MethodGet, "/api/v2/artifacts/"+artifactID+"?include=text", "", http.StatusOK)
	var text struct {
		Token string `json:"token"`
	}
	if err := json.Unmarshal(answer, &text); err != nil || text.Token == "" {
		t.Fatalf("read the token of %s: %v: %s", artifactID, err, answer)
	}
	return text.Token
}
