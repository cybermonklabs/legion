//go:build e2e

package daemon

import (
	"context"
	"encoding/json"
	"net/http"
	"os"
	"strings"
	"testing"
	"time"

	"github.com/sjawhar/legion/daemon/internal/api"
	"github.com/sjawhar/legion/daemon/internal/claim"
	"github.com/sjawhar/legion/daemon/internal/config"
	"github.com/sjawhar/legion/daemon/internal/notify"
	"github.com/sjawhar/legion/daemon/internal/record"
	"github.com/sjawhar/legion/daemon/internal/testwait"
)

const boardQuietMarkerKind = "board-quiet-marker"

//nolint:paralleltest // it gives the process back the operator's own environment, as t.Setenv does (fixtureenv.Live, which startRig calls first).
func TestAPauseAndAResumeReachNoControllerLive(t *testing.T) {
	opts := rigOptions{script: "scripts/e2e/controller-inbound-rig.sh", model: rigModelStandin}
	// Task E (INFRA-9487 plan v71 line 104): the delivery gate is on for the listener. This rig runs no Dispatch.
	if os.Getenv("CONTROLLER_INBOUND_DELIVERY_GATE") != "off" {
		opts.listenerEnv = append(opts.listenerEnv, "DISPATCH_CONTROLLER_DELIVERY_GATE=on")
		t.Log("production-intended settings: DISPATCH_CONTROLLER_DELIVERY_GATE=on for the listener; this rig runs no Dispatch")
	}
	r := startRig(t, opts)
	firstMessagePauseRuntime(t, r)
	r.cfg.ControllerLaunch = config.ControllerLaunchDaemon
	r.boot()
	controller := claim.ControllerToken(r.project)
	session := r.registered("controller-registration", controller)
	marker := "board-quiet-" + randomSuffix(t)
	r.boardQuietBarrier(controller, session, marker+"-before-pause")
	r.boardQuietModelBarrier(controller, session, marker+"-before-pause")

	if state := r.d.state(); state.Paused != nil {
		t.Fatalf("before pause: project already paused: %+v", *state.Paused)
	}
	reason := marker + "-pause-reason"
	var began api.ProjectPauseResponse
	r.boardQuietAction("pause", api.OperatorPauseRequest{Reason: reason}, &began)
	opened := r.d.state().Paused
	if opened == nil || opened.ID == 0 || opened.ID != began.Pause.ID || opened.Reason != reason || opened.By.Kind != "operator" {
		t.Fatalf("pause: state = %+v, want the operator's open pause %d for %q", opened, began.Pause.ID, reason)
	}
	t.Logf("project %s: state shows open operator pause %d", r.cfg.Project, opened.ID)
	// An operator pause holds new launches and asks no running role to stop: pause.Service.Pause
	// passes no StopRow, and outbox.pauseStop cancels a queued stop because "project pause holds new
	// work while running roles continue". So the controller keeps its session and its claim.
	var stops int
	if err := r.st.Pool().QueryRow(t.Context(), `select count(*) from project_pause_stops where pause_id = $1`,
		opened.ID).Scan(&stops); err != nil {
		t.Fatalf("read the pause's stops: %v", err)
	}
	if stops != 0 || len(opened.WaitsOn) != 0 {
		t.Fatalf("pause %d: %d stops recorded, state waits on %+v; want the running controller left running", opened.ID, stops, opened.WaitsOn)
	}
	if held, ok := r.heldClaim(controller); !ok || held.Session != session || held.ProcessGone {
		t.Fatalf("pause %d: controller claim %+v, want session %s still running", opened.ID, held, session)
	}
	r.boardQuietBarrier(controller, session, marker+"-during-pause")
	t.Logf("project %s: operator pause %d left controller session %s running", r.cfg.Project, opened.ID, session)

	var resumed api.ProjectResumeResponse
	r.boardQuietAction("resume", nil, &resumed)
	state := r.d.state()
	ended := state.LastPause
	if state.Paused != nil || ended == nil || ended.ID != opened.ID || ended.ID != resumed.Pause.ID ||
		ended.EndedBy == nil || ended.EndedBy.Kind != "operator" || ended.EndedAt == nil || ended.EndedAt.Before(opened.Since) {
		t.Fatalf("resume: open pause = %+v, last pause = %+v, want operator to end pause %d", state.Paused, ended, opened.ID)
	}
	t.Logf("project %s: state shows operator ended pause %d", r.cfg.Project, ended.ID)
	if got := r.registered("controller-registration-after-resume", controller); got != session {
		t.Fatalf("resume: controller registered session %s, want its kept session %s", got, session)
	}
	r.boardQuietDrain(retiredProjectPausedNotice)
	r.boardQuietDrain(retiredProjectResumedNotice)
	r.boardQuietBarrier(controller, session, marker+"-after-resume")
	r.boardQuietModelBarrier(controller, session, marker+"-after-resume")

	r.boardQuietAssert(controller, session, retiredProjectPausedNotice)
	r.boardQuietAssert(controller, session, retiredProjectResumedNotice)
	r.boardQuietModelNotices(session, retiredProjectPausedNotice)
	r.boardQuietModelNotices(session, retiredProjectResumedNotice)
	t.Logf("completed both audience checks for controller session %s", session)
}

// The daemon no longer sends these notices (#18622 removed their kinds from record), so the
// rig names the retired kinds itself to watch that neither reaches the controller.
const (
	retiredProjectPausedNotice  record.NoticeKind = "project-paused"
	retiredProjectResumedNotice record.NoticeKind = "project-resumed"
)

func (r *rig) boardQuietTranscript(token claim.Token, session string) string {
	r.t.Helper()
	held, ok := r.heldClaim(token)
	if !ok || held.Session != session || held.SessionFile == "" {
		r.t.Fatalf("%s: claim %+v, want session %s with its transcript", token, held, session)
	}
	return held.SessionFile
}

func (r *rig) boardQuietBarrier(token claim.Token, session, marker string) {
	r.t.Helper()
	if registered := r.d.state().ControllerLocator; registered == nil || registered.SessionID != session {
		r.t.Fatalf("barrier %s: daemon registered controller %+v, want session %s", marker, registered, session)
	}
	daemonToken, err := os.ReadFile(r.cfg.EnvoyTokenFile)
	if err != nil {
		r.t.Fatalf("barrier %s: read the daemon's Envoy token %s: %v", marker, r.cfg.EnvoyTokenFile, err)
	}
	ctx, cancel := context.WithTimeout(r.t.Context(), time.Minute)
	defer cancel()
	if _, err := notify.New(r.front.url, strings.TrimSpace(string(daemonToken))).Publish(ctx, notify.RoleTopicPrefix+string(token), marker,
		map[string]string{"kind": boardQuietMarkerKind, "claim": string(token), "reason": marker}, marker); err != nil {
		r.t.Fatalf("barrier %s: publish to %s: %v", marker, token, err)
	}
	transcript := r.boardQuietTranscript(token, session)
	var cards []string
	if !testwait.Holds(paneReady, time.Second, func() bool {
		cards = rigCards(transcript, marker)
		return len(cards) > 0
	}) {
		r.t.Fatalf("barrier %s: no Envoy card in the transcript of %s's session %s within %s", marker, token, session, paneReady)
	}
	stored := 0
	for _, notice := range r.noticesFor(session, boardQuietMarkerKind) {
		if notice.reason == marker {
			stored++
		}
	}
	if len(cards) != 1 || stored != 1 {
		r.t.Fatalf("barrier %s: %d transcript cards and %d listener copies for session %s, want one of each", marker, len(cards), stored, session)
	}
	r.t.Logf("barrier %s: controller session %s holds the marker once in its transcript and once in the listener's stream", marker, session)
}

func (r *rig) boardQuietAction(action string, body, response any) {
	r.t.Helper()
	status, raw := r.d.request(http.MethodPost, "/legion/v1/operator/project/"+action, body, true)
	if status != http.StatusOK {
		r.t.Fatalf("operator %s: HTTP %d: %s", action, status, raw)
	}
	if err := json.Unmarshal(raw, response); err != nil {
		r.t.Fatalf("decode operator %s response: %v", action, err)
	}
}

func (r *rig) boardQuietDrain(kind record.NoticeKind) {
	r.t.Helper()
	r.await("the outbox to settle "+string(kind)+" on "+r.cfg.Project, paneReady, func() bool {
		var pending bool
		ctx, cancel := context.WithTimeout(r.t.Context(), 5*time.Second)
		defer cancel()
		if err := r.st.Pool().QueryRow(ctx, `select exists (select 1 from outbox where issue = $1
			and kind in ('notice', 'controller_notice') and payload->>'kind' = $2)`, r.cfg.Project, string(kind)).Scan(&pending); err != nil {
			r.t.Fatalf("read pending %s on %s: %v", kind, r.cfg.Project, err)
		}
		return !pending
	})
}

func (r *rig) boardQuietAssert(token claim.Token, session string, kind record.NoticeKind) {
	r.t.Helper()
	transcript := r.boardQuietTranscript(token, session)
	received := r.noticesFor(session, string(kind))
	var cards []string
	testwait.Holds(paneReady, time.Second, func() bool {
		cards = rigCards(transcript, string(kind))
		return len(cards) >= len(received)
	})
	for _, notice := range received {
		r.t.Errorf("controller received %s: session=%s event=%s seq=%d", kind, session, rigEventID(notice.data), notice.seq)
	}
	if len(cards) != 0 {
		r.t.Errorf("controller transcript holds %d %s cards: session=%s", len(cards), kind, session)
	}
}

func (r *rig) boardQuietModelBarrier(token claim.Token, session, marker string) {
	r.t.Helper()
	r.await("the controller model to receive "+marker, paneReady, func() bool {
		return r.standin.turnsHolding(marker) > 0
	})
	(&controllerInboundRig{rig: r}).awaitInboundIdle(token)
	r.t.Logf("controller lifecycle barrier %s reached the model in %s", marker, session)
}

func (r *rig) boardQuietModelNotices(session string, kind record.NoticeKind) {
	r.t.Helper()
	for _, notice := range r.noticesFor(session, string(kind)) {
		id := rigEventID(notice.data)
		if id == "" || notice.seq == 0 {
			r.t.Fatalf("%s inbox receipt lacks an event identity: id=%q seq=%d", kind, id, notice.seq)
		}
		r.await("the controller model to receive notice "+id, paneReady, func() bool {
			return r.standin.turnsHolding(`id: `+id+`\n`) > 0
		})
		r.t.Logf("restored lifecycle notice %s event=%s seq=%d reached the model in %s", kind, id, notice.seq, session)
	}
	seen := r.standin.turnsHolding(`    kind: ` + string(kind) + `\n`)
	r.t.Logf("controller lifecycle model %s saw %d requests with kind %s", session, seen, kind)
	if seen != 0 {
		r.t.Errorf("controller model was given an automatic %s notice", kind)
	}
}
