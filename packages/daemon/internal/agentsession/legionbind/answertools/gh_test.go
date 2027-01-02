package answertools

import (
	"context"
	"encoding/json"
	"io"
	"log/slog"
	"net/http"
	"os"
	"os/exec"
	"path/filepath"
	"strconv"
	"strings"
	"testing"
	"time"

	"github.com/google/uuid"

	"github.com/sjawhar/legion/daemon/internal/agentsession/event"
	"github.com/sjawhar/legion/daemon/internal/agentsession/tools"
	"github.com/sjawhar/legion/daemon/internal/answercall"
	"github.com/sjawhar/legion/daemon/internal/claim"
	"github.com/sjawhar/legion/daemon/internal/ghrepo"
	"github.com/sjawhar/legion/daemon/internal/ghtool"
	"github.com/sjawhar/legion/daemon/internal/githubtest"
)

func TestGhToolCredentials(t *testing.T) {
	world := githubtest.NewWorld(t, githubtest.WorldSpec{
		Apps: []githubtest.App{{Slug: "agent", Role: "implementer", ID: 101, Login: "agent[bot]", Owners: map[string]string{"acme": "write", "fixture-other": "write"}}},
		Repos: []githubtest.Repo{
			{Owner: "acme", Name: "claim", Private: true, DefaultBranch: "main", Issues: []int{1}, Pulls: []githubtest.Pull{{Number: 1, Head: strings.Repeat("a", 40)}}, Files: map[string]map[string]string{"main": {"fact.txt": "claim evidence"}}},
			{Owner: "acme", Name: "sibling", Private: true, DefaultBranch: "main", Issues: []int{1}, Files: map[string]map[string]string{"main": {"fact.txt": "sibling evidence"}}},
			{Owner: "acme", Name: "outside", Private: true},
			{Owner: "fixture-other", Name: "sandbox", DefaultBranch: "main", Files: map[string]map[string]string{"main": {"held.txt": "leave this file unchanged"}}, Pulls: []githubtest.Pull{{Number: 1, Head: strings.Repeat("c", 40)}}},
		},
	})
	gh := world.Gh(t, githubtest.GhShimBinary(t), realGH(t))
	guard := filepath.Join(t.TempDir(), "guard")
	if err := os.WriteFile(guard, []byte("#!/bin/sh\ncase \"$*\" in *fixture-secret*) echo 'LEAK CHECK: refusing the gh call: fixture-secret' >&2; exit 1;; esac\n"), 0700); err != nil {
		t.Fatal(err)
	}
	repo, err := ghrepo.Parse("claim", "acme/claim")
	if err != nil {
		t.Fatal(err)
	}
	mint := newGHMint(t, world)
	calls := &memoryJournal{rows: map[int]answercall.Call{}}
	scope := GHCall{
		Agent:    ghtool.Agent{Issue: "EXAMPLE-1", Role: claim.Role("implementer"), Session: mint.rig.RuntimeID(), Phase: "implement", Repository: repo, Head: strings.Repeat("a", 40)},
		AnswerID: "fixture-question", Calls: calls,
		Bounds: ghtool.Bounds{GHCall: 15 * time.Second, GHOutputChars: 8000, GHCalls: 20},
	}
	sessionID := uuid.New()
	tool := NewGH(GHDeps{
		Host:        ghtool.Host{GH: gh, Legion: gh, StateDir: t.TempDir(), Log: slog.New(slog.NewTextHandler(io.Discard, nil)), Now: time.Now, LeakCheck: fixedGuard(guard)},
		Credentials: mint,
		Resolve: func(_ context.Context, in tools.Invocation) (GHCall, error) {
			if in.SessionID != sessionID || in.Turn != 1 || in.CallID != "fixture-call" {
				t.Error("resolver received no harness call identity")
			}
			return scope, nil
		},
	})
	registry, err := tools.NewRegistry(tool)
	if err != nil {
		t.Fatal(err)
	}
	call := func(args string) (event.CallToolResult, string) {
		t.Helper()
		scope.Seq++
		scope.N++
		out, err := registry.RunDriver(t.Context(), nil, tools.Env{SessionID: sessionID, Turn: 1}, func() error { return nil }, "fixture-call", "gh", json.RawMessage(args))
		if err != nil {
			t.Fatal(err)
		}
		encoded, err := json.Marshal(out.CallToolResult)
		if err != nil {
			t.Fatal(err)
		}
		return out.CallToolResult, string(encoded)
	}
	if res, body := call(`{"args":["api","repos/acme/claim/contents/fact.txt","--jq",".content | @base64d"]}`); res.IsError || !strings.Contains(body, "claim evidence") {
		t.Fatalf("the read credential cannot read the private claim repository: %s", body)
	}
	mint.assertGrant(t, "claim read", http.MethodGet, "/repos/acme/claim/contents/fact.txt", http.StatusOK, "read", "claim")
	if res, body := call(`{"args":["api","repos/acme/sibling/contents/fact.txt","--jq",".content | @base64d"]}`); !res.IsError || strings.Contains(body, "sibling evidence") || !strings.Contains(body, "404") {
		t.Fatalf("the read credential reached the sibling outside the claim's repository: %s", body)
	}
	if res, body := call(`{"args":["api","repos/acme/outside"]}`); !res.IsError || !strings.Contains(body, "404") {
		t.Fatalf("the read credential reached outside its grant: %s", body)
	}
	const comment = `{"args":["api","repos/acme/claim/issues/1/comments","-f","body=fixture comment"]}`
	if res, body := call(comment); !res.IsError || !strings.Contains(body, "read-only") || mint.writes != 0 || len(world.Comments("acme", "claim", 1)) != 0 {
		t.Fatalf("a read-only message turn requested a write token or posted a comment: %s", body)
	}
	if res, body := call(`{"args":["auth","token"]}`); !res.IsError || !strings.Contains(body, "refused") {
		t.Fatalf("the harness did not preserve the credential-disclosure refusal: %s", body)
	}
	scope.WriteAssigned = true
	if res, body := call(`{"args":["api","repos/acme/sibling/issues/1/comments","-f","body=must not post"]}`); !res.IsError || mint.writes != 0 || len(world.Comments("acme", "sibling", 1)) != 0 {
		t.Fatalf("a sibling write requested a write token or posted a comment: %s", body)
	}
	if res, body := call(comment); res.IsError {
		t.Fatalf("a claim write failed: %s", body)
	}
	comments := world.Comments("acme", "claim", 1)
	if len(comments) != 1 || !strings.Contains(comments[0].Body, `<!-- legion: {"session":"`+mint.rig.RuntimeID()+`","phase":"implement","answer":"fixture-question.7"} -->`) {
		t.Fatalf("the claim's one write did not carry its provenance footer: %+v", comments)
	}
	write := mint.assertGrant(t, "implementer write", http.MethodPost, "/repos/acme/claim/issues/1/comments", http.StatusCreated, "write", "claim")
	checkCrossOwnerUpdate(t, world, write)
	row := calls.rows[scope.Seq]
	row.Result = nil
	calls.rows[scope.Seq] = row
	scope.Seq--
	scope.N--
	if res, body := call(comment); res.IsError || !strings.Contains(body, "issuecomment-"+strconv.FormatInt(comments[0].ID, 10)) ||
		mint.writes != 1 || len(world.Comments("acme", "claim", 1)) != 1 {
		t.Fatalf("the previous write was not found by its footer without repeating it: %s", body)
	}
	if res, body := call(`{"args":["api","repos/acme/claim/issues/1/comments","-f","body=fixture-secret"]}`); !res.IsError ||
		!strings.Contains(body, "fixture-secret") || mint.writes != 1 || len(world.Comments("acme", "claim", 1)) != 1 {
		t.Fatalf("the leak guard did not stop the write before minting: %s", body)
	}
	scope.Agent.Role = claim.Role("reviewer")
	scope.Agent.Phase = "review"
	world.MoveHead("acme", "claim", 1, strings.Repeat("b", 40))
	const review = `{"args":["api","repos/acme/claim/pulls/1/reviews","-f","event=APPROVE","-f","body=review"]}`
	if res, body := call(review); !res.IsError || !strings.Contains(body, strings.Repeat("b", 40)) ||
		mint.writes != 1 || len(world.Reviews("acme", "claim", 1)) != 0 {
		t.Fatalf("a stale review was not stopped before minting: %s", body)
	}
	world.MoveHead("acme", "claim", 1, scope.Agent.Head)
	if res, body := call(review); res.IsError {
		t.Fatalf("a review of the recorded head failed: %s", body)
	}
	reviews := world.Reviews("acme", "claim", 1)
	if len(reviews) != 1 || reviews[0].CommitID != scope.Agent.Head || !strings.Contains(reviews[0].Body, `"head":"`+scope.Agent.Head+`"`) {
		t.Fatalf("the recorded review did not bind its head and footer: %+v", reviews)
	}
	mint.assertGrant(t, "reviewer write", http.MethodPost, "/repos/acme/claim/pulls/1/reviews", http.StatusOK, "write", "claim")
	scope.WriteAssigned = false
	if res, body := call(`{"args":["api","repos/acme/claim/issues/1/comments","-f","body=fixture comment"],"writeAssigned":true}`); !res.IsError ||
		!strings.Contains(body, "unknown field") || mint.writes != 2 || len(world.Comments("acme", "claim", 1)) != 1 {
		t.Fatalf("model arguments were accepted as assignment authority: %s", body)
	}
	if _, err := mint.rig.Mint(t.Context(), "GITHUB_WRITE", "acme", "outside"); err == nil || !strings.Contains(err.Error(), "TARGET_REFUSED") {
		t.Fatalf("Cipher did not refuse an out-of-profile target: %v", err)
	}
}

func checkCrossOwnerUpdate(t *testing.T, world *githubtest.World, write githubtest.Grant) {
	t.Helper()
	base := world.URL() + "/repos/fixture-other/sandbox"
	const probe = `{"message":"fixture update","content":"Zml4dHVyZQ==","sha":"0000000000000000000000000000000000000000"}`
	if status, _, _ := httpCall(t, write.Token, http.MethodGet, base+"/contents/held.txt", ""); status != http.StatusOK {
		t.Fatalf("the disposable file does not exist (HTTP %d); no update was attempted", status)
	}
	status, _, before := httpCall(t, write.Token, http.MethodGet, base+"/pulls/1", "")
	if status != http.StatusOK {
		t.Fatalf("the disposable head could not be read (HTTP %d)", status)
	}
	status, _, refusal := httpCall(t, write.Token, http.MethodPut, base+"/contents/held.txt", probe)
	if status != http.StatusNotFound && (status != http.StatusForbidden || !strings.Contains(string(refusal), "Resource not accessible by integration")) {
		t.Fatalf("the claim-only write token was not refused at the cross-owner file (HTTP %d)", status)
	}
	wide, err := world.Token("agent", "fixture-other", false)
	if err != nil {
		t.Fatal(err)
	}
	status, _, _ = httpCall(t, wide.Token, http.MethodPut, base+"/contents/held.txt", probe)
	if status != http.StatusConflict && status != http.StatusUnprocessableEntity {
		t.Fatalf("the synthetic installation-wide control did not reach blob validation (HTTP %d)", status)
	}
	status, _, after := httpCall(t, write.Token, http.MethodGet, base+"/pulls/1", "")
	if status != http.StatusOK || string(before) != string(after) {
		t.Fatal("the invalid cross-owner request changed the disposable head")
	}
}

func realGH(t *testing.T) string {
	t.Helper()
	if path := os.Getenv("LEGION_TEST_GH"); path != "" {
		return path
	}
	gh, err := exec.LookPath("gh")
	if err != nil {
		t.Fatal(err)
	}
	return gh
}

type fixedGuard string

func (guard fixedGuard) Check() (string, string, error) { return string(guard), "", nil }

type memoryJournal struct{ rows map[int]answercall.Call }

func (m *memoryJournal) StartAnswerToolCall(_ context.Context, call answercall.Call) error {
	if _, exists := m.rows[call.Seq]; exists {
		return answercall.ErrRecorded
	}
	m.rows[call.Seq] = call
	return nil
}

func (m *memoryJournal) FinishAnswerToolCall(_ context.Context, _ string, seq int, result string, exit *int, at time.Time) error {
	row := m.rows[seq]
	row.Result, row.Exit, row.FinishedAt = &result, exit, &at
	m.rows[seq] = row
	return nil
}

func (m *memoryJournal) AnswerToolCall(_ context.Context, _ string, seq int) (answercall.Call, bool, error) {
	row, exists := m.rows[seq]
	return row, exists, nil
}

var _ ghtool.CredentialSource = (*ghMint)(nil)
