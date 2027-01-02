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
	"github.com/sjawhar/envoy/listenerwire"
)

func daemonNotice(t *testing.T, topic, key, message, payload string, fields map[string]any) string {
	t.Helper()
	return messageJSON(t, map[string]any{"topic": topic, "message": message, "payload": payload, "dedupe_key": key, "handoff": false}, fields)
}

type outboxAnswer struct {
	status    int
	raw       string
	EventID   string `json:"event_id"`
	Holder    string `json:"holder"`
	Kept      bool   `json:"kept"`
	Duplicate bool   `json:"duplicate"`
}

func publishOutbox(t *testing.T, d *listenerDeps, body string) outboxAnswer {
	t.Helper()
	recorder, _ := publishThrough(d, body)
	answer := outboxAnswer{status: recorder.Code, raw: recorder.Body.String()}
	if err := json.Unmarshal(recorder.Body.Bytes(), &answer); err != nil {
		t.Fatalf("decode the answer %s: %v", answer.raw, err)
	}
	return answer
}

func (a outboxAnswer) require(t *testing.T, what string, status int, duplicate bool) {
	t.Helper()
	if a.status != status || a.Duplicate != duplicate {
		t.Fatalf("%s: status %d duplicate %t, want %d with duplicate %t; body %s", what, a.status, a.Duplicate, status, duplicate, a.raw)
	}
}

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

func TestADaemonRoleNoticePublishedAgainLeavesTheHolderOneCopy(t *testing.T) {
	t.Parallel()
	harness, _ := heldSessionHarness(t, setupPublishTestClient(t))
	role := "outbox-notice-" + id.New()
	holder := "ses_outbox_holder_" + id.New()
	claimRoleFor(t, harness.registry, harness.sessions, holder, role, nil)
	body := daemonNotice(t, contracts.RoleTopicPrefix+role, "legion-outbox:12:1767225600000000", "phase-finished on LEGION-1", outboxLaunched, nil)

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

func TestADistinctRoleMessageUnderATakenOutboxKeyReachesTheHolder(t *testing.T) {
	t.Parallel()
	type publish struct{ key, message, payload string }
	const key = "legion-outbox:3:1767225600000000"
	daemonLaunched := publish{key, "launched on LEGION-1", outboxLaunched}
	daemonReleased := publish{key, "released on LEGION-1", outboxReleased}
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

func TestADaemonNoticeWakeNamesTheRetryAndAcceptsItOnce(t *testing.T) {
	t.Parallel()
	rig := newPassRig(t)
	rig.broker.Says("daemon", daemonAnswer("INFRA", "ada@example.com", rig.caller.JKT()))
	item := passEnvelope(passRole, "agent", passDaemonSession, "legion-outbox:12:1767225600000000", "the phase finished")
	fields := map[string]any{"keep": false, "handoff": false}
	want := listenerwire.DaemonNoticeEventID(passDaemonSession, item.Topic, item.DedupeKey)
	refusal := rig.route(t, "daemon", item, fields).require(t, "the daemon's notice with no holder", http.StatusNotFound)
	if want == "" || refusal.refusal.EventID != want {
		t.Fatalf("the refused notice names %q, want %q", refusal.refusal.EventID, want)
	}
	reportMsg, err := rig.wakes.NextMsgWithContext(testwait.Context(t))
	if err != nil {
		t.Fatalf("the refused notice reports no wake: %v", err)
	}
	if report := wakeReportIn(t, reportMsg); report.Role != passRole || report.Kept || !slices.Equal(report.Messages, []string{want}) {
		t.Fatalf("the refused notice reports %+v, want one ID %q on the unkept wake of %s", report, want, passRole)
	}
	if kept := rig.keptCopies(t, passRole); len(kept) != 0 {
		t.Fatalf("the listener kept %+v, want no copy of the refused attempt", kept)
	}
	rig.claimed(t, passHolder, passRole, "INFRA")
	item.DedupeKey += ":r1"
	first := rig.route(t, "daemon", item, fields).require(t, "the retry", http.StatusOK)
	again := rig.route(t, "daemon", item, fields).require(t, "an independent repeat", http.StatusOK)
	forwards := rig.forwards(t, passHolder)
	if first.taken.Duplicate || !again.taken.Duplicate || first.taken.EventID != want || again.taken.EventID != want ||
		len(forwards) != 1 || forwards[0].EventID != want || forwards[0].SourceEventID == "" {
		t.Fatalf("accepted %s then %s with forwards %+v, want one stored event %q and one duplicate answer", first.body, again.body, forwards, want)
	}
}

func TestAnExactDaemonNoticeReplayKeepsTheAlreadyStoredEventID(t *testing.T) {
	t.Parallel()
	rig := newPassRig(t)
	rig.broker.Says("daemon", daemonAnswer("INFRA", "ada@example.com", rig.caller.JKT()))
	rig.claimed(t, passHolder, passRole, "INFRA")
	item := passEnvelope(passRole, "agent", passDaemonSession, "legion-outbox:34:1767225600000000:r1", "the phase finished")
	legacy := rig.send(t, passOf(t, passDaemon("INFRA"), item)).require(t, "store a copy with its own ID", http.StatusOK)
	want := legacy.taken.EventID
	if want != item.EventID || want == listenerwire.DaemonNoticeEventID(passDaemonSession, item.Topic, item.DedupeKey) {
		t.Fatalf("the premise stored event %q, want the original ID %q distinct from the new listener's ID", want, item.EventID)
	}
	replay := rig.route(t, "daemon", item, map[string]any{"keep": false, "handoff": false}).
		require(t, "repeat the send through the daemon route", http.StatusOK)
	forwards := rig.forwards(t, passHolder)
	if !replay.taken.Duplicate || replay.taken.EventID != want || len(forwards) != 1 || forwards[0].EventID != want {
		t.Fatalf("the repeated publish answered %s with forwards %+v, want the one stored ID %q", replay.body, forwards, want)
	}
}
