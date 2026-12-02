package api

import (
	"net/http"
	"strings"
	"testing"

	"github.com/sjawhar/legion/daemon/internal/claim"
	"github.com/sjawhar/legion/daemon/internal/phase"
	"github.com/sjawhar/legion/daemon/internal/record"
	"github.com/sjawhar/legion/daemon/internal/supervise"
)

func startTakenTask(t *testing.T, m *supervise.Machine) {
	t.Helper()
	acceptTake(t, m)
	if err := m.Handle(t.Context(), supervise.StreamTurnStart{Claim: m.Claim().Token}); err != nil {
		t.Fatal(err)
	}
}

func TestACompletionFromATakenTaskWhoseTurnTheDaemonHasNotSeenNamesItsRun(t *testing.T) {
	h, facts := newHandoffHarness(t, newHandoffGitHub(t), nil, nil)
	enableTake(h)
	seedIssueAt(t, h, "LEGION-208", phase.Testing)
	tester := untaskedClaim(t, h, "LEGION-208", claim.RoleTester)
	m := h.machine(tester.token)
	h.deliverTask(supervise.RequestDeliver{Claim: tester.token, ID: "outbox:42", Task: "the task", Generation: 1})
	acceptTake(t, m)
	rr := h.complete(HandoffCompleteRequest{GrantID: tester.grant(t), Summary: "tests pass", Verdict: "pass", HandoffID: tester.writeHandoff("test", 1), HandoffVersion: 1})
	if rr.Code != http.StatusOK {
		t.Fatalf("completion from taken task = %d: %s", rr.Code, rr.Body)
	}
	if got := lastCompletion(t, facts).Generation; got != 1 {
		t.Fatalf("completion generation = %d, want 1", got)
	}
}

func TestACompletionInAForeignTurnIsNotTheUntakenTasksRun(t *testing.T) {
	for _, tc := range []struct {
		name  string
		phase phase.Phase
	}{{"untaken task of no phase", ""}, {"untaken task of the current phase", phase.Testing}} {
		t.Run(tc.name, func(t *testing.T) {
			h, facts := newHandoffHarness(t, newHandoffGitHub(t), nil, nil)
			enableTake(h)
			h.recordIssue(record.Issue{Key: "LEGION-208", Repo: "acme/widgets", DefaultBranch: "main", GitHubRepo: "acme/widgets", Tree: "LEGION-208", Project: testProject, Title: "LEGION-208", Phase: phase.Testing, Generation: 2, Status: "in_progress"})
			tester := untaskedClaim(t, h, "LEGION-208", claim.RoleTester)
			h.deliverTask(supervise.RequestDeliver{Claim: tester.token, Task: "run 2's task", ID: "outbox:42", Generation: 2, Phase: tc.phase})
			m := h.machine(tester.token)
			if err := m.Handle(h.ctx, supervise.StreamTurnStart{Claim: tester.token}); err != nil {
				t.Fatal(err)
			}
			rr := h.complete(HandoffCompleteRequest{GrantID: tester.grant(t), Summary: "tests pass", Verdict: "pass", HandoffID: tester.writeHandoff("test", 1), HandoffVersion: 1})
			if tc.phase == "" {
				refused(t, rr, http.StatusConflict, "HANDOFF_NO_RUN")
				return
			}
			if rr.Code != http.StatusOK {
				t.Fatalf("completion from the current phase = %d: %s", rr.Code, rr.Body)
			}
			if got := lastCompletion(t, facts).Generation; got != 2 {
				t.Fatalf("completion generation = %d, want 2", got)
			}
		})
	}
}

func TestATaskNotYetTakenDoesNotMoveTheRunTheClaimIsServing(t *testing.T) {
	h, facts := newHandoffHarness(t, newHandoffGitHub(t), nil, nil)
	enableTake(h)
	issue := record.Issue{Key: "LEGION-208", Repo: "acme/widgets", DefaultBranch: "main", GitHubRepo: "acme/widgets", Tree: "LEGION-208", Project: testProject, Title: "LEGION-208", Phase: phase.Testing, Generation: 1, Status: "in_progress"}
	h.recordIssue(issue)
	tester := untaskedClaim(t, h, issue.Key, claim.RoleTester)
	m := h.machine(tester.token)
	h.deliverTask(supervise.RequestDeliver{Claim: tester.token, Task: "run 1's task", ID: "outbox:42", Generation: 1})
	startTakenTask(t, m)
	finishTurn(t, m)
	issue.Generation = 2
	h.recordIssue(issue)
	const id = "outbox:99"
	h.deliverTask(supervise.RequestDeliver{Claim: tester.token, Task: "the next run's task", ID: id, Generation: 2})
	if err := m.Handle(h.ctx, supervise.StreamTurnStart{Claim: tester.token}); err != nil {
		t.Fatal(err)
	}
	if p := m.Claim().Pending; p == nil || p.Number == 0 || p.ID != id || !p.ConfirmedAt.IsZero() {
		t.Fatalf("pending = %+v, want next run's task untaken", p)
	}
	msg := refused(t, h.complete(HandoffCompleteRequest{GrantID: tester.grant(t), Summary: "tests pass", Verdict: "pass", HandoffID: tester.writeHandoff("test", 1), HandoffVersion: 1}), http.StatusConflict, "HANDOFF_STALE_GENERATION")
	if !strings.Contains(msg, "generation 1's") || !strings.Contains(msg, id) {
		t.Fatalf("refusal %q must name run 1 and %s", msg, id)
	}
	if got := facts.recorded(); len(got) != 0 {
		t.Fatalf("stale completion recorded %+v", got)
	}
}
