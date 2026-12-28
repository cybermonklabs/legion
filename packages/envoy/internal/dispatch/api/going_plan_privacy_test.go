package api

import (
	"net/http"
	"testing"

	"github.com/jackc/pgx/v5"

	"github.com/sjawhar/envoy/going/agentwire"
	"github.com/sjawhar/envoy/internal/dispatch/goingplan"
	"github.com/sjawhar/envoy/internal/dispatch/goingrun"
	"github.com/sjawhar/envoy/internal/dispatch/model"
	"github.com/sjawhar/envoy/internal/dispatch/store"
	"github.com/sjawhar/envoy/internal/dispatch/store/storetest"
)

func TestGoingStoredPlanRowsAndEventKeepTheShownTargetsProject(t *testing.T) {
	rig := newPrivateProjectRig(t, testServerOptions{})
	seedMember(t, rig.database, rig.deps, "bob", "full", "")
	issue := rig.issue(t, privateTestProject, "The shown private target", nil)
	created := rig.serve(withPerson(brokerRequest(t, http.MethodPost, commandBarRuns, goingRunInput{Words: "Rename the shown target"}, "", ""), "bob"))
	requireTaken(t, "create the owner-only run", created, http.StatusCreated)
	id := decodeBody[struct{ ID string }](t, created).ID
	ctx := store.WithSystemWork(t.Context())
	claim, err := goingrun.Claim(ctx, rig.database.Pool, "going-plan-privacy", 1)
	if err != nil || claim == nil || claim.ID != id {
		t.Fatalf("claim = %+v, %v; want %s", claim, err, id)
	}
	server := directServer(rig.deps)
	caller := model.BrowserActor("bob")
	proposal := agentwire.PlanProposal{Summary: "Rename the shown target", Changes: []agentwire.PlanChange{e4Rename(t, issue, "The proposed title")}}
	err = goingrun.WithLeasedPlan(ctx, rig.database.Pool, id, claim.LeaseToken, func(tx pgx.Tx) (int, error) {
		backend, err := server.goingPlanBackend(ctx, tx, caller)
		if err != nil {
			return 0, err
		}
		plan, _, err := goingplan.KeepPlan(ctx, tx, id, "bob", 1, proposal, func() (goingplan.Plan, error) {
			return goingplan.Build(ctx, claim.Run, proposal, backend)
		})
		if err != nil {
			return 0, err
		}
		if err := keepGoingPlanProtection(ctx, tx, id, plan.Number, backend.protection); err != nil {
			return 0, err
		}
		return plan.Number, nil
	}, func(pgx.Tx) error { return nil })
	if err != nil {
		t.Fatal(err)
	}
	path := commandBarRuns + "/" + id + "/plan"
	requireTaken(t, "read the visible saved plan", rig.serve(withPerson(brokerRequest(t, http.MethodGet, path, nil, "", ""), "bob")), http.StatusOK)
	rig.makePrivate(t)
	requireTaken(t, "hide the saved plan's target", rig.serve(withPerson(brokerRequest(t, http.MethodGet, path, nil, "", ""), "bob")), http.StatusNotFound)
	requests := storetest.Request(t, rig.database)
	viewer := store.WithViewer(t.Context(), store.Viewer{Person: "bob", Sees: []string{brokerTestProject}, Open: true})
	for _, table := range []string{"going_plans", "going_plan_rows", "going_run_events"} {
		var count int
		if err := requests.Pool.QueryRow(viewer, `select count(*) from `+table+` where run_id=$1::uuid`, id).Scan(&count); err != nil || count != 0 {
			t.Errorf("raw %s = %d, %v; want no copied private target", table, count, err)
		}
	}
}
