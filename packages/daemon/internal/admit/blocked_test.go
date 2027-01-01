package admit

import (
	"context"
	"fmt"
	"io"
	"log/slog"
	"reflect"
	"slices"
	"testing"
	"time"

	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgxpool"

	"github.com/cybermonklabs/legion/packages/daemon/internal/blockers"
	"github.com/cybermonklabs/legion/packages/daemon/internal/config"
	"github.com/cybermonklabs/legion/packages/daemon/internal/dispatch"
	"github.com/cybermonklabs/legion/packages/daemon/internal/intake"
	"github.com/cybermonklabs/legion/packages/daemon/internal/phase"
	"github.com/cybermonklabs/legion/packages/daemon/internal/record"
	"github.com/cybermonklabs/legion/packages/daemon/internal/workflow"
	"github.com/cybermonklabs/legion/packages/daemon/internal/workflow/workflowtest"
)

func quiet(t *testing.T, cap int) *Admission {
	t.Helper()
	return newAdmission(t, cap, slog.New(slog.NewTextHandler(io.Discard, nil)))
}

type drawSource struct{ next func(uint64) (uint64, error) }

func (s *drawSource) draw(bound uint64) (uint64, error) { return s.next(bound) }

func quietDrawing(t *testing.T, cap int) (*Admission, *drawSource) {
	t.Helper()
	source := &drawSource{next: refusingSource(t)}
	return newAdmissionDrawing(t, testProject, cap, config.DesignGate("").Steps(), slog.New(slog.NewTextHandler(io.Discard, nil)), source.draw), source
}

func seedMirror(t *testing.T, pool *pgxpool.Pool, key, status string, waits ...string) {
	t.Helper()
	seedMirrorIn(t, pool, testProject, key, status, waits...)
}

func seedMirrorIn(t *testing.T, pool *pgxpool.Pool, project, key, status string, waits ...string) {
	t.Helper()
	inTx(t, pool, func(tx pgx.Tx) {
		reading := record.DispatchReading{Key: key, Project: project, Seq: 1,
			Status: record.Carry(status), Parent: record.Carry(""), Blockers: record.Carry(waits)}
		if err := record.NewStore().PutDispatchIssue(context.Background(), tx, reading); err != nil {
			t.Fatalf("seed the mirror of %s: %v", key, err)
		}
	})
}

func applyMirrored(t *testing.T, pool *pgxpool.Pool, admission *Admission, eventID string, fact intake.DispatchIssue, engine intake.Handler) {
	t.Helper()
	applyAsTheDaemon(t, pool, admission, "dispatch", eventID, fact, engine)
}

func applyAsTheDaemon(t *testing.T, pool *pgxpool.Pool, admission *Admission, source, eventID string, fact intake.Fact, engine intake.Handler) {
	t.Helper()
	mirror := blockers.NewMirror(record.NewStore(), testProject)
	if _, err := applyRankedFact(t, context.Background(), pool, source, eventID, fact, mirror, engine, admission); err != nil {
		t.Fatalf("ApplyFact %s/%s: %v", source, eventID, err)
	}
}

func TestABlockedRootIsSkippedAndTheNextRootTakesItsSlot(t *testing.T) {
	t.Parallel()
	pool := migratedPool(t)
	admission := quiet(t, 1)
	seedWaiting(t, pool, "LEGION-FIRST", "A")
	seedWaiting(t, pool, "LEGION-SECOND", "B")
	seedMirror(t, pool, "LEGION-FIRST", "todo", "LEGION-BLOCKER")
	seedMirror(t, pool, "LEGION-BLOCKER", "in_progress")
	seedMirror(t, pool, "LEGION-SECOND", "todo")

	tick(t, pool, admission, "tick")

	assertSlots(t, pool, []record.Slot{{Issue: "LEGION-SECOND", Index: 0, AdmittedAt: fixedNow}})
	if first := issue(t, pool, "LEGION-FIRST"); first.Status != "todo" || first.Phase != phase.Admitted {
		t.Fatalf("the blocked root = %s in %s, want it left waiting in todo at admitted", first.Status, first.Phase)
	}
	assertWaiting(t, pool, []string{"LEGION-FIRST"})
}

func TestABlockerThatIsNotDoneHoldsTheRoot(t *testing.T) {
	t.Parallel()
	for _, status := range []string{"backlog", "icebox", "in_progress", "todo"} {
		t.Run("a blocker in "+status, func(t *testing.T) {
			pool := migratedPool(t)
			seedWaiting(t, pool, "LEGION-ROOT", "A")
			seedMirror(t, pool, "LEGION-ROOT", "todo", "LEGION-BLOCKER")
			seedMirror(t, pool, "LEGION-BLOCKER", status)

			tick(t, pool, quiet(t, 1), "tick")

			assertSlots(t, pool, nil)
		})
	}
	t.Run("a blocker the daemon has no record of", func(t *testing.T) {
		pool := migratedPool(t)
		seedWaiting(t, pool, "LEGION-ROOT", "A")
		seedMirror(t, pool, "LEGION-ROOT", "todo", "LEGION-UNKNOWN")

		tick(t, pool, quiet(t, 1), "tick")

		assertSlots(t, pool, nil)
		assertEffects(t, pool, nil)
	})
}

func TestTheRootIsAdmittedOnItsLastBlockersCloseExactlyAsAnUnblockedOneIs(t *testing.T) {
	t.Parallel()
	seed := func(t *testing.T, pool *pgxpool.Pool, blockerStatus string) {
		t.Helper()
		seedSlotted(t, pool, "LEGION-OTHER", "A")
		seedWaiting(t, pool, "LEGION-ROOT", "B")
		putIssue(t, pool, record.Issue{Key: "LEGION-BLOCKER", Repo: "acme/widgets", DefaultBranch: "main", GitHubRepo: "acme/widgets",
			Project: testProject, Title: "the blocker", Tree: "LEGION-OTHER", Parent: new("LEGION-OTHER"), Phase: phase.Implementing,
			Generation: 1, Status: blockerStatus, Rank: "C", LastDispatchSeq: 1})
		seedMirror(t, pool, "LEGION-ROOT", "todo", "LEGION-BLOCKER")
		seedMirror(t, pool, "LEGION-BLOCKER", blockerStatus)
	}

	control := migratedPool(t)
	seed(t, control, "done")
	tick(t, control, quiet(t, 2), "tick")

	subject := migratedPool(t)
	admission := quiet(t, 2)
	seed(t, subject, "in_progress")
	tick(t, subject, admission, "tick")
	assertSlots(t, subject, []record.Slot{{Issue: "LEGION-OTHER", Index: 0, AdmittedAt: fixedNow}})
	assertEffects(t, subject, nil)

	applyMirrored(t, subject, admission, "blocker-done", intake.DispatchIssue{
		Key: "LEGION-BLOCKER", ResolvedRepo: "acme/widgets", Seq: 5, Type: "issue.updated", Status: "done",
		Title: "the blocker", Parent: "LEGION-OTHER", Rank: "C"}, engineStub{})

	if got, want := effects(t, subject), effects(t, control); !reflect.DeepEqual(got, want) {
		t.Fatalf("the admission of the unblocked root wrote %#v, want the rows a control admission writes, %#v", got, want)
	}
	if got, want := withoutMovement(issue(t, subject, "LEGION-ROOT")), withoutMovement(issue(t, control, "LEGION-ROOT")); !reflect.DeepEqual(got, want) {
		t.Fatalf("the admitted root = %#v, want the record a control admission leaves, %#v", got, want)
	}
	if got, want := slots(t, subject), slots(t, control); !reflect.DeepEqual(got, want) {
		t.Fatalf("slots = %#v, want a control admission's, %#v", got, want)
	}
}

func TestTheCloseOfABlockerLegionKeepsNoRecordOfAdmitsTheRoot(t *testing.T) {
	t.Parallel()
	const root, blocker = "LEGION-ROOT", "LEGION-OUTSIDE"
	moved := func(seq int64, status string) intake.DispatchIssue {
		return intake.DispatchIssue{Key: blocker, ResolvedRepo: "acme/widgets", Seq: seq, Type: "issue.updated",
			Status: status, Title: "someone else's work", Rank: "Z"}
	}
	for _, tc := range []struct {
		name   string
		before []intake.DispatchIssue
	}{
		{name: "a blocker that never stood in todo", before: []intake.DispatchIssue{moved(2, "backlog")}},
		{name: "a blocker in todo without the label", before: []intake.DispatchIssue{moved(2, "todo")}},
	} {
		t.Run(tc.name, func(t *testing.T) {
			pool := migratedPool(t)
			admission := quiet(t, 1)
			seedWaiting(t, pool, root, "A")
			seedMirror(t, pool, root, "todo", blocker)

			for i, event := range tc.before {
				applyMirrored(t, pool, admission, fmt.Sprintf("before-%d", i), event, engineStub{})
			}
			assertSlots(t, pool, nil)
			assertWaiting(t, pool, []string{root})

			applyMirrored(t, pool, admission, "blocker-done", moved(5, "done"), engineStub{})

			assertSlots(t, pool, []record.Slot{{Issue: root, Index: 0, AdmittedAt: fixedNow}})
			assertWaiting(t, pool, nil)
			if got := maybeIssue(t, pool, blocker); got != nil {
				t.Fatalf("the blocker Legion keeps no record of was recorded = %#v, want no record of it", got)
			}
		})
	}
}

func TestEveryFactOfAnIssueLegionKeepsNoRecordOfIsALook(t *testing.T) {
	t.Parallel()
	const root, blocker, observed = "LEGION-ROOT", "LEGION-BLOCKER", "LEGION-OUTSIDE"
	for _, tc := range []struct {
		name string
		cap  int
		hold bool
		fact intake.DispatchIssue
	}{
		{name: "a move out of todo", cap: 1, fact: intake.DispatchIssue{Key: observed, ResolvedRepo: "acme/widgets",
			Seq: 2, Type: "issue.updated", Status: "backlog", Title: observed, Rank: "M"}},
		{name: "a todo nobody handed to Legion, its slot taken", cap: 1, fact: unlabelledTodo(observed)},
		{name: "a todo nobody handed to Legion, a slot still free", cap: 2, fact: unlabelledTodo(observed)},
		{name: "a stale replay of a held key", cap: 1, hold: true, fact: intake.DispatchIssue{Key: observed, ResolvedRepo: "acme/widgets",
			Seq: 3, Type: "issue.updated", Status: "todo", Title: observed, Rank: "M", HandedOver: handed}},
	} {
		t.Run(tc.name, func(t *testing.T) {
			pool := migratedPool(t)
			admission := quiet(t, tc.cap)
			registerController(t, pool)
			seedWaiting(t, pool, root, "A")
			seedMirror(t, pool, root, "todo", blocker)
			if tc.hold {
				reconcileWithPosition(t, pool, admission, []dispatch.IssueSummary{
					{Key: observed, ResolvedRepo: "acme/widgets", Title: observed, Status: "backlog", Rank: "M", HandedOver: handed, LastSeq: 5},
				}, 10, 2, false)
				if !admission.Held() {
					t.Fatalf("Held() = false, want %s held behind the stream", observed)
				}
			}
			assertSlots(t, pool, nil)
			seedMirror(t, pool, blocker, "done")

			applyMirrored(t, pool, admission, "observed", tc.fact, engineStub{})

			assertSlots(t, pool, []record.Slot{{Issue: root, Index: 0, AdmittedAt: fixedNow}})
			if got := maybeIssue(t, pool, observed); got != nil {
				t.Fatalf("%s was recorded = %#v, want no record of it", observed, got)
			}
			assertControllerNotices(t, pool, nil)
		})
	}
}

func TestABlockerAddedToAWaitingRootStopsItAndTakenOffLetsItThrough(t *testing.T) {
	t.Parallel()
	pool := migratedPool(t)
	admission := quiet(t, 1)
	seedWaiting(t, pool, "LEGION-ROOT", "A")
	seedMirror(t, pool, "LEGION-ROOT", "todo")
	root := func(seq int64, waits ...string) intake.DispatchIssue {
		return intake.DispatchIssue{Key: "LEGION-ROOT", ResolvedRepo: "acme/widgets", Seq: seq, Type: "issue.updated",
			Status: "todo", Title: "LEGION-ROOT", Rank: "A", HandedOver: handed, Blockers: waits}
	}

	applyMirrored(t, pool, admission, "blocked", root(2, "LEGION-UNKNOWN"), engineStub{})
	assertSlots(t, pool, nil)
	assertEffects(t, pool, nil)

	applyMirrored(t, pool, admission, "unblocked", root(3), engineStub{})
	assertSlots(t, pool, []record.Slot{{Issue: "LEGION-ROOT", Index: 0, AdmittedAt: fixedNow}})
}

func TestAChildOfABlockedRootIsRecordedUnderItAndNotAsARootOfItsOwn(t *testing.T) {
	t.Parallel()
	pool := migratedPool(t)
	admission := quiet(t, 1)
	seedWaiting(t, pool, "LEGION-ROOT", "A")
	seedMirror(t, pool, "LEGION-ROOT", "todo", "LEGION-UNKNOWN")

	applyMirrored(t, pool, admission, "child-todo", intake.DispatchIssue{
		Key: "LEGION-CHILD", ResolvedRepo: "acme/widgets", Seq: 2, Type: "issue.updated", Status: "todo",
		Title: "a child", Parent: "LEGION-ROOT", Rank: "B"}, admission.engine)

	child := issue(t, pool, "LEGION-CHILD")
	if child.Tree != "LEGION-ROOT" || child.Parent == nil || *child.Parent != "LEGION-ROOT" || child.Phase != phase.Admitted {
		t.Fatalf("the child = tree %s parent %v in %s, want it recorded under LEGION-ROOT at admitted", child.Tree, child.Parent, child.Phase)
	}
	assertSlots(t, pool, nil)
	assertWaiting(t, pool, []string{"LEGION-ROOT"})
}

func TestASlotIsFreeWhenEveryRootInTheQueueIsBlocked(t *testing.T) {
	t.Parallel()
	pool := migratedPool(t)
	admission := quiet(t, 1)
	registerController(t, pool)
	seedSlotted(t, pool, "LEGION-ACTIVE", "A")
	seedWaiting(t, pool, "LEGION-WAITING", "B")
	seedMirror(t, pool, "LEGION-WAITING", "todo", "LEGION-UNKNOWN")

	applyMirrored(t, pool, admission, "phase-done", intake.DispatchIssue{
		Key: "LEGION-ACTIVE", ResolvedRepo: "acme/widgets", Seq: 2, Type: "issue.updated", Status: "in_progress",
		Title: "active", Rank: "A", HandedOver: handed}, engineStub{store: record.NewStore(), done: "LEGION-ACTIVE"})

	assertSlots(t, pool, nil)
	assertControllerNotices(t, pool, nil)
}

func TestATreeAlreadyRunningIsUntouchedWhenABlockerIsAddedToItsIssue(t *testing.T) {
	t.Parallel()
	pool := migratedPool(t)
	admission := quiet(t, 1)
	seedSlotted(t, pool, "LEGION-ACTIVE", "A")

	applyMirrored(t, pool, admission, "blocked", intake.DispatchIssue{
		Key: "LEGION-ACTIVE", ResolvedRepo: "acme/widgets", Seq: 2, Type: "issue.updated", Status: "in_progress",
		Title: "active", Rank: "A", HandedOver: handed, Blockers: []string{"LEGION-UNKNOWN"}}, engineStub{})

	assertSlots(t, pool, []record.Slot{{Issue: "LEGION-ACTIVE", Index: 0, AdmittedAt: fixedNow}})
	if active := issue(t, pool, "LEGION-ACTIVE"); active.Status != "in_progress" {
		t.Fatalf("the running root = %s, want it left in_progress", active.Status)
	}
}

// TestACandidateThatCarriesARunIsAdmittedWhateverItsLinksSay: a candidate that carries a run takes a slot though its
// blocked_by link names an issue nobody knows, and one that carries none waits, whichever door brings it to admission.
// Dispatch creates an issue in triage at sequence 1. The hand-over's Dispatch event and the outbox's hand-over start
// from an orphan that the record and the mirror show at in_progress at sequence 3. The event at sequence 4 proves its
// own move to todo (StatusChanged); the outbox's fact carries the move's sequence it read (TodoMoveSeq 4) while the
// mirror still shows sequence 3. A person's labelling starts from an orphan the person moved to todo at sequence 4
// while it had no label: the daemon recorded that move and its sequence (TodoMoveSeq) and started nothing. The label
// then comes at sequence 5 with no change of status, the workflow keeps the record as it stands, and ReadmissionOf
// takes the recorded move.
func TestACandidateThatCarriesARunIsAdmittedWhateverItsLinksSay(t *testing.T) {
	t.Parallel()
	const recorded, root, child = "LEGION-701", "LEGION-208", "LEGION-209"
	seedRecorded := func(t *testing.T, pool *pgxpool.Pool, at phase.Phase) {
		carried := record.Issue{Key: recorded, Repo: "acme/widgets", DefaultBranch: "main", GitHubRepo: "acme/widgets",
			Project: testProject, Title: "a carried root", Tree: recorded, Phase: at, Generation: 2,
			Status: "todo", Rank: "A", HandedOver: true}
		if at != phase.Admitted {
			carried.HandedOverFrom = "LEGION-700"
		}
		putIssue(t, pool, carried)
		seedMirrorChildAt(t, pool, recorded, "todo", "", 2, "LEGION-UNKNOWN")
	}
	seedOrphan := func(t *testing.T, pool *pgxpool.Pool, at phase.Phase, shown string, seq int64) record.Issue {
		t.Helper()
		seedLingeringHandovers(t, pool, root, child)
		seedMirrorChildAt(t, pool, child, shown, root, seq, "LEGION-UNKNOWN")
		carried := issue(t, pool, child)
		carried.Phase, carried.DispatchStatus, carried.LastDispatchSeq = at, shown, seq
		return carried
	}
	seedHandedOver := func(t *testing.T, pool *pgxpool.Pool, at phase.Phase) {
		putIssue(t, pool, seedOrphan(t, pool, at, "in_progress", 3))
	}
	seedAlreadyInTodo := func(t *testing.T, pool *pgxpool.Pool, at phase.Phase) {
		carried := seedOrphan(t, pool, at, "todo", 4)
		carried.Status, carried.TodoMoveSeq = "todo", carried.LastDispatchSeq
		putIssue(t, pool, carried)
	}
	for _, door := range []struct {
		name      string
		candidate string
		seed      func(*testing.T, *pgxpool.Pool, phase.Phase)
		arrive    func(*testing.T, *pgxpool.Pool, *Admission)
	}{
		{name: "a controller tick promoting a candidate already recorded mid-phase", candidate: recorded, seed: seedRecorded,
			arrive: func(t *testing.T, pool *pgxpool.Pool, admission *Admission) { tick(t, pool, admission, "tick") }},
		{name: "a hand-over's own Dispatch event", candidate: child, seed: seedHandedOver,
			arrive: func(t *testing.T, pool *pgxpool.Pool, admission *Admission) {
				fact := handOverEvent(child, root, 4)
				fact.Blockers = []string{"LEGION-UNKNOWN"}
				applyMirrored(t, pool, admission, "handover", fact, admission.engine)
			}},
		{name: "the outbox's direct consumption", candidate: child, seed: seedHandedOver,
			arrive: func(t *testing.T, pool *pgxpool.Pool, admission *Admission) {
				if _, err := applyRankedFact(t, context.Background(), pool, "outbox", "handover",
					intake.Handover{Issue: child, Tree: root, Generation: 1, Seq: 4, TodoMoveSeq: 4}, admission.engine, admission); err != nil {
					t.Fatalf("consume the hand-over: %v", err)
				}
			}},
		{name: "a person's labelling of an orphan", candidate: child, seed: seedAlreadyInTodo,
			arrive: func(t *testing.T, pool *pgxpool.Pool, admission *Admission) {
				applyMirrored(t, pool, admission, "person-labels", intake.DispatchIssue{Key: child, ResolvedRepo: "acme/widgets", Seq: 5, Type: "issue.updated",
					Status: "todo", Title: child, Parent: root, Rank: "B", HandedOver: handed, PersonActor: "smoke", Blockers: []string{"LEGION-UNKNOWN"}}, admission.engine)
			}},
	} {
		t.Run(door.name, func(t *testing.T) {
			for _, carry := range []struct {
				name string
				at   phase.Phase
			}{
				{name: "carrying a run", at: phase.Implementing},
				{name: "carrying no run", at: phase.Admitted},
			} {
				t.Run(carry.name, func(t *testing.T) {
					pool := migratedPool(t)
					admission := quiet(t, 1)
					door.seed(t, pool, carry.at)

					door.arrive(t, pool, admission)

					if carry.at == phase.Admitted {
						assertSlots(t, pool, nil)
						assertWaiting(t, pool, []string{door.candidate})
						return
					}
					assertSlots(t, pool, []record.Slot{{Issue: door.candidate, Index: 0, AdmittedAt: fixedNow}})
				})
			}
		})
	}
}

func TestATreeTakenBackAfterItsLingerStartsAgainWhateverItsLinksSay(t *testing.T) {
	t.Parallel()
	const root, blocker = "LEGION-LINGER", "LEGION-BLOCKER"
	for _, tc := range []struct {
		name    string
		lingers bool
	}{
		{name: "a root still lingering after its sign-off", lingers: true},
		{name: "a root whose linger has expired", lingers: false},
	} {
		t.Run(tc.name, func(t *testing.T) {
			pool := migratedPool(t)
			admission := quiet(t, 1)
			finished := record.Issue{Key: root, Repo: "acme/widgets", DefaultBranch: "main", GitHubRepo: "acme/widgets",
				Project: testProject, Title: "a finished tree", Tree: root, Phase: phase.Done, Generation: 3,
				Status: "done", Rank: "A", HandedOver: true, TakenBack: true, LastDispatchSeq: 1}
			if tc.lingers {
				until := fixedNow.Add(time.Hour)
				finished.LingerUntil = &until
			}
			putIssue(t, pool, finished)
			confirmNeverMerged(t, pool, root)
			seedMirror(t, pool, root, "done", blocker)
			seedMirror(t, pool, blocker, "in_progress")

			applyMirrored(t, pool, admission, "set-back", intake.DispatchIssue{Key: root, ResolvedRepo: "acme/widgets",
				Seq: 2, Type: "issue.updated", Status: "todo", StatusChanged: true, Title: "a finished tree", Rank: "A", HandedOver: handed,
				Blockers: []string{blocker}}, engineStub{})

			if got := issue(t, pool, root); got.Generation != 4 || got.Phase != phase.Admitted || !got.TakenBack || got.LingerUntil != nil {
				t.Fatalf("the tree taken back = %#v, want its next generation at admitted, still marked as having run, not lingering", got)
			}
			assertSlots(t, pool, []record.Slot{{Issue: root, Index: 0, AdmittedAt: fixedNow}})
			assertWaiting(t, pool, nil)
		})
	}
}

func TestABlockedRootThatLeftTheQueueAndCameBackIsStillChecked(t *testing.T) {
	t.Parallel()
	const root, blocker = "LEGION-758", "LEGION-BLOCKER"
	pool := migratedPool(t)
	admission := quiet(t, 1)
	seedWaiting(t, pool, root, "A")
	seedMirrorChildAt(t, pool, root, "todo", "", 2, blocker)
	seedMirrorChildAt(t, pool, blocker, "backlog", "", 2)
	moved := func(seq int64, status string) intake.DispatchIssue {
		return intake.DispatchIssue{Key: root, ResolvedRepo: "acme/widgets", Seq: seq, Type: "issue.updated",
			Status: status, StatusChanged: true, Title: root, Rank: "A", HandedOver: handed, Blockers: []string{blocker}}
	}

	tick(t, pool, admission, "tick")
	assertSlots(t, pool, nil)
	assertWaiting(t, pool, []string{root})

	applyMirrored(t, pool, admission, "to-backlog", moved(3, "backlog"), admission.engine)
	assertWaiting(t, pool, nil)

	applyMirrored(t, pool, admission, "back-to-todo", moved(4, "todo"), admission.engine)
	if got := issue(t, pool, root); got.TakenBack {
		t.Fatalf("the root back in todo = %#v, marked taken back though it never ran", got)
	}
	assertSlots(t, pool, nil)
	assertWaiting(t, pool, []string{root})
}

func TestANeverStartedChildHandedOverFromAFinishedTreeIsStillChecked(t *testing.T) {
	t.Parallel()
	const root, child, blocker = "LEGION-208", "LEGION-209", "LEGION-BLOCKER"
	pool := migratedPool(t)
	admission := quiet(t, 1)
	seedLingeringHandovers(t, pool, root, child)
	unstarted := issue(t, pool, child)
	unstarted.Phase, unstarted.DispatchStatus, unstarted.LastDispatchSeq = phase.Admitted, "in_progress", 3
	putIssue(t, pool, unstarted)
	seedMirrorChildAt(t, pool, child, "in_progress", root, 3, blocker)
	seedMirrorChildAt(t, pool, blocker, "in_progress", "", 3)

	applyMirrored(t, pool, admission, "handover", intake.DispatchIssue{Key: child, ResolvedRepo: "acme/widgets",
		Seq: 4, Type: "issue.updated", Status: "todo", Title: child, Parent: root, Rank: "B", HandedOver: handed,
		DaemonActor: true, StatusChanged: true, Blockers: []string{blocker}}, admission.engine)

	if got := issue(t, pool, child); got.Tree != child || got.Phase != phase.Admitted || got.TakenBack {
		t.Fatalf("the handed-over child = %#v, want a root of its own at admitted, carrying no mark", got)
	}
	assertSlots(t, pool, nil)
	assertWaiting(t, pool, []string{child})

	applyMirrored(t, pool, admission, "blocker-done", intake.DispatchIssue{Key: blocker, ResolvedRepo: "acme/widgets",
		Seq: 5, Type: "issue.closed", Status: "done", StatusChanged: true, Title: blocker, Rank: "Z"}, engineStub{})

	assertSlots(t, pool, []record.Slot{{Issue: child, Index: 0, AdmittedAt: fixedNow}})
}

func TestAHeldChildThatRanBeforeHandedOverFromAFinishedTreeIsStillChecked(t *testing.T) {
	t.Parallel()
	const root, child, blocker = "LEGION-208", "LEGION-209", "LEGION-BLOCKER"
	pool := migratedPool(t)
	admission := quiet(t, 1)
	seedLingeringHandovers(t, pool, root, child)
	rerun := issue(t, pool, child)
	rerun.Phase, rerun.TakenBack, rerun.DispatchStatus, rerun.LastDispatchSeq = phase.Admitted, true, "in_progress", 3
	putIssue(t, pool, rerun)
	seedMirrorChildAt(t, pool, child, "in_progress", root, 3, blocker)
	seedMirrorChildAt(t, pool, blocker, "in_progress", "", 3)

	applyMirrored(t, pool, admission, "handover", intake.DispatchIssue{Key: child, ResolvedRepo: "acme/widgets",
		Seq: 4, Type: "issue.updated", Status: "todo", Title: child, Parent: root, Rank: "B", HandedOver: handed,
		DaemonActor: true, StatusChanged: true, Blockers: []string{blocker}}, admission.engine)

	if got := issue(t, pool, child); got.Tree != child || got.Phase != phase.Admitted {
		t.Fatalf("the handed-over child = %#v, want a root of its own at admitted", got)
	}
	assertSlots(t, pool, nil)
	assertWaiting(t, pool, []string{child})

	applyMirrored(t, pool, admission, "blocker-done", intake.DispatchIssue{Key: blocker, ResolvedRepo: "acme/widgets",
		Seq: 5, Type: "issue.closed", Status: "done", StatusChanged: true, Title: blocker, Rank: "Z"}, engineStub{})

	assertSlots(t, pool, []record.Slot{{Issue: child, Index: 0, AdmittedAt: fixedNow}})
}

// A child set back to todo inside a running tree keeps its slot through its waits. The close of its
// root gives back every slot of the finished tree, and the hand-over then admits the child as a root of
// its own, which takes its place in the waiting line behind its open blocker. A pass that reads the
// child while the linger's end hands it over finds it changed and leaves its slot to the next pass, so
// the hand-over can arrive first: this test holds every pass until then, as the daemon's pass order did
// in the main CI run 53048535857 (TestBlockedIssuesAreNotStartedAgainstScratchDispatch). A child whose
// Dispatch parent is taken away while the root of its tree still runs leaves that tree as a root of its
// own and keeps the slot it holds there, beside the slot of the root it left: that tree gives back no slot.
func TestAChildLeavingItsTreeGivesBackTheSlotItHeldThereOnlyIfTheTreeFinished(t *testing.T) {
	t.Parallel()
	const root, child, blocker = "LEGION-208", "LEGION-209", "LEGION-BLOCKER"
	grantedInTree := fixedNow.Add(-time.Hour)
	for _, door := range []struct {
		name   string
		shown  string
		runs   bool
		arrive func(*testing.T, *pgxpool.Pool, *Admission)
	}{
		{name: "the outbox's direct consumption", shown: "in_progress",
			arrive: func(t *testing.T, pool *pgxpool.Pool, admission *Admission) {
				if _, err := applyRankedFact(t, context.Background(), pool, "outbox", "handover",
					intake.Handover{Issue: child, Tree: root, Generation: 1, Seq: 4, TodoMoveSeq: 4}, admission.engine, admission); err != nil {
					t.Fatalf("consume the hand-over: %v", err)
				}
			}},
		{name: "the hand-over's own Dispatch event", shown: "in_progress",
			arrive: func(t *testing.T, pool *pgxpool.Pool, admission *Admission) {
				fact := handOverEvent(child, root, 4)
				fact.Blockers = []string{blocker}
				applyMirrored(t, pool, admission, "handover", fact, admission.engine)
			}},
		{name: "a person's labelling of an orphan", shown: "todo",
			arrive: func(t *testing.T, pool *pgxpool.Pool, admission *Admission) {
				applyMirrored(t, pool, admission, "person-labels", intake.DispatchIssue{Key: child, ResolvedRepo: "acme/widgets", Seq: 5, Type: "issue.updated",
					Status: "todo", Title: child, Parent: root, Rank: "B", HandedOver: handed, PersonActor: "smoke", Blockers: []string{blocker}}, admission.engine)
			}},
		{name: "its Dispatch parent taken away while the root of its tree still runs", shown: "in_progress", runs: true,
			arrive: func(t *testing.T, pool *pgxpool.Pool, admission *Admission) {
				applyMirrored(t, pool, admission, "moved-out", intake.DispatchIssue{Key: child, ResolvedRepo: "acme/widgets", Seq: 4, Type: "issue.updated",
					Status: "in_progress", Title: child, ParentKnown: true, Ancestors: []string{}, AncestorsKnown: true, Rank: "B", HandedOver: handed}, admission.engine)
			}},
	} {
		t.Run(door.name, func(t *testing.T) {
			pool := migratedPool(t)
			capacity, held, waits := 1, record.Slot{Issue: child, Index: 0, AdmittedAt: grantedInTree}, []string{blocker}
			if door.runs {
				seedSlottedInPhase(t, pool, testProject, root, "A", phase.Planning, nil)
				parent := root
				putIssue(t, pool, record.Issue{Key: child, Repo: "acme/widgets", DefaultBranch: "main", GitHubRepo: "acme/widgets", Tree: root, Project: testProject,
					Title: child, Parent: &parent, Phase: phase.Planning, Generation: 1, Status: "in_progress", Rank: "B", LastDispatchSeq: 1, HandedOver: true})
				capacity, held.Index, waits = 2, 1, nil
			} else {
				seedLingeringHandovers(t, pool, root, child)
			}
			admission := quiet(t, capacity)
			seedMirrorChildAt(t, pool, child, door.shown, root, 3, waits...)
			seedMirrorChildAt(t, pool, blocker, "in_progress", "", 3)
			waiting := issue(t, pool, child)
			waiting.Phase, waiting.DispatchStatus, waiting.LastDispatchSeq = phase.Admitted, door.shown, 3
			if door.shown == "todo" {
				waiting.Status, waiting.TodoMoveSeq = "todo", 3
			}
			putIssue(t, pool, waiting)
			inTx(t, pool, func(tx pgx.Tx) {
				if err := record.NewStore().PutSlot(context.Background(), tx, held); err != nil {
					t.Fatalf("seed the slot %s holds in its tree: %v", child, err)
				}
			})

			door.arrive(t, pool, admission)

			if got := issue(t, pool, child); got.Tree != child || got.Phase != phase.Admitted {
				t.Fatalf("the child that left its tree = %#v, want a root of its own at admitted", got)
			}
			if door.runs {
				if got := slots(t, pool); !slices.ContainsFunc(got, func(slot record.Slot) bool { return slot.Issue == child && slot.AdmittedAt.Equal(grantedInTree) }) {
					t.Fatalf("Legion took back the slot %s holds in %s when it left that tree, whose root still runs; slots = %#v, want it kept as granted there at %v",
						child, root, got, grantedInTree)
				}
				assertSlots(t, pool, []record.Slot{{Issue: root, Index: 0, AdmittedAt: fixedNow}, held})
				assertWaiting(t, pool, nil)
				return
			}
			if got := slots(t, pool); len(got) != 0 {
				t.Fatalf("Legion granted %s a slot once its finished tree handed it over while it waits on %s; slots = %#v, want none: "+
					"the close of %s gave back the slot it held in that tree", child, blocker, got, root)
			}
			assertWaiting(t, pool, []string{child})
			if reading := tickReadingOf(t, pool, admission); !reflect.DeepEqual(reading.blocked, []record.BlockedIssue{{Issue: child, BlockedBy: []string{blocker}}}) {
				t.Fatalf("blocked = %#v, want %s named as waiting on %s", reading.blocked, child, blocker)
			}

			applyMirrored(t, pool, admission, "blocker-done", intake.DispatchIssue{Key: blocker, ResolvedRepo: "acme/widgets",
				Seq: 6, Type: "issue.closed", Status: "done", StatusChanged: true, Title: blocker, Rank: "Z"}, engineStub{})

			assertSlots(t, pool, []record.Slot{{Issue: child, Index: 0, AdmittedAt: fixedNow}})
		})
	}
}

func TestAChildThatRanLabelledAsAnOrphanRootIsCheckedUnlessItCarriesItsRun(t *testing.T) {
	t.Parallel()
	const root, child, blocker = "LEGION-208", "LEGION-209", "LEGION-BLOCKER"
	for _, tc := range []struct {
		name    string
		at      phase.Phase
		status  string
		carries bool
	}{
		{name: "a done child", at: phase.Done, status: "done"},
		{name: "a child mid-phase", at: phase.Implementing, status: "in_progress", carries: true},
	} {
		t.Run(tc.name, func(t *testing.T) {
			pool := migratedPool(t)
			admission := quiet(t, 1)
			parent := root
			putIssue(t, pool, record.Issue{Key: root, Repo: "acme/widgets", DefaultBranch: "main", GitHubRepo: "acme/widgets",
				Project: testProject, Title: root, Tree: root, Phase: phase.Done, Generation: 1, Status: "done", Rank: "A",
				HandedOver: true, TakenBack: true, LastDispatchSeq: 1})
			putIssue(t, pool, record.Issue{Key: child, Repo: "acme/widgets", DefaultBranch: "main", GitHubRepo: "acme/widgets",
				Project: testProject, Title: child, Tree: root, Parent: &parent, Phase: tc.at, Generation: 1, Status: tc.status,
				Rank: "B", TakenBack: true, LastDispatchSeq: 1})
			if tc.at == phase.Done {
				confirmNeverMerged(t, pool, child)
			}
			seedMirror(t, pool, child, tc.status, blocker)
			seedMirror(t, pool, blocker, "todo")

			applyMirrored(t, pool, admission, "person-labels", intake.DispatchIssue{Key: child, ResolvedRepo: "acme/widgets",
				Seq: 2, Type: "issue.updated", Status: "todo", StatusChanged: true, Title: child, Parent: root, Rank: "B", HandedOver: handed,
				Blockers: []string{blocker}}, admission.engine)

			got := issue(t, pool, child)
			if got.Tree != child || got.Generation != 2 {
				t.Fatalf("the labelled child = %#v, want an orphan root of its own at generation 2", got)
			}
			if tc.carries {
				if got.Phase != tc.at || !got.TakenBack {
					t.Fatalf("the labelled child = %#v, want it carrying %s and its mark", got, tc.at)
				}
				assertSlots(t, pool, []record.Slot{{Issue: child, Index: 0, AdmittedAt: fixedNow}})
				return
			}
			if got.Phase != phase.Admitted || got.TakenBack {
				t.Fatalf("the labelled child = %#v, want admitted with its old tree's mark cleared", got)
			}
			assertSlots(t, pool, nil)
			assertWaiting(t, pool, []string{child})
			inTx(t, pool, func(tx pgx.Tx) {
				read, err := admission.tickRead(context.Background(), tx, func() (*passJudgement, error) {
					return (&operation{Admission: admission}).finalJudgement(context.Background(), tx)
				})
				if err != nil {
					t.Fatalf("read what is blocked: %v", err)
				}
				if want := []record.BlockedIssue{{Issue: child, BlockedBy: []string{blocker}}}; !reflect.DeepEqual(read.blocked, want) {
					t.Fatalf("blocked = %#v, want %#v", read.blocked, want)
				}
			})

			applyMirrored(t, pool, admission, "blocker-done", intake.DispatchIssue{Key: blocker, ResolvedRepo: "acme/widgets",
				Seq: 5, Type: "issue.updated", Status: "done", Title: blocker, Rank: "Z"}, engineStub{})

			assertSlots(t, pool, []record.Slot{{Issue: child, Index: 0, AdmittedAt: fixedNow}})
		})
	}
}

func TestATreeTakenBackIsNeitherHeldNorReportedBlockedOnALaterPass(t *testing.T) {
	t.Parallel()
	const running, root, blocker = "LEGION-208", "LEGION-LINGER", "LEGION-BLOCKER"
	pool := migratedPool(t)
	admission := quiet(t, 1)
	registerController(t, pool)
	seedSlotted(t, pool, running, "A")
	until := fixedNow.Add(time.Hour)
	putIssue(t, pool, record.Issue{Key: root, Repo: "acme/widgets", DefaultBranch: "main", GitHubRepo: "acme/widgets",
		Project: testProject, Title: "a finished tree", Tree: root, Phase: phase.Done, Generation: 3,
		Status: "done", Rank: "B", HandedOver: true, TakenBack: true, LastDispatchSeq: 1, LingerUntil: &until})
	confirmNeverMerged(t, pool, root)
	seedMirror(t, pool, root, "done", blocker)
	seedMirror(t, pool, blocker, "in_progress")

	applyMirrored(t, pool, admission, "set-back", intake.DispatchIssue{Key: root, ResolvedRepo: "acme/widgets",
		Seq: 2, Type: "issue.updated", Status: "todo", StatusChanged: true, Title: "a finished tree", Rank: "B", HandedOver: handed,
		Blockers: []string{blocker}}, engineStub{})
	tick(t, pool, admission, "tick-1")

	assertSlots(t, pool, []record.Slot{{Issue: running, Index: 0, AdmittedAt: fixedNow}})
	assertWaiting(t, pool, []string{root})
	assertControllerNotices(t, pool, nil)
	if reading := tickReadingOf(t, pool, admission); len(reading.held) != 0 || len(reading.blocked) != 0 {
		t.Fatalf("the tick read the held rows %#v and the blocked rows %#v, want none: %s was taken back", reading.held, reading.blocked, root)
	}

	done := issue(t, pool, running)
	done.Phase = phase.Done
	putIssue(t, pool, done)
	tick(t, pool, admission, "tick-2")

	assertSlots(t, pool, []record.Slot{{Issue: root, Index: 0, AdmittedAt: fixedNow}})
}

func TestNoIssueIsBothUnstartedAndUnreported(t *testing.T) {
	t.Parallel()
	const slotted, waiting, child, blocker = "LEGION-208", "LEGION-ROOT", "LEGION-209", "LEGION-BLOCKER"
	pool := migratedPool(t)
	admission := quiet(t, 1)
	seedSlotted(t, pool, slotted, "A")
	seedWaiting(t, pool, waiting, "B")
	parent := slotted
	putIssue(t, pool, record.Issue{Key: child, Repo: "acme/widgets", DefaultBranch: "main", GitHubRepo: "acme/widgets",
		Project: testProject, Title: child, Tree: slotted, Parent: &parent, Phase: phase.Admitted, Generation: 1,
		Status: "todo", Rank: "C", HandedOver: true})
	seedMirror(t, pool, slotted, "in_progress", blocker)
	seedMirror(t, pool, waiting, "todo", blocker)
	seedMirror(t, pool, child, "todo", blocker)
	seedMirror(t, pool, blocker, "in_progress")
	inTx(t, pool, func(tx pgx.Tx) {
		if err := record.NewStore().PutGate(context.Background(), tx, record.DesignGate{Issue: slotted, ArtifactID: "artifact-208", LatestVersion: 2}); err != nil {
			t.Fatalf("seed the slotted root's gate: %v", err)
		}
	})
	held := []record.BlockedIssue{{Issue: child, BlockedBy: []string{blocker}}, {Issue: waiting, BlockedBy: []string{blocker}}}
	assertBlocked := func(when string, want []record.BlockedIssue) {
		t.Helper()
		inTx(t, pool, func(tx pgx.Tx) {
			read, err := admission.tickRead(context.Background(), tx, func() (*passJudgement, error) {
				return (&operation{Admission: admission}).finalJudgement(context.Background(), tx)
			})
			if err != nil {
				t.Fatalf("read what is blocked %s: %v", when, err)
			}
			if !reflect.DeepEqual(read.blocked, want) {
				t.Fatalf("blocked %s = %#v, want %#v", when, read.blocked, want)
			}
		})
	}

	assertBlocked("before the gate opens", held)

	if _, err := applyRankedFact(t, context.Background(), pool, "dispatch", "approved", intake.DispatchArtifact{
		Key: slotted, ArtifactID: "artifact-208", Kind: intake.DispatchArtifactApproved, Version: 2, Actor: alice}, admission.engine, admission); err != nil {
		t.Fatalf("approve the slotted root's design: %v", err)
	}

	if got := issue(t, pool, slotted); got.Phase != phase.Admitted {
		t.Fatalf("the slotted root = %s once its gate opened, want it still at admitted: its first phase waits on its unfinished blocker", got.Phase)
	}
	for _, key := range []string{waiting, child} {
		if got := issue(t, pool, key); got.Phase != phase.Admitted {
			t.Fatalf("%s = %s, want it held at admitted by its unfinished blocker", key, got.Phase)
		}
	}
	assertSlots(t, pool, nil)
	assertBlocked("after the gate opened", append([]record.BlockedIssue{{Issue: slotted, BlockedBy: []string{blocker}}}, held...))
}

type countingStore struct {
	record.Store
	mirrorReads int
}

func (s *countingStore) DispatchIssuesOf(ctx context.Context, tx pgx.Tx, keys []string) ([]record.DispatchIssueRow, error) {
	s.mirrorReads++
	return s.Store.DispatchIssuesOf(ctx, tx, keys)
}

// If this test fails because it is brittle, delete it.
func TestPromotionReadsTheMirrorOnceWhateverTheNumberOfBlockedRoots(t *testing.T) {
	t.Parallel()
	pool := migratedPool(t)
	store := &countingStore{Store: record.NewStore()}
	engine := workflow.New(record.NewStore(), workflow.Config{Project: testProject, Repositories: testRepositories, Steps: config.DesignGateRootIssues.Steps(),
		Clock: func() time.Time { return fixedNow }}, slog.New(slog.NewTextHandler(io.Discard, nil)), workflowtest.Core)
	admission := New(store, engine, 1, testProject, slog.New(slog.NewTextHandler(io.Discard, nil)))
	admission.now = func() time.Time { return fixedNow }
	for _, key := range []string{"LEGION-ONE", "LEGION-TWO", "LEGION-THREE"} {
		seedWaiting(t, pool, key, key)
		seedMirror(t, pool, key, "todo", "LEGION-UNKNOWN")
	}
	tick(t, pool, admission, "read-rank")
	store.mirrorReads = 0

	if _, err := applyRankedFact(t, context.Background(), pool, "controller", "tick", intake.ControllerTick{}, admission); err != nil {
		t.Fatalf("ApplyFact tick: %v", err)
	}

	const judgements = 1
	if store.mirrorReads != judgements {
		t.Fatalf("the mirror was read %d times for three blocked candidates, want %d: once for the one judgement the tick makes", store.mirrorReads, judgements)
	}
	assertSlots(t, pool, nil)
}
