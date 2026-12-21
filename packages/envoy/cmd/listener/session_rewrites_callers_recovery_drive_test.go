package main

import (
	"strings"
	"testing"

	"github.com/sjawhar/envoy/internal/bus"
	"github.com/sjawhar/envoy/internal/session"
	"github.com/sjawhar/envoy/internal/testnats"
	"github.com/sjawhar/envoy/internal/testwait"
)

// A rewrite of a session's entry back unchanged (session.SessionRegistry.RewriteUnchanged, under
// sessionRewrites) whose compare-and-swap's reply the drop of its connection lost ends its attempt
// as an answer lost (session.RewriteAnswerLost), naming the loss on the attempt's WARN line, and the
// rewrites try it again a second later on their clock (sessionRewrites.run, pause): once the
// connection is back, that attempt reads the entry the lost write landed and writes it back again,
// and the rewrite ends. The registry's client connects through a hold, which withholds the write's
// reply and cuts the connection, refusing every reconnect until the retry is armed.
//
// The control is a run that ends a rewrite whose answer was lost as one that landed: no retry is
// armed, and the row fails at its check of the retry.
func rewritesTryAgainAWriteTheDropLost(t *testing.T) {
	hold := testnats.StartReplyHold(t, testnats.URL(t))
	t.Cleanup(hold.Restore)
	client := relayRigClient(t, hold.URL(), bus.WithPromptReconnect())
	r := newRewritesRigOn(t, client)
	sessionID := r.session("drop-lost")
	before := r.entry(t, sessionID)
	held := hold.Hold("$KV." + bus.SessionBucket + "." + sessionID)
	retry := r.clock.Now().Add(rewriteFirstWait)
	r.rewrites.ask(sessionID)
	idle := awaitInBackground(t, r.rewrites)
	testwait.Receive(t, "the hold to withhold the reply of the rewrite's compare-and-swap", held.Withheld())
	cutMainConnection(t, hold, client)
	if !armedOrIdle(t, "the retry a second after the write whose reply the drop lost", r.clock, retry, 1, idle) {
		t.Fatalf("the rewrite of %s armed no retry after its write's reply was lost with its connection", sessionID)
	}
	lines := edgeSessionLogLines(r.harness.logs.String(), "WARN", sessionRewriteRetryLine, sessionID)
	if len(lines) != 1 {
		t.Fatalf("the rewrite of %s wrote %v, want one %q line for its lost attempt", sessionID, lines, sessionRewriteRetryLine)
	}
	lost := rewriteFailure(session.RewriteAnswerLost)
	if text, _ := lines[0]["error"].(string); lines[0]["outcome"] != lost || !strings.Contains(text, bus.ErrRequestLostWithConnection.Error()) {
		t.Fatalf("the lost attempt's line is %v, want the outcome %q naming the loss (%v)", lines[0], lost, bus.ErrRequestLostWithConnection)
	}
	hold.Restore()
	testwait.Until(t, "the registry's client to reconnect", func() (string, bool) {
		return client.Connection().Status().String(), client.Connection().IsConnected()
	})
	r.requireLanded(t, sessionID, before, "the write whose reply the drop lost")
	landed := r.stored(t, sessionID)
	r.clock.Set(retry)
	testwait.Receive(t, "the rewrites to end once the retry has landed", idle)
	r.requireLanded(t, sessionID, landed, "the retry once the connection was back")
}
