package api

import (
	"context"
	"net/http"
	"testing"
	"time"

	"github.com/jackc/pgx/v5"
	"github.com/sjawhar/legion/daemon/internal/claim"
	"github.com/sjawhar/legion/daemon/internal/config"
	"github.com/sjawhar/legion/daemon/internal/intake"
	"github.com/sjawhar/legion/daemon/internal/phase"
	"github.com/sjawhar/legion/daemon/internal/record"
	"github.com/sjawhar/legion/daemon/internal/store"
	"github.com/sjawhar/legion/daemon/internal/supervise"
	"github.com/sjawhar/legion/daemon/internal/workflow"
)

func TestATestingVerdictBehindAnUntakenLooksTaskIsNoReportOnTheProductionCheck(t *testing.T) {
	now := time.Date(2026, 10, 19, 6, 0, 0, 0, time.UTC)
	h, engine, facts := newWorkflowHarness(t, workflow.Config{Project: testProject, Repositories: testRepositories, Steps: config.DesignGateRootIssues.Steps(),
		ReviewRoundCap: 3, ProductionCheckRole: claim.RoleTester, ProductionCheckBound: 48 * time.Hour, Clock: func() time.Time { return now }})
	enableTake(h)
	h.recordIssue(record.Issue{Key: "LEGION-208", Repo: "acme/widgets", DefaultBranch: "main", GitHubRepo: "acme/widgets", Tree: "LEGION-208", Project: testProject, Title: "LEGION-208", Phase: phase.Accepting, Generation: 1, Status: "in_progress"})
	h.recordIssue(record.Issue{Key: "LEGION-209", Repo: "acme/widgets", DefaultBranch: "main", GitHubRepo: "acme/widgets", Tree: "LEGION-208", Project: testProject, Title: "LEGION-209", Phase: phase.Testing, Generation: 1, Status: "in_progress", DispatchStatus: "in_progress"})
	if err := store.Transact(h.ctx, h.store.Pool(), func(ctx context.Context, tx pgx.Tx) error {
		return record.NewStore().PutPullRequest(ctx, tx, record.PullRequest{State: record.PullRequestMerged, Issue: "LEGION-209", Repo: "acme/widgets", Number: 42, Branch: "legion/LEGION-209", HeadSHA: "head", MergeSHA: "a1b2c3d4e5f6a7b8c9d0a1b2c3d4e5f6a7b8c9d0", Failing: []string{}})
	}); err != nil {
		t.Fatal(err)
	}
	seedEntry(t, h, "LEGION-209", claim.RoleTester, 1)
	token, boot := h.launchIn("LEGION-208", "LEGION-209", claim.RoleTester)
	c := h.readyTake(token, boot, "ses_tester_LEGION-209")
	tester := liveClaim{h: h, token: token, session: c.session, secret: c.secret, tree: "LEGION-208", issue: "LEGION-209"}
	m := h.machine(token)
	h.deliverTask(supervise.RequestDeliver{Claim: token, Task: "Continue Workflow. Issue: LEGION-209. Phase: testing.", ID: "outbox:testing-1", Generation: 1, Entry: 1})
	startTakenTask(t, m)
	applyEntryFact(t, h, engine, "done", intake.DispatchIssue{Key: "LEGION-209", Status: "done", Title: "LEGION-209", ResolvedRepo: "acme/widgets"})
	opened := recordedCheck(t, h, "LEGION-209")
	if !opened.Open() || opened.Role != claim.RoleTester || opened.Looks != 1 || !opened.LookOpen {
		t.Fatalf("check = %+v, want tester's open first look", opened)
	}
	finishTurn(t, m)
	look := supervise.CheckLook{Look: 1, OpenedAt: opened.OpenedAt}
	h.deliverTask(supervise.RequestDeliver{Claim: token, Task: "Production check of LEGION-209.", ID: "outbox:look:1", Generation: 1, CheckLook: look, LookID: opened.CurrentLookID()})
	if err := m.Handle(h.ctx, supervise.StreamTurnStart{Claim: token}); err != nil {
		t.Fatal(err)
	}
	view := m.Claim()
	if p := view.Pending; p == nil || p.Number == 0 || !p.ConfirmedAt.IsZero() || p.CheckLook != look {
		t.Fatalf("pending = %+v, want look 1's numbered task untaken", p)
	}
	if view.ServingRun() != 1 || view.ServingEntry() != 1 || view.ServingCheck() != (supervise.CheckLook{}) {
		t.Fatalf("serving %d, entry %d, look %+v; want 1, 1, no look", view.ServingRun(), view.ServingEntry(), view.ServingCheck())
	}
	msg := refused(t, h.complete(HandoffCompleteRequest{GrantID: tester.grant(t), Summary: "tests pass", Verdict: "pass", HandoffID: tester.writeHandoff("test", 1), HandoffVersion: 1}), http.StatusConflict, "CHECK_LOOK_NOT_SERVED")
	namesTheRuleAndNoLookID(t, h, "LEGION-209", msg)
	theCheckIsUntouched(t, h, facts)
}
