package main

import (
	"context"
	"net/http"
	"strings"
	"sync/atomic"
	"testing"
	"time"

	"github.com/sjawhar/envoy/internal/bus"
	"github.com/sjawhar/envoy/internal/testnats"
	"github.com/sjawhar/envoy/internal/testwait"
)

// A registration whose known-session record write lands and loses its reply with its connection
// is answered by the route's own recovery (answerRegistration): the write answers
// bus.ErrRequestLostWithConnection, which no answer settled (knownRecordUnsettled), so the route
// sends the same compare-and-swap again once the connection is back. That retry is refused by the
// record the lost write landed, the leader names this registration's principal, and the
// registration is answered 200 with the record's WARN, the record left as the lost write wrote it.
//
// The listener's bus runs through a hold that withholds the write's reply and then cuts the
// connection, refusing every reconnect until the connection reads down. The routes run on a clock
// nothing moves (stillClock), so no bound of the route's ends the write or its retry: what answers
// the registration is the bus and the route's recovery.
//
// The control is answerRegistration with its send-again loop taken out: the first attempt's
// ErrRecordStands over the loss, which nothing settled, is answered the bus-unavailable 503.
func TestARecordWriteWhoseReplyTheDropLostIsSentAgainByItsRegistration(t *testing.T) {
	t.Parallel()
	url := testnats.URL(t)
	hold := testnats.StartReplyHold(t, url)
	t.Cleanup(hold.Restore)
	client, err := bus.ConnectOwningStream([]string{hold.URL()}, bus.WithReplicas(1), bus.WithReconnectWait(10*time.Millisecond), answeredRequests(t))
	if err != nil {
		t.Fatalf("connect the listener's bus through the hold: %v", err)
	}
	t.Cleanup(client.Close)
	rig := newKnownSessionRigOn(t, client, url)
	rig.stillClock()
	const sessionID = "ses_record_reply_lost"
	const topic = "notifications.team.reply-lost"
	var attempts atomic.Int32
	rig.known.SetRegistrationWriteFault(func(_ context.Context, id string) error {
		if id == sessionID {
			attempts.Add(1)
		}
		return nil
	})
	t.Cleanup(func() { rig.known.SetRegistrationWriteFault(nil) })

	held := hold.Hold("$KV." + bus.KnownSessionBucket + "." + sessionID)
	answers := serveInBackground(rig.mux, postJSON("/v1/interests/subscribe", consumerRegistration(sessionID, "epoch-"+sessionID, topic)))
	testwait.Until(t, "the hold to withhold the reply of the registration's record write", func() (struct{}, bool) {
		select {
		case recorder := <-answers:
			t.Fatalf("the registration answered %d %s before the hold withheld its record write's reply", recorder.Code, recorder.Body.String())
		case <-held.Withheld():
			return struct{}{}, true
		default:
		}
		return struct{}{}, false
	})
	hold.Cut()
	testwait.Until(t, "the listener's connection to read down", func() (string, bool) {
		return client.Connection().Status().String(), !client.Connection().IsConnected()
	})
	hold.Restore()
	recorder := testwait.Receive(t, "the registration's answer once its connection is back", answers)

	if recorder.Code != http.StatusOK {
		t.Fatalf("the registration whose record write lost its reply answered %d %s; want the 200 of the record its write landed, read after the write sent again",
			recorder.Code, recorder.Body.String())
	}
	if got := attempts.Load(); got != 2 {
		t.Fatalf("the registration made %d record writes; want the lost one and the one sent again", got)
	}
	logs := rig.harness.logs.String()
	retries := linesIn(logs, "listener known-session record write sent again: no answer settled the attempt before", map[string]any{"session_id": sessionID})
	if len(retries) != 1 {
		t.Fatalf("the registration logged %d retry lines; want one:\n%s", len(retries), logs)
	}
	if cause, _ := retries[0]["error"].(string); !strings.Contains(cause, bus.ErrRequestLostWithConnection.Error()) {
		t.Fatalf("the retry line names %q; want the first write's loss, %q", cause, bus.ErrRequestLostWithConnection)
	}
	if lines := linesIn(logs, "listener known-session record not written; the record that stands names this registration's principal", map[string]any{"session_id": sessionID}); len(lines) != 1 {
		t.Fatalf("the registration logged %d lines of a record that stands; want one:\n%s", len(lines), logs)
	}
	requireOneRecordWrite(t, url, sessionID, topic)
}

// requireOneRecordWrite fails the test unless the known-session bucket holds one write of
// sessionID's record, read on a connection of its own, naming topic.
func requireOneRecordWrite(t *testing.T, url, sessionID, topic string) {
	t.Helper()
	direct := testnats.Connect(t, url)
	t.Cleanup(direct.Close)
	js, err := direct.JetStream(testnats.MaxWait(t))
	if err != nil {
		t.Fatalf("jetstream: %v", err)
	}
	kv, err := js.KeyValue(bus.KnownSessionBucket)
	if err != nil {
		t.Fatalf("open the known-session bucket: %v", err)
	}
	history, err := kv.History(sessionID)
	if err != nil {
		t.Fatalf("read the history of %s's record: %v", sessionID, err)
	}
	if len(history) != 1 || !strings.Contains(string(history[0].Value()), topic) {
		t.Fatalf("the bucket holds %d writes of %s's record; want the one the lost write landed, naming %s", len(history), sessionID, topic)
	}
}
