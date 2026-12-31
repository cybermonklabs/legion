//go:build testhooks

package testserver

import (
	"net/http"
	"strings"
	"sync/atomic"
	"testing"

	"github.com/sjawhar/envoy/going/agentwire"
	"github.com/sjawhar/envoy/internal/dispatch/api"
	"github.com/sjawhar/envoy/internal/dispatch/api/apitest"
	"github.com/sjawhar/envoy/internal/dispatch/api/core"
	"github.com/sjawhar/envoy/internal/dispatch/goingplan"
)

type CommandCallRun struct {
	W      CommandWitness
	Issue  string
	Id     string
	Path   string
	Client agentwire.Client
	Run    *agentwire.ClaimedRun
	Step   int
}

func (c CommandCallRun) CarryOut(t *testing.T, step int) agentwire.CallAnswer {
	t.Helper()
	row := c.Run.Rows[0]
	answer, err := c.Client.Call(t.Context(), agentwire.CallRequest{Run: c.Run.ID, LeaseToken: c.Run.LeaseToken,
		Step: step, Call: 1, Kind: agentwire.KindRoute, Row: &row.PlanRow, Tool: row.Tool, Arguments: row.Arguments})
	if err != nil {
		t.Fatalf("carry out the call row at step %d: %v", step, err)
	}
	return answer
}

// CarryOutInThisProcess carries out the run's first row through a listener in this process, not
// over the agent socket. A test that sets the server's write routes just before the call uses it:
// the call then reads those routes on the test's own goroutine, after the test set them. Over the
// socket, a goroutine of the listener reads them, and the race detector sees no order between the
// two.
func (c CommandCallRun) CarryOutInThisProcess(t *testing.T, step int) (agentwire.CallAnswer, error) {
	t.Helper()
	row := c.Run.Rows[0]
	_, listener := AgentOf(c.W.Server, t.Context())
	answer, refusal := core.AgentListenerCallForTest(listener, t.Context(), agentwire.CallRequest{Run: c.Run.ID, LeaseToken: c.Run.LeaseToken,
		Step: step, Call: 1, Kind: agentwire.KindRoute, Row: &row.PlanRow, Tool: row.Tool, Arguments: row.Arguments})
	return answer, apitest.WireError(refusal)
}

func (c CommandCallRun) Comments(t *testing.T, words string) int {
	t.Helper()
	var count int
	if err := c.W.Db.Pool.QueryRow(t.Context(), `select count(*) from comments where issue_key = $1 and body = $2`,
		c.Issue, words).Scan(&count); err != nil {
		t.Fatal(err)
	}
	return count
}

func (c CommandCallRun) LoseLanding(t *testing.T, state string) {
	t.Helper()
	for _, statement := range []string{
		`delete from going_plan_landings where run_id = $1::uuid`,
		`update going_plan_rows set state = $2 where run_id = $1::uuid`,
		`update going_plans set state = 'approved' where run_id = $1::uuid`,
	} {
		args := []any{c.Id}
		if strings.Contains(statement, "$2") {
			args = append(args, state)
		}
		if _, err := c.W.Db.Pool.Exec(t.Context(), statement, args...); err != nil {
			t.Fatalf("put the run as a crash would leave it: %v", err)
		}
	}
}

func (c CommandCallRun) CommentBody(t *testing.T, comment string) string {
	t.Helper()
	res := apitest.DispatchRequest(t, c.W.Alice, http.MethodGet, "/api/v2/comments/"+comment+"/body", nil, "")
	apitest.RequireCommandStatus(t, "read the comment body", res, http.StatusOK)
	return apitest.DecodeBody[struct{ Body string }](t, res).Body
}

func (c CommandCallRun) EditBeforeTheWrite(t *testing.T, comment, words string) *atomic.Int32 {
	t.Helper()
	canonical, edits, edited := (*api.ServerGoingWritesForTest(c.W.Server)), new(atomic.Int32), http.NewServeMux()
	edited.HandleFunc("/", func(rw http.ResponseWriter, r *http.Request) {
		if edits.Add(1) == 1 {
			apitest.RequireCommandStatus(t, "Alice edits the comment after the bar checked it", apitest.DispatchRequest(t, c.W.Alice, http.MethodPatch,
				"/api/v2/comments/"+comment, map[string]any{"body": words}, ""), http.StatusOK)
		}
		canonical.ServeHTTP(rw, r)
	})
	(*api.ServerGoingWritesForTest(c.W.Server)) = edited
	return edits
}

func (w CommandWitness) RequireRunOffersUndo(t *testing.T, path string) {
	t.Helper()
	res := apitest.DispatchRequest(t, w.Alice, http.MethodGet, path, nil, "")
	apitest.RequireCommandStatus(t, "read the run", res, http.StatusOK)
	if run := apitest.DecodeBody[api.GoingRunWithPlanForTest](t, res); !run.Undoable {
		t.Fatalf("the run at %s offers no Undo, and a route it called declares one: %s", path, res.Body)
	}
}

func (c CommandCallRun) Undo(t *testing.T) goingplan.UndoLine {
	t.Helper()
	if err := c.Client.End(t.Context(), agentwire.EndRequest{Run: c.Run.ID, LeaseToken: c.Run.LeaseToken, State: agentwire.StateDone}); err != nil {
		t.Fatal(err)
	}
	c.W.RequireRunOffersUndo(t, c.Path)
	res := apitest.ReverseCommand(c.W.Alice, c.Path)
	apitest.RequireCommandStatus(t, "Undo the run", res, http.StatusOK)
	outcome := apitest.DecodeBody[goingplan.Undo](t, res)
	if len(outcome.Lines) != 1 || len(outcome.Lines[0].Fields) == 0 || !goingplan.BesideReceipt(outcome.Lines[0].Fields, 1) {
		t.Fatalf("the Undo answered %s, want one line with its call's field and only named leftovers after it", res.Body)
	}
	return outcome.Lines[0]
}
