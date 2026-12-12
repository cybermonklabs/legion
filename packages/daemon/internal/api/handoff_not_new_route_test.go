package api

import (
	"context"
	"io"
	"net/http"
	"net/http/httptest"
	"testing"
	"time"

	"github.com/jackc/pgx/v5"

	"github.com/sjawhar/legion/daemon/internal/claim"
	"github.com/sjawhar/legion/daemon/internal/phase"
	"github.com/sjawhar/legion/daemon/internal/record"
	"github.com/sjawhar/legion/daemon/internal/record/recordtest"
	"github.com/sjawhar/legion/daemon/internal/store"
)

// Reading PriorHandoff's answer as false makes the first case read GitHub too.
func TestTheRouteReadsNoPullRequestForARecordItsAgentNamedBefore(t *testing.T) {
	for _, version := range []int{1, 2} {
		t.Run(string(rune('0'+version)), func(t *testing.T) {
			github := newHandoffGitHub(t)
			h, facts := newHandoffHarness(t, github, nil, nil)
			seedIssueAt(t, h, "LEGION-208", phase.Implementing)
			implementer := newLiveClaim(t, h, "LEGION-208", claim.RoleImplementer)
			held := implementer.writeHandoff("implement", 1)
			if err := store.Transact(context.Background(), h.store.Pool(), func(ctx context.Context, tx pgx.Tx) error {
				return record.NewStore().PutPhase(ctx, tx, record.PhaseRow{Issue: "LEGION-208", Role: claim.RoleImplementer, LastHandoff: held})
			}); err != nil {
				t.Fatal(err)
			}
			seedEntryRun(t, h, "LEGION-208", claim.RoleImplementer, record.RunEntry{Entry: 1, Task: "implement LEGION-208"})
			takeTask(t, h, implementer.token, "outbox:1", "implement LEGION-208", 1, 1)
			named := implementer.writeHandoff("implement", version)
			completion(t, h.complete(HandoffCompleteRequest{GrantID: implementer.grant(t), Summary: "implemented", Commit: headSHA, HandoffID: named, HandoffVersion: version}))
			if served := github.serves(); (len(served) > 0) != (version == 2) {
				t.Fatalf("GitHub served %v for record %s, held %s; want a read %t", served, named, held, version == 2)
			}
			if fact := lastCompletion(t, facts); fact.Entry != 1 || fact.HandoffRecord != named {
				t.Fatalf("fact = %+v, want %s serving entry 1", fact, named)
			}
		})
	}
}

// Dispatch's write time does not spend a record. A stale completion can name it again
// in the new run's turn. The old ten-second age refusal fails this test.
func TestAStaleCompletionsRecordIsAppliedInTheNewRunsTurn(t *testing.T) {
	h := newWorkflowHandoffHarness(t, newHandoffGitHub(t), io.Discard)
	issue := record.Issue{Key: "LEGION-208", Repo: "acme/widgets", DefaultBranch: "main", GitHubRepo: "acme/widgets", Tree: "LEGION-208", Project: testProject,
		Title: "LEGION-208", Phase: phase.Testing, Generation: 1, Status: "in_progress"}
	h.recordIssue(issue)
	tester := newLiveClaim(t, h, issue.Key, claim.RoleTester)
	kept := tester.writeHandoff("test", 1)
	takeTask(t, h, tester.token, "outbox:1", "test LEGION-208", 1, 1)
	written := tester.writeHandoff("test", 2)
	complete := func() *httptest.ResponseRecorder {
		t.Helper()
		return h.complete(HandoffCompleteRequest{GrantID: tester.grant(t), Summary: "tests pass", Verdict: "pass", HandoffID: written, HandoffVersion: 2})
	}
	issue.Generation = 2
	h.recordIssue(issue)
	if err := store.Transact(context.Background(), h.store.Pool(), func(ctx context.Context, tx pgx.Tx) error {
		return record.NewStore().PutPhase(ctx, tx, record.PhaseRow{Issue: issue.Key, Role: claim.RoleTester, LastHandoff: kept})
	}); err != nil {
		t.Fatal(err)
	}
	if err := store.Transact(context.Background(), h.store.Pool(), func(ctx context.Context, tx pgx.Tx) error {
		_, err := recordtest.SeedEntry(ctx, tx, record.NewStore(), issue.Key, claim.RoleTester, record.RunEntry{Entry: 2, Task: "test LEGION-208"}, time.Now().Add(time.Hour))
		return err
	}); err != nil {
		t.Fatal(err)
	}
	refused(t, complete(), http.StatusConflict, "HANDOFF_STALE_GENERATION")
	takeTask(t, h, tester.token, "outbox:2", "test LEGION-208", 2, 2)
	completion(t, complete())
	var recorded string
	if err := h.store.Pool().QueryRow(context.Background(), "select handoff_record from phases where issue = 'LEGION-208' and role = 'tester'").Scan(&recorded); err != nil {
		t.Fatal(err)
	}
	if recorded != written {
		t.Fatalf("tester records %q, want %s", recorded, written)
	}
}
