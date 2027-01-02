//go:build e2e

package daemon

import (
	"context"
	"encoding/json"
	"fmt"
	"os"
	"strings"
	"testing"
	"time"

	"github.com/sjawhar/legion/daemon/internal/notify"
)

// keptLaneNoticeKind is the kind of the sealed previous-build capture, named by its wire value: main #18622
// retired the record constant.
const keptLaneNoticeKind = "project-paused"

// TestAnOldControllerNoticeKeptForTheRoleEndsBeforeTheNewHolderLive is Task E's kept-lane arm of c-silence
// (INFRA-9487 verification v27: "an old notice from the previous build is shown waiting for the role, and then a new
// controller claims it"; negative control: "the old waiting notice let through to the new holder fails the test").
// The previous build's daemon notice is published with the daemon's own Envoy identity to the controller role while
// no session holds it, so the listener keeps it in the role's kept lane; then the daemon boots and its controller
// claims the role. The new holder must get the old notice in neither its inbox, its transcript nor its model.
//
//nolint:paralleltest // startControllerInboundRigWithSetup owns the process environment.
func TestAnOldControllerNoticeKeptForTheRoleEndsBeforeTheNewHolderLive(t *testing.T) {
	var old struct {
		Issue   string                     `json:"issue"`
		ID      int64                      `json:"id"`
		Payload map[string]json.RawMessage `json:"payload"`
		Created time.Time                  `json:"created_at"`
	}
	input, err := os.ReadFile(os.Getenv("CONTROLLER_OLD_WAITING_NOTICE"))
	if err != nil {
		t.Fatal(err)
	}
	if err := json.Unmarshal(input, &old); err != nil {
		t.Fatal(err)
	}
	if old.Issue != "OLDNOTICE" || old.ID <= 0 || old.Created.IsZero() || string(old.Payload["kind"]) != `"`+keptLaneNoticeKind+`"` {
		t.Fatalf("incomplete previous-build notice: %s %d %s %s", old.Issue, old.ID, old.Created, old.Payload["kind"])
	}
	// The previous build's outbox marked its controller copies with origin, class and its outbox key
	// (the shape packages/envoy/cmd/listener/role_takeover.go retiredControllerNotice recognises).
	key := fmt.Sprintf("legion-outbox:%d:%d", old.ID, old.Created.UnixMicro())
	old.Payload["origin"] = json.RawMessage(`"daemon"`)
	old.Payload["class"] = json.RawMessage(`"wake"`)
	encodedKey, err := json.Marshal(key)
	if err != nil {
		t.Fatal(err)
	}
	old.Payload["key"] = encodedKey
	summary := keptLaneNoticeKind + " on " + old.Issue
	r := startControllerInboundRigWithSetup(t, controllerInboundScript, old.Issue, nil, func(r *controllerInboundRig) {
		if holder, state, err := r.roleHolder(r.controller); err != nil || holder != "" || state != "" {
			t.Fatalf("the role is claimed before the old notice is kept: %q %q %v", holder, state, err)
		}
		daemonToken, err := os.ReadFile(r.cfg.EnvoyTokenFile)
		if err != nil || strings.TrimSpace(string(daemonToken)) == "" {
			t.Fatalf("read the daemon's Envoy token %q: %v", r.cfg.EnvoyTokenFile, err)
		}
		ctx, cancel := context.WithTimeout(t.Context(), time.Minute)
		defer cancel()
		topic := notify.RoleTopicPrefix + string(r.controller)
		kept, err := notify.New(r.front.url, strings.TrimSpace(string(daemonToken))).PublishKept(ctx, topic, summary, old.Payload, key)
		if err != nil || !kept.Kept {
			t.Fatalf("keep the previous build's %s for unclaimed role %s: %+v %v", summary, r.controller, kept, err)
		}
		t.Logf("kept-lane: the previous daemon's %s notice for %s was kept for unclaimed role %s with key %s",
			keptLaneNoticeKind, old.Issue, r.controller, key)
	})
	controller := r.controller
	session := r.controllerSession()
	t.Logf("kept-lane: new holder %s claimed %s after the old notice was kept", session, controller)
	barrier := "kept-lane-barrier-" + randomSuffix(t)
	r.boardQuietBarrier(controller, session, barrier)
	r.awaitInboundIdle(controller)
	if r.standin.turnsHolding(barrier) == 0 {
		t.Fatal("the new holder's positive barrier did not reach the model")
	}
	t.Logf("kept-lane: the new holder's addressed barrier %s reached its model in %s", barrier, session)
	received := r.noticesFor(session, keptLaneNoticeKind)
	cards := rigCards(r.boardQuietTranscript(controller, session), keptLaneNoticeKind)
	model := 0
	for _, notice := range received {
		id := rigEventID(notice.data)
		if id != "" && r.standin.turnsHolding(`id: `+id+`\n`) > 0 {
			model++
			t.Logf("kept-lane: old notice %s at inbox sequence %d reached the new holder's model", id, notice.seq)
		}
	}
	t.Logf("kept-lane: old notice at new holder %s: inbox=%d cards=%d model=%d", session, len(received), len(cards), model)
	r.boardQuietAssert(controller, session, keptLaneNoticeKind)
	if model != 0 {
		t.Errorf("the old kept notice reached the new holder's model %d times", model)
	}
	t.Logf("completed kept-lane audience check for old row %d, new holder %s", old.ID, session)
}
