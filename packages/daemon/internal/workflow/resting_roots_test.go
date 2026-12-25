package workflow

import (
	"context"
	"strings"
	"testing"

	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgxpool"

	"github.com/sjawhar/legion/daemon/internal/claim"
	"github.com/sjawhar/legion/daemon/internal/intake"
	"github.com/sjawhar/legion/daemon/internal/phase"
	"github.com/sjawhar/legion/daemon/internal/record"
	"github.com/sjawhar/legion/daemon/internal/testpg"
)

const (
	restingParent    = "LEGION-100"
	restingOpenChild = "LEGION-208"
	restingOwnChild  = "LEGION-301"
	restingNeverLet  = "LEGION-303"
	restingMember    = "LEGION-101"
)

const restingReturn = "Unless the pull request of LEGION-100 has merged, the next admission pass moves it to awaiting_children, and once no child under it is open it goes back by itself to the start it held, a held acceptance as testing; otherwise sign off again. "

func seedAcceptingAncestor(t *testing.T, pool *pgxpool.Pool) {
	t.Helper()
	seedAt(t, pool, record.Issue{Key: restingParent, Repo: "sjawhar/legion", DefaultBranch: "main", GitHubRepo: "sjawhar/legion",
		Tree: restingParent, Project: "LEGION", Title: "ancestor", Phase: phase.Accepting, Generation: 1, Status: "needs_review", Rank: "T",
		HandedOver: true, LastDispatchSeq: 1}, phase.Accepting)
	seedTreeLifecycle(t, pool, restingParent)
	seedPR(t, pool, record.PullRequest{State: record.PullRequestOpen, Issue: restingParent, Repo: "sjawhar/legion", Number: 41,
		Branch: "legion/" + restingParent, HeadSHA: "head", CheckedHead: "head", CheckRuns: []record.AttemptRun{{Name: acceptingCheck, ID: 1}}, Failing: []string{}})
	seedPhase(t, pool, record.PhaseRow{Issue: restingParent, Role: claim.RoleImplementer, Claim: "implement-claim", HandoffCommit: "implement-1"})
	seedPhase(t, pool, record.PhaseRow{Issue: restingParent, Role: claim.RoleReviewer, Claim: "review-claim", HandoffRecord: "review-1", HandoffVersion: 1,
		Summary: "reviewed", Decision: &record.ReviewDecision{State: "approved", Head: "head"}})
}

func standsAgainAt(t *testing.T, pool *pgxpool.Pool, key string, at phase.Phase, status string) {
	t.Helper()
	issue := issueRecord(t, pool, key)
	issue.Phase, issue.Status = at, status
	seedAt(t, pool, *issue, at)
}

func closeIssue(t *testing.T, pool *pgxpool.Pool, engine *Engine, key, parent, status string, seq int64) {
	t.Helper()
	kind := "issue.updated"
	if status == "done" {
		kind = "issue.closed"
	}
	applyMirrored(t, pool, engine, key+"-"+status, intake.DispatchIssue{Key: key, Seq: seq, Type: kind, Status: status, Title: key, Parent: parent, Rank: "V"})
}

func mirrorChild(t *testing.T, pool *pgxpool.Pool, key, parent, status string, seq int64, blockers ...string) {
	t.Helper()
	seedRecord(t, pool, func(tx pgx.Tx) error {
		return record.NewStore().PutDispatchIssue(t.Context(), tx, record.DispatchReading{Key: key, Project: "LEGION", Seq: seq,
			Status: record.Carry(status), Parent: record.Carry(parent), Blockers: record.Carry(blockers)})
	})
}

func seedOwnTreeChild(t *testing.T, pool *pgxpool.Pool) {
	t.Helper()
	seedAt(t, pool, record.Issue{Key: restingOwnChild, Repo: "sjawhar/legion", DefaultBranch: "main", GitHubRepo: "sjawhar/legion",
		Tree: restingOwnChild, Project: "LEGION", Title: restingOwnChild, Phase: phase.Implementing, Generation: 1, Status: "in_progress", Rank: "S",
		HandedOver: true, LastDispatchSeq: 1}, phase.Implementing)
	seedMirrorChild(t, pool, restingOwnChild, "in_progress", restingParent)
}

func refusedWith(t *testing.T, result intake.Result, code string, names ...string) string {
	t.Helper()
	if result.Refusal == nil || result.Refusal.Status != 409 || result.Refusal.Code != code {
		t.Fatalf("the answer = %+v, want 409 %s", result.Refusal, code)
	}
	for _, name := range names {
		if !strings.Contains(result.Refusal.Message, name) {
			t.Fatalf("the %s refusal %q names no %q", code, result.Refusal.Message, name)
		}
	}
	return result.Refusal.Message
}

func closeRootNow(t *testing.T, pool *pgxpool.Pool, id, key string) intake.Result {
	t.Helper()
	result, err := intake.ApplyFact(context.Background(), testpg.ForProject(pool), "api", id, intake.CloseRoot{Issue: key, Reason: "moot"},
		testEngine(nil), admissionStub{})
	if err != nil {
		t.Fatalf("apply %s: %v", id, err)
	}
	return result
}

func TestSignOffAndCloseReadTheOpenDispatchChildren(t *testing.T) {
	t.Parallel()
	t.Run("a Dispatch child that runs as a tree of its own holds the sign-off as an open child", func(t *testing.T) {
		pool := migratedPool(t)
		engine := testEngine(nil)
		seedAcceptingAncestor(t, pool)
		seedOwnTreeChild(t, pool)

		message := refusedWith(t, signOffNow(t, pool, "signoff-held", restingParent), signOffChildOpen, "LEGION-301 (in_progress)")
		if want := "LEGION-100 is not accepted while these Dispatch children of it are open: LEGION-301 (in_progress). " +
			"A parent is accepted after its children, a child that runs as a tree of its own included: run each one to done, releasing one that was never released. " +
			"A child of another project is not yours to release or end: it runs as the top of a tree of its own, in its own project, " +
			"once it has the legion label, and its own architect or a person moves it. " +
			restingReturn +
			"A child that runs as a tree of its own is moved by its own architect or a person. " +
			endChildrenFirst("acceptance"); message != want {
			t.Fatalf("the refusal = %q, want %q", message, want)
		}

		closeIssue(t, pool, engine, restingOwnChild, restingParent, "done", 2)
		if result := signOffNow(t, pool, "signoff-accepted", restingParent); result.Refusal != nil {
			t.Fatalf("the sign-off once S is done = %+v, want it accepted", result.Refusal)
		}
		if got := phaseOf(t, pool, restingParent); got != phase.Retro {
			t.Fatalf("P = %s after the sign-off, want retro", got)
		}
	})

	t.Run("close_root waits for a child never released", func(t *testing.T) {
		pool := migratedPool(t)
		seedIssue(t, pool, record.Issue{Key: restingParent, Repo: "sjawhar/legion", DefaultBranch: "main", GitHubRepo: "sjawhar/legion",
			Tree: restingParent, Project: "LEGION", Title: "ancestor", Phase: phase.Admitted, Generation: 1, Status: "in_progress", Rank: "T",
			HandedOver: true, LastDispatchSeq: 1})
		seedTreeLifecycle(t, pool, restingParent)

		seedMirrorChild(t, pool, restingNeverLet, "backlog", restingParent)
		message := refusedWith(t, closeRootNow(t, pool, "close-held-by-a-child", restingParent), signOffChildOpen, "LEGION-303 (backlog)")
		if want := "LEGION-100 is not closed while these Dispatch children of it are open: LEGION-303 (backlog). " +
			"A parent closes after its children, and a child that was never released holds the close until it is done or in icebox: close the tree again once none of them is open. " +
			"A child of another project is not yours to release or end: it runs as the top of a tree of its own, in its own project, " +
			"once it has the legion label, and its own architect or a person moves it. " +
			"A child that runs as a tree of its own is moved by its own architect or a person. " +
			endChildrenFirst("close"); message != want {
			t.Fatalf("the refusal = %q, want %q", message, want)
		}

		mirrorChild(t, pool, restingNeverLet, restingParent, "icebox", 2)
		if result := closeRootNow(t, pool, "close-accepted", restingParent); result.Refusal != nil {
			t.Fatalf("the close once the child is in icebox = %+v, want it accepted", result.Refusal)
		}
		if got := phaseOf(t, pool, restingParent); got != phase.Done {
			t.Fatalf("P = %s after the close, want done", got)
		}
	})

	t.Run("unfinished work beneath the parent is reported before its open Dispatch children", func(t *testing.T) {
		pool := migratedPool(t)
		engine := testEngine(nil)
		seedAcceptingAncestor(t, pool)
		seedBeneath(t, pool, restingMember, restingParent, restingParent, phase.Implementing, "in_progress")
		seedMirrorChild(t, pool, restingOpenChild, "in_progress", restingParent)
		seedOwnTreeChild(t, pool)

		message := refusedWith(t, signOffNow(t, pool, "signoff-beneath", restingParent), signOffChildInWorkflow, restingMember)
		if strings.Contains(message, restingOpenChild) || strings.Contains(message, restingOwnChild) {
			t.Fatalf("the refusal %q names the holds that come after the first", message)
		}
		standsAgainAt(t, pool, restingMember, phase.Done, "done")

		refusedWith(t, signOffNow(t, pool, "signoff-open-two", restingParent), signOffChildOpen, restingOpenChild, restingOwnChild)
		closeIssue(t, pool, engine, restingOpenChild, restingParent, "done", 20)

		message = refusedWith(t, signOffNow(t, pool, "signoff-open", restingParent), signOffChildOpen, "LEGION-301 (in_progress)")
		if strings.Contains(message, restingOpenChild) {
			t.Fatalf("the refusal %q names %s, which is done", message, restingOpenChild)
		}
		closeIssue(t, pool, engine, restingOwnChild, restingParent, "done", 2)

		if result := signOffNow(t, pool, "signoff-accepted", restingParent); result.Refusal != nil {
			t.Fatalf("the sign-off once nothing holds it = %+v, want it accepted", result.Refusal)
		}
		if got := phaseOf(t, pool, restingParent); got != phase.Retro {
			t.Fatalf("P = %s after the sign-off, want retro", got)
		}
	})
}
