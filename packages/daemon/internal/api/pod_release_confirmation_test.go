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
// and the architect's notice the daemon writes for it, of kind workspace-no-reader.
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
// pod that no path can read; the architect that owns the issue does too
// (TestPodReleaseConfirmationTakesTheGrantOfTheArchitectThatOwnsTheIssue). A phase worker's grant
// is refused CONTROLLER_OR_ARCHITECT_REQUIRED. The controller's request with no person or no
// reference is refused MISSING_FIELD. Each of these is refused and records nothing: a pod no read found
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

	refused(t, post(ask(worker.GrantID, "pod-a")), http.StatusForbidden, "CONTROLLER_OR_ARCHITECT_REQUIRED")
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

// The architect that owns an issue records a person's confirmation for that issue's pod with its
// own grant, and the record names the architect and its session as the caller. The owner is the
// end of the owner walk from the issue, as the daemon's pod notices walk it, so the child's own
// architect owns the child while it holds its role. The root architect above it, an architect of
// another tree and a phase worker of the child are refused, each recording nothing: the two
// architects 403 ISSUE_NOT_OWNED, naming the owner, and the worker 403
// CONTROLLER_OR_ARCHITECT_REQUIRED. The architect's request with no person or no reference is
// refused MISSING_FIELD, as the controller's is.
//
// The negative control is the route taking any architect's grant with no owner check: the root
// architect's confirmation is then recorded, where this test wants it refused.
func TestPodReleaseConfirmationTakesTheGrantOfTheArchitectThatOwnsTheIssue(t *testing.T) {
	h := newPodReleaseHarness(t)
	const issue = "LEGION-209"
	root := newLiveClaim(t, h, "LEGION-208", claim.RoleArchitect)
	seedTree(t, h, "LEGION-208", issue)
	child := newLiveClaimIn(t, h, "LEGION-208", issue, claim.RoleArchitect)
	foreign := newLiveClaim(t, h, "LEGION-999", claim.RoleArchitect)
	worker := newLiveClaimIn(t, h, "LEGION-208", issue, claim.RoleImplementer)
	h.runtime.ScriptIssuePod(issue, "pod-c")
	declinePod(t, h, issue, "pod-c", pods.DeclineWorkspaceNoReader, time.Now().UTC().Truncate(time.Microsecond))
	// A role of the issue in a turn refuses every confirmation (POD_IN_TURN), so both claims of
	// the child end the turn newLiveClaim started.
	for _, token := range []claim.Token{child.token, worker.token} {
		machine, supervised := h.supervisor.Machine(token)
		if !supervised {
			t.Fatalf("no machine for %s", token)
		}
		if err := machine.Handle(context.Background(), supervise.StreamTurnEnd{Claim: token}); err != nil {
			t.Fatalf("end the turn of %s: %v", token, err)
		}
	}
	ask := func(grant string) PodReleaseConfirmationRequest {
		return PodReleaseConfirmationRequest{GrantID: grant, Issue: issue, PodUID: "pod-c",
			Reason: "The person answered the ask and lets the workspace go.", ConfirmedBy: "a person", Source: "dispatch://ACME-1115/ask/9"}
	}
	post := func(body any) *httptest.ResponseRecorder {
		return h.request(http.MethodPost, podReleaseConfirmationRoute, body, nil)
	}

	if text := refused(t, post(ask(root.grant(t))), http.StatusForbidden, "ISSUE_NOT_OWNED"); !strings.Contains(text, string(child.token)) {
		t.Errorf("the refusal of the root architect says %q, want it to name the owner %s", text, child.token)
	}
	refused(t, post(ask(foreign.grant(t))), http.StatusForbidden, "ISSUE_NOT_OWNED")
	refused(t, post(ask(worker.grant(t))), http.StatusForbidden, "CONTROLLER_OR_ARCHITECT_REQUIRED")
	noSource := ask(child.grant(t))
	noSource.Source = ""
	refused(t, post(noSource), http.StatusBadRequest, "MISSING_FIELD")
	if records, err := h.store.WorkspaceReleaseRecords(context.Background(), testProject, issue); err != nil || len(records.Confirmations) != 0 {
		t.Fatalf("the confirmations of %s after the refusals = %+v, %v; want none", issue, records.Confirmations, err)
	}

	view := confirmed(t, post(ask(child.grant(t))))
	if len(view.Confirmations) != 1 {
		t.Fatalf("the architect's confirmation answered %+v, want one confirmation", view.Confirmations)
	}
	if got := view.Confirmations[0]; got.PodUID != "pod-c" || got.Caller != (PauseActorView{Kind: "architect", Session: child.session}) ||
		got.ConfirmedBy != "a person" || got.Source != "dispatch://ACME-1115/ask/9" {
		t.Fatalf("the architect's confirmation = %+v, want pod-c by the architect's session %s, the person and the reference", got, child.session)
	}
	if lines := h.serverLog.lines("recorded a person's confirmation", "caller=architect", "caller_session="+child.session, "pod=pod-c"); len(lines) != 1 {
		t.Errorf("the log lines of the recorded confirmation = %q, want one naming the architect and its session", lines)
	}
}

// The controller's confirmation answers the body the TypeScript client parses: it is written from
// what the real route answers for a pod no path can read, read twice, so the observation carries
// the later read too, and the contract's schema and the plugin's tool read the daemon's own bytes.
// The observation is one this release writes, which queues the architect's notice alone, so the
// body carries no controllerNotice: a record of a row the daemon never queued would name the
// outbox id 0, which the plugins' schema refuses. The ids and the moments the store chooses are
// pinned, so the golden changes only with the body's shape.
func TestPodReleaseConfirmationRouteGolden(t *testing.T) {
	h := newPodReleaseHarness(t)
	const issue = "LEGION-208"
	observed := time.Date(2026, 12, 7, 4, 0, 0, 0, time.UTC)
	h.runtime.ScriptIssuePod(issue, "pod-a")
	declinePod(t, h, issue, "pod-a", pods.DeclineWorkspaceNoReader, observed)
	declinePod(t, h, issue, "pod-a", pods.DeclineWorkspaceNoReader, observed.Add(30*time.Minute))
	recorder := h.request(http.MethodPost, podReleaseConfirmationRoute, PodReleaseConfirmationRequest{
		GrantID: h.controllerSession(), Issue: issue, PodUID: "pod-a",
		Reason: "The person answered the ask and lets the workspace go.", ConfirmedBy: "a person", Source: "dispatch://ACME-1115/ask/7",
	}, nil)
	var served struct {
		Observations []map[string]json.RawMessage `json:"observations"`
	}
	if err := json.Unmarshal(recorder.Body.Bytes(), &served); err != nil {
		t.Fatalf("decode the confirmation's answer %s: %v", recorder.Body, err)
	}
	if len(served.Observations) != 1 {
		t.Fatalf("the confirmation answered %s, want one observation", recorder.Body)
	}
	if notice, carried := served.Observations[0]["controllerNotice"]; carried {
		t.Fatalf("the observation carries controllerNotice %s, want none: the daemon queued no controller row for it", notice)
	}
	view := confirmed(t, recorder)
	if len(view.Observations) != 1 || len(view.Confirmations) != 1 {
		t.Fatalf("the confirmation answered %+v, want one observation and one confirmation", view)
	}
	o, c := &view.Observations[0], &view.Confirmations[0]
	o.ArchitectNotice.OutboxID, o.ArchitectNotice.NextAt = 41, new(observed)
	c.ID, c.ConfirmedAt = 3, observed.Add(time.Hour)
	golden(t, "pod-release-confirmation.json", view)
}

// An observation's record carries the controller's notice only where the observation names a
// controller row, which an earlier release queued: an observation this release writes names
// none, and its record carries no controllerNotice, so no reader is served the outbox id 0. The
// state's issue, its record and the confirmation's answer each carry this view
// (PodReleaseRecordsViewOf).
//
// The negative control is the controller's notice written for every observation: the new one then
// carries controllerNotice with outboxId 0.
func TestAnObservationWithNoControllerRowCarriesNoControllerNotice(t *testing.T) {
	at := time.Date(2026, 12, 16, 6, 0, 0, 0, time.UTC)
	view := PodReleaseRecordsViewOf(store.WorkspaceReleaseRecords{Observations: []store.NoReaderObservation{
		{PodUID: "pod-new", Operation: store.PodReleaseIdleRelease, ObservedAt: at,
			Architect: store.NoReaderDelivery{OutboxID: 51, Queued: true}},
		{PodUID: "pod-old", Operation: store.PodReleaseIdleRelease, ObservedAt: at.Add(-time.Hour),
			Architect:  store.NoReaderDelivery{OutboxID: 41, Outcome: "delivered", DeliveredAt: at},
			Controller: store.NoReaderDelivery{OutboxID: 42, Outcome: "delivered", DeliveredAt: at}},
	}})
	encoded, err := json.Marshal(view)
	if err != nil {
		t.Fatal(err)
	}
	var served struct {
		Observations []map[string]json.RawMessage `json:"observations"`
	}
	if err := json.Unmarshal(encoded, &served); err != nil {
		t.Fatal(err)
	}
	if len(served.Observations) != 2 {
		t.Fatalf("the records %s carry %d observations, want 2", encoded, len(served.Observations))
	}
	if notice, carried := served.Observations[0]["controllerNotice"]; carried {
		t.Errorf("the new observation carries controllerNotice %s, want none", notice)
	}
	var old NoReaderNoticeView
	if err := json.Unmarshal(served.Observations[1]["controllerNotice"], &old); err != nil || old.OutboxID != 42 || old.Outcome != "delivered" {
		t.Errorf("the earlier release's observation carries controllerNotice %s (%v), want its row 42, delivered", served.Observations[1]["controllerNotice"], err)
	}
}
