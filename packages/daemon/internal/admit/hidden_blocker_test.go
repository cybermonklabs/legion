package admit

import (
	"context"
	"net/http"
	"slices"
	"strings"
	"sync/atomic"
	"testing"

	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgxpool"

	"github.com/sjawhar/legion/daemon/internal/dispatch"
	"github.com/sjawhar/legion/daemon/internal/intake"
	"github.com/sjawhar/legion/daemon/internal/phase"
	"github.com/sjawhar/legion/daemon/internal/record"
	"github.com/sjawhar/legion/daemon/internal/store"
	"github.com/sjawhar/legion/daemon/internal/testpg"
)

const (
	hiddenBlockerOf = "LEGION-1"
	slotlessBlocked = "LEGION-2"
	hiddenBlocker   = "OTHR-7"
)

type hiddenBlockerRig struct {
	pool      *pgxpool.Pool
	admission *Admission
	hidden    atomic.Bool
	blocked   []string
	failing   string
	owed      []string
}

func newHiddenBlockerRig(t *testing.T, slotless ...string) *hiddenBlockerRig {
	t.Helper()
	rig := &hiddenBlockerRig{pool: migratedPool(t), admission: publishingAdmission(t, 1), blocked: append([]string{hiddenBlockerOf}, slotless...)}
	seedWaiting(t, rig.pool, hiddenBlockerOf, "A")
	for _, key := range slotless {
		seedStarted(t, rig.pool, key, phase.Implementing, nil)
		inTx(t, rig.pool, func(tx pgx.Tx) {
			if err := record.NewStore().ReleaseSlotForWait(t.Context(), tx, key, fixedNow); err != nil {
				t.Fatal(err)
			}
		})
	}
	rig.admission.UseTaskAdmission(func(_ context.Context, key string) (dispatch.WorkflowSnapshot, error) {
		if key == rig.failing {
			return dispatch.WorkflowSnapshot{}, &dispatch.Error{Status: http.StatusServiceUnavailable}
		}
		shown, status := []string{hiddenBlocker}, "todo"
		if rig.hidden.Load() {
			shown = nil
		}
		if slices.Contains(slotless, key) {
			status = "in_progress"
		}
		return dispatch.WorkflowSnapshot{Issue: key, Project: testProject, Revision: 2, Open: true, Labeled: true, Status: status,
			Admission: dispatch.WorkflowAdmission{BlockedBy: shown}}, nil
	}, func(key string) { rig.owed = append(rig.owed, key) })
	rig.apply(t, t.Context(), intake.RankOrder{Project: testProject, Seq: 2, Revision: 2, Keys: rig.blocked})
	rig.settle(t)
	for _, key := range rig.blocked {
		if kept, published := rig.names(t, key); !kept || !published {
			t.Fatalf("before the switch, %s is kept as a blocker of %s %t and published %t; want both", hiddenBlocker, key, kept, published)
		}
	}
	return rig
}

func (rig *hiddenBlockerRig) apply(t *testing.T, ctx context.Context, fact intake.Fact) {
	t.Helper()
	if err := store.TransactAdmission(ctx, testpg.ForProject(rig.pool), func(ctx context.Context, tx pgx.Tx) error {
		_, err := rig.admission.Apply(ctx, tx, fact)
		return err
	}); err != nil {
		t.Fatalf("apply %T: %v", fact, err)
	}
}

func (rig *hiddenBlockerRig) read(t *testing.T) context.Context {
	t.Helper()
	begun, _ := rig.admission.BeginReread(t.Context())
	return rig.admission.ReadTaskAdmission(begun, rig.blocked)
}

func (rig *hiddenBlockerRig) owesReread(t *testing.T) bool {
	t.Helper()
	_, owes := rig.admission.BeginReread(t.Context())
	return owes
}

func (rig *hiddenBlockerRig) owedPass(t *testing.T, read context.Context) {
	t.Helper()
	_, _, last := rig.admission.OwedPasses()
	rig.apply(t, read, intake.OwedPass{Since: last.Began})
}

func (rig *hiddenBlockerRig) settle(t *testing.T) {
	t.Helper()
	for range 3 {
		if owed, paid, _ := rig.admission.OwedPasses(); owed <= paid {
			return
		}
		rig.owedPass(t, rig.read(t))
	}
	if owed, paid, _ := rig.admission.OwedPasses(); owed > paid {
		t.Fatalf("three passes left %d owed above %d paid", owed, paid)
	}
}

func (rig *hiddenBlockerRig) names(t *testing.T, issue string) (kept, published bool) {
	t.Helper()
	seen, err := store.ReadOnly(t.Context(), testpg.ForProject(rig.pool), "read the kept blockers", func(ctx context.Context, tx pgx.Tx) (map[string]record.VisibleBlockers, error) {
		return record.NewStore().VisibleBlockers(ctx, tx, testProject)
	})
	if err != nil {
		t.Fatal(err)
	}
	events := admissionEvents(t, rig.pool)
	if len(events) == 0 {
		t.Fatal("admission published no block")
	}
	return slices.Contains(seen[issue].Keys, hiddenBlocker), strings.Contains(string(events[len(events)-1].Admission), hiddenBlocker)
}

func (rig *hiddenBlockerRig) requireForgotten(t *testing.T) {
	t.Helper()
	for _, key := range rig.blocked {
		if kept, published := rig.names(t, key); kept || published {
			t.Fatalf("after the switch, %s is kept as a blocker of %s %t and published %t; want neither", hiddenBlocker, key, kept, published)
		}
	}
}

func TestAnAskedRereadTakesAHiddenBlockerOutOfTheWait(t *testing.T) {
	t.Parallel()
	signal := intake.ProjectUpdated{Project: testProject, Seq: 3, RankRevision: new(int64(3)), AsksReread: true}
	for _, tc := range []struct {
		name string
		run  func(*testing.T, *hiddenBlockerRig)
	}{
		{"nothing comes between", func(t *testing.T, rig *hiddenBlockerRig) {
			rig.hidden.Store(true)
			rig.apply(t, t.Context(), signal)
		}},
		{"the order was read at the new revision already", func(t *testing.T, rig *hiddenBlockerRig) {
			rig.apply(t, t.Context(), intake.RankOrder{Project: testProject, Revision: 3, Keys: []string{hiddenBlockerOf}})
			rig.settle(t)
			rig.hidden.Store(true)
			rig.apply(t, t.Context(), signal)
		}},
		{"a pass that reads no issue comes between", func(t *testing.T, rig *hiddenBlockerRig) {
			rig.hidden.Store(true)
			rig.apply(t, t.Context(), signal)
			rig.apply(t, t.Context(), intake.ControllerTick{})
		}},
		{"an owed pass read before the signal", func(t *testing.T, rig *hiddenBlockerRig) {
			before := rig.read(t)
			rig.hidden.Store(true)
			rig.apply(t, t.Context(), signal)
			rig.owedPass(t, before)
		}},
		{"a reading from before the signal comes last", func(t *testing.T, rig *hiddenBlockerRig) {
			before := rig.read(t)
			rig.hidden.Store(true)
			rig.apply(t, t.Context(), signal)
			rig.settle(t)
			rig.apply(t, before, intake.ControllerTick{})
		}},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			rig := newHiddenBlockerRig(t)
			tc.run(t, rig)
			rig.settle(t)
			rig.requireForgotten(t)
		})
	}
}

func TestAnIssueWhoseReadFailsInTheAskedRereadIsReadAgainAlone(t *testing.T) {
	t.Parallel()
	rig := newHiddenBlockerRig(t, slotlessBlocked)
	rig.hidden.Store(true)
	rig.failing = slotlessBlocked
	rig.apply(t, t.Context(), intake.ProjectUpdated{Project: testProject, Seq: 3, RankRevision: new(int64(3)), AsksReread: true})
	rig.owed = nil

	rig.owedPass(t, rig.read(t))
	if !slices.Equal(rig.owed, []string{slotlessBlocked}) {
		t.Fatalf("the asked reread owed a read of its own to %v, want %s alone, whose read failed", rig.owed, slotlessBlocked)
	}
	if owed, paid, _ := rig.admission.OwedPasses(); owed > paid || rig.owesReread(t) {
		t.Fatalf("the failed read left %d passes owed above %d paid and a reread of each issue owed %t, want neither", owed, paid, rig.owesReread(t))
	}

	rig.admission.owe(false)
	rig.owedPass(t, rig.read(t))
	if !slices.Equal(rig.owed, []string{slotlessBlocked}) {
		t.Fatalf("the read failed again in a later pass and the reads owed are %v, want the one of the asked reread", rig.owed)
	}
	if kept, _ := rig.names(t, slotlessBlocked); !kept {
		t.Fatalf("%s lost its blocker before any read of it succeeded: the rest would prove nothing", slotlessBlocked)
	}

	rig.failing = ""
	rig.apply(t, rig.admission.ReadTaskAdmission(t.Context(), rig.owed), intake.ControllerTick{})
	rig.requireForgotten(t)
}

func TestOnlyDispatchsOwnAskOwesAReread(t *testing.T) {
	t.Parallel()
	rig := newHiddenBlockerRig(t)
	for name, fact := range map[string]intake.Fact{
		"a newer order":                  intake.RankOrder{Project: testProject, Seq: 3, Revision: 3, Keys: []string{hiddenBlockerOf}},
		"a newer revision":               intake.ProjectUpdated{Project: testProject, Seq: 3, RankRevision: new(int64(9))},
		"the ask of a different project": intake.ProjectUpdated{Project: "OTHR", Seq: 3, RankRevision: new(int64(9)), AsksReread: true},
	} {
		rig.apply(t, t.Context(), fact)
		if rig.owesReread(t) {
			t.Errorf("%s asked for a reread of the issues, want none", name)
		}
	}
}
