package main

import (
	"encoding/json"
	"net/http"
	"net/url"
	"strings"
	"testing"
)

const ownedDocumentsPath = "/api/v2/artifacts?"

// ownedDocuments is where this build lists and takes the documents of owner, an issue or a project. An
// earlier build without the one address of both has them under the owner.
func (p *dispatchProcess) ownedDocuments(t *testing.T, owner, key string) string {
	t.Helper()
	address := ownedDocumentsPath + owner + "=" + key
	if p.earlierBuild && p.send(t, http.MethodGet, address, "", asUser(dispatchTestLogin)).status == http.StatusNotFound {
		return "/api/v1/" + owner + "s/" + key + "/artifacts"
	}
	return address
}

type listedDocument struct {
	ID       string  `json:"id"`
	Name     string  `json:"name"`
	Slug     string  `json:"slug"`
	IssueKey *string `json:"issue_key"`
}

func (p *dispatchProcess) listedDocuments(t *testing.T, ownerPath string) []listedDocument {
	t.Helper()
	var page struct {
		Items []listedDocument `json:"items"`
	}
	into := any(&page)
	if !strings.HasPrefix(ownerPath, ownedDocumentsPath) {
		into = &page.Items
	}
	if answer := p.call(t, http.MethodGet, ownerPath, "", http.StatusOK); json.Unmarshal(answer, into) != nil {
		t.Fatalf("decode the listing %s: %s", ownerPath, answer)
	}
	return page.Items
}

// documentNamed is the id of the document name that ownerPath lists, and empty where it lists none.
func (p *dispatchProcess) documentNamed(t *testing.T, ownerPath, name string) string {
	t.Helper()
	ofTheProject := strings.Contains(ownerPath, "project")
	if strings.HasPrefix(ownerPath, ownedDocumentsPath) {
		ownerPath += "&slug=" + url.QueryEscape(name)
	}
	for _, artifact := range p.listedDocuments(t, ownerPath) {
		if ofTheProject == (artifact.IssueKey != nil) {
			continue
		}
		if artifact.Name == name || artifact.Slug == name {
			return artifact.ID
		}
	}
	return ""
}

func (p *dispatchProcess) uploadBase(t *testing.T, ownerPath, name string) map[string]string {
	t.Helper()
	if id := p.documentNamed(t, ownerPath, name); id != "" {
		return map[string]string{"document": p.documentToken(t, id)}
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
