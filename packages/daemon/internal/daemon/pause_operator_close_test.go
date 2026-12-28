package daemon

import (
	"context"
	"errors"
	"net/http"
	"net/http/httptest"
	"testing"

	"github.com/sjawhar/legion/daemon/internal/api"
	"github.com/sjawhar/legion/daemon/internal/claim"
	"github.com/sjawhar/legion/daemon/internal/pause"
	"github.com/sjawhar/legion/daemon/internal/record"
	"github.com/sjawhar/legion/daemon/internal/store"
	"github.com/sjawhar/legion/daemon/internal/supervise"
	"github.com/sjawhar/legion/daemon/internal/treelifecycle"
)

type closeReservation struct {
	*store.Store
	before  func()
	refused error
}

func (c closeReservation) ReserveOperatorTreeCleanup(ctx context.Context, project, tree string) (treelifecycle.Lifecycle, bool, error) {
	if c.before != nil {
		c.before()
	}
	if c.refused != nil {
		return treelifecycle.Lifecycle{}, false, c.refused
	}
	return c.Store.ReserveOperatorTreeCleanup(ctx, project, tree)
}

func TestAnOperatorCloseDuringAPauseEndsTheRootsLaunchesPastTheResume(t *testing.T) {
	t.Parallel()
	const tree = "LEGION-301"
	for _, tc := range []struct {
		name       string
		inTheClose bool
		refused    error
	}{
		{name: "a resume before the reservation", inTheClose: true},
		{name: "a reservation that fails", refused: errors.New("injected")},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			r := newPauseRig(t)
			var err error
			if r.pauses.service, err = pause.New(pause.Options{Store: r.st, Records: record.NewStore(), Project: "LEGION", Effects: r.pauses, Log: quietLogger()}); err != nil {
				t.Fatal(err)
			}
			sup, rt := r.supervisor()
			onTheClaimsStore(sup, r.st, false)
			r.pauses.supervisor = sup
			life, err := r.st.OpenTreeLifecycle(r.ctx, "legion", tree, treelifecycle.AuthorityOperator)
			if err != nil {
				t.Fatalf("open %s under the operator: %v", tree, err)
			}
			root := supervise.Claim{Token: mustClaimToken(t, tree, claim.RoleArchitect), Project: "legion", Tree: tree, Issue: tree,
				Role: claim.RoleArchitect, Generation: 1, ServingGeneration: 1, TreeEpoch: life.Epoch, State: supervise.StateQueued}
			if _, err := r.st.PutClaim(r.ctx, root); err != nil {
				t.Fatalf("seed the root architect's claim: %v", err)
			}
			machine, _, err := createPinnedForTest(t, sup, r.ctx, root)
			if err != nil {
				t.Fatalf("create the root architect's machine: %v", err)
			}
			held := r.pauseLegion()
			if err := r.pauses.launchOwed(r.ctx, root, held.ID, func(context.Context) error { return nil }); err != nil {
				t.Fatalf("record that pause %d owes the root architect its launch: %v", held.ID, err)
			}
			queued := `select count(*) from claims where token = $1 and state = 'queued'`
			owing := r.count(`select count(*) from project_pause_stops where pause_id = $1 and claim = $2 and ended_as = 'stopped' and launch_owed`,
				held.ID, string(root.Token))
			if paused, open := r.pauses.service.Paused(); !open || paused != held.ID || owing != 1 ||
				machine.Claim().State != supervise.StateQueued || r.count(queued, string(root.Token)) != 1 {
				t.Fatalf("premise: the project's pause is %d (open %t), it holds %d stops of %s owing its launch, and the root is %s; want pause %d open, one stop owing the root its launch, and the root queued",
					paused, open, owing, root.Token, machine.Claim().State, held.ID)
			}

			resumed := false
			reservation := closeReservation{Store: r.st, refused: tc.refused}
			if tc.inTheClose {
				reservation.before = func() {
					resumed = true
					r.resume()
					claimSettled(t, sup, root.Token)
				}
			}
			server := api.NewServer("127.0.0.1", 0, api.Options{Supervisor: sup, Project: "legion", DispatchProject: "LEGION",
				OperatorToken: freshSessionOperatorToken, Trees: reservation, Releaser: rt, Pool: r.pool, Record: record.NewStore(),
				Log: quietLogger()}).Handler
			request := httptest.NewRequest(http.MethodPost, "/legion/v1/operator/claims/"+string(root.Token)+"/close", nil)
			request.Header.Set("Authorization", "Bearer "+freshSessionOperatorToken)
			closed := httptest.NewRecorder()
			server.ServeHTTP(closed, request)
			if tc.inTheClose && !resumed {
				t.Fatalf("premise: the close answered %d %s and never reached its reservation, so no resume ran between the close and the reservation",
					closed.Code, closed.Body)
			}
			if tc.refused != nil {
				if closed.Code != http.StatusConflict {
					t.Fatalf("premise: the close whose reservation fails answered %d %s, want 409", closed.Code, closed.Body)
				}
				r.resume()
			}
			claimSettled(t, sup, root.Token)

			if starts := len(rt.CallsOf("Spawn")) + len(rt.CallsOf("Resume")); starts != 0 {
				t.Fatalf("after the resume the closed root %s was started %d times and is %s (the close answered %d %s); want no spawn or resume of its process: R62, stops end retries",
					root.Token, starts, machine.Claim().State, closed.Code, closed.Body)
			}
			if got, stored := machine.Claim().State, r.count(queued, string(root.Token)); got != supervise.StateQueued || stored != 1 {
				t.Fatalf("after the resume the closed root %s is %s (%d stored rows queued); want it queued: R62, stops end retries",
					root.Token, got, stored)
			}
		})
	}
}
