package main

import (
	"net/http"
	"net/http/httptest"
	"strings"
	"sync/atomic"
	"testing"
	"time"

	"github.com/sjawhar/envoy/internal/bus"
	"github.com/sjawhar/envoy/internal/legionagents"
	"github.com/sjawhar/envoy/internal/testnats"
	"github.com/sjawhar/envoy/internal/testwait"
)

// A batch PUT /v1/legion/agents whose write lost its request with its connection answers 503 with
// Retry-After: 1, naming no entry written and the loss (writeLegionAgentError over
// legionagents.PartialWriteError), and the batch its writer sends again on that answer is answered
// 200 with the entry as the lost write stored it: the registry's prepare reads the session key the
// lost write left and the write claims that key at the revision read and writes both index keys
// again (legionagents.Store.PutAll, prepare, write). The row loses, in turn, the claim's create of
// a session the bucket holds no key for, the claim's update of a recorded session, and the first
// index key's put after a claim that landed. The registry's clock is the row's, moved before the
// lost write and again before the batch sent again. In the claim create's row, the recorded_at that
// batch is answered with tells the landed claim read back, whose recorded_at it keeps, from a claim
// made anew, which would carry the later time. In the claim update's row, the session's first batch
// already stored that recorded_at, so the read-back shows only in the 200 the batch sent again is
// answered with, which UpdateWithin's revision check gives only to a claim at the revision the lost
// update landed. The hold withholds the reply to the lost request, then cuts the connection and
// refuses every reconnect until the route has answered.
//
// The controls are writeLegionAgentError with no Retry-After, at which the row fails at its check
// of the 503's header, and prepare reading no stored session key, at which the batch sent again
// meets the landed key at every claim, is answered 503, and the row fails at its check of that
// answer.
func TestALegionAgentBatchWriteLostWithItsConnectionAnswers503AndItsResendReadsTheLandedWrite(t *testing.T) {
	t.Parallel()
	for _, row := range []struct {
		name string
		// prefix is the key the lost request writes, under the bucket's subject.
		prefix string
		// recorded says the session is recorded before the lost write, which then updates its key.
		recorded bool
	}{
		{name: "claim create", prefix: "session.ses-lost-agent"},
		{name: "claim update", prefix: "session.ses-lost-agent", recorded: true},
		{name: "putIndexKeys", prefix: "role."},
	} {
		t.Run(row.name, func(t *testing.T) {
			t.Parallel()
			hold := testnats.StartReplyHold(t, testnats.URL(t))
			t.Cleanup(hold.Restore)
			client, err := bus.Connect([]string{hold.URL()}, bus.WithReplicas(1), bus.WithReconnectWait(10*time.Millisecond))
			if err != nil {
				t.Fatalf("connect through the hold: %v", err)
			}
			t.Cleanup(client.Close)
			var at atomic.Int64
			at.Store(time.Date(2026, time.October, 26, 5, 0, 0, 0, time.UTC).UnixNano())
			moveClock := func() { at.Add(int64(time.Hour)) }
			now := func() time.Time { return time.Unix(0, at.Load()).UTC() }
			giveUp, _ := testwait.GiveUpAt(t)
			l := newLegionListener(t, client, legionagents.WithClock(now), legionagents.WithReadWait(time.Until(giveUp)))
			batch := func(started string) string {
				return `{"entries":[` + legionEntry("ses-lost-agent", "INFRA-448", "tester", started) + `]}`
			}
			// The recorded_at the session's key holds once the lost write has landed: the first
			// write's, which every later write of the session keeps.
			landed := now().Format(time.RFC3339)
			if row.recorded {
				l.want(t, http.StatusOK, http.MethodPut, "/v1/legion/agents", batch("2026-10-26T03:15:00Z"))
			}

			held := hold.Hold("$KV." + bus.LegionAgentBucket + "." + row.prefix)
			answers := make(chan *httptest.ResponseRecorder, 1)
			go func() { answers <- l.do(t, http.MethodPut, "/v1/legion/agents", batch("2026-10-26T04:15:00Z")) }()
			early := testwait.Until(t, "the hold to withhold the reply to the batch's request on "+row.prefix+", or the batch's answer", func() (*httptest.ResponseRecorder, bool) {
				select {
				case <-held.Withheld():
					return nil, true
				case answer := <-answers:
					return answer, true
				default:
					return nil, false
				}
			})
			if early != nil {
				t.Fatalf("the batch answered %d %s before the hold withheld its request's reply on %s", early.Code, early.Body.String(), row.prefix)
			}
			hold.Cut()
			lost := testwait.Receive(t, "the batch's answer while every reconnect is refused", answers)
			failure := decodeLegion[legionAgentBatchFailure](t, lost.Body.String())
			if lost.Code != http.StatusServiceUnavailable || failure.Written != 0 ||
				!strings.Contains(failure.Error, "the legion agent registry did not answer") || !strings.Contains(failure.Error, bus.ErrRequestLostWithConnection.Error()) {
				t.Fatalf("the batch whose request on %s the drop lost answered %d %s, want a 503 naming no entry written and %q", row.prefix, lost.Code, lost.Body.String(), bus.ErrRequestLostWithConnection)
			}
			if retry := lost.Header().Get("Retry-After"); retry != "1" {
				t.Fatalf("the 503 of the batch whose request the drop lost carries Retry-After %q, want 1: the writer sends the batch again on it", retry)
			}

			hold.Restore()
			testwait.Until(t, "the client to reconnect once the hold was restored", func() (string, bool) {
				return client.Conn.Status().String(), client.Conn.IsConnected()
			})
			moveClock()
			resent := l.do(t, http.MethodPut, "/v1/legion/agents", batch("2026-10-26T04:15:00Z"))
			if resent.Code != http.StatusOK {
				t.Fatalf("the batch sent again once the connection was back answered %d %s, want 200", resent.Code, resent.Body.String())
			}
			stored := decodeLegion[struct{ Entries []legionAnswer }](t, resent.Body.String())
			if len(stored.Entries) != 1 || stored.Entries[0].RecordedAt != landed || stored.Entries[0].StartedAt != "2026-10-26T04:15:00Z" {
				t.Fatalf("the batch sent again answered %s, want the entry with recorded_at %s, the lost write's, read back from the key it left", resent.Body.String(), landed)
			}
			for _, read := range []string{"/v1/legion/agents?issue=INFRA-448", "/v1/legion/agents/roles/legion-infra-infra-448-tester"} {
				if ids := legionIDs(t, l.want(t, http.StatusOK, http.MethodGet, read, "")); len(ids) != 1 || ids[0] != "ses-lost-agent" {
					t.Fatalf("GET %s lists %v after the batch sent again, want ses-lost-agent: that batch writes both index keys", read, ids)
				}
			}
		})
	}
}
