package workflow

import (
	"context"
	"fmt"
	"reflect"
	"strings"
	"testing"

	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgxpool"

	"github.com/sjawhar/legion/daemon/internal/claim"
	"github.com/sjawhar/legion/daemon/internal/intake"
	"github.com/sjawhar/legion/daemon/internal/phase"
	"github.com/sjawhar/legion/daemon/internal/record"
)

// subTreeTarget is LEGION-211 of the tree LEGION-208, beneath LEGION-209, whose architect is a
// sub-architect of the tree, with LEGION-210, a sibling of LEGION-209 whose architect is another
// sub-architect. LEGION-211 walks the plan `implementer acceptance:owner` at generation 3, with its
// open pull request #44, and stands at at: implementing, accepting, or held from implementing.
func subTreeTarget(t *testing.T, pool *pgxpool.Pool, engine *Engine, at phase.Phase) record.Issue {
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
	walkTargetTo(t, pool, engine, target.Key, at)
	return issueOf(t, pool, engine, target.Key)
}

// walkTargetTo takes key, admitted, through its first step to at: implementing, accepting, or held
// from implementing.
func walkTargetTo(t *testing.T, pool *pgxpool.Pool, engine *Engine, key string, at phase.Phase) {
	t.Helper()
	firstStep(t, pool, engine, key)
	switch at {
	case phase.Accepting:
		move(t, pool, engine, key, TriggerImplementationReady, record.TaskPlace{}, record.PhaseRow{})
	case phase.Held:
		holdFrom(t, pool, key, phase.Implementing)
	}
	if got := issueOf(t, pool, engine, key); got.Phase != at {
		t.Fatalf("premise: %s stands in %s, want %s", key, got.Phase, at)
	}
}

// subArchitect is the claim of the architect of key, a sub-architect of LEGION-208's tree.
func subArchitect(t *testing.T, key string) claim.Token {
	return claim.Token(treeRoleToken(t, key, claim.RoleArchitect))
}

// openStepOf is the run of the step key stands in, as a route reads it (record.Store.OpenStep).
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

// personsTodoOnChild is a person's todo on key, a child of parent, in Dispatch: it re-enters a
// recorded child at its next generation (ReenterChild).
func personsTodoOnChild(t *testing.T, pool *pgxpool.Pool, engine *Engine, key, parent string) {
	t.Helper()
	todo := intake.DispatchIssue{Key: key, ResolvedRepo: "sjawhar/legion", Seq: 5, Type: "issue.updated", Status: "todo",
		Title: key, Parent: parent, Rank: "V"}
	if _, err := intake.ApplyFact(t.Context(), countedFixturePool(pool), "dispatch", "todo-"+key, todo, engine, admissionStub{}); err != nil {
		t.Fatalf("the person's todo on %s: %v", key, err)
	}
}

// architectsRequest is one of sign_off, request_backward_move and retry_or_escalate as its route
// builds its fact from its read (api's signOff, phaseBackward and phaseRetry): the issue, the
// claim of the architect, the generation and, for a request about accepting, the run of accepting.
type architectsRequest struct {
	name string
	at   phase.Phase
	fact func(by claim.Token, read record.Issue, entry record.StepEntry) intake.Fact
	// moved says whether the request moved the issue from where it stood, on w, the walk of its run
	// after the request: the sign-off to the phase the pass of the last step enters (Walk.afterSteps:
	// merging, with the retro beside it, or the retro of a run with no plan rows), the move back to
	// implementing, the retry out of its hold.
	moved func(after record.Issue, w Walk) bool
}

var architectsRequests = []architectsRequest{
	{"sign_off", phase.Accepting, func(by claim.Token, read record.Issue, entry record.StepEntry) intake.Fact {
		return intake.SignOff{Issue: read.Key, By: by, Generation: read.Generation, Entry: entry}
	}, func(issue record.Issue, w Walk) bool { return issue.Phase == w.afterSteps() }},
	{"request_backward_move", phase.Accepting, func(by claim.Token, read record.Issue, entry record.StepEntry) intake.Fact {
		return intake.BackwardMove{Issue: read.Key, Requester: claim.RoleArchitect, To: phase.Implementing, Reason: "the evidence does not cover the migration",
			By: by, Generation: read.Generation, Entry: entry}
	}, func(issue record.Issue, _ Walk) bool { return issue.Phase == phase.Implementing }},
	{"retry_or_escalate", phase.Held, func(by claim.Token, read record.Issue, _ record.StepEntry) intake.Fact {
		return intake.RetryOrEscalate{Issue: read.Key, Decision: intake.RetryDecision, Reason: "go on", By: by, Generation: read.Generation}
	}, func(issue record.Issue, _ Walk) bool { return issue.Phase == phase.Implementing }},
}

// requestWindow is what commits between an architect's route's read and its fact (between; nil
// for the control), and the refusal the fact then answers (want), from the record read before the
// fact, the record after it and the run of a step that stands after it.
type requestWindow struct {
	name    string
	between func(t *testing.T, pool *pgxpool.Pool, engine *Engine)
	want    func(read, now record.Issue, nowEntry record.StepEntry, fact intake.Fact) *intake.Refusal
}

// The routes of sign_off, request_backward_move and retry_or_escalate judge their requester on
// reads of the record taken before the fact lock (api's architectForIssue and architectOwns), and
// read the issue's generation, and for accepting the run of its step. Between that read and the
// fact an adoption can take the sub-architect's own issue out of the tree, a person can move the
// issue under a sibling's sub-architect, a person's todo can re-enter the issue at its next
// generation, and a move back can send the work back so that accepting starts again. The fact
// judges each again on the record it reads (Engine.Apply) and refuses, unspent, with nothing moved:
// ISSUE_OUTSIDE_TREE, ISSUE_NOT_OWNED, the request's own STALE_GENERATION, and for accepting its
// STALE_ENTRY. Each control is the same request with no change between the read and the fact, and
// it moves the issue.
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
				walkTargetTo(t, pool, engine, "LEGION-211", request.at)
			}, func(_, now record.Issue, _ record.StepEntry, fact intake.Fact) *intake.Refusal {
				return fact.(intake.ArchitectRequest).StaleGeneration(now.Generation)
			}},
		}
		if request.at == phase.Accepting {
			windows = append(windows, requestWindow{"a move back sent the work back and accepting started again", func(t *testing.T, pool *pgxpool.Pool, engine *Engine) {
				move(t, pool, engine, "LEGION-211", TriggerBackward, stepPlace(1), record.PhaseRow{})
				move(t, pool, engine, "LEGION-211", TriggerImplementationReady, record.TaskPlace{}, record.PhaseRow{})
			}, func(_, _ record.Issue, nowEntry record.StepEntry, fact intake.Fact) *intake.Refusal {
				return fact.(intake.EnteredRequest).StaleEntry(nowEntry)
			}})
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
				read := subTreeTarget(t, pool, engine, request.at)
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

// The same requests on an issue held for its plan's unrecorded needs (record.HoldPlanSinks), whose
// answer names the plan's tasks and their needs: the record judges each request before the hold
// does (Engine.apply: requestRefusal, then sinksHeldCall). LEGION-211 is the target above, at
// implementing, with a second task z beside its task a and no needs recorded for either, written to
// its rows directly as Legion stored plans before it recorded task needs, so the boot holds it. An
// adoption that took the sub-architect's own issue out of the tree answers ISSUE_OUTSIDE_TREE, and
// a fact of the generation before the one the issue stands at answers the request's own
// STALE_GENERATION, each unspent with nothing changed and none of the hold's words; the control,
// the owning architect's request of the generation the issue stands at, with the open run its
// route read (record.Store.OpenStep), answers 409 PLAN_SINKS_HELD. Each route's fact is built as
// the route builds it (api's signOff, phaseBackward, phaseRetry and stopTask). close_root is not
// among them: its route sends it for a tree's root alone, and its own architect is the only one
// above a root, but it passes the same two guards in the same order.
func TestAnArchitectsRequestOnAHeldPlanIsJudgedOnTheRecordBeforeTheHold(t *testing.T) {
	t.Parallel()
	requests := []struct {
		name string
		fact func(by claim.Token, read record.Issue, entry record.StepEntry) intake.Fact
	}{
		{"sign_off", func(by claim.Token, read record.Issue, entry record.StepEntry) intake.Fact {
			return intake.SignOff{Issue: read.Key, By: by, Generation: read.Generation, Entry: entry}
		}},
		{"request_backward_move", func(by claim.Token, read record.Issue, entry record.StepEntry) intake.Fact {
			return intake.BackwardMove{Issue: read.Key, Requester: claim.RoleArchitect, To: phase.Implementing, Reason: "the evidence does not cover the migration",
				By: by, Generation: read.Generation, Entry: entry}
		}},
		{"retry_or_escalate", func(by claim.Token, read record.Issue, _ record.StepEntry) intake.Fact {
			return intake.RetryOrEscalate{Issue: read.Key, Decision: intake.RetryDecision, Reason: "go on", By: by, Generation: read.Generation}
		}},
		{"stop_task", func(by claim.Token, read record.Issue, _ record.StepEntry) intake.Fact {
			return intake.TaskStopped{Issue: read.Key, Task: "a", By: by, Generation: read.Generation}
		}},
	}
	windows := []struct {
		name string
		// between is what commits between the route's read and the fact; stale says the route read
		// the generation before the one the issue stands at.
		between func(t *testing.T, pool *pgxpool.Pool, engine *Engine)
		stale   bool
		want    func(name string, read record.Issue, fact intake.Fact) *intake.Refusal
	}{
		{name: "control: the owning architect's request of the record its route read"},
		{name: "an adoption took the sub-architect's own issue out of the tree", between: func(t *testing.T, pool *pgxpool.Pool, engine *Engine) {
			adoptInto(t, pool, engine, "LEGION-209", otherRoot(t, pool))
		}, want: func(name string, read record.Issue, _ intake.Fact) *intake.Refusal {
			return intake.IssueOutsideTree(read.Key, subArchitect(t, "LEGION-209"), name)
		}},
		{name: "the route read the generation before the one the issue stands at", stale: true, want: func(_ string, read record.Issue, fact intake.Fact) *intake.Refusal {
			return fact.(intake.ArchitectRequest).StaleGeneration(read.Generation)
		}},
	}
	for _, request := range requests {
		for _, window := range windows {
			t.Run(request.name+": "+window.name, func(t *testing.T) {
				pool := migratedPool(t)
				engine := returnEngine()
				target := subTreeTarget(t, pool, engine, phase.Implementing)
				seedRecord(t, pool, func(tx pgx.Tx) error {
					tag, err := tx.Exec(t.Context(), `insert into plan_tasks (issue, generation, task, plan_version, block_text, state)
						select issue, generation, 'z', plan_version, 'Do z.', 'waiting' from plan_tasks
						where issue = $1 and generation = $2 and task = 'a'`, target.Key, int64(target.Generation))
					if err != nil {
						return err
					}
					if tag.RowsAffected() != 1 {
						return fmt.Errorf("the seed of task z beside task a of %s wrote %d rows, want 1", target.Key, tag.RowsAffected())
					}
					_, err = tx.Exec(t.Context(), `insert into plan_steps (issue, generation, task, position, role, type)
						values ($1, $2, 'z', 1, 'implementer', 'implementation')`, target.Key, int64(target.Generation))
					return err
				})
				rebooted(t, pool)
				joinFactSpent(t, "the boot", applyFacts(t, pool, engine)("boot", intake.DaemonBooted{Boot: 1}))
				heldForSinks(t, pool, engine, target.Key, "after the boot", "")
				read, readEntry := issueOf(t, pool, engine, target.Key), openStepOf(t, pool, engine, target.Key)
				factRead := read
				if window.stale {
					factRead.Generation--
				}
				fact := request.fact(subArchitect(t, "LEGION-209"), factRead, readEntry)
				if window.between != nil {
					window.between(t, pool, engine)
				}
				before := heldRecordOf(t, pool, engine, read.Key)
				result := applyFacts(t, pool, engine)("request", fact)
				if window.want == nil {
					if result.Refusal == nil || result.Refusal.Status != 409 || result.Refusal.Code != sinksHeldCode || !result.Unspent ||
						!strings.Contains(result.Refusal.Message, sinksVersionWords) {
						t.Fatalf("the owning architect's %s of the held %s = %+v (unspent %v), want 409 %s unspent with the words that name the version",
							request.name, read.Key, result.Refusal, result.Unspent, sinksHeldCode)
					}
				} else {
					want := window.want(request.name, read, fact)
					if !reflect.DeepEqual(result.Refusal, want) || !result.Unspent {
						t.Fatalf("the %s = %+v (unspent %v), want the refusal %+v, unspent", request.name, result.Refusal, result.Unspent, want)
					}
					if strings.Contains(result.Refusal.Message, "no task needs") {
						t.Fatalf("the refused %s names the held plan: %q", request.name, result.Refusal.Message)
					}
				}
				if now := heldRecordOf(t, pool, engine, read.Key); !reflect.DeepEqual(now, before) {
					t.Fatalf("the refused %s changed %s:\n before %+v\n after  %+v", request.name, read.Key, before, now)
				}
			})
		}
	}
}

// heldRecordAt is what a refused request must leave as it found on an issue held for its plan's
// tasks that no task needs: the issue, the stored plan's version and tasks, and the number of
// outbox rows. It reads the rows alone, since the scope readers standingOf uses (roleRowOf,
// taskOf) refuse a plan that has no one task that merges.
type heldRecordAt struct {
	issue   record.Issue
	version record.PlanVersion
	tasks   []record.PlanTask
	outbox  int
}

func heldRecordOf(t *testing.T, pool *pgxpool.Pool, engine *Engine, key string) heldRecordAt {
	t.Helper()
	at := heldRecordAt{issue: issueOf(t, pool, engine, key), outbox: outboxRows(t, pool)}
	seedRecord(t, pool, func(tx pgx.Tx) error {
		stored, err := record.NewStore().Plan(t.Context(), tx, key, at.issue.Generation)
		if err != nil || stored == nil {
			return fmt.Errorf("read the plan of %s at generation %d: %v (plan %v)", key, at.issue.Generation, err, stored != nil)
		}
		at.version, at.tasks = stored.Version, stored.Tasks
		return nil
	})
	return at
}
