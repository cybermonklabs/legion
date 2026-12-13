package main

// private_rig_test.go is the rig of the listener tests of closing and private projects
// (private.<project>. and the listener's delivery gate): the listener's own /v1 routes, its Slack
// route, its session
// relays and its view of envoy_private_projects, in this process, over a real nats-server with
// JetStream whose listener user holds the grant a test chooses, with a broker stand-in for tokens
// (ciphertokentest.StubBroker, as edge_rig_test.go uses it). No Dispatch runs, and no environment
// variable turns any of this on. all_public_test.go uses it, and so do the tests of the private
// form, the delivery gate, the refilter's restart (private_rewind_test.go), limited members and
// Slack.

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"maps"
	"net/http"
	"net/http/httptest"
	"net/url"
	"slices"
	"strconv"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	natsgo "github.com/nats-io/nats.go"
	"github.com/nats-io/nats.go/jetstream"

	"github.com/sjawhar/envoy/internal/bus"
	"github.com/sjawhar/envoy/internal/ciphertoken"
	"github.com/sjawhar/envoy/internal/ciphertoken/ciphertokentest"
	"github.com/sjawhar/envoy/internal/cmdtest"
	"github.com/sjawhar/envoy/internal/contracts"
	"github.com/sjawhar/envoy/internal/legionagents"
	"github.com/sjawhar/envoy/internal/logging"
	"github.com/sjawhar/envoy/internal/metrics"
	"github.com/sjawhar/envoy/internal/testnats"
	"github.com/sjawhar/envoy/internal/testwait"
	"github.com/sjawhar/envoy/internal/webhook"
	"github.com/sjawhar/envoy/natsgrant"
	"github.com/sjawhar/envoy/privatebucket"
)

// privateRigMachine is the rig's listener's machine id, the one the relay rig's routes run as
// and its user's grant is rendered for.
const privateRigMachine = "test-machine"

// privateRigSlackTeam is the Slack team every Slack event the rig signs names.
const privateRigSlackTeam = "T0RIG"

// privateRigSharedToken is the shared token (ENVOY_API_TOKEN) /v1 takes on a rig built with
// bearers.
const privateRigSharedToken = "private-rig-shared-token"

// privateRigGrant is the grant the hub holds the listener's NATS user to.
type privateRigGrant int

const (
	// listenerStaticGrant is the listener's static grant of this build (natsgrant.Listener), which
	// names no envoy_private_projects: the hub refuses the bucket, as a hub with no auth service
	// does.
	listenerStaticGrant privateRigGrant = iota
	// listenerBucketGrant is the static grant and the reads of the bucket (privateBucketReads),
	// as the auth service grants a listener: no write of a key and no create of the bucket.
	listenerBucketGrant
	// listenerPrivateGrant is listenerBucketGrant and the private form of what the listener's
	// grant names (listenerPrivateEntries), which a listener needs to store a closing or private
	// project's messages: the static grant of this build names none of it, so a listener of a hub
	// that has such a project takes it from the grant the auth service gives it.
	listenerPrivateGrant
)

// listenerPrivateEntries adds to grant the private form of the listener's notification publish
// and of its role lane subscriptions: a publish of private.*.notifications.>, and a subscribe of
// private.*.notifications.role.> in the machine's queue group and in the one every listener
// shares, as bus.ConnectRoleLane subscribes the private role lane beside the public one.
func listenerPrivateEntries(grant natsgrant.Permissions) natsgrant.Permissions {
	private := contracts.PrivateSubject("*", contracts.RoleTopicPrefix+">")
	grant.Publish = append(grant.Publish, contracts.PrivateSubject("*", bus.NotificationTopicPrefix+">"))
	grant.Subscribe = append(grant.Subscribe, private+" "+bus.ListenerQueue(privateRigMachine), private+" "+bus.RoleLaneQueue)
	return grant
}

// privateRigPermissions is the permissions grant gives the listener user: this build's static
// grant, the reads of the bucket beside it, and the private form beside those.
func privateRigPermissions(grant privateRigGrant) natsgrant.Permissions {
	permissions := natsgrant.Listener(privateRigMachine)
	if grant == listenerBucketGrant || grant == listenerPrivateGrant {
		permissions.Publish = append(permissions.Publish, privateBucketReads(privatebucket.Bucket)...)
	}
	if grant == listenerPrivateGrant {
		permissions = listenerPrivateEntries(permissions)
	}
	return permissions
}

// privateBucketReads is the read of a key-value bucket that the auth service grants a listener
// beside its static grant: the stream's info, a direct or stream get of a key, a watcher's
// ephemeral consumer and its flow-control replies. It holds no write to a key and no create or
// update of the bucket's stream.
func privateBucketReads(bucket string) []string {
	stream := "KV_" + bucket
	return []string{
		"$JS.API.STREAM.INFO." + stream,
		"$JS.API.DIRECT.GET." + stream + ".>",
		"$JS.API.STREAM.MSG.GET." + stream,
		"$JS.API.CONSUMER.CREATE." + stream + ".>",
		"$JS.API.CONSUMER.DELETE." + stream + ".>",
		"$JS.FC." + stream + ".>",
	}
}

// allPublicView is a view of envoy_private_projects settled as a listener that connects by an nkey
// seed settles it (settleBySeed): it has never held a key, so it answers every project public and
// limits no one, and it asks the hub for nothing. A test that builds the routes or a delivery over
// no bucket of its own gives them this view, which answers as main's all-public listener does.
func allPublicView() *privateProjects {
	view := newPrivateProjects(logging.NewWithWriter("private-projects", io.Discard))
	view.settleBySeed()
	return view
}

// allPublicDelivery is a delivery configuration that holds allPublicView() and nothing else: the
// one a route test whose deps need nothing more of the delivery gives them, since each /v1 route
// asks the view through it (listenerDeps.view).
func allPublicDelivery() *listenerDeliveryHandlerConfig {
	return &listenerDeliveryHandlerConfig{privateProjects: allPublicView()}
}

// allPublicSessionDelivery is a session delivery that holds allPublicView() and nothing else: the
// one a test gives a relay it builds by hand (sessionRelays) whose rules it drives, since the relay
// reads every frame's admission, limitation and project answer through its delivery.
func allPublicSessionDelivery() *sessionDelivery {
	return &sessionDelivery{privateProjects: allPublicView()}
}

// privateRigOptions is what a test chooses of its rig.
type privateRigOptions struct {
	// grant is the listener user's grant.
	grant privateRigGrant
	// mode is the configured process mode used in refusal diagnostics.
	mode privateProjectsMode
	// bucket has the hub's own user create the bucket, empty, before the listener starts, as
	// Dispatch does before its first key; otherwise no bucket exists until createBucket.
	bucket bool
	// incomplete leaves an explicitly requested bucket without its full-snapshot marker.
	// Existing privacy rows start from a complete watched generation.
	incomplete bool
	// hub supplies the real seed or auth-callout service mode, without injecting a grant.
	hub *movedAloneHub
	// roleLane opens the listener's role lane (bus.ConnectRoleLane) as its user, as main does.
	roleLane bool
	// knownSessions opens the known-session store (envoy_known_sessions) on every copy of the
	// listener's configuration, as main always opens one: a claim that names the session it
	// replaces hands that session's messages over only on its record (handoverRefusal).
	knownSessions bool
	// bearers has /v1 take the shared token (privateRigSharedToken) and the projected
	// service-account tokens of the rig's cluster issuer (privateRig.cluster) beside broker
	// tokens, as a listener with ENVOY_API_TOKEN and the ENVOY_OIDC_* pair does, so /v1 is closed to
	// a request that presents no credential (callOpen).
	bearers bool
}

// privateRig is the listener of a test of closing and private projects: the relay rig's /v1
// routes and session relays (relayRig) on a hub of its own, its view of the bucket (view) under a
// clock the
// test moves (clock.advance moves it, edge_rig_test.go's edgeClock), its Slack route, the two
// starting gates main puts in front of /v1 and the webhooks (handler), the broker stand-in
// (broker, caller), and the hub's own user (admin), which writes the bucket as Dispatch does,
// its key list (privatebucket.KeyList) among it, and reads what the stream stored.
type privateRig struct {
	*relayRig
	owner       *testing.T
	adminURL    string
	admin       *natsgo.Conn
	adminJS     natsgo.JetStreamContext
	server      *testnats.Server
	view        *privateProjects
	clock       *edgeClock
	broker      *ciphertokentest.StubBroker
	caller      *ciphertokentest.Caller
	handler     http.Handler
	v1Gate      *startingGate
	webhookGate *startingGate
	viewStarted bool
	// roleLane is the listener's role lane connection on a rig built with roleLane, else nil.
	roleLane *bus.Client
	// cluster is the issuer of the platform identity tokens /v1 takes on a rig built with bearers.
	cluster clusterIssuer
	// firstPuts is the time of the first put of each project key the rig's test has put and not
	// deleted since (projectValue), under firstPutsMu.
	firstPutsMu sync.Mutex
	firstPuts   map[string]time.Time
	// listed is each key the key list the rig last wrote names (listKeys), as Dispatch's list names
	// each key it holds, under listedMu. createBucket empties it: a new bucket holds no list.
	listedMu sync.Mutex
	listed   map[string]struct{}
}

// newPrivateRig starts a hub whose listener user holds options.grant and whose own user, admin,
// holds every subject, and the listener over it, its view built and not yet started (startView):
// until it starts, /v1 and the Slack route answer their gate's "service starting". The view is on
// every copy of the listener's delivery configuration, as main.go puts it on the one it starts
// from: the routes' (deps.delivery, which every /v1 route reads it through), the durable's and the
// role lane's (harness.config, whose role forwarder and handlers are built again from it), the
// session relays' (relays.cfg) and the session delivery's (deps.consumers, whose private filters it
// decides), each set before the relays own the durable binding, and the relays follow its changes
// (followPrivateProjects), as main.go wires them. server is the hub, which a row restarts under
// another grant (restartHub).
func newPrivateRig(t *testing.T, options privateRigOptions) *privateRig {
	t.Helper()
	var server *testnats.Server
	var uri, listenerURL string
	var environment func(string) (string, bool)
	if options.hub == nil {
		grant := privateRigPermissions(options.grant)
		server, uri = testnats.StartConfig(t, privateRigConfig(grant), []string{"-js"}, false)
		listenerURL = privateRigUser(t, uri, "listener")
		environment = testnats.SeedOnly("")
	} else {
		server, uri, listenerURL = options.hub.server, options.hub.url, options.hub.url
		environment = options.hub.environment
	}
	rig := &privateRig{owner: t, clock: &edgeClock{}, server: server}
	if options.hub == nil {
		rig.adminURL = privateRigUser(t, uri, "admin")
		rig.admin = testnats.Connect(t, rig.adminURL)
		t.Cleanup(rig.admin.Close)
	} else {
		rig.admin = options.hub.admin(t)
	}
	js, err := rig.admin.JetStream(testnats.MaxWait(t))
	if err != nil {
		t.Fatalf("open JetStream as the hub's own user: %v", err)
	}
	rig.adminJS = js
	if options.bucket {
		rig.createBucket(t)
		if !options.incomplete {
			rig.markComplete(t)
		}
	}

	client, err := bus.ConnectOwningStream([]string{listenerURL}, bus.WithReplicas(1), bus.WithEnvironment(environment))
	if err != nil {
		t.Fatalf("connect the listener: %v", err)
	}
	t.Cleanup(client.Close)
	rig.relayRig = relayRigOver(t, newSessionConsumerRigWithConnections(t, client, listenerURL, listenerURL,
		[]bus.ConnectOption{bus.WithEnvironment(environment)}, []bus.ConnectOption{bus.WithEnvironment(environment)}),
		listenerURL, relayPauseFirst, relayPauseMax, nil)
	rig.relays.receiptWait = relayReceiptWait
	withPublishRoute(t, rig.deps)
	logger := rig.harness.config.logger
	wakes, stopWakes := context.WithCancel(context.Background())
	t.Cleanup(stopWakes)
	rig.deps.wakes = newWakeReporter(wakes, rig.harness.client)

	rig.view = newPrivateProjects(logger)
	rig.view.mode = options.mode
	rig.view.now = rig.clock.now
	t.Cleanup(func() {
		ctx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
		defer cancel()
		rig.view.end(ctx)
	})
	if options.knownSessions {
		known := openKnownSessionsOn(t, rig.harness.client.Conn, time.Now)
		rig.deps.known, rig.deps.delivery.known, rig.harness.config.known, rig.relays.cfg.known = known, known, known, known
	}
	rig.deps.delivery.privateProjects = rig.view
	rig.relays.cfg.privateProjects = rig.view
	rig.deps.consumers.privateProjects = rig.view
	rig.relays.followPrivateProjects()
	rig.harness.config.privateProjects = rig.view
	rig.harness.config = wireTestRoleForwarder(t, rig.harness.config)
	rig.harness.handler = durableTestHandler(t, rig.harness.config)
	rig.harness.coreHandler = coreNATSDeliveryHandler(rig.harness.config)
	rig.relays.setOwned(true)

	if options.roleLane {
		lane, _, err := bus.ConnectRoleLane([]string{listenerURL}, privateRigMachine, rig.harness.coreHandler, bus.WithLogger(logger.Slog()), bus.WithEnvironment(environment))
		if err != nil {
			t.Fatalf("open the role lane as the listener's user: %v", err)
		}
		t.Cleanup(lane.Close)
		rig.roleLane = lane
	}

	// The listener's /v1 and Slack routes as main mounts them: each behind the starting gate main
	// builds (listenerStartingGates), both gates waiting for the view's first answer, /v1 behind
	// apiAuth with broker tokens.
	rig.broker = ciphertokentest.NewStubBroker(t)
	rig.caller = ciphertokentest.NewCaller(t)
	rig.webhookGate, rig.v1Gate = listenerStartingGates(logger, rig.view)
	rig.v1Gate.open(rig.mux)
	hooks := webhookRoutes(&webhook.WebhookConfig{Slack: &webhook.SlackWebhook{Secret: webhookSecret}, BodyBudget: webhook.DefaultBodyBudget},
		metrics.New().NewCounter(webhookBodyRefusedMetric, "test"), rig.view)
	openWebhooks(rig.webhookGate, hooks, rig.harness.client, nil)
	handler := http.NewServeMux()
	auth := listenerAPIAuth{brokers: listenerBrokerTokens(t, rig.broker), privateProjects: rig.view, logger: logger, route: rig.v1Gate.route}
	if options.bearers {
		rig.cluster = newClusterIssuer(t)
		auth.token, auth.verifier = privateRigSharedToken, rig.cluster.verifier
	}
	v1 := v1API(auth, rig.v1Gate)
	handler.Handle("/v1", v1)
	handler.Handle("/v1/", v1)
	for _, hook := range hooks {
		handler.Handle(hook.path, rig.webhookGate)
	}
	rig.handler = handler
	return rig
}

// privateRigConfig is the hub's configuration: JetStream, user listener held to grant, admin to none.
func privateRigConfig(grant natsgrant.Permissions) string {
	quoted := func(subjects []string) string {
		out := make([]string, len(subjects))
		for i, subject := range subjects {
			out[i] = strconv.Quote(subject)
		}
		return strings.Join(out, ", ")
	}
	deny := ""
	if len(grant.PublishDeny) > 0 {
		deny = ", deny: [" + quoted(grant.PublishDeny) + "]"
	}
	return fmt.Sprintf(`jetstream {}
authorization {
  users = [
    { user: listener, password: listener, permissions: { publish: { allow: [%s]%s }, subscribe: { allow: [%s] } } }
    { user: admin, password: admin }
  ]
}
`, quoted(grant.Publish), deny, quoted(grant.Subscribe))
}

// privateRigUser is uri with user's credentials (its password is its name), set through net/url.
func privateRigUser(t *testing.T, uri, user string) string {
	t.Helper()
	parsed, err := url.Parse(uri)
	if err != nil {
		t.Fatalf("parse the server's URL %q: %v", uri, err)
	}
	parsed.User = url.UserPassword(user, user)
	return parsed.String()
}

// startView starts the view on the listener's client, once, and returns how long its first answer took.
func (r *privateRig) startView(t *testing.T) time.Duration {
	t.Helper()
	if r.viewStarted {
		return 0
	}
	r.viewStarted = true
	began := time.Now()
	r.view.start(r.harness.client)
	testwait.Receive(t, "the view's first answer of the bucket", r.view.answeredCh())
	return time.Since(began)
}

// firstAnswer is the view's first answer: its state then, and the hub's error that carried it.
func (r *privateRig) firstAnswer() (privateProjectsState, error) {
	r.view.mu.Lock()
	defer r.view.mu.Unlock()
	return r.view.first.state, r.view.first.err
}

// viewState is the view's state now.
func (r *privateRig) viewState() privateProjectsState {
	r.view.mu.Lock()
	defer r.view.mu.Unlock()
	return r.view.state
}

// viewCurrent reports whether the view is current now (currentLocked).
func (r *privateRig) viewCurrent() bool {
	r.view.mu.Lock()
	defer r.view.mu.Unlock()
	return r.view.currentLocked()
}

// awaitCurrent waits for the view to be current: a refused one at once, else at its next confirmation.
func (r *privateRig) awaitCurrent(t *testing.T) {
	t.Helper()
	testwait.Eventually(t, "the view of the bucket to be current", r.viewCurrent)
}

// restartHub restarts the hub under grant for the listener user, as an operator restarts a hub
// after changing a grant: every connection of the listener drops and reconnects, and the view opens
// the bucket again under the new grant (privateProjects.start's reconnect hook). The stream and the
// bucket stay, on the same store. The hub's own user, whose test connection does not reconnect,
// connects again.
func (r *privateRig) restartHub(t *testing.T, grant privateRigGrant) {
	t.Helper()
	r.server.Restart(t, privateRigConfig(privateRigPermissions(grant)))
	r.admin = testnats.Connect(t, r.adminURL)
	r.owner.Cleanup(r.admin.Close)
	js, err := r.admin.JetStream(testnats.MaxWait(t))
	if err != nil {
		t.Fatalf("open JetStream as the hub's own user after the restart: %v", err)
	}
	r.adminJS = js
}

// awaitRoleLaneSubscribed waits, after a restart of the hub (restartHub), until the role lane's
// connection, which had made reconnects before it, has connected again, and then flushes it. The
// client sends its subscriptions again before it reads as connected once more (nats.Conn's
// reconnect), and the hub answers the flush only once it has applied what the connection sent
// before it, so a core publish on the role lane from then on reaches the lane: until then the hub
// holds no subscriber of the subject, and drops the message.
func (r *privateRig) awaitRoleLaneSubscribed(t *testing.T, reconnects uint64) {
	t.Helper()
	testwait.Eventually(t, "the role lane's connection to connect again after the hub's restart", func() bool {
		return r.roleLane.Conn.Stats().Reconnects > reconnects && r.roleLane.Conn.IsConnected()
	})
	if err := r.roleLane.Conn.FlushWithContext(testwait.Context(t)); err != nil {
		t.Fatalf("flush the role lane's connection after the hub's restart: %v", err)
	}
}

// awaitApplied waits until the view's copy has applied revision, a write's revision in the bucket.
func (r *privateRig) awaitApplied(t *testing.T, revision uint64) {
	t.Helper()
	testwait.Eventually(t, fmt.Sprintf("the view to apply revision %d of the bucket", revision), func() bool {
		r.view.mu.Lock()
		defer r.view.mu.Unlock()
		return r.view.applied >= revision
	})
}

// holdConfirmations makes each probe read the stream one past the copy, as a stalled watch, until
// release; reads is how many probes have read through the hold so far.
func (r *privateRig) holdConfirmations(t *testing.T) (release func(), reads func() int64) {
	t.Helper()
	read := bus.KeyValue.ReadStreamState
	var held atomic.Int64
	r.view.mu.Lock()
	r.view.readStream = func(kv bus.KeyValue, ctx context.Context) (bus.StreamState, error) {
		held.Add(1)
		stream, err := read(kv, ctx)
		r.view.mu.Lock()
		stream.LastSeq = max(stream.LastSeq, r.view.applied) + 1
		r.view.mu.Unlock()
		return stream, err
	}
	r.view.mu.Unlock()
	return func() {
		r.view.mu.Lock()
		r.view.readStream = read
		r.view.mu.Unlock()
	}, held.Load
}

// failClosed holds the view's confirmations (holdConfirmations), moves its clock past
// privatebucket.FailClosedAfter and waits for it to fail closed, so it answers every project
// unknown, and holds every limited member's requests to each project limited-members names for
// it whose last record the member sees, until the returned release, after which its next probe
// confirms it again. The test's cleanup releases it too. A probe that read the stream before the
// hold was installed confirms the view when it ends, at the clock's time then, so the clock moves
// only once a probe has read through the hold: the view's loop probes one at a time, so every
// probe begun before the hold has ended by then, and no confirmation is stamped past the move.
// Nothing else confirms the view meanwhile but a read of the bucket that completes (a reconnect's,
// or one of a bucket created again) or a refused or missing bucket, none of which a row makes
// while it holds the view failed closed: a key it puts or deletes reaches the copy through the
// running watch, which confirms nothing.
func (r *privateRig) failClosed(t *testing.T) (release func()) {
	t.Helper()
	release, reads := r.holdConfirmations(t)
	t.Cleanup(release)
	testwait.Eventually(t, "a probe of the view to read the stream through the hold", func() bool { return reads() > 0 })
	r.clock.advance(privatebucket.FailClosedAfter + time.Second)
	testwait.Eventually(t, "the view to fail closed", func() bool { return !r.viewCurrent() })
	return release
}

// createBucket creates the bucket, empty, as Dispatch does before its first key, as the hub's own
// user. The new bucket holds no key list, so the rig's next put writes one (listKeys).
func (r *privateRig) createBucket(t *testing.T) natsgo.KeyValue {
	t.Helper()
	r.listedMu.Lock()
	r.listed = nil
	r.listedMu.Unlock()
	return testnats.CreateKeyValueOn(t, r.admin, privatebucket.KeyValueConfig(1))
}

// markComplete writes the full-snapshot marker for a fixture whose keys are already installed.
// Integration rows instead run Dispatch's own reconcile.
func (r *privateRig) markComplete(t *testing.T) uint64 {
	t.Helper()
	info, err := r.adminJS.StreamInfo("KV_" + privatebucket.Bucket)
	if err != nil {
		t.Fatal(err)
	}
	return r.putValue(t, privatebucket.Reconciled{ReconciledAt: time.Now().UTC(), Generation: info.Created.UTC()})
}

// openOrCreateBucket is the hub's own user's handle on the bucket, which it creates, empty, as
// createBucket does, when the hub holds none.
func (r *privateRig) openOrCreateBucket(t *testing.T) natsgo.KeyValue {
	t.Helper()
	kv, err := r.adminJS.KeyValue(privatebucket.Bucket)
	if errors.Is(err, natsgo.ErrBucketNotFound) {
		return r.createBucket(t)
	}
	if err != nil {
		t.Fatalf("open the bucket %s as the hub's own user: %v", privatebucket.Bucket, err)
	}
	return kv
}

// bucket is the hub's own user's handle on the bucket, which must exist.
func (r *privateRig) bucket(t *testing.T) natsgo.KeyValue {
	t.Helper()
	kv, err := r.adminJS.KeyValue(privatebucket.Bucket)
	if err != nil {
		t.Fatalf("open the bucket %s as the hub's own user: %v", privatebucket.Bucket, err)
	}
	return kv
}

// projectValue is project key's value, naming channels and people, as Dispatch puts it: private
// since the key's first put, the time of the rig's first projectValue of key since the test last
// deleted the key (deleteKey), which every later put of the key carries unchanged, into a bucket
// the hub lost and the test created again among them.
func (r *privateRig) projectValue(key string, channels, people []string) privatebucket.Project {
	r.firstPutsMu.Lock()
	defer r.firstPutsMu.Unlock()
	since, ok := r.firstPuts[key]
	if !ok {
		since = time.Now()
		if r.firstPuts == nil {
			r.firstPuts = map[string]time.Time{}
		}
		r.firstPuts[key] = since
	}
	return privatebucket.NewProject(key, channels, people, since)
}

// putValue writes value at its key through privatebucket.Encode and returns the write's revision.
// As Dispatch does, it first writes the key list naming the key where the list the rig last wrote
// does not (listKeys), so a view that applied the returned revision applied both. A key list value
// it writes as it is, and takes as the list the rig last wrote.
func (r *privateRig) putValue(t *testing.T, value privatebucket.Value) uint64 {
	t.Helper()
	if list, ok := value.(privatebucket.KeyList); ok {
		r.listedMu.Lock()
		r.listed = map[string]struct{}{}
		for _, key := range list.Keys() {
			r.listed[key] = struct{}{}
		}
		r.listedMu.Unlock()
	} else if value.Key() == privatebucket.ReconciledKey {
		r.listKeys(t)
	} else {
		r.listKeys(t, value.Key())
	}
	data, err := privatebucket.Encode(value, r.admin.MaxPayload())
	if err != nil {
		t.Fatalf("encode the value of %s: %v", value.Key(), err)
	}
	return r.forgeValue(t, value.Key(), data)
}

// listKeys writes the key list, as Dispatch writes it before a key it adds, naming keys beside
// each key the list the rig last wrote names, where that list names any of keys not, and returns
// the write's revision, 0 where it wrote nothing. With no keys it writes the list the rig last
// wrote where the bucket created since holds none: the empty list of a bucket Dispatch holds no key
// in, which Dispatch's reconcile writes into a bucket it created again.
func (r *privateRig) listKeys(t *testing.T, keys ...string) uint64 {
	t.Helper()
	r.listedMu.Lock()
	changed := r.listed == nil
	if changed {
		r.listed = map[string]struct{}{}
	}
	for _, key := range keys {
		if _, named := r.listed[key]; !named {
			r.listed[key], changed = struct{}{}, true
		}
	}
	list := privatebucket.NewKeyList(slices.Collect(maps.Keys(r.listed)))
	r.listedMu.Unlock()
	if !changed {
		return 0
	}
	data, err := privatebucket.Encode(list, r.admin.MaxPayload())
	if err != nil {
		t.Fatalf("encode the key list %v: %v", list.Keys(), err)
	}
	return r.forgeValue(t, privatebucket.KeyListKey, data)
}

// forgeValue writes data at key as it is, a value no encoder made, and returns the write's
// revision. It writes no key list: a row that forges a key Dispatch holds lists it (listKeys).
func (r *privateRig) forgeValue(t *testing.T, key string, data []byte) uint64 {
	t.Helper()
	revision, err := r.bucket(t).Put(key, data)
	if err != nil {
		t.Fatalf("write key %s of the bucket: %v", key, err)
	}
	return revision
}

// deleteKey deletes key from the bucket and returns the last sequence of the bucket's stream once
// it is gone: as Dispatch does after the commit that takes the key out, it deletes the key and then
// writes the key list without it, where the list the rig last wrote names it, so a view that
// applied the returned sequence applied both.
func (r *privateRig) deleteKey(t *testing.T, key string) uint64 {
	t.Helper()
	if err := r.bucket(t).Delete(key); err != nil {
		t.Fatalf("delete key %s of the bucket: %v", key, err)
	}
	r.firstPutsMu.Lock()
	delete(r.firstPuts, key)
	r.firstPutsMu.Unlock()
	r.listedMu.Lock()
	_, named := r.listed[key]
	delete(r.listed, key)
	list := privatebucket.NewKeyList(slices.Collect(maps.Keys(r.listed)))
	r.listedMu.Unlock()
	if named {
		data, err := privatebucket.Encode(list, r.admin.MaxPayload())
		if err != nil {
			t.Fatalf("encode the key list %v: %v", list.Keys(), err)
		}
		r.forgeValue(t, privatebucket.KeyListKey, data)
	}
	info, err := r.adminJS.StreamInfo("KV_" + privatebucket.Bucket)
	if err != nil {
		t.Fatalf("read the bucket's stream after deleting %s: %v", key, err)
	}
	return info.State.LastSeq
}

// token is session's access token listing projects, for person, or, with person "", for a service.
func (r *privateRig) token(session, person string, projects ...string) string {
	return r.tokenAs("access-token-of-"+session, session, person, projects...)
}

// tokenAs is token under the token string token, so one session holds tokens that list different
// projects or name different persons.
func (r *privateRig) tokenAs(token, session, person string, projects ...string) string {
	answer := sessionAnswer(session, person, r.caller.JKT())
	switch {
	case person == "" && len(projects) > 0:
		answer = jobAnswer(session, ciphertoken.ProjectScopePublic, r.caller.JKT())
	case person == "":
		answer = serviceAnswer(session, "example-service", r.caller.JKT())
	}
	answer.Projects = slices.Sorted(slices.Values(projects))
	r.broker.Says(token, answer)
	return token
}

// namedToken is session's access token for person held to the one project (ProjectScopeNamed).
func (r *privateRig) namedToken(session, person, project string) string {
	answer := sessionAnswer(session, person, r.caller.JKT())
	answer.ProjectScope, answer.Projects = ciphertoken.ProjectScopeNamed, []string{project}
	token := "named-token-of-" + session
	r.broker.Says(token, answer)
	return token
}

// call sends a request signed with token through the listener's gates, credential and routes.
func (r *privateRig) call(t *testing.T, method, token, path, body string) *httptest.ResponseRecorder {
	t.Helper()
	recorder := httptest.NewRecorder()
	r.handler.ServeHTTP(recorder, brokerTokenRequest(t, r.caller, method, path, token, body))
	return recorder
}

// callOpen sends a request that presents no credential through the listener's gates and routes, as
// a session with no broker token does: the rig's /v1 takes no shared token, so it is open to a
// caller on loopback.
func (r *privateRig) callOpen(t *testing.T, method, path, body string) *httptest.ResponseRecorder {
	t.Helper()
	request := httptest.NewRequest(method, path, strings.NewReader(body))
	request.Host = "127.0.0.1:9020"
	request.Header.Set("Content-Type", "application/json")
	recorder := httptest.NewRecorder()
	r.handler.ServeHTTP(recorder, request)
	return recorder
}

// callBearer sends a request that presents bearer as its Authorization: Bearer credential through
// the listener's gates, credential and routes: the shared token or a platform identity token, on a
// rig built with bearers, neither of which is a broker token.
func (r *privateRig) callBearer(t *testing.T, method, bearer, path, body string) *httptest.ResponseRecorder {
	t.Helper()
	request := httptest.NewRequest(method, path, strings.NewReader(body))
	request.Host = "127.0.0.1:9020"
	request.Header.Set("Content-Type", "application/json")
	request.Header.Set("Authorization", "Bearer "+bearer)
	recorder := httptest.NewRecorder()
	r.handler.ServeHTTP(recorder, request)
	return recorder
}

// post is call of a POST whose body is fields, encoded.
func (r *privateRig) post(t *testing.T, token, path string, fields map[string]any) *httptest.ResponseRecorder {
	t.Helper()
	body, err := json.Marshal(fields)
	if err != nil {
		t.Fatalf("encode the body of %s: %v", path, err)
	}
	return r.call(t, http.MethodPost, token, path, string(body))
}

// publishFields is the body of a publish of message to topic by the agent session sender.
func publishFields(sender, topic, message string) map[string]any {
	return map[string]any{"topic": topic, "source": "agent", "source_session": sender, "message": message}
}

// sendFields is the body of a send of message to target by the agent session sender, naming
// project when it is not empty.
func sendFields(sender, target, message, project string) map[string]any {
	body := map[string]any{"target_session": target, "source": "agent", "source_session": sender, "message": message}
	if project != "" {
		body["project"] = project
	}
	return body
}

// forgedValue is a value no encoder made, written to a key of the bucket as it is (forgeValue): a
// JetStream API answer, which privatebucket.Decode refuses as no record of any key.
const forgedValue = `{"type":"io.nats.jetstream.api.v1.stream_info_response","error":{"code":503,"err_code":10039,"description":"jetstream not enabled for account"}}`

// slackEvent posts a signed message event of channel to the Slack route; it returns its dedupe key.
func (r *privateRig) slackEvent(t *testing.T, channel, text string) (*httptest.ResponseRecorder, string) {
	t.Helper()
	return r.slackThreadEvent(t, channel, "", text)
}

// slackThreadEvent posts a signed message event of channel, with thread_ts when threadTS is
// non-empty, to the Slack route; it returns its dedupe key.
func (r *privateRig) slackThreadEvent(t *testing.T, channel, threadTS, text string) (*httptest.ResponseRecorder, string) {
	t.Helper()
	eventID := "Ev" + strconv.FormatInt(time.Now().UnixNano(), 36)
	event := map[string]any{"type": "message", "channel": channel, "user": "U0RIG", "text": text, "ts": "1700000000.000200"}
	if threadTS != "" {
		event["thread_ts"] = threadTS
	}
	body, err := json.Marshal(map[string]any{
		"type": "event_callback", "event_id": eventID, "team_id": privateRigSlackTeam,
		"event": event,
	})
	if err != nil {
		t.Fatalf("encode a Slack event: %v", err)
	}
	recorder := httptest.NewRecorder()
	r.handler.ServeHTTP(recorder, slackDelivery(time.Now(), string(body)))
	return recorder, "slack." + eventID
}

// privateSession is a session the rig registered over /v1, its relay stand-in and its frames.
type privateSession struct {
	id, token string
	standIn   *sessionStandIn
	mu        sync.Mutex
	frames    []relayedFrame
}

// startSession starts session's relay stand-in and registers it under token over /v1 for topics.
func (r *privateRig) startSession(t *testing.T, token, session string, topics ...string) *privateSession {
	t.Helper()
	standIn := startSessionStandIn(t, r.adminURL, session, answerDone)
	r.register(t, token, session, topics...)
	return &privateSession{id: session, token: token, standIn: standIn}
}

// startOpenSession starts session's relay stand-in and registers it over /v1 for topics with no
// credential at all (callOpen): a session that presents no broker token.
func (r *privateRig) startOpenSession(t *testing.T, session string, topics ...string) *privateSession {
	t.Helper()
	standIn := startSessionStandIn(t, r.adminURL, session, answerDone)
	requireStatus(t, r.callOpen(t, http.MethodPost, "/v1/interests/subscribe", consumerRegistration(session, "epoch-1", topics...)),
		http.StatusOK, "the registration of "+session+" with no credential")
	return &privateSession{id: session, standIn: standIn}
}

// register registers session under token over /v1 for topics, in consumer mode, with no relay
// stand-in: a session whose process reads none of its frames, so its consumer acknowledges none.
func (r *privateRig) register(t *testing.T, token, session string, topics ...string) {
	t.Helper()
	if answer := r.call(t, http.MethodPost, token, "/v1/interests/subscribe", consumerRegistration(session, "epoch-1", topics...)); answer.Code != http.StatusOK {
		t.Fatalf("register %s following %v: status %d %s; want 200", session, topics, answer.Code, answer.Body.String())
	}
}

// claim has session claim role under token over /v1/roles/set, naming replaced as the session it
// replaces (previous_session_id) when it is not empty, and fails the test unless it is granted.
func (r *privateRig) claim(t *testing.T, token, session, role, replaced string) {
	t.Helper()
	fields := map[string]any{"session_id": session, "role": role}
	if replaced != "" {
		fields["previous_session_id"] = replaced
	}
	requireStatus(t, r.post(t, token, "/v1/roles/set", fields), http.StatusOK, session+"'s claim of "+role)
}

// stop ends session under token as a session that shuts down does: it hands role back (when not
// empty), deregisters, and its consumer is deleted with a record of its floor.
func (r *privateRig) stop(t *testing.T, token, session, role string) {
	t.Helper()
	if role != "" {
		requireStatus(t, r.post(t, token, "/v1/interests/unsubscribe", map[string]any{"session_id": session, "topics": []string{contracts.RoleTopicPrefix + role}}),
			http.StatusOK, session+"'s release of "+role)
	}
	requireStatus(t, r.call(t, http.MethodDelete, token, "/v1/sessions/"+session, ""), http.StatusOK, session+"'s deregistration")
	r.awaitNoConsumer(t, session)
}

// withLegionAgent puts a Legion agent registry holding entry on the listener, states that entry's
// Legion project answers, and puts the hand-off over the registry and the view on the routes and on
// the durable's configuration, as main.go wires it (legionHandoff.privateProjects). The durable's
// handler is built again from that configuration: newPrivateRig built it from a copy that held no
// hand-off, where main.go builds it only after the hand-off. A roleLane rig's lane keeps the handler
// it was connected with, which holds no hand-off, so a row that needs the lane after the hand-off
// must build its rig with the hand-off first.
func (r *privateRig) withLegionAgent(t *testing.T, entry legionagents.Entry) {
	t.Helper()
	agents, err := legionagents.Open(t.Context(), r.deps.client.Conn, legionagents.WithReplicas(1))
	if err != nil {
		t.Fatalf("open the legion agent registry: %v", err)
	}
	putLegionAgent(t, agents, entry)
	ctx, cancel := context.WithTimeout(context.Background(), 10*time.Second)
	defer cancel()
	if _, err := agents.PutProject(ctx, entry.LegionProject, legionagents.Project{Answering: true, UpdatedAt: time.Now().UTC().Format("2006-01-02T15:04:05Z")}); err != nil {
		t.Fatalf("state that the Legion project %s answers: %v", entry.LegionProject, err)
	}
	r.deps.legionAgents = newLegionAgentRegistry(agents)
	r.deps.handoff = newLegionHandoff(r.deps.client, r.deps.registry, r.deps.sessions, r.deps.legionAgents, r.harness.config.logger, r.view)
	r.deps.delivery.handoff = r.deps.handoff
	r.harness.config.handoff = r.deps.handoff
	r.harness.handler = durableTestHandler(t, r.harness.config)
}

// coreWatch is what the hub's own user heard over core NATS on the subjects a row watches.
type coreWatch chan *natsgo.Msg

// watchCore subscribes the hub's own user to subjects over core NATS, flushed, so every message
// published on one of them from here on is in the watch.
func (r *privateRig) watchCore(t *testing.T, subjects ...string) coreWatch {
	t.Helper()
	watch := make(coreWatch, 64)
	for _, subject := range subjects {
		subscription, err := r.admin.ChanSubscribe(subject, watch)
		if err != nil {
			t.Fatalf("subscribe to %s over core NATS: %v", subject, err)
		}
		t.Cleanup(func() { _ = subscription.Unsubscribe() })
	}
	if err := r.admin.Flush(); err != nil {
		t.Fatalf("flush the core subscriptions to %v: %v", subjects, err)
	}
	return watch
}

// heard is every message w took within window.
func (w coreWatch) heard(window time.Duration) []*natsgo.Msg {
	var heard []*natsgo.Msg
	deadline := time.After(window)
	for {
		select {
		case message := <-w:
			heard = append(heard, message)
		case <-deadline:
			return heard
		}
	}
}

// bindDurable binds a durable of the test's own named name, filtered on subjects, to the
// listener's durable handler over a copy of its configuration that logs to the returned buffer,
// so a row reads what that durable alone did with each message it took.
func (r *privateRig) bindDurable(t *testing.T, name string, subjects ...string) *cmdtest.LockedBuffer {
	t.Helper()
	logs := &cmdtest.LockedBuffer{}
	cfg := r.harness.config
	cfg.logger = logging.NewWithWriter("durable", logs)
	config := natsgo.ConsumerConfig{
		Durable: name, DeliverSubject: natsgo.NewInbox(), FilterSubjects: subjects,
		AckPolicy: natsgo.AckExplicitPolicy, AckWait: consumerAckWait, MaxAckPending: consumerMaxAckPending, MaxDeliver: consumerMaxDeliver,
	}
	if _, err := r.harness.client.JS().AddConsumer(bus.Stream, &config); err != nil {
		t.Fatalf("create the durable %s on %v: %v", name, subjects, err)
	}
	subscription, err := r.harness.client.JS().Subscribe("", jetStreamDeliveryHandler(cfg), natsgo.Bind(bus.Stream, name), natsgo.ManualAck())
	if err != nil {
		t.Fatalf("bind the durable %s: %v", name, err)
	}
	t.Cleanup(func() { _ = subscription.Unsubscribe() })
	return logs
}

// awaitFrame waits for the frame s took of the message whose event id is eventID and returns it.
func (s *privateSession) awaitFrame(t *testing.T, eventID string) relayedFrame {
	t.Helper()
	s.mu.Lock()
	defer s.mu.Unlock()
	match := func(frame relayedFrame) bool { return frame.item.EventID == eventID }
	if index := slices.IndexFunc(s.frames, match); index >= 0 {
		return s.frames[index]
	}
	deadline := time.After(listenerWaitBound(t))
	for {
		select {
		case frame := <-s.standIn.frames:
			s.frames = append(s.frames, frame)
			if match(frame) {
				return frame
			}
		case <-deadline:
			t.Fatalf("session %s took no frame of event %s in the time it was given; it took %v", s.id, eventID, frameEvents(s.frames))
		}
	}
}

// requireNoFrame fails the test when s took a frame of the message whose event id is eventID,
// among the frames it took already or within window.
func (s *privateSession) requireNoFrame(t *testing.T, eventID string, window time.Duration) {
	t.Helper()
	if took := s.framesOf(eventID, window); took != 0 {
		t.Fatalf("session %s took %d frames of event %s, want none", s.id, took, eventID)
	}
}

// framesOf is how many frames of the message whose event id is eventID s took: those it took
// already, those its stand-in takes within window, and those its stand-in holds when window ends.
// The held ones are taken after the deadline, so a window of 0, whose deadline and a held frame
// select may find ready at once, still counts every frame the stand-in holds.
func (s *privateSession) framesOf(eventID string, window time.Duration) int {
	s.mu.Lock()
	defer s.mu.Unlock()
	deadline := time.After(window)
	for taking := true; taking; {
		select {
		case frame := <-s.standIn.frames:
			s.frames = append(s.frames, frame)
		case <-deadline:
			taking = false
		}
	}
	s.takeHeld()
	took := 0
	for _, frame := range s.frames {
		if frame.item.EventID == eventID {
			took++
		}
	}
	return took
}

// takeHeld takes every frame the stand-in holds now, without waiting for one. s.mu is held.
func (s *privateSession) takeHeld() {
	for {
		select {
		case frame := <-s.standIn.frames:
			s.frames = append(s.frames, frame)
		default:
			return
		}
	}
}

// The lines the relay logs as it acknowledges a session's frame undelivered: one in the private
// form of a project the session's admission does not see (dropPrivateFrame), and one the
// limited-member rule withholds (acknowledgeWithheld).
const (
	relayDroppedLine  = "session relay withheld a frame of a closing or private project the session does not see"
	relayWithheldLine = "listener withheld a frame from a limited member's session"
)

// requireWithheld fails the test unless the relay itself withholds from s the message of event
// eventID stored on subject: it waits until the relay has decided the message, by line naming s and
// subject among the rig's log lines past the first from bytes, or by a frame of it at s, and then
// wants no frame. A message no filter of s's consumer takes never reaches the relay, so the wait
// runs out unmet rather than pass on the filter.
func (r *privateRig) requireWithheld(t *testing.T, s *privateSession, line string, from int, subject, eventID string) {
	t.Helper()
	testwait.Eventually(t, fmt.Sprintf("the relay to withhold or send %s the message of %s on %s", s.id, eventID, subject), func() bool {
		logged := linesIn(r.harness.logs.String()[from:], line, map[string]any{"session_id": s.id, "subject": subject})
		return len(logged) > 0 || s.framesOf(eventID, 0) > 0
	})
	s.requireNoFrame(t, eventID, 0)
}

// requireHeld fails the test unless the relay holds from s, unacknowledged, the message at seq of
// event eventID: the relay gives a frame it holds back to the server (holdPrivateFrame), which
// delivers it again. It waits until s's consumer has delivered the stream through seq and delivered
// a message again (Delivered.Stream at or past seq, NumRedelivered above 0), or has every message
// through seq acknowledged, and then wants the message unacknowledged (the ack floor below seq) and
// no frame of it at s. A relay that sends the frame has it acknowledged on the session's answer,
// and a message the consumer never delivers it never delivers again, so neither passes.
func (r *privateRig) requireHeld(t *testing.T, s *privateSession, seq uint64, eventID string) {
	t.Helper()
	info := r.awaitConsumer(t, fmt.Sprintf("the consumer of %s to deliver the message at %d again, or to have it acknowledged", s.id, seq), s.id, func(info *jetstream.ConsumerInfo) bool {
		return info.AckFloor.Stream >= seq || info.Delivered.Stream >= seq && info.NumRedelivered > 0
	})
	if info.AckFloor.Stream >= seq {
		t.Fatalf("the consumer of %s has every message through %d acknowledged, the message at %d the relay must hold among them", s.id, info.AckFloor.Stream, seq)
	}
	s.requireNoFrame(t, eventID, 0)
}

// holdPrivateFilter holds session's lock, so no write of its consumer's filter by the listener runs
// meanwhile (a registration's, a relay restart's, or the refilter's at a change of the view:
// storedFilterWrite), and makes the consumer filter on project's form of each form of topic
// (contracts.TopicForms), as an admission that sees project gives it (withPrivateFilters), writing
// each the consumer does not carry into its filter itself: a frame of project on topic then
// reaches the relay, whose own checks alone stand between it and the session. A relay that
// restarts waits for the lock, so the lock is taken once the session's relay is pulling (a pull
// waits on its consumer). release puts back the filter it found and lets the lock go; a second
// call does nothing, and the row's end makes one.
func (r *privateRig) holdPrivateFilter(t *testing.T, session, project, topic string) (release func()) {
	t.Helper()
	r.awaitConsumer(t, "the relay of "+session+" to pull its consumer", session, func(info *jetstream.ConsumerInfo) bool { return info.NumWaiting > 0 })
	unlock := r.deps.consumers.locks.lock(session)
	found := r.filters(t, session)
	held := slices.Clone(found)
	for _, form := range contracts.TopicForms(topic) {
		if want := contracts.PrivateSubject(project, form); !slices.Contains(held, want) {
			held = append(held, want)
		}
	}
	restore := func() {}
	if len(held) > len(found) {
		if err := r.consumers.UpdateFilter(context.Background(), session, held); err != nil {
			unlock()
			t.Fatalf("write %s's form of %s into the filter of %s: %v", project, topic, session, err)
		}
		restore = func() {
			if err := r.consumers.UpdateFilter(context.Background(), session, found); err != nil {
				t.Errorf("put back the filter %v of %s: %v", found, session, err)
			}
		}
	}
	release = sync.OnceFunc(func() {
		restore()
		unlock()
	})
	t.Cleanup(release)
	return release
}

// envoySubject is the subject a frame names in its Envoy-Subject header (relayHeaderSubject).
func envoySubject(frame relayedFrame) string {
	return frame.msg.Header.Get(relayHeaderSubject)
}

// privateRigStored is one message the stream holds, with its sequence, its stored subject, the
// message id it was stored under (Nats-Msg-Id) and its body.
type privateRigStored struct {
	seq     uint64
	subject string
	msgID   string
	data    []byte
	item    contracts.Envelope
}

// lastSeq is the stream's last sequence now, the sequence a later storedSince reads past.
func (r *privateRig) lastSeq(t *testing.T) uint64 {
	t.Helper()
	info, err := r.adminJS.StreamInfo(bus.Stream)
	if err != nil {
		t.Fatalf("read the stream %s: %v", bus.Stream, err)
	}
	return info.State.LastSeq
}

// storedSince is each message the stream holds past sequence after, up to its last sequence when
// the read begins, with the subject it was stored on. A message stored after that is a later
// read's.
func (r *privateRig) storedSince(t *testing.T, after uint64) []privateRigStored {
	t.Helper()
	var stored []privateRigStored
	last := r.lastSeq(t)
	for seq := after + 1; seq <= last; seq++ {
		message, err := r.adminJS.GetMsg(bus.Stream, seq)
		if err != nil {
			if errors.Is(err, natsgo.ErrMsgNotFound) {
				continue
			}
			t.Fatalf("read message %d of the stream %s: %v", seq, bus.Stream, err)
		}
		var item contracts.Envelope
		if err := json.Unmarshal(message.Data, &item); err != nil {
			t.Fatalf("decode message %d on %s: %v", seq, message.Subject, err)
		}
		stored = append(stored, privateRigStored{seq: seq, subject: message.Subject, msgID: message.Header.Get(natsgo.MsgIdHdr), data: message.Data, item: item})
	}
	return stored
}

// awaitStored waits for a message match takes past sequence after (one stored off a route's answer).
func (r *privateRig) awaitStored(t *testing.T, after uint64, what string, match func(privateRigStored) bool) privateRigStored {
	t.Helper()
	return testwait.Until(t, what, func() (privateRigStored, bool) {
		for _, message := range r.storedSince(t, after) {
			if match(message) {
				return message, true
			}
		}
		return privateRigStored{}, false
	})
}

// subjectsOf is the stored subject of each message past sequence after whose envelope match takes.
func (r *privateRig) subjectsOf(t *testing.T, after uint64, match func(contracts.Envelope) bool) []string {
	t.Helper()
	var subjects []string
	for _, message := range r.storedSince(t, after) {
		if match(message.item) {
			subjects = append(subjects, message.subject)
		}
	}
	return subjects
}

// answerCode is the code of a /v1 error answer (listenerwire.APIError.Code), "" for none.
func answerCode(recorder *httptest.ResponseRecorder) string {
	var answer struct {
		Code string `json:"code"`
	}
	_ = json.Unmarshal(recorder.Body.Bytes(), &answer)
	return answer.Code
}

// TestPrivateSessionCountsAFrameItsStandInHolds: a frame the stand-in holds already is counted by
// a wait of no window, which a select that may take the ready deadline before the ready frame
// would miss half the time, so requireNoFrame(…, 0) fails on every leaked frame it is shown.
func TestPrivateSessionCountsAFrameItsStandInHolds(t *testing.T) {
	t.Parallel()
	session := &privateSession{id: "ses_held", standIn: &sessionStandIn{frames: make(chan relayedFrame, 1)}}
	session.standIn.frames <- relayedFrame{item: contracts.Envelope{EventID: "evt_held"}}
	if took := session.framesOf("evt_held", 0); took != 1 {
		t.Fatalf("a wait of no window counted %d frames of the frame the stand-in held, want 1", took)
	}
}
