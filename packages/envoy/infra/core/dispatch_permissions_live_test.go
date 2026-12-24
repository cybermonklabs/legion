//go:build natslive

package core_test

import (
	"context"
	"encoding/base64"
	"encoding/json"
	"fmt"
	"io"
	"net/http"
	"net/http/cookiejar"
	"net/http/httptest"
	"os/exec"
	"path/filepath"
	"slices"
	"strconv"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/gorilla/websocket"
	natsgo "github.com/nats-io/nats.go"
	"github.com/stretchr/testify/require"

	"github.com/sjawhar/envoy/infra/core"
	"github.com/sjawhar/envoy/internal/bus"
	"github.com/sjawhar/envoy/internal/bus/bustest"
	"github.com/sjawhar/envoy/internal/cmdtest"
	"github.com/sjawhar/envoy/internal/contracts"
	"github.com/sjawhar/envoy/internal/dispatch/delivery"
	"github.com/sjawhar/envoy/internal/dispatch/model"
	"github.com/sjawhar/envoy/internal/dispatch/store"
	"github.com/sjawhar/envoy/internal/githubtest"
	"github.com/sjawhar/envoy/internal/testnats"
	"github.com/sjawhar/envoy/internal/testpg"
	"github.com/sjawhar/envoy/internal/testwait"
	"github.com/sjawhar/envoy/testnatsstream"
)

const (
	dispatchMachineID = "example-dispatch"
	dispatchSessionID = "00000000-0000-4000-8000-000000000001"
	dispatchToken     = "example-agent-token"
	// dispatchPerson is the person these proofs sign in as: the project they create names them
	// as its default assignee, and the agent stream is watched as them.
	dispatchPerson = "alice@example.com"
	// testClientMachineID is the machine of the live test's own NATS user, which holds a host's
	// grant for it (testClientPermissions): a machine of its own, so no durable or bucket that
	// grant names is Dispatch's.
	testClientMachineID = "example-test-client"
	// dispatchSessionUser is the NATS user of the session the agent stream checks play, holding
	// SessionPermissions alone, as a deployment's sessions hold it.
	dispatchSessionUser = "example-session"
	// deliveryCreate is the delivery durable's consumer create, the permission the negative control
	// removes: the durable has several filter subjects, so its create names none in its subject.
	deliveryCreate = "$JS.API.CONSUMER.CREATE.ENVOY_NOTIFICATIONS.delivery-events"
	// The fallback uses one filter, which the create subject names.
	deliveryFallbackCreateGrant = deliveryCreate + ".>"
	deliveryFallbackCreate      = deliveryCreate + ".notifications.github.>"
	// refusedPassesStarved is how many refused creates of the events intake's durable, usually one
	// per pass and passes durableBindInterval (2 s) apart, the server may log while an intake the
	// grant allows still has not bound its durable beside it. Counted from the intakes' start, 20 of
	// them is about 40 s at their fastest pace, the least this row gave the job intake when it
	// measured seconds (a 20 s absence check and then a 20 s wait). That row caught one lease held
	// over both durables, under which the refused intake kept the job intake from ever binding; a
	// starved intake never binds, so any count catches that.
	refusedPassesStarved = 20
	// refusedPassesMissing is how many refused fallback creates requireConsumerMissing waits for
	// while checking that the delivery durable remains absent.
	refusedPassesMissing = 3
)

func TestDispatchPermissionsOnRealServers(t *testing.T) {
	t.Parallel()
	dispatch := buildEnvoyCommand(t, "dispatch")
	for _, image := range testnats.Images {
		t.Run(image.Name, func(t *testing.T) {
			t.Parallel()
			t.Run("envoy-dispatch needs no refused permission", func(t *testing.T) {
				t.Parallel()
				live := startLiveDispatch(t, dispatch, image.Ref, core.DispatchPermissions(dispatchMachineID))

				requireConsumerPushBound(t, live.js, bus.DispatchDeliveryDurable)
				requireConsumerPushBound(t, live.js, bus.DispatchJobDurable)
				requireConsumerPushBound(t, live.js, bus.DispatchLegionStateDurable)
				requireDurablesAcknowledge(t, live.js)
				requireIssueEventPublished(t, live.process, live.conn, live.port)
				requireCommentQuietPublished(t, live.process, live.conn, live.port)
				requireAgentStreamRelayed(t, live.sessionConn, live.port)
				requireWebhookRedeliveryBucket(t, bustest.HeldClient(t, live.uri, bus.WithEnvironment(testnats.SeedOnly(live.clientSeed))), live.process, live.github)

				// The server refused the session nothing: SessionPermissions holds the control
				// subject it subscribed, the frame it published and the inbox it answered the
				// replay on, and that frame came back through Dispatch, so a violation for any of
				// them would have arrived by now.
				select {
				case err := <-live.sessionErrs:
					require.NoError(t, err, "the server refused the session a call SessionPermissions holds")
				default:
				}

				// Dispatch's grant, built on the listener's, publishes every notification topic: a
				// team topic it publishes over core NATS reaches a reader whose grant subscribes
				// that family, the test client's host user, with no violation. No session is that
				// reader: SessionPermissions subscribes a session's own relay subject alone, and
				// the listener that relays its consumer is what carries it such a topic.
				adhoc, err := live.conn.SubscribeSync("notifications.team.>")
				require.NoError(t, err)
				require.NoError(t, live.conn.FlushWithContext(testnats.Context(t)))
				require.NoError(t, live.dispatchConn.Publish("notifications.team.deploy-squad", []byte("example ad-hoc message")))
				require.NoError(t, live.dispatchConn.FlushWithContext(testnats.Context(t)))
				team, err := adhoc.NextMsgWithContext(testwait.Context(t))
				require.NoError(t, err, "the ad-hoc publish under Dispatch's grant reached nobody")
				require.Equal(t, "notifications.team.deploy-squad", team.Subject)
				require.NoError(t, adhoc.Unsubscribe())

				// Dispatch's own user holds no session entry: it is a direct publish to a session's
				// frames that is refused. (A delivery-events consumer it creates can still deliver
				// any payload onto them, and its _INBOX.> subscription receives every reply on the
				// server, so the refusal narrows nothing of the seed's reach.)
				frames := contracts.AgentStreamFramesSubject(dispatchSessionID)
				require.NoError(t, live.dispatchConn.Publish(frames, []byte(`{"v":1,"kind":"message","seq":2}`)))
				requireViolation(t, live.dispatchConn, live.dispatchErrs, `Publish to "`+frames+`"`)

				// Every allowed operation came first, so the two expected refusals are the only
				// violations the server logged: the frames publish above and the test client's canary.
				require.NoError(t, live.conn.Publish("outside.example", nil))
				requireViolation(t, live.conn, live.errs, `Publish to "outside.example"`)
				expected := []string{frames, "outside.example"}
				violationsOnceLogged(t, live.server, frames)
				for _, violation := range violationsOnceLogged(t, live.server, "outside.example") {
					require.Contains(t, expected, violation[2], "the server refused what a grant needs: %s", violation[0])
				}
			})
			t.Run("without the delivery consumer create Dispatch leaves only that intake unbound", func(t *testing.T) {
				t.Parallel()
				grant := core.DispatchPermissions(dispatchMachineID)
				before := len(grant.Publish.Allow)
				grant.Publish.Allow = slices.DeleteFunc(grant.Publish.Allow, func(subject string) bool {
					return subject == deliveryCreate || subject == deliveryFallbackCreateGrant
				})
				require.Len(t, grant.Publish.Allow, before-2, "the grant must hold both delivery create permissions")
				live := startLiveDispatch(t, dispatch, image.Ref, grant)

				// Count fallback refusals rather than the first multi-filter refusal: after
				// that refusal the intake retries with the single-filter config.
				requireBoundBesideRefusals(t, live, bus.DispatchJobDurable, deliveryFallbackCreate)
				requireBoundBesideRefusals(t, live, bus.DispatchLegionStateDurable, deliveryFallbackCreate)
				requireConsumerMissing(t, live, bus.DispatchDeliveryDurable, deliveryFallbackCreate)
				// Both removed creates are refused, this build's config first and then the
				// fallback's, and nothing else is: violationsOnceLogged returns every violation
				// logged, so each one may name either create.
				refused := [][]string{{"Publish", deliveryCreate}, {"Publish", deliveryFallbackCreate}}
				violationsOnceLogged(t, live.server, deliveryCreate)
				for _, violation := range violationsOnceLogged(t, live.server, deliveryFallbackCreate) {
					require.Contains(t, refused, violation[1:], "the server refused something else: %s", violation[0])
				}
				require.Contains(t, live.process.Output.String(), "dispatch delivery: create NATS consumer")
			})
		})
	}
}

// liveDispatch is one envoy-dispatch process started under a grant: the NATS server holding three
// users, Dispatch's (the grant), the test client's (testClientPermissions) and the session's
// (core.SessionPermissions), the fake GitHub App API behind Dispatch, the test client's
// connection, the session's, and a connection as Dispatch's own user for the checks of that grant
// itself.
type liveDispatch struct {
	server  natsServer
	github  *dispatchGitHub
	process *cmdtest.Process
	port    int
	// uri is the server's client URL, and clientSeed the test client's seed, for a bus client of
	// that user a check opens itself (requireWebhookRedeliveryBucket).
	uri        string
	clientSeed string
	// conn is the test client's connection: a host user, so no check leans on Dispatch's grant,
	// and every notification topic the checks read is an entry that user holds itself.
	conn *natsgo.Conn
	errs <-chan error
	js   natsgo.JetStreamContext
	// sessionConn is a connection as the session the agent stream checks play, holding
	// SessionPermissions alone, and sessionErrs the errors the server sent it: the checks read
	// them to prove the server refused that session nothing.
	sessionConn *natsgo.Conn
	sessionErrs <-chan error
	// dispatchConn is a connection as Dispatch's own user.
	dispatchConn *natsgo.Conn
	dispatchErrs <-chan error
}

// startLiveDispatch starts a NATS server and provisions the notification stream as the listener.
// It seeds the delivery settings in a fresh Postgres, starts envoy-dispatch against both, waits
// for it to answer healthy, and connects the test client as its own user, the session as its own,
// and a second connection as Dispatch's.
func startLiveDispatch(t *testing.T, binary, image string, grant core.Permissions) liveDispatch {
	t.Helper()
	seeds, server, uri := startDispatchServer(t, image, grant)
	bustest.ProvisionStream(t, []string{uri}, testnatsstream.Settings{
		Environment: testnats.SeedOnly(seeds.listener),
	})
	databaseURL := testpg.URL(t)
	seedDispatchDeliverySettings(t, databaseURL)
	github := newDispatchGitHub(t)
	process, port := startDispatch(t, binary, databaseURL, uri, seeds.dispatch, github.server.URL)
	requireHealthy(t, process, port, dispatchHealthy)
	conn, errs := connect(t, uri, seeds.client)
	js, err := conn.JetStream(testnats.MaxWait(t))
	require.NoError(t, err)
	sessionConn, sessionErrs := connect(t, uri, seeds.session)
	dispatchConn, dispatchErrs := connect(t, uri, seeds.dispatch)
	return liveDispatch{server: server, github: github, process: process, port: port, uri: uri, clientSeed: seeds.client,
		conn: conn, errs: errs, js: js, sessionConn: sessionConn, sessionErrs: sessionErrs,
		dispatchConn: dispatchConn, dispatchErrs: dispatchErrs}
}

// dispatchSeeds are the nkey seeds of the four users the live server holds.
type dispatchSeeds struct{ dispatch, client, session, listener string }

<<<<<<< 2e76f7cbe5866f3c910b1876746a3d1944d73517
// startDispatchServer runs image with separate users for Dispatch, the test client, the session
// and the listener. Only the listener's user provisions the notification stream. It returns the
// four seeds, the server and its client URL.
||||||| 850fcf21ea2d00c55996860cfb79392f4815eafd
// startDispatchServer runs image with three users: Dispatch's, holding grant with its seed, the
// test client's, holding testClientPermissions with a seed of its own, and the session's, holding
// SessionPermissions with a third, as a session on a deployment holds it. It returns the three
// seeds, the server and its client URL.
=======
// startDispatchServer runs image with three users: Dispatch's, holding grant with its seed, the
// test client's, holding testClientPermissions with a seed of its own, and the session's, holding
// SessionPermissions with a third, as a session on a deployment holds it; beside them the operator,
// who applies the topology before Dispatch starts (provisionAsOperator), since Dispatch's grant
// makes no stream and no bucket. It returns the three seeds, the server and its client URL.
>>>>>>> a6dc94981516ef2b8a52e8b88e390d9e72322551
func startDispatchServer(t *testing.T, image string, grant core.Permissions) (dispatchSeeds, natsServer, string) {
	t.Helper()
	dispatchSeed, dispatchKey := testnats.User(t)
	clientSeed, clientKey := testnats.User(t)
	sessionSeed, sessionKey := testnats.User(t)
	operatorSeed, operator := liveOperator(t)
	client, session := testClientPermissions(), core.SessionPermissions()
	const listenerMachineID = "example-dispatch-test-listener"
	listenerSeed, listenerKey := testnats.User(t)
	listener := core.ListenerPermissions(listenerMachineID)
	config, err := core.Authorization{Users: []core.User{
		{Name: dispatchMachineID, NKey: dispatchKey, Publish: &grant.Publish, Subscribe: &grant.Subscribe, HasSeed: true},
		{Name: testClientMachineID, NKey: clientKey, Publish: &client.Publish, Subscribe: &client.Subscribe, HasSeed: true},
		{Name: dispatchSessionUser, NKey: sessionKey, Publish: &session.Publish, Subscribe: &session.Subscribe, HasSeed: true},
<<<<<<< 2e76f7cbe5866f3c910b1876746a3d1944d73517
		{Name: listenerMachineID, NKey: listenerKey, Publish: &listener.Publish, Subscribe: &listener.Subscribe, HasSeed: true},
||||||| 850fcf21ea2d00c55996860cfb79392f4815eafd
=======
		operator,
>>>>>>> a6dc94981516ef2b8a52e8b88e390d9e72322551
	}}.Render(nil)
	require.NoError(t, err)
	server, uri := testnats.StartImageConfig(t, image, config, hubServerArgs, false)
<<<<<<< 2e76f7cbe5866f3c910b1876746a3d1944d73517
	return dispatchSeeds{dispatch: dispatchSeed, client: clientSeed, session: sessionSeed, listener: listenerSeed}, server, uri
||||||| 850fcf21ea2d00c55996860cfb79392f4815eafd
	return dispatchSeeds{dispatch: dispatchSeed, client: clientSeed, session: sessionSeed}, server, uri
=======
	provisionAsOperator(t, uri, operatorSeed)
	return dispatchSeeds{dispatch: dispatchSeed, client: clientSeed, session: sessionSeed}, server, uri
>>>>>>> a6dc94981516ef2b8a52e8b88e390d9e72322551
}

// testClientPermissions is the grant of the live test's own NATS user: HostPermissions for a
// machine of its own, the set of a host's one user, which holds every notification topic
// (bus.NotificationTopicPrefix) and the reply inboxes its JetStream requests answer on. The
// topics its checks read — an issue's events, an issue's comment.created, the team topic — are
// that set's to subscribe and no session's: SessionPermissions subscribes a session's own relay
// subject alone, and a session is carried such a topic by the listener that relays its consumer,
// which is no part of what envoy-dispatch's grant must hold. A host user holds no
// session-consumer call either, so the Dispatch durables' consumer info below is this reader's
// own entry and it can create or delete none of the consumers it inspects. Added to the host's
// set are the exact calls its checks make, so it leans on nothing of Dispatch's grant: each
// Dispatch durable's consumer info and the redelivery bucket's reads, writes and watch — not the
// bucket's create or the update that raises its copies, which no serving grant holds: the topology
// makes the bucket (provisionAsOperator). It also
// plays the listener that receives GitHub's webhook, since requireDurablesAcknowledge publishes a
// GitHub event, so GitHub's lane is taken off the host set's publish deny.
func testClientPermissions() core.Permissions {
	client := core.HostPermissions(testClientMachineID)
	client.Publish.Deny = slices.DeleteFunc(client.Publish.Deny, func(lane string) bool { return lane == contracts.GithubTopicPrefix+">" })
	redelivery := "KV_" + bus.WebhookRedeliveryBucket
	client.Publish.Allow = append(client.Publish.Allow,
		"$JS.API.CONSUMER.INFO."+bus.Stream+"."+bus.DispatchDeliveryDurable,
		"$JS.API.CONSUMER.INFO."+bus.Stream+"."+bus.DispatchJobDurable,
		"$JS.API.CONSUMER.INFO."+bus.Stream+"."+bus.DispatchLegionStateDurable,
		"$JS.API.STREAM.INFO."+redelivery,
		"$JS.API.DIRECT.GET."+redelivery+".>",
		"$JS.API.STREAM.MSG.GET."+redelivery,
		"$KV."+bus.WebhookRedeliveryBucket+".>",
		"$JS.API.CONSUMER.CREATE."+redelivery+".>",
		"$JS.API.CONSUMER.DELETE."+redelivery+".>",
		"$JS.FC."+redelivery+".>",
	)
	return client
}

func seedDispatchDeliverySettings(t *testing.T, databaseURL string) {
	t.Helper()
	database, err := store.Open(t.Context(), databaseURL)
	require.NoError(t, err)
	defer database.Pool.Close()
	require.NoError(t, database.Migrate(t.Context()))
	_, err = delivery.PutSettings(t.Context(), database.Pool, delivery.DeliverySettings{
		DeployRepo:           "acme/widgets",
		DeployWorkflowPath:   ".github/workflows/deploy.yml",
		ProductionJobNames:   []string{"release"},
		PRChecksWorkflowPath: ".github/workflows/pr-checks.yml",
		PopulationAuthors:    []string{"octocat"},
	}, model.Actor{Kind: "system", ID: "dispatch-permissions-test"})
	require.NoError(t, err)
}

// startDispatch runs the Dispatch binary against databaseURL and natsURL on a held loopback port,
// which it inherits as DISPATCH_LISTEN_FD, so no other program can take the port before it serves,
// and returns it with its port. DISPATCH_PORT and DISPATCH_SERVER_URL name the same port, and
// Dispatch checks DISPATCH_PORT and DISPATCH_LISTEN_HOST against the socket.
func startDispatch(t *testing.T, binary, databaseURL, natsURL, seed, githubURL string) (*cmdtest.Process, int) {
	t.Helper()
	home := t.TempDir()
	held := cmdtest.HoldPort(t)
	_, pemText := githubtest.Key(t)
	cmd := exec.Command(binary)
	cmd.Dir = home
	cmd.Env = []string{
		"DATABASE_URL=" + databaseURL,
		"DISPATCH_AGENT_TOKEN=" + dispatchToken,
		"DISPATCH_DEV_SIGNIN=1",
		"DISPATCH_INSECURE_COOKIE=1",
		"DISPATCH_LISTEN_HOST=127.0.0.1",
		"DISPATCH_PORT=" + strconv.Itoa(held.Port),
		"DISPATCH_SERVER_URL=" + dispatchURL(held.Port, ""),
		"NATS_URLS=" + natsURL,
		core.EnvNATSSeed + "=" + seed,
		"DISPATCH_APP_CLIENT_ID=Iv1.e2efake",
		"DISPATCH_APP_PEM_B64=" + base64.StdEncoding.EncodeToString([]byte(pemText)),
		"DISPATCH_GITHUB_API_BASE=" + githubURL,
		"DISPATCH_WEB_DIST=" + home,
		"HOME=" + home,
		"XDG_CONFIG_HOME=" + filepath.Join(home, "config"),
	}
	held.Pass(cmd, "DISPATCH_LISTEN_FD")
	return cmdtest.Start(t, "Dispatch", cmd), held.Port
}

// dispatchHealthy is the answer Dispatch's /healthz gives once its schema is migrated.
func dispatchHealthy(status int, body string) bool {
	return status == http.StatusOK && strings.Contains(body, `"schema_version":`)
}

// requireConsumerPushBound waits for the durable to exist with a push subscriber bound. The wait
// and each read end at the test's deadline (testwait.Until, testnats.Context): how long Dispatch
// takes to bind it on a loaded machine is not what the test measures.
func requireConsumerPushBound(t *testing.T, js natsgo.JetStreamContext, durable string) {
	t.Helper()
	ctx := testnats.Context(t)
	testwait.Until(t, fmt.Sprintf("consumer %s to be push-bound", durable), func() (string, bool) {
		info, err := js.ConsumerInfo(bus.Stream, durable, natsgo.Context(ctx))
		if err != nil {
			return fmt.Sprintf("err=%v", err), false
		}
		return fmt.Sprintf("push_bound=%v", info.PushBound), info.PushBound
	})
}

// requireBoundBesideRefusals waits for durable to be push-bound while the server refuses
// Dispatch's create of the events intake's durable (refused), and fails once the server has
// logged more than refusedPassesStarved of those refusals with durable still unbound. Each refusal
// is one refused create, usually one per pass of the events intake, passes durableBindInterval
// (2 s) apart (internal/dispatch/delivery), so the bound is in passes of the intake that could
// starve this one, as one lease held over both durables once did. The refusals are counted before
// the read, so a failure means the durable was unbound after that many. Each read waits on the
// test's deadline (testnats.Context, testwait.Context).
func requireBoundBesideRefusals(t *testing.T, live liveDispatch, durable, refused string) {
	t.Helper()
	reads, logs := testnats.Context(t), testwait.Context(t)
	bound := testwait.Until(t, fmt.Sprintf("consumer %s to be push-bound beside the refused %s", durable, refused), func() (string, bool) {
		passes := refusalsLogged(t, logs, live.server, refused)
		info, err := live.js.ConsumerInfo(bus.Stream, durable, natsgo.Context(reads))
		if err == nil && info.PushBound {
			return fmt.Sprintf("consumer %s push-bound with %d refused creates of the events intake logged", durable, passes), true
		}
		if passes > refusedPassesStarved {
			t.Fatalf("consumer %s is still not push-bound after %d refused creates of the events intake (%s): the refused intake starves it\n%s",
				durable, passes, refused, live.process.Output.String())
		}
		return fmt.Sprintf("push_bound=false (err=%v) after %d refused creates", err, passes), false
	})
	t.Log(bound)
}

// requireConsumerMissing reads durable at each look until the server has logged
// refusedPassesMissing refusals of its create (refused), and fails at the first read that finds it:
// a grant that let the create through fails here at once, not at the test's deadline while the
// refusals it waits for never come. The refusals are counted before each read, so the last read
// comes after refusedPassesMissing of them. Each read waits on the test's deadline
// (testnats.Context, testwait.Context).
func requireConsumerMissing(t *testing.T, live liveDispatch, durable, refused string) {
	t.Helper()
	reads, logs := testnats.Context(t), testwait.Context(t)
	testwait.Until(t, fmt.Sprintf("%d refused creates of %s (%s)", refusedPassesMissing, durable, refused), func() (int, bool) {
		passes := refusalsLogged(t, logs, live.server, refused)
		_, err := live.js.ConsumerInfo(bus.Stream, durable, natsgo.Context(reads))
		require.ErrorIs(t, err, natsgo.ErrConsumerNotFound,
			"consumer %s was created despite its missing permission, or its read failed, after %d refused creates", durable, passes)
		return passes, passes >= refusedPassesMissing
	})
}

// refusalsLogged is how many permissions violations naming subject the server has logged so far.
func refusalsLogged(t *testing.T, ctx context.Context, server natsServer, subject string) int {
	t.Helper()
	count := 0
	for _, v := range serverViolation.FindAllStringSubmatch(serverLog(t, ctx, server), -1) {
		if v[2] == subject {
			count++
		}
	}
	return count
}

// requireDurablesAcknowledge publishes one message that both delivery durables' filters match,
// and one on a Legion daemon's state lane that the Legion state durable's filter matches, and
// waits until each durable has acknowledged the message it takes: envelopes that do not decode,
// which the delivery intake acknowledges without calling GitHub, the job intake acknowledges on
// receipt, and the Legion state intake acknowledges once it has logged that it could not decode
// it. So each durable's $JS.ACK grant is exercised, and a missing one leaves its message pending.
// The publishes, the waits and each read end at the test's deadline (testnats.Context,
// testwait.Until).
func requireDurablesAcknowledge(t *testing.T, js natsgo.JetStreamContext) {
	t.Helper()
	ctx := testnats.Context(t)
	jobAck, err := js.Publish("notifications.github.acme.widgets.job.1.completed", []byte("not an envelope"), natsgo.Context(ctx))
	require.NoError(t, err)
	stateAck, err := js.Publish(contracts.LegionStateSubject("example"), []byte("not an envelope"), natsgo.Context(ctx))
	require.NoError(t, err)
	for durable, sequence := range map[string]uint64{
		bus.DispatchDeliveryDurable:    jobAck.Sequence,
		bus.DispatchJobDurable:         jobAck.Sequence,
		bus.DispatchLegionStateDurable: stateAck.Sequence,
	} {
		testwait.Until(t, fmt.Sprintf("consumer %s to acknowledge stream sequence %d", durable, sequence), func() (string, bool) {
			info, err := js.ConsumerInfo(bus.Stream, durable, natsgo.Context(ctx))
			if err != nil {
				return fmt.Sprintf("err=%v", err), false
			}
			return fmt.Sprintf("ack_floor=%d num_ack_pending=%d", info.AckFloor.Stream, info.NumAckPending),
				info.AckFloor.Stream >= sequence && info.NumAckPending == 0
		})
	}
}

func requireIssueEventPublished(t *testing.T, process *cmdtest.Process, conn *natsgo.Conn, port int) {
	t.Helper()
	subscription, err := conn.SubscribeSync("notifications.dispatch.issue.>")
	require.NoError(t, err)
	require.NoError(t, conn.FlushWithContext(testnats.Context(t)))
	// Every project names the person its unowned work lands on, and the bearer these writes use
	// acts for nobody, so the create names one itself; the login must be somebody who has signed
	// in (internal/dispatch/api/projects.go, allowedLogin), which the dev sign-in records.
	signInDispatchPerson(t, port)
	postDispatchJSON(t, port, "/api/v1/projects", `{"key":"ACME","name":"Acme","default_assignee":"`+dispatchPerson+`","actor":{"kind":"session","id":"`+dispatchSessionID+`"}}`)
	postDispatchJSON(t, port, "/api/v1/issues", `{"project":"ACME","title":"example","actor":{"kind":"session","id":"`+dispatchSessionID+`"}}`)
	envelope, _ := nextEnvelope(t, process, subscription)
	require.True(t, strings.HasSuffix(envelope.Topic, ".issue.created"), "event topic %q", envelope.Topic)
}

// signInDispatchPerson signs dispatchPerson in through Dispatch's dev sign-in route, which
// records them as somebody who has signed in, and answers the jar holding their session cookie.
func signInDispatchPerson(t *testing.T, port int) http.CookieJar {
	t.Helper()
	jar, err := cookiejar.New(nil)
	require.NoError(t, err)
	human := &http.Client{
		Jar: jar,
		CheckRedirect: func(_ *http.Request, _ []*http.Request) error {
			return http.ErrUseLastResponse
		},
	}
	signin, err := http.NewRequestWithContext(testwait.Context(t), http.MethodGet, dispatchURL(port, "/auth/_dev/signin?login="+dispatchPerson), nil)
	require.NoError(t, err)
	response, err := human.Do(signin)
	require.NoError(t, err)
	defer response.Body.Close()
	require.Equal(t, http.StatusFound, response.StatusCode)
	return jar
}

// requireCommentQuietPublished proves what a session subscribed to an issue is there for: a
// comment an agent writes through Dispatch's HTTP API is published on that issue's own
// comment.created subject, read here by the test client's host user, since a session subscribes
// to no notification topic and takes the frame from the listener that relays its consumer, and
// the frame says in a field of its own, quiet, that it is not quiet. The actor is a session, not
// a person, which is the case a reader judging the frame by notify drops: notify is false for
// every actor that is not a person, so such a reader shows a session its peers' silence on the
// issue it watches. The
// payload is read as raw JSON so a frame carrying no quiet at all fails here; decoded into a
// bool, a missing field would read as false and the check would pass on the frames that keep the
// stored 72 hours quiet. The create is forced because its title shares "example", the only word
// of the title requireIssueEventPublished created, so the title-overlap check
// (duplicateCandidates) would refuse it 409 POSSIBLE_DUPLICATE; what is under test here is the
// published frame, not duplicate detection.
func requireCommentQuietPublished(t *testing.T, process *cmdtest.Process, conn *natsgo.Conn, port int) {
	t.Helper()
	actor := `"actor":{"kind":"session","id":"` + dispatchSessionID + `"}`
	answer := postDispatchJSON(t, port, "/api/v1/issues", `{"project":"ACME","title":"quiet example","force":true,`+actor+`}`)
	var created struct {
		Key string `json:"key"`
	}
	require.NoError(t, json.Unmarshal(answer, &created))
	require.NotEmpty(t, created.Key, "Dispatch named no issue key: %s", answer)

	topic := "notifications.dispatch.issue." + created.Key + ".comment.created"
	subscription, err := conn.SubscribeSync(topic)
	require.NoError(t, err)
	t.Cleanup(func() { _ = subscription.Unsubscribe() })
	require.NoError(t, conn.FlushWithContext(testnats.Context(t)))
	postDispatchJSON(t, port, "/api/v1/issues/"+created.Key+"/comments", `{"body":"example comment",`+actor+`}`)

	envelope, _ := nextEnvelope(t, process, subscription)
	require.Equal(t, topic, envelope.Topic)
	var payload map[string]json.RawMessage
	require.NoError(t, json.Unmarshal([]byte(envelope.Payload), &payload))
	require.Contains(t, payload, "actor", "the comment frame names no actor: %s", envelope.Payload)
	var wrote model.Actor
	require.NoError(t, json.Unmarshal(payload["actor"], &wrote))
	require.Equal(t, model.Actor{Kind: "session", ID: dispatchSessionID}, wrote)
	require.Contains(t, payload, "quiet", "the comment frame carries no quiet field: %s", envelope.Payload)
	var quiet bool
	require.NoError(t, json.Unmarshal(payload["quiet"], &quiet))
	require.False(t, quiet, "an agent's comment on an issue was published quiet: %s", envelope.Payload)
}

// requireAgentStreamRelayed signs a person in and watches the session's conversation through an
// agent view on Dispatch's live socket: Dispatch tells the session a viewer is attached and asks
// for its replay on the session's control subject, which its grant publishes, and relays the frame
// the session publishes, which its grant subscribes. session is the session's own connection,
// holding SessionPermissions alone: the control subject it subscribes, the frame it publishes and
// the reply inbox it answers the replay on are every entry of that set beside the relay subject,
// so this is the reach a session really has.
func requireAgentStreamRelayed(t *testing.T, session *natsgo.Conn, port int) {
	t.Helper()
	control, err := session.SubscribeSync(contracts.AgentStreamControlSubject(dispatchSessionID))
	require.NoError(t, err)
	t.Cleanup(func() { _ = control.Unsubscribe() })
	require.NoError(t, session.FlushWithContext(testnats.Context(t)))

	jar := signInDispatchPerson(t, port)

	// The handshake, every read and write of the socket and each control message wait until the
	// test's deadline: how fast Dispatch answers on a loaded machine is not what this measures.
	ctx := testwait.Context(t)
	dialer := websocket.Dialer{Jar: jar}
	socket, _, err := dialer.DialContext(ctx, "ws://127.0.0.1:"+strconv.Itoa(port)+"/ws/live?"+contracts.LiveSocketWebBuildParam+"=dev", nil)
	require.NoError(t, err)
	t.Cleanup(func() { _ = socket.Close() })
	if deadline, bounded := testwait.GiveUpAt(t); bounded {
		require.NoError(t, socket.SetReadDeadline(deadline))
		require.NoError(t, socket.SetWriteDeadline(deadline))
	}
	require.NoError(t, socket.WriteJSON(map[string]any{
		"type": "subscribe", "sub": "agent", "view": map[string]string{"kind": "agent", "session_id": dispatchSessionID},
	}))

	watch, err := control.NextMsgWithContext(ctx)
	require.NoError(t, err, "Dispatch sent no agent stream control message")
	require.Equal(t, `{"v":1,"type":"watch"}`, string(watch.Data))
	replay, err := control.NextMsgWithContext(ctx)
	require.NoError(t, err, "Dispatch sent no agent stream control message")
	require.Equal(t, `{"v":1,"type":"replay"}`, string(replay.Data))
	require.NoError(t, replay.Respond(nil))
	requireAgentFrame(t, socket, "responder", `{"v":1,"responding":true}`)

	frame := `{"v":1,"kind":"message","seq":1}`
	require.NoError(t, session.Publish(contracts.AgentStreamFramesSubject(dispatchSessionID), []byte(frame)))
	require.NoError(t, session.FlushWithContext(testnats.Context(t)))
	requireAgentFrame(t, socket, "frame", frame)
}

// requireAgentFrame reads the live socket past its heartbeats to the agent view's next frame, which
// must be named event and carry data. Its reads take the socket's read deadline, which
// requireAgentStreamRelayed sets at the test's give-up.
func requireAgentFrame(t *testing.T, socket *websocket.Conn, event, data string) {
	t.Helper()
	for {
		var frame struct {
			Type  string          `json:"type"`
			Sub   string          `json:"sub"`
			Event string          `json:"event"`
			Data  json.RawMessage `json:"data"`
		}
		require.NoError(t, socket.ReadJSON(&frame))
		if frame.Type == "heartbeat" {
			continue
		}
		require.Equal(t, "agent", frame.Type, "the live socket sent a %s frame, want the agent view's %s", frame.Type, event)
		require.Equal(t, "agent", frame.Sub)
		require.Equal(t, event, frame.Event)
		require.Equal(t, data, string(frame.Data))
		return
	}
}

// requireWebhookRedeliveryBucket checks the redelivery bucket Dispatch opened takes a write, a read
// and a watch through the jetstream handle, the watch Dispatch's sweep scans its records with. The
// handle is opened on client, a held bus client (bustest.HeldClient), so every wait of it ends at
// the test's give-up.
func requireWebhookRedeliveryBucket(t *testing.T, client *bus.Client, process *cmdtest.Process, github *dispatchGitHub) {
	t.Helper()
	process.WaitForOutput(t, "dispatch: redelivering the GitHub App webhook's failed deliveries")
	github.requireCalled(t, "GET /app/hook/deliveries")
	ctx := testwait.Context(t)
	js, err := client.Connection().JetStream(testnats.MaxWait(t))
	require.NoError(t, err)
	kv, err := bus.OpenKeyValue(ctx, client.Connection(), js, bus.WebhookRedeliveryBucket)
	require.NoError(t, err)
	_, err = kv.Put("test", []byte("value"))
	require.NoError(t, err)
	entry, err := kv.Get("test")
	require.NoError(t, err)
	require.Equal(t, []byte("value"), entry.Value())
	watchCtx, cancel := context.WithCancel(ctx)
	watch, err := kv.WatchKeys(watchCtx, "test")
	if err != nil {
		cancel()
	}
	require.NoError(t, err)
	t.Cleanup(func() {
		_ = watch.Stop()
		cancel()
	})
	update := testwait.Receive(t, "the redelivery bucket watch's delivery of its key", watch.Updates())
	require.NotNil(t, update)
	require.Equal(t, "test", update.Key())
}

// postDispatchJSON posts body to one of Dispatch's write routes as the session bearer and returns
// what it answered, the request waiting on the test's deadline (testwait.Context). Every route it
// is used for creates something, so an answer that is not 201 fails the call with the body
// Dispatch gave.
func postDispatchJSON(t *testing.T, port int, path, body string) []byte {
	t.Helper()
	request, err := http.NewRequestWithContext(testwait.Context(t), http.MethodPost, dispatchURL(port, path), strings.NewReader(body))
	require.NoError(t, err)
	request.Header.Set("Content-Type", "application/json")
	request.Header.Set("Authorization", "Bearer "+dispatchToken)
	response, err := http.DefaultClient.Do(request)
	require.NoError(t, err)
	defer response.Body.Close()
	answer, err := io.ReadAll(response.Body)
	require.NoError(t, err)
	require.Equal(t, http.StatusCreated, response.StatusCode, "POST %s: %s", path, answer)
	return answer
}

func dispatchURL(port int, path string) string {
	return "http://127.0.0.1:" + strconv.Itoa(port) + path
}

type dispatchGitHub struct {
	server *httptest.Server
	mu     sync.Mutex
	paths  []string
}

func newDispatchGitHub(t *testing.T) *dispatchGitHub {
	t.Helper()
	fake := &dispatchGitHub{}
	fake.server = githubtest.Serve(t, githubtest.Spec{
		Record: func(request *http.Request) {
			fake.mu.Lock()
			defer fake.mu.Unlock()
			fake.paths = append(fake.paths, request.Method+" "+request.URL.Path)
		},
		Handle: func(w http.ResponseWriter, request *http.Request) {
			path := request.Method + " " + request.URL.Path
			switch {
			case path == "GET /app":
				_, _ = fmt.Fprint(w, `{"id":1,"slug":"example","name":"Example"}`)
			case path == "GET /app/installations":
				_, _ = fmt.Fprint(w, `[{"id":1,"app_slug":"example","account":{"login":"example"},"permissions":{"actions":"read","pull_requests":"read"}}]`)
			case path == "GET /repos/acme/widgets/installation":
				_, _ = fmt.Fprint(w, `{"id":1,"app_slug":"example","permissions":{"actions":"read","pull_requests":"read"}}`)
			case path == "POST /app/installations/1/access_tokens":
				w.WriteHeader(http.StatusCreated)
				_, _ = fmt.Fprintf(w, `{"token":"example-installation-token","expires_at":%q}`, time.Now().Add(time.Hour).Format(time.RFC3339))
			case path == "GET /installation/repositories":
				_, _ = fmt.Fprint(w, `{"total_count":1,"repositories":[{"full_name":"acme/widgets"}]}`)
			case path == "POST /graphql":
				_, _ = fmt.Fprint(w, `{"data":{"search":{"issueCount":0,"pageInfo":{"hasNextPage":false,"endCursor":""},"nodes":[]}}}`)
			// The GitHub rate reading's two counter reads (cmd/dispatch/ratereading.go), which
			// Dispatch makes for each installation at start: the core counter from the headers of
			// a workflows read, and the GraphQL counter from GET /rate_limit.
			case path == "GET /repos/acme/widgets/actions/workflows":
				header := w.Header()
				header.Set("X-RateLimit-Resource", "core")
				header.Set("X-RateLimit-Used", "1")
				header.Set("X-RateLimit-Limit", "5000")
				header.Set("X-RateLimit-Remaining", "4999")
				header.Set("X-RateLimit-Reset", strconv.FormatInt(time.Now().Add(time.Hour).Unix(), 10))
				_, _ = fmt.Fprint(w, `{"total_count":0,"workflows":[]}`)
			case path == "GET /rate_limit":
				_, _ = fmt.Fprintf(w, `{"resources":{"graphql":{"limit":5000,"used":0,"remaining":5000,"reset":%d}}}`, time.Now().Add(time.Hour).Unix())
			case strings.HasPrefix(path, "GET /repos/acme/widgets/actions/workflows/"):
				_, _ = fmt.Fprint(w, `{"total_count":0,"workflow_runs":[]}`)
			case path == "GET /app/hook/deliveries":
				_, _ = fmt.Fprint(w, "[]")
			default:
				t.Errorf("unexpected GitHub App request %s", path)
				http.NotFound(w, request)
			}
		},
	})
	return fake
}

// requireCalled waits until the fake has received want, as long as the test's deadline allows
// (testwait.Until): when Dispatch calls GitHub on a loaded machine is not what the test measures.
func (f *dispatchGitHub) requireCalled(t *testing.T, want string) {
	t.Helper()
	testwait.Until(t, fmt.Sprintf("the GitHub fake to receive %s", want), func() ([]string, bool) {
		f.mu.Lock()
		defer f.mu.Unlock()
		return slices.Clone(f.paths), slices.Contains(f.paths, want)
	})
}
