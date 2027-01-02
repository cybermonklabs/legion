package workflow

import (
	"context"
	"fmt"
	"testing"

	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgxpool"

	"github.com/cybermonklabs/legion/packages/daemon/internal/claim"
	"github.com/cybermonklabs/legion/packages/daemon/internal/intake"
	"github.com/cybermonklabs/legion/packages/daemon/internal/phase"
	"github.com/cybermonklabs/legion/packages/daemon/internal/record"
	"github.com/cybermonklabs/legion/packages/daemon/internal/testpg"
)

func subTreeTarget(t *testing.T, pool *pgxpool.Pool, engine *Engine) record.Issue {
	t.Helper()
	stepRoot(t, pool, phase.Implementing)
	todoChild(t, pool, "LEGION-209")
	todoChild(t, pool, "LEGION-210")
	target := stepChild(t, pool, "LEGION-211", phase.Admitted, nil)
	parent := "LEGION-209"
	target.Parent = &parent
	seedIssue(t, pool, target)
	seedPR(t, pool, record.PullRequest{State: record.PullRequestOpen, Issue: target.Key, Repo: "sjawhar/legion", Number: 44,
		Branch: "legion/LEGION-211", HeadSHA: "head-44", Failing: []string{}})
	seedStepsPlan(t, pool, target.Key, target.Generation, "implementer", "acceptance:owner")
	walkTargetToAccepting(t, pool, engine, target.Key)
	return issueOf(t, pool, engine, target.Key)
}

func walkTargetToAccepting(t *testing.T, pool *pgxpool.Pool, engine *Engine, key string) {
	t.Helper()
	firstStep(t, pool, engine, key)
	move(t, pool, engine, key, TriggerImplementationReady, record.TaskPlace{}, record.PhaseRow{})
	if got := issueOf(t, pool, engine, key); got.Phase != phase.Accepting {
		t.Fatalf("premise: %s stands in %s, want accepting", key, got.Phase)
	}
}

func subArchitect(t *testing.T, key string) claim.Token {
	return claim.Token(treeRoleToken(t, key, claim.RoleArchitect))
}

func openStepOf(t *testing.T, pool *pgxpool.Pool, engine *Engine, key string) record.StepEntry {
	t.Helper()
	var entry record.StepEntry
	applyInTx(t, pool, engine, func(ctx context.Context, tx pgx.Tx) error {
		recorded, err := engine.store.Issue(ctx, tx, key)
		if err != nil || recorded == nil {
			return fmt.Errorf("read %s: %v (recorded %t)", key, err, recorded != nil)
		}
		entry, err = engine.store.OpenStep(ctx, tx, key, recorded.Generation, "")
		return err
	})

	return entry
}

func personsTodoOnChild(t *testing.T, pool *pgxpool.Pool, engine *Engine, key, parent string) {
	t.Helper()
	todo := intake.DispatchIssue{Key: key, ResolvedRepo: "sjawhar/legion", Seq: 5, Type: "issue.updated", Status: "todo",
		Title: key, Parent: parent, Rank: "V"}
	if _, err := intake.ApplyFact(t.Context(), testpg.ForProject(pool), "dispatch", "todo-"+key, todo, engine, admissionStub{}); err != nil {
		t.Fatalf("the person's todo on %s: %v", key, err)
	}
}

type architectsRequest struct {
	name  string
	fact  func(by claim.Token, read record.Issue, entry record.StepEntry) intake.Fact
	moved func(after record.Issue, w Walk) bool
}

var architectsRequests = []architectsRequest{
	{"sign_off", func(by claim.Token, read record.Issue, entry record.StepEntry) intake.Fact {
		return intake.SignOff{Issue: read.Key, By: by, Generation: read.Generation, Entry: entry}
	}, func(issue record.Issue, w Walk) bool { return issue.Phase == w.afterSteps() }},
	{"request_backward_move", func(by claim.Token, read record.Issue, entry record.StepEntry) intake.Fact {
		return intake.BackwardMove{Issue: read.Key, Requester: claim.RoleArchitect, To: phase.Implementing, Reason: "the evidence does not cover the migration",
			By: by, Generation: read.Generation, Entry: entry}
	}, func(issue record.Issue, _ Walk) bool { return issue.Phase == phase.Implementing }},
}

type requestWindow struct {
	name    string
	between func(t *testing.T, pool *pgxpool.Pool, engine *Engine)
	want    func(read, now record.Issue, nowEntry record.StepEntry, fact intake.Fact) *intake.Refusal
}

func staleGenerationOf(fact intake.Fact, now uint64) *intake.Refusal {
	move, ok := fact.(intake.BackwardMove)
	if !ok {
		return fact.(intake.ArchitectRequest).StaleGeneration(now)
	}
	return &intake.Refusal{Status: 409, Code: "BACKWARD_STALE_GENERATION", Message: fmt.Sprintf(
		"the backward move was asked for generation %d of %s, and %s is on generation %d now. Read the issue again before you move it back. This move changed nothing.",
		move.Generation, move.Issue, move.Issue, now)}
}

func staleEntryOf(fact intake.Fact, now record.StepEntry) *intake.Refusal {
	move, ok := fact.(intake.BackwardMove)
	if !ok {
		return fact.(intake.EnteredRequest).StaleEntry(now)
	}
	describe := func(e record.StepEntry) string {
		if e == (record.StepEntry{}) {
			return "no run of a step"
		}
		return fmt.Sprintf("run %d of the %s at place %d of task %s", e.Starts, e.Place.Kind, e.Place.Place, e.Place.Task)
	}
	return &intake.Refusal{Status: 409, Code: "BACKWARD_STALE_ENTRY", Message: fmt.Sprintf(
		"the backward move was asked of %s of %s, and %s stands at %s now. Read the run that stands before you move it back. This move changed nothing.",
		describe(move.Entry), move.Issue, move.Issue, describe(now))}
}
