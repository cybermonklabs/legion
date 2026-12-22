//go:build e2e

package daemon

import (
	"context"
	"encoding/json"
	"net/http"
	"os"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/sjawhar/legion/daemon/internal/api"
	"github.com/sjawhar/legion/daemon/internal/claim"
	"github.com/sjawhar/legion/daemon/internal/notify"
	"github.com/sjawhar/legion/daemon/internal/phase"
	"github.com/sjawhar/legion/daemon/internal/record"
	"github.com/sjawhar/legion/daemon/internal/supervise"
)

func init() {
	controllerInboundScenarios["s7"] = controllerInboundS7
}

func controllerInboundS7(t *testing.T) {
	// One death during a turn spends the death budget, not the launch budget. An
	// architect at its own acceptance is restarted by the real failure handler.
	r := prepareControllerInboundRig(t, controllerInboundScript, "INBOUNDS", nil, phase.Accepting)
	firstMessagePauseRuntime(t, r.rig)
	r.cfg.LaunchFailureLimit = 1
	r.bootControllerInbound()

	controller, architect := r.observe(r.controller), r.observe(r.architect)
	marker := "s7-" + randomSuffix(t)
	r.s7Barrier(controller, marker+"-before-death")
	r.s7SettleArchitectBoot(architect)
	old, replacement := r.s7KillArchitect(architect, marker+"-architect-turn")
	t.Logf("root %s: architect session %s resumed in shim %d after shim %d exited", r.rootIssue, architect.session, replacement.pid, old.pid)
	const died = "worker-died"
	r.s7DrainNotices(r.rootIssue, died)
	r.s7Barrier(controller, marker+"-after-death")
	r.s7AssertArchitectFailure(architect)

	if state := r.d.state(); state.Paused != nil {
		t.Fatalf("before pause: project already paused: %+v", *state.Paused)
	}
	reason := marker + "-pause-reason"
	var began api.ProjectPauseResponse
	r.s7ProjectAction("pause", api.OperatorPauseRequest{Reason: reason}, &began)
	opened := r.d.state().Paused
	if opened == nil || opened.ID == 0 || opened.ID != began.Pause.ID || opened.Reason != reason || opened.By.Kind != "operator" {
		t.Fatalf("pause: state = %+v, want the operator's open pause %d for %q", opened, began.Pause.ID, reason)
	}
	t.Logf("project %s: state shows open operator pause %d", r.cfg.Project, opened.ID)
	const paused = "project-paused"
	r.s7DrainNotices(r.cfg.Project, paused)
	r.s7Barrier(controller, marker+"-while-paused")

	var resumed api.ProjectResumeResponse
	r.s7ProjectAction("resume", nil, &resumed)
	state := r.d.state()
	ended := state.LastPause
	if state.Paused != nil || ended == nil || ended.ID != opened.ID || ended.ID != resumed.Pause.ID ||
		ended.EndedBy == nil || ended.EndedBy.Kind != "operator" || ended.EndedAt == nil || ended.EndedAt.Before(opened.Since) {
		t.Fatalf("resume: open pause = %+v, last pause = %+v, want operator to end pause %d", state.Paused, ended, opened.ID)
	}
	t.Logf("project %s: state shows operator ended pause %d", r.cfg.Project, ended.ID)
	const unpaused = "project-resumed"
	r.s7DrainNotices(r.cfg.Project, unpaused)
	r.s7Barrier(controller, marker+"-after-resume")

	// All three actions and the positive barriers must have succeeded before any
	// receipt can count as a failing control.
	r.s7AssertControllerQuiet(controller, died, r.rootIssue)
	r.s7AssertControllerQuiet(controller, paused, r.cfg.Project)
	r.s7AssertControllerQuiet(controller, unpaused, r.cfg.Project)
	t.Logf("s7: completed all three audience checks for controller session %s", controller.session)
	if !t.Failed() {
		t.Logf("controller session %s: no worker-died, project-paused or project-resumed delivery", controller.session)
	}
}

func (r *controllerInboundRig) s7AssertControllerQuiet(observer controllerInboundObserver, kind, issue string) {
	r.t.Helper()
	var observed []string
	for _, notice := range r.noticesFor(observer.session, kind) {
		event := s7NoticeEvent(r.t, notice)
		input := observer.await(r.t, func(input controllerInboundInput) bool {
			return input.EventID == event && input.Card && input.StartedTurn
		})
		observed = append(observed, event)
		r.t.Errorf("s7: controller received %s: session=%s event=%s input=%q", kind, observer.session, event, input.Text)
	}
	for _, input := range observer.snapshot(r.t) {
		if input.Card && strings.Contains(input.Text, kind+" on "+issue) && !slices.Contains(observed, input.EventID) {
			r.t.Errorf("s7: controller transcript contains %s without a matching listener receipt: event=%s input=%q", kind, input.EventID, input.Text)
		}
	}
}

func (r *controllerInboundRig) s7Barrier(observer controllerInboundObserver, marker string) {
	r.t.Helper()
	if session := r.controllerSession(); session != observer.session {
		r.t.Fatalf("barrier %s: controller session changed from %s to %s", marker, observer.session, session)
	}
	if registered := r.d.state().ControllerLocator; registered == nil || registered.SessionID != observer.session {
		r.t.Fatalf("barrier %s: daemon registered controller %+v, want session %s", marker, registered, observer.session)
	}
	r.awaitInboundIdle(r.controller)
	r.s7Publish(r.controller, marker)
	observer.await(r.t, func(input controllerInboundInput) bool {
		return input.Card && input.StartedTurn && strings.Contains(input.Text, marker)
	})
}

func (r *controllerInboundRig) s7Publish(token claim.Token, marker string) {
	r.t.Helper()
	if err := rigPublishKept(r.t.Context(), r.front.url, r.listenerToken, notify.RoleTopicPrefix+string(token), marker,
		map[string]string{"text": marker}, marker, ""); err != nil {
		r.t.Fatalf("publish %s to %s: %v", marker, token, err)
	}
}

func (r *controllerInboundRig) s7SettleArchitectBoot(observer controllerInboundObserver) {
	r.t.Helper()
	// A registered, idle architect can still be waiting for its boot notices.
	// Wait for both actual cards before treating an empty outbox as settled.
	for _, kind := range []string{"catch-up", "owner-step"} {
		var notices []rigNotice
		r.await("the listener to store the architect's boot "+kind, paneReady, func() bool {
			notices = r.noticesFor(observer.session, kind)
			return len(notices) > 0
		})
		event := s7NoticeEvent(r.t, notices[0])
		observer.await(r.t, func(input controllerInboundInput) bool {
			return input.EventID == event && input.Card
		})
		r.s7DrainNotices(r.rootIssue, kind)
	}
	r.awaitInboundIdle(r.architect)
	r.t.Logf("s7: architect session %s received catch-up and owner-step; boot notice rows settled", observer.session)
}

func (r *controllerInboundRig) s7KillArchitect(observer controllerInboundObserver, marker string) (*localPane, *localPane) {
	r.t.Helper()
	old := r.rt.current(r.architect)
	if old == nil || !old.running() {
		r.t.Fatal("kill architect: no running launch")
	}
	pid := rigChildRunning(old.pid, r.omp)
	if pid == 0 {
		r.t.Fatalf("kill architect: shim %d has no live Oh My Pi child", old.pid)
	}
	entered := r.standin.holdTurnWithPrompt(marker)
	r.t.Cleanup(r.standin.releaseTurn)
	r.s7Publish(r.architect, marker)
	card := observer.await(r.t, func(input controllerInboundInput) bool {
		return input.Card && strings.Contains(input.Text, marker)
	})
	r.await("the architect's real turn to be in flight", paneReady, func() bool {
		select {
		case <-entered:
			held, found := r.heldClaim(r.architect)
			return found && held.Session == observer.session && held.State == string(supervise.StateWorking)
		default:
			inputs, err := observer.read()
			if err == nil && slices.ContainsFunc(inputs, func(input controllerInboundInput) bool {
				return input.Card && input.EventID == card.EventID && input.StartedTurn
			}) {
				r.t.Fatalf("architect session %s answered marker event %s without the model request entering the hold (%d requests containing %q)",
					observer.session, card.EventID, r.standin.turnsHolding(marker), marker)
			}
			return false
		}
	})
	r.t.Logf("s7: held the marked architect model request: session=%s event=%s", observer.session, card.EventID)
	proc, err := os.FindProcess(pid)
	if err != nil {
		r.t.Fatalf("find Oh My Pi process %d: %v", pid, err)
	}
	defer proc.Release()
	if r.rt.current(r.architect) != old || rigChildRunning(old.pid, r.omp) != pid {
		r.t.Fatalf("kill architect: process %d is no longer the architect's Oh My Pi child", pid)
	}
	if err := proc.Kill(); err != nil {
		r.t.Fatalf("kill architect's Oh My Pi process %d: %v", pid, err)
	}
	r.t.Logf("sent SIGKILL to architect session %s's Oh My Pi PID %d only", observer.session, pid)
	if !waitGone(old, localStopGrace) {
		r.t.Fatalf("kill architect: shim %d did not exit after its Oh My Pi child died", old.pid)
	}
	r.standin.releaseTurn()

	var replacement *localPane
	r.await("supervision to launch a replacement architect", paneReady, func() bool {
		replacement = r.rt.current(r.architect)
		return replacement != nil && replacement != old && replacement.running() && rigChildRunning(replacement.pid, r.omp) != 0
	})
	if session := r.inboundRoleSession(r.architect); session != observer.session {
		r.t.Fatalf("recovered architect session = %s, want %s", session, observer.session)
	}
	if resumed := r.observe(r.architect); resumed.file != observer.file {
		r.t.Fatalf("recovered architect transcript = %s, want %s", resumed.file, observer.file)
	}
	return old, replacement
}

func (r *controllerInboundRig) s7ProjectAction(action string, body, response any) {
	r.t.Helper()
	status, raw := r.d.request(http.MethodPost, "/legion/v1/operator/project/"+action, body, true)
	if status != http.StatusOK {
		r.t.Fatalf("operator %s: HTTP %d: %s", action, status, raw)
	}
	if err := json.Unmarshal(raw, response); err != nil {
		r.t.Fatalf("decode operator %s response: %v", action, err)
	}
}

func (r *controllerInboundRig) s7DrainNotices(issue, kind string) {
	r.t.Helper()
	// A later role message alone cannot fence a pending daemon outbox row. Wait
	// for the rows to settle before sending that barrier, then read the recipients.
	r.await("outbox to settle "+kind+" on "+issue, paneReady, func() bool {
		var pending bool
		ctx, cancel := context.WithTimeout(r.t.Context(), 5*time.Second)
		defer cancel()
		if err := r.st.Pool().QueryRow(ctx, `select exists (select 1 from outbox where issue = $1
			and kind in ('notice', 'controller_notice') and payload->>'kind' = $2)`, issue, kind).Scan(&pending); err != nil {
			r.t.Fatalf("read pending %s on %s: %v", kind, issue, err)
		}
		return !pending
	})
}

func (r *controllerInboundRig) s7AssertArchitectFailure(observer controllerInboundObserver) {
	r.t.Helper()
	notices := r.noticesFor(observer.session, "worker-died")
	if len(notices) != 1 {
		r.t.Fatalf("architect session %s got %d worker-died deliveries, want exactly one", observer.session, len(notices))
	}
	var envelope struct {
		PayloadSummary string `json:"payload_summary"`
		Payload        string `json:"payload"`
	}
	var notice record.Notice
	if err := json.Unmarshal(notices[0].data, &envelope); err != nil {
		r.t.Fatal(err)
	}
	if err := json.Unmarshal([]byte(envelope.Payload), &notice); err != nil {
		r.t.Fatal(err)
	}
	if envelope.PayloadSummary != "worker-died on "+r.rootIssue || notice.Role != claim.RoleArchitect || notice.Phase != phase.Accepting {
		r.t.Fatalf("architect failure: summary = %q, payload = %s; want the accepting architect of %s", envelope.PayloadSummary, envelope.Payload, r.rootIssue)
	}
	failure := notice.Failure
	if failure == nil || failure.Cause != "died" || failure.Detail != "deaths with work outstanding ran out" ||
		!strings.HasPrefix(failure.Death, "gone") || failure.StartFailure != "" ||
		failure.Deaths != (record.FailureBudget{Count: 1, Limit: 1}) || failure.LaunchFailures != (record.FailureBudget{Limit: 1}) ||
		failure.PromptFailures != (record.FailureBudget{Limit: 3}) || failure.PromptRetires != (record.FailureBudget{Limit: 2}) {
		r.t.Fatalf("architect failure fields = %s; want one charged death with a runtime account and no other charges", envelope.Payload)
	}
	event := s7NoticeEvent(r.t, notices[0])
	observer.await(r.t, func(input controllerInboundInput) bool {
		return input.EventID == event && input.Card && input.StartedTurn
	})
	copies := 0
	for _, input := range observer.snapshot(r.t) {
		if input.EventID == event {
			copies++
		}
	}
	if copies != 1 {
		r.t.Fatalf("architect session %s recorded %d inputs for %s, want one", observer.session, copies, event)
	}
	r.t.Logf("architect session %s: one answered failure %s: %s", observer.session, event, envelope.Payload)
}

func s7NoticeEvent(t *testing.T, notice rigNotice) string {
	t.Helper()
	id := rigEventID(notice.data)
	if id == "" {
		t.Fatalf("%s delivery at stream sequence %d has no event ID", notice.kind, notice.seq)
	}
	return id
}
