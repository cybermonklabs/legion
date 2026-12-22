package api

import (
	"bytes"
	"context"
	"encoding/json"
	"log/slog"
	"net/http"
	"net/http/httptest"
	"reflect"
	"strconv"
	"strings"
	"testing"
	"time"

	"github.com/jackc/pgx/v5"

	"github.com/sjawhar/legion/daemon/internal/claim"
	"github.com/sjawhar/legion/daemon/internal/config"
	"github.com/sjawhar/legion/daemon/internal/pods"
	"github.com/sjawhar/legion/daemon/internal/record"
	"github.com/sjawhar/legion/daemon/internal/runtime"
	"github.com/sjawhar/legion/daemon/internal/store"
	"github.com/sjawhar/legion/daemon/internal/supervise"
)

// The confirmation routes of an issue pod that no path can read (the workspace-release-confirmation
// entry): the controller's or owning architect's under their grant, and the operator's under the
// operator's bearer. Each uses the harness's store and the pod named by fake.Runtime.ScriptIssuePod.

// podReleaseConfirmationRoute and operatorPodReleaseConfirmationRoute are the two confirmation
// routes, and podReleaseRecordsRoute the read of an issue's records.
const (
	podReleaseConfirmationRoute         = "/legion/v1/issues/pod-release-confirmation"
	operatorPodReleaseConfirmationRoute = "/legion/v1/operator/issues/pod-release-confirmation"
	podReleaseRecordsRoute              = "/legion/v1/issues/pod-release-records"
)

// newPodReleaseHarness serves confirmations against the harness's real store and scripted pods.
func newPodReleaseHarness(t *testing.T) *harness {
	t.Helper()
	h := newHarness(t)
	h.servePodReleases(h.runtime)
	return h
}

// servePodReleases installs the confirmation routes backed by the harness's real store.
func (h *harness) servePodReleases(issuePods runtime.IssuePodReader) {
	h.serveWith(Options{
		Steps:      config.DesignGateRootIssues.Steps(),
		Supervisor: h.supervisor, BootTokens: h.tokens, Project: testProject, DispatchProject: testDispatchProject,
		OperatorToken: testOperatorToken, Controller: h.store, Log: slog.New(slog.NewTextHandler(h.serverLog, nil)),
		Pool: h.store.Pool(), Record: record.NewStore(), PodReleases: h.store, IssuePods: issuePods,
	})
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

// readPreWarningPodReleaseRecords keeps the pre-warning CLI's success reader independent of the
// live API structs. Its fields are the old PodReleaseRecordsView and nested views, and its decoder
// is cmd/legion's decodeAnswer: DisallowUnknownFields remains enabled. It reads actual handler
// bytes while ignoring the new response header, as a deployed client does.
func readPreWarningPodReleaseRecords(t *testing.T, response *httptest.ResponseRecorder) {
	t.Helper()
	type actor struct {
		Kind    string `json:"kind"`
		Session string `json:"session,omitempty"`
	}
	type notice struct {
		OutboxID    int64      `json:"outboxId"`
		Queued      bool       `json:"queued"`
		Attempts    int        `json:"attempts"`
		LastError   string     `json:"lastError,omitempty"`
		NextAt      *time.Time `json:"nextAt,omitempty"`
		Outcome     string     `json:"outcome,omitempty"`
		DeliveredAt *time.Time `json:"deliveredAt,omitempty"`
	}
	type observation struct {
		PodUID           string     `json:"podUid"`
		Operation        string     `json:"operation"`
		Evidence         []string   `json:"evidence"`
		ObservedAt       time.Time  `json:"observedAt"`
		LastReadAt       *time.Time `json:"lastReadAt,omitempty"`
		LastEvidence     []string   `json:"lastEvidence,omitempty"`
		ArchitectNotice  notice     `json:"architectNotice"`
		ControllerNotice notice     `json:"controllerNotice"`
	}
	type confirmation struct {
		ID          int64      `json:"id"`
		PodUID      string     `json:"podUid"`
		Caller      actor      `json:"caller"`
		ConfirmedBy string     `json:"confirmedBy"`
		Source      string     `json:"source,omitempty"`
		Reason      string     `json:"reason"`
		ConfirmedAt time.Time  `json:"confirmedAt"`
		StartedRow  int64      `json:"startedRow"`
		TurnStart   *time.Time `json:"turnStart,omitempty"`
		UsedAt      *time.Time `json:"usedAt,omitempty"`
		UsedAct     string     `json:"usedAct,omitempty"`
	}
	var records struct {
		Observations  []observation  `json:"observations"`
		Confirmations []confirmation `json:"confirmations"`
	}
	decoder := json.NewDecoder(bytes.NewReader(response.Body.Bytes()))
	decoder.DisallowUnknownFields()
	if err := decoder.Decode(&records); err != nil {
		t.Fatalf("the pre-warning strict success reader rejected the handler's body %s: %v", response.Body, err)
	}
	if records.Observations == nil || len(records.Confirmations) != 1 || records.Confirmations[0].ID == 0 {
		t.Fatalf("the pre-warning success reader decoded %+v, want observations and one saved confirmation", records)
	}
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
	read := h.operator(http.MethodGet, podReleaseRecordsRoute+"?issue="+issue, nil)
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
// The architect can record consent inside its own turn, but not while a worker is also in a turn.
// Neither the store nor the idle view may use that consent until the architect's turn ends. A new
// turn then invalidates it even after the new turn ends.
//
// The negative control is the route taking any architect's grant with no owner check: the root
// architect's confirmation is then recorded, where this test wants it refused.
func TestPodReleaseConfirmationTakesTheGrantOfTheArchitectThatOwnsTheIssue(t *testing.T) {
	h := newPodReleaseHarness(t)
	ctx := context.Background()
	const issue, pod = "LEGION-209", "pod-c"
	at := time.Now().UTC().Truncate(time.Microsecond)
	clock := &steppedClock{now: at}
	h.supervisor.deps.Clock = clock
	root := newLiveClaim(t, h, "LEGION-208", claim.RoleArchitect)
	seedTree(t, h, "LEGION-208", issue)
	foreign := newLiveClaim(t, h, "LEGION-999", claim.RoleArchitect)
	worker := newLiveClaimIn(t, h, "LEGION-208", issue, claim.RoleImplementer)
	clock.set(at.Add(time.Minute))
	child := newLiveClaimIn(t, h, "LEGION-208", issue, claim.RoleArchitect)
	h.runtime.ScriptIssuePod(issue, pod)
	declinePod(t, h, issue, pod, pods.DeclineWorkspaceNoReader, clock.Now())
	workingClaim := func(token claim.Token) *supervise.Machine {
		t.Helper()
		machine, ok := h.supervisor.Machine(token)
		if !ok {
			t.Fatalf("no machine for %s", token)
		}
		c := machine.Claim()
		if c.State != supervise.StateWorking || c.Locator == nil {
			t.Fatalf("%s is %s with locator %v, want a running process in a turn", token, c.State, c.Locator)
		}
		return machine
	}
	workerMachine, childMachine := workingClaim(worker.token), workingClaim(child.token)
	ask := func(grant string) PodReleaseConfirmationRequest {
		return PodReleaseConfirmationRequest{GrantID: grant, Issue: issue, PodUID: pod,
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
	refused(t, post(ask(child.grant(t))), http.StatusConflict, podInTurn)
	if records, err := h.store.WorkspaceReleaseRecords(ctx, testProject, issue); err != nil || len(records.Confirmations) != 0 {
		t.Fatalf("the confirmations of %s after the refusals = %+v, %v; want none", issue, records.Confirmations, err)
	}
	if err := workerMachine.Handle(ctx, supervise.StreamTurnEnd{Claim: worker.token}); err != nil {
		t.Fatalf("end the worker's turn: %v", err)
	}
	workingClaim(child.token)

	view := confirmed(t, post(ask(child.grant(t))))
	if len(view.Confirmations) != 1 {
		t.Fatalf("the architect's confirmation answered %+v, want one confirmation", view.Confirmations)
	}
	got := view.Confirmations[0]
	if got.PodUID != pod || got.Caller != (PauseActorView{Kind: "architect", Session: child.session}) ||
		got.ConfirmedBy != "a person" || got.Source != "dispatch://ACME-1115/ask/9" {
		t.Fatalf("the architect's confirmation = %+v, want pod-c by the architect's session %s, the person and the reference", got, child.session)
	}
	if got.TurnStart == nil || !got.TurnStart.Equal(clock.Now()) || got.UsedAt != nil || got.UsedAct != "" {
		t.Fatalf("the architect's confirmation = %+v, want the architect's current turn in the fence, unused", got)
	}
	if lines := h.serverLog.lines("recorded a person's confirmation", "caller=architect", "caller_session="+child.session, "pod=pod-c"); len(lines) != 1 {
		t.Errorf("the log lines of the recorded confirmation = %q, want one naming the architect and its session", lines)
	}
	checkUse := func(when string, id int64, want bool) {
		t.Helper()
		held, holds, err := h.store.PodReleaseConfirmationNow(ctx, testProject, issue, pod)
		if err != nil || holds != want || (want && held.ID != id) {
			t.Fatalf("%s: current confirmation = %d, holds %t, error %v; want confirmation %d to hold: %t", when, held.ID, holds, err, id, want)
		}
		if _, err := h.store.ReleaseIdleIssue(ctx, testProject, issue, func(view pods.IdleView) (store.IdleReleaseMark, error) {
			view.PodUID = pod
			if !view.Found || view.Declined.Confirmation.ID != id || view.Declined.Confirmed(view) != want {
				t.Errorf("%s: the idle view found %t, decline %+v; want confirmation %d to hold: %t", when, view.Found, view.Declined, id, want)
			}
			return store.IdleReleaseMark{}, nil
		}, nil); err != nil {
			t.Fatalf("%s: read the idle view: %v", when, err)
		}
		used, err := h.store.UsePodReleaseConfirmation(ctx, testProject, issue, pod, id, store.PodReleaseUpdateRound, clock.Now())
		if err != nil || used != want {
			t.Fatalf("%s: use confirmation %d = %t, %v; want %t", when, id, used, err, want)
		}
	}
	checkUse("inside the recording turn", got.ID, false)
	if records, err := h.store.WorkspaceReleaseRecords(ctx, testProject, issue); err != nil ||
		len(records.Confirmations) != 1 || !records.Confirmations[0].UsedAt.IsZero() || records.Confirmations[0].UsedAct != "" {
		t.Fatalf("the confirmation after refused use = %+v, %v; want one unused record", records.Confirmations, err)
	}
	// A tagged start is the shim replaying the running turn, not a new run.
	clock.set(at.Add(2 * time.Minute))
	if err := childMachine.Handle(ctx, supervise.StreamTurnStart{Claim: child.token, DeliveryID: "outbox:" + string(child.token)}); err != nil {
		t.Fatalf("replay the architect's recording turn: %v", err)
	}
	if err := childMachine.Handle(ctx, supervise.StreamTurnEnd{Claim: child.token}); err != nil {
		t.Fatalf("end the architect's recording turn: %v", err)
	}
	checkUse("after the recording turn", got.ID, true)
	clock.set(at.Add(3 * time.Minute))
	if err := childMachine.Handle(ctx, supervise.StreamTurnStart{Claim: child.token}); err != nil {
		t.Fatalf("start the architect's later turn: %v", err)
	}
	checkUse("inside a later turn", got.ID, false)
	if err := childMachine.Handle(ctx, supervise.StreamTurnEnd{Claim: child.token}); err != nil {
		t.Fatalf("end the architect's later turn: %v", err)
	}
	checkUse("after a later turn", got.ID, false)

	// A second untagged start can arrive with no preceding end frame. Once it ends, the
	// confirmation from the preceding run must still be invalid.
	clock.set(at.Add(4 * time.Minute))
	if err := childMachine.Handle(ctx, supervise.StreamTurnStart{Claim: child.token}); err != nil {
		t.Fatalf("start the turn for a new confirmation: %v", err)
	}
	next := confirmed(t, post(ask(child.grant(t))))
	if len(next.Confirmations) != 2 || next.Confirmations[0].ID == got.ID ||
		next.Confirmations[0].TurnStart == nil || !next.Confirmations[0].TurnStart.Equal(clock.Now()) {
		t.Fatalf("the second confirmation answered %+v, want a fresh record at the current turn", next.Confirmations)
	}
	clock.set(at.Add(5 * time.Minute))
	if err := childMachine.Handle(ctx, supervise.StreamTurnStart{Claim: child.token}); err != nil {
		t.Fatalf("start a new run in the open turn: %v", err)
	}
	if err := childMachine.Handle(ctx, supervise.StreamTurnEnd{Claim: child.token}); err != nil {
		t.Fatalf("end the new run: %v", err)
	}
	checkUse("after a new run whose preceding end was not read", next.Confirmations[0].ID, false)
}

type podReleaseIssuePodFunc func(issue string) (string, bool)

func (f podReleaseIssuePodFunc) IssuePod(issue string) (string, bool) { return f(issue) }

// A stop that would warn cannot make the former owner's request succeed. The new owner can
// record the confirmation and receives the warning for the same pod.
func TestPodReleaseConfirmationRejectsAnArchitectWhoLostOwnershipAfterPrecheck(t *testing.T) {
	h := newHarness(t)
	ctx := context.Background()
	const tree, issue, pod = "LEGION-208", "LEGION-209", "pod-c"
	root := newLiveClaim(t, h, tree, claim.RoleArchitect)
	seedTree(t, h, tree, issue)
	h.runtime.ScriptIssuePod(issue, pod)
	at := time.Now().UTC().Truncate(time.Microsecond)
	declinePod(t, h, issue, pod, pods.DeclineWorkspaceNoReader, at)
	stopRoleInPod(t, h, issue, pod, at.Add(time.Minute))
	var child liveClaim
	h.servePodReleases(podReleaseIssuePodFunc(func(key string) (string, bool) {
		// The route reaches the runtime only after the root passed its owner check. Start the
		// child's own architect here, then end its turn so only ownership can refuse the write.
		if child.token == "" {
			child = newLiveClaimIn(t, h, tree, issue, claim.RoleArchitect)
			machine, ok := h.supervisor.Machine(child.token)
			if !ok {
				t.Fatalf("no machine for %s", child.token)
			}
			if err := machine.Handle(ctx, supervise.StreamTurnEnd{Claim: child.token}); err != nil {
				t.Fatalf("end the new owner's turn: %v", err)
			}
		}
		return h.runtime.IssuePod(key)
	}))
	post := func(actor liveClaim) *httptest.ResponseRecorder {
		return h.request(http.MethodPost, podReleaseConfirmationRoute, PodReleaseConfirmationRequest{
			GrantID: actor.grant(t), Issue: issue, PodUID: pod, Reason: "The person lets the workspace go.",
			ConfirmedBy: "a person", Source: "dispatch://ACME-1115/ask/9",
		}, nil)
	}
	response := post(root)
	text := refused(t, response, http.StatusForbidden, "ISSUE_NOT_OWNED")
	if warning := response.Header().Get(PodReleaseWarningHeader); warning != "" {
		t.Errorf("the former owner's refused request has warning %q, want none", warning)
	}
	if child.token == "" || !strings.Contains(text, string(child.token)) {
		t.Fatalf("the refusal says %q, want it to name the new owner after the precheck, %s", text, child.token)
	}
	if records, err := h.store.WorkspaceReleaseRecords(ctx, testProject, issue); err != nil || len(records.Confirmations) != 0 {
		t.Fatalf("the confirmations after the former owner's request = %+v, %v; want none", records.Confirmations, err)
	}
	response = post(child)
	view := confirmed(t, response)
	if warning := response.Header().Get(PodReleaseWarningHeader); !strings.Contains(warning, "Idle release, an update round and a launch cannot use this confirmation.") {
		t.Errorf("the owning architect's warning = %q, want the pause-stop restriction for this pod", warning)
	}
	if len(view.Confirmations) != 1 || view.Confirmations[0].Caller != (PauseActorView{Kind: "architect", Session: child.session}) {
		t.Fatalf("the new owner's request answered %+v, want one confirmation by %s", view.Confirmations, child.session)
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

// Both routes keep valid consent and warn without changing the records body. Each can be the
// first writer or a repeat, including a repeat after a stop was recorded. Leaving the workflow
// removes the warning without changing the original record.
func TestPodReleaseConfirmationWarnsForPauseStoppedPodsWithoutChangingTheRecord(t *testing.T) {
	t.Parallel()
	for _, controllerFirst := range []bool{false, true} {
		for _, stopAfterFirst := range []bool{false, true} {
			name := "operator_first"
			if controllerFirst {
				name = "controller_first"
			}
			if stopAfterFirst {
				name += "/stop_after_confirmation"
			} else {
				name += "/stop_before_confirmation"
			}
			t.Run(name, func(t *testing.T) {
				t.Parallel()
				h := newPodReleaseHarness(t)
				const issue = "LEGION-208"
				at := time.Now().UTC().Truncate(time.Microsecond)
				seedTree(t, h, issue)
				h.runtime.ScriptIssuePod(issue, "pod-a")
				declinePod(t, h, issue, "pod-a", pods.DeclineWorkspaceNoReader, at)
				grant := h.controllerSession()
				post := func(controller bool) *httptest.ResponseRecorder {
					if controller {
						return h.request(http.MethodPost, podReleaseConfirmationRoute, PodReleaseConfirmationRequest{
							GrantID: grant, Issue: issue, PodUID: "pod-a", Reason: "The person lets the workspace go.",
							ConfirmedBy: "a person", Source: "dispatch://ACME-1115/ask/7",
						}, nil)
					}
					return h.operator(http.MethodPost, operatorPodReleaseConfirmationRoute,
						OperatorPodReleaseConfirmationRequest{Issue: issue, PodUID: "pod-a", Reason: "The operator lets the workspace go."})
				}
				if !stopAfterFirst {
					stopRoleInPod(t, h, issue, "pod-a", at.Add(time.Minute))
				}
				requireWarning := func(response *httptest.ResponseRecorder) {
					t.Helper()
					warnings := response.Header().Values(PodReleaseWarningHeader)
					if len(warnings) != 1 || warnings[0] == "" {
						t.Fatalf("warning headers = %q, want exactly one nonempty warning", warnings)
					}
					warning := warnings[0]
					// Go writes header bytes verbatim, but fetch decodes them as Latin-1.
					// Printable ASCII keeps one line with the same text in both clients.
					for i := range len(warning) {
						if warning[i] < ' ' || warning[i] > '~' {
							t.Fatalf("warning header byte %d = %#x, want printable ASCII on one line: %q", i, warning[i], warning)
						}
					}
					for _, part := range []string{"pod-a", issue, "recorded pause stop", "workflow", "retro",
						"Idle release", "update round", "launch", "cannot use this confirmation", "left-pod close",
						"has left the workflow", "no retro holds the pod", "docs/kubernetes/carrying-unpushed-work-out-of-an-issues-pod.md",
						"Carrying unpushed work out of an issue's pod"} {
						if !strings.Contains(warning, part) {
							t.Errorf("warning %q lacks the required restriction or remedy %q", warning, part)
						}
					}
				}
				var original PodReleaseConfirmationView
				var originalBody string
				for i, controller := range []bool{controllerFirst, !controllerFirst, controllerFirst} {
					if i == 1 && stopAfterFirst {
						stopRoleInPod(t, h, issue, "pod-a", at.Add(time.Minute))
					}
					response := post(controller)
					body := response.Body.String()
					readPreWarningPodReleaseRecords(t, response)
					view := confirmed(t, response)
					if len(view.Confirmations) != 1 {
						t.Fatalf("request %d answered %+v, want one confirmation", i, view.Confirmations)
					}
					if i == 0 {
						original = view.Confirmations[0]
						originalBody = body
						if original.ID == 0 || original.ConfirmedAt.IsZero() {
							t.Fatalf("the first record = %+v, want a saved identity and time", original)
						}
					} else if !reflect.DeepEqual(view.Confirmations[0], original) {
						t.Fatalf("request %d answered %+v, want the original record unchanged: %+v", i, view.Confirmations[0], original)
					}
					if i == 2 && body != originalBody {
						t.Fatalf("request %d changed the records body from %s to %s", i, originalBody, body)
					}
					warnings := response.Header().Values(PodReleaseWarningHeader)
					if i == 0 && stopAfterFirst {
						if len(warnings) != 0 {
							t.Fatalf("the confirmation before the stop has warnings %q, want none", warnings)
						}
					} else {
						requireWarning(response)
					}
				}
				warned := 3
				recorded := 1
				if stopAfterFirst {
					warned, recorded = 2, 0
				}
				identity := []string{"would refuse a confirmation", "code=" + podPauseStopped, "issue=" + issue,
					"pod=pod-a", "confirmation=" + strconv.FormatInt(original.ID, 10), "warning=", "docs/kubernetes/carrying-unpushed-work-out-of-an-issues-pod.md"}
				if lines := h.serverLog.lines(identity...); len(lines) != warned {
					t.Errorf("warning log lines = %q, want %d with the would-be code, issue, pod, confirmation and remedy", lines, warned)
				}
				if lines := h.serverLog.lines(append(identity, "recorded=true")...); len(lines) != recorded {
					t.Errorf("new-record warning log lines = %q, want %d", lines, recorded)
				}
				if lines := h.serverLog.lines(append(identity, "recorded=false")...); len(lines) != warned-recorded {
					t.Errorf("existing-record warning log lines = %q, want %d", lines, warned-recorded)
				}
				if _, err := h.store.Pool().Exec(context.Background(), `update issues set status = 'backlog' where key = $1`, issue); err != nil {
					t.Fatalf("take %s out of the workflow: %v", issue, err)
				}
				response := post(!controllerFirst)
				view := confirmed(t, response)
				if len(response.Header().Values(PodReleaseWarningHeader)) != 0 || len(view.Confirmations) != 1 ||
					!reflect.DeepEqual(view.Confirmations[0], original) {
					t.Fatalf("the confirmation after leaving the workflow = %+v, headers %v; want the original record without a warning", view, response.Header())
				}
				if lines := h.serverLog.lines(identity...); len(lines) != warned {
					t.Errorf("warning log lines after leaving the workflow = %q, want the same %d", lines, warned)
				}
				if _, err := h.store.Pool().Exec(context.Background(), `insert into run_retros
					(issue, generation, tree, started_at, retro_started_at, opened_at, bound_at, agent)
					values ($1, 1, $1, now() - interval '2 hours', now() - interval '1 hour',
						now() - interval '1 hour', now() + interval '23 hours', 'legion-legion-legion-208-implementer')`, issue); err != nil {
					t.Fatalf("open the retro that keeps the left pod live: %v", err)
				}
				for _, controller := range []bool{false, true} {
					response := post(controller)
					readPreWarningPodReleaseRecords(t, response)
					view := confirmed(t, response)
					requireWarning(response)
					if len(view.Confirmations) != 1 || !reflect.DeepEqual(view.Confirmations[0], original) {
						t.Fatalf("the confirmation while a retro holds the left pod = %+v; want the original record unchanged", view)
					}
				}
				if lines := h.serverLog.lines(append(identity, "recorded=false")...); len(lines) != warned-recorded+2 {
					t.Errorf("existing-record warning log lines after the retro holds the pod = %q, want %d", lines, warned-recorded+2)
				}
			})
		}
	}
}

// A stop that would warn never converts an invalid request to success. Both HTTP handlers keep
// missing consent, the current-pod check, no-reader evidence, retained work and active-turn
// refusals, and emit neither a warning header nor a would-be refusal log for them.
func TestPodReleasePauseStopWarningsDoNotMaskConfirmationRefusals(t *testing.T) {
	t.Parallel()
	for _, tc := range []struct {
		name   string
		status int
		code   string
	}{
		{name: "missing_consent", status: http.StatusBadRequest, code: "MISSING_FIELD"},
		{name: "wrong_pod", status: http.StatusConflict, code: podUIDMismatch},
		{name: "no_observation", status: http.StatusConflict, code: podNotNoReader},
		{name: "retained_work", status: http.StatusConflict, code: podNotNoReader},
		{name: "active_turn", status: http.StatusConflict, code: podInTurn},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			h := newPodReleaseHarness(t)
			const issue = "LEGION-208"
			at := time.Now().UTC().Truncate(time.Microsecond)
			architect := treeArchitect(t, h)
			machine, ok := h.supervisor.Machine(architect.token)
			if !ok {
				t.Fatalf("no machine for %s", architect.token)
			}
			if tc.name != "active_turn" {
				if err := machine.Handle(context.Background(), supervise.StreamTurnEnd{Claim: architect.token}); err != nil {
					t.Fatalf("end the architect's turn: %v", err)
				}
			}
			h.runtime.ScriptIssuePod(issue, "pod-a")
			if tc.name != "no_observation" {
				declinePod(t, h, issue, "pod-a", pods.DeclineWorkspaceNoReader, at)
			}
			stopRoleInPod(t, h, issue, "pod-a", at.Add(time.Minute))
			switch tc.name {
			case "wrong_pod":
				h.runtime.ScriptIssuePod(issue, "pod-b")
			case "retained_work":
				declinePod(t, h, issue, "pod-a", pods.DeclineUnpushedWork, at.Add(2*time.Minute))
				declinePod(t, h, issue, "pod-a", pods.DeclineWorkspaceNoReader, at.Add(3*time.Minute))
			}
			reason := "The person lets the workspace go."
			if tc.name == "missing_consent" {
				reason = " "
			}
			for _, operator := range []bool{false, true} {
				route := "controller"
				if operator {
					route = "operator"
				}
				t.Run(route, func(t *testing.T) {
					var response *httptest.ResponseRecorder
					if operator {
						response = h.operator(http.MethodPost, operatorPodReleaseConfirmationRoute,
							OperatorPodReleaseConfirmationRequest{Issue: issue, PodUID: "pod-a", Reason: reason})
					} else {
						response = h.request(http.MethodPost, podReleaseConfirmationRoute, PodReleaseConfirmationRequest{
							GrantID: h.controllerSession(), Issue: issue, PodUID: "pod-a", Reason: reason,
							ConfirmedBy: "a person", Source: "dispatch://ACME-1115/ask/7",
						}, nil)
					}
					refused(t, response, tc.status, tc.code)
					if warnings := response.Header().Values(PodReleaseWarningHeader); len(warnings) != 0 {
						t.Errorf("the refused request has warning headers %q, want none", warnings)
					}
					if lines := h.serverLog.lines("would refuse a confirmation", "code="+podPauseStopped); len(lines) != 0 {
						t.Errorf("the refused request logged warning-success: %q", lines)
					}
					records, err := h.store.WorkspaceReleaseRecords(context.Background(), testProject, issue)
					if err != nil || len(records.Confirmations) != 0 {
						t.Fatalf("the records after refusal = %+v, %v; want no confirmation", records, err)
					}
				})
			}
		})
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
