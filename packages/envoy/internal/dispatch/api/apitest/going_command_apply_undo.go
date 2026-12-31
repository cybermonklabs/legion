//go:build testhooks

package apitest

import (
	"encoding/json"
	"fmt"
	"net/http"
	"net/http/httptest"
	"net/url"
	"slices"
	"testing"

	"github.com/sjawhar/envoy/going/agentwire"
	"github.com/sjawhar/envoy/internal/dispatch/api/apicode"
)

const (
	CommandWitnessProject = "FERRY"
	CommandWitnessAlice   = "alice@d.example"
	CommandWitnessBob     = "bob@d.example"
)

func RequireCommandStatus(t *testing.T, name string, res *httptest.ResponseRecorder, want int) {
	t.Helper()
	if res.Code != want {
		t.Fatalf("%s: HTTP %d, want %d; body: %s", name, res.Code, want, res.Body)
	}
}

type CommandIssue struct {
	Key, Title, Parent, Status string
	Seq                        int
}

func CommandCall(t *testing.T, method, path string, body map[string]any) agentwire.PlanChange {
	t.Helper()
	return agentwire.PlanChange{Tool: agentwire.ToolDispatch, Arguments: CommandJSON(t, map[string]any{
		"method": method, "path": path, "body": body,
	})}
}

// ReadCall is the arguments of the dispatch tool's GET of path, its query split out as the worker
// sends a read.
func ReadCall(t testing.TB, path string) json.RawMessage {
	t.Helper()
	asked, err := url.Parse(path)
	if err != nil {
		t.Fatalf("the read %q: %v", path, err)
	}
	call := map[string]any{"method": http.MethodGet, "path": asked.EscapedPath()}
	if values := asked.Query(); len(values) != 0 {
		query := make(map[string]string, len(values))
		for key := range values {
			query[key] = values.Get(key)
		}
		call["query"] = query
	}
	body, err := json.Marshal(call)
	if err != nil {
		t.Fatal(err)
	}
	return body
}

func CommandJSON(t *testing.T, value any) json.RawMessage {
	t.Helper()
	body, err := json.Marshal(value)
	if err != nil {
		t.Fatal(err)
	}
	return body
}

type CommandTick struct {
	Row    int               `json:"row"`
	Tick   bool              `json:"tick"`
	Values map[string]string `json:"values,omitempty"`
}

func ClaimCommandRows(t *testing.T, client agentwire.Client, runID string, want []int) (*agentwire.ClaimedRun, int) {
	t.Helper()
	claim, err := client.Claim(t.Context(), agentwire.ClaimRequest{Instance: "command-apply-witness"})
	if err != nil || claim.Run == nil || claim.Run.ID != runID {
		t.Fatalf("approval did not resume the original run: %+v, %v", claim.Run, err)
	}
	run := claim.Run
	var rows []int
	for _, row := range run.Rows {
		rows = append(rows, row.Row)
	}
	if !slices.Equal(rows, want) {
		t.Fatalf("worker got rows %v, want only the approved rows in order %v", rows, want)
	}
	step := 1
	for _, record := range run.History {
		step = max(step, record.Step+1)
	}
	return run, step
}

func ApplyCommandRows(t *testing.T, client agentwire.Client, runID string, want []int, refused ...agentwire.PlanRun) {
	t.Helper()
	run, step := ClaimCommandRows(t, client, runID, want)
	for i, row := range refused {
		_, err := client.Call(t.Context(), agentwire.CallRequest{Run: run.ID, LeaseToken: run.LeaseToken,
			Step: step, Call: i + 2, Kind: agentwire.KindRoute, Row: &row.PlanRow, Tool: row.Tool, Arguments: row.Arguments})
		RequireAgentCode(t, err, apicode.AgentWriteNotApproved.FrameName())
	}
	for _, row := range run.Rows {
		result, err := client.Call(t.Context(), agentwire.CallRequest{Run: run.ID, LeaseToken: run.LeaseToken,
			Step: step, Call: 1, Kind: agentwire.KindRoute, Row: &row.PlanRow, Tool: row.Tool, Arguments: row.Arguments})
		if err != nil || result.Status < 200 || result.Status >= 300 || result.Cut {
			t.Fatalf("run approved row %d: HTTP %d %s, %v", row.Row, result.Status, result.Body, err)
		}
		body := CommandJSON(t, map[string]any{
			"call":   map[string]any{"tool": row.Tool, "arguments": row.Arguments},
			"result": fmt.Sprintf("step %d, call 1: status %d\n%s", step, result.Status, result.Body),
		})
		if _, err := client.Step(t.Context(), agentwire.StepRequest{Run: run.ID, LeaseToken: run.LeaseToken,
			Step: step, Kind: agentwire.StepTool, Body: body}); err != nil {
			t.Fatalf("save the result of row %d: %v", row.Row, err)
		}
		step++
	}
	if err := client.End(t.Context(), agentwire.EndRequest{Run: run.ID, LeaseToken: run.LeaseToken, State: agentwire.StateDone}); err != nil {
		t.Fatal(err)
	}
}

func ReverseCommand(handler http.Handler, path string) *httptest.ResponseRecorder {
	res := httptest.NewRecorder()
	handler.ServeHTTP(res, httptest.NewRequest(http.MethodPut, path+"/reversal", nil))
	return res
}
