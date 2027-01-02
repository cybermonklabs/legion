package main

import (
	"encoding/json"
	"net/http"
	"strings"
	"testing"
)

func (p *dispatchProcess) uploadBase(t *testing.T, ownerPath, name string) map[string]string {
	t.Helper()
	var listed []struct {
		ID       string  `json:"id"`
		Name     string  `json:"name"`
		Slug     string  `json:"slug"`
		IssueKey *string `json:"issue_key"`
	}
	if answer := p.call(t, http.MethodGet, ownerPath, "", http.StatusOK); json.Unmarshal(answer, &listed) != nil {
		t.Fatalf("decode the listing %s: %s", ownerPath, answer)
	}
	ofTheProject := strings.Contains(ownerPath, "/projects/")
	for _, artifact := range listed {
		if ofTheProject == (artifact.IssueKey != nil) {
			continue
		}
		if artifact.Name == name || artifact.Slug == name {
			return map[string]string{"document": p.documentToken(t, artifact.ID)}
		}
	}
	return nil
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
