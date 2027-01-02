package workflow

import (
	"context"
	"slices"
	"strings"
	"testing"

	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgxpool"

	"github.com/cybermonklabs/legion/packages/daemon/internal/claim"
	"github.com/cybermonklabs/legion/packages/daemon/internal/config"
	"github.com/cybermonklabs/legion/packages/daemon/internal/intake"
	"github.com/cybermonklabs/legion/packages/daemon/internal/phase"
	"github.com/cybermonklabs/legion/packages/daemon/internal/record"
	"github.com/cybermonklabs/legion/packages/daemon/internal/testpg"
)

const (
	restingOwnChild = "LEGION-301"
	restingCarried  = "LEGION-302"
	restingNeverLet = "LEGION-303"
	restingMember   = "LEGION-101"
)

func restingBasis() *record.GateBasis {
	basis := approvedBasis()
	basis.Serves = []string{"dispatch://LEGION-100/spec#b-p2@v3"}
	return basis
}

const restingReturn = "Unless the pull request of LEGION-100 has merged, the next admission pass moves it to awaiting_children, and once no child under it is open it goes back by itself to the start it held, a held acceptance as testing; otherwise sign off again. "

func seedAcceptingAncestor(t *testing.T, pool *pgxpool.Pool) {
	t.Helper()
	seedAt(t, pool, record.Issue{Key: basisAncestor, Repo: "sjawhar/legion", DefaultBranch: "main", GitHubRepo: "sjawhar/legion",
		Tree: basisAncestor, Project: "LEGION", Title: "ancestor", Phase: phase.Accepting, Generation: 1, Status: "needs_review", Rank: "T",
		HandedOver: true, LastDispatchSeq: 1}, phase.Accepting)
	seedTreeLifecycle(t, pool, basisAncestor)
	seedPR(t, pool, record.PullRequest{State: record.PullRequestOpen, Issue: basisAncestor, Repo: "sjawhar/legion", Number: 41,
		Branch: "legion/" + basisAncestor, HeadSHA: "head", CheckedHead: "head", CheckRuns: []record.AttemptRun{{Name: acceptingCheck, ID: 1}}, Failing: []string{}})
	seedPhase(t, pool, record.PhaseRow{Issue: basisAncestor, Role: claim.RoleImplementer, Claim: "implement-claim", HandoffCommit: "implement-1"})
	seedPhase(t, pool, record.PhaseRow{Issue: basisAncestor, Role: claim.RoleReviewer, Claim: "review-claim", HandoffRecord: "review-1", HandoffVersion: 1,
		Summary: "reviewed", Decision: &record.ReviewDecision{State: "approved", Head: "head"}})
}

func registerResting(t *testing.T, pool *pgxpool.Pool, apply func(string, intake.Fact) intake.Result) {
	t.Helper()
	seedGatedTree(t, pool)
	apply("register-on-basis", onBasis(restingBasis(), 6))
	if gate := gatesOf(t, pool, gatedRoot)[record.DesignStepSpec]; !gate.OnBasis() || !slices.Equal(gate.RestsOn, []string{basisAncestor}) {
		t.Fatalf("R's spec step = %#v, want it open on P's approval and resting on %s", gate, basisAncestor)
	}
	standsAgainAt(t, pool, gatedRoot, phase.Implementing, "in_progress")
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

func seedOwnApprovalChild(t *testing.T, pool *pgxpool.Pool) {
	t.Helper()
	seedAt(t, pool, record.Issue{Key: restingOwnChild, Repo: "sjawhar/legion", DefaultBranch: "main", GitHubRepo: "sjawhar/legion",
		Tree: restingOwnChild, Project: "LEGION", Title: restingOwnChild, Phase: phase.Implementing, Generation: 1, Status: "in_progress", Rank: "S",
		HandedOver: true, LastDispatchSeq: 1}, phase.Implementing)
	seedGate(t, pool, record.DesignGate{Issue: restingOwnChild, ArtifactID: "artifact-301", LatestVersion: 2, ApprovedVersion: new(2),
		ApprovedMark: record.EventMark{Seq: 3, At: basisApprovedAt}})
	seedMirrorChild(t, pool, restingOwnChild, "in_progress", basisAncestor)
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
		testEngine(config.DesignGateRootIssues, nil), admissionStub{})
	if err != nil {
		t.Fatalf("apply %s: %v", id, err)
	}
	return result
}

func lastCatchUpReason(t *testing.T, pool *pgxpool.Pool) string {
	t.Helper()
	reason := ""
	for _, payload := range noticeRows(t, pool) {
		if notice, ok := payload.(record.Notice); ok && notice.Kind == "catch-up" {
			reason = notice.Reason
		}
	}
	return reason
}

func TestASignOffCountsADispatchChildInIceboxClosed(t *testing.T) {
	t.Parallel()
	t.Run("control: a Dispatch child in icebox holds no sign-off, as at main", func(t *testing.T) {
		pool := migratedPool(t)
		seedAcceptingAncestor(t, pool)
		seedMirrorChild(t, pool, restingNeverLet, "backlog", basisAncestor)
		refusedWith(t, signOffNow(t, pool, "signoff-over-backlog", basisAncestor), "SIGNOFF_CHILD_OPEN", "LEGION-303 (backlog)")

		mirrorChild(t, pool, restingNeverLet, basisAncestor, "icebox", 2)
		if result := signOffNow(t, pool, "signoff-over-icebox", basisAncestor); result.Refusal != nil {
			t.Fatalf("the sign-off with LEGION-303 in icebox = %+v, want it accepted: an ordinary acceptance counts icebox closed, and only the close counts it open", result.Refusal)
		}
		if got := phaseOf(t, pool, basisAncestor); got != phase.Retro {
			t.Fatalf("P = %s after the sign-off, want retro", got)
		}
	})
}
