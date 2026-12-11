package api

import (
	"context"
	"log/slog"
	"net/http"
	"net/http/httptest"
	"strconv"
	"strings"
	"testing"
	"time"

	"github.com/jackc/pgx/v5"

	"github.com/sjawhar/legion/daemon/internal/claim"
	"github.com/sjawhar/legion/daemon/internal/config"
	"github.com/sjawhar/legion/daemon/internal/pods"
	"github.com/sjawhar/legion/daemon/internal/record"
	"github.com/sjawhar/legion/daemon/internal/store"
	"github.com/sjawhar/legion/daemon/internal/supervise"
)

// The confirmation routes of an issue pod that no path can read (the workspace-release-confirmation
// entry): the controller's under a controller grant, and the operator's under the operator's
// bearer, each over the harness's store, whose runtime names the pod of each issue a test scripts
// (fake.Runtime.ScriptIssuePod).

// podReleaseConfirmationRoute and operatorPodReleaseConfirmationRoute are the two confirmation
// routes, and podReleaseRecordsRoute the read of an issue's records.
const (
	podReleaseConfirmationRoute         = "/legion/v1/issues/pod-release-confirmation"
	operatorPodReleaseConfirmationRoute = "/legion/v1/operator/issues/pod-release-confirmation"
	podReleaseRecordsRoute              = "/legion/v1/issues/pod-release-records"
)

// newPodReleaseHarness is a daemon of the harness's project that records confirmations in the
// harness's store (Options.PodReleases) and holds them to the pods the harness's fake runtime names
// (Options.IssuePods), logging to the harness's serverLog.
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

// declinePod records a decline of issue's pod pod by a left pod's close at at, of reason, as the
// daemon's workspace check records one: a decline of a pod no path can read carries its observation
// and the two notices the daemon writes for it, of kind workspace-no-reader.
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
		controller, err := record.NewOutboxRow(issue, record.ControllerNotice{Kind: record.WorkspaceNoReaderNotice, Reason: words}, at)
		if err != nil {
			t.Fatalf("encode the controller's notice: %v", err)
		}
		decline.NoReader = &store.WorkspaceNoReader{Operation: store.PodReleaseLeftPodClose,
			Evidence:   []string{"architect: the shim refused workspace-work in a response frame", "launcher: it states no readsWorkspace"},
			Architect:  store.IdleReleaseRow{Kind: string(architect.Kind), Payload: architect.Payload},
			Controller: store.IdleReleaseRow{Kind: string(controller.Kind), Payload: controller.Payload}}
	}
	if _, err := h.store.DeclineLeftPodClose(context.Background(), testProject, issue, decline); err != nil {
		t.Fatalf("decline the close of %s's pod %s for %s: %v", issue, pod, reason, err)
	}
}

// confirmed requires a 200 of recorder and answers the records it carries.
func confirmed(t *testing.T, recorder *httptest.ResponseRecorder) PodReleaseRecordsView {
	t.Helper()
	if recorder.Code != http.StatusOK {
		t.Fatalf("the confirmation = %d, want 200; body %s", recorder.Code, recorder.Body)
	}
	var view PodReleaseRecordsView
	decodeInto(t, recorder, &view)
	return view
}

// The controller and the operator each record a person's confirmation of the release of an issue
// pod that no path can read, and no other caller does. A phase worker's grant and an architect's
// are refused CONTROLLER_REQUIRED. The controller's request with no person or no reference is
// refused MISSING_FIELD. Each of these is refused and records nothing: a pod no read found
// unreadable; a pod that is not the issue's pod in the runtime now; a request the runtime cannot
// answer; a pod whose decline on record is a read that found work, or an ordinary failed read; a
// pod whose read found no reader after those, whose decline keeps the work the earlier read found
// (POD_NOT_NO_READER); and, once a read found that work gone and the next found no reader, a
// request while a role of the issue is in a turn (POD_IN_TURN). The controller's confirmation of
// the issue's current pod is recorded with its session, the person and the reference, at the
// daemon's clock, and the log names them. The same request again, and the operator's at the same
// fence, answer that first record, its actor and moment kept. After a turn of the issue's claims,
// the operator's confirmation is a record of its own, which names `operator` as the person. None
// stops a role.
func TestPodReleaseConfirmationRequiresAnAuthorizedCallerAndCurrentUnreadPod(t *testing.T) {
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
	// The read that finds no reader keeps the work the read before the failed one found, so a
	// person's word cannot delete it.
	declinePod(t, h, issue, "pod-a", pods.DeclineWorkspaceNoReader, at.Add(3*time.Minute))
	refused(t, post(ask(controllerGrant, "pod-a")), http.StatusConflict, podNotNoReader)

	// A read finds the work gone, and the next one finds no reader.
	if err := h.store.ForgetIdleDecline(context.Background(), testProject, issue); err != nil {
		t.Fatalf("forget the decline of %s: %v", issue, err)
	}
	declinePod(t, h, issue, "pod-a", pods.DeclineWorkspaceNoReader, at.Add(4*time.Minute))
	// The architect is in the turn of its task, which can write to the disk after the person's
	// word: the confirmation is refused until that turn ends.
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
	// A repeat records nothing, so its line says it answered the record on file, and the line of a
	// recorded confirmation stays the first one's alone.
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
	read := h.request(http.MethodGet, podReleaseRecordsRoute+"?issue="+issue, nil, nil)
	if got := confirmed(t, read); len(got.Confirmations) != 2 || got.Confirmations[0].ID != operator.Confirmations[0].ID {
		t.Fatalf("the read of %s's records = %+v, want both confirmations, newest first", issue, got.Confirmations)
	}
	if state := machine.Claim().State; state != stateBefore {
		t.Errorf("the architect's claim is %s after the confirmations, want %s: a confirmation stops no role", state, stateBefore)
	}
}

// stopRoleInPod records a pause of the harness's Dispatch project that stopped issue's
// implementer in pod at at, as the stop transaction writes the row (store.RecordPauseStoppedTx),
// and ends the pause a minute later, as a resume that found a role of the pod live leaves it.
func stopRoleInPod(t *testing.T, h *harness, issue, pod string, at time.Time) {
	t.Helper()
	ctx := context.Background()
	var pause int64
	if err := h.store.Pool().QueryRow(ctx, `insert into project_pauses (project, began_at, by_kind, reason)
		values ($1, $2, 'operator', 'the model provider is down') returning id`, testDispatchProject, at).Scan(&pause); err != nil {
		t.Fatalf("pause %s: %v", testDispatchProject, err)
	}
	token, err := claim.NewToken(testProject, issue, claim.RoleImplementer)
	if err != nil {
		t.Fatal(err)
	}
	if err := store.Transact(ctx, h.store.Pool(), func(ctx context.Context, tx pgx.Tx) error {
		_, err := store.RecordPauseStoppedTx(ctx, tx, store.Pause{ID: pause, Project: testDispatchProject},
			store.PauseStopClaim{Claim: token, Issue: issue, Role: claim.RoleImplementer}, pod, at, false)
		return err
	}); err != nil {
		t.Fatalf("record the pause's stop of %s in pod %s: %v", token, pod, err)
	}
	if _, err := h.store.Pool().Exec(ctx, `update project_pauses set ended_at = $2, ended_by_kind = 'operator', ended_by_session = ''
		where id = $1`, pause, at.Add(time.Minute)); err != nil {
		t.Fatalf("end pause %d: %v", pause, err)
	}
}

// A pod in which a project's pause stopped a role, whose recorded stop covers it, is refused 409
// POD_PAUSE_STOPPED by the controller's route and by the operator's while its issue is in the
// workflow, and neither records anything: the refusal names the pod and says that only the close
// of the pod, once the issue has left the workflow, uses a confirmation. Once the issue's status
// takes it out of the workflow, the operator's confirmation of the same pod is recorded: the
// routes pass the workflow's rule for such a status (record.OutOfWorkflow), so the store reads the
// issue's standing and not the stop alone.
func TestPodReleaseConfirmationOfAPodAPauseStoppedARoleInWaitsForItsIssueToLeaveTheWorkflow(t *testing.T) {
	t.Parallel()
	h := newPodReleaseHarness(t)
	const issue = "LEGION-208"
	at := time.Now().UTC().Truncate(time.Microsecond)
	seedTree(t, h, issue)
	h.runtime.ScriptIssuePod(issue, "pod-a")
	declinePod(t, h, issue, "pod-a", pods.DeclineWorkspaceNoReader, at)
	stopRoleInPod(t, h, issue, "pod-a", at.Add(time.Minute))
	confirmations := func() int {
		t.Helper()
		records, err := h.store.WorkspaceReleaseRecords(context.Background(), testProject, issue)
		if err != nil {
			t.Fatalf("read the records of %s: %v", issue, err)
		}
		return len(records.Confirmations)
	}
	operatorRequest := OperatorPodReleaseConfirmationRequest{Issue: issue, PodUID: "pod-a", Reason: "The operator lets the workspace go."}

	for name, recorder := range map[string]*httptest.ResponseRecorder{
		"the controller's": h.request(http.MethodPost, podReleaseConfirmationRoute, PodReleaseConfirmationRequest{
			GrantID: h.controllerSession(), Issue: issue, PodUID: "pod-a",
			Reason: "The person answered the ask and lets the workspace go.", ConfirmedBy: "a person", Source: "dispatch://ACME-1115/ask/7",
		}, nil),
		"the operator's": h.operator(http.MethodPost, operatorPodReleaseConfirmationRoute, operatorRequest),
	} {
		text := refused(t, recorder, http.StatusConflict, podPauseStopped)
		for _, want := range []string{"pod-a", issue, "is still in the workflow", "Only the close of the pod, once " + issue + " has left the workflow, uses one"} {
			if !strings.Contains(text, want) {
				t.Errorf("%s refusal says %q, want it to say %q", name, text, want)
			}
		}
	}
	if got := confirmations(); got != 0 {
		t.Fatalf("the confirmations after the refusals = %d, want none", got)
	}
	if lines := h.serverLog.lines("refused a confirmation", "code="+podPauseStopped, "pod=pod-a"); len(lines) != 2 {
		t.Errorf("the log lines of the refusals = %q, want one for each route naming the code and the pod", lines)
	}

	if _, err := h.store.Pool().Exec(context.Background(), `update issues set status = 'backlog' where key = $1`, issue); err != nil {
		t.Fatalf("take %s out of the workflow: %v", issue, err)
	}
	view := confirmed(t, h.operator(http.MethodPost, operatorPodReleaseConfirmationRoute, operatorRequest))
	if len(view.Confirmations) != 1 || view.Confirmations[0].PodUID != "pod-a" {
		t.Fatalf("the operator's confirmation once %s left the workflow answered %+v, want the one confirmation of pod-a", issue, view.Confirmations)
	}
}

// The controller's confirmation answers the body the TypeScript client parses: it is written from
// what the real route answers for a pod no path can read, read twice, so the observation carries
// the later read too, and the contract's schema and the plugin's tool read the daemon's own bytes.
// The ids and the moments the store chooses are pinned, so the golden changes only with the body's
// shape.
func TestPodReleaseConfirmationRouteGolden(t *testing.T) {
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
	o.ArchitectNotice.OutboxID, o.ControllerNotice.OutboxID = 41, 42
	o.ArchitectNotice.NextAt, o.ControllerNotice.NextAt = new(observed), new(observed)
	c.ID, c.ConfirmedAt = 3, observed.Add(time.Hour)
	golden(t, "pod-release-confirmation.json", view)
}
