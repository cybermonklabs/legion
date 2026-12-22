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
	"github.com/sjawhar/legion/daemon/internal/store"
	"github.com/sjawhar/legion/daemon/internal/testpg"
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
	if _, err := intake.ApplyFact(t.Context(), testpg.ForProject(pool), "dispatch", "todo-"+key, todo, engine, admissionStub{}); err != nil {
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
				return staleGenerationOf(fact, now.Generation)
			}},
		}
		if request.at == phase.Accepting {
			windows = append(windows, requestWindow{"a move back sent the work back and accepting started again", func(t *testing.T, pool *pgxpool.Pool, engine *Engine) {
				move(t, pool, engine, "LEGION-211", TriggerBackward, stepPlace(1), record.PhaseRow{})
				move(t, pool, engine, "LEGION-211", TriggerImplementationReady, record.TaskPlace{}, record.PhaseRow{})
			}, func(_, _ record.Issue, nowEntry record.StepEntry, fact intake.Fact) *intake.Refusal {
				return staleEntryOf(fact, nowEntry)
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

// staleGenerationOf returns the expected refusal for an architect's request read at an earlier
// issue generation. It uses StaleGeneration for other requests and the workflow core's unspent
// refusal for a backward move.
func staleGenerationOf(fact intake.Fact, now uint64) *intake.Refusal {
	move, ok := fact.(intake.BackwardMove)
	if !ok {
		return fact.(intake.ArchitectRequest).StaleGeneration(now)
	}
	return &intake.Refusal{Status: 409, Code: "BACKWARD_STALE_GENERATION", Message: fmt.Sprintf(
		"the backward move was asked for generation %d of %s, and %s is on generation %d now. Read the issue again before you move it back. This move changed nothing.",
		move.Generation, move.Issue, move.Issue, now)}
}

// staleEntryOf is the refusal of fact, an architect's request about accepting its route read at an
// earlier run of accepting than now: the request's own (intake.EnteredRequest's StaleEntry), and
// for the move back the workflow core's, in the same words.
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

func TestAnArchitectRequestCannotInheritAReplacementSessionsAuthority(t *testing.T) {
	t.Parallel()
	pool := migratedPool(t)
	engine := returnEngine()
	issue := subTreeTarget(t, pool, engine, phase.Accepting)
	architect := subArchitect(t, "LEGION-208")
	fact := intake.SignOff{Issue: issue.Key, By: architect, Generation: issue.Generation, Entry: openStepOf(t, pool, engine, issue.Key)}
	const old, replacement = "original-architect-session", "replacement-architect-session"
	seedClaimSessionAs(t, pool, architect, claim.RoleArchitect, old)
	inFlight := intake.WithArchitectSession(t.Context(), architect, old)
	seedClaimSessionAs(t, pool, architect, claim.RoleArchitect, replacement)
	before := standingOf(t, pool, engine, issue.Key, true)
	result, err := intake.ApplyFact(inFlight, countedFixturePool(pool), "api", "sign-off", fact, engine)
	if err != nil || result.Refusal == nil || result.Refusal.Code != "GRANT_REVOKED" || !result.Unspent {
		t.Fatalf("sign-off from replaced session = %+v, %v; want unspent GRANT_REVOKED", result, err)
	}
	if after := standingOf(t, pool, engine, issue.Key, true); !reflect.DeepEqual(after, before) {
		t.Fatalf("stale sign-off changed standing: before %+v, after %+v", before, after)
	}
	fresh := intake.WithArchitectSession(t.Context(), architect, replacement)
	result, err = intake.ApplyFact(fresh, countedFixturePool(pool), "api", "sign-off", fact, engine)
	after := issueOf(t, pool, engine, issue.Key)
	if err != nil || result.Refusal != nil || after.Phase == phase.Accepting {
		t.Fatalf("sign-off from current session = %+v, %v, phase %s; want taken", result, err, after.Phase)
	}
}

// The same requests on an issue held for its plan (record.HoldPlanSinks), whose answer names the
// plan's tasks and their needs: the record judges each request before the hold does (Engine.apply:
// requestRefusal, then sinksHeldCall), and so does the sign_off route's judgement before it writes
// (SignOffRefusal). LEGION-211 is the target above, at implementing, with a second task z beside
// its task a and an empty stored needs array for both (seedSecondSink), so the boot holds it. An
// adoption that took the sub-architect's own issue out of the tree answers ISSUE_OUTSIDE_TREE, and
// a fact of the generation before the one the issue stands at answers the request's own
// STALE_GENERATION, each unspent with nothing changed and none of the hold's words; the control,
// the owning architect's request of the generation the issue stands at, with the open run its
// route read (record.Store.OpenStep), answers 409 PLAN_SINKS_HELD. The move back is the one
// exception to the stale row: its request names no generation for the record to judge, since the
// workflow core fences it, and the core steps nothing of a held issue, so a held issue answers its
// stale fact 409 PLAN_SINKS_HELD before any stale fence, as the control does.
// Each route's fact is built as the route builds it (api's signOff, phaseBackward, phaseRetry and
// stopTask). close_root, whose route sends it for a tree's root alone, is
// TestACloseOfAHeldRootIsJudgedOnTheRecordBeforeTheHold.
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
			if _, ok := fact.(intake.BackwardMove); ok {
				// nil is the hold's 409 PLAN_SINKS_HELD (refusedAsTheRecordSays): the move back's
				// generation is the workflow core's fence, and the core steps nothing of a held issue,
				// so the hold answers before any stale fence.
				return nil
			}
			return fact.(intake.ArchitectRequest).StaleGeneration(read.Generation)
		}},
	}
	for _, request := range requests {
		for _, window := range windows {
			t.Run(request.name+": "+window.name, func(t *testing.T) {
				pool := migratedPool(t)
				engine := returnEngine()
				target := subTreeTarget(t, pool, engine, phase.Implementing)
				seedSecondSink(t, pool, target.Key, target.Generation)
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
				var want *intake.Refusal
				if window.want != nil {
					want = window.want(request.name, read, fact)
				}
				before := heldRecordOf(t, pool, engine, read.Key)
				if signOff, ok := fact.(intake.SignOff); ok {
					judged := judgedReadOnly(t, pool, func(ctx context.Context, tx pgx.Tx) (*intake.Refusal, error) {
						refusal, _, err := engine.SignOffRefusal(ctx, tx, signOff)
						return refusal, err
					})
					refusedAsTheRecordSays(t, "the sign_off route's judgement of "+read.Key, judged, true, want)
				}
				result := applyFacts(t, pool, engine)("request", fact)
				refusedAsTheRecordSays(t, "the "+request.name+" of "+read.Key, result.Refusal, result.Unspent, want)
				if now := heldRecordOf(t, pool, engine, read.Key); !reflect.DeepEqual(now, before) {
					t.Fatalf("the refused %s changed %s:\n before %+v\n after  %+v", request.name, read.Key, before, now)
				}
			})
		}
	}
}

// The root architect's close_root of a root held for its plan (record.HoldPlanSinks) is judged on
// the record before the hold, as every architect's request is (Engine.apply: requestRefusal, then
// sinksHeldCall), and the close_root route's judgement before it writes (CloseRootRefusal) judges
// it in the same order. LEGION-208, a root at implementing at generation 2, holds the plan of
// tasks a and z with an empty stored needs array each (seedSecondSink), so the boot holds it. A
// close of generation 1 answers CLOSE_STALE_GENERATION, unspent with nothing changed and none of the
// hold's words, where a generation of 0 is a request of an issue its route read unrecorded, which
// requestRefusal does not judge stale. The control, its architect's close of the generation the
// root stands at, answers 409 PLAN_SINKS_HELD, where the route's judgement without the hold went
// on to read the held root's branches, which this test's close carries none of, and answered
// CLOSE_BRANCHES_UNREAD. The close has no lost-owner window: an adoption that moves a root moves
// the root architect's own issue into the adopting tree with it, and the architect of an issue is
// an architect of its tree and owns that issue (record.ArchitectOfTree, record.ArchitectAbove).
func TestACloseOfAHeldRootIsJudgedOnTheRecordBeforeTheHold(t *testing.T) {
	t.Parallel()
	for _, stale := range []bool{false, true} {
		name := "control: its architect's close of the generation the root stands at"
		if stale {
			name = "the route read the generation before the one the root stands at"
		}
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			pool := migratedPool(t)
			engine := returnEngine()
			root := stepRootAt(t, pool, "LEGION-208", phase.Implementing, 2)
			seedStepsPlan(t, pool, root.Key, root.Generation, "implementer", "reviewer")
			seedSecondSink(t, pool, root.Key, root.Generation)
			rebooted(t, pool)
			joinFactSpent(t, "the boot", applyFacts(t, pool, engine)("boot", intake.DaemonBooted{Boot: 1}))
			heldForSinks(t, pool, engine, root.Key, "after the boot", "")
			read := issueOf(t, pool, engine, root.Key)
			fact := intake.CloseRoot{Issue: root.Key, Reason: "The person answered: close it.", By: subArchitect(t, root.Key), Generation: read.Generation}
			var want *intake.Refusal
			if stale {
				fact.Generation--
				want = fact.StaleGeneration(read.Generation)
			}
			before := heldRecordOf(t, pool, engine, read.Key)
			judged := judgedReadOnly(t, pool, func(ctx context.Context, tx pgx.Tx) (*intake.Refusal, error) {
				return engine.CloseRootRefusal(ctx, tx, fact)
			})
			refusedAsTheRecordSays(t, "the close_root route's judgement of "+read.Key, judged, true, want)
			result := applyFacts(t, pool, engine)("close", fact)
			refusedAsTheRecordSays(t, "the close_root of "+read.Key, result.Refusal, result.Unspent, want)
			if now := heldRecordOf(t, pool, engine, read.Key); !reflect.DeepEqual(now, before) {
				t.Fatalf("the refused close_root changed %s:\n before %+v\n after  %+v", read.Key, before, now)
			}
		})
	}
}

// seedSecondSink writes task z beside task a of key's plan at generation, with one implementer step
// and, as a has, an empty stored needs array, and marks the plan's version as stored before intake
// recorded needs (issue_plans.needs_unrecorded), as only the upgrade does, so the plan is held
// (record.HoldPlanSinks). The seed fails unless it writes exactly one task.
func seedSecondSink(t *testing.T, pool *pgxpool.Pool, key string, generation uint64) {
	t.Helper()
	seedRecord(t, pool, func(tx pgx.Tx) error {
		tag, err := tx.Exec(t.Context(), `insert into plan_tasks (issue, generation, task, plan_version, block_text, state)
			select issue, generation, 'z', plan_version, 'Do z.', 'waiting' from plan_tasks
			where issue = $1 and generation = $2 and task = 'a'`, key, int64(generation))
		if err != nil {
			return err
		}
		if tag.RowsAffected() != 1 {
			return fmt.Errorf("the seed of task z beside task a of %s wrote %d rows, want 1", key, tag.RowsAffected())
		}
		if _, err = tx.Exec(t.Context(), `insert into plan_steps (issue, generation, task, position, role, type)
			values ($1, $2, 'z', 1, 'implementer', 'implementation')`, key, int64(generation)); err != nil {
			return err
		}
		_, err = tx.Exec(t.Context(), `update issue_plans set needs_unrecorded = true where issue = $1 and generation = $2`, key, int64(generation))
		return err
	})
}

// judgedReadOnly runs judge, a route's judgement before it writes, in a read-only transaction of
// one snapshot with a commit scope, as the route does (api's readAndJudge, refusedBeforeRead):
// the hold's refusal logs its line on that scope's commit.
func judgedReadOnly(t *testing.T, pool *pgxpool.Pool, judge func(ctx context.Context, tx pgx.Tx) (*intake.Refusal, error)) *intake.Refusal {
	t.Helper()
	var refusal *intake.Refusal
	if err := store.TransactWith(t.Context(), pool, pgx.TxOptions{AccessMode: pgx.ReadOnly, IsoLevel: pgx.RepeatableRead}, func(ctx context.Context, tx pgx.Tx) error {
		var err error
		refusal, err = judge(ctx, tx)
		return err
	}); err != nil {
		t.Fatalf("judge read-only: %v", err)
	}
	return refusal
}

// refusedAsTheRecordSays fails t unless refusal, what answered, is want, unspent, and names nothing
// of the held plan, or, where want is nil, 409 PLAN_SINKS_HELD, unspent, with the words that name
// the version that ends the hold.
func refusedAsTheRecordSays(t *testing.T, what string, refusal *intake.Refusal, unspent bool, want *intake.Refusal) {
	t.Helper()
	if want == nil {
		if refusal == nil || refusal.Status != 409 || refusal.Code != sinksHeldCode || !unspent || !strings.Contains(refusal.Message, sinksVersionWords) {
			t.Fatalf("%s = %+v (unspent %v), want 409 %s unspent with the words that name the version", what, refusal, unspent, sinksHeldCode)
		}
		return
	}
	if !reflect.DeepEqual(refusal, want) || !unspent {
		t.Fatalf("%s = %+v (unspent %v), want the refusal %+v, unspent", what, refusal, unspent, want)
	}
	if strings.Contains(refusal.Message, "no task needs") || strings.Contains(refusal.Message, sinksVersionWords) {
		t.Fatalf("%s names the held plan: %q", what, refusal.Message)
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
