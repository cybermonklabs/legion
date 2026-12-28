package api

import (
	"context"
	"encoding/json"
	"log/slog"
	"net/http"
	"net/http/httptest"
	"strconv"
	"strings"
	"testing"
	"time"

	"github.com/sjawhar/legion/daemon/internal/claim"
	"github.com/sjawhar/legion/daemon/internal/config"
	"github.com/sjawhar/legion/daemon/internal/pods"
	"github.com/sjawhar/legion/daemon/internal/record"
	"github.com/sjawhar/legion/daemon/internal/store"
	"github.com/sjawhar/legion/daemon/internal/supervise"
)

const (
	podReleaseConfirmationRoute         = "/legion/v1/issues/pod-release-confirmation"
	operatorPodReleaseConfirmationRoute = "/legion/v1/operator/issues/pod-release-confirmation"
	podReleaseRecordsRoute              = "/legion/v1/issues/pod-release-records"
)

func newPodReleaseHarness(t *testing.T) *harness {
	t.Helper()
	h := newHarness(t)
	h.serveWith(Options{
		Steps:      config.DesignGateRootIssues.Steps(),
		Supervisor: h.supervisor, BootTokens: h.tokens, Project: testProject, DispatchProject: testDispatchProject,
		OperatorToken: testOperatorToken, Controller: h.store, Log: slog.New(slog.NewTextHandler(h.serverLog, nil)),
		Pool: h.store.Pool(), Record: record.NewStore(), PodReleases: h.store, IssuePods: h.runtime,
	})
	return h
}

func declinePod(t *testing.T, h *harness, issue, pod, reason string, at time.Time) {
	t.Helper()
	decline := store.IdleReleaseDecline{At: at, Role: claim.RoleArchitect, Reason: reason, PodUID: pod}
	switch reason {
	case pods.DeclineUnpushedWork:
		decline.Head, decline.Commits = "3f2a9c41d0b7e6a85c1f4d2e9b0a7c6d5e4f3a2b", 1
	case pods.DeclineWorkspaceNoReader:
		words := "The daemon keeps the pod " + pod + " of " + issue + ". No path of the pod can read its workspace."
		architect, err := record.NewOutboxRow(issue, record.Notice{Kind: record.WorkspaceNoReaderNotice, Role: claim.RoleArchitect, Reason: words}, at)
		if err != nil {
			t.Fatalf("encode the architect's notice: %v", err)
		}
		decline.NoReader = &store.WorkspaceNoReader{Operation: store.PodReleaseLeftPodClose,
			Evidence:  []string{"architect: the shim refused workspace-work in a response frame", "launcher: it states no readsWorkspace"},
			Architect: store.IdleReleaseRow{Kind: string(architect.Kind), Payload: architect.Payload}}
	}
	if _, err := h.store.DeclineLeftPodClose(context.Background(), testProject, issue, decline); err != nil {
		t.Fatalf("decline the close of %s's pod %s for %s: %v", issue, pod, reason, err)
	}
}

func confirmed(t *testing.T, recorder *httptest.ResponseRecorder) PodReleaseRecordsView {
	t.Helper()
	if recorder.Code != http.StatusOK {
		t.Fatalf("the confirmation = %d, want 200; body %s", recorder.Code, recorder.Body)
	}
	var view PodReleaseRecordsView
	decodeInto(t, recorder, &view)
	return view
}

func TestPodReleaseConfirmationRequiresAnAuthorizedCallerAndCurrentUnreadPod(t *testing.T) {
	t.Parallel()
	h := newPodReleaseHarness(t)
	const issue = "LEGION-208"
	at := time.Now().UTC().Truncate(time.Microsecond)
	architect := treeArchitect(t, h)
	token, _ := h.launchIn(issue, "LEGION-209", claim.RoleImplementer)
	registered := h.registered(h.bootToken(token), "ses_implementer")
	var worker GrantResponse
	decodeInto(t, h.request(http.MethodPost, "/legion/v1/grants", GrantRequest{
		SessionID: "ses_implementer", Secret: registered.Secret, Tree: issue, Issue: "LEGION-209",
	}, nil), &worker)
	controllerGrant := h.controllerSession()
	h.runtime.ScriptIssuePod(issue, "pod-a")
	ask := func(grant, pod string) PodReleaseConfirmationRequest {
		return PodReleaseConfirmationRequest{GrantID: grant, Issue: issue, PodUID: pod,
			Reason: "The person answered the ask and lets the workspace go.", ConfirmedBy: "a person", Source: "dispatch://ACME-1115/ask/7"}
	}
	post := func(body any) *httptest.ResponseRecorder {
		return h.request(http.MethodPost, podReleaseConfirmationRoute, body, nil)
	}
	confirmations := func() int {
		t.Helper()
		records, err := h.store.WorkspaceReleaseRecords(context.Background(), testProject, issue)
		if err != nil {
			t.Fatalf("read the records of %s: %v", issue, err)
		}
		return len(records.Confirmations)
	}
	machine, supervised := h.supervisor.Machine(architect.token)
	if !supervised {
		t.Fatalf("no machine for %s", architect.token)
	}
	if state := machine.Claim().State; state != supervise.StateWorking {
		t.Fatalf("the architect is %s, want it in the turn of its task (newLiveClaim)", state)
	}

	refused(t, post(ask(controllerGrant, "pod-a")), http.StatusConflict, podNotNoReader)
	declinePod(t, h, issue, "pod-a", pods.DeclineWorkspaceNoReader, at)

	refused(t, post(ask(worker.GrantID, "pod-a")), http.StatusForbidden, "CONTROLLER_REQUIRED")
	refused(t, post(ask(architect.grant(t), "pod-a")), http.StatusForbidden, "CONTROLLER_REQUIRED")
	noPerson := ask(controllerGrant, "pod-a")
	noPerson.ConfirmedBy = " "
	refused(t, post(noPerson), http.StatusBadRequest, "MISSING_FIELD")
	noSource := ask(controllerGrant, "pod-a")
	noSource.Source = ""
	refused(t, post(noSource), http.StatusBadRequest, "MISSING_FIELD")
	if text := refused(t, post(ask(controllerGrant, "pod-b")), http.StatusConflict, podUIDMismatch); !strings.Contains(text, "pod-a") {
		t.Errorf("the refusal of another pod says %q, want it to name the issue's pod pod-a", text)
	}
	unread := ask(controllerGrant, "pod-a")
	unread.Issue = "LEGION-211"
	refused(t, post(unread), http.StatusServiceUnavailable, podUnread)
	other := ask(controllerGrant, "pod-a")
	other.Issue = "OTHER-208"
	refused(t, post(other), http.StatusForbidden, "ISSUE_OF_ANOTHER_PROJECT")
	declinePod(t, h, issue, "pod-a", pods.DeclineUnpushedWork, at.Add(time.Minute))
	refused(t, post(ask(controllerGrant, "pod-a")), http.StatusConflict, podNotNoReader)
	declinePod(t, h, issue, "pod-a", pods.DeclineWorkspaceUnread, at.Add(2*time.Minute))
	refused(t, post(ask(controllerGrant, "pod-a")), http.StatusConflict, podNotNoReader)
	declinePod(t, h, issue, "pod-a", pods.DeclineWorkspaceNoReader, at.Add(3*time.Minute))
	refused(t, post(ask(controllerGrant, "pod-a")), http.StatusConflict, podNotNoReader)

	if err := h.store.ForgetIdleDecline(context.Background(), testProject, issue); err != nil {
		t.Fatalf("forget the decline of %s: %v", issue, err)
	}
	declinePod(t, h, issue, "pod-a", pods.DeclineWorkspaceNoReader, at.Add(4*time.Minute))
	if text := refused(t, post(ask(controllerGrant, "pod-a")), http.StatusConflict, podInTurn); !strings.Contains(text, "in a turn") {
		t.Errorf("the refusal while the architect is in a turn says %q, want it to say a role is in a turn", text)
	}
	if got := confirmations(); got != 0 {
		t.Fatalf("the confirmations after the refusals = %d, want none", got)
	}
	if err := machine.Handle(context.Background(), supervise.StreamTurnEnd{Claim: architect.token}); err != nil {
		t.Fatalf("end the architect's turn: %v", err)
	}
	stateBefore := machine.Claim().State

	first := confirmed(t, post(ask(controllerGrant, "pod-a")))
	if len(first.Observations) != 1 || first.Observations[0].PodUID != "pod-a" || len(first.Confirmations) != 1 {
		t.Fatalf("the controller's confirmation answered %+v, want the one observation of pod-a and the one confirmation", first)
	}
	firstRecord := first.Confirmations[0]
	if firstRecord.PodUID != "pod-a" || firstRecord.Caller != (PauseActorView{Kind: "controller", Session: controllerSession}) ||
		firstRecord.ConfirmedBy != "a person" || firstRecord.Source != "dispatch://ACME-1115/ask/7" || firstRecord.ConfirmedAt.IsZero() ||
		firstRecord.UsedAt != nil || firstRecord.UsedAct != "" {
		t.Fatalf("the controller's confirmation = %+v, want pod-a by the controller's session, the person and the reference, unused", firstRecord)
	}
	if lines := h.serverLog.lines("recorded a person's confirmation", "confirmed_by=\"a person\"", "caller_session="+controllerSession,
		"source=dispatch://ACME-1115/ask/7", "pod=pod-a"); len(lines) != 1 {
		t.Errorf("the log lines of the recorded confirmation = %q, want one naming the caller, the person, the reference and the pod", lines)
	}

	again := confirmed(t, post(ask(controllerGrant, "pod-a")))
	operatorAtTheFence := confirmed(t, h.operator(http.MethodPost, operatorPodReleaseConfirmationRoute,
		OperatorPodReleaseConfirmationRequest{Issue: issue, PodUID: "pod-a", Reason: "The operator lets the workspace go."}))
	for name, view := range map[string]PodReleaseRecordsView{"the same request again": again, "the operator's at the same fence": operatorAtTheFence} {
		if len(view.Confirmations) != 1 || view.Confirmations[0].ID != firstRecord.ID || !view.Confirmations[0].ConfirmedAt.Equal(firstRecord.ConfirmedAt) ||
			view.Confirmations[0].Caller != firstRecord.Caller || view.Confirmations[0].ConfirmedBy != firstRecord.ConfirmedBy {
			t.Fatalf("%s answered %+v, want the first record unchanged: %+v", name, view.Confirmations, firstRecord)
		}
	}
	if lines := h.serverLog.lines("recorded a person's confirmation"); len(lines) != 1 {
		t.Errorf("the log lines of a recorded confirmation after two repeats = %q, want the first one's alone", lines)
	}
	if lines := h.serverLog.lines("with the record on file", "confirmation="+strconv.FormatInt(firstRecord.ID, 10), "confirmed_by=\"a person\""); len(lines) != 2 {
		t.Errorf("the log lines of the two repeats = %q, want two naming the record on file and its first person", lines)
	}

	if _, err := h.store.Pool().Exec(context.Background(), `update claims set last_turn_start = $2 where issue = $1`,
		issue, at.Add(4*time.Minute)); err != nil {
		t.Fatalf("start a turn of %s's claims: %v", issue, err)
	}
	operator := confirmed(t, h.operator(http.MethodPost, operatorPodReleaseConfirmationRoute,
		OperatorPodReleaseConfirmationRequest{Issue: issue, PodUID: "pod-a", Reason: "The operator lets the workspace go."}))
	if len(operator.Confirmations) != 2 || operator.Confirmations[0].ID == firstRecord.ID ||
		operator.Confirmations[0].Caller != (PauseActorView{Kind: "operator"}) || operator.Confirmations[0].ConfirmedBy != "operator" ||
		operator.Confirmations[0].Source != "" || operator.Confirmations[1].ID != firstRecord.ID {
		t.Fatalf("the operator's confirmation after a turn answered %+v, want a record of its own, the operator's, before the first", operator.Confirmations)
	}
	read := h.operator(http.MethodGet, podReleaseRecordsRoute+"?issue="+issue, nil)
	if got := confirmed(t, read); len(got.Confirmations) != 2 || got.Confirmations[0].ID != operator.Confirmations[0].ID {
		t.Fatalf("the read of %s's records = %+v, want both confirmations, newest first", issue, got.Confirmations)
	}
	if state := machine.Claim().State; state != stateBefore {
		t.Errorf("the architect's claim is %s after the confirmations, want %s: a confirmation stops no role", state, stateBefore)
	}
}

func TestPodReleaseConfirmationRouteGolden(t *testing.T) {
	t.Parallel()
	h := newPodReleaseHarness(t)
	const issue = "LEGION-208"
	observed := time.Date(2026, 12, 7, 4, 0, 0, 0, time.UTC)
	h.runtime.ScriptIssuePod(issue, "pod-a")
	declinePod(t, h, issue, "pod-a", pods.DeclineWorkspaceNoReader, observed)
	declinePod(t, h, issue, "pod-a", pods.DeclineWorkspaceNoReader, observed.Add(30*time.Minute))
	view := confirmed(t, h.request(http.MethodPost, podReleaseConfirmationRoute, PodReleaseConfirmationRequest{
		GrantID: h.controllerSession(), Issue: issue, PodUID: "pod-a",
		Reason: "The person answered the ask and lets the workspace go.", ConfirmedBy: "a person", Source: "dispatch://ACME-1115/ask/7",
	}, nil))
	if len(view.Observations) != 1 || len(view.Confirmations) != 1 {
		t.Fatalf("the confirmation answered %+v, want one observation and one confirmation", view)
	}
	o, c := &view.Observations[0], &view.Confirmations[0]
	o.ArchitectNotice.OutboxID, o.ArchitectNotice.NextAt = 41, new(observed)
	c.ID, c.ConfirmedAt = 3, observed.Add(time.Hour)
	golden(t, "pod-release-confirmation.json", view)
}

func TestPodReleaseRecordsCarryAControllerNoticeOnlyWhereAnEarlierReleaseQueuedOne(t *testing.T) {
	t.Parallel()
	h := newPodReleaseHarness(t)
	const issue = "LEGION-208"
	const outcome = "not delivered: no controller holds the role"
	observed := time.Date(2026, 12, 7, 4, 0, 0, 0, time.UTC)
	h.runtime.ScriptIssuePod(issue, "pod-a")
	declinePod(t, h, issue, "pod-a", pods.DeclineWorkspaceNoReader, observed)
	if _, err := h.store.Pool().Exec(context.Background(), `insert into workspace_no_reader_observations
		(project, issue, pod_uid, operation, evidence, observed_at, architect_outbox_id, controller_outbox_id, controller_outcome)
		values ($1, $2, 'pod-0', 'update_round', '{"architect: the shim refused workspace-work in a response frame"}', $3, 900001, 900002, $4)`,
		testProject, issue, observed.Add(-time.Hour), outcome); err != nil {
		t.Fatalf("seed the observation of pod-0 that an earlier release recorded with its controller's notice: %v", err)
	}
	response := h.operator(http.MethodGet, podReleaseRecordsRoute+"?issue="+issue, nil)
	if response.Code != http.StatusOK {
		t.Fatalf("the read of %s's records = %d, want 200; body %s", issue, response.Code, response.Body)
	}
	var records struct {
		Observations []map[string]json.RawMessage `json:"observations"`
	}
	if err := json.Unmarshal(response.Body.Bytes(), &records); err != nil || len(records.Observations) != 2 {
		t.Fatalf("the records of %s = %s, %v; want the observations of pod-a and pod-0", issue, response.Body, err)
	}
	fresh, earlier := records.Observations[0], records.Observations[1]
	if _, carried := fresh["controllerNotice"]; carried || fresh["architectNotice"] == nil {
		t.Fatalf("the observation of pod-a = %s, want its architectNotice and no controllerNotice key: no controller notice was queued", response.Body)
	}
	var controller struct {
		OutboxID int64  `json:"outboxId"`
		Queued   bool   `json:"queued"`
		Outcome  string `json:"outcome"`
	}
	if err := json.Unmarshal(earlier["controllerNotice"], &controller); err != nil ||
		controller.OutboxID != 900002 || controller.Queued || controller.Outcome != outcome {
		t.Fatalf("the controllerNotice of pod-0 = %s, %v; want row 900002, no longer queued, with the outcome %q", earlier["controllerNotice"], err, outcome)
	}
}

func TestPodReleaseRecordsOmitOnlyAMissingControllerNotice(t *testing.T) {
	t.Parallel()
	h := newPodReleaseHarness(t)
	ctx := t.Context()
	const issue = "LEGION-208"
	at := time.Now().UTC().Truncate(time.Microsecond)
	if _, err := h.store.Pool().Exec(ctx, `alter table workspace_no_reader_observations alter column controller_outbox_id drop not null`); err != nil {
		t.Fatalf("allow a later release's row shape in the test database: %v", err)
	}
	if _, err := h.store.Pool().Exec(ctx, `insert into workspace_no_reader_observations
		(project, issue, pod_uid, operation, observed_at, architect_outbox_id, controller_outbox_id, controller_outcome)
		values ($1, $2, 'pod-older', 'update_round', $3, 900001, 900002, 'no controller holds the role'),
		       ($1, $2, 'pod-newer', 'idle_release', $4, 900003, null, null)`,
		testProject, issue, at, at.Add(time.Minute)); err != nil {
		t.Fatalf("seed the historical and newer observations: %v", err)
	}
	response := h.operator(http.MethodGet, podReleaseRecordsRoute+"?issue="+issue, nil)
	if response.Code != http.StatusOK {
		t.Fatalf("reading workspace history returned %d: %s", response.Code, response.Body)
	}
	var records struct {
		Observations []struct {
			PodUID           string          `json:"podUid"`
			ArchitectNotice  json.RawMessage `json:"architectNotice"`
			ControllerNotice json.RawMessage `json:"controllerNotice"`
		} `json:"observations"`
	}
	if err := json.Unmarshal(response.Body.Bytes(), &records); err != nil || len(records.Observations) != 2 {
		t.Fatalf("decode both observations: %v; body %s", err, response.Body)
	}
	newer, older := records.Observations[0], records.Observations[1]
	if newer.PodUID != "pod-newer" || newer.ArchitectNotice == nil || newer.ControllerNotice != nil {
		t.Errorf("the newer observation must have an architect notice and omit controllerNotice: %s", response.Body)
	}
	var notice struct {
		OutboxID int64 `json:"outboxId"`
	}
	if err := json.Unmarshal(older.ControllerNotice, &notice); err != nil || notice.OutboxID != 900002 || older.PodUID != "pod-older" {
		t.Errorf("the historical observation must still report controller row 900002: %v; body %s", err, response.Body)
	}
}
