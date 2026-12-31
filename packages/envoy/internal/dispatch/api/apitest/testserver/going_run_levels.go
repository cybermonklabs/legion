//go:build testhooks

package testserver

import (
	"context"
	"encoding/json"
	"fmt"
	"net/http"
	"slices"
	"strings"
	"testing"

	"github.com/sjawhar/envoy/internal/dispatch/api"

	"github.com/sjawhar/envoy/internal/dispatch/api/apitest"
	apiMoveGoing "github.com/sjawhar/envoy/internal/dispatch/api/going"
	"github.com/sjawhar/envoy/internal/testcleanup"
	"github.com/sjawhar/envoy/internal/testwait"
)

// settled waits until the run has left its work, waiting or ended, and answers it.
func (w CommandWitness) Settled(t *testing.T, path string) apiMoveGoing.GoingRunWithPlanForTest {
	t.Helper()
	return testwait.Until(t, "the run to leave its work", func() (apiMoveGoing.GoingRunWithPlanForTest, bool) {
		res := apitest.DispatchRequest(t, w.Alice, http.MethodGet, path, nil, "")
		apitest.RequireCommandStatus(t, "read the run", res, http.StatusOK)
		run := apitest.DecodeBody[apiMoveGoing.GoingRunWithPlanForTest](t, res)
		return run, run.State != "queued" && run.State != "working"
	})
}

func StopReason(run apiMoveGoing.GoingRunWithPlanForTest) string {
	if run.StopReason == nil {
		return ""
	}
	return *run.StopReason
}

// endOffers is what the end frame of a run offers the person.
func endOffers(t *testing.T, w CommandWitness, id string) []string {
	t.Helper()
	var raw []byte
	if err := w.Db.Pool.QueryRow(t.Context(), `select data from going_run_events where run_id = $1::uuid and name = 'end'`, id).Scan(&raw); err != nil {
		t.Fatalf("read the run's end frame: %v", err)
	}
	var end struct {
		Offers []string `json:"offers"`
	}
	if err := json.Unmarshal(raw, &end); err != nil {
		t.Fatalf("read the run's end frame %s: %v", raw, err)
	}
	return end.Offers
}

// requireStoppedAtBound holds R10 for a run that a bound stopped: it is stopped, not failed, its
// reason names the bound, its end offers Continue, and it keeps the steps it saved.
func RequireStoppedAtBound(t *testing.T, w CommandWitness, run apiMoveGoing.GoingRunWithPlanForTest, code string) {
	t.Helper()
	if reason := StopReason(run); run.State != "stopped" || !strings.HasPrefix(reason, code+": ") {
		t.Fatalf("the run is %s with %q; want it stopped at %s", run.State, reason, code)
	}
	if offers := endOffers(t, w, run.ID); !slices.Contains(offers, "continue") {
		t.Fatalf("the run stopped at %s offers %v; want Continue", code, offers)
	}
	if steps := RunCount(t, w, `select count(*) from going_run_steps where run_id = $1::uuid`, run.ID); steps == 0 {
		t.Fatalf("the run stopped at %s kept no step of the work it did", code)
	}
}

// childrenToRaise files parents issues, each with one sub-issue, and answers the words that ask
// to raise the sub-issues and the decisions that pick them.
func (w CommandWitness) ChildrenToRaise(t *testing.T, parents int) (words string, yes []string) {
	t.Helper()
	yes = []string{"op:priority", "children"}
	var keys []string
	for at := range parents {
		parent := w.FileIssue(t, fmt.Sprintf("Deck %d", at+1))
		child := apitest.DecodeBody[struct{ Key string }](t, apitest.Created(t, "file a sub-issue", apitest.CreateIssueRequest(t, w.Alice, map[string]any{
			"project": apitest.CommandWitnessProject, "title": fmt.Sprintf("Paint deck %d", at+1), "parent": parent,
		})))
		keys, yes = append(keys, parent), append(yes, child.Key)
	}
	return "set the sub-issues of " + strings.Join(keys, ", ") + " to priority 2", yes
}

// startPausedPlanner starts a planner of served that the answered stop ends at once, as a
// restart of its process does: the runs it held keep their leases until those end.
func StartPausedPlanner(t *testing.T, served *api.ServerForTest) (stop func()) {
	t.Helper()
	ctx, cancel := context.WithCancel(t.Context())
	stopped := make(chan struct{})
	agent, listener := AgentOf(served, ctx)
	go func() {
		defer close(stopped)
		if err := agent.Run(ctx); err != nil {
			t.Errorf("the paused planner's loop ended with %v", err)
		}
		stopInTest(listener)
	}()
	testcleanup.Add(t, func() {
		cancel()
		testwait.ReceiveInCleanup(t, "the change planner to stop", stopped)
	})
	return func() {
		cancel()
		testwait.Receive(t, "the change planner to stop", stopped)
	}
}
