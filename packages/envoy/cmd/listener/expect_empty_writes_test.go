package main

import (
	"fmt"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
	"time"

	"github.com/sjawhar/envoy/internal/bus"
	"github.com/sjawhar/envoy/internal/bus/bustest"
	"github.com/sjawhar/envoy/internal/contracts"
	"github.com/sjawhar/envoy/internal/metrics"
	"github.com/sjawhar/envoy/internal/session"
	"github.com/sjawhar/envoy/internal/testnats"
)

type unreadableSendRig struct {
	owner  *knownSessionRig
	sender *knownSessionRig
	reads  *bustest.UnreadableReads
	met    *metrics.Registry
}

func newUnreadableSendRig(t *testing.T, bucket string) *unreadableSendRig {
	t.Helper()
	url := testnats.URL(t)
	owner := newKnownSessionRigOn(t, setupPublishTestClientOn(t, url), url)
	reads := bustest.StartUnreadableKeys(t, url, bucket)
	met := metrics.New()
	unreadable := bus.RegisterUnreadableSubjects(met)
	// The fault is on the leader's reads alone, and any server of the stream may answer a direct get.
	client := setupPublishTestClientOn(t, reads.URL(), bus.WithStreamMessageReads())
	harness := newListenerDeliveryHarnessOn(t, client, session.WithSessionUnreadableSubjects(unreadable))
	sender := &knownSessionRig{sessionConsumerRig: newSessionConsumerRigOnHarness(t, harness, url, url, nil, nil), url: url, clock: &listenerClock{now: time.Now()}}
	sender.known = openKnownSessionsOn(t, client.Conn, sender.clock.Now, session.WithKnownSessionUnreadableSubjects(unreadable))
	sender.deps.known = sender.known
	sender.deps.confirmed = newConfirmedRecord(t)
	budgetsUntilTheDeadline(t, owner.deps, sender.deps)
	return &unreadableSendRig{owner: owner, sender: sender, reads: reads, met: met}
}

func (r *unreadableSendRig) requireUnavailable(t *testing.T, bucket, writer, sessionID string) {
	t.Helper()
	r.reads.Fail(bustest.LastRead, testnats.KVSubject(bucket, sessionID), -1)
	recorder := httptest.NewRecorder()
	r.sender.mux.ServeHTTP(recorder, sendRequest(t, sessionID, nil))
	answer := readSendAnswer(t, recorder)
	if answer.status != http.StatusServiceUnavailable || recorder.Header().Get("Retry-After") != "1" ||
		!strings.HasPrefix(answer.Error, busUnansweredPrefix) || !strings.Contains(answer.Error, bus.ErrUnreadableSubject.Error()) {
		t.Fatalf("a send to %s, whose key in %s the leader lists and cannot read: status %d, Retry-After %q, %s; want 503 with Retry-After: 1 and an error that opens with %q and says why",
			sessionID, bucket, answer.status, recorder.Header().Get("Retry-After"), answer.raw, busUnansweredPrefix)
	}
	if held := r.owner.storedOn(t, contracts.LegacyAgentSubject(sessionID)); held != 0 {
		t.Fatalf("the refused send stored %d messages for %s, want none", held, sessionID)
	}
	r.requireCount(t, bucket, writer)

	const never = "ses_unreadable_never_registered"
	if unknown := r.sender.send(t, never, nil); unknown.status != http.StatusNotFound || !strings.HasPrefix(unknown.Error, contracts.NoLiveSession+" "+never) {
		t.Fatalf("a send to a session no store knows: status %d, %s; want 404", unknown.status, unknown.raw)
	}
	r.requireCount(t, bucket, writer)
	r.reads.Heal()
}

func (r *unreadableSendRig) requireCount(t *testing.T, bucket, writer string) {
	t.Helper()
	want := fmt.Sprintf("envoy_unreadable_subject_total{stream=%q,writer=%q} 1\n", "KV_"+bucket, writer)
	if text := string(r.met.Text("envoy_unreadable_subject_total")); !strings.Contains(text, want) {
		t.Fatalf("the counter does not read %q after one unreadable answer:\n%s", want, text)
	}
}

func TestExpectEmptyWritesUseTheGuard(t *testing.T) {
	t.Parallel()
	t.Run("A5_reader", func(t *testing.T) {
		t.Parallel()
		const sessionID = "ses_unreadable_entry"
		rig := newUnreadableSendRig(t, bus.SessionBucket)
		rig.sender.deps.sessions.StopWatch()
		rig.owner.register(t, sessionID, nil)
		if _, err := rig.sender.deps.sessions.Get(sessionID); err == nil {
			t.Fatalf("the sending listener's cache holds %s, so its send reads no store", sessionID)
		}
		rig.requireUnavailable(t, bus.SessionBucket, "session_read", sessionID)
		if answer := rig.sender.send(t, sessionID, nil); answer.status != http.StatusOK || answer.RecipientState != string(session.Live) {
			t.Fatalf("a send to %s once the leader reads its entry again: status %d, %s; want 200 for a live session", sessionID, answer.status, answer.raw)
		}
	})
	t.Run("A6_reader", func(t *testing.T) {
		t.Parallel()
		const sessionID = "ses_unreadable_record"
		rig := newUnreadableSendRig(t, bus.KnownSessionBucket)
		rig.sender.known.StopWatch()
		rig.owner.register(t, sessionID, nil)
		rig.owner.stop(t, sessionID)
		if _, recorded := rig.sender.known.Get(sessionID); recorded {
			t.Fatalf("the sending listener's copy holds the record of %s, so its send reads no store", sessionID)
		}
		rig.requireUnavailable(t, bus.KnownSessionBucket, "known_session_read", sessionID)
		answer := rig.sender.send(t, sessionID, nil)
		answer.requireAnswer(t, "a send to a stopped session once the leader reads its record again", sessionStateStopped, session.Gone)
	})
}
