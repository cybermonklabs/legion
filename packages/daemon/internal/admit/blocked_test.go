package admit

import (
	"context"
	"fmt"
	"io"
	"log/slog"
	"reflect"
	"testing"
	"time"

	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgxpool"

	"github.com/sjawhar/legion/daemon/internal/blockers"
	"github.com/sjawhar/legion/daemon/internal/config"
	"github.com/sjawhar/legion/daemon/internal/dispatch"
	"github.com/sjawhar/legion/daemon/internal/intake"
	"github.com/sjawhar/legion/daemon/internal/phase"
	"github.com/sjawhar/legion/daemon/internal/record"
	"github.com/sjawhar/legion/daemon/internal/workflow"
	"github.com/sjawhar/legion/daemon/internal/workflow/workflowtest"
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
			Status: record.Carry(status), Parent: record.Carry(""), Eligible: record.Carry(len(waits) == 0)}
		if err := record.NewStore().PutDispatchIssue(context.Background(), tx, reading); err != nil {
			t.Fatalf("seed the mirror of %s: %v", key, err)
		}
	})
}

func seedEligible(t *testing.T, pool *pgxpool.Pool, key string, seq int64) {
	t.Helper()
	inTx(t, pool, func(tx pgx.Tx) {
		reading := record.DispatchReading{Key: key, Project: testProject, Seq: seq, Eligible: record.Carry(true)}
		if err := record.NewStore().PutDispatchIssue(context.Background(), tx, reading); err != nil {
			t.Fatalf("seed Dispatch's report of %s eligible at %d: %v", key, seq, err)
		}
	})
}

func eligibility(t *testing.T, pool *pgxpool.Pool, admission *Admission, eventID, key string, seq int64, eligible bool) {
	t.Helper()
	applyAsTheDaemon(t, pool, admission, "dispatch", eventID, intake.DispatchEligibility{Key: key, Seq: seq, Eligible: eligible}, admission.engine)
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

func TestAnUnmetBlockerDispatchReportsHoldsTheRootWhateverTheBlockersOwnRowSays(t *testing.T) {
	t.Parallel()
	for _, status := range []string{"backlog", "icebox", "in_progress", "todo", "done"} {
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

func TestTheRootIsAdmittedOnTheEndOfItsWaitExactlyAsAnUnblockedOneIs(t *testing.T) {
	t.Parallel()
	seed := func(t *testing.T, pool *pgxpool.Pool, waits ...string) {
		t.Helper()
		seedSlotted(t, pool, "LEGION-OTHER", "A")
		seedWaiting(t, pool, "LEGION-ROOT", "B")
		putIssue(t, pool, record.Issue{Key: "LEGION-BLOCKER", Repo: "acme/widgets", DefaultBranch: "main", GitHubRepo: "acme/widgets",
			Project: testProject, Title: "the blocker", Tree: "LEGION-OTHER", Parent: new("LEGION-OTHER"), Phase: phase.Implementing,
			Generation: 1, Status: "in_progress", Rank: "C", LastDispatchSeq: 1})
		seedMirror(t, pool, "LEGION-ROOT", "todo", waits...)
		seedMirror(t, pool, "LEGION-BLOCKER", "in_progress")
	}

	control := migratedPool(t)
	seed(t, control)
	tick(t, control, quiet(t, 2), "tick")

	subject := migratedPool(t)
	admission := quiet(t, 2)
	seed(t, subject, "LEGION-BLOCKER")
	tick(t, subject, admission, "tick")
	assertSlots(t, subject, []record.Slot{{Issue: "LEGION-OTHER", Index: 0, AdmittedAt: fixedNow}})
	assertEffects(t, subject, nil)

	eligibility(t, subject, admission, "root-eligible", "LEGION-ROOT", 5, true)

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

func TestTheCloseOfABlockerAloneLeavesTheRootWaitingUntilDispatchReportsItsBlockersMet(t *testing.T) {
	t.Parallel()
	const root, blocker = "LEGION-ROOT", "LEGION-OUTSIDE"
	moved := func(seq int64, status string) intake.DispatchIssue {
		return intake.DispatchIssue{Key: blocker, ResolvedRepo: "acme/widgets", Seq: seq, Type: "issue.updated",
			Status: status, Title: "someone else's work", Rank: "Z", Eligible: new(true)}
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
			assertSlots(t, pool, nil)
			assertWaiting(t, pool, []string{root})

			eligibility(t, pool, admission, "root-eligible", root, 6, true)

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
	todoNotice := []effect{{kind: record.OutboxKindControllerNotice, issue: observed, payload: record.ControllerNotice{Kind: record.TodoNotice}}}
	for _, tc := range []struct {
		name    string
		cap     int
		hold    bool
		fact    intake.DispatchIssue
		notices []effect
	}{
		{name: "a move out of todo", cap: 1, fact: intake.DispatchIssue{Key: observed, ResolvedRepo: "acme/widgets",
			Seq: 2, Type: "issue.updated", Status: "backlog", Title: observed, Rank: "M"}},
		{name: "a todo nobody handed to Legion, its slot taken", cap: 1, fact: unlabelledTodo(observed)},
		{name: "a todo nobody handed to Legion, a slot still free", cap: 2, fact: unlabelledTodo(observed), notices: todoNotice},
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
			seedEligible(t, pool, root, 2)

			applyMirrored(t, pool, admission, "observed", tc.fact, engineStub{})

			assertSlots(t, pool, []record.Slot{{Issue: root, Index: 0, AdmittedAt: fixedNow}})
			if got := maybeIssue(t, pool, observed); got != nil {
				t.Fatalf("%s was recorded = %#v, want no record of it", observed, got)
			}
			assertControllerNotices(t, pool, tc.notices)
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
			Status: "todo", Title: "LEGION-ROOT", Rank: "A", HandedOver: handed, Eligible: new(len(waits) == 0)}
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
		Title: "a child", Parent: "LEGION-ROOT", Rank: "B", Eligible: new(true)}, admission.engine)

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
		Title: "active", Rank: "A", HandedOver: handed, Eligible: new(true)}, engineStub{store: record.NewStore(), done: "LEGION-ACTIVE"})

	assertSlots(t, pool, nil)
	assertControllerNotices(t, pool, []effect{{kind: record.OutboxKindControllerNotice, issue: "LEGION-ACTIVE",
		payload: record.ControllerNotice{Kind: record.SlotFreeNotice}}})
}

func TestATreeAlreadyRunningIsUntouchedWhenABlockerIsAddedToItsIssue(t *testing.T) {
	t.Parallel()
	pool := migratedPool(t)
	admission := quiet(t, 1)
	seedSlotted(t, pool, "LEGION-ACTIVE", "A")

	applyMirrored(t, pool, admission, "blocked", intake.DispatchIssue{
		Key: "LEGION-ACTIVE", ResolvedRepo: "acme/widgets", Seq: 2, Type: "issue.updated", Status: "in_progress",
		Title: "active", Rank: "A", HandedOver: handed, Eligible: new(false)}, engineStub{})

	assertSlots(t, pool, []record.Slot{{Issue: "LEGION-ACTIVE", Index: 0, AdmittedAt: fixedNow}})
	if active := issue(t, pool, "LEGION-ACTIVE"); active.Status != "in_progress" {
		t.Fatalf("the running root = %s, want it left in_progress", active.Status)
	}
}

func TestACandidateThatCarriesARunWaitsForDispatchsEligibility(t *testing.T) {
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
		seedMirror(t, pool, recorded, "todo", "LEGION-UNKNOWN")
	}
	seedHandedOver := func(t *testing.T, pool *pgxpool.Pool, at phase.Phase) {
		seedLingeringHandovers(t, pool, root, child)
		carried := issue(t, pool, child)
		carried.Phase = at
		putIssue(t, pool, carried)
		seedMirror(t, pool, child, "todo", "LEGION-UNKNOWN")
	}
	todo := func(daemon bool) intake.DispatchIssue {
		return intake.DispatchIssue{Key: child, ResolvedRepo: "acme/widgets", Seq: 2, Type: "issue.updated", Status: "todo",
			Title: child, Parent: root, Rank: "B", HandedOver: handed, DaemonActor: daemon, Eligible: new(false)}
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
				applyMirrored(t, pool, admission, "handover", todo(true), admission.engine)
			}},
		{name: "the outbox's direct consumption", candidate: child, seed: seedHandedOver,
			arrive: func(t *testing.T, pool *pgxpool.Pool, admission *Admission) {
				if _, err := applyRankedFact(t, context.Background(), pool, "outbox", "handover",
					intake.Handover{Issue: child, Tree: root, Generation: 1}, admission.engine, admission); err != nil {
					t.Fatalf("consume the hand-over: %v", err)
				}
			}},
		{name: "a person's labelling of an orphan", candidate: child, seed: seedHandedOver,
			arrive: func(t *testing.T, pool *pgxpool.Pool, admission *Admission) {
				applyMirrored(t, pool, admission, "person-labels", todo(false), admission.engine)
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

					if holdsSlot(t, pool, door.candidate) {
						t.Fatalf("%s %s holds a slot while Dispatch reports it not eligible, want it waiting: admission needs current "+
							"eligibility for every queued root (R48), so a run the candidate carries lets it skip no check; this "+
							"reverses INFRA-225's exemption", door.candidate, carry.name)
					}
					assertSlots(t, pool, nil)
					assertWaiting(t, pool, []string{door.candidate})
				})
			}
		})
	}
}

func TestATreeTakenBackAfterItsLingerWaitsForDispatchsEligibility(t *testing.T) {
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
				Seq: 2, Type: "issue.updated", Status: "todo", Title: "a finished tree", Rank: "A", HandedOver: handed,
				Eligible: new(false)}, engineStub{})

			if got := issue(t, pool, root); got.Generation != 4 || got.Phase != phase.Admitted || !got.TakenBack || got.LingerUntil != nil {
				t.Fatalf("the tree taken back = %#v, want its next generation at admitted, still marked as having run, not lingering", got)
			}
			if holdsSlot(t, pool, root) {
				t.Fatalf("%s, taken back, holds a slot while Dispatch reports it not eligible, want it waiting: admission needs "+
					"current eligibility for every queued root (R48), and a root that ran before skips no check; this reverses "+
					"INFRA-225's exemption of a root taken back", root)
			}
			assertSlots(t, pool, nil)
			assertWaiting(t, pool, []string{root})
		})
	}
}

func TestABlockedRootThatLeftTheQueueAndCameBackIsStillChecked(t *testing.T) {
	t.Parallel()
	const root, blocker = "LEGION-758", "LEGION-BLOCKER"
	pool := migratedPool(t)
	admission := quiet(t, 1)
	seedWaiting(t, pool, root, "A")
	seedMirror(t, pool, root, "todo", blocker)
	seedMirror(t, pool, blocker, "backlog")
	moved := func(seq int64, status string) intake.DispatchIssue {
		return intake.DispatchIssue{Key: root, ResolvedRepo: "acme/widgets", Seq: seq, Type: "issue.updated",
			Status: status, Title: root, Rank: "A", HandedOver: handed, Eligible: new(false)}
	}

	tick(t, pool, admission, "tick")
	assertSlots(t, pool, nil)
	assertWaiting(t, pool, []string{root})

	applyMirrored(t, pool, admission, "to-backlog", moved(2, "backlog"), admission.engine)
	assertWaiting(t, pool, nil)

	applyMirrored(t, pool, admission, "back-to-todo", moved(3, "todo"), admission.engine)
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
	unstarted.Phase = phase.Admitted
	putIssue(t, pool, unstarted)
	seedMirror(t, pool, child, "todo", blocker)
	seedMirror(t, pool, blocker, "in_progress")

	applyMirrored(t, pool, admission, "handover", intake.DispatchIssue{Key: child, ResolvedRepo: "acme/widgets",
		Seq: 2, Type: "issue.updated", Status: "todo", Title: child, Parent: root, Rank: "B", HandedOver: handed,
		DaemonActor: true, Eligible: new(false)}, admission.engine)

	if got := issue(t, pool, child); got.Tree != child || got.Phase != phase.Admitted || got.TakenBack {
		t.Fatalf("the handed-over child = %#v, want a root of its own at admitted, carrying no mark", got)
	}
	assertSlots(t, pool, nil)
	assertWaiting(t, pool, []string{child})

	eligibility(t, pool, admission, "child-eligible", child, 5, true)

	assertSlots(t, pool, []record.Slot{{Issue: child, Index: 0, AdmittedAt: fixedNow}})
}

func TestAHeldChildThatRanBeforeHandedOverFromAFinishedTreeIsStillChecked(t *testing.T) {
	t.Parallel()
	const root, child, blocker = "LEGION-208", "LEGION-209", "LEGION-BLOCKER"
	pool := migratedPool(t)
	admission := quiet(t, 1)
	seedLingeringHandovers(t, pool, root, child)
	rerun := issue(t, pool, child)
	rerun.Phase, rerun.TakenBack = phase.Admitted, true
	putIssue(t, pool, rerun)
	seedMirror(t, pool, child, "todo", blocker)
	seedMirror(t, pool, blocker, "in_progress")

	applyMirrored(t, pool, admission, "handover", intake.DispatchIssue{Key: child, ResolvedRepo: "acme/widgets",
		Seq: 2, Type: "issue.updated", Status: "todo", Title: child, Parent: root, Rank: "B", HandedOver: handed,
		DaemonActor: true, Eligible: new(false)}, admission.engine)

	if got := issue(t, pool, child); got.Tree != child || got.Phase != phase.Admitted {
		t.Fatalf("the handed-over child = %#v, want a root of its own at admitted", got)
	}
	assertSlots(t, pool, nil)
	assertWaiting(t, pool, []string{child})

	eligibility(t, pool, admission, "child-eligible", child, 5, true)

	assertSlots(t, pool, []record.Slot{{Issue: child, Index: 0, AdmittedAt: fixedNow}})
}

func TestAChildThatRanLabelledAsAnOrphanRootIsCheckedEvenWhenItCarriesItsRun(t *testing.T) {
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
				Seq: 2, Type: "issue.updated", Status: "todo", Title: child, Parent: root, Rank: "B", HandedOver: handed,
				Eligible: new(false)}, admission.engine)

			got := issue(t, pool, child)
			if got.Tree != child || got.Generation != 2 {
				t.Fatalf("the labelled child = %#v, want an orphan root of its own at generation 2", got)
			}
			if tc.carries && (got.Phase != tc.at || !got.TakenBack) {
				t.Fatalf("the labelled child = %#v, want it carrying %s and its mark", got, tc.at)
			}
			if !tc.carries && (got.Phase != phase.Admitted || got.TakenBack) {
				t.Fatalf("the labelled child = %#v, want admitted with its old tree's mark cleared", got)
			}
			if holdsSlot(t, pool, child) {
				t.Fatalf("the labelled child %s holds a slot while Dispatch reports it not eligible, want it waiting: admission needs "+
					"current eligibility for every queued root (R48), so a run it carries lets it skip no check; this reverses "+
					"INFRA-225's exemption", child)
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
				if want := []record.BlockedIssue{{Issue: child}}; !reflect.DeepEqual(read.blocked, want) {
					t.Fatalf("blocked = %#v, want %#v", read.blocked, want)
				}
			})

			eligibility(t, pool, admission, "child-eligible", child, 5, true)

			assertSlots(t, pool, []record.Slot{{Issue: child, Index: 0, AdmittedAt: fixedNow}})
		})
	}
}

func TestATreeTakenBackIsHeldAndReportedBlockedUntilDispatchReportsItEligible(t *testing.T) {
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
		Seq: 2, Type: "issue.updated", Status: "todo", Title: "a finished tree", Rank: "B", HandedOver: handed,
		Eligible: new(false)}, engineStub{})
	tick(t, pool, admission, "tick-1")

	assertSlots(t, pool, []record.Slot{{Issue: running, Index: 0, AdmittedAt: fixedNow}})
	assertWaiting(t, pool, []string{root})
	assertControllerNotices(t, pool, []effect{
		{kind: record.OutboxKindControllerNotice, issue: testProject, payload: record.ControllerNotice{Kind: record.TickNotice,
			Blocked: []record.BlockedIssue{{Issue: root}}}},
	})

	done := issue(t, pool, running)
	done.Phase = phase.Done
	putIssue(t, pool, done)
	tick(t, pool, admission, "tick-2")

	if holdsSlot(t, pool, root) {
		t.Fatalf("%s, taken back, took the freed slot while Dispatch reports it not eligible, want it held and reported blocked: "+
			"admission needs current eligibility for every queued root (R48), which reverses INFRA-225's exemption of a tree taken back", root)
	}
	assertWaiting(t, pool, []string{root})

	eligibility(t, pool, admission, "root-eligible", root, 3, true)
	assertSlots(t, pool, []record.Slot{{Issue: root, Index: 0, AdmittedAt: fixedNow}})
}

func TestATreeThatRanAndCameBackWaitsForDispatchsEligibilityWithTheMarkItsRunEarned(t *testing.T) {
	t.Parallel()
	const root, blocker = "LEGION-208", "LEGION-BLOCKER"
	pool := migratedPool(t)
	admission := quiet(t, 1)
	seedSlotted(t, pool, root, "A")
	inTx(t, pool, func(tx pgx.Tx) {
		if err := record.NewStore().PutGate(context.Background(), tx, record.DesignGate{Issue: root, ArtifactID: "artifact-208", LatestVersion: 2}); err != nil {
			t.Fatalf("seed the root's gate: %v", err)
		}
	})
	if _, err := applyRankedFact(t, context.Background(), pool, "dispatch", "approved", intake.DispatchArtifact{
		Key: root, ArtifactID: "artifact-208", Kind: intake.DispatchArtifactApproved, Version: 2, Actor: alice}, admission.engine, admission); err != nil {
		t.Fatalf("approve the root's design: %v", err)
	}
	if got := issue(t, pool, root); got.Phase != phase.Planning || !got.TakenBack {
		t.Fatalf("the root once its gate opened = %#v, want planning and marked as having run", got)
	}
	moved := func(seq int64, status string, waits ...string) intake.DispatchIssue {
		return intake.DispatchIssue{Key: root, ResolvedRepo: "acme/widgets", Seq: seq, Type: "issue.updated",
			Status: status, Title: root, Rank: "A", HandedOver: handed, Eligible: new(len(waits) == 0)}
	}

	applyMirrored(t, pool, admission, "to-backlog", moved(2, "backlog"), admission.engine)
	if got := issue(t, pool, root); got.Phase != phase.Done || !got.Lingers() || !got.TakenBack {
		t.Fatalf("the root out of the workflow = %#v, want it done, lingering and still marked", got)
	}
	assertSlots(t, pool, nil)

	seedMirror(t, pool, blocker, "in_progress")
	applyMirrored(t, pool, admission, "back-to-todo", moved(3, "todo", blocker), admission.engine)

	if got := issue(t, pool, root); got.Generation != 2 || got.Phase != phase.Admitted || !got.TakenBack || got.Lingers() {
		t.Fatalf("the tree taken back = %#v, want its next generation at admitted, still marked, not lingering", got)
	}
	if holdsSlot(t, pool, root) {
		t.Fatalf("the tree taken back holds a slot while Dispatch reports it not eligible, want it waiting: admission needs current " +
			"eligibility for every queued root (R48), and the mark its run earned skips no check; this reverses INFRA-225's exemption")
	}
	assertWaiting(t, pool, []string{root})

	eligibility(t, pool, admission, "root-eligible", root, 4, true)
	assertSlots(t, pool, []record.Slot{{Issue: root, Index: 0, AdmittedAt: fixedNow}})
	assertWaiting(t, pool, nil)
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
	held := []record.BlockedIssue{{Issue: child}, {Issue: waiting}}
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
	assertSlots(t, pool, []record.Slot{{Issue: slotted, Index: 0, AdmittedAt: fixedNow}})
	assertBlocked("after the gate opened", append([]record.BlockedIssue{{Issue: slotted}}, held...))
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
	tick(t, pool, admission, "first-tick")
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
