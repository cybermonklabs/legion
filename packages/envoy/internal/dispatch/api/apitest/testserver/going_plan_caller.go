//go:build testhooks

package testserver

import (
	"fmt"
	"net/http"
	"slices"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"github.com/sjawhar/envoy/going/agentwire"
	"github.com/sjawhar/envoy/internal/dispatch/api"
	"github.com/sjawhar/envoy/internal/dispatch/api/apicode"
	"github.com/sjawhar/envoy/internal/dispatch/api/apitest"
	"github.com/sjawhar/envoy/internal/dispatch/api/core"
	"github.com/sjawhar/envoy/internal/dispatch/api/going"
	"github.com/sjawhar/envoy/internal/dispatch/apirefusal"
)

func (w CommandWitness) ApproveClose(t *testing.T, issue string) string {
	t.Helper()
	path, _ := w.Propose(t, "close "+issue, apitest.GoingClose(t, issue))
	apitest.RequireCommandStatus(t, "approve the close", w.Review(t, path, w.ReadPlan(t, path), apitest.CommandTick{Row: 0, Tick: true}), http.StatusOK)
	return path
}

func (w CommandWitness) ApproveTokenClose(t *testing.T, issue string) string {
	t.Helper()
	token := apitest.MintPersonalToken(t, w.Alice, "", "command starter", nil)
	created := apitest.AgentRequest(t, w.Handler, http.MethodPost, apitest.CommandBarRuns, going.GoingRunInputForTest{Words: "close " + issue}, token.Token)
	apitest.RequireCommandStatus(t, "start a run with a personal token", created, http.StatusCreated)
	id := apitest.DecodeBody[struct{ ID string }](t, created).ID
	client, request := E4Lease(t, w.Server, id)
	request.Proposal = &agentwire.PlanProposal{Summary: "close " + issue, Changes: []agentwire.PlanChange{apitest.GoingClose(t, issue)}}
	if answer, err := client.Call(t.Context(), request); err != nil || answer.Status != http.StatusOK || answer.Cut {
		t.Fatalf("propose the close: HTTP %d %s, %v", answer.Status, answer.Body, err)
	}
	path := apitest.CommandBarRuns + "/" + id
	apitest.RequireCommandStatus(t, "approve the close in the browser", w.Review(t, path, w.ReadPlan(t, path), apitest.CommandTick{Row: 0, Tick: true}), http.StatusOK)
	return path
}

func (w CommandWitness) PlannerClaims(t *testing.T, rowTime time.Duration) (*going.AgentListener, agentwire.ClaimedRun) {
	t.Helper()
	planner := going.ServerChangePlannerForTest(w.Server.Server, t.Context())
	*going.AgentListenerRowTimeForTest(planner) = rowTime
	claim, refusal := going.AgentListenerClaimForTest(planner, t.Context(), agentwire.ClaimRequest{Instance: apitest.PlannerWitness})
	if refusal != nil || claim.Run == nil {
		t.Fatalf("the planner claims the approved run: %+v, %v", claim.Run, refusal)
	}
	return planner, *claim.Run
}

func (w CommandWitness) PlannerCarriesOut(t *testing.T, rowTime time.Duration) {
	t.Helper()
	planner, run := w.PlannerClaims(t, rowTime)
	going.AgentListenerWorkChangeForTest(planner, t.Context(), apitest.PlannerWitness, run)
}

func (w CommandWitness) PlannerCarriesOutAside(t *testing.T, rowTime time.Duration) <-chan struct{} {
	t.Helper()
	planner, run := w.PlannerClaims(t, rowTime)
	done := make(chan struct{})
	go func() {
		defer close(done)
		going.AgentListenerWorkChangeForTest(planner, t.Context(), apitest.PlannerWitness, run)
	}()
	return done
}

func (w CommandWitness) RequireStillApproved(t *testing.T, path string, before []apitest.CommandIssue, refusal string) {
	t.Helper()
	if row := w.ReadPlan(t, path).Rows[0]; row.State != "approved" {
		t.Fatalf("after %s the change is %s %q, want it approved for another try", refusal, row.State, row.Reason)
	}
	w.Unchanged(t, before)
}

func (w CommandWitness) RequireClosedOnce(t *testing.T, path, issue string) {
	t.Helper()
	w.RequireRowsDone(t, w.Reaches(t, path, "done"), 1)
	var writes, effects int
	var status string
	if err := w.Db.Pool.QueryRow(t.Context(), `select
		(select count(*) from events where issue_key = $2 and type = 'issue.closed' and actor->'act'->>'run' = $1),
		(select count(*) from going_plan_landings where run_id = $1::uuid and effect is not null),
		(select status from issues where key = $2)`,
		strings.TrimPrefix(path, apitest.CommandBarRuns+"/"), issue).Scan(&writes, &effects, &status); err != nil {
		t.Fatal(err)
	}
	if writes != 1 || effects != 1 || status != "done" {
		t.Fatalf("the run wrote %d issue changes and kept %d effects, and %s is %s; want one of each and the issue done", writes, effects, issue, status)
	}
}

func (w CommandWitness) FileIssue(t *testing.T, title string) string {
	t.Helper()
	res := apitest.DispatchRequest(t, w.Alice, http.MethodPost, "/api/v2/issues", map[string]string{"project": apitest.CommandWitnessProject, "title": title}, "")
	apitest.RequireCommandStatus(t, "file an issue", res, http.StatusCreated)
	return apitest.DecodeBody[struct{ Key string }](t, res).Key
}

func (w CommandWitness) AnswerFirstWrite(code apicode.Code, words string) *atomic.Int32 {
	routes, writes := *api.ServerGoingWritesForTest(w.Server), new(atomic.Int32)
	first := http.NewServeMux()
	first.HandleFunc("/", func(out http.ResponseWriter, r *http.Request) {
		if writes.Add(1) == 1 {
			core.WriteErrorForTest(out, r, code, words)
			return
		}
		routes.ServeHTTP(out, r)
	})
	*api.ServerGoingWritesForTest(w.Server) = first
	return writes
}

// HoldFirstWrite stops the first write of a going run before its route and hands over on held the
// function that lets it go on.
func (w CommandWitness) HoldFirstWrite() (writes *atomic.Int32, held <-chan func()) {
	routes, first, reached := *api.ServerGoingWritesForTest(w.Server), http.NewServeMux(), make(chan func(), 1)
	writes = new(atomic.Int32)
	first.HandleFunc("/", func(out http.ResponseWriter, r *http.Request) {
		if writes.Add(1) == 1 {
			proceed := make(chan struct{})
			reached <- sync.OnceFunc(func() { close(proceed) })
			<-proceed
		}
		routes.ServeHTTP(out, r)
	})
	*api.ServerGoingWritesForTest(w.Server) = first
	return writes, reached
}

func (w CommandWitness) AnswerWritesTo(issue string, code apicode.Code, words string) {
	routes, refusing := *api.ServerGoingWritesForTest(w.Server), http.NewServeMux()
	refusing.HandleFunc("/", func(out http.ResponseWriter, r *http.Request) {
		if r.URL.Path == "/api/v2/issues/"+issue {
			core.WriteErrorForTest(out, r, code, words)
			return
		}
		routes.ServeHTTP(out, r)
	})
	*api.ServerGoingWritesForTest(w.Server) = refusing
}

type recordedAnswer struct {
	http.ResponseWriter
	status int
	code   apicode.Code
}

func (a *recordedAnswer) WriteHeader(status int) {
	a.status = status
	a.ResponseWriter.WriteHeader(status)
}

func (a *recordedAnswer) RecordRefusalCode(code apicode.Code, callStatus int) {
	a.code = code
	apirefusal.RecordCode(a.ResponseWriter, code, callStatus)
}

func (w CommandWitness) RecordWrites() func() []string {
	routes, recording := *api.ServerGoingWritesForTest(w.Server), http.NewServeMux()
	var held sync.Mutex
	var told []string
	recording.HandleFunc("/", func(out http.ResponseWriter, r *http.Request) {
		answer := &recordedAnswer{ResponseWriter: out}
		routes.ServeHTTP(answer, r)
		held.Lock()
		defer held.Unlock()
		told = append(told, fmt.Sprintf("%d %s", answer.status, answer.code.Name()))
	})
	*api.ServerGoingWritesForTest(w.Server) = recording
	return func() []string {
		held.Lock()
		defer held.Unlock()
		return slices.Clone(told)
	}
}

func (w CommandWitness) LapseMembershipInWrites(t *testing.T, writes int) {
	t.Helper()
	apitest.SeedExec(t, w.Db, "count the lapses", `create sequence lapsed_confirmations`)
	apitest.SeedExec(t, w.Db, "make the lapse", fmt.Sprintf(`create function lapse_confirmation() returns trigger language plpgsql as $$
		begin
			if nextval('lapsed_confirmations') <= %d then
				update people set confirmed_at = now() - interval '2 hours' where email = '%s';
			end if;
			return new;
		end $$`, writes, apitest.CommandWitnessAlice))
	apitest.SeedExec(t, w.Db, "lapse the approver's membership inside the writes", `create trigger lapse_confirmation after update of status on issues
		for each row execute function lapse_confirmation()`)
}
