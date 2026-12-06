package api

import (
	"bytes"
	"encoding/json"
	"os"
	"path/filepath"
	"testing"
	"time"
)

type repositoryJoinCapturedAnswer struct {
	Request struct {
		Method string `json:"method"`
		Path   string `json:"path"`
		Body   any    `json:"body,omitempty"`
	} `json:"request"`
	Status int             `json:"status"`
	Code   string          `json:"code"`
	Body   json.RawMessage `json:"body"`
}

func requireRepositoryJoinFixture(t *testing.T, name, method, path string, request any, status int, body []byte) {
	t.Helper()
	var code struct {
		Code string `json:"code"`
	}
	if err := json.Unmarshal(body, &code); err != nil {
		t.Fatal(err)
	}
	answer := repositoryJoinCapturedAnswer{Status: status, Code: code.Code, Body: body}
	answer.Request.Method = method
	answer.Request.Path = path
	answer.Request.Body = request
	captured, err := json.Marshal(answer)
	if err != nil {
		t.Fatal(err)
	}
	var indented bytes.Buffer
	if err := json.Indent(&indented, normalizePrivacyFixture(t, captured), "", "  "); err != nil {
		t.Fatal(err)
	}
	captured = append(indented.Bytes(), '\n')
	filename := filepath.Join("..", "..", "..", "..", "contracts", "fixtures", "dispatch-repository-joins", name+".json")
	if *updateFixtures {
		if err := os.MkdirAll(filepath.Dir(filename), 0755); err != nil {
			t.Fatal(err)
		}
		if err := os.WriteFile(filename, captured, 0644); err != nil {
			t.Fatal(err)
		}
	}
	expected, err := os.ReadFile(filename)
	if err != nil {
		t.Fatal(err)
	}
	if !bytes.Equal(expected, captured) {
		t.Fatalf("join fixture %s changed\nwant %s\ngot %s", filename, expected, captured)
	}
}

//ci:reads packages/contracts/fixtures/dispatch-repository-joins/*
func TestTheRepositoryJoinAnswersAreTheFixtures(t *testing.T) {
	t.Parallel()
	r := repositoryJoinRig(t)
	r.defaultRepository("example/base")
	left := r.create("Original writer", "example/left", 201)
	r.close()
	path := "/api/v2/projects/" + r.key + "/privacy/repository-joins"
	capture := func(name, method, path, who string, body any, status int, code string) []byte {
		t.Helper()
		answer := r.expect(method, path, who, body, status, code)
		requireRepositoryJoinFixture(t, name, method, path, body, status, answer)
		return answer
	}
	request := map[string]string{"repository": "example/joined"}
	body := capture("join-request-201", "POST", path, "alice", request, 201, "")
	requireRepositoryJoinFixture(t, "join-request-201-id-known", "POST", path, request, 201, body)
	var join struct {
		Repository   string `json:"repository"`
		RepositoryID int64  `json:"repository_id"`
		RequestedAt  string `json:"requested_at"`
	}
	if err := json.Unmarshal(body, &join); err != nil {
		t.Fatal(err)
	}
	if join.RepositoryID <= 0 {
		t.Fatal("captured join has no verified id")
	}
	capture("join-request-200", "POST", path, "alice", request, 200, "")
	proof := map[string]any{"repository": join.Repository, "requested_at": join.RequestedAt, "count": 0}
	confirmPath := path + "/confirmations/ci-exchange"
	capture("join-confirmation-200", "PUT", confirmPath, "ci-exchange", proof, 200, "")
	stamp, err := time.Parse(time.RFC3339Nano, join.RequestedAt)
	if err != nil {
		t.Fatal(err)
	}
	capture("join-confirmation-404", "PUT", confirmPath, "ci-exchange", map[string]any{"repository": join.Repository, "requested_at": stamp.Add(-time.Microsecond), "count": 0}, 404, "REPOSITORY_JOIN_NOT_FOUND")
	capture("join-confirmation-403", "PUT", confirmPath, "lane-writes-h", proof, 403, "CLOSING_CONFIRMER_REQUIRED")
	capture("join-confirmation-400", "PUT", confirmPath, "ci-exchange", map[string]any{"repository": join.Repository, "requested_at": join.RequestedAt}, 400, "CLOSING_CONFIRMATION_INPUT")
	r.expect("PUT", path+"/confirmations/lane-writes-h", "lane-writes-h", proof, 200, "")
	r.join("example/pending")
	r.expect("PATCH", "/api/v2/issues/"+left, "alice", map[string]string{"repo": "example/base"}, 200, "")
	r.create("Returning contributor", "example/left", 201)
	capture("privacy-closing-with-joins", "GET", "/api/v2/projects/"+r.key+"/privacy", "alice", nil, 200, "")
	capture("membership-write-409", "POST", "/api/v2/issues", "alice", map[string]string{"project": r.key, "title": "Pending repository", "repo": "example/pending"}, 409, "REPOSITORY_JOIN_NOT_READY")
	r.githubAnswer("example/unavailable", switchHarnessRepository{Unavailable: true})
	capture("join-request-503-id-unavailable", "POST", path, "alice", map[string]string{"repository": "example/unavailable"}, 503, "REPOSITORY_ID_UNAVAILABLE")
	for _, join := range *r.privacy("alice").RepositoryJoins {
		if join.Repository == "example/unavailable" {
			t.Fatal("unanswered identity recorded an open join")
		}
	}
}
