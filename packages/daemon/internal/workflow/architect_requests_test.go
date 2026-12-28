package workflow

import (
	"context"
	"fmt"
	"reflect"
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

func TestAnArchitectsRequestIsJudgedOnTheRecordItsFactReads(t *testing.T) {
	t.Parallel()
	for _, request := range architectsRequests {
		windows := []requestWindow{
			{"control: the request of the record its route read", nil, nil},
			{"an adoption took the sub-architect's own issue out of the tree", func(t *testing.T, pool *pgxpool.Pool, engine *Engine) {
				adoptInto(t, pool, engine, "LEGION-209", otherRoot(t, pool))
			}, func(read, _ record.Issue, _ record.StepEntry, _ intake.Fact) *intake.Refusal {
				return intake.IssueOutsideTree(read.Key, subArchitect(t, "LEGION-209"), request.name)
			}},
			{"a person's todo re-entered the issue at its next generation and its work came back to the same place", func(t *testing.T, pool *pgxpool.Pool, engine *Engine) {
				personsTodoOnChild(t, pool, engine, "LEGION-211", "LEGION-209")
				walkTargetToAccepting(t, pool, engine, "LEGION-211")
			}, func(_, now record.Issue, _ record.StepEntry, fact intake.Fact) *intake.Refusal {
				return staleGenerationOf(fact, now.Generation)
			}},
			{"a move back sent the work back and accepting started again", func(t *testing.T, pool *pgxpool.Pool, engine *Engine) {
				move(t, pool, engine, "LEGION-211", TriggerBackward, stepPlace(1), record.PhaseRow{})
				move(t, pool, engine, "LEGION-211", TriggerImplementationReady, record.TaskPlace{}, record.PhaseRow{})
			}, func(_, _ record.Issue, nowEntry record.StepEntry, fact intake.Fact) *intake.Refusal {
				return staleEntryOf(fact, nowEntry)
			}},
		}
		if request.name == "sign_off" {
			windows = append(windows, requestWindow{"a person moved the issue under a sibling's sub-architect, the record as admission writes the re-parent", func(t *testing.T, pool *pgxpool.Pool, engine *Engine) {
				moved := issueOf(t, pool, engine, "LEGION-211")
				sibling := "LEGION-210"
				moved.Parent = &sibling
				seedIssue(t, pool, moved)
			}, func(read, _ record.Issue, _ record.StepEntry, _ intake.Fact) *intake.Refusal {
				return intake.IssueNotOwned(request.name, read.Key, subArchitect(t, "LEGION-209"))
			}})
		}
		for _, window := range windows {
			t.Run(request.name+": "+window.name, func(t *testing.T) {
				pool := migratedPool(t)
				engine := returnEngine()
				read := subTreeTarget(t, pool, engine)
				readEntry := openStepOf(t, pool, engine, read.Key)
				fact := request.fact(subArchitect(t, "LEGION-209"), read, readEntry)
				if window.between != nil {
					window.between(t, pool, engine)
				}
				before, standingEntry := standingOf(t, pool, engine, read.Key, true), openStepOf(t, pool, engine, read.Key)
				result := applyFacts(t, pool, engine)("request", fact)
				after := issueOf(t, pool, engine, read.Key)
				if window.between == nil {
					if result.Refusal != nil || !request.moved(after, readOnlyWalk(t, pool, engine, read.Key)) {
						t.Fatalf("the %s = %+v, and %s stands in %s; want it taken", request.name, result.Refusal, read.Key, after.Phase)
					}
					return
				}
				want := window.want(read, before.issue, standingEntry, fact)
				if !reflect.DeepEqual(result.Refusal, want) || !result.Unspent {
					t.Fatalf("the %s = %+v (unspent %v), want the refusal %+v, unspent", request.name, result.Refusal, result.Unspent, want)
				}
				if now := standingOf(t, pool, engine, read.Key, true); !reflect.DeepEqual(now, before) {
					t.Fatalf("the refused %s changed %s:\n before %+v\n after  %+v", request.name, read.Key, before, now)
				}
			})
		}
	}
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
