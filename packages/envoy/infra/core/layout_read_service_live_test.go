package core_test

import (
	"encoding/json"
	"strings"
	"testing"
	"time"

	natsgo "github.com/nats-io/nats.go"
	"github.com/nats-io/nats.go/jetstream"
	"github.com/stretchr/testify/require"

	"github.com/cybermonklabs/legion/packages/envoy/listenerwire/native"
	"github.com/cybermonklabs/legion/packages/envoy/natscred"
	"github.com/cybermonklabs/legion/packages/envoy/natsgrant"
	"github.com/cybermonklabs/legion/packages/envoy/natslayout"
)

func heartbeatAddresses(t *testing.T) (heartbeat, replies string) {
	t.Helper()
	const id = "layout-heartbeat-session"
	contextID := strings.Repeat("c4", 32)
	heartbeat, err := native.SessionServiceSubject("heartbeat", id, contextID)
	require.NoError(t, err)
	prefix, err := native.SessionReplyPrefix(id, contextID)
	require.NoError(t, err)
	return heartbeat, prefix + ".catchup."
}

func heartbeatSender(t *testing.T, account string) *rigStatic {
	t.Helper()
	heartbeat, replies := heartbeatAddresses(t)
	return &rigStatic{name: "layout-heartbeat-sender", account: account, grant: natsgrant.Permissions{
		Publish: []string{heartbeat}, Subscribe: []string{replies + ">"},
	}}
}

func takesAHeartbeat(t *testing.T, sender *natsgo.Conn, answering *rigClient, reply string) *natsgo.Msg {
	t.Helper()
	ctx := rigContext(t)
	heartbeats, err := answering.QueueSubscribeSync(natsgrant.CatchupHeartbeats, natsgrant.CatchupQueue)
	require.NoError(t, err)
	require.NoError(t, answering.FlushWithContext(ctx))

	heartbeat, _ := heartbeatAddresses(t)
	require.NoError(t, sender.PublishMsg(&natsgo.Msg{Subject: heartbeat, Reply: reply, Data: []byte("a heartbeat")}))
	require.NoError(t, sender.FlushWithContext(ctx))
	require.NoError(t, sender.LastError(), "the server refused the sender")
	taken, err := heartbeats.NextMsgWithContext(ctx)
	require.Empty(t, answering.errs.String(), "the server refused the answering login")
	require.NoError(t, err, "the answering login took no heartbeat")
	require.Equal(t, heartbeat, taken.Subject)
	require.Equal(t, "a heartbeat", string(taken.Data))
	require.NoError(t, heartbeats.Unsubscribe())
	return taken
}

func answersAHeartbeat(t *testing.T, sender *natsgo.Conn, answering *rigClient) {
	t.Helper()
	ctx := rigContext(t)
	_, replies := heartbeatAddresses(t)
	answers, err := sender.SubscribeSync(replies + ">")
	require.NoError(t, err)
	takesAHeartbeat(t, sender, answering, "")
	require.NoError(t, answering.Publish(replies+"1", []byte("an answer")))
	require.NoError(t, answering.FlushWithContext(ctx))
	require.NoError(t, answering.LastError(), "the server refused the answer")
	answer, err := answers.NextMsgWithContext(ctx)
	require.NoError(t, err, "the sender heard no answer")
	require.Equal(t, "an answer", string(answer.Data))
}

func storesAPresence(t *testing.T, store, storage *natsgo.Conn) {
	t.Helper()
	const own = "$KV." + native.PresenceBucket + "._read_service"
	js := rigJetStream(t, store)
	_, err := js.CreateKeyValue(rigContext(t), jetstream.KeyValueConfig{Bucket: native.PresenceBucket, Storage: jetstream.MemoryStorage})
	require.NoError(t, err)
	presences, err := js.Stream(rigContext(t), kvStream(native.PresenceBucket))
	require.NoError(t, err)
	requireStored(t, storage, presences, "$KV."+native.PresenceBucket+".ses_a.a1")
	requireStored(t, storage, presences, own)
	require.Equal(t, "stored", string(requireAPIAnswer(t, storage, "$JS.API.DIRECT.GET."+kvStream(native.PresenceBucket)+"."+own, nil).Data))
}

func TestAHeartbeatCrossesToTheReadServicesAnsweringLoginOnThePlacedLayout(t *testing.T) {
	t.Parallel()
	for _, step := range []natslayout.Step{natslayout.StepFirstHold, natslayout.StepContainment} {
		t.Run(string(step), func(t *testing.T) {
			t.Parallel()
			sender := heartbeatSender(t, natslayout.ClientsAccount)
			r := startStepRig(t, step, nil, "", sender)
			require.Equal(t, sender.account, r.l.Place(natslayout.Occupant{Kind: natslayout.KindSession}), "the account that the sessions connect in")
			answering, err := service(t, r.s.url, natsgrant.KindCatchupAnswer, "", "")
			require.NoError(t, err)
			occupant := natslayout.Occupant{Kind: natsgrant.KindCatchupAnswer, User: natscred.CatchupAnswerUser}
			require.Equal(t, r.l.Place(occupant), r.s.account(t, answering.Conn))

			session := static(t, r.s.url, sender.name, sender.seed).Conn
			require.Empty(t, takesAHeartbeat(t, session, answering, "").Reply)
			_, replies := heartbeatAddresses(t)
			crossed := takesAHeartbeat(t, session, answering, replies+"1").Reply
			require.True(t, strings.HasPrefix(crossed, "_R_."), "the server put no address of its own in place of the session's: %s", crossed)
			require.NoError(t, answering.Publish(crossed, []byte("an answer")))
			require.NoError(t, answering.FlushWithContext(rigContext(t)))
			require.ErrorContains(t, answering.LastError(), `Permissions Violation for Publish to "`+crossed+`"`)

			t.Run("login", func(t *testing.T) {
				answer, err := answering.RequestWithContext(rigContext(t), natsgrant.LoginSubject, nil)
				require.NoError(t, err)
				var login struct {
					Data struct {
						Expires time.Duration `json:"expires"`
					} `json:"data"`
				}
				require.NoError(t, json.Unmarshal(answer.Data, &login), "%s", answer.Data)
				require.Positive(t, login.Data.Expires, "%s", answer.Data)
			})
		})
	}
}
