package workflow

import (
	"context"
	"slices"
	"strings"
	"testing"

	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgxpool"

	"github.com/sjawhar/legion/daemon/internal/claim"
	"github.com/sjawhar/legion/daemon/internal/config"
	"github.com/sjawhar/legion/daemon/internal/intake"
	"github.com/sjawhar/legion/daemon/internal/phase"
	"github.com/sjawhar/legion/daemon/internal/record"
	"github.com/sjawhar/legion/daemon/internal/testpg"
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
<<<<<<< HEAD
||||||| merged common ancestors

func TestSignOffAndCloseReadRealChildrenNotDesignBases(t *testing.T) {
	t.Parallel()
	t.Run("a separate root on the basis holds neither sign-off nor post-merge close", func(t *testing.T) {
		pool := migratedPool(t)
		engine := testEngine(config.DesignGateRootIssues, nil)
		seedAcceptingAncestor(t, pool)
		registerResting(t, pool, applyFacts(t, pool, engine))

		if result := signOffNow(t, pool, "signoff-accepted", basisAncestor); result.Refusal != nil {
			t.Fatalf("the sign-off while the other root runs = %+v, want it accepted", result.Refusal)
		}
		if got := phaseOf(t, pool, basisAncestor); got != phase.Retro {
			t.Fatalf("P = %s after the accepted sign-off, want retro", got)
		}

		standsAgainAt(t, pool, basisAncestor, phase.Merging, "retro")
		applyRefusingNothing(t, pool, engine, intake.PullRequestMerged{Repo: "sjawhar/legion", Number: 41, MergeSHA: "merge-41"})
		if got := phaseOf(t, pool, basisAncestor); got != phase.Verifying {
			t.Fatalf("P = %s after its merge, want verifying: the merge stands it there as any merge does", got)
		}
		entered := engine.now()
		closed := entered
		seedRecord(t, pool, func(tx pgx.Tx) error {
			return record.NewStore().PutProductionCheck(t.Context(), tx, record.ProductionCheck{Issue: basisAncestor, Project: "LEGION",
				Tree: basisAncestor, Repo: "sjawhar/legion", Number: 41, MergeSHA: "merge-41", OpenedAt: entered, BoundAt: entered.Add(48 * time.Hour),
				Role: claim.RoleTester, Looks: 1, Generation: 1, ClosedAt: &closed, Outcome: record.CheckRecorded})
		})
		applyRefusingNothing(t, pool, engine, intake.CloseChecksRead{Issue: basisAncestor, Generation: 1, ReadAt: entered.Add(time.Minute),
			Answer: &record.CheckReadAnswer{Results: dispatch.IssueResults{Issue: basisAncestor}}})
		if got := phaseOf(t, pool, basisAncestor); got != phase.Done {
			t.Fatalf("P = %s after the read of its checks, want done: nothing of R holds its close", got)
		}
	})

	t.Run("a resting root on the backlog holds nothing", func(t *testing.T) {
		pool := migratedPool(t)
		engine := testEngine(config.DesignGateRootIssues, nil)
		seedAcceptingAncestor(t, pool)
		registerResting(t, pool, applyFacts(t, pool, engine))

		closeIssue(t, pool, engine, gatedRoot, "", "backlog", 20)
		if result := signOffNow(t, pool, "signoff-accepted", basisAncestor); result.Refusal != nil {
			t.Fatalf("the sign-off with R on the backlog = %+v, want it accepted", result.Refusal)
		}
		if got := phaseOf(t, pool, basisAncestor); got != phase.Retro {
			t.Fatalf("P = %s after the sign-off, want retro", got)
		}
	})

	t.Run("a Dispatch child on its own approval holds the sign-off as an open child", func(t *testing.T) {
		pool := migratedPool(t)
		engine := testEngine(config.DesignGateRootIssues, nil)
		seedAcceptingAncestor(t, pool)
		seedOwnApprovalChild(t, pool)

		message := refusedWith(t, signOffNow(t, pool, "signoff-held", basisAncestor), signOffChildOpen, "LEGION-301 (in_progress)")
		if want := "LEGION-100 is not accepted while these Dispatch children of it are open: LEGION-301 (in_progress). " +
			"A parent is accepted after its children, a child that runs as a tree of its own included: run each one to done, releasing one that was never released. " +
			"A child of another project is not yours to release or end: it runs as the top of a tree of its own, in its own project, " +
			"once it has the legion label, and its own architect or a person moves it. " +
			restingReturn +
			"A child that runs as a tree of its own is moved by its own architect or a person. " +
			endChildrenFirst("acceptance"); message != want {
			t.Fatalf("the refusal = %q, want %q", message, want)
		}

		closeIssue(t, pool, engine, restingOwnChild, basisAncestor, "done", 2)
		if result := signOffNow(t, pool, "signoff-accepted", basisAncestor); result.Refusal != nil {
			t.Fatalf("the sign-off once S is done = %+v, want it accepted", result.Refusal)
		}
		if got := phaseOf(t, pool, basisAncestor); got != phase.Retro {
			t.Fatalf("P = %s after the sign-off, want retro", got)
		}
	})

	t.Run("a step carried to a handed-over root does not hold the sign-off", func(t *testing.T) {
		pool := migratedPool(t)
		engine := testEngine(config.DesignGateRootIssues, nil)
		seedAcceptingAncestor(t, pool)
		registerResting(t, pool, applyFacts(t, pool, engine))
		closeIssue(t, pool, engine, gatedRoot, "", "done", 20)
		seedAt(t, pool, record.Issue{Key: restingCarried, Repo: "sjawhar/legion", DefaultBranch: "main", GitHubRepo: "sjawhar/legion",
			Tree: restingCarried, Project: "LEGION", Title: restingCarried, Phase: phase.Implementing, Generation: 2, Status: "in_progress", Rank: "C",
			HandedOver: true, LastDispatchSeq: 2}, phase.Implementing)
		carried := gatesOf(t, pool, gatedRoot)[record.DesignStepSpec]
		carried.Issue = restingCarried
		seedGate(t, pool, carried)

		if result := signOffNow(t, pool, "signoff-accepted", basisAncestor); result.Refusal != nil {
			t.Fatalf("the sign-off while the carried root runs = %+v, want it accepted", result.Refusal)
		}
	})

	t.Run("a new version closes the other root's gate, not the ancestor's acceptance", func(t *testing.T) {
		pool := migratedPool(t)
		engine := testEngine(config.DesignGateRootIssues, nil)
		apply := applyFacts(t, pool, engine)
		seedAcceptingAncestor(t, pool)
		registerResting(t, pool, apply)

		apply("root-v5", intake.DispatchArtifact{Key: gatedRoot, ArtifactID: gateDoc, Kind: intake.DispatchArtifactVersion, Version: 5, Mark: askSeq(9)})
		if gate := gatesOf(t, pool, gatedRoot)[record.DesignStepSpec]; record.GateOpen(gate) || gate.Basis != nil || !slices.Equal(gate.RestsOn, []string{basisAncestor}) {
			t.Fatalf("R's spec step after version 5 = %#v, want it closed with no basis, still resting on %s", gate, basisAncestor)
		}
		mustTake(t, "sign off while the other root's gate is closed", signOffNow(t, pool, "signoff", basisAncestor))
	})

	t.Run("unfinished work beneath the parent is reported before its open Dispatch children", func(t *testing.T) {
		pool := migratedPool(t)
		engine := testEngine(config.DesignGateRootIssues, nil)
		seedAcceptingAncestor(t, pool)
		seedBeneath(t, pool, restingMember, basisAncestor, basisAncestor, phase.Implementing, "in_progress")
		registerResting(t, pool, applyFacts(t, pool, engine))
		seedMirrorChild(t, pool, gatedRoot, "in_progress", basisAncestor)
		seedOwnApprovalChild(t, pool)

		message := refusedWith(t, signOffNow(t, pool, "signoff-beneath", basisAncestor), signOffChildInWorkflow, restingMember)
		if strings.Contains(message, gatedRoot) || strings.Contains(message, restingOwnChild) {
			t.Fatalf("the refusal %q names the holds that come after the first", message)
		}
		standsAgainAt(t, pool, restingMember, phase.Done, "done")

		refusedWith(t, signOffNow(t, pool, "signoff-open-two", basisAncestor), signOffChildOpen, gatedRoot, restingOwnChild)
		closeIssue(t, pool, engine, gatedRoot, basisAncestor, "done", 20)

		message = refusedWith(t, signOffNow(t, pool, "signoff-open", basisAncestor), signOffChildOpen, "LEGION-301 (in_progress)")
		if strings.Contains(message, gatedRoot) {
			t.Fatalf("the refusal %q names R, which is done", message)
		}
		closeIssue(t, pool, engine, restingOwnChild, basisAncestor, "done", 2)

		if result := signOffNow(t, pool, "signoff-accepted", basisAncestor); result.Refusal != nil {
			t.Fatalf("the sign-off once nothing holds it = %+v, want it accepted", result.Refusal)
		}
		if got := phaseOf(t, pool, basisAncestor); got != phase.Retro {
			t.Fatalf("P = %s after the sign-off, want retro", got)
		}
	})

	t.Run("the ancestor's start does not name a separate root's work", func(t *testing.T) {
		pool := migratedPool(t)
		engine := testEngine(config.DesignGateRootIssues, nil)
		registerResting(t, pool, applyFacts(t, pool, engine))
		if got := noticesOfKind(t, pool, basisAncestor, "resting-root"); len(got) != 0 {
			t.Fatalf("resting-root notices = %#v, want none for an ancestor the daemon does not record", got)
		}

		ancestor := record.Issue{Key: basisAncestor, Repo: "sjawhar/legion", DefaultBranch: "main", GitHubRepo: "sjawhar/legion",
			Tree: basisAncestor, Project: "LEGION", Title: "ancestor", Phase: phase.Admitted, Generation: 1, Status: "in_progress", Rank: "T",
			HandedOver: true, LastDispatchSeq: 1}
		seedIssue(t, pool, ancestor)
		seedRecord(t, pool, func(tx pgx.Tx) error { return engine.StartArchitect(t.Context(), tx, ancestor) })
		start := architectStartOf(t, pool, basisAncestor)
		fresh := ArchitectStartTask(ArchitectStart{Root: ancestor, Gate: record.TreeGate{Steps: engine.GatedSteps()}})
		if start.Task != fresh || start.Kept != nil || start.Entry == 0 {
			t.Fatalf("P's start = task %q naming %#v at entry %d, want %q naming no decision, at the entry it raised", start.Task, start.Kept, start.Entry, fresh)
		}

		var narrowed string
		seedRecord(t, pool, func(tx pgx.Tx) error {
			read, err := ArchitectStartOf(t.Context(), tx, engine.store, engine.RepositoryRenames(), engine.GatedSteps(), ancestor)
			narrowed = NarrowRootTask(read, start.Entry, "")
			return err
		})
		if narrowed != start.Task {
			t.Fatalf("P's held task narrowed of every decision = %q, want its normal task %q", narrowed, start.Task)
		}
	})

	t.Run("the ancestor's catch-up does not name a separate root's work", func(t *testing.T) {
		pool := migratedPool(t)
		engine := testEngine(config.DesignGateRootIssues, nil)
		seedLiveAncestor(t, pool)
		registerResting(t, pool, applyFacts(t, pool, engine))
		if got := noticesOfKind(t, pool, basisAncestor, "resting-root"); len(got) != 0 {
			t.Fatalf("obsolete resting-root notices = %#v, want none", got)
		}

		claimReady(t, pool, engine, basisAncestor, claim.RoleArchitect, 1)
		want := "the tree of LEGION-100 at generation 1 as the daemon records it now; start or resume it as your role says"
		if got := lastCatchUpReason(t, pool); got != want {
			t.Fatalf("P's catch-up reason = %q, want %q", got, want)
		}
	})
}
=======

func TestSignOffAndCloseReadRealChildrenNotDesignBases(t *testing.T) {
	t.Parallel()
	t.Run("a separate root on the basis holds neither sign-off nor post-merge close", func(t *testing.T) {
		pool := migratedPool(t)
		engine := testEngine(config.DesignGateRootIssues, nil)
		seedAcceptingAncestor(t, pool)
		registerResting(t, pool, applyFacts(t, pool, engine))

		if result := signOffNow(t, pool, "signoff-accepted", basisAncestor); result.Refusal != nil {
			t.Fatalf("the sign-off while the other root runs = %+v, want it accepted", result.Refusal)
		}
		if got := phaseOf(t, pool, basisAncestor); got != phase.Retro {
			t.Fatalf("P = %s after the accepted sign-off, want retro", got)
		}

		standsAgainAt(t, pool, basisAncestor, phase.Merging, "retro")
		applyRefusingNothing(t, pool, engine, intake.PullRequestMerged{Repo: "sjawhar/legion", Number: 41, MergeSHA: "merge-41"})
		if got := phaseOf(t, pool, basisAncestor); got != phase.Verifying {
			t.Fatalf("P = %s after its merge, want verifying: the merge stands it there as any merge does", got)
		}
		entered := engine.now()
		closed := entered
		seedRecord(t, pool, func(tx pgx.Tx) error {
			return record.NewStore().PutProductionCheck(t.Context(), tx, record.ProductionCheck{Issue: basisAncestor, Project: "LEGION",
				Tree: basisAncestor, Repo: "sjawhar/legion", Number: 41, MergeSHA: "merge-41", OpenedAt: entered, BoundAt: entered.Add(48 * time.Hour),
				Role: claim.RoleTester, Looks: 1, Generation: 1, ClosedAt: &closed, Outcome: record.CheckRecorded})
		})
		applyRefusingNothing(t, pool, engine, intake.CloseChecksRead{Issue: basisAncestor, Generation: 1, ReadAt: entered.Add(time.Minute),
			Answer: &record.CheckReadAnswer{Results: dispatch.IssueResults{Issue: basisAncestor}}})
		if got := phaseOf(t, pool, basisAncestor); got != phase.Done {
			t.Fatalf("P = %s after the read of its checks, want done: nothing of R holds its close", got)
		}
	})

	t.Run("a resting root on the backlog holds nothing", func(t *testing.T) {
		pool := migratedPool(t)
		engine := testEngine(config.DesignGateRootIssues, nil)
		seedAcceptingAncestor(t, pool)
		registerResting(t, pool, applyFacts(t, pool, engine))

		closeIssue(t, pool, engine, gatedRoot, "", "backlog", 20)
		if result := signOffNow(t, pool, "signoff-accepted", basisAncestor); result.Refusal != nil {
			t.Fatalf("the sign-off with R on the backlog = %+v, want it accepted", result.Refusal)
		}
		if got := phaseOf(t, pool, basisAncestor); got != phase.Retro {
			t.Fatalf("P = %s after the sign-off, want retro", got)
		}
	})

	t.Run("a Dispatch child on its own approval holds the sign-off as an open child", func(t *testing.T) {
		pool := migratedPool(t)
		engine := testEngine(config.DesignGateRootIssues, nil)
		seedAcceptingAncestor(t, pool)
		seedOwnApprovalChild(t, pool)

		message := refusedWith(t, signOffNow(t, pool, "signoff-held", basisAncestor), "SIGNOFF_CHILD_OPEN", "LEGION-301 (in_progress)")
		if want := "LEGION-100 is not accepted while these Dispatch children of it are open: LEGION-301 (in_progress). " +
			"A parent is accepted after its children, a child that runs as a tree of its own included: run each one to done, releasing one that was never released. " +
			"A child of another project is not yours to release or end: it runs as the top of a tree of its own, in its own project, " +
			"once it has the legion label, and its own architect or a person moves it. " +
			restingReturn +
			"A child that runs as a tree of its own is moved by its own architect or a person. " +
			endChildrenFirst("acceptance"); message != want {
			t.Fatalf("the refusal = %q, want %q", message, want)
		}

		closeIssue(t, pool, engine, restingOwnChild, basisAncestor, "done", 2)
		if result := signOffNow(t, pool, "signoff-accepted", basisAncestor); result.Refusal != nil {
			t.Fatalf("the sign-off once S is done = %+v, want it accepted", result.Refusal)
		}
		if got := phaseOf(t, pool, basisAncestor); got != phase.Retro {
			t.Fatalf("P = %s after the sign-off, want retro", got)
		}
	})

	t.Run("a step carried to a handed-over root does not hold the sign-off", func(t *testing.T) {
		pool := migratedPool(t)
		engine := testEngine(config.DesignGateRootIssues, nil)
		seedAcceptingAncestor(t, pool)
		registerResting(t, pool, applyFacts(t, pool, engine))
		closeIssue(t, pool, engine, gatedRoot, "", "done", 20)
		seedAt(t, pool, record.Issue{Key: restingCarried, Repo: "sjawhar/legion", DefaultBranch: "main", GitHubRepo: "sjawhar/legion",
			Tree: restingCarried, Project: "LEGION", Title: restingCarried, Phase: phase.Implementing, Generation: 2, Status: "in_progress", Rank: "C",
			HandedOver: true, LastDispatchSeq: 2}, phase.Implementing)
		carried := gatesOf(t, pool, gatedRoot)[record.DesignStepSpec]
		carried.Issue = restingCarried
		seedGate(t, pool, carried)

		if result := signOffNow(t, pool, "signoff-accepted", basisAncestor); result.Refusal != nil {
			t.Fatalf("the sign-off while the carried root runs = %+v, want it accepted", result.Refusal)
		}
	})

	t.Run("a new version closes the other root's gate, not the ancestor's acceptance", func(t *testing.T) {
		pool := migratedPool(t)
		engine := testEngine(config.DesignGateRootIssues, nil)
		apply := applyFacts(t, pool, engine)
		seedAcceptingAncestor(t, pool)
		registerResting(t, pool, apply)

		apply("root-v5", intake.DispatchArtifact{Key: gatedRoot, ArtifactID: gateDoc, Kind: intake.DispatchArtifactVersion, Version: 5, Mark: askSeq(9)})
		if gate := gatesOf(t, pool, gatedRoot)[record.DesignStepSpec]; record.GateOpen(gate) || gate.Basis != nil || !slices.Equal(gate.RestsOn, []string{basisAncestor}) {
			t.Fatalf("R's spec step after version 5 = %#v, want it closed with no basis, still resting on %s", gate, basisAncestor)
		}
		mustTake(t, "sign off while the other root's gate is closed", signOffNow(t, pool, "signoff", basisAncestor))
	})

	t.Run("unfinished work beneath the parent is reported before its open Dispatch children", func(t *testing.T) {
		pool := migratedPool(t)
		engine := testEngine(config.DesignGateRootIssues, nil)
		seedAcceptingAncestor(t, pool)
		seedBeneath(t, pool, restingMember, basisAncestor, basisAncestor, phase.Implementing, "in_progress")
		registerResting(t, pool, applyFacts(t, pool, engine))
		seedMirrorChild(t, pool, gatedRoot, "in_progress", basisAncestor)
		seedOwnApprovalChild(t, pool)

		message := refusedWith(t, signOffNow(t, pool, "signoff-beneath", basisAncestor), "SIGNOFF_CHILD_IN_WORKFLOW", restingMember)
		if strings.Contains(message, gatedRoot) || strings.Contains(message, restingOwnChild) {
			t.Fatalf("the refusal %q names the holds that come after the first", message)
		}
		standsAgainAt(t, pool, restingMember, phase.Done, "done")

		refusedWith(t, signOffNow(t, pool, "signoff-open-two", basisAncestor), "SIGNOFF_CHILD_OPEN", gatedRoot, restingOwnChild)
		closeIssue(t, pool, engine, gatedRoot, basisAncestor, "done", 20)

		message = refusedWith(t, signOffNow(t, pool, "signoff-open", basisAncestor), "SIGNOFF_CHILD_OPEN", "LEGION-301 (in_progress)")
		if strings.Contains(message, gatedRoot) {
			t.Fatalf("the refusal %q names R, which is done", message)
		}
		closeIssue(t, pool, engine, restingOwnChild, basisAncestor, "done", 2)

		if result := signOffNow(t, pool, "signoff-accepted", basisAncestor); result.Refusal != nil {
			t.Fatalf("the sign-off once nothing holds it = %+v, want it accepted", result.Refusal)
		}
		if got := phaseOf(t, pool, basisAncestor); got != phase.Retro {
			t.Fatalf("P = %s after the sign-off, want retro", got)
		}
	})

	t.Run("the ancestor's start does not name a separate root's work", func(t *testing.T) {
		pool := migratedPool(t)
		engine := testEngine(config.DesignGateRootIssues, nil)
		registerResting(t, pool, applyFacts(t, pool, engine))
		if got := noticesOfKind(t, pool, basisAncestor, "resting-root"); len(got) != 0 {
			t.Fatalf("resting-root notices = %#v, want none for an ancestor the daemon does not record", got)
		}

		ancestor := record.Issue{Key: basisAncestor, Repo: "sjawhar/legion", DefaultBranch: "main", GitHubRepo: "sjawhar/legion",
			Tree: basisAncestor, Project: "LEGION", Title: "ancestor", Phase: phase.Admitted, Generation: 1, Status: "in_progress", Rank: "T",
			HandedOver: true, LastDispatchSeq: 1}
		seedIssue(t, pool, ancestor)
		seedRecord(t, pool, func(tx pgx.Tx) error { return engine.StartArchitect(t.Context(), tx, ancestor) })
		start := architectStartOf(t, pool, basisAncestor)
		fresh := ArchitectStartTask(ArchitectStart{Root: ancestor, Gate: record.TreeGate{Steps: engine.GatedSteps()}})
		if start.Task != fresh || start.Kept != nil || start.Entry == 0 {
			t.Fatalf("P's start = task %q naming %#v at entry %d, want %q naming no decision, at the entry it raised", start.Task, start.Kept, start.Entry, fresh)
		}

		var narrowed string
		seedRecord(t, pool, func(tx pgx.Tx) error {
			read, err := ArchitectStartOf(t.Context(), tx, engine.store, engine.RepositoryRenames(), engine.GatedSteps(), ancestor)
			narrowed = NarrowRootTask(read, start.Entry, "")
			return err
		})
		if narrowed != start.Task {
			t.Fatalf("P's held task narrowed of every decision = %q, want its normal task %q", narrowed, start.Task)
		}
	})

	t.Run("the ancestor's catch-up does not name a separate root's work", func(t *testing.T) {
		pool := migratedPool(t)
		engine := testEngine(config.DesignGateRootIssues, nil)
		seedLiveAncestor(t, pool)
		registerResting(t, pool, applyFacts(t, pool, engine))
		if got := noticesOfKind(t, pool, basisAncestor, "resting-root"); len(got) != 0 {
			t.Fatalf("obsolete resting-root notices = %#v, want none", got)
		}

		claimReady(t, pool, engine, basisAncestor, claim.RoleArchitect, 1)
		want := "the tree of LEGION-100 at generation 1 as the daemon records it now; start or resume it as your role says"
		if got := lastCatchUpReason(t, pool); got != want {
			t.Fatalf("P's catch-up reason = %q, want %q", got, want)
		}
	})
}
>>>>>>> d4c493a1
