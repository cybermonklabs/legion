//go:build natslive

package catchup_test

import (
	"encoding/json"
	"testing"
	"time"

	natsgo "github.com/nats-io/nats.go"

	"github.com/sjawhar/envoy/internal/catchup/catchuptest"
	"github.com/sjawhar/envoy/internal/testnats"
	"github.com/sjawhar/envoy/listenerwire/native"
	"github.com/sjawhar/envoy/natscred"
)

func TestTheAnswerGrantHoldsTheLeaseSubjects(t *testing.T) {
	t.Run("the grant", func(t *testing.T) {
		const answerLife = 3 * time.Second
		cluster := catchuptest.StartCatchupCluster(t, testnats.CatchupClusterConfig{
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
