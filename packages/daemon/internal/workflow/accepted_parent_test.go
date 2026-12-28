package workflow

import (
	"context"
	"strings"
	"testing"
	"time"

	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgxpool"

	"github.com/sjawhar/legion/daemon/internal/claim"
	"github.com/sjawhar/legion/daemon/internal/config"
	"github.com/sjawhar/legion/daemon/internal/intake"
	"github.com/sjawhar/legion/daemon/internal/phase"
	"github.com/sjawhar/legion/daemon/internal/record"
	"github.com/sjawhar/legion/daemon/internal/testpg"
)

func seedBeneath(t *testing.T, pool *pgxpool.Pool, key, tree, parent string, at phase.Phase, status string) {
	t.Helper()
	above := parent
	seedAt(t, pool, record.Issue{Key: key, Repo: "sjawhar/legion", DefaultBranch: "main", GitHubRepo: "sjawhar/legion",
		Tree: tree, Project: "LEGION", Title: key, Parent: &above, Phase: at, Generation: 1, Status: status, Rank: key}, at)
}

func signOffNow(t *testing.T, pool *pgxpool.Pool, id, key string) intake.Result {
	t.Helper()
	engine := testEngine(config.DesignGateRootIssues, nil)
	result, err := intake.ApplyFact(context.Background(), testpg.ForProject(pool), "api", id, rootsSignOff(t, pool, engine, key), engine, admissionStub{})
	if err != nil {
		t.Fatalf("apply %s: %v", id, err)
	}
	return result
}

func TestSignOffIsRefusedWhileAnIssueBeneathIsInTheWorkflow(t *testing.T) {
	t.Parallel()
	pool := migratedPool(t)
	seedAccepting(t, pool)
	seedBeneath(t, pool, "LEGION-209", "LEGION-208", "LEGION-208", phase.Implementing, "in_progress")
	seedBeneath(t, pool, "LEGION-210", "LEGION-208", "LEGION-208", phase.Testing, "testing")
	seedBeneath(t, pool, "LEGION-211", "LEGION-208", "LEGION-208", phase.Done, "done")

	result := signOffNow(t, pool, "signoff-held", "LEGION-208")
	if result.Refusal == nil || result.Refusal.Status != 409 || result.Refusal.Code != "SIGNOFF_CHILD_IN_WORKFLOW" {
		t.Fatalf("sign-off with two issues beneath = %+v, want 409 SIGNOFF_CHILD_IN_WORKFLOW", result.Refusal)
	}
	for _, want := range []string{"LEGION-209", "LEGION-210"} {
		if !strings.Contains(result.Refusal.Message, want) {
			t.Fatalf("refusal %q does not name %s", result.Refusal.Message, want)
		}
	}
	if strings.Contains(result.Refusal.Message, "LEGION-211") {
		t.Fatalf("refusal %q names LEGION-211, which is done and holds nothing", result.Refusal.Message)
	}
	assertPhase(t, pool, phase.Accepting)

	leave(t, pool, "LEGION-209", phase.Done, "done")
	if result := signOffNow(t, pool, "signoff-one-left", "LEGION-208"); result.Refusal == nil || result.Refusal.Code != "SIGNOFF_CHILD_IN_WORKFLOW" {
		t.Fatalf("sign-off with one issue still beneath = %+v, want it refused again", result.Refusal)
	}
	leave(t, pool, "LEGION-210", phase.Admitted, "backlog")
	if result := signOffNow(t, pool, "signoff-accepted", "LEGION-208"); result.Refusal != nil {
		t.Fatalf("sign-off once the last issue beneath left = %+v, want it accepted", result.Refusal)
	}
	assertPhase(t, pool, phase.Retro)
}

func TestTheSignOffAndCloseJudgementsReadTheirFactsRefusalsReadOnly(t *testing.T) {
	t.Parallel()
	pool := migratedPool(t)
	seedAccepting(t, pool)
	seedBeneath(t, pool, "LEGION-209", "LEGION-208", "LEGION-208", phase.Implementing, "in_progress")
	engine := testEngine(config.DesignGateRootIssues, nil)
	signOffJudged := func(fact intake.SignOff) (*intake.Refusal, bool) {
		t.Helper()
		var refusal *intake.Refusal
		var accepts bool
		if err := pgx.BeginTxFunc(context.Background(), pool, pgx.TxOptions{AccessMode: pgx.ReadOnly}, func(tx pgx.Tx) error {
			var err error
			refusal, accepts, err = engine.SignOffRefusal(context.Background(), tx, fact)
			return err
		}); err != nil {
			t.Fatalf("judge the sign-off of %s read-only: %v", fact.Issue, err)
		}
		return refusal, accepts
	}
	closeJudged := func(fact intake.CloseRoot) *intake.Refusal {
		t.Helper()
		var refusal *intake.Refusal
		if err := pgx.BeginTxFunc(context.Background(), pool, pgx.TxOptions{AccessMode: pgx.ReadOnly}, func(tx pgx.Tx) error {
			var err error
			refusal, err = engine.CloseRootRefusal(context.Background(), tx, fact)
			return err
		}); err != nil {
			t.Fatalf("judge the close of %s read-only: %v", fact.Issue, err)
		}
		return refusal
	}
	rootsClose := func(key string) intake.CloseRoot {
		t.Helper()
		by, generation, _ := treeArchitectsRead(t, pool, engine, key)
		return intake.CloseRoot{Issue: key, Reason: "moot", By: by, Generation: generation}
	}

	if refusal, _ := signOffJudged(rootsSignOff(t, pool, engine, "LEGION-208")); refusal == nil || refusal.Code != "SIGNOFF_CHILD_IN_WORKFLOW" || !strings.Contains(refusal.Message, "LEGION-209") {
		t.Fatalf("the sign-off judgement with LEGION-209 beneath = %+v, want SIGNOFF_CHILD_IN_WORKFLOW naming it", refusal)
	}
	if refusal := closeJudged(rootsClose("LEGION-208")); refusal == nil || refusal.Code != "CLOSE_AFTER_PHASE_STARTED" {
		t.Fatalf("the close judgement of a root in accepting = %+v, want CLOSE_AFTER_PHASE_STARTED", refusal)
	}
	if refusal, _ := signOffJudged(rootsSignOff(t, pool, engine, "LEGION-209")); refusal == nil || refusal.Code != "SIGNOFF_OUTSIDE_ACCEPTING" {
		t.Fatalf("the sign-off judgement of an issue in implementing = %+v, want SIGNOFF_OUTSIDE_ACCEPTING", refusal)
	}
	if refusal, accepts := signOffJudged(intake.SignOff{Issue: "LEGION-999"}); refusal != nil || !accepts {
		t.Fatalf("the sign-off judgement of an issue the daemon does not record = %+v, accepts %v; want none, and the write left to the fact", refusal, accepts)
	}
	assertPhase(t, pool, phase.Accepting)
	leave(t, pool, "LEGION-209", phase.Done, "done")
	if refusal, accepts := signOffJudged(rootsSignOff(t, pool, engine, "LEGION-208")); refusal != nil || !accepts {
		t.Fatalf("the sign-off judgement once the issue beneath left = %+v, accepts %v; want none, and the sign-off accepting the issue", refusal, accepts)
	}
	if result := signOffNow(t, pool, "signoff-judged", "LEGION-208"); result.Refusal != nil {
		t.Fatalf("the sign-off the judgement takes = %+v, want it taken", result.Refusal)
	}
	assertPhase(t, pool, phase.Retro)
}

func TestTheAcceptanceJudgementsMeetTheRequestFences(t *testing.T) {
	t.Parallel()
	pool := migratedPool(t)
	seedAccepting(t, pool)
	engine := testEngine(config.DesignGateRootIssues, nil)
	signOff := rootsSignOff(t, pool, engine, "LEGION-208")
	judged := func(fact intake.Fact) *intake.Refusal {
		t.Helper()
		var refusal *intake.Refusal
		if err := pgx.BeginTxFunc(context.Background(), pool, pgx.TxOptions{AccessMode: pgx.ReadOnly}, func(tx pgx.Tx) error {
			var err error
			switch fact := fact.(type) {
			case intake.SignOff:
				refusal, _, err = engine.SignOffRefusal(context.Background(), tx, fact)
			case intake.CloseRoot:
				refusal, err = engine.CloseRootRefusal(context.Background(), tx, fact)
			}
			return err
		}); err != nil {
			t.Fatalf("judge %T read-only: %v", fact, err)
		}
		return refusal
	}
	stranger := claim.Token(treeRoleToken(t, "LEGION-300", claim.RoleArchitect))
	for _, tc := range []struct {
		name string
		fact intake.Fact
		code string
	}{
		{name: "a sign-off by an architect of another tree", fact: intake.SignOff{Issue: "LEGION-208", By: stranger, Generation: signOff.Generation, Entry: signOff.Entry}, code: "ISSUE_OUTSIDE_TREE"},
		{name: "a sign-off on a generation the issue left", fact: intake.SignOff{Issue: "LEGION-208", By: signOff.By, Generation: signOff.Generation + 1, Entry: signOff.Entry}, code: "SIGNOFF_STALE_GENERATION"},
		{name: "a sign-off on a run that no longer stands", fact: intake.SignOff{Issue: "LEGION-208", By: signOff.By, Generation: signOff.Generation,
			Entry: record.StepEntry{Place: signOff.Entry.Place, Starts: signOff.Entry.Starts + 1}}, code: "SIGNOFF_STALE_ENTRY"},
		{name: "a close by an architect of another tree", fact: intake.CloseRoot{Issue: "LEGION-208", Reason: "moot", By: stranger, Generation: signOff.Generation}, code: "ISSUE_OUTSIDE_TREE"},
		{name: "a close on a generation the root left", fact: intake.CloseRoot{Issue: "LEGION-208", Reason: "moot", By: signOff.By, Generation: signOff.Generation + 1}, code: "CLOSE_STALE_GENERATION"},
	} {
		if refusal := judged(tc.fact); refusal == nil || refusal.Code != tc.code {
			t.Errorf("%s: the judgement = %+v, want %s", tc.name, refusal, tc.code)
		}
	}
	if refusal := judged(signOff); refusal != nil {
		t.Fatalf("the control, the sign-off as its route builds it = %+v, want it taken", refusal)
	}
}

func TestASignOffBeforeAnotherStepAcceptsNothing(t *testing.T) {
	t.Parallel()
	for _, tc := range []struct {
		steps   []string
		accepts bool
		next    phase.Phase
	}{
		{steps: []string{"implementer", "acceptance:owner", "reviewer"}, next: phase.Reviewing},
		{steps: []string{"implementer", "acceptance:owner", "tester"}, next: phase.Testing},
		{steps: []string{"implementer", "reviewer", "acceptance:owner"}, accepts: true, next: phase.Retro},
	} {
		t.Run(strings.Join(tc.steps, " "), func(t *testing.T) {
			t.Parallel()
			pool := plannedConflictIssue(t, phase.Accepting, settledGreen("lint"), tc.steps...)
			engine := readsAfter(2 * time.Minute)
			fact := rootsSignOff(t, pool, engine, "LEGION-208")
			var refusal *intake.Refusal
			var accepts bool
			if err := pgx.BeginTxFunc(context.Background(), pool, pgx.TxOptions{AccessMode: pgx.ReadOnly}, func(tx pgx.Tx) error {
				var err error
				refusal, accepts, err = engine.SignOffRefusal(context.Background(), tx, fact)
				return err
			}); err != nil {
				t.Fatalf("judge the sign-off read-only: %v", err)
			}
			if refusal != nil || accepts != tc.accepts {
				t.Fatalf("the sign-off judgement = %+v, accepts %v; want none, accepts %v", refusal, accepts, tc.accepts)
			}
			if err := pgx.BeginFunc(context.Background(), pool, func(tx pgx.Tx) error {
				row, err := record.NewOutboxRow("LEGION-208", record.ReassertStatusWrite("needs_review", "retro", 5), time.Now().UTC())
				if err != nil {
					return err
				}
				return record.NewStore().Enqueue(context.Background(), tx, row)
			}); err != nil {
				t.Fatalf("queue a session's set-back of retro: %v", err)
			}
			applyRefusingNothing(t, pool, engine, fact)
			if got := issuePhase(t, pool); got != tc.next {
				t.Fatalf("after the sign-off the issue is in %s, want %s", got, tc.next)
			}
			var setBacks int
			if err := pool.QueryRow(context.Background(), "select count(*) from outbox where issue = 'LEGION-208' and payload->>'kind' = 'reassert' and payload->>'observedStatus' = 'retro'").Scan(&setBacks); err != nil {
				t.Fatalf("count the set-backs of retro: %v", err)
			}
			if want := map[bool]int{true: 0, false: 1}[tc.accepts]; setBacks != want {
				t.Fatalf("set-backs of retro after the sign-off = %d, want %d: a sign-off that accepts drops them, one that moves to a later step keeps them", setBacks, want)
			}
		})
	}
}

func leave(t *testing.T, pool *pgxpool.Pool, key string, at phase.Phase, status string) {
	t.Helper()
	if _, err := pool.Exec(context.Background(), "update issues set phase = $2, status = $3 where key = $1", key, string(at), status); err != nil {
		t.Fatalf("take %s out of the workflow: %v", key, err)
	}
}

func TestAReadyGrandchildCountsForSignOffUnderASignedOffRoot(t *testing.T) {
	t.Parallel()
	pool := migratedPool(t)
	seedAt(t, pool, record.Issue{Key: "LEGION-208", Repo: "sjawhar/legion", DefaultBranch: "main", GitHubRepo: "sjawhar/legion",
		Tree: "LEGION-208", Project: "LEGION", Title: "root", Phase: phase.Merging, Generation: 1, Status: "needs_review", Rank: "U"}, phase.Merging)
	seedBeneath(t, pool, "LEGION-209", "LEGION-208", "LEGION-208", phase.Accepting, "needs_review")
	seedBeneath(t, pool, "LEGION-300", "LEGION-208", "LEGION-209", phase.Admitted, "todo")
	seedPR(t, pool, record.PullRequest{State: record.PullRequestOpen, Issue: "LEGION-209", Repo: "sjawhar/legion", Number: 43,
		Branch: "legion/LEGION-209", HeadSHA: "head", CheckedHead: "head", Failing: []string{}})

	result := signOffNow(t, pool, "signoff-209", "LEGION-209")
	if result.Refusal == nil || result.Refusal.Code != signOffChildInWorkflow || !strings.Contains(result.Refusal.Message, "LEGION-300") {
		t.Fatalf("sign-off of LEGION-209 = %+v, want %s naming LEGION-300", result.Refusal, signOffChildInWorkflow)
	}
	if got := issueRecord(t, pool, "LEGION-209"); got.Phase != phase.Accepting {
		t.Fatalf("LEGION-209 after the refusal = %s, want accepting", got.Phase)
	}
}

func TestCloseRootIsRefusedWhileAnIssueBeneathIsInTheWorkflow(t *testing.T) {
	t.Parallel()
	pool := migratedPool(t)
	seedIssue(t, pool, record.Issue{Key: "LEGION-208", Repo: "sjawhar/legion", DefaultBranch: "main", GitHubRepo: "sjawhar/legion",
		Tree: "LEGION-208", Project: "LEGION", Title: "root", Phase: phase.Admitted, Generation: 1, Status: "in_progress", Rank: "U"})
	seedBeneath(t, pool, "LEGION-209", "LEGION-208", "LEGION-208", phase.Planning, "in_progress")

	closeNow := func(id string) intake.Result {
		t.Helper()
		result, err := intake.ApplyFact(context.Background(), testpg.ForProject(pool), "api", id, intake.CloseRoot{Issue: "LEGION-208", Reason: "moot"},
			testEngine(config.DesignGateRootIssues, nil), admissionStub{})
		if err != nil {
			t.Fatalf("apply %s: %v", id, err)
		}
		return result
	}
	result := closeNow("close-held")
	if result.Refusal == nil || result.Refusal.Code != "SIGNOFF_CHILD_IN_WORKFLOW" || !strings.Contains(result.Refusal.Message, "LEGION-209") {
		t.Fatalf("close_root with an issue beneath = %+v, want 409 SIGNOFF_CHILD_IN_WORKFLOW naming LEGION-209", result.Refusal)
	}
	assertPhase(t, pool, phase.Admitted)

	leave(t, pool, "LEGION-209", phase.Admitted, "backlog")
	if result := closeNow("close-accepted"); result.Refusal != nil {
		t.Fatalf("close_root once the issue beneath left = %+v, want it accepted", result.Refusal)
	}
	assertPhase(t, pool, phase.Done)
}

func TestCloseRootReadsThisGenerationsMergeAndAChildInVerifying(t *testing.T) {
	t.Parallel()
	closeNow := func(t *testing.T, pool *pgxpool.Pool, id string) intake.Result {
		t.Helper()
		result, err := intake.ApplyFact(context.Background(), testpg.ForProject(pool), "api", id, intake.CloseRoot{Issue: "LEGION-208", Reason: "moot"},
			testEngine(config.DesignGateRootIssues, nil), admissionStub{})
		if err != nil {
			t.Fatalf("apply %s: %v", id, err)
		}
		return result
	}
	rerunRoot := func(t *testing.T, nextChange uint64) *pgxpool.Pool {
		t.Helper()
		pool := migratedPool(t)
		seedIssue(t, pool, record.Issue{Key: "LEGION-208", Repo: "sjawhar/legion", DefaultBranch: "main", GitHubRepo: "sjawhar/legion",
			Tree: "LEGION-208", Project: "LEGION", Title: "root", Phase: phase.Admitted, Generation: 2, Status: "in_progress", Rank: "U",
			NextChange: nextChange})
		seedRecord(t, pool, func(tx pgx.Tx) error {
			_, err := record.NewStore().PutMergeSnapshot(context.Background(), tx, "LEGION-208", record.Merge{Number: 41, Head: "abc", SHA: "def",
				Base: "main", Repo: "sjawhar/legion"})
			return err
		})
		return pool
	}
	t.Run("a root re-run after an earlier merge closes", func(t *testing.T) {
		t.Parallel()
		pool := rerunRoot(t, 0)
		if result := closeNow(t, pool, "close-rerun"); result.Refusal != nil {
			t.Fatalf("close_root of a root re-run after an earlier generation's merge = %+v, want it closed: nothing of this generation merged", result.Refusal)
		}
		assertPhase(t, pool, phase.Done)
	})
	t.Run("control: a root on its own next change is refused", func(t *testing.T) {
		t.Parallel()
		pool := rerunRoot(t, 2)
		if result := closeNow(t, pool, "close-change"); result.Refusal == nil || result.Refusal.Code != "CLOSE_AFTER_MERGE" {
			t.Fatalf("close_root of a root whose next change is open = %+v, want 409 CLOSE_AFTER_MERGE", result.Refusal)
		}
		assertPhase(t, pool, phase.Admitted)
	})
	t.Run("a child beneath in verifying holds the close", func(t *testing.T) {
		t.Parallel()
		pool := migratedPool(t)
		seedIssue(t, pool, record.Issue{Key: "LEGION-208", Repo: "sjawhar/legion", DefaultBranch: "main", GitHubRepo: "sjawhar/legion",
			Tree: "LEGION-208", Project: "LEGION", Title: "root", Phase: phase.Admitted, Generation: 1, Status: "in_progress", Rank: "U"})
		seedBeneath(t, pool, "LEGION-209", "LEGION-208", "LEGION-208", phase.Verifying, "testing")
		if result := closeNow(t, pool, "close-verifying"); result.Refusal == nil || result.Refusal.Code != "SIGNOFF_CHILD_IN_WORKFLOW" ||
			!strings.Contains(result.Refusal.Message, "LEGION-209") {
			t.Fatalf("close_root with a child beneath in verifying = %+v, want 409 SIGNOFF_CHILD_IN_WORKFLOW naming LEGION-209", result.Refusal)
		}
		assertPhase(t, pool, phase.Admitted)
	})
	t.Run("a child's next change, opened by StartNextChange on its merged work, holds the close", func(t *testing.T) {
		t.Parallel()
		pool := migratedPool(t)
		seedIssue(t, pool, record.Issue{Key: "LEGION-208", Repo: "sjawhar/legion", DefaultBranch: "main", GitHubRepo: "sjawhar/legion",
			Tree: "LEGION-208", Project: "LEGION", Title: "root", Phase: phase.Admitted, Generation: 1, Status: "in_progress", Rank: "U"})
		seedBeneath(t, pool, "LEGION-209", "LEGION-208", "LEGION-208", phase.Done, record.DoneStatus)
		seedRecord(t, pool, func(tx pgx.Tx) error {
			_, err := record.NewStore().PutMergeSnapshot(context.Background(), tx, "LEGION-209", record.Merge{Number: 43, Head: "ghi", SHA: "jkl",
				Base: "main", Repo: "sjawhar/legion"})
			return err
		})
		engine := testEngine(config.DesignGateRootIssues, nil)
		factTx(t, pool, engine, func(ctx context.Context, tx pgx.Tx) error {
			child := storedIssue(t, pool, "LEGION-209")
			_, err := engine.StartNextChange(ctx, tx, child, nil, ChangeInPlace(child))
			return err
		})
		if change := storedIssue(t, pool, "LEGION-209"); !record.OnNextChange(change) {
			t.Fatalf("premise: LEGION-209 stands on no next change after StartNextChange: %+v", change)
		}
		mirrorChild(t, pool, "LEGION-209", "LEGION-208", "todo", 2)
		if result := closeNow(t, pool, "close-next-change"); result.Refusal == nil || !strings.Contains(result.Refusal.Message, "LEGION-209") {
			t.Fatalf("close_root while a child's next change is open = %+v, want a refusal naming LEGION-209: a next change interrupts "+
				"no current task (R22), and it gives no permission to close over the open child (the owner's ruling of 2026-12-27 "+
				"19:58:01Z; R41)", result.Refusal)
		}
		assertPhase(t, pool, phase.Admitted)
	})
}

func TestTheRefusalsOverChildrenInTheWorkflowNameTheStatusWrite(t *testing.T) {
	t.Parallel()
	for _, tc := range []struct {
		name string
		lag  bool
		text func(t *testing.T) string
	}{
		{"sign_off", true, func(t *testing.T) string {
			pool := migratedPool(t)
			seedAccepting(t, pool)
			seedBeneath(t, pool, "LEGION-209", "LEGION-208", "LEGION-208", phase.Implementing, "in_progress")
			result := signOffNow(t, pool, "signoff-held", "LEGION-208")
			if result.Refusal == nil || result.Refusal.Code != "SIGNOFF_CHILD_IN_WORKFLOW" {
				t.Fatalf("sign-off with an issue beneath = %+v, want SIGNOFF_CHILD_IN_WORKFLOW", result.Refusal)
			}
			return result.Refusal.Message
		}},
		{"close_root", true, func(t *testing.T) string {
			pool := migratedPool(t)
			seedIssue(t, pool, record.Issue{Key: "LEGION-208", Repo: "sjawhar/legion", DefaultBranch: "main", GitHubRepo: "sjawhar/legion",
				Tree: "LEGION-208", Project: "LEGION", Title: "root", Phase: phase.Admitted, Generation: 1, Status: "in_progress", Rank: "U"})
			seedBeneath(t, pool, "LEGION-209", "LEGION-208", "LEGION-208", phase.Planning, "in_progress")
			result, err := intake.ApplyFact(context.Background(), testpg.ForProject(pool), "api", "close-held", intake.CloseRoot{Issue: "LEGION-208", Reason: "moot"},
				testEngine(config.DesignGateRootIssues, nil), admissionStub{})
			if err != nil || result.Refusal == nil || result.Refusal.Code != "SIGNOFF_CHILD_IN_WORKFLOW" {
				t.Fatalf("close_root with an issue beneath = %+v, %v; want SIGNOFF_CHILD_IN_WORKFLOW", result.Refusal, err)
			}
			return result.Refusal.Message
		}},
		{"children-first", false, func(*testing.T) string {
			return ChildrenFirstNotice(record.ChildWait{Parent: "LEGION-208", Open: []record.OpenChild{{Key: "LEGION-209", Status: "triage"}}}).Reason
		}},
	} {
		t.Run(tc.name, func(t *testing.T) {
			text := tc.text(t)
			if !strings.Contains(text, record.EndChildRule) {
				t.Errorf("the %s text does not include the child ending clause: %q", tc.name, text)
			}
			if got := strings.Contains(text, record.StatusNotTakenYet); got != tc.lag {
				t.Errorf("the %s text includes the status lag clause: %t, want %t: %q", tc.name, got, tc.lag, text)
			}
		})
	}
}
