package admit

import (
	"context"
	"io"
	"log/slog"
	"maps"
	"reflect"
	"slices"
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
	"github.com/sjawhar/legion/daemon/internal/store"
	"github.com/sjawhar/legion/daemon/internal/workflow"
	"github.com/sjawhar/legion/daemon/internal/workflow/workflowtest"
)

// toldMarks counts the marks the engine takes of a retro-held notice (workflow's tellRetroHeld),
// which every read of the release of a parent a Dispatch child holds before its retro takes: every
// read and write is the real store's.
type toldMarks struct {
	record.Store
	marks int
}

func (s *toldMarks) MarkProcessed(ctx context.Context, tx pgx.Tx, source, eventID string) (bool, error) {
	if source == "retro-held-told" {
		s.marks++
	}
	return s.Store.MarkProcessed(ctx, tx, source, eventID)
}

// useDefaultPlanSource marks a custom test line as the default task's integration work.
func useDefaultPlanSource(t *testing.T, pool *pgxpool.Pool, key string, generation uint64) {
	t.Helper()
	updated, err := pool.Exec(t.Context(), "update issue_plans set source = $1 where issue = $2 and generation = $3",
		record.PlanSourceDefault, key, int64(generation))
	if err != nil || updated.RowsAffected() != 1 {
		t.Fatalf("set the default plan source on %s at generation %d: %d rows, %v", key, generation, updated.RowsAffected(), err)
	}
}

func seedLegacyChildRetroHold(t *testing.T, pool *pgxpool.Pool, source string) {
	t.Helper()
	spSeedParent(t, pool, spParent, phase.Retro, false, nil)
	planByOwner(t, pool, spParent, record.TaskPlace{Kind: record.PlaceRetro})
	held := issue(t, pool, spParent)
	if source == record.PlanSourceDefault {
		useDefaultPlanSource(t, pool, spParent, held.Generation)
	}
	held.Phase, held.Hold = phase.Held, &record.Hold{From: phase.Retro, Reason: record.HoldForChildren}
	putIssue(t, pool, held)
	seedMirrorChild(t, pool, spChild, "backlog", spParent)
}

// An old held/children row still waits for a child its architect never released. Closing such a
// child changes only the Dispatch mirror, so admission must release the saved retro itself.
func TestAParentHeldForAChildNeverReleasedStartsItsRetroWhenDispatchClosesIt(t *testing.T) {
	t.Parallel()
	pool := migratedPool(t)
	admission := quiet(t, 2)
	seedLegacyChildRetroHold(t, pool, record.PlanSourceDefault)

	spPass(t, pool, admission)
	spPass(t, pool, admission)

	assertHeldForChildren(t, pool, spParent, "while "+spChild+" is open in Dispatch")
	want := []record.Notice{{Kind: "retro-held", Role: claim.RoleImplementer, Phase: phase.Retro, Reason: spParent + " passed its last step, and Legion holds it before its retro " +
		"while these Dispatch children of it are open: " + spChild + " (backlog). " +
		"A parent is accepted after its children, a child that runs as a tree of its own included: run each one to done, releasing one that was never released. " +
		"A child of another project is not yours to release or end: it runs as the top of a tree of its own, in its own project, " +
		"once it has the legion label, and its own architect or a person moves it. " +
		"A child that runs as a tree of its own is moved by its own architect or a person. " +
		"Legion starts its merger and its retro together, or its retro alone on a run that started before this release, " +
		"by itself once nothing holds it any longer: no issue beneath it is still in the workflow and not in verifying, " +
		"no root that rests on its approval is still in the workflow, and no Dispatch child of it is open. " +
		record.StatusNotTakenYet + " " + record.EndChildRule}}
	if got := gateNotices(t, pool, spParent, "retro-held"); !reflect.DeepEqual(got, want) {
		t.Fatalf("the retro-held notices after two passes = %+v, want %+v", got, want)
	}

	spMirror(t, pool, spChild, "done", spParent, 2)
	spPass(t, pool, admission)

	assertRetroStarted(t, pool, spParent, "once Dispatch closed "+spChild)
	if got := gateNotices(t, pool, spParent, "retro-held"); len(got) != 1 {
		t.Fatalf("%s was told %d retro-held notices in all, want the one", spParent, len(got))
	}
}

func TestAdmissionReleasesALegacyOwnerPlanRetroDespiteAnUnboundChild(t *testing.T) {
	t.Parallel()
	pool := migratedPool(t)
	admission := quiet(t, 2)
	seedLegacyChildRetroHold(t, pool, record.PlanSourceOwner)
	assertHeldForChildren(t, pool, spParent, "before admission")

	spPass(t, pool, admission)
	spPass(t, pool, admission)

	assertRetroStarted(t, pool, spParent, "with the unbound child still open")
	if told := gateNotices(t, pool, spParent, "retro-held"); len(told) != 0 {
		t.Fatalf("legacy hold notices for the owner plan = %+v, want none while its retro starts", told)
	}
}

func TestAdmissionStartsTheDefaultTasksRetroOnceItsUnreleasedChildCloses(t *testing.T) {
	t.Parallel()
	for _, source := range []string{record.PlanSourceDefault, record.PlanSourceOwner} {
		t.Run(source, func(t *testing.T) {
			pool := migratedPool(t)
			admission := pwAdmission(t, 2)
			spSeedParent(t, pool, spParent, phase.Testing, true, nil)
			version, tasks, steps := ownersPlanRows(t, spParent, spParent, 1, record.PlanTask{State: record.TaskWaiting})
			steps[1].Role, steps[1].Type = "tester", "testing"
			inTx(t, pool, func(tx pgx.Tx) {
				if err := replaceSeededPlan(t.Context(), tx, record.NewStore(), spParent, version, tasks, steps, phase.Testing); err != nil {
					t.Fatalf("seed implementer and tester steps with no acceptance step: %v", err)
				}
			})
			if source == record.PlanSourceDefault {
				useDefaultPlanSource(t, pool, spParent, version.Generation)
			}
			pwPullRequest(t, pool, spParent, record.PullRequestOpen)
			seedMirrorChild(t, pool, spChild, "backlog", spParent)

			const summary = "Rollback and recovery tests passed."
			const report = `{"summary":"the rollback restored the old data"}`
			pwApplied(t, pool, admission, "api", "tested", intake.HandoffComplete{Issue: spParent, Generation: 1,
				Task: "a", Role: claim.RoleTester, Claim: pwRoleToken(t, spParent, claim.RoleTester),
				Commit: "head-42", Summary: summary, Verdict: "pass", HandoffRecord: "test-1", HandoffVersion: 1,
				Report: report, Session: "test-session"})

			if source == record.PlanSourceDefault {
				got := issue(t, pool, spParent)
				wait := got.ChildrenWait
				stored := storedPlanAt(t, pool, spParent, got.Generation)
				if got.Phase != phase.AwaitingChildren || got.Hold != nil || got.Status != "in_progress" ||
					wait == nil || wait.Start != phase.Retro || !slices.Equal(wait.Children, []string{spChild}) ||
					!strings.Contains(wait.Task, report) || !strings.Contains(wait.Reason, spChild+" (backlog)") {
					t.Fatalf("the parent after its tester's pass = %s, status %s, hold %+v, child wait %+v; want a saved retro naming the report and open child",
						got.Phase, got.Status, got.Hold, wait)
				}
				if stored == nil || len(stored.Tasks) != 1 || stored.Tasks[0].ID != wait.Owner ||
					stored.Tasks[0].State != record.TaskRunning || stored.Tasks[0].HoldReason != "" ||
					stored.Tasks[0].Place != (record.TaskPlace{Kind: record.PlaceRetro}) {
					t.Fatalf("the stored plan = %+v, want the wait's owner running at retro with no legacy hold", stored)
				}
				if holdsSlot(t, pool, spParent) {
					t.Fatalf("the parent kept an admission slot while its retro waited: %+v", slots(t, pool))
				}
				spPass(t, pool, admission)
				if after := issue(t, pool, spParent); after.Phase != phase.AwaitingChildren || !sameHeldStart(after.ChildrenWait, wait) {
					t.Fatalf("a pass with the child open changed the saved retro: phase %s, wait %+v", after.Phase, after.ChildrenWait)
				}
				if starts := pwWorkerStarts(t, pool, spParent); len(starts) != 0 {
					t.Fatalf("worker starts with a child open = %+v, want none", starts)
				}
				if told := spNotices(t, pool, spParent); len(told) != 1 || told[0].Role != claim.RoleArchitect ||
					told[0].Phase != phase.Testing || told[0].Summary != summary || told[0].Verdict != "pass" ||
					!strings.Contains(told[0].Reason, "holding the start of retro: the tester completed testing.") ||
					!strings.Contains(told[0].Reason, "The default task waits for this included work: "+spChild+" (backlog).") {
					t.Fatalf("child-wait notices = %+v, want one naming the tester's pass and the child holding retro", told)
				}
				spMirror(t, pool, spChild, "done", spParent, 2)
				spPass(t, pool, admission)
			}

			start, _ := keptWorkerStart(t, pool, spParent, claim.RoleImplementer)
			spPass(t, pool, admission)
			assertRetroStarted(t, pool, spParent, "after admission reconciled")
			if again, _ := keptWorkerStart(t, pool, spParent, claim.RoleImplementer); again != start {
				t.Fatalf("the next admission pass replaced retro start %d with %d", start, again)
			}
			if got := issue(t, pool, spParent); got.ChildrenWait != nil || got.Generation != 1 {
				t.Fatalf("the parent after admission reconciled has wait %+v at generation %d; want no wait at generation 1", got.ChildrenWait, got.Generation)
			}
			if starts := pwWorkerStarts(t, pool, spParent); len(starts) != 1 || !strings.Contains(starts[0].task, report) {
				t.Fatalf("worker starts = %+v, want one retro carrying the tester's report", starts)
			}
			if told := gateNotices(t, pool, spParent, "retro-held"); len(told) != 0 {
				t.Fatalf("a new tester pass queued legacy retro-held notices: %+v", told)
			}
			wantNotices := 0
			if source == record.PlanSourceDefault {
				wantNotices = 1
			}
			if told := spNotices(t, pool, spParent); len(told) != wantNotices {
				t.Fatalf("child-wait notices after admission reconciled = %+v, want %d", told, wantNotices)
			}
			spNoChildStop(t, pool, spParent)
		})
	}
}

// The admission pass reads the release of a parent held before its retro only where its facts
// show nothing holding it or show a hold other than the one the last pass that read it found
// (readsHeldRetro): the parent here is held for a Dispatch child its architect never released. The
// first pass reads it and tells its architect the hold; a second pass over the same facts reads
// nothing of it, so the engine takes no mark of a notice. A second child filed under it changes
// the facts, and the pass after it reads the parent again, tells nothing new, since the same hold
// holds it, and leaves it held. Once Dispatch closes both, the pass starts the retro.
func TestAPassReadsAHeldParentOnlyWhenItsFactsChange(t *testing.T) {
	t.Parallel()
	const secondChild = "LEGION-302"
	pool := migratedPool(t)
	marks := &toldMarks{Store: record.NewStore()}
	log := slog.New(slog.NewTextHandler(io.Discard, nil))
	engine := workflow.New(marks, workflow.Config{Project: testProject, Repositories: testRepositories, Steps: config.DesignGate("").Steps(),
		Clock: func() time.Time { return fixedNow }}, log, workflowtest.Core)
	admission := New(record.NewStore(), engine, 2, testProject, log)
	admission.now = func() time.Time { return fixedNow }
	seedLegacyChildRetroHold(t, pool, record.PlanSourceDefault)

	spPass(t, pool, admission)
	if marks.marks != 1 {
		t.Fatalf("the first pass took %d marks of a retro-held notice, want one: it reads the parent", marks.marks)
	}
	spPass(t, pool, admission)
	if marks.marks != 1 {
		t.Fatalf("the second pass took %d marks of a retro-held notice in all, want the first pass's one: its facts are the same", marks.marks)
	}

	seedMirrorChild(t, pool, secondChild, "backlog", spParent)
	spPass(t, pool, admission)

	if marks.marks != 2 {
		t.Fatalf("the pass after %s was filed took %d marks in all, want two: its facts changed", secondChild, marks.marks)
	}
	assertHeldForChildren(t, pool, spParent, "while "+spChild+" and "+secondChild+" are open in Dispatch")
	if got := gateNotices(t, pool, spParent, "retro-held"); len(got) != 1 {
		t.Fatalf("%s was told %d retro-held notices, want the one: the same hold holds it", spParent, len(got))
	}

	spMirror(t, pool, spChild, "done", spParent, 2)
	spMirror(t, pool, secondChild, "done", spParent, 2)
	spPass(t, pool, admission)

	assertRetroStarted(t, pool, spParent, "once Dispatch closed both children")
}

// The memory of the reads of held parents (retroHeldReads) holds only the parents the last pass's
// facts hold before their retro: a pass drops the read of a parent its facts no longer hold so, one
// whose retro a settle started or one that left the workflow (forgetRetroHeldReads). A pass's hook
// that runs once a later pass has begun, as the commit watcher runs one late after a lost commit
// reply, writes nothing (rememberHeldRetro): it would put an older read over the later pass's.
func TestTheHeldRetroMemoryHoldsOnlyHeldParentsAndNoLateRead(t *testing.T) {
	t.Parallel()
	const kept, released, late = "LEGION-310", "LEGION-311", "LEGION-312"
	pool := migratedPool(t)
	admission := quiet(t, 2)
	read := retroHeldRead{moved: fixedNow, holds: record.RetroHolds{Open: []string{"LEGION-319"}}}
	remember := func(pass uint64, key string) {
		t.Helper()
		if err := store.Transact(t.Context(), pool, func(ctx context.Context, _ pgx.Tx) error {
			admission.rememberHeldRetro(ctx, pass, key, read)
			return nil
		}); err != nil {
			t.Fatalf("commit the pass that read %s: %v", key, err)
		}
	}
	remembered := func() []string { return slices.Sorted(maps.Keys(admission.retroHeldReads)) }

	first := admission.forgetRetroHeldReads(map[string]record.RetroHolds{kept: read.holds, released: read.holds})
	remember(first, kept)
	remember(first, released)
	if got := remembered(); !slices.Equal(got, []string{kept, released}) {
		t.Fatalf("the first pass's commit left the reads of %v, want %s and %s", got, kept, released)
	}

	admission.forgetRetroHeldReads(map[string]record.RetroHolds{kept: read.holds, late: read.holds})
	remember(first, late)
	if got := remembered(); !slices.Equal(got, []string{kept}) {
		t.Fatalf("after the second pass and the first pass's late hook the memory holds the reads of %v, want %s alone: %s is held no longer, and the hook of %s ran after a later pass began",
			got, kept, released, late)
	}
}
