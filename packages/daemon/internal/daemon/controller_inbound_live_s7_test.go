//go:build e2e

package daemon

import (
	"context"
	"encoding/json"
	"net/http"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/sjawhar/legion/daemon/internal/api"
	"github.com/sjawhar/legion/daemon/internal/claim"
	"github.com/sjawhar/legion/daemon/internal/notify"
	"github.com/sjawhar/legion/daemon/internal/phase"
	"github.com/sjawhar/legion/daemon/internal/testbuild"
)

func init() {
	controllerInboundScenarios["s7"] = controllerInboundS7
}

func controllerInboundS7(t *testing.T) {
	r := prepareControllerInboundRig(t, controllerInboundScript, "INBOUNDS", phase.Accepting, testbuild.EnvoyBinary(t, "./cmd/listener"))
	firstMessagePauseRuntime(t, r.rig)
	r.bootControllerInbound()

	controller := r.observe(r.controller)
	marker := "s7-" + randomSuffix(t)
	r.s7Barrier(controller, marker+"-before-pause")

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

	r.s7AssertControllerQuiet(controller, paused, r.cfg.Project)
	r.s7AssertControllerQuiet(controller, unpaused, r.cfg.Project)
	t.Logf("s7: completed both audience checks for controller session %s", controller.session)
	if !t.Failed() {
		t.Logf("controller session %s: no project-paused or project-resumed delivery", controller.session)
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

func s7NoticeEvent(t *testing.T, notice rigNotice) string {
	t.Helper()
	id := rigEventID(notice.data)
	if id == "" {
		t.Fatalf("%s delivery at stream sequence %d has no event ID", notice.kind, notice.seq)
	}
	return id
}
