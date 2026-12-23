//go:build natslive

package core_test

import (
	"context"
	"encoding/json"
	"fmt"
	"io"
	"net/http"
	"os"
	"os/exec"
	"path/filepath"
	"regexp"
	"slices"
	"strconv"
	"strings"
	"testing"
	"time"

	natsgo "github.com/nats-io/nats.go"
	"github.com/stretchr/testify/require"

	"github.com/sjawhar/envoy/infra/core"
	"github.com/sjawhar/envoy/internal/bus"
	"github.com/sjawhar/envoy/internal/bus/bustest"
	"github.com/sjawhar/envoy/internal/clock/clocktest"
	"github.com/sjawhar/envoy/internal/cmdtest"
	"github.com/sjawhar/envoy/internal/contracts"
	"github.com/sjawhar/envoy/internal/testnats"
	"github.com/sjawhar/envoy/internal/testpg/testdb"
	"github.com/sjawhar/envoy/internal/testwait"
)

// TestMain takes the binary's slots of the test connection budget of the server
// DISPATCH_TEST_DATABASE_URL names (testdb.MainSlots) before the tests run: one for each test at
// work, one for the harness and one for each Dispatch process, of which
// TestDispatchPermissionsOnRealServers runs at most two per image of testnats.Images at once (two
// parallel subtests, each one startDispatch). So the databases testpg.URL makes on that server and
// those processes count in its one budget. In CI, core_natslive_test (BUILD.bazel) is an external
// target with no services of its own, so it inherits the job's DISPATCH_TEST_DATABASE_URL and
// DISPATCH_TEST_SLOTS_DIR (bazel/go/services.bzl's JOB_URLS) and takes its slots on the job's
// Postgres. With the variable unset, or under -test.list, it takes nothing, and testpg.URL starts a
// server of the test's own. Where MainSlots refuses the run it exits 1 and runs no test.
func TestMain(m *testing.M) {
	processes := 2 * len(testnats.Images)
	if _, ok := testdb.MainSlots(os.Getenv("DISPATCH_TEST_DATABASE_URL"), processes, processes); !ok {
		os.Exit(1)
	}
	os.Exit(cmdtest.Main(m))
}

// The live tests of the host grant: one nkey user holding HostPermissions, on the plain image and on
// the hub's, each run with the hub's own server arguments. This branch's listener connects as that
// user with the environment host:Listener gives it (ENVOY_LISTENER_ROLE=host among it, so it reads
// no cutover marker its user may not read, and reads the stream it may not create), and a session
// connects as the same user, as every session on a host does. A listener of the hub's own user
// (liveHubMachineID) starts first and makes the stream and the buckets a listener opens
// (startHostGrantServer).

const (
	liveMachineID    = "example-host-a"
	liveHubMachineID = "example-hub"
	liveSession      = "s1"
	liveRole         = "example-role"
)

// hubServerArgs are the arguments the VM hub (gcp:NatsHub, gcp/cloudconfig.go) runs nats-server
// with.
var hubServerArgs = []string{"-js", "--store_dir", "/data", "-m", "8222"}

// serverViolation matches a permissions violation nats-server logs, capturing its kind (Publish or
// Subscription) and the subject it names.
var serverViolation = regexp.MustCompile(`(Publish|Subscription) Violation - .*?Subject "([^"]*)"`)

// natsServer is a NATS test container, read for what its server logged.
type natsServer interface {
	Logs(context.Context) (io.ReadCloser, error)
}

func TestHostPermissionsOnRealServers(t *testing.T) {
	t.Parallel()
	listener := buildEnvoyCommand(t, "listener")
	for _, image := range testnats.Images {
		t.Run(image.Name, func(t *testing.T) {
			t.Parallel()
			t.Run("the listener reaches healthy and every session registration is refused by name", func(t *testing.T) {
				t.Parallel()
				seed, server, uri := startHostGrantServer(t, image.Ref, listener, core.HostPermissions(liveMachineID))
				held := cmdtest.HoldPort(t)
				port := held.Port
				process := startListenerConfig(t, listener, uri, seed, held, core.ListenerConfig{
					MachineID: liveMachineID, HostListener: true,
				})
				t.Logf("healthy /healthz body: %s", requireHealthy(t, process, port, listenerHealthy))

				// A session on a host user shares that user, and the operations of its own hold:
				// it reads its agent stream's control subject and writes that stream's frames.
				conn, errs := connect(t, uri, seed)
				_, err := conn.SubscribeSync(contracts.AgentStreamControlSubject(liveSession))
				require.NoError(t, err)
				require.NoError(t, conn.Publish(contracts.AgentStreamFramesSubject(liveSession), []byte(`[]`)))
				require.NoError(t, conn.FlushWithContext(testnats.Context(t)))

				// The host's set holds no session consumer's call, so this listener can give no
				// session a consumer, and a session is reached through its own consumer and
				// nothing else: the core receive path is gone with dispatch://INFRA-771 and the
				// serving port with sjawhar/legion#2674. So every registration this listener
				// answers is refused by name and writes nothing, and the registry knows no such
				// session afterwards.
				refusedStatus, refusal := postListenerHost(t, port, "/v1/interests/subscribe",
					`{"session_id":"`+liveSession+`","topics":["notifications.team.deploy-squad"],"self_subscribed":true,"delivery":{"consumer":true,"epoch":"live-epoch"}}`,
					"127.0.0.1:"+strconv.Itoa(port))
				require.Equal(t, http.StatusServiceUnavailable, refusedStatus,
					"the registration's answer: %s\n%s", refusal, process.Output.String())
				require.Contains(t, refusal, `"reason":"no_grant"`, "the registration's answer: %s", refusal)
				entryStatus, entry := getListener(t, port, "/v1/registry/"+liveSession)
				require.Equal(t, http.StatusNotFound, entryStatus,
					"the refused registration left %s in the registry: %s", liveSession, entry)

				// This is the one grant under which a session's user may subscribe to every
				// notification topic, so what the listener publishes on the stream's subjects is
				// read here over NATS: a team topic the stream stores reaches this subscription
				// on the subject itself, whoever is registered.
				adhoc, err := conn.SubscribeSync("notifications.team.>")
				require.NoError(t, err)
				require.NoError(t, conn.FlushWithContext(testnats.Context(t)))
				postListener(t, process, port, "/v1/messages/publish", `{"topic":"notifications.team.deploy-squad","message":"example ad-hoc message"}`)
				team, _ := nextEnvelope(t, process, adhoc)
				require.Equal(t, "notifications.team.deploy-squad", team.Topic)
				// Every allowed operation came first, so a violation for one would be the first error.
				require.NoError(t, conn.Publish("outside.example", nil))
				requireViolation(t, conn, errs, `Publish to "outside.example"`)
				// The server refused nothing else either, the listener's own operations included,
				// beside the session consumers' calls this set does not hold: its consumer list
				// when it gains the durable, and the call each registration above made before it
				// was answered. Its log names the refusal just made before that reading counts:
				// one that found no violation at all would pass for the wrong reason.
				for _, v := range violationsOnceLogged(t, server, "outside.example") {
					require.True(t, v[2] == "outside.example" || sessionConsumerCall(v[2]),
						"the server refused what the grant should allow: %s", v[0])
				}
			})
			t.Run("without its durable's consumer create the listener never reaches healthy", func(t *testing.T) {
				t.Parallel()
				// The host's set holds the durable's own create and no session consumer's
				// wildcard, so removing that one entry leaves the durable uncreatable.
				const removed = "$JS.API.CONSUMER.CREATE.ENVOY_NOTIFICATIONS.listener-example-host-a"
				grant := core.HostPermissions(liveMachineID)
				held := len(grant.Publish.Allow)
				grant.Publish.Allow = slices.DeleteFunc(grant.Publish.Allow, func(entry string) bool { return entry == removed })
				require.Len(t, grant.Publish.Allow, held-1, "the grant does not hold %s", removed)

				seed, server, uri := startHostGrantServer(t, image.Ref, listener, grant)
				served := cmdtest.HoldPort(t)
				process := startListenerConfig(t, listener, uri, seed, served, core.ListenerConfig{MachineID: liveMachineID, HostListener: true})
				requireFailedExitNeverHealthy(t, process, served.Port)
				output := process.Output.String()
				// The durable-refused alarm pages on this line (cmd/listener's durableRefusedLine).
				require.Contains(t, output, "subscribe refused, shutting down")
				// The removed subject is what the server refused, and all it refused: the listener
				// stopped short of healthy for the grant's reason.
				logged := violationsOnceLogged(t, server, removed)
				for _, v := range logged {
					require.Equal(t, []string{"Publish", removed}, v[1:], "the server refused something else too: %s", v[0])
				}
				t.Logf("server violation (%d alike): %s", len(logged), logged[0][0])
				// The refusal names the subject.
				require.Contains(t, output, `bus: NATS denied the publish to \"`+removed)
			})
		})
	}
}

// The grants a hub with a listener of its own renders: the listener connects as one user holding
// ListenerPermissions, and a session presents no credential and becomes the session user, holding
// SessionPermissions as the server's no_auth_user. The listener reaches healthy, the session
// registers through it and is answered its consumer, takes a send, a role message's forward and a
// stored team topic on its relay subject, is given afterwards a send stored while it was reading
// no relay subject, and is refused a publish its grant does not hold.
func TestListenerAndCredentialFreeSessionsOnRealServers(t *testing.T) {
	t.Parallel()
	listener := buildEnvoyCommand(t, "listener")
	for _, image := range testnats.Images {
		t.Run(image.Name, func(t *testing.T) {
			t.Parallel()
			seed, server, uri := startSplitServer(t, image.Ref)
			process, port := startListener(t, listener, uri, seed)
			t.Logf("healthy /healthz body: %s", requireHealthy(t, process, port, listenerHealthy))

			// The session's set holds no notification topic of its own: it reads its relay
			// subject, the one the listener publishes its consumer's messages on.
			conn, errs := connect(t, uri, "")
			relayed, err := conn.SubscribeSync(bus.DeliverSubject(liveSession))
			require.NoError(t, err)
			_, err = conn.SubscribeSync(contracts.AgentStreamControlSubject(liveSession))
			require.NoError(t, err)
			require.NoError(t, conn.Publish(contracts.AgentStreamFramesSubject(liveSession), []byte(`[]`)))
			require.NoError(t, conn.FlushWithContext(testnats.Context(t)))

			answer := postListener(t, process, port, "/v1/interests/subscribe", `{"session_id":"`+liveSession+
				`","topics":["notifications.team.deploy-squad"],"self_subscribed":true,"delivery":{"consumer":true,"epoch":"live-epoch"}}`)
			require.Contains(t, answer, `"mode":"consumer"`, "the registration's answer: %s", answer)
			require.Contains(t, answer, `"subject":"`+bus.DeliverSubject(liveSession)+`"`, "the registration's answer: %s", answer)

			postListener(t, process, port, "/v1/messages/send", `{"target_session":"`+liveSession+`","message":"example message"}`)
			sent := nextRelayed(t, process, relayed)
			require.Equal(t, contracts.LegacyAgentSubject(liveSession), sent.Topic)
			require.Equal(t, "example message", sent.PayloadSummary)

			// A role message reaches its holder as the copy the stream stores on the holder's
			// agent subject, which the holder's consumer carries; the publish route answers once
			// the stream acknowledged storing it, and waits for no receipt.
			postListener(t, process, port, "/v1/roles/set", `{"session_id":"`+liveSession+`","role":"`+liveRole+`"}`)
			postListener(t, process, port, "/v1/messages/publish", `{"topic":"`+contracts.RoleTopicPrefix+liveRole+`","message":"example role message"}`)
			forwarded := nextRelayed(t, process, relayed)
			require.Equal(t, contracts.RoleTopicPrefix+liveRole, forwarded.Topic)

			// A team topic, as an agent names one for its team, is stored by the stream and
			// reaches the session the same way: it registered the topic, so its consumer filters
			// on it too. The session subscribes to no such topic itself; its grant holds none.
			postListener(t, process, port, "/v1/messages/publish", `{"topic":"notifications.team.deploy-squad","message":"example ad-hoc message"}`)
			team := nextRelayed(t, process, relayed)
			require.Equal(t, "notifications.team.deploy-squad", team.Topic)
			require.Equal(t, "example ad-hoc message", team.PayloadSummary)

			// A send stored while the session was reading no relay subject reaches it once it
			// reads one: the message waits in the session's own consumer, and the relay sends it
			// again until the session answers a frame. The subscription is opened after the send
			// for that reason, so nothing but the stream can be holding the message.
			const offline = "s3"
			postListener(t, process, port, "/v1/interests/subscribe", `{"session_id":"`+offline+
				`","topics":[],"self_subscribed":true,"delivery":{"consumer":true,"epoch":"live-epoch"}}`)
			postListener(t, process, port, "/v1/messages/send", `{"target_session":"`+offline+`","message":"example missed message"}`)
			missedRelay, err := conn.SubscribeSync(bus.DeliverSubject(offline))
			require.NoError(t, err)
			require.NoError(t, conn.FlushWithContext(testnats.Context(t)))
			missed := nextRelayed(t, process, missedRelay)
			require.Equal(t, contracts.LegacyAgentSubject(offline), missed.Topic)
			require.Equal(t, "example missed message", missed.PayloadSummary)

			// A session may not publish to another session's inbox directly; only the listener does.
			other := contracts.LegacyAgentSubject("s2")
			require.NoError(t, conn.Publish(other, nil))
			requireViolation(t, conn, errs, `Publish to "`+other+`"`)
			for _, v := range violationsOnceLogged(t, server, other) {
				require.Equal(t, other, v[2], "the server refused what a grant should allow: %s", v[0])
			}
		})
	}
}

// A user holding ListenerPermissions alone opens the listener state bucket, creating it on first
// use with one value per key and a 10 minute age, finds it on a second open, and takes, renews
// and releases its machine's lease key there: each write read back by key, a direct get on the
// key's subject, at the revision it wrote. It also opens the last-seen bucket and writes and
// reads back a session's last-seen record there. A write to another machine's lease key is
// refused, on each image of testnats.Images. Every allowed operation comes first, so the refused
// publish after them is the only violation the server logs.
func TestListenerPermissionsOpenTheListenerStateBucketOnRealServers(t *testing.T) {
	t.Parallel()
	for _, image := range testnats.Images {
		t.Run(image.Name, func(t *testing.T) {
			t.Parallel()
			seed, server, uri := startGrantServer(t, image.Ref, core.ListenerPermissions(liveMachineID))
			conn, errs := connect(t, uri, seed)
			// The buckets are opened on a held bus client of the same user (bustest.HeldClient), as a
			// test opens a bus handle: the start guard and request waits the bus arms itself end at the
			// test's give-up, where on a raw connection they would end at the bus's 36 s and 10 s.
			held := bustest.HeldClient(t, uri, bus.WithEnvironment(testnats.SeedOnly(seed)))
			js, err := held.Connection().JetStream(testnats.MaxWait(t))
			require.NoError(t, err)
			config := &natsgo.KeyValueConfig{
				Bucket: bus.ListenerStateBucket, History: 1, TTL: 10 * time.Minute, Storage: natsgo.FileStorage,
			}
			_, err = bus.EnsureKeyValue(t.Context(), held.Connection(), js, config)
			require.NoError(t, err, "create the %s bucket", bus.ListenerStateBucket)
			kv, err := bus.EnsureKeyValue(t.Context(), held.Connection(), js, config)
			require.NoError(t, err, "open the existing %s bucket", bus.ListenerStateBucket)

			lease := "lease." + bus.ListenerDurable(liveMachineID)
			readBack := func(revision uint64, what string) {
				t.Helper()
				entry, err := kv.Get(lease)
				require.NoError(t, err, "read back the lease after %s", what)
				require.Equal(t, revision, entry.Revision(), "the lease read back after %s", what)
			}
			taken, err := kv.Create(lease, []byte(`{"holder":"box-a","boot":"0123456789abcdef"}`))
			require.NoError(t, err, "take the lease")
			readBack(taken, "taking it")
			renewed, err := kv.Update(lease, []byte(`{"holder":"box-a","boot":"0123456789abcdef"}`), taken)
			require.NoError(t, err, "renew the lease")
			readBack(renewed, "renewing it")
			released, err := kv.Update(lease, []byte(`{"holder":"box-a","boot":"0123456789abcdef","released":true}`), renewed)
			require.NoError(t, err, "release the lease")
			readBack(released, "releasing it")
			lastSeen, err := bus.EnsureKeyValue(t.Context(), held.Connection(), js, &natsgo.KeyValueConfig{
				Bucket: bus.LastSeenBucket, History: 1, TTL: 4 * time.Hour, Storage: natsgo.FileStorage,
			})
			require.NoError(t, err, "create the %s bucket", bus.LastSeenBucket)
			recorded, err := lastSeen.Put(bus.LastSeenPrefix+liveSession, []byte(`{"at":1}`))
			require.NoError(t, err, "record a session's last-seen time")
			entry, err := lastSeen.Get(bus.LastSeenPrefix + liveSession)
			require.NoError(t, err, "read back the session's last-seen record")
			require.Equal(t, recorded, entry.Revision(), "the last-seen record read back")

			otherLease := "$KV." + bus.ListenerStateBucket + ".lease." + bus.ListenerDurable("example-host-b")
			require.NoError(t, conn.Publish(otherLease, []byte(`{"holder":"box-a","boot":"0123456789abcdef"}`)))
			requireViolation(t, conn, errs, `Publish to "`+otherLease+`"`)
			for _, v := range violationsOnceLogged(t, server, otherLease) {
				require.Equal(t, otherLease, v[2], "the server refused what the grant should allow: %s", v[0])
			}
		})
	}
}

// The grant of the user of the listener that receives GitHub's webhook
// (WebhookListenerHostPermissions) opens the webhook redelivery bucket as that listener's
// redelivery sweep opens it (internal/redeliver's OpenState: bus.EnsureKeyValue with a 72-hour age
// and file storage), creating it and finding it on a second open, and makes the sweep's calls on
// it: it writes the cursor and an index entry, reads the cursor back by key, and reads both
// through one watch over two key patterns, the kind of watch a sweep reads a window of due index
// entries with (bus.KeyValue.WatchFilteredKeys), on each image of testnats.Images. The control is
// the listener-host set (ListenerHostPermissions), the grant of a listener without GitHub's
// webhook: the server refuses its write to the same key by name, so the calls above passed on
// entries the webhook listener's set holds and the listener's does not. Every allowed operation
// comes first, so that refusal is the only violation the server logs.
func TestWebhookListenerHostPermissionsOpenTheRedeliveryBucketOnRealServers(t *testing.T) {
	t.Parallel()
	const otherMachineID = "example-host-b"
	for _, image := range testnats.Images {
		t.Run(image.Name, func(t *testing.T) {
			t.Parallel()
			otherSeed, otherKey := testnats.User(t)
			other := core.ListenerHostPermissions(otherMachineID)
			seed, server, uri := startGrantServer(t, image.Ref, core.WebhookListenerHostPermissions(liveMachineID),
				core.User{Name: otherMachineID, NKey: otherKey, Publish: &other.Publish, Subscribe: &other.Subscribe, HasSeed: true})
			// The bucket is opened on a held bus client of the same user (bustest.HeldClient), as the
			// listener state bucket's test opens its own, so every wait of it ends at the test's
			// give-up.
			held := bustest.HeldClient(t, uri, bus.WithEnvironment(testnats.SeedOnly(seed)))
			js, err := held.Connection().JetStream(testnats.MaxWait(t))
			require.NoError(t, err)
			config := &natsgo.KeyValueConfig{Bucket: bus.WebhookRedeliveryBucket, TTL: 72 * time.Hour, Storage: natsgo.FileStorage}
			_, err = bus.EnsureKeyValue(t.Context(), held.Connection(), js, config)
			require.NoError(t, err, "create the %s bucket", bus.WebhookRedeliveryBucket)
			kv, err := bus.EnsureKeyValue(t.Context(), held.Connection(), js, config)
			require.NoError(t, err, "open the existing %s bucket", bus.WebhookRedeliveryBucket)

			const cursor, pending = "cursor", "pending.20261220.22.55.0f6e7d70-1b2c-11f0-8e3a-7d1f5c2b9a10"
			written, err := kv.Put(cursor, []byte(`{"since":"2026-12-20T22:53:00Z"}`))
			require.NoError(t, err, "write the cursor")
			entry, err := kv.Get(cursor)
			require.NoError(t, err, "read back the cursor")
			require.Equal(t, written, entry.Revision(), "the cursor read back")
			_, err = kv.Put(pending, nil)
			require.NoError(t, err, "write an index entry")
			watch, err := kv.WatchFilteredKeys(testwait.Context(t), []string{cursor, "pending.20261220.22.55.*"})
			require.NoError(t, err, "watch the cursor and one minute's index entries")
			t.Cleanup(func() { _ = watch.Stop() })
			var keys []string
			for {
				update := testwait.Receive(t, "the redelivery bucket watch's next delivery", watch.Updates())
				if update == nil {
					break
				}
				keys = append(keys, update.Key())
			}
			require.Equal(t, []string{cursor, pending}, keys, "the keys the watch delivered before its end marker")

			conn, errs := connect(t, uri, otherSeed)
			refused := "$KV." + bus.WebhookRedeliveryBucket + "." + cursor
			require.NoError(t, conn.Publish(refused, []byte(`{}`)))
			requireViolation(t, conn, errs, `Publish to "`+refused+`"`)
			for _, v := range violationsOnceLogged(t, server, refused) {
				require.Equal(t, refused, v[2], "the server refused what the grant should allow: %s", v[0])
			}
		})
	}
}

// The grant of a listener's own NATS user, which no session shares (ListenerHostPermissions, a
// gcp:NatsHub user with listenerMachineId): the set that keeps a listener's sessions' consumers
// under a user no session holds. The listener reaches healthy, answers a registration consumer
// rather than core, and relays a stored send to the session on its relay subject. The server
// refused nothing but the publish provoked at the end: under this set, unlike the host's, no
// session consumer's call is refused.
func TestListenerHostPermissionsOnRealServers(t *testing.T) {
	t.Parallel()
	listener := buildEnvoyCommand(t, "listener")
	for _, image := range testnats.Images {
		t.Run(image.Name, func(t *testing.T) {
			t.Parallel()
			seed, server, uri := startSplitGrantServer(t, image.Ref, core.ListenerHostPermissions(liveMachineID))
			held := cmdtest.HoldPort(t)
			port := held.Port
			process := startListenerConfig(t, listener, uri, seed, held, core.ListenerConfig{
				MachineID: liveMachineID,
			})
			t.Logf("healthy /healthz body: %s", requireHealthy(t, process, port, listenerHealthy))

			// The session connects as the credential-free session user, as a session on another
			// machine does, and reads its relay subject, which consumer delivery sends it on.
			conn, errs := connect(t, uri, "")
			relayed, err := conn.SubscribeSync(bus.DeliverSubject(liveSession))
			require.NoError(t, err)
			require.NoError(t, conn.FlushWithContext(testnats.Context(t)))

			answer := postListener(t, process, port, "/v1/interests/subscribe", `{"session_id":"`+liveSession+
				`","topics":[],"self_subscribed":true,"delivery":{"consumer":true,"epoch":"live-epoch"}}`)
			require.Contains(t, answer, `"mode":"consumer"`, "the registration's answer: %s", answer)
			require.Contains(t, answer, `"subject":"`+bus.DeliverSubject(liveSession)+`"`, "the registration's answer: %s", answer)

			postListener(t, process, port, "/v1/messages/send", `{"target_session":"`+liveSession+`","message":"example message"}`)
			sent, frame := nextEnvelope(t, process, relayed)
			require.NotEmpty(t, frame.Reply, "the relay frame carries no subject for its receipt")
			require.NoError(t, frame.Respond(nil))
			require.Equal(t, contracts.LegacyAgentSubject(liveSession), sent.Topic)
			require.Equal(t, "example message", sent.PayloadSummary)

			// Every allowed operation came first, so a violation for one would be the first error.
			// A session may not publish to another session's inbox directly.
			other := contracts.LegacyAgentSubject("s2")
			require.NoError(t, conn.Publish(other, nil))
			requireViolation(t, conn, errs, `Publish to "`+other+`"`)
			for _, v := range violationsOnceLogged(t, server, other) {
				require.Equal(t, other, v[2], "the server refused what the grant should allow: %s", v[0])
			}
		})
	}
}

// A user holding SessionPermissions alone, as sessions that share one user hold it, receives on
// its own relay subject, the subject the listener that owns the session publishes the session's
// consumer messages on, and answers that frame on the inbox the listener named in it; the server
// refuses it every notification topic beside that one, a subscribe to the reply inboxes and a
// JetStream API request, on nats:2.15.4 (testnats.Image) and on testnats.HubImage (2.15.4-alpine). A
// session takes no message from a notification subscription of its own: not notifications.>, not
// the agent subjects (notifications.agent.*), not even its own agent subject. Request/reply from
// such a session is refused by design, and it reads the stream through no call of its own.
//
// The narrowing of this set is of the subscribe side alone: a session keeps every publish entry
// it had, _INBOX.> among them, because every relay frame is answered on the listener's own inbox
// and a session that could not answer would be relayed the same message for ever. Whether another
// session's relay subject is refused is dispatch://INFRA-840's, not this set's, and is not
// asserted here.
func TestSessionPermissionsOnRealServers(t *testing.T) {
	t.Parallel()
	for _, image := range testnats.Images {
		t.Run(image.Name, func(t *testing.T) {
			t.Parallel()
			// The session user holds SessionPermissions and presents no credential, as a session
			// on a hub does; the listener's user publishes the relay frame, as the listener that
			// owns the session does.
			listenerSeed, server, uri := startSplitServer(t, image.Ref)
			conn, errs := connect(t, uri, "")
			relayed, err := conn.SubscribeSync(bus.DeliverSubject(liveSession))
			require.NoError(t, err)
			_, err = conn.SubscribeSync(contracts.AgentStreamControlSubject(liveSession))
			require.NoError(t, err)
			require.NoError(t, conn.Publish(natsgo.InboxPrefix+"example.1", nil))
			require.NoError(t, conn.FlushWithContext(testnats.Context(t)))

			item := contracts.Envelope{
				EventID:        "evt-session-grant",
				Source:         "agent",
				SourceEventID:  "evt-session-grant",
				SourceSession:  liveSession,
				Topic:          contracts.LegacyAgentSubject(liveSession),
				DedupeKey:      "permissions-live-test.evt-session-grant",
				IssuedAt:       contracts.NowMillis(),
				PayloadSummary: "example relayed message",
				Payload:        "example relayed message",
				TraceID:        "trace-evt-session-grant",
			}
			data, err := json.Marshal(item)
			require.NoError(t, err)
			listener, _ := connect(t, uri, listenerSeed)
			answers, err := listener.SubscribeSync(natsgo.NewInbox())
			require.NoError(t, err)
			require.NoError(t, listener.FlushWithContext(testnats.Context(t)))
			require.NoError(t, listener.PublishRequest(bus.DeliverSubject(liveSession), answers.Subject, data))
			require.NoError(t, listener.FlushWithContext(testnats.Context(t)))
			frame, err := relayed.NextMsgWithContext(testwait.Context(t))
			require.NoError(t, err, "no relay frame reached %s", bus.DeliverSubject(liveSession))
			var received contracts.Envelope
			require.NoError(t, json.Unmarshal(frame.Data, &received))
			require.Equal(t, item.Topic, received.Topic)
			require.Equal(t, item.PayloadSummary, received.PayloadSummary)

			// The session's answer on that inbox goes through under the narrowed grant: a publish
			// the server refuses is reported on the connection's error handler and never by
			// Respond, so the answer arriving at the listener is what says the entry is held.
			require.NoError(t, frame.Respond([]byte("done")))
			require.NoError(t, conn.FlushWithContext(testnats.Context(t)))
			answer, err := answers.NextMsgWithContext(testwait.Context(t))
			require.NoError(t, err, "the session's answer never reached the listener's inbox %s", answers.Subject)
			require.Equal(t, "done", string(answer.Data))

			// Every notification topic beside that subject is refused: the family's root, the
			// agent subjects a session of an earlier release subscribed to, and its own among
			// them. Every allowed operation came first, so a violation for one would arrive before
			// these.
			for _, subject := range []string{
				bus.NotificationTopicPrefix + ">",
				contracts.AgentTopicPrefix + "*",
				contracts.LegacyAgentSubject(liveSession),
			} {
				_, err := conn.SubscribeSync(subject)
				require.NoError(t, err)
				requireViolation(t, conn, errs, `Subscription to "`+subject+`"`)
			}
			_, err = conn.SubscribeSync(natsgo.InboxPrefix + ">")
			require.NoError(t, err)
			requireViolation(t, conn, errs, `Subscription to "_INBOX.>"`)
			// No JetStream API call is the session's either: its consumer is the listener's to
			// create and pull, and the stream's stored-message get is refused it.
			const streamRead = "$JS.API.STREAM.MSG.GET.ENVOY_NOTIFICATIONS"
			require.NoError(t, conn.Publish(streamRead, nil))
			requireViolation(t, conn, errs, `Publish to "`+streamRead+`"`)

			// Those refusals are all the server refused.
			refused := [][]string{
				{"Subscription", bus.NotificationTopicPrefix + ">"},
				{"Subscription", contracts.AgentTopicPrefix + "*"},
				{"Subscription", contracts.LegacyAgentSubject(liveSession)},
				{"Subscription", "_INBOX.>"},
				{"Publish", streamRead},
			}
			for _, v := range violationsOnceLogged(t, server, streamRead) {
				require.Contains(t, refused, v[1:], "the server refused what the set allows: %s", v[0])
			}
		})
	}
}

// startSplitServer runs image with two users: the listener's, holding ListenerPermissions for
// liveMachineID with a seed, and the session user, holding SessionPermissions with no seed, as the
// server's no_auth_user. It returns the listener's seed, the server and its client URL.
func startSplitServer(t *testing.T, image string) (string, natsServer, string) {
	t.Helper()
	return startSplitGrantServer(t, image, core.ListenerPermissions(liveMachineID))
}

// startSplitGrantServer runs image with two users: the listener's, holding grant with a seed, and
// the session user, holding SessionPermissions with no seed, as the server's no_auth_user, as a
// hub renders them, and the operator who provisions it (startGrantServer). grant is the set the
// hub's user carries: ListenerPermissions for its own listener, ListenerHostPermissions for a
// listener's own user elsewhere.
func startSplitGrantServer(t *testing.T, image string, grant core.Permissions) (string, natsServer, string) {
	t.Helper()
	_, sessionKey := testnats.User(t)
	session := core.SessionPermissions()
	return startGrantServer(t, image, grant, core.User{Name: "example-sessions", NKey: sessionKey, Publish: &session.Publish, Subscribe: &session.Subscribe})
}

// buildEnvoyCommand builds packages/envoy/cmd/<name> from this branch as Envoy's own jobs do, in
// the workspace of the repository's root go.work, and returns the binary envoy-<name>.
func buildEnvoyCommand(t *testing.T, name string) string {
	t.Helper()
	return cmdtest.BuildCommand(t, cmdtest.Command{Name: "envoy-" + name, Dir: filepath.Join("..", "..", "cmd", name)})
}

// startGrantServer runs image with an nkey user holding grant, the user a listener or a session
// connects as, beside the operator who provisions it (provisionAsOperator) and each user of extra,
// rendered as a hub renders its users. A user of extra with no seed is the server's no_auth_user,
// which a client that presents nothing becomes, as a hub's shared session user is. It returns the
// seed of the user holding grant, the server and its client URL.
func startGrantServer(t *testing.T, image string, grant core.Permissions, extra ...core.User) (string, natsServer, string) {
	t.Helper()
	seed, public := testnats.User(t)
	operatorSeed, operator := liveOperator(t)
	auth := core.Authorization{Users: append([]core.User{
		{Name: liveMachineID, NKey: public, Publish: &grant.Publish, Subscribe: &grant.Subscribe, HasSeed: true},
		operator,
	}, extra...)}
	for _, user := range extra {
		if !user.HasSeed {
			auth.NoAuthUser = user.Name
		}
	}
	config, err := auth.Render(nil)
	require.NoError(t, err)
	server, uri := testnats.StartImageConfig(t, image, config, hubServerArgs, auth.NoAuthUser != "")
	provisionAsOperator(t, uri, operatorSeed)
	return seed, server, uri
}

// startHostGrantServer runs image as startGrantServer does, with one user more, a listener's own
// holding ListenerPermissions of liveHubMachineID, and runs the listener binary as that user until it
// is healthy and then stops it, so the notification stream and the buckets a listener opens are
// there, made by a listener that owns them, before a host's listener starts: the host's user
// creates and raises none (HostPermissions). It returns the seed of the user holding grant, the
// server and its client URL.
func startHostGrantServer(t *testing.T, image, listener string, grant core.Permissions) (string, natsServer, string) {
	t.Helper()
	hubSeed, hubPublic := testnats.User(t)
	hub := core.ListenerPermissions(liveHubMachineID)
	seed, server, uri := startGrantServer(t, image, grant, core.User{Name: liveHubMachineID, NKey: hubPublic, Publish: &hub.Publish, Subscribe: &hub.Subscribe, HasSeed: true})
	held := cmdtest.HoldPort(t)
	owner := startListenerConfig(t, listener, uri, hubSeed, held, core.ListenerConfig{MachineID: liveHubMachineID})
	requireHealthy(t, owner, held.Port, listenerHealthy)
	owner.Terminate(t)
	owner.WaitExit(t, "SIGTERM")
	return seed, server, uri
}

// liveOperator is the operator of a test's hub: an nkey user granted everything, as the
// credentials `envoy-infra buckets` runs with are, and its seed. No listener or session connects as
// it.
func liveOperator(t *testing.T) (string, core.User) {
	t.Helper()
	seed, public := testnats.User(t)
	everything := core.Rules{Allow: []string{">"}}
	return seed, core.User{Name: "example-operator", NKey: public, Publish: &everything, Subscribe: &everything, HasSeed: true}
}

// provisionAsOperator creates, on the test's hub at uri, the buckets a listener copies and the
// marker that says the hub is a fixture's (bustest.Provision), as the operator, whose seed is seed,
// does with `envoy-infra buckets` before a hub's first listener starts: no listener creates one,
// and one started without them waits at its start. The listener then runs with the environment its
// config renders, and nothing else.
func provisionAsOperator(t *testing.T, uri, seed string) {
	t.Helper()
	conn, err := testnats.ConnectSeed(t, uri, seed)
	require.NoError(t, err)
	defer conn.Close()
	js, err := conn.JetStream(testnats.MaxWait(t))
	require.NoError(t, err)
	testwait.Until(t, fmt.Sprintf("JetStream to answer the operator on %s", uri), func() (error, bool) {
		_, err := js.AccountInfo()
		return err, err == nil
	})
	require.NoError(t, bustest.Provision(conn, 1), "provision %s with the buckets a listener copies", uri)
}

// startListener runs the listener binary as machine liveMachineID against uri, with the environment
// a listener of no role renders (a hub's, whose user no session shares) and the user's seed, on a
// held loopback port, and returns it with its port.
func startListener(t *testing.T, binary, uri, seed string) (*cmdtest.Process, int) {
	t.Helper()
	held := cmdtest.HoldPort(t)
	return startListenerConfig(t, binary, uri, seed, held, core.ListenerConfig{MachineID: liveMachineID}), held.Port
}

// startListenerConfig runs the listener binary against uri with the environment config renders and
// the user's seed, so a test that asks what a component's own ListenerConfig does to the running
// listener starts it from that very config rather than from a hand-written environment. The
// listener serves on held, which it inherits as ENVOY_LISTEN_FD, so no other program can take the
// port before it serves; config's Port is held's port, set here, and the listener checks the two
// agree.
func startListenerConfig(t *testing.T, binary, uri, seed string, held *cmdtest.HeldPort, config core.ListenerConfig) *cmdtest.Process {
	t.Helper()
	config.Port = held.Port
	env, err := config.Env([]string{uri})
	require.NoError(t, err)
	cmd := exec.Command(binary)
	cmd.Env = append(env, core.EnvNATSSeed+"="+seed)
	held.Pass(cmd, "ENVOY_LISTEN_FD")
	return cmdtest.Start(t, "the listener", cmd)
}

// healthz returns the status and body /healthz answers on port, the read bounded by ctx.
func healthz(ctx context.Context, port int) (int, string, error) {
	request, err := http.NewRequestWithContext(ctx, http.MethodGet, "http://127.0.0.1:"+strconv.Itoa(port)+"/healthz", nil)
	if err != nil {
		return 0, "", err
	}
	resp, err := http.DefaultClient.Do(request)
	if err != nil {
		return 0, "", err
	}
	// The status and body carry the answer; closing a read-only body cannot change either.
	defer func() { _ = resp.Body.Close() }()
	body, err := io.ReadAll(resp.Body)
	return resp.StatusCode, string(body), err
}

// listenerHealthy is the answer the listener's /healthz gives once its durable is bound.
func listenerHealthy(_ int, body string) bool { return strings.Contains(body, `"status":"healthy"`) }

// healthReading is one /healthz answer requireHealthy read, with the process's output, which a
// wait that gives up prints beside it.
type healthReading struct {
	status int
	body   string
	err    error
	output *cmdtest.LockedBuffer
}

func (r healthReading) String() string {
	return fmt.Sprintf("status %d, body %q, error %v\n%s", r.status, r.body, r.err, r.output.String())
}

// requireHealthy waits for /healthz to answer a response healthy accepts and returns that body,
// failing at once when process exits first. Each read and the wait end at the test's deadline
// (testwait.Context, testwait.Until): how long a process on a loaded machine takes to come up is
// not what its callers measure.
func requireHealthy(t *testing.T, process *cmdtest.Process, port int, healthy func(status int, body string) bool) string {
	t.Helper()
	ctx := testwait.Context(t)
	return testwait.Until(t, fmt.Sprintf("/healthz on %d to answer healthy", port), func() (healthReading, bool) {
		select {
		case <-process.Exited:
			t.Fatalf("the process exited before /healthz answered healthy:\n%s", process.Output.String())
		default:
		}
		reading := healthReading{output: process.Output}
		reading.status, reading.body, reading.err = healthz(ctx, port)
		return reading, reading.err == nil && healthy(reading.status, reading.body)
	}).body
}

// requireFailedExitNeverHealthy waits for the process to exit, and requires that it exited
// non-zero, never answered "healthy" on /healthz and never logged that it tries the bind again.
// The wait fails at once on a "healthy" answer or a retry line: such a listener never exits, so
// its wait would otherwise last until the binary's deadline. Once the process has exited its exit
// code is set and its output is whole, so the output is read once more for a retry line logged
// after the wait's last read.
func requireFailedExitNeverHealthy(t *testing.T, process *cmdtest.Process, port int) {
	t.Helper()
	testwait.Until(t, "the listener to exit without answering healthy on /healthz", func() (*cmdtest.LockedBuffer, bool) {
		select {
		case <-process.Exited:
			return process.Output, true
		default:
		}
		// A probe that answers nothing within 3 s fails nothing: it only lets the wait look at the
		// process again, which is what this wait is for.
		probe, cancel := context.WithTimeout(context.Background(), 3*time.Second)
		status, body, err := healthz(probe, port)
		cancel()
		if err == nil && listenerHealthy(status, body) {
			t.Fatalf("the listener answered \"healthy\": %s", body)
		}
		if strings.Contains(process.Output.String(), "subscribe failed, retrying") {
			t.Fatalf("the listener tries the bind again rather than exiting:\n%s", process.Output.String())
		}
		return process.Output, false
	})
	output := process.Output.String()
	require.NotEqual(t, 0, process.Cmd.ProcessState.ExitCode(), "the listener exited successfully:\n%s", output)
	require.NotContains(t, output, "subscribe failed, retrying")
}

// postListener posts body to one of the listener's /v1 routes, requires a 200 and returns the
// answer.
func postListener(t *testing.T, process *cmdtest.Process, port int, path, body string) string {
	t.Helper()
	status, answer := postListenerHost(t, port, path, body, "")
	require.Equal(t, http.StatusOK, status, "POST %s: %s\n%s", path, answer, process.Output.String())
	return answer
}

// nextRelayed returns the envelope of the next relay frame sub receives, answered as a session
// answers one: "done", the word that tells the relay the frame was taken, so the message is
// acknowledged on the session's consumer and the relay sends the next rather than this one again.
func nextRelayed(t *testing.T, process *cmdtest.Process, sub *natsgo.Subscription) contracts.Envelope {
	t.Helper()
	item, frame := nextEnvelope(t, process, sub)
	require.NotEmpty(t, frame.Reply, "the relay frame carries no subject for its receipt")
	require.NoError(t, frame.Respond([]byte("done")))
	return item
}

// postListenerHost posts body to one of the listener's routes over loopback under the request Host
// host ("" sends the URL's own), and returns the status and the body it answered, requiring
// nothing: it is for the checks that read the answer itself, the listener's host guard's and a
// route's own refusal alike. The request waits on the test's deadline (testwait.Context).
func postListenerHost(t *testing.T, port int, path, body, host string) (int, string) {
	t.Helper()
	req, err := http.NewRequestWithContext(testwait.Context(t), http.MethodPost, "http://127.0.0.1:"+strconv.Itoa(port)+path, strings.NewReader(body))
	require.NoError(t, err)
	req.Host = host
	req.Header.Set("Content-Type", "application/json")
	resp, err := http.DefaultClient.Do(req)
	require.NoError(t, err)
	defer func() {
		if err := resp.Body.Close(); err != nil {
			t.Errorf("close the listener's response: %v", err)
		}
	}()
	answer, err := io.ReadAll(resp.Body)
	require.NoError(t, err)
	return resp.StatusCode, string(answer)
}

// getListener reads one of the listener's routes over loopback and returns the status and the body
// it answered, requiring nothing: it is for the checks that read the answer itself. The request
// waits on the test's deadline (testwait.Context).
func getListener(t *testing.T, port int, path string) (int, string) {
	t.Helper()
	req, err := http.NewRequestWithContext(testwait.Context(t), http.MethodGet, "http://127.0.0.1:"+strconv.Itoa(port)+path, nil)
	require.NoError(t, err)
	resp, err := http.DefaultClient.Do(req)
	require.NoError(t, err)
	defer func() {
		if err := resp.Body.Close(); err != nil {
			t.Errorf("close the listener's response: %v", err)
		}
	}()
	answer, err := io.ReadAll(resp.Body)
	require.NoError(t, err)
	return resp.StatusCode, string(answer)
}

// nextEnvelope returns the next message sub receives that is not the listener's connection probe,
// with the envelope it carries, waiting on the test's deadline (testwait.Context). A send to a
// session whose entry records consumer delivery probes the session's relay subject
// (bus.ConnectionProbeHeader) before it stores the message, so the probe can arrive ahead of the
// frame: it is answered done, as a plugin answers it, and the wait goes on for the frame.
func nextEnvelope(t *testing.T, process *cmdtest.Process, sub *natsgo.Subscription) (contracts.Envelope, *natsgo.Msg) {
	t.Helper()
	ctx := testwait.Context(t)
	for {
		msg, err := sub.NextMsgWithContext(ctx)
		require.NoError(t, err, "no message reached %s:\n%s", sub.Subject, process.Output.String())
		if msg.Header.Get(bus.ConnectionProbeHeader) == "1" {
			if msg.Reply != "" {
				require.NoError(t, msg.Respond([]byte("done")))
			}
			continue
		}
		var envelope contracts.Envelope
		require.NoError(t, json.Unmarshal(msg.Data, &envelope))
		return envelope, msg
	}
}

// serverLog returns everything the server has logged so far, the read bounded by ctx.
func serverLog(t *testing.T, ctx context.Context, server natsServer) string {
	t.Helper()
	logs, err := server.Logs(ctx)
	require.NoError(t, err)
	defer func() {
		if err := logs.Close(); err != nil {
			t.Errorf("close the NATS server's logs: %v", err)
		}
	}()
	text, err := io.ReadAll(logs)
	require.NoError(t, err)
	return string(text)
}

// violationsOnceLogged waits for the server to log a violation naming subject, then returns all
// the violations it has logged, each as the matched text, its kind and its subject.
func violationsOnceLogged(t *testing.T, server natsServer, subject string) [][]string {
	t.Helper()
	ctx := testwait.Context(t)
	var logged [][]string
	testwait.Until(t, fmt.Sprintf("the server to log a violation naming %s", subject), func() (string, bool) {
		log := serverLog(t, ctx, server)
		logged = serverViolation.FindAllStringSubmatch(log, -1)
		return log, slices.ContainsFunc(logged, func(v []string) bool { return v[2] == subject })
	})
	return logged
}

// sessionConsumerCall reports whether a refused subject is one of the session consumers' calls
// (core.ListenerPermissions holds them; the host and Dispatch sets do not): a consumer API call on
// the stream naming a consumer other than this machine's durable, the stream's consumer list, or
// an acknowledgement on such a consumer. A listener under a set without them probes once an
// episode and refuses by name every registration it cannot give a consumer; a session served on a
// port is registered all the same and pushed from the listener's own durable.
func sessionConsumerCall(subject string) bool {
	durable := bus.ListenerDurable(liveMachineID)
	for _, call := range []string{"CREATE", "INFO", "DELETE", "MSG.NEXT"} {
		if rest, ok := strings.CutPrefix(subject, "$JS.API.CONSUMER."+call+"."+bus.Stream+"."); ok {
			return rest != durable && !strings.HasPrefix(rest, durable+".")
		}
	}
	if subject == "$JS.API.CONSUMER.LIST."+bus.Stream {
		return true
	}
	rest, ok := strings.CutPrefix(subject, "$JS.ACK."+bus.Stream+".")
	return ok && !strings.HasPrefix(rest, durable+".")
}

// The hub's grants for session consumers, as the listener's bus client manages them: the listener's
// user creates a session's consumer, pulls a stored message from it and acks it, restarts it at its
// floor with nothing awaiting an ack (its info and an update in place) and restarts it again with a
// message awaiting one (its info, delete and create); the credential-free session user is refused a
// consumer create; and the listener's user still subscribes its role lanes in its machine's queue
// group, as a listener of an earlier release does, beside the group every listener shares. Those
// refusals are all the server refused.
func TestListenerPermissionsManageSessionConsumersOnRealServers(t *testing.T) {
	t.Parallel()
	for _, image := range testnats.Images {
		t.Run(image.Name, func(t *testing.T) {
			t.Parallel()
			seed, server, uri := startSplitServer(t, image.Ref)
			// The listener's user, as its bus clients read it from their environment.
			environment := bus.WithEnvironment(func(name string) (string, bool) {
				switch name {
				case "NATS_NKEY_SEED":
					return seed, true
				case "NATS_NKEY_SEED_FILE":
					return "", false
				}
				return os.LookupEnv(name)
			})
			// Each bus client's requests and start wait to the test's give-up (bustest.Answered), not
			// to the bus's own 10 s and 36 s, which a loaded runner can pass. The owner publishes
			// too, so its clock and its acknowledgement clock are held to the give-up as well
			// (bustest.Held, bus.WithPublishAcknowledgementClock), past the bus's 5 s publish bound.
			owner, err := bus.ConnectOwningStream([]string{uri}, append(bustest.Held(t, environment),
				bus.WithPublishAcknowledgementClock(bustest.MovedAtTheGiveUp(t, clocktest.New(time.Now()))))...)
			require.NoError(t, err)
			t.Cleanup(owner.Close)
			consumers, err := bus.ConnectSessionConsumers([]string{uri}, 0, nil, bustest.Answered(t, environment)...)
			require.NoError(t, err)
			t.Cleanup(consumers.Close)

			ctx := testwait.Context(t)
			agent := contracts.LegacyAgentSubject(liveSession)
			filters := []string{agent, "notifications.github.example.repo.>"}
			start, err := consumers.Ensure(ctx, liveSession, filters, 0)
			require.NoError(t, err)
			require.True(t, start.Created)
			item := contracts.Envelope{
				EventID:        "evt-session-consumer",
				Source:         "agent",
				SourceEventID:  "evt-session-consumer",
				Topic:          agent,
				DedupeKey:      "permissions-live-test.evt-session-consumer",
				IssuedAt:       contracts.NowMillis(),
				PayloadSummary: "example stored message",
				TraceID:        "trace-evt-session-consumer",
			}
			require.NoError(t, owner.Publish(item))
			pull, err := consumers.Pull(ctx, liveSession, start.Name)
			require.NoError(t, err)
			msg, err := pull.Next(ctx)
			require.NoError(t, err)
			require.Equal(t, agent, msg.Subject)
			require.NoError(t, msg.Ack())
			pull.Stop()
			// An ack is a publish the server answers nothing to; the floor shows it was taken.
			testwait.Until(t, fmt.Sprintf("the ack of %d to reach the consumer", msg.StreamSeq), func() (string, bool) {
				info, err := consumers.Info(ctx, liveSession)
				if err != nil {
					return fmt.Sprintf("err=%v", err), false
				}
				return fmt.Sprintf("ack_floor=%d", info.AckFloor.Stream), info.AckFloor.Stream == msg.StreamSeq
			})
			restarted, err := consumers.RestartAtFloor(ctx, liveSession, filters)
			require.NoError(t, err)
			require.Equal(t, msg.StreamSeq+1, restarted.StartSeq)
			// A restart with a message awaiting an ack deletes the consumer and creates it again at
			// the floor, which is the one call of the set that needs the delete grant.
			unacked := item
			unacked.EventID = "evt-session-consumer-unacked"
			unacked.SourceEventID = unacked.EventID
			unacked.DedupeKey = "permissions-live-test." + unacked.EventID
			require.NoError(t, owner.Publish(unacked))
			pull, err = consumers.Pull(ctx, liveSession, restarted.Name)
			require.NoError(t, err)
			held, err := pull.Next(ctx)
			require.NoError(t, err)
			require.Equal(t, msg.StreamSeq+1, held.StreamSeq)
			pull.Stop()
			recreated, err := consumers.RestartAtFloor(ctx, liveSession, filters)
			require.NoError(t, err)
			require.True(t, recreated.Created)
			require.Equal(t, msg.StreamSeq+1, recreated.StartSeq)

			// The listener's role lanes: the shared queue group, and its machine's, which a listener of
			// an earlier release subscribes in.
			lane, queue, err := bus.ConnectRoleLane([]string{uri}, liveMachineID, func(*natsgo.Msg) {}, bustest.Answered(t, environment)...)
			require.NoError(t, err)
			t.Cleanup(lane.Close)
			require.Equal(t, bus.RoleLaneQueue, queue)
			listenerConn, listenerErrs := connect(t, uri, seed)
			_, err = listenerConn.QueueSubscribe(contracts.RoleTopicPrefix+">", bus.ListenerQueue(liveMachineID), func(*natsgo.Msg) {})
			require.NoError(t, err)
			require.NoError(t, listenerConn.FlushWithContext(testnats.Context(t)))
			select {
			case err := <-listenerErrs:
				t.Fatalf("the server refused the listener's user something: %v", err)
			default:
			}

			// The session user may not create a consumer.
			sessionConn, sessionErrs := connect(t, uri, "")
			const create = "$JS.API.CONSUMER.CREATE.ENVOY_NOTIFICATIONS.s-s2"
			require.NoError(t, sessionConn.Publish(create, []byte(`{}`)))
			requireViolation(t, sessionConn, sessionErrs, `Publish to "`+create+`"`)
			for _, v := range violationsOnceLogged(t, server, create) {
				require.Equal(t, []string{"Publish", create}, v[1:], "the server refused what a grant should allow: %s", v[0])
			}
		})
	}
}
