package daemon

import (
	"errors"
	"net/http"
	"net/http/httptest"
	"testing"
	"time"

	"github.com/sjawhar/envoy/dispatchwire/report"

	"github.com/sjawhar/legion/daemon/internal/api"
	"github.com/sjawhar/legion/daemon/internal/claim"
	"github.com/sjawhar/legion/daemon/internal/dispatch"
	"github.com/sjawhar/legion/daemon/internal/record"
)

func TestARowWhoseBodyDispatchRefusesEndsWhicheverAddressRefusedIt(t *testing.T) {
	t.Parallel()
	model := "anthropic/claude"
	rows := []struct {
		name    string
		payload record.OutboxPayload
	}{
		{"a plan", planRecordOf()},
		{"an execution", record.TaskLaunchExecution{SourceIssue: "LEGION-1", Attempt: "01900000-0000-7000-8000-000000000001", Launch: 1,
			Execution: report.LaunchExecution{BindingID: "01900000-0000-7000-8000-000000000002",
				TeamRun: "01900000-0000-7000-8000-000000000003", ExecutionModel: &model}}},
		{"a role failure", record.RoleFailure{Kind: record.RoleFailureStartFailed, Role: claim.RoleImplementer, Task: "default",
			Cause: "start", Launch: 1, At: time.Now().UTC()}},
	}
	for _, refused := range []struct {
		name   string
		status int
		body   string
		ends   bool
	}{
		{"old: a body that is no JSON", http.StatusBadRequest, `{"code":"INVALID_JSON","error":"invalid JSON body: unexpected EOF"}`, true},
		{"old: a plan's own refusal", http.StatusBadRequest, `{"code":"PLAN_INPUT","error":"source must be one of default owner"}`, true},
		{"old: a report's own refusal", http.StatusBadRequest, `{"code":"RUN_REPORT_INPUT","error":"run must be a UUID"}`, true},
		{"new: a member missing or of another type", http.StatusBadRequest,
			`{"code":"INVALID_INPUT","error":"body.generation: expected integer","input":"body.generation"}`, true},
		{"new: a member over its limit", http.StatusBadRequest, `{"code":"CAP_EXCEEDED","error":"body.tasks: expected length <= 100"}`, true},
		{"a body of no JSON type", http.StatusUnsupportedMediaType, `{"code":"JSON_CONTENT_TYPE","error":"send application/json"}`, false},
		{"a body past its bound", http.StatusRequestEntityTooLarge, `{"code":"REQUEST_TOO_LARGE","error":"the body is too large"}`, false},
	} {
		for _, sent := range rows {
			t.Run(refused.name+"/"+sent.name, func(t *testing.T) {
				t.Parallel()
				stand := &outageRouteStandIn{status: refused.status, body: refused.body}
				server := httptest.NewServer(stand)
				t.Cleanup(server.Close)
				runner := &outbox{dispatchProject: "LEGION", dispatch: dispatch.New(server.URL, api.DaemonAPIVersion(),
					dispatch.BearerTransport("dispatch-test-token", nil))}
				row := mustOutboxRow(t, "LEGION-1", sent.payload, time.Now())

				err := runner.execute(t.Context(), row)

				var refusal *dispatch.Error
				if !errors.As(err, &refusal) || refusal.Status != refused.status || len(stand.requests()) != 1 {
					t.Fatalf("the run = %v after the requests %q, want Dispatch's %d at the first", err, stand.requests(), refused.status)
				}
				if ends := permanentRefusal(row, err); ends != refused.ends {
					t.Errorf("%v ends the row: %t, want %t", err, ends, refused.ends)
				}
			})
		}
	}
}
