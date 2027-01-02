package dispatch

import (
	"encoding/json"
	"errors"
	"io"
	"net/http"
	"strings"
	"testing"

	"github.com/sjawhar/envoy/roundtrip"
	"github.com/sjawhar/legion/daemon/internal/claim"
	"github.com/sjawhar/legion/daemon/internal/dispatch/dispatchtest"
)

func TestTaskLaunchNoticeClientChecksTheExactReceipt(t *testing.T) {
	t.Parallel()
	launch := claim.TaskLaunch{Issue: "LEGION-9", Task: "default/plan", Attempt: "5f9db973-35d4-4778-a7dd-e8f5f5749d85", Launch: 2}
	proof := claim.TaskLaunchProof{TeamRun: "9c229eda-5058-420c-a0ae-f7aaa79c823e", BindingID: "ed038ed8-24c9-4ae4-bee6-d8e36b4e54f6"}
	const session = "session-9"
	const text = "The approved design changed."
	const key = "design-news:ed038ed8-24c9-4ae4-bee6-d8e36b4e54f6:spec@5"
	const path = "/api/v2/issues/LEGION-9/runs/5f9db973-35d4-4778-a7dd-e8f5f5749d85/launches/2/notices"
	for _, test := range []struct {
		name        string
		method      string
		state       string
		address     string
		envelope    string
		wantInvalid bool
		status      int
		code        string
		detail      string
	}{
		{name: "acceptance is pending", method: http.MethodPost, state: "pending", address: session},
		{name: "repeat post finds queued notice", method: http.MethodPost, state: "queued", address: session, envelope: "listener-1"},
		{name: "exact recovery finds delivered notice", method: http.MethodPut, state: "sent", address: session, envelope: "listener-1"},
		{name: "exact recovery finds queued notice", method: http.MethodPut, state: "queued", address: session, envelope: "listener-1"},
		{name: "recovery refuses the successor's receipt", method: http.MethodPut, state: "sent", address: "successor", envelope: "listener-1", wantInvalid: true},
		{name: "sent without a listener receipt is not evidence", method: http.MethodPut, state: "sent", address: session, wantInvalid: true},
		{name: "queued without a listener receipt is not evidence", method: http.MethodPut, state: "queued", address: session, wantInvalid: true},
		{name: "post route unavailable", method: http.MethodPost, status: http.StatusNotFound, code: "NO_ROUTE", detail: "no route for POST " + path},
		{name: "replay route unavailable", method: http.MethodPut, status: http.StatusNotFound, code: "NO_ROUTE", detail: "no route for PUT " + path},
		{name: "post conflicts with stored text", method: http.MethodPost, status: http.StatusConflict, code: "TASK_LAUNCH_NOTICE_KEY_CONFLICT", detail: "the notice key already holds different text"},
		{name: "replay conflicts with stored text", method: http.MethodPut, status: http.StatusConflict, code: "TASK_LAUNCH_NOTICE_KEY_CONFLICT", detail: "the notice key already holds different text"},
		{name: "post issue not found", method: http.MethodPost, status: http.StatusNotFound, code: "ISSUE_NOT_FOUND", detail: "issue not found"},
		{name: "replay issue not found", method: http.MethodPut, status: http.StatusNotFound, code: "ISSUE_NOT_FOUND", detail: "issue not found"},
	} {
		t.Run(test.name, func(t *testing.T) {
			transport := BearerTransport(dispatchToken, roundtrip.Func(func(r *http.Request) (*http.Response, error) {
				assertBearer(t, r)
				var input struct {
					Task      string `json:"task"`
					NoticeKey string `json:"notice_key"`
					Text      string `json:"text"`
				}
				if err := json.NewDecoder(r.Body).Decode(&input); err != nil {
					t.Fatal(err)
				}
				if r.Method != test.method || r.URL.Path != path ||
					r.Header.Get("X-Dispatch-Task-Session") != session || r.Header.Get("X-Dispatch-Task-Team") != proof.TeamRun ||
					r.Header.Get("X-Dispatch-Task-Binding") != proof.BindingID || r.Header.Get("Idempotency-Key") != "" ||
					input.Task != launch.Task || input.NoticeKey != key || input.Text != text {
					t.Fatalf("incorrect launch notice request: %s %s %+v", r.Method, r.URL.Path, input)
				}
				status := http.StatusOK
				response := map[string]any{
					"message_id": "40964fee-07bf-4457-9cf6-2cadc596080d", "issue": launch.Issue,
					"run": launch.Attempt, "launch": launch.Launch, "task": launch.Task, "session": test.address,
					"team_run": proof.TeamRun, "binding_id": proof.BindingID, "notice_key": key, "delivery_state": test.state,
					"envelope_id": test.envelope,
				}
				if test.code != "" {
					status = test.status
					response = map[string]any{"code": test.code, "error": test.detail}
					if test.code == "NO_ROUTE" {
						response["hint"] = "GET /api/v2 lists every route"
					}
				}
				body, err := json.Marshal(response)
				if err != nil {
					t.Fatal(err)
				}
				return &http.Response{StatusCode: status, Header: http.Header{"Content-Type": {"application/json"}}, Body: io.NopCloser(strings.NewReader(string(body))), Request: r}, nil
			}))
			client := New("http://dispatch.example", dispatchtest.Contract, transport)
			request := client.ReplayTaskLaunchNotice
			if test.method == http.MethodPost {
				request = client.PostTaskLaunchNotice
			}
			answer, err := request(t.Context(), launch, session, proof, key, text)
			switch {
			case test.code != "":
				var refusal *Error
				if !errors.As(err, &refusal) || refusal.Status != test.status || refusal.Code != test.code || answer.MessageID != "" {
					t.Fatalf("refused receipt = %+v, %v, want %d %s with no receipt", answer, err, test.status, test.code)
				}
				if got := NoRouteAtV2(err); got != (test.code == "NO_ROUTE") {
					t.Fatalf("NoRouteAtV2(%v) = %t, want %t", err, got, test.code == "NO_ROUTE")
				}
			case test.wantInvalid:
				if err == nil || answer.MessageID != "" {
					t.Fatalf("unmatched receipt = %+v, %v", answer, err)
				}
			default:
				if err != nil || answer.DeliveryState != test.state || answer.NoticeKey != key || answer.EnvelopeID != test.envelope {
					t.Fatalf("receipt = %+v, %v, want %s with the original key and listener receipt %q", answer, err, test.state, test.envelope)
				}
			}
		})
	}
}
