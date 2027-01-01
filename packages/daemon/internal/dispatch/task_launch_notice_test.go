package dispatch

import (
	"encoding/json"
	"io"
	"net/http"
	"strings"
	"testing"

	"github.com/sjawhar/envoy/dispatchwire/report"
	"github.com/sjawhar/legion/daemon/internal/claim"
	"github.com/sjawhar/legion/daemon/internal/dispatch/dispatchtest"
)

func TestTaskLaunchNoticeClientChecksTheExactReceipt(t *testing.T) {
	launch := claim.TaskLaunch{Issue: "LEGION-9", Task: "default/plan", Attempt: "5f9db973-35d4-4778-a7dd-e8f5f5749d85", Launch: 2}
	proof := claim.TaskLaunchProof{TeamRun: "9c229eda-5058-420c-a0ae-f7aaa79c823e", BindingID: "ed038ed8-24c9-4ae4-bee6-d8e36b4e54f6"}
	const session = "session-9"
	const text = "The approved design changed."
	key := "design-news:" + proof.BindingID + ":spec@5"
	for _, state := range []string{"pending", "queued", "wrong-session", "NO_ROUTE", "TASK_LAUNCH_NOTICE_KEY_CONFLICT"} {
		t.Run(state, func(t *testing.T) {
			transport := BearerTransport(dispatchToken, roundTripFunc(func(r *http.Request) (*http.Response, error) {
				assertBearer(t, r)
				var input report.TaskLaunchNotice
				if err := json.NewDecoder(r.Body).Decode(&input); err != nil {
					t.Fatal(err)
				}
				if r.Method != "POST" || r.URL.Path != "/api/v2/issues/LEGION-9/runs/5f9db973-35d4-4778-a7dd-e8f5f5749d85/launches/2/notices" ||
					r.Header.Get("X-Dispatch-Task-Session") != session || r.Header.Get("X-Dispatch-Task-Team") != proof.TeamRun ||
					r.Header.Get("X-Dispatch-Task-Binding") != proof.BindingID || r.Header.Get("Idempotency-Key") != "" ||
					input.Task != launch.Task || input.NoticeKey != key || input.Text != text {
					t.Fatalf("incorrect launch notice request: %s %s %v %+v", r.Method, r.URL.Path, r.Header, input)
				}
				status := http.StatusOK
				answer := report.TaskLaunchNoticeReceipt{MessageID: "40964fee-07bf-4457-9cf6-2cadc596080d", Issue: launch.Issue, Run: launch.Attempt, Launch: launch.Launch,
					Task: launch.Task, BindingID: proof.BindingID, TeamRun: proof.TeamRun, Session: session, NoticeKey: key, DeliveryState: state}
				var response any = answer
				switch state {
				case "NO_ROUTE":
					status, response = http.StatusNotFound, map[string]string{"code": state, "message": "no route for POST /api/v2/issues/LEGION-9"}
				case "TASK_LAUNCH_NOTICE_KEY_CONFLICT":
					status, response = http.StatusConflict, map[string]string{"code": state, "message": "notice key reused"}
				case "wrong-session":
					answer.Session, answer.DeliveryState = "successor", "sent"
					response = answer
				}
				body, err := json.Marshal(response)
				if err != nil {
					t.Fatal(err)
				}
				return &http.Response{StatusCode: status, Header: http.Header{"Content-Type": {"application/json"}}, Body: io.NopCloser(strings.NewReader(string(body))), Request: r}, nil
			}))
			client := New("http://dispatch.example", dispatchtest.Contract, transport)
			answer, err := client.PostTaskLaunchNotice(t.Context(), launch, session, proof, key, text)
			switch state {
			case "pending", "queued":
				if err != nil || answer.DeliveryState != state || answer.NoticeKey != key {
					t.Fatalf("receipt = %+v, %v, want %s with the original key", answer, err, state)
				}
			case "NO_ROUTE":
				if !NoRouteAtV2(err) || answer.MessageID != "" {
					t.Fatalf("old route answer = %+v, %v", answer, err)
				}
			case "TASK_LAUNCH_NOTICE_KEY_CONFLICT":
				refusal, ok := err.(*Error)
				if !ok || refusal.Code != state || answer.MessageID != "" {
					t.Fatalf("conflict answer = %+v, %v", answer, err)
				}
			default:
				if err == nil || answer.MessageID != "" {
					t.Fatalf("successor receipt = %+v, %v", answer, err)
				}
			}
		})
	}
}
