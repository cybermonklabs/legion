package admit

import (
	"context"
	"slices"
	"strings"
	"sync/atomic"
	"testing"

	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgxpool"

	"github.com/sjawhar/legion/daemon/internal/dispatch"
	"github.com/sjawhar/legion/daemon/internal/intake"
	"github.com/sjawhar/legion/daemon/internal/record"
	"github.com/sjawhar/legion/daemon/internal/store"
	"github.com/sjawhar/legion/daemon/internal/testpg"
)

const (
	hiddenBlockerOf = "LEGION-1"
	hiddenBlocker   = "OTHR-7"
)

type hiddenBlockerRig struct {
	pool      *pgxpool.Pool
	admission *Admission
	hidden    atomic.Bool
}

func newHiddenBlockerRig(t *testing.T) *hiddenBlockerRig {
	t.Helper()
	rig := &hiddenBlockerRig{pool: migratedPool(t), admission: publishingAdmission(t, 1)}
	seedWaiting(t, rig.pool, hiddenBlockerOf, "A")
	rig.admission.UseTaskAdmission(func(_ context.Context, key string) (dispatch.WorkflowSnapshot, error) {
		shown := []string{hiddenBlocker}
		if rig.hidden.Load() {
			shown = nil
		}
		return dispatch.WorkflowSnapshot{Issue: key, Project: testProject, Revision: 2, Open: true, Labeled: true, Status: "todo",
			Admission: dispatch.WorkflowAdmission{BlockedBy: shown}}, nil
	}, func(string) {})
	rig.apply(t, t.Context(), intake.RankOrder{Project: testProject, Seq: 2, Revision: 2, Keys: []string{hiddenBlockerOf}})
	rig.settle(t)
	if kept, published := rig.names(t); !kept || !published {
		t.Fatalf("before the switch, %s is kept as a blocker %t and published %t; want both", hiddenBlocker, kept, published)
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
	return rig.admission.ReadTaskAdmission(t.Context(), []string{hiddenBlockerOf})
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

func (rig *hiddenBlockerRig) names(t *testing.T) (kept, published bool) {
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
	return slices.Contains(seen[hiddenBlockerOf].Keys, hiddenBlocker), strings.Contains(string(events[len(events)-1].Admission), hiddenBlocker)
}

func (rig *hiddenBlockerRig) requireForgotten(t *testing.T) {
	t.Helper()
	if kept, published := rig.names(t); kept || published {
		t.Fatalf("after the switch, %s is kept as a blocker %t and published %t; want neither", hiddenBlocker, kept, published)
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

func TestOnlyDispatchsOwnAskOwesAReread(t *testing.T) {
	t.Parallel()
	rig := newHiddenBlockerRig(t)
	for name, fact := range map[string]intake.Fact{
		"a newer order":                  intake.RankOrder{Project: testProject, Seq: 3, Revision: 3, Keys: []string{hiddenBlockerOf}},
		"a newer revision":               intake.ProjectUpdated{Project: testProject, Seq: 3, RankRevision: new(int64(9))},
		"the ask of a different project": intake.ProjectUpdated{Project: "OTHR", Seq: 3, RankRevision: new(int64(9)), AsksReread: true},
	} {
		rig.apply(t, t.Context(), fact)
		if rig.admission.OwesReread() {
			t.Errorf("%s asked for a reread of the issues, want none", name)
		}
	}
}
