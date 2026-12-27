package api

import (
	"encoding/json"
	"net/http"
	"strings"
	"testing"
	"time"

	"github.com/sjawhar/legion/daemon/internal/claim"
	"github.com/sjawhar/legion/daemon/internal/supervise"
)

func (h *harness) taskForm(c liveClaim, form string, value any) (int, string) {
	h.t.Helper()
	recorder := h.request(http.MethodPost, "/legion/v1/claims/task",
		map[string]any{"claimToken": string(c.token), "sessionId": c.session, "secret": c.secret, form: value}, nil)
	return recorder.Code, recorder.Body.String()
}

func (c liveClaim) read(t *testing.T) ClaimTaskReadResponse {
	t.Helper()
	code, body := c.h.taskForm(c, "read", true)
	var answer ClaimTaskReadResponse
	if err := json.Unmarshal([]byte(body), &answer); code != http.StatusOK || err != nil {
		t.Fatalf("the read form = %d %s, %v; want 200", code, body, err)
	}
	return answer
}

func inATurn(t *testing.T, c liveClaim) {
	t.Helper()
	if err := machineOf(t, c).Handle(t.Context(), supervise.StreamTurnStart{Claim: c.token}); err != nil {
		t.Fatal(err)
	}
	if state := c.claimNow(t).State; state != supervise.StateWorking {
		t.Fatalf("control: the claim is %s, want it in a turn", state)
	}
}

func TestTheReadFormAnswersATaskInARunningTurnAndTheStartedFormRecordsIt(t *testing.T) {
	t.Parallel()
	h, _, tester := taskHarness(t)
	if got := tester.read(t); got.State != TaskStateNone || got.DeliveryID != "" || got.Task != "" {
		t.Fatalf("with nothing to do the read form = %+v, want no task", got)
	}
	inATurn(t, tester)
	refusedTestingTask(t, h, tester, "outbox:42")

	for range 2 {
		got := tester.read(t)
		if got.State != TaskStateTask || got.DeliveryID != "outbox:42" || got.Started || got.Kind != TaskKindPhase ||
			!strings.Contains(got.Task, "Test the head of LEGION-208.") {
			t.Fatalf("in a running turn the read form = %+v, want outbox:42 with its text, not started", got)
		}
	}
	if code, body := h.taskForm(tester, "started", "outbox:41"); code != http.StatusConflict || !strings.Contains(body, "TASK_NOT_CURRENT") {
		t.Fatalf("the start of another delivery = %d %s, want 409 TASK_NOT_CURRENT", code, body)
	}
	if got := tester.read(t); got.Started {
		t.Fatalf("a refused start started the task: %+v", got)
	}
	for range 2 {
		if code, body := h.taskForm(tester, "started", "outbox:42"); code != http.StatusOK {
			t.Fatalf("the start of the current task = %d %s, want 200, a repeat too", code, body)
		}
	}
	if got := tester.read(t); got.DeliveryID != "outbox:42" || !got.Started {
		t.Fatalf("after its start the read form = %+v, want outbox:42 started", got)
	}
}

// The old ask answers a waiting agent no task. The read form says both, because a message that ends
// the wait has to reach the agent while the wait's record stands.
func TestTheReadFormAnswersTheTaskBesideAStandingWait(t *testing.T) {
	t.Parallel()
	h, _, tester := taskHarness(t)
	refusedTestingTask(t, h, tester, "outbox:42")
	if got := tester.read(t); got.Wait != nil {
		t.Fatalf("control: the read form names a wait before one is declared: %+v", got)
	}
	standingRunWait(t, h, tester, "wait-a", time.Now().UTC().Add(time.Hour))
	if got := tester.read(t); got.DeliveryID != "outbox:42" || got.Wait == nil || got.Wait.ID != "wait-a" {
		t.Fatalf("with a standing wait the read form = %+v, want outbox:42 and wait-a", got)
	}
}

func TestTheReadFormAnswersAController(t *testing.T) {
	t.Parallel()
	h := newControllerHarness(t, true)
	token, boot := h.launchController()
	registered := h.registeredController(boot, "ses_controller")
	controller := liveClaim{h: h, token: token, session: "ses_controller", secret: registered.Secret}
	if err := machineOf(t, controller).Handle(t.Context(), supervise.RequestDeliver{Claim: token, ID: "outbox:7",
		Task: supervise.ControllerStartMessage}); err != nil {
		t.Fatal(err)
	}
	if got := controller.read(t); got.State != TaskStateTask || got.DeliveryID != "outbox:7" || got.Kind != TaskKindControllerStart {
		t.Fatalf("the read form of a controller = %+v, want its start message", got)
	}
}

func TestTheNewFormsRefuseACallerThatCannotProveItsClaim(t *testing.T) {
	t.Parallel()
	h, _, tester := taskHarness(t)
	refusedTestingTask(t, h, tester, "outbox:42")
	forger := tester
	forger.secret = "not-the-secret"
	for form, value := range map[string]any{"read": true, "started": "outbox:42"} {
		if code, body := h.taskForm(forger, form, value); code != claim.InvalidSecret.Status || strings.Contains(body, "Test the head") {
			t.Errorf("%s with a wrong secret = %d %s, want %d and no task", form, code, body, claim.InvalidSecret.Status)
		}
	}
	if got := tester.read(t); got.Started {
		t.Errorf("a forged start started the task: %+v", got)
	}
}

func TestATaskRequestNamesAtMostOneForm(t *testing.T) {
	t.Parallel()
	h, _, tester := taskHarness(t)
	recorder := h.request(http.MethodPost, "/legion/v1/claims/task", map[string]any{"claimToken": string(tester.token),
		"sessionId": tester.session, "secret": tester.secret, "read": true, "started": "outbox:42"}, nil)
	if recorder.Code != http.StatusBadRequest || !strings.Contains(recorder.Body.String(), "at most one") {
		t.Fatalf("a body of two forms = %d %s, want 400", recorder.Code, recorder.Body)
	}
}
