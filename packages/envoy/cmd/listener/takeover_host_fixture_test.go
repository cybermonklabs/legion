package main

import (
	"bytes"
	"encoding/json"
	"os"
	"testing"
	"time"

	"github.com/sjawhar/envoy/internal/bus"
	"github.com/sjawhar/envoy/internal/contracts"
	"github.com/sjawhar/envoy/internal/store"
	"github.com/sjawhar/envoy/internal/testnats"
	"github.com/sjawhar/envoy/internal/testwait"
)

const takeoverHostFixturePath = "../../../contracts/fixtures/takeover-host-frames.json"

// The two callers publish under the key main gave Dispatch's takeover copy and under the key the
// copy gets now; the host must still write Dispatch's copy after either.
type takeoverHostFrames struct {
	Subject        string `json:"subject"`
	CallerMainForm string `json:"caller_main_form"`
	CallerNewForm  string `json:"caller_new_form"`
	Takeover       string `json:"takeover"`
}

// TestCallerKeyLaterCopiesKeepTheirScope takes Dispatch's frame under this key and sequence, so the
// callers it sends through the publish route must reach the holder as the golden's caller frames.
const (
	takeoverHostFrameKey = "publish.22222222222222222222222222222222"
	takeoverHostSeq      = uint64(31)
)

func takeoverHostCallers(t *testing.T) (mainForm, newForm contracts.Envelope) {
	t.Helper()
	data, err := os.ReadFile(takeoverHostFixturePath)
	if err != nil {
		t.Fatalf("read the host fixture: %v", err)
	}
	var frames takeoverHostFrames
	if err := json.Unmarshal(data, &frames); err != nil {
		t.Fatalf("decode the host fixture: %v", err)
	}
	if err := json.Unmarshal([]byte(frames.CallerMainForm), &mainForm); err != nil {
		t.Fatalf("decode the host fixture's main-form caller: %v", err)
	}
	if err := json.Unmarshal([]byte(frames.CallerNewForm), &newForm); err != nil {
		t.Fatalf("decode the host fixture's new-form caller: %v", err)
	}
	return mainForm, newForm
}

func requireForwardedAsHostCaller(t *testing.T, client *bus.Client, holder, eventID string, want contracts.Envelope) {
	t.Helper()
	for _, stored := range storedEnvelopes(t, client, contracts.LegacyAgentSubject(holder)) {
		if stored.item.EventID != eventID {
			continue
		}
		if stored.item.Source != want.Source || stored.item.DedupeKey != want.DedupeKey {
			t.Errorf("the route forwarded %s with source %q and key %q, want the host fixture's %q and %q",
				eventID, stored.item.Source, stored.item.DedupeKey, want.Source, want.DedupeKey)
		}
		return
	}
	t.Fatalf("%s's subject holds no forward of %s", holder, eventID)
}

func TestTheTakeoverHostFixtureIsTheListenersOwn(t *testing.T) {
	t.Parallel()
	const (
		role   = "host-proof"
		holder = "ses_delivery"
		seq    = takeoverHostSeq
	)
	at := time.Date(2026, time.September, 12, 0, 0, 0, 0, time.UTC)
	now := func() time.Time { return at }
	_, uri := testnats.Start(t)
	client := setupPublishTestClientOn(t, uri)
	// A private server and fixed claim clock keep holder_epoch in the golden, rather than
	// hiding a change to the envelope the host actually receives.
	harness := newListenerDeliveryHarnessAt(t, client, now, []store.OpenOption{store.WithEpochClock(now)})
	cfg := harness.config
	cfg.now = now
	frame := contracts.Envelope{
		EventID:        "takeover-dispatch-event",
		Source:         "dispatch",
		SourceEventID:  "31",
		Topic:          contracts.RoleTopicPrefix + role,
		DedupeKey:      takeoverHostFrameKey,
		IssuedAt:       at.UnixMilli(),
		PayloadSummary: "Dispatch takeover message",
		Payload:        `{"event":{"id":31,"issue_key":"CORE-1","artifact_id":null,"project":"","seq":31,"type":"message.created","actor":{"kind":"user","id":"alice"},"notify":true,"created_at":"2026-09-12T00:00:00Z","payload":{"id":"11111111-1111-4111-8111-111111111111","issue_key":"CORE-1","author":{"kind":"user","id":"alice"},"body":"Dispatch takeover message","target":"session:ses_delivery","in_reply_to":null,"created_at":"2026-09-12T00:00:00Z","deliveries":[]}}}`,
		TraceID:        "takeover-dispatch-trace",
	}
	callerMain := contracts.Envelope{
		EventID:        "takeover-caller-event",
		Source:         "agent",
		SourceSession:  "ses_caller",
		SourceEventID:  "takeover-caller-source",
		Topic:          frame.Topic,
		DedupeKey:      spelledTakeoverKey("publish.", frame.DedupeKey, seq),
		IssuedAt:       at.UnixMilli(),
		PayloadSummary: "Caller message before Dispatch's takeover",
		Payload:        "Caller message before Dispatch's takeover",
		TraceID:        "takeover-caller-trace",
	}
	callerNew := callerMain
	callerNew.EventID = "takeover-caller-new-event"
	callerNew.SourceEventID = "takeover-caller-new-source"
	callerNew.DedupeKey = takenFrameDedupeKey(frame.DedupeKey, frame.Source, seq)
	callerNew.PayloadSummary = "Caller message under the takeover copy's key"
	callerNew.Payload = callerNew.PayloadSummary
	callerNew.TraceID = "takeover-caller-new-trace"
	// The kept-since header supplies kept_at during the drain; using it avoids rewriting
	// a wall-clock field in the captured envelope.
	keep := bus.Keep{Since: at}
	for _, caller := range []contracts.Envelope{callerMain, callerNew} {
		if _, err := keepRoleMessage(cfg, role, caller, keep); err != nil {
			t.Fatalf("keep the caller's message %s: %v", caller.EventID, err)
		}
	}
	ack, err := keepTakenRoleFrame(testwait.Context(t), cfg, role, frame, seq, keep)
	if err != nil || ack.Duplicate {
		t.Fatalf("keep Dispatch's takeover copy: %+v, %v; want a newly stored copy", ack, err)
	}
	claimRoleFor(t, harness.registry, harness.sessions, holder, role, []string{"aside", "btw", "steer"})
	if err := drainKeptRole(testwait.Context(t), cfg, role, now); err != nil {
		t.Fatalf("drain the role to the host: %v", err)
	}

	computed := takeoverHostFrames{Subject: contracts.LegacyAgentSubject(holder)}
	callerKeyCount(t, client, computed.Subject, 3)
	keys := map[string]string{}
	for _, stored := range callerKeyStored(t, client, computed.Subject) {
		var item contracts.Envelope
		if err := json.Unmarshal(stored.Data, &item); err != nil {
			t.Fatalf("decode the holder's stored envelope: %v", err)
		}
		keys[item.EventID] = item.DedupeKey
		switch {
		case item.EventID == callerMain.EventID && item.Source == "agent":
			computed.CallerMainForm = string(stored.Data)
		case item.EventID == callerNew.EventID && item.Source == "agent":
			computed.CallerNewForm = string(stored.Data)
		case item.EventID == frame.EventID && item.Source == "dispatch":
			computed.Takeover = string(stored.Data)
		default:
			t.Fatalf("the holder received unexpected event %s from %s", item.EventID, item.Source)
		}
	}
	if computed.CallerMainForm == "" || computed.CallerNewForm == "" || computed.Takeover == "" {
		t.Fatal("the holder must receive all three distinct events from their original sources")
	}
	if got := keys[frame.EventID]; got != keys[callerNew.EventID] || got == keys[callerMain.EventID] {
		t.Fatalf("Dispatch's forwarded key %q must equal the new-form caller's %q and differ from the main-form caller's %q, or the host proof loses its collision",
			got, keys[callerNew.EventID], keys[callerMain.EventID])
	}
	out, err := json.MarshalIndent(computed, "", "  ")
	if err != nil {
		t.Fatalf("encode the host fixture: %v", err)
	}
	out = append(out, '\n')
	if *update {
		if err := os.WriteFile(takeoverHostFixturePath, out, 0o644); err != nil {
			t.Fatalf("write %s: %v", takeoverHostFixturePath, err)
		}
		t.Logf("wrote %s: both callers and Dispatch's takeover stored by the listener", takeoverHostFixturePath)
		return
	}
	recorded, err := os.ReadFile(takeoverHostFixturePath)
	if err != nil {
		t.Fatalf("read the host fixture: %v", err)
	}
	if !bytes.Equal(recorded, out) {
		t.Fatalf("%s does not hold this listener's stored envelopes (%d bytes recorded, %d built); rerun with -update",
			takeoverHostFixturePath, len(recorded), len(out))
	}
}
