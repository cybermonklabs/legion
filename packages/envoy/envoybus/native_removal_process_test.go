package envoybus_test

import (
	"context"
	"os"
	"strings"
	"syscall"
	"testing"
	"time"

	"github.com/stretchr/testify/require"

	"github.com/sjawhar/envoy/envoybus"
	"github.com/sjawhar/envoy/internal/catchup/catchuptest"
	"github.com/sjawhar/envoy/internal/cmdtest"
	"github.com/sjawhar/envoy/internal/id"
	"github.com/sjawhar/envoy/internal/testnats"
	"github.com/sjawhar/envoy/internal/testwait"
	"github.com/sjawhar/envoy/listenerwire"
	"github.com/sjawhar/envoy/listenerwire/native"
)

func TestMain(m *testing.M) { os.Exit(cmdtest.Run(func() int { return testnats.Main(m) })) }

func TestDispatchUnfollowAnswersEachOutcome(t *testing.T) {
	const sid = "ses_adapter_program"
	cid, err := native.ContextID(sid, "person", false, []string{"TEST"})
	require.NoError(t, err)
	program := catchuptest.StartProgram(t, cmdtest.BuildCommand(t, cmdtest.Command{Name: "envoy-catchup", Dir: "../cmd/catchup", Flags: []string{"-tags", "natslive"}}), []string{nativeRemovalIdentity}, []testnats.SessionContext{{SessionID: sid, ContextID: cid}}, "ENVOY_CATCHUP_TEST_HISTORY=native")
	cluster := program.Cluster
	session := cluster.Connect(t, 0, cluster.Session(t, sid, cid))
	register, err := native.SessionServiceSubject("register", sid, cid)
	require.NoError(t, err)
	const topic = "notifications.dispatch.issue.TEST-1.>"
	request := listenerwire.CatchupRegisterRequest{RequestID: id.New(), Change: id.New(), Scope: "person", Projects: []string{"TEST"}, Topics: []string{topic}}
	var registered listenerwire.CatchupRegisterResult
	for range 6 {
		body, err := listenerwire.EncodeCatchup(request)
		require.NoError(t, err)
		msg, err := session.RequestWithContext(testnats.Context(t), register, body)
		require.NoError(t, err)
		if challenge, err := native.DecodeContextChallenge(msg.Data); err == nil {
			request.RequestID = id.New()
			request.Change = id.New()
			request.Acknowledges = &challenge.Challenge
			continue
		}
		registered, err = listenerwire.DecodeCatchup[listenerwire.CatchupRegisterResult](msg.Data)
		require.NoError(t, err, "%s", msg.Data)
		break
	}
	require.NotZero(t, registered.Commit.Seq)
	user := cluster.Dispatch(t, nativeRemovalIdentity)
	client := nativeRemovalConnection(t, cluster.URLs()[0], user.Seed, user.InboxPrefix)
	removal := unfollowRequest()
	removal.SessionID = sid
	removal.Topics = []string{topic}
	removal.Change = id.New()
	answer, err := client.DispatchUnfollow(testnats.Context(t), nativeRemovalIdentity, removal)
	require.NoError(t, err)
	require.NotNil(t, answer.Result)
	require.Equal(t, uint64(1), answer.Result.Contexts)
	repeated, err := client.DispatchUnfollow(testnats.Context(t), nativeRemovalIdentity, removal)
	require.NoError(t, err)
	require.Equal(t, answer.Result, repeated.Result)
	removal.Change = id.New()
	removal.SessionID = "ses.invalid"
	notNative, err := client.DispatchUnfollow(testnats.Context(t), nativeRemovalIdentity, removal)
	require.NoError(t, err)
	require.NotNil(t, notNative.Refusal)
	require.Equal(t, listenerwire.CatchupRefusalNotNative, notNative.Refusal.Code)
	removal.SessionID = sid
	removal.Change = "probe"
	refused, err := client.DispatchUnfollow(testnats.Context(t), nativeRemovalIdentity, removal)
	require.NoError(t, err)
	require.NotNil(t, refused.Refusal)
	require.Equal(t, listenerwire.CatchupRefusalBadRequest, refused.Refusal.Code)
	wrong := nativeRemovalConnection(t, cluster.URLs()[0], cluster.Operator.Seed, "_INBOX")
	removal.Change = id.New()
	ctx, cancel := context.WithTimeout(t.Context(), 100*time.Millisecond)
	_, err = wrong.DispatchUnfollow(ctx, nativeRemovalIdentity, removal)
	cancel()
	require.ErrorIs(t, err, envoybus.ErrNativeRemovalTimeout)
	require.NoError(t, program.Process.Cmd.Process.Signal(syscall.SIGTERM))
	testwait.Receive(t, "catch-up stopping", program.Process.Exited)
	ctx, cancel = context.WithTimeout(t.Context(), time.Second)
	_, err = client.DispatchUnfollow(ctx, nativeRemovalIdentity, removal)
	cancel()
	require.ErrorIs(t, err, envoybus.ErrNoResponders)
	require.False(t, strings.Contains(program.Process.Output.String(), "panic:"))
}
