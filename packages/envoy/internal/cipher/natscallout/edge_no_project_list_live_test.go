//go:build natslive

package natscallout

// edge_no_project_list_live_test.go holds the auth service's half of R3 of dispatch://INFRA-8301
// (plan task a-callout): the grant the hub gives an edge listener's connection holds no project.
// It runs on the in-process hub (testnats.StartWithCalloutServer) with JetStream, the notification
// stream and the session bucket, and the real auth service, with the stand-in Dispatch of
// edge_session_bound_live_test.go answering GET /api/v1/whoami.

import (
	"slices"
	"testing"
	"time"

	natsserver "github.com/nats-io/nats-server/v2/server"
	"github.com/nats-io/nats.go"
	"github.com/stretchr/testify/require"

	"github.com/sjawhar/envoy/internal/agenttoken"
	"github.com/sjawhar/envoy/internal/bus"
	"github.com/sjawhar/envoy/internal/cipher/config"
	"github.com/sjawhar/envoy/internal/clock"
	"github.com/sjawhar/envoy/internal/metrics"
	"github.com/sjawhar/envoy/internal/testnats"
	"github.com/sjawhar/envoy/natscred"
	"github.com/sjawhar/envoy/natsgrant"
)

// TestEdgeNoProjectListGrantHoldsNoProject: the edge listener's connection for session S, dialled
// with natscred.EdgeSession (the edge's platform token and an agent token T that sees the private
// project PRIV), is admitted as edge-session/<machine>/S with natsgrant.EdgeSession of T's id and S,
// whose entries reach no private subject and no notification subject but S's own delivery subject
// spelled with T, and it receives a frame on that subject. Every other reach is refused by the
// server, by name: its subscribe to private.>, notifications.>, the reply inboxes, another
// session's delivery subject and another token's for S, and S's plain delivery subject; its publish
// of PRIV's role and private subjects; and each stream and bucket call - JetStream's account info,
// the stream's names, info and stored-message get, a consumer's create and pull, the session
// bucket's stream info and direct get, and a write of one of its keys, which the bucket then does
// not hold.
//
// The negative control: a grant that holds a private project's subject, a notification subject or
// any stream or bucket call fails the row of that subject, naming it.
func TestEdgeNoProjectListGrantHoldsNoProject(t *testing.T) {
	t.Parallel()
	const (
		person  = "ada"
		project = "PRIV"
		session = "ses_edge_no_list"
		tokenID = "tok-edge-no-list"
	)
	dispatch := newEdgeWhoami(t)
	token := newEdgeAgentToken(t)
	dispatch.agent(t, token, person, tokenID, project)

	keys := testnats.NewCalloutKeys(t)
	adminSeed, adminKey := testnats.User(t)
	everything := []string{">"}
	server, url := testnats.StartWithCalloutServer(t, keys, testnats.StaticUser{NKey: adminKey, Publish: everything, Subscribe: everything})
	admin, err := testnats.ConnectSeed(t, url, adminSeed)
	require.NoError(t, err)
	t.Cleanup(admin.Close)
	testnats.CreateStreamOn(t, admin, nats.StreamConfig{Name: bus.Stream, Subjects: []string{"notifications.>"}, Storage: nats.MemoryStorage})
	js, err := admin.JetStream()
	require.NoError(t, err)
	_, err = js.Publish("notifications.role."+project+".reviewer", []byte("stored"))
	require.NoError(t, err)
	sessions, err := js.CreateKeyValue(&nats.KeyValueConfig{Bucket: bus.SessionBucket, Storage: nats.MemoryStorage})
	require.NoError(t, err)

	listed, err := config.ParseNATSServices("edge-session/" + edgeBoundMachine + "/*=" + edgeBoundAccount)
	require.NoError(t, err)
	settings := serviceSettings(t, url, keys)
	settings.Services = listed
	decisions := &edgeDecisions{}
	startServiceWith(t, settings, Deps{
		ServiceToken: readUnsignedToken,
		AgentTokens: agenttoken.New(agenttoken.Options{
			DispatchURL: dispatch.server.URL, HTTPClient: dispatch.server.Client(), Clock: clock.Real(),
		}),
		EdgeSessionLife: edgeBoundLife,
		Metrics:         NewMetrics(metrics.New()),
	}, decisions.wrap(Decide))

	errs := &serverErrors{}
	edge, err := nats.Connect(url, natscred.EdgeSession(session, token, hourLong(edgeBoundAccount)),
		nats.ErrorHandler(errs.handle), nats.Timeout(5*time.Second), nats.MaxReconnects(-1), nats.ReconnectWait(100*time.Millisecond))
	require.NoError(t, err, "the hub refused the edge connection of session %s:\n%s", session, server.Log())
	t.Cleanup(edge.Close)
	cid, err := edge.GetClientID()
	require.NoError(t, err)
	require.Equal(t, "edge-session/"+edgeBoundMachine+"/"+session, authorizedUser(t, server, cid))

	own := bus.EdgeDeliverSubject(tokenID, session)
	t.Run("its grant names no project", func(t *testing.T) {
		granted := decisions.of(token)
		require.NotEmpty(t, granted, "no decision admitted the edge connection of session %s", session)
		want, err := natsgrant.EdgeSession(tokenID, session)
		require.NoError(t, err)
		for _, decision := range granted {
			require.Equal(t, want, decision.Grant)
			for _, entry := range slices.Concat(decision.Grant.Publish, decision.Grant.Subscribe) {
				require.False(t, natsserver.SubjectsCollide(entry, "private.>"), "the grant's entry %q reaches a private subject", entry)
				if entry != own {
					require.False(t, natsserver.SubjectsCollide(entry, "notifications.>"), "the grant's entry %q reaches a notification subject", entry)
				}
			}
		}
	})

	t.Run("it receives its own session's frame", func(t *testing.T) {
		frames, err := edge.SubscribeSync(own)
		require.NoError(t, err)
		require.NoError(t, edge.Flush())
		require.NoError(t, admin.Publish(own, []byte("a frame of "+session)))
		require.NoError(t, admin.Flush())
		frame, err := frames.NextMsg(5 * time.Second)
		require.NoError(t, err, "the edge connection received no frame on %s:\n%s", own, errs.String())
		require.Equal(t, "a frame of "+session, string(frame.Data))
	})

	t.Run("the server refuses every other subscribe", func(t *testing.T) {
		for _, subject := range []string{
			"private.>",
			"notifications.>",
			nats.InboxPrefix + ">",
			bus.EdgeDeliverSubject(tokenID, "ses_other"),
			bus.EdgeDeliverSubject("tok-other", session),
			bus.DeliverSubject(session),
		} {
			_, err := edge.SubscribeSync(subject)
			require.NoError(t, err)
			require.NoError(t, edge.Flush())
			awaitEdgeRefusal(t, errs, `Permissions Violation for Subscription to "`+subject+`"`, "the edge connection's subscribe to "+subject)
		}
	})

	t.Run("the server refuses every project publish and every stream and bucket call", func(t *testing.T) {
		key := "$KV." + bus.SessionBucket + "." + session
		for _, subject := range []string{
			"notifications.role." + project + ".reviewer",
			"private." + project + ".notifications.role." + project + ".reviewer",
			"$JS.API.INFO",
			"$JS.API.STREAM.NAMES",
			"$JS.API.STREAM.INFO." + bus.Stream,
			"$JS.API.STREAM.MSG.GET." + bus.Stream,
			"$JS.API.CONSUMER.CREATE." + bus.Stream + ".s-" + session,
			"$JS.API.CONSUMER.MSG.NEXT." + bus.Stream + ".s-" + session,
			"$JS.API.STREAM.INFO.KV_" + bus.SessionBucket,
			"$JS.API.DIRECT.GET.KV_" + bus.SessionBucket + "." + key,
			key,
		} {
			require.NoError(t, edge.Publish(subject, []byte("{}")))
			require.NoError(t, edge.Flush())
			awaitEdgeRefusal(t, errs, `Permissions Violation for Publish to "`+subject+`"`, "the edge connection's publish to "+subject)
		}
		_, err := sessions.Get(session)
		require.ErrorIs(t, err, nats.ErrKeyNotFound, "the edge connection's write of %s landed in the session bucket", key)
	})
}
