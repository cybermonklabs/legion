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

// standingBase is the precondition of an upload that replaces the document name of issue, and nil where
// the issue holds none.
func (p *dispatchProcess) standingBase(t *testing.T, issue, name string) map[string]string {
	t.Helper()
	path := "/api/v2/artifacts?" + url.Values{"issue": {issue}, "slug": {name}}.Encode()
	var listed struct {
		Items []struct {
			ID string `json:"id"`
		} `json:"items"`
	}
	answer := p.call(t, http.MethodGet, path, "", http.StatusOK)
	if err := json.Unmarshal(answer, &listed); err != nil || len(listed.Items) > 1 {
		t.Fatalf("read the document %s of %s: %v: %s", name, issue, err, answer)
	}
	if len(listed.Items) == 0 {
		return nil
	}
	return map[string]string{"document": p.documentToken(t, listed.Items[0].ID)}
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
