//go:build e2e

package daemon

import (
	"encoding/json"
	"os"
	"strings"
	"testing"
	"time"

	"github.com/sjawhar/legion/daemon/internal/claim"
	"github.com/sjawhar/legion/daemon/internal/config"
	"github.com/sjawhar/legion/daemon/internal/record"
)

// oldWaitingNoticeKind is the kind of the sealed previous-build capture. Some compositions no longer
// declare it (main #18622 retired it), so the driver names it by its wire value.
const oldWaitingNoticeKind record.NoticeKind = "project-paused"

// oldWaitingListenerEnv is Task E's production-intended setting for c-silence (INFRA-9487 plan v71 line 104):
// the controller delivery gate on for the listener. This driver starts no scratch Dispatch. The rig's
// provisionFeedReceipts creates ENVOY_CONTROLLER_FEED_RECEIPTS. CONTROLLER_INBOUND_DELIVERY_GATE=off is a diagnostic only.
func oldWaitingListenerEnv(t *testing.T) []string {
	t.Helper()
	if os.Getenv("CONTROLLER_INBOUND_DELIVERY_GATE") == "off" {
		t.Log("production-intended settings: DISPATCH_CONTROLLER_DELIVERY_GATE=off (diagnostic) for the listener; no scratch Dispatch in this driver")
		return nil
	}
	t.Log("production-intended settings: DISPATCH_CONTROLLER_DELIVERY_GATE=on for the listener; no scratch Dispatch in this driver")
	return []string{"DISPATCH_CONTROLLER_DELIVERY_GATE=on"}
}

//nolint:paralleltest // startRig owns the process environment.
func TestTheSuccessorReceivesNoNoticeThatWaitedOnThePreviousDaemonLive(t *testing.T) {
	var old struct {
		Issue     string          `json:"issue"`
		ID        int64           `json:"id"`
		Payload   json.RawMessage `json:"payload"`
		Created   time.Time       `json:"created_at"`
		Next      time.Time       `json:"next_at"`
		Attempts  int             `json:"attempts"`
		LastError string          `json:"last_error"`
		Previous  string          `json:"previous_registration"`
		Pause     string          `json:"pause_marker"`
	}
	input, err := os.ReadFile(os.Getenv("CONTROLLER_OLD_WAITING_NOTICE"))
	if err != nil {
		t.Fatal(err)
	}
	if err := json.Unmarshal(input, &old); err != nil {
		t.Fatal(err)
	}
	if old.Issue != "OLDNOTICE" || old.ID == 0 || old.Created.IsZero() || old.Next.IsZero() || old.Pause == "" || old.Previous == "" ||
		!strings.Contains(old.LastError, "waits for controller session "+old.Previous) {
		t.Fatalf("incomplete old waiting notice: %+v", old)
	}
	var payload struct {
		Kind  record.NoticeKind `json:"kind"`
		Pause *struct {
			Reason string `json:"reason"`
		} `json:"pause"`
	}
	if err := json.Unmarshal(old.Payload, &payload); err != nil || payload.Kind != oldWaitingNoticeKind || payload.Pause == nil || payload.Pause.Reason != old.Pause {
		t.Fatalf("the saved notice does not match the old pause: %+v (%v)", payload, err)
	}
	r := &controllerInboundRig{rig: startRig(t, rigOptions{script: controllerInboundScript, model: rigModelStandin, project: old.Issue,
		listenerEnv: oldWaitingListenerEnv(t)})}
	firstMessagePauseRuntime(t, r.rig)
	controller := claim.ControllerToken(r.project)
	if holder, state, err := r.roleHolder(controller); err != nil || holder != "" || state != "" {
		t.Fatalf("the role is claimed before loading the waiting row: %q %q %v", holder, state, err)
	}
	var inserted int64
	if err := r.st.Pool().QueryRow(t.Context(), `insert into outbox(issue,kind,payload,created_at,next_at,attempts,last_error)
		values ($1,'controller_notice',$2,$3,$4,$5,$6) returning id`, old.Issue, old.Payload, old.Created, old.Next, old.Attempts, old.LastError).
		Scan(&inserted); err != nil || inserted < 1 {
		t.Fatalf("load the exact waiting payload from old row %d: new id %d error %v", old.ID, inserted, err)
	}
	t.Logf("loaded previous waiting notice %d as row %d while role %s was unclaimed", old.ID, inserted, controller)
	r.cfg.ControllerLaunch = config.ControllerLaunchDaemon
	r.boot()
	session := r.registered("successor-registration", controller)
	if session == old.Previous {
		t.Fatalf("the prior registration %s was reused", old.Previous)
	}
	r.await("the successor's role to become live", paneReady, func() bool {
		holder, state, err := r.roleHolder(controller)
		return err == nil && holder == session && state == "live"
	})
	r.boardQuietDrain(oldWaitingNoticeKind)
	t.Logf("the outbox settled loaded row %d (%s) with successor %s holding %s live", inserted, oldWaitingNoticeKind, session, controller)
	barrier := "successor-waiting-notice-" + randomSuffix(t)
	r.boardQuietBarrier(controller, session, barrier)
	r.awaitInboundIdle(controller)
	if r.standin.turnsHolding(barrier) == 0 {
		t.Fatal("the successor's positive barrier did not reach the model")
	}
	t.Logf("the successor's addressed barrier %s reached its model in %s", barrier, session)
	r.boardQuietAssert(controller, session, oldWaitingNoticeKind)
	for _, notice := range r.noticesFor(session, string(oldWaitingNoticeKind)) {
		id := rigEventID(notice.data)
		if id == "" || r.standin.turnsHolding(`id: `+id+`\n`) == 0 {
			t.Fatalf("previous waiting notice %s at inbox sequence %d did not reach the successor model", id, notice.seq)
		}
		t.Logf("previous waiting notice %s at inbox sequence %d reached the successor model", id, notice.seq)
	}
	t.Logf("completed waiting notice audience check for old row %d, loaded row %d, successor %s", old.ID, inserted, session)
}
