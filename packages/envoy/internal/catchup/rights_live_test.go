//go:build natslive

package catchup_test

import (
	"strings"
	"testing"

	natsgo "github.com/nats-io/nats.go"
	"github.com/stretchr/testify/require"

	"github.com/cybermonklabs/legion/packages/envoy/internal/testnats"
	"github.com/cybermonklabs/legion/packages/envoy/internal/testwait"
	"github.com/cybermonklabs/legion/packages/envoy/listenerwire/native"
	"github.com/cybermonklabs/legion/packages/envoy/natsgrant"
)

func TestTheServerRefusesWhatEachLoginMayNotDo(t *testing.T) {
	t.Parallel()
	h := startHub(t)
	own, err := native.SessionServiceReplyPrefix(string(sessionA), sessionContext)
	require.NoError(t, err)
	other, err := native.SessionReplyPrefix(string(sessionB), sessionContext)
	require.NoError(t, err)
	victim, err := native.PresenceKeySubject(string(sessionA), "a1")
	require.NoError(t, err)
	record := "$KV." + native.PresenceBucket + "." + native.ReadServiceKey
	readPresence := "$JS.API.STREAM.MSG.GET." + presenceStream
	for user, row := range map[string]struct {
		password           string
		publish, subscribe []string
	}{
		natsgrant.KindCatchupAnswer: {serviceToken,
			[]string{victim, record, readPresence, "$JS.API.INFO", "_INBOX.x", other + ".roles.x", "_R_.x", heartbeatSubject(t, sessionA)},
			[]string{"$KV.>", "_INBOX.>", other + ".>", native.CatchupPrefix + ">", natsgrant.CatchupHeartbeats + " another-queue"}},
		natsgrant.KindCatchupStore: {serviceToken,
			[]string{own + ".x", "_R_.x", "$JS.API.STREAM.MSG.DELETE." + presenceStream, "$JS.API.DIRECT.GET." + presenceStream + "." + victim, "$JS.API.STREAM.PURGE." + presenceStream, heartbeatSubject(t, sessionA)},
			[]string{"$KV.>", natsgrant.CatchupHeartbeats, own + ".>"}},
		string(sessionA): {"session",
			[]string{heartbeatSubject(t, sessionB), victim, record, own + ".x", "_R_.x"},
			[]string{natsgrant.CatchupHeartbeats, other + ".>", "_R_.>"}},
	} {
		errs := make(chan error, 1)
		conn := connectAs(t, h.url, natsgo.UserInfo(user, row.password), natsgo.ErrorHandler(func(_ *natsgo.Conn, _ *natsgo.Subscription, err error) { errs <- err }))
		for _, subject := range row.publish {
			require.NoError(t, conn.Publish(subject, nil))
			err := testwait.Receive(t, user+"'s publish on "+subject+" to be refused", errs)
			require.ErrorIs(t, err, natsgo.ErrPermissionViolation)
			require.ErrorContains(t, err, `Publish to "`+subject+`"`)
		}
		for _, entry := range row.subscribe {
			subject, queue, _ := strings.Cut(entry, " ")
			_, err := conn.QueueSubscribeSync(subject, queue)
			require.NoError(t, err)
			err = testwait.Receive(t, user+"'s subscription to "+entry+" to be refused", errs)
			require.ErrorIs(t, err, natsgo.ErrPermissionViolation)
			require.ErrorContains(t, err, `Subscription to "`+subject+`"`)
			require.ErrorContains(t, err, queue)
		}
	}
	require.Empty(t, h.instances(t, sessionA))

	store := connectAs(t, h.url, natsgo.UserInfo(natsgrant.KindCatchupStore, serviceToken), natsgo.CustomInboxPrefix(natsgrant.CatchupStoreInbox))
	_, err = store.RequestWithContext(testnats.Context(t), record, []byte("own"))
	require.NoError(t, err)
	js, err := store.JetStream(testnats.MaxWait(t))
	require.NoError(t, err)
	info, err := js.StreamInfo(presenceStream)
	require.NoError(t, err)
	require.Equal(t, presenceStream, info.Config.Name)
	read, err := js.GetLastMsg(presenceStream, record)
	require.NoError(t, err)
	require.Equal(t, "own", string(read.Data))
}
