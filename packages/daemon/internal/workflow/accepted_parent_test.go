package workflow

import (
	"context"
	"strings"
	"testing"
	"time"

	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgxpool"

	"github.com/cybermonklabs/legion/packages/daemon/internal/claim"
	"github.com/cybermonklabs/legion/packages/daemon/internal/config"
	"github.com/cybermonklabs/legion/packages/daemon/internal/intake"
	"github.com/cybermonklabs/legion/packages/daemon/internal/phase"
	"github.com/cybermonklabs/legion/packages/daemon/internal/record"
	"github.com/cybermonklabs/legion/packages/daemon/internal/testpg"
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
	signOffJudged := func(fact intake.SignOff) *intake.Refusal {
		t.Helper()
		var refusal *intake.Refusal
		if err := pgx.BeginTxFunc(context.Background(), pool, pgx.TxOptions{AccessMode: pgx.ReadOnly}, func(tx pgx.Tx) error {
			var err error
			refusal, err = engine.SignOffRefusal(context.Background(), tx, fact)
			return err
		}); err != nil {
			t.Fatalf("judge the sign-off of %s read-only: %v", fact.Issue, err)
		}
		return refusal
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

	if refusal := signOffJudged(rootsSignOff(t, pool, engine, "LEGION-208")); refusal == nil || refusal.Code != "SIGNOFF_CHILD_IN_WORKFLOW" || !strings.Contains(refusal.Message, "LEGION-209") {
		t.Fatalf("the sign-off judgement with LEGION-209 beneath = %+v, want SIGNOFF_CHILD_IN_WORKFLOW naming it", refusal)
	}
	if refusal := closeJudged(rootsClose("LEGION-208")); refusal != nil {
		t.Fatalf("the close judgement of a root in accepting by its architect = %+v, want none", refusal)
	}
	if refusal := signOffJudged(rootsSignOff(t, pool, engine, "LEGION-209")); refusal == nil || refusal.Code != "SIGNOFF_OUTSIDE_ACCEPTING" {
		t.Fatalf("the sign-off judgement of an issue in implementing = %+v, want SIGNOFF_OUTSIDE_ACCEPTING", refusal)
	}
	if refusal := signOffJudged(intake.SignOff{Issue: "LEGION-999"}); refusal != nil {
		t.Fatalf("the sign-off judgement of an issue the daemon does not record = %+v, want none, and the fact left to judge it", refusal)
	}
	assertPhase(t, pool, phase.Accepting)
	leave(t, pool, "LEGION-209", phase.Done, "done")
	if refusal := signOffJudged(rootsSignOff(t, pool, engine, "LEGION-208")); refusal != nil {
		t.Fatalf("the sign-off judgement once the issue beneath left = %+v, want none", refusal)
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
				refusal, err = engine.SignOffRefusal(context.Background(), tx, fact)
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
		steps []string
		next  phase.Phase
	}{
		{steps: []string{"implementer", "acceptance:owner", "reviewer"}, next: phase.Reviewing},
		{steps: []string{"implementer", "acceptance:owner", "tester"}, next: phase.Testing},
		{steps: []string{"implementer", "reviewer", "acceptance:owner"}, next: phase.Retro},
	} {
		t.Run(strings.Join(tc.steps, " "), func(t *testing.T) {
			t.Parallel()
			pool := plannedConflictIssue(t, phase.Accepting, settledGreen("lint"), tc.steps...)
			engine := readsAfter(2 * time.Minute)
			fact := rootsSignOff(t, pool, engine, "LEGION-208")
			var refusal *intake.Refusal
			if err := pgx.BeginTxFunc(context.Background(), pool, pgx.TxOptions{AccessMode: pgx.ReadOnly}, func(tx pgx.Tx) error {
				var err error
				refusal, err = engine.SignOffRefusal(context.Background(), tx, fact)
				return err
			}); err != nil {
				t.Fatalf("judge the sign-off read-only: %v", err)
			}
			if refusal != nil {
				t.Fatalf("the sign-off judgement = %+v, want none", refusal)
			}
			applyRefusingNothing(t, pool, engine, fact)
			if got := issuePhase(t, pool); got != tc.next {
				t.Fatalf("after the sign-off the issue is in %s, want %s", got, tc.next)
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
	if result.Refusal == nil || result.Refusal.Code != "SIGNOFF_CHILD_IN_WORKFLOW" || !strings.Contains(result.Refusal.Message, "LEGION-300") {
		t.Fatalf("sign-off of LEGION-209 = %+v, want SIGNOFF_CHILD_IN_WORKFLOW naming LEGION-300", result.Refusal)
	}
	if got := issueRecord(t, pool, "LEGION-209"); got.Phase != phase.Accepting {
		t.Fatalf("LEGION-209 after the refusal = %s, want accepting", got.Phase)
	}
}

// ruling: end-child words are the custody fold text (api/issues/issue_fold.go)
const testChildCloseAdvice = "The child's managing architect records a fold in Dispatch. From the current parent's proven session, run dispatch issue-update --issue <child> --status done --folded-into <carrier> --reason '<why>'."
const testChildStatusDeliveryAdvice = "Check Legion's record of the child before you rely on Legion having applied that status."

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
		{"children-first", false, func(*testing.T) string {
			return ChildrenFirstNotice(record.ChildWait{Parent: "LEGION-208", Open: []record.OpenChild{{Key: "LEGION-209", Status: "triage"}}}).Reason
		}},
	} {
		t.Run(tc.name, func(t *testing.T) {
			text := tc.text(t)
			if !strings.Contains(text, record.EndChildRule) {
				t.Errorf("the %s text omits the end-child instructions: %q", tc.name, text)
			}
			if !strings.Contains(text, testChildCloseAdvice) {
				t.Errorf("the %s text does not direct the child's architect to stop tasks and ask a person to close it: %q", tc.name, text)
			}
			if got := strings.Contains(text, testChildStatusDeliveryAdvice); got != tc.lag {
				t.Errorf("the %s text has status delivery advice = %t, want %t: %q", tc.name, got, tc.lag, text)
			}
		})
	}
}
