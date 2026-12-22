//go:build natslive

package catchup_test

import (
	"context"
	"encoding/json"
	"testing"
	"time"

	natsgo "github.com/nats-io/nats.go"

	"github.com/sjawhar/envoy/internal/bus"
	"github.com/sjawhar/envoy/internal/catchup"
	"github.com/sjawhar/envoy/internal/testnats"
	"github.com/sjawhar/envoy/listenerwire/native"
	"github.com/sjawhar/envoy/natscred"
)

// The rig's answering grant holds what R9's sending lease takes: a connection as catchup-answer,
// admitted with AnswerLife 3 seconds, asks $SYS.REQ.USER.INFO for its own user on a reply under
// its identity's reply prefix, and the server answers with that user, of the store account,
// expiring in at most 3 seconds; it may subscribe that reply prefix and publish on a session's
// live subject; and the server refuses its subscription to $SYS.REQ.USER.INFO and its publish on
// $SYS.REQ.USER.AUTH. Each of the lease's hooks a test sets reads back as set.
func TestTheAnswerGrantHoldsTheLeaseSubjects(t *testing.T) {
	t.Run("the grant", func(t *testing.T) {
		const answerLife = 3 * time.Second
		cluster := testnats.StartCatchupCluster(t, testnats.CatchupClusterConfig{
			ResponseThreshold: responseThreshold,
			Callout:           &testnats.CatchupCallout{AnswerLife: answerLife},
		})
		answer := cluster.ConnectCatchup(t, 0, natscred.CatchupAnswerUser, natsgo.CustomInboxPrefix(testnats.CatchupReplyPrefix))
		reply := testnats.CatchupReplyPrefix + ".x"
		replies, err := answer.SubscribeSync(reply)
		if err != nil {
			t.Fatalf("subscribe %s: %v", reply, err)
		}
		requireTaken(t, answer, "the subscription to "+reply)
		if err := answer.PublishMsg(&natsgo.Msg{Subject: "$SYS.REQ.USER.INFO", Reply: reply}); err != nil {
			t.Fatalf("send the request on $SYS.REQ.USER.INFO: %v", err)
		}
		requireTaken(t, answer, "the request on $SYS.REQ.USER.INFO")
		msg, err := replies.NextMsgWithContext(testnats.Context(t))
		if err != nil {
			t.Fatalf("the answer to the request on $SYS.REQ.USER.INFO: %v", err)
		}
		var info struct {
			Data struct {
				User    string        `json:"user"`
				Account string        `json:"account"`
				Expires time.Duration `json:"expires"`
			} `json:"data"`
		}
		if err := json.Unmarshal(msg.Data, &info); err != nil {
			t.Fatalf("the answer to the request on $SYS.REQ.USER.INFO, %q, is no user info: %v", msg.Data, err)
		}
		if info.Data.User == "" || info.Data.Account != testnats.CatchupStoreAccount || info.Data.Expires <= 0 || info.Data.Expires > answerLife {
			t.Errorf("$SYS.REQ.USER.INFO answered %s, want the connection's own user of account %s expiring within %s", msg.Data, testnats.CatchupStoreAccount, answerLife)
		}

		live, err := native.SessionLiveSubject(rigSession, newContext())
		if err != nil {
			t.Fatalf("a session's live subject: %v", err)
		}
		if err := answer.Publish(live, []byte("frame")); err != nil {
			t.Fatalf("send the publish on %s: %v", live, err)
		}
		requireTaken(t, answer, "the publish on "+live)
		requireSubscribeRefused(t, cluster.ConnectCatchup(t, 0, natscred.CatchupAnswerUser), "$SYS.REQ.USER.INFO")
		requirePublishRefused(t, cluster.ConnectCatchup(t, 0, natscred.CatchupAnswerUser), "$SYS.REQ.USER.AUTH", nil)
	})

	t.Run("the hooks", func(t *testing.T) {
		closed, flushed := make(chan string, 1), make(chan string, 1)
		held := make(chan bus.SubjectWrite, 1)
		var config catchup.Config
		catchup.SetHooks(&config, catchup.Hooks{
			SendingLife:   3 * time.Second,
			ConfirmMargin: 2 * time.Second,
			SocketClosed:  func(connection string, _ time.Time) { closed <- connection },
			SendHeld:      func(_ context.Context, msg bus.SubjectWrite) { held <- msg },
			FlushHeld:     func(_ context.Context, connection string) { flushed <- connection },
		})
		got := catchup.LeaseHooksForTest(config)
		if got.SendingLife != 3*time.Second || got.ConfirmMargin != 2*time.Second {
			t.Errorf("the lease's hooks read back L %s and M %s, want 3s and 2s", got.SendingLife, got.ConfirmMargin)
		}
		if got.SocketClosed == nil || got.SendHeld == nil || got.FlushHeld == nil {
			t.Fatalf("the lease's hooks read back with a function unset: %+v", got)
		}
		got.SocketClosed("send-1", time.Now())
		got.SendHeld(t.Context(), bus.SubjectWrite{Subject: "frame"})
		got.FlushHeld(t.Context(), "send-2")
		if connection, msg, flush := <-closed, <-held, <-flushed; connection != "send-1" || msg.Subject != "frame" || flush != "send-2" {
			t.Errorf("the lease's hooks read back calling the test's with %q, %+v and %q, want send-1, the frame and send-2", connection, msg, flush)
		}
	})
}

// requireTaken flushes conn and fails the test if the server refused what conn sent before the
// flush, what: after the flush the connection holds no error.
func requireTaken(t *testing.T, conn *natsgo.Conn, what string) {
	t.Helper()
	if err := conn.FlushWithContext(testnats.Context(t)); err != nil {
		t.Fatalf("flush after %s: %v", what, err)
	}
	if err := conn.LastError(); err != nil {
		t.Fatalf("after %s the connection's last error is %v, want none: the server refused it", what, err)
	}
}
