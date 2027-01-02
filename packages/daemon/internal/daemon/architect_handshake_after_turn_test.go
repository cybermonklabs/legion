package daemon

import (
	"context"
	"testing"
	"time"

	"github.com/jackc/pgx/v5"

	"github.com/sjawhar/legion/daemon/internal/api"
	"github.com/sjawhar/legion/daemon/internal/config"
	"github.com/sjawhar/legion/daemon/internal/phase"
	"github.com/sjawhar/legion/daemon/internal/projection"
	"github.com/sjawhar/legion/daemon/internal/store"
	"github.com/sjawhar/legion/daemon/internal/supervise"
)

func TestTheStateNamesTheEntryTheArchitectWasGivenPastItsTurn(t *testing.T) {
	t.Parallel()
	r := newMainPathRig(t)
	r.put(r.waitingRoot())
	r.admitPass()
	r.runStarts()
	r.bringUp()
	if heard := r.heard(); len(heard) != 1 {
		t.Fatalf("the architect heard %q, want its one start task", heard)
	}
	r.takeTheTask()
	if view := r.rootView(); view.Phase != phase.Admitted || view.PhaseEntry != 1 || view.GivenEntry != 1 {
		t.Fatalf("the root after its architect's turn = phase %s, entry %d, given %d; want admitted with both entries at 1",
			view.Phase, view.PhaseEntry, view.GivenEntry)
	}
}

func (r *mainPathRig) rootView() api.Issue {
	r.t.Helper()
	var state api.State
	if err := store.Transact(r.ctx, r.pool, func(ctx context.Context, tx pgx.Tx) error {
		var err error
		state, err = projection.Project(r.ctx, projection.Inputs{
			Tx: tx, Store: r.records, Project: mainPathProject, Steps: config.DesignGateRootIssues.Steps(),
			Claims: []supervise.Claim{r.machine().Claim()}, Now: time.Now().UTC(),
		})
		return err
	}); err != nil {
		r.t.Fatalf("project the state: %v", err)
	}
	view, known := state.Issues[r.key]
	if !known {
		r.t.Fatalf("%s is in no issue of the projected state", r.key)
	}
	return view
}
