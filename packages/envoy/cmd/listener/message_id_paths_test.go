package main

import (
	"encoding/json"
	"net/http"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/sjawhar/envoy/internal/bus"
	"github.com/sjawhar/envoy/internal/contracts"
	"github.com/sjawhar/envoy/internal/testnats"
	"github.com/sjawhar/envoy/internal/testwait"
	"github.com/sjawhar/envoy/listenerwire"
)

func keyedProofEnvironment(t *testing.T) func(string) (string, bool) {
	t.Helper()
	path := filepath.Join(t.TempDir(), "public-keyed-path-key")
	if err := os.WriteFile(path, []byte(strings.Repeat("19", 32)), 0600); err != nil {
		t.Fatal(err)
	}
	return func(name string) (string, bool) {
		if name == bus.MessageIDKeyFileEnvVar {
			return path, true
		}
		return "", false
	}
}

func requireOpaqueProofID(t *testing.T, stored bus.StoredMessage) {
	t.Helper()
	const prefix = "envoy.storage.v1."
	digest, ok := strings.CutPrefix(stored.MsgID, prefix)
	if !ok || len(digest) != 64 || strings.Trim(digest, "0123456789abcdef") != "" {
		t.Fatalf("stored sequence %d has noncanonical opaque ID %q", stored.Sequence, stored.MsgID)
	}
}

func TestAKeyedAfterMarkKeepReachesItsHolderWithoutChangingTheProtocolKey(t *testing.T) {
	t.Parallel()
	rig := newCrashRig(t, crashConnect(bus.WithEnvironment(keyedProofEnvironment(t))))
	const holder, successor, role, text = "ses_keyed_after_holder", "ses_keyed_after_successor", "keyed-after-path", "one caller key kept again after its first copy ended"
	const instance = "keyed-after-holder-process"
	standIn := rig.relayed(holder, answerDone)
	next := rig.relayed(successor, answerDone)
	body := keyedRoleMessage(t, role, crashSender, text)
	firstResponse := rig.send(rig.mux, http.MethodPost, "/v1/messages/publish", body)
	var first listenerwire.PublishResponse
	if err := json.Unmarshal(firstResponse.Body.Bytes(), &first); err != nil || firstResponse.Code != http.StatusAccepted || !first.Kept {
		t.Fatalf("first keep: %d %s, %v", firstResponse.Code, firstResponse.Body.String(), err)
	}
	before, err := rig.harness.client.LastStoredMessage(rig.ctx, bus.KeptRoleSubject(role))
	if err != nil {
		t.Fatal(err)
	}
	requireOpaqueProofID(t, before)
	grantRoleClaim(t, rig.mux, holder, role, instance, false)
	delivered := heardOnce(t, standIn, holder, text, first.EventID)
	awaitAcked(t, rig.consumers, holder, delivered.seq)
	rig.idle(rig.cfg(), role)
	releaseRoleThrough(t, rig.mux, rig.harness.registry, holder, role, instance)
	secondResponse := rig.send(rig.mux, http.MethodPost, "/v1/messages/publish", body)
	var second listenerwire.PublishResponse
	if err := json.Unmarshal(secondResponse.Body.Bytes(), &second); err != nil || secondResponse.Code != http.StatusAccepted || !second.Kept || second.EventID == first.EventID {
		t.Fatalf("keep after the ended copy: %d %s, %v", secondResponse.Code, secondResponse.Body.String(), err)
	}
	after, err := rig.harness.client.LastStoredMessage(rig.ctx, bus.KeptRoleSubject(role))
	if err != nil {
		t.Fatal(err)
	}
	requireOpaqueProofID(t, after)
	if after.Sequence <= before.Sequence || after.MsgID == before.MsgID || after.Keep.Copy == nil || after.Keep.Copy.After != before.Sequence {
		t.Fatalf("after-mark keep lost its separate identity or lineage: before %+v, after %+v", before, after)
	}
	var original, kept contracts.Envelope
	if err := json.Unmarshal(before.Data, &original); err != nil {
		t.Fatal(err)
	}
	if err := json.Unmarshal(after.Data, &kept); err != nil {
		t.Fatal(err)
	}
	if kept.DedupeKey != original.DedupeKey || kept.SourceEventID == "" || kept.PayloadSummary != text {
		t.Fatalf("storage lineage changed the caller's protocol envelope: %+v", kept)
	}
	rig.claim(rig.mux, successor, role)
	forward := heardOnce(t, next, successor+" after the new keep", text, second.EventID)
	if forward.item.DedupeKey != delivered.item.DedupeKey {
		t.Fatalf("after-mark delivery changed the host's protocol key: %q to %q", delivered.item.DedupeKey, forward.item.DedupeKey)
	}
	awaitAcked(t, rig.consumers, successor, forward.seq)
	rig.idle(rig.cfg(), role)
	cursor, err := rig.harness.client.ReadKeptRoleCursor(rig.ctx, role)
	if err != nil || cursor.Cursor.Kept < after.Sequence || cursor.Cursor.Claiming != 0 {
		t.Fatalf("after-mark delivery did not settle its real cursor: %+v, %v", cursor, err)
	}
}

func TestAKeyedPastWithdrawnRetryDeliversTheOriginalEventOnce(t *testing.T) {
	t.Parallel()
	listenerURL, sessionsURL := lateForwardHub(t, lateForwardMachine)
	rig := newCrashRigAs(t, listenerURL, sessionsURL, crashConnect(bus.WithEnvironment(keyedProofEnvironment(t))))
	const a, b, role, text = "ses_keyed_past_a", "ses_keyed_past_b", "keyed-past-path", "a keyed retry past its withdrawn original frame"
	withdrawn := withdrawLateForwardTo(t, rig, a, b, role, text)
	awaitAcked(t, rig.consumers, b, withdrawn.heard.seq)
	back := comeBack(t, rig, a, role, text, withdrawn.seq, true)
	before := copiesOf(rig.stored(contracts.LegacyAgentSubject(a)), withdrawn.eventID)
	answer := requireAnswered(t, "the keyed retry", rig.send(rig.mux, http.MethodPost, "/v1/messages/publish", withdrawn.body), a)
	if answer.EventID != withdrawn.eventID {
		t.Fatalf("retry changed event identity: %q, want %q", answer.EventID, withdrawn.eventID)
	}
	frame := heardOnce(t, back, a+" past the withdrawn frame", text, withdrawn.eventID)
	if frame.seq == withdrawn.seq {
		t.Fatal("the retry reused the withdrawn frame instead of the past-withdrawn publication")
	}
	past, err := readStoredAt(rig.ctx, rig.harness.client, contracts.LegacyAgentSubject(a), frame.seq)
	if err != nil {
		t.Fatal(err)
	}
	requireOpaqueProofID(t, past)
	original, err := readStoredAt(rig.ctx, rig.harness.client, contracts.LegacyAgentSubject(a), withdrawn.seq)
	if err != nil {
		t.Fatal(err)
	}
	requireOpaqueProofID(t, original)
	var old contracts.Envelope
	if err := json.Unmarshal(original.Data, &old); err != nil {
		t.Fatal(err)
	}
	if past.MsgID == original.MsgID || frame.item.DedupeKey != old.DedupeKey || frame.item.EventID != old.EventID {
		t.Fatalf("past-withdrawn storage changed protocol identity or reused its physical ID: original %+v, delivered %+v", old, frame.item)
	}
	awaitAcked(t, rig.consumers, a, frame.seq)
	for range 2 {
		again := requireAnswered(t, "the repeated keyed retry", rig.send(rig.mux, http.MethodPost, "/v1/messages/publish", withdrawn.body), a)
		if again.EventID != withdrawn.eventID {
			t.Fatalf("repeat returned another event: %+v", again)
		}
	}
	rig.idle(rig.cfg(), role)
	if got := copiesOf(rig.stored(contracts.LegacyAgentSubject(a)), withdrawn.eventID); got != before+1 {
		t.Fatalf("past-withdrawn retries stored %d event copies, want %d", got, before+1)
	}
	heardNothingMore(t, back, a+" after repeated keyed retries", text)
	heardNothingMore(t, withdrawn.toB, b+" after returning the role", text)
}

func keyedProofPass(t *testing.T, d *listenerDeps, item contracts.Envelope) listenerwire.PublishResponse {
	t.Helper()
	rig := &crashRig{t: t, clock: &stateClock{}}
	routes := rig.handOvers(d, nil)
	response := rig.send(routes, http.MethodPost, "/v1/messages/publish", string(encodedPass(t, passOf(t, passDispatch(), item))))
	var answer listenerwire.PublishResponse
	if err := json.Unmarshal(response.Body.Bytes(), &answer); err != nil || response.Code < 200 || response.Code >= 300 {
		t.Fatalf("actual Dispatch role hand-over: %d %s, %v", response.Code, response.Body.String(), err)
	}
	return answer
}

func TestTheActualOutboxAndKeyedListenerShareKeepAndForwardSequences(t *testing.T) {
	t.Parallel()
	uri := testnats.URL(t)
	reader := setupPublishTestClientOn(t, uri, bus.WithEnvironment(func(string) (string, bool) { return "", false }))
	writer := keyedReaderWriter(t, uri)
	dispatch := keyedReaderWriter(t, uri)
	harness := newListenerDeliveryHarnessOn(t, reader)
	listenerHarness := newListenerDeliveryHarnessOn(t, writer)
	enableRoleFixtureAtomicPublishing(t, reader)
	listenerHarness.config.controllerDeliveryGate = true
	d := listenerHarness.publishDeps(t)
	const keptRole, forwardRole, holder = "keyed-pair-kept", "keyed-pair-forward", "ses_keyed_pair_holder"
	claimRoleFor(t, harness.registry, harness.sessions, holder, forwardRole, nil)
	keptRoleAdmission(t, reader, holder)
	recorded := dispatchKeptCopiesOf(t, 2).Copies
	// The record holds no issue time, which the outbox stamps and the hand-over requires.
	for i := range recorded {
		recorded[i].IssuedAt = time.Now().UnixMilli()
	}
	keepAsTheOutbox(t, dispatch, keptRole, recorded[0])
	subject := contracts.LegacyAgentSubject(holder)
	if _, err := dispatch.PublishStoredAck(testwait.Context(t), subject, recorded[1], bus.ForwardMsgID(recorded[1].DedupeKey, subject)); err != nil {
		t.Fatalf("forward %s to %s as the outbox does: %v", recorded[1].EventID, holder, err)
	}
	kept, err := reader.LastStoredMessage(t.Context(), bus.KeptRoleSubject(keptRole))
	if err != nil {
		t.Fatal(err)
	}
	forward, err := reader.LastStoredMessage(t.Context(), subject)
	if err != nil {
		t.Fatal(err)
	}
	for _, held := range []bus.StoredMessage{kept, forward} {
		requireOpaqueProofID(t, held)
	}
	var keptItem, forwarded contracts.Envelope
	if err := json.Unmarshal(kept.Data, &keptItem); err != nil {
		t.Fatal(err)
	}
	if err := json.Unmarshal(forward.Data, &forwarded); err != nil {
		t.Fatal(err)
	}
	original := forwarded
	original.DedupeKey = strings.TrimPrefix(original.DedupeKey, contracts.RoleForwardDedupePrefix)
	original.HolderEpoch = nil
	for range 2 {
		if answer := keyedProofPass(t, d, keptItem); answer.EventID != keptItem.EventID || !answer.Kept {
			t.Fatalf("listener did not recognize the actual outbox keep: %+v", answer)
		}
		if answer := keyedProofPass(t, d, original); answer.EventID != original.EventID || answer.Holder != holder {
			t.Fatalf("listener did not recognize the actual outbox forward: %+v", answer)
		}
	}
	writer.Close()
	restarted := keyedReaderWriter(t, uri)
	restartedHarness := newListenerDeliveryHarnessOn(t, restarted)
	restartedHarness.config.controllerDeliveryGate = true
	restartedDeps := restartedHarness.publishDeps(t)
	keyedProofPass(t, restartedDeps, keptItem)
	keyedProofPass(t, restartedDeps, original)
	keptAfter, err := reader.LastStoredMessage(t.Context(), kept.Subject)
	if err != nil || keptAfter.Sequence != kept.Sequence {
		t.Fatalf("listener retry/restart split the outbox keep: %+v, %v", keptAfter, err)
	}
	forwardAfter, err := reader.LastStoredMessage(t.Context(), forward.Subject)
	if err != nil || forwardAfter.Sequence != forward.Sequence {
		t.Fatalf("listener retry/restart split the outbox forward: %+v, %v", forwardAfter, err)
	}
	callerKeyCount(t, reader, kept.Subject, 1)
	callerKeyCount(t, reader, forward.Subject, 1)
}

func TestARealKeylessListenerExpiryMakesTheKeyedOutboxKeepTheEventAgain(t *testing.T) {
	t.Parallel()
	uri := testnats.URL(t)
	reader := setupPublishTestClientOn(t, uri, bus.WithEnvironment(func(string) (string, bool) { return "", false }))
	harness := newListenerDeliveryHarnessOn(t, reader)
	writer := keyedReaderWriter(t, uri)
	const role = "keyed-listener-expiry"
	item := dispatchKeptCopiesOf(t, 1).Copies[0]
	keepAsTheOutbox(t, writer, role, item)
	first, err := reader.LastStoredMessage(t.Context(), bus.KeptRoleSubject(role))
	if err != nil {
		t.Fatal(err)
	}
	requireOpaqueProofID(t, first)
	cfg := harness.config
	cfg.now = func() time.Time {
		return first.Time.Add(bus.KeptCopyWindow(first, listenerRoleKeepWindow) + time.Minute)
	}
	if err := drainKeptRole(testwait.Context(t), cfg, role, cfg.now); err != nil {
		t.Fatal(err)
	}
	notice, err := reader.LastStoredMessage(t.Context(), bus.KeptExpiredSubject(role))
	if err != nil {
		t.Fatalf("the real keyless drain emitted no expiry notice: %v", err)
	}
	var expiry bus.KeptCopyExpiry
	if err := json.Unmarshal(notice.Data, &expiry); err != nil || expiry.Sequence != first.Sequence || expiry.Attempt != 1 || expiry.SourceEventID != item.SourceEventID {
		t.Fatalf("keyless drain notice lost the keyed copy's coordinates: %+v, %v", expiry, err)
	}
	cursor, err := reader.ReadKeptRoleCursor(t.Context(), role)
	if err != nil || cursor.Cursor.Kept < first.Sequence || cursor.Cursor.Claiming != 0 {
		t.Fatalf("the listener's actual expiry cursor is unsettled: %+v, %v", cursor, err)
	}
}
