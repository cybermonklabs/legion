// How the listener names a stored copy of a Legion daemon outbox publish, by its outbox key
// (legion-outbox:<row id>) and a hash of its content (bus.MsgIDKey): in the stream's message id,
// with the subject, and in its own records of a forward. A republish of one row, which carries the
// same bytes, is stored once; a distinct message under the same key is stored as its own.

package main

import (
	"encoding/json"
	"net/http"
	"slices"
	"testing"

	"github.com/sjawhar/envoy/internal/bus"
	"github.com/sjawhar/envoy/internal/contracts"
	"github.com/sjawhar/envoy/internal/id"
	"github.com/sjawhar/envoy/internal/logging"
	"github.com/sjawhar/envoy/internal/session"
	"github.com/sjawhar/envoy/internal/testwait"
)

// daemonNotice is the body the Legion daemon's outbox publishes a row with (notify.HTTPPublisher):
// a topic, a summary, a JSON payload in a string, the row's outbox key, and no hand-off, with keep
// left to the listener's default, true, which PublishKept sends. fields override or add to those, a
// nil value removing one.
func daemonNotice(t *testing.T, topic, key, message, payload string, fields map[string]any) string {
	t.Helper()
	return messageJSON(t, map[string]any{"topic": topic, "message": message, "payload": payload, "dedupe_key": key, "handoff": false}, fields)
}

// outboxAnswer is what these rows read of a publish's answer.
type outboxAnswer struct {
	status    int
	raw       string
	EventID   string `json:"event_id"`
	Holder    string `json:"holder"`
	Kept      bool   `json:"kept"`
	Duplicate bool   `json:"duplicate"`
}

// publishOutbox sends body to the publish route of d and reads its answer.
func publishOutbox(t *testing.T, d *listenerDeps, body string) outboxAnswer {
	t.Helper()
	recorder, _ := publishThrough(d, body)
	answer := outboxAnswer{status: recorder.Code, raw: recorder.Body.String()}
	if err := json.Unmarshal(recorder.Body.Bytes(), &answer); err != nil {
		t.Fatalf("decode the answer %s: %v", answer.raw, err)
	}
	return answer
}

// require fails unless the answer is status with duplicate.
func (a outboxAnswer) require(t *testing.T, what string, status int, duplicate bool) {
	t.Helper()
	if a.status != status || a.Duplicate != duplicate {
		t.Fatalf("%s: status %d duplicate %t, want %d with duplicate %t; body %s", what, a.status, a.Duplicate, status, duplicate, a.raw)
	}
}

// storedPayloads is the payload of every message the stream holds on subject, in store order.
func storedPayloads(t *testing.T, client *bus.Client, subject string) []string {
	t.Helper()
	stored, err := readStored(testwait.Context(t), client, subject)
	if err != nil {
		t.Fatalf("read what the stream holds on %s: %v", subject, err)
	}
	payloads := make([]string, 0, len(stored))
	for _, message := range stored {
		var item contracts.Envelope
		if err := json.Unmarshal(message.Data, &item); err != nil {
			t.Fatalf("decode a message the stream holds on %s: %v", subject, err)
		}
		payloads = append(payloads, item.Payload)
	}
	return payloads
}

const (
	outboxLaunched = `{"kind":"launched","issue":"LEGION-1","role":"implementer"}`
	outboxReleased = `{"kind":"released","issue":"LEGION-1","role":"implementer"}`
)

// The daemon publishes a row again when it stopped between the listener storing the row's message
// and its own delete of the row, with the same bytes under the same outbox key. The stream stores
// the worker lane's message once, and the republish is answered 200 with duplicate, as the route
// answers every repeat of a topic publish the stream recognises (publishHeld).
func TestADaemonOutboxRowPublishedAgainIsStoredOnce(t *testing.T) {
	t.Parallel()
	rig := newSenderLimitRig(t)
	topic := contracts.LegionWorkerSubject("outbox" + id.New())
	body := daemonNotice(t, topic, "legion-outbox:41", "implementer launched on LEGION-1", outboxLaunched, nil)

	first := publishOutbox(t, rig.deps, body)
	first.require(t, "the row's publish", http.StatusOK, false)
	again := publishOutbox(t, rig.deps, body)
	again.require(t, "the row's publish again", http.StatusOK, true)

	if got := storedPayloads(t, rig.harness.client, topic); !slices.Equal(got, []string{outboxLaunched}) {
		t.Fatalf("the stream holds %q on %s, want the row's one message", got, topic)
	}
}

// A message under an outbox key another message already took is its own message: a new daemon
// store numbers its rows from 1 again, and a caller of the route may choose such a key. Each row
// publishes the first message and then one that shares its key but not its content, and the
// stream holds both, neither answered a duplicate.
func TestADistinctMessageUnderATakenOutboxKeyIsStoredAsItsOwn(t *testing.T) {
	t.Parallel()
	rig := newSenderLimitRig(t)
	const summary = "implementer launched on LEGION-1"
	for _, row := range []struct {
		name             string
		message, payload string
	}{
		{"case: another payload", "implementer released on LEGION-1", outboxReleased},
		{"case: another summary over the same payload", "implementer launched on LEGION-1 again", outboxLaunched},
	} {
		t.Run(row.name, func(t *testing.T) {
			topic := contracts.LegionWorkerSubject("outbox" + id.New())
			publishOutbox(t, rig.deps, daemonNotice(t, topic, "legion-outbox:7", summary, outboxLaunched, nil)).
				require(t, "the first message", http.StatusOK, false)
			publishOutbox(t, rig.deps, daemonNotice(t, topic, "legion-outbox:7", row.message, row.payload, nil)).
				require(t, "the message sharing its key", http.StatusOK, false)
			if got := storedPayloads(t, rig.harness.client, topic); !slices.Equal(got, []string{outboxLaunched, row.payload}) {
				t.Fatalf("the stream holds %q on %s, want both messages", got, topic)
			}
		})
	}
}

// A role notice the daemon publishes again to a live holder leaves one stored copy on the holder's
// agent subject, whichever listener takes the republish: a second listener holds no record of the
// first one's forward, so the stream's verdict on the forward's message id is what answers it.
func TestADaemonRoleNoticePublishedAgainLeavesTheHolderOneCopy(t *testing.T) {
	t.Parallel()
	harness, _ := heldSessionHarness(t, setupPublishTestClient(t))
	role := "outbox-notice-" + id.New()
	holder := "ses_outbox_holder_" + id.New()
	claimRoleFor(t, harness.registry, harness.sessions, holder, role, nil)
	body := daemonNotice(t, contracts.RoleTopicPrefix+role, "legion-outbox:12", "phase-finished on LEGION-1", outboxLaunched, nil)

	publishOutbox(t, harness.publishDeps(t), body).require(t, "the notice", http.StatusOK, false)
	again := publishOutbox(t, harness.publishDeps(t), body)
	again.require(t, "the notice again on another listener", http.StatusOK, true)
	if again.Holder != holder {
		t.Fatalf("the notice again named holder %q, want %s; body %s", again.Holder, holder, again.raw)
	}
	subject := contracts.LegacyAgentSubject(holder)
	if got := storedPayloads(t, harness.client, subject); !slices.Equal(got, []string{outboxLaunched}) {
		t.Fatalf("the stream holds %q on %s, want the notice's one forward", got, subject)
	}
}

// A role message under an outbox key a forward to the same holder already took is forwarded as
// its own message, on the listener that forwarded the first and on another one alike: neither the
// route's record of that forward nor the stream's message id takes it for a repeat. So is the
// daemon's notice after a caller's message under a key spelled as that notice's own content key
// (bus.MsgIDKey of it), which must name no copy the daemon's notice is then taken for.
func TestADistinctRoleMessageUnderATakenOutboxKeyReachesTheHolder(t *testing.T) {
	t.Parallel()
	type publish struct{ key, message, payload string }
	daemonLaunched := publish{"legion-outbox:3", "launched on LEGION-1", outboxLaunched}
	daemonReleased := publish{"legion-outbox:3", "released on LEGION-1", outboxReleased}
	crafted := publish{bus.MsgIDKey(contracts.Envelope{DedupeKey: daemonLaunched.key, PayloadSummary: daemonLaunched.message,
		Payload: daemonLaunched.payload}).String(), "released on LEGION-1", outboxReleased}
	for _, row := range []struct {
		name          string
		another       bool
		first, second publish
	}{
		{"case: on the listener that forwarded the first", false, daemonLaunched, daemonReleased},
		{"case: on another listener", true, daemonLaunched, daemonReleased},
		{"case: a caller's key spelled as the notice's content key, on the same listener", false, crafted, daemonLaunched},
		{"case: a caller's key spelled as the notice's content key, on another listener", true, crafted, daemonLaunched},
	} {
		t.Run(row.name, func(t *testing.T) {
			t.Parallel()
			harness, _ := heldSessionHarness(t, setupPublishTestClient(t))
			role := "outbox-taken-" + id.New()
			holder := "ses_outbox_taken_" + id.New()
			claimRoleFor(t, harness.registry, harness.sessions, holder, role, nil)
			first := harness.publishDeps(t)
			second := first
			if row.another {
				second = harness.publishDeps(t)
			}
			topic := contracts.RoleTopicPrefix + role
			publishOutbox(t, first, daemonNotice(t, topic, row.first.key, row.first.message, row.first.payload, nil)).
				require(t, "the first message", http.StatusOK, false)
			publishOutbox(t, second, daemonNotice(t, topic, row.second.key, row.second.message, row.second.payload, nil)).
				require(t, "the message sharing its key", http.StatusOK, false)
			subject := contracts.LegacyAgentSubject(holder)
			if got := storedPayloads(t, harness.client, subject); !slices.Equal(got, []string{row.first.payload, row.second.payload}) {
				t.Fatalf("the stream holds %q on %s, want a forward of each message", got, subject)
			}
		})
	}
}

// A role message under an outbox key, kept for a role nobody holds, is kept once however often it
// is published with the same bytes, and a distinct message under the same key is kept beside it.
// The role's next holder is handed each of the two once.
func TestADistinctMessageUnderATakenOutboxKeyIsKeptAndHandedOn(t *testing.T) {
	t.Parallel()
	d, client := keptRoleDeps(t)
	role := "outbox-kept-" + id.New()
	topic := contracts.RoleTopicPrefix + role
	sender := map[string]any{"source_session": "ses_outbox_kept_sender"}
	launched := daemonNotice(t, topic, "legion-outbox:5", "launched on LEGION-1", outboxLaunched, sender)

	first := publishOutbox(t, d, launched)
	if first.status != http.StatusAccepted || !first.Kept || first.Duplicate {
		t.Fatalf("the first message to an unheld role answered %d %s, want 202 kept", first.status, first.raw)
	}
	again := publishOutbox(t, d, launched)
	if again.status != http.StatusAccepted || !again.Kept || again.EventID != first.EventID {
		t.Fatalf("the first message again answered %d %s, want 202 naming the copy kept for event %s", again.status, again.raw, first.EventID)
	}
	other := publishOutbox(t, d, daemonNotice(t, topic, "legion-outbox:5", "released on LEGION-1", outboxReleased, sender))
	if other.status != http.StatusAccepted || !other.Kept || other.Duplicate || other.EventID == first.EventID {
		t.Fatalf("the message sharing the key answered %d %s, want 202 kept as a copy of its own", other.status, other.raw)
	}
	subject := bus.KeptRoleSubject(role)
	if got := storedPayloads(t, client, subject); !slices.Equal(got, []string{outboxLaunched, outboxReleased}) {
		t.Fatalf("the stream holds %q on %s, want one copy of each message", got, subject)
	}

	holder := "ses_outbox_kept_holder_" + id.New()
	if err := d.sessions.Put(holder, session.SessionEntry{MachineID: "test-machine", SelfSubscribed: true}); err != nil {
		t.Fatalf("register %s: %v", holder, err)
	}
	grantRoleClaim(t, roleSetHandler(d, "test-machine", logging.New("test")), holder, role, "", false)
	awaitKeptHandoversIdle(t, d.delivery, role)
	handed := contracts.LegacyAgentSubject(holder)
	if got := storedPayloads(t, client, handed); !slices.Equal(got, []string{outboxLaunched, outboxReleased}) {
		t.Fatalf("the stream holds %q on %s after the claim, want a forward of each kept message", got, handed)
	}
}

// A role notice kept while nobody held the role, and published again once a holder is live, leaves
// that holder one stored copy: the claim's handover of the kept copy and the route's forward of the
// republish name it by one message id.
func TestAKeptDaemonNoticePublishedAgainToItsNewHolderLeavesOneCopy(t *testing.T) {
	t.Parallel()
	d, client := keptRoleDeps(t)
	role := "outbox-handed-" + id.New()
	holder := "ses_outbox_handed_" + id.New()
	body := daemonNotice(t, contracts.RoleTopicPrefix+role, "legion-outbox:9", "launched on LEGION-1", outboxLaunched,
		map[string]any{"source_session": "ses_outbox_handed_sender"})

	kept := publishOutbox(t, d, body)
	if kept.status != http.StatusAccepted || !kept.Kept {
		t.Fatalf("the notice to an unheld role answered %d %s, want 202 kept", kept.status, kept.raw)
	}
	waitForKeptRoleMessage(t, client, role, kept.EventID)
	if err := d.sessions.Put(holder, session.SessionEntry{MachineID: "test-machine", SelfSubscribed: true}); err != nil {
		t.Fatalf("register %s: %v", holder, err)
	}
	grantRoleClaim(t, roleSetHandler(d, "test-machine", logging.New("test")), holder, role, "", false)
	awaitKeptHandoversIdle(t, d.delivery, role)
	subject := contracts.LegacyAgentSubject(holder)
	if got := storedPayloads(t, client, subject); !slices.Equal(got, []string{outboxLaunched}) {
		t.Fatalf("the stream holds %q on %s after the claim, want the kept copy's one forward", got, subject)
	}

	again := publishOutbox(t, d, body)
	again.require(t, "the notice again to the live holder", http.StatusOK, true)
	if got := storedPayloads(t, client, subject); !slices.Equal(got, []string{outboxLaunched}) {
		t.Fatalf("the stream holds %q on %s after the republish, want the one forward", got, subject)
	}
}
