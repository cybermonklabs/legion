package core_test

import (
	"testing"

	natsgo "github.com/nats-io/nats.go"
	"github.com/nats-io/nats.go/jetstream"
	"github.com/stretchr/testify/require"

	"github.com/sjawhar/envoy/listenerwire/native"
	"github.com/sjawhar/envoy/natscred"
	"github.com/sjawhar/envoy/natsgrant"
	"github.com/sjawhar/envoy/natslayout"
)

func answersASessionsHeartbeat(t *testing.T, url string, callout *rigCallout, answering *rigClient) {
	t.Helper()
	const id = "layout-heartbeat-session"
	ctx := rigContext(t)
	_, err := answering.QueueSubscribe(natsgrant.CatchupHeartbeats, natsgrant.CatchupQueue, func(m *natsgo.Msg) {
		_ = m.Respond([]byte("answer to " + string(m.Data)))
	})
	require.NoError(t, err)
	require.NoError(t, answering.FlushWithContext(ctx))

	session, err := callout.sessionClient(t, url, id)
	require.NoError(t, err)
	contextID, err := sessionAuthority.ContextID(id)
	require.NoError(t, err)
	heartbeat, err := native.SessionServiceSubject("heartbeat", id, contextID)
	require.NoError(t, err)
	prefix, err := native.SessionReplyPrefix(id, contextID)
	require.NoError(t, err)
	answers, err := session.SubscribeSync(prefix + ".catchup.>")
	require.NoError(t, err)
	require.NoError(t, session.PublishRequest(heartbeat, prefix+".catchup.1", []byte("a heartbeat")))
	answer, err := answers.NextMsgWithContext(ctx)
	require.Empty(t, answering.errs.String(), "the server refused the answering login")
	require.Empty(t, session.errs.String(), "the server refused the session")
	require.NoError(t, err, "the session heard no answer")
	require.Equal(t, "answer to a heartbeat", string(answer.Data))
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
			r := startStepRig(t, step, nil, "")
			answering, err := service(t, r.s.url, natsgrant.KindCatchupAnswer, "", "")
			require.NoError(t, err)
			occupant := natslayout.Occupant{Kind: natsgrant.KindCatchupAnswer, User: natscred.CatchupAnswerUser}
			require.Equal(t, r.l.Place(occupant), r.s.account(t, answering.Conn))
			answersASessionsHeartbeat(t, r.s.url, r.callout, answering)
		})
	}
}
