//go:build testhooks

package apitest

import (
	"net/http"
	"testing"
	"time"
)

type SpecSourceRead struct {
	Project   string `json:"project"`
	Repo      string `json:"repo"`
	Branch    string `json:"branch"`
	Enabled   bool   `json:"enabled"`
	CreatedBy struct {
		ID string `json:"id"`
	} `json:"created_by"`
	CreatedAt time.Time `json:"created_at"`
}

func ListSpecSources(t *testing.T, handler http.Handler, project string) []SpecSourceRead {
	t.Helper()
	response := DispatchRequest(t, handler, http.MethodGet, "/api/v1/projects/"+project+"/spec-sources", nil, "alice")
	if response.Code != http.StatusOK {
		t.Fatalf("list the spec sources of %s: status=%d body=%s", project, response.Code, response.Body.String())
	}
	return DecodeBody[[]SpecSourceRead](t, response)
}

func SpecSourceStrings(sources []SpecSourceRead) []string {
	names := []string{}
	for _, source := range sources {
		names = append(names, source.Repo+"@"+source.Branch)
	}
	return names
}

func SpecSourceFake(repos ...string) *FakeGitHubApp {
	fake := &FakeGitHubApp{Installations: map[string]string{}, Repos: map[string]*FakeArchitectureRepo{}}
	for _, repo := range repos {
		fake.Installations[repo] = "read"
		fake.Repos[repo] = &FakeArchitectureRepo{Commit: ShaOne}
	}
	return fake
}
