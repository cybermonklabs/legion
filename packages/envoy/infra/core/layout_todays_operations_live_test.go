package core_test

import (
	"context"
	"encoding/json"
	"errors"
	"maps"
	"slices"
	"strconv"
	"strings"
	"testing"
	"time"

	natsserver "github.com/nats-io/nats-server/v2/server"
	natsgo "github.com/nats-io/nats.go"
	"github.com/nats-io/nats.go/jetstream"
	"github.com/nats-io/nats.go/micro"
	"github.com/stretchr/testify/require"

	"github.com/sjawhar/envoy/infra/core"
	"github.com/sjawhar/envoy/internal/bus"
	"github.com/sjawhar/envoy/internal/testwait"
	"github.com/sjawhar/envoy/listenerwire/native"
	"github.com/sjawhar/envoy/natsgrant"
	"github.com/sjawhar/envoy/natslayout"
	"github.com/sjawhar/envoy/natslayout/reviewed"
	"github.com/sjawhar/envoy/topology"
)

// todayStaticKinds are the reviewed kinds the rig's static users run the operations of. A
// listener host's user and a host's run the listener's, and a webhook listener's host user the
// webhook listener's, since their grants are built on that listener's grant.
var todayStaticKinds = map[string]string{
	rigListener:     natsgrant.KindListener,
	rigListenerHost: natsgrant.KindListener,
	rigWebhook:      natsgrant.KindWebhookListener,
	rigDispatch:     natsgrant.KindDispatch,
	rigHost:         natsgrant.KindListener,
	rigDaemon:       natsgrant.KindDaemon,
	rigSessions:     natslayout.KindSession,
}

// Every operation today's grants allow succeeds through CLIENTS' imports with real clients. On the
// first hold's render, where CLIENTS imports JETSTREAM's whole API, and on the containment cut's,
// where it imports each store's calls one by one, every static user of the rig and, through the
// callout, a client of each kind the reviewed placements put in CLIENTS at that step sit in
// CLIENTS. Each runs the reviewed supported operations of its kind (reviewed.SupportedOperations)
// that cross at the step: a static user those its rendered grant admits, and its core publishes,
// and a callout client all of its kind's. A stored publish and a key write get a PubAck naming the
// stream that captures them, whose count rises; a core publish reaches another CLIENTS subscriber;
// each JetStream request is answered with no API error and names what it asked for, a stream
// create the stream it made, a stream update, sent with the stream's own configuration, the stream
// it updated, a leader step-down as requireStepDownAnswer says, a pull delivers a message of its
// consumer, and an acknowledgement is confirmed and takes its message from the consumer's pending
// count. Each static user of the listener's kind also writes and reads back, as its grant admits,
// the keys that name its machine or a session, which no reviewed row can carry (todayOwnKeys), its
// refusal record among them, and is refused another machine's refusal record. Between two test
// users of CLIENTS a nested request, answered after a stream info of the responder's own, carries
// that info, and an SDK service answers. At the first
// hold, where JETSTREAM exports each inbox root whole to CLIENTS, each push consumer a client makes
// today delivers into CLIENTS in today's form, under the root its connection takes: the store side
// makes it, the client subscribes its deliver subject, and the stored message reaches the client.
// These are envoy-dispatch's three durables and key watches under each Dispatch client, a
// listener's durable and key watches under each static member of the listener family, and Edge's
// under its own root; each durable's acknowledgement is confirmed. At the containment cut each push
// consumer a client makes today, on a connection whose inbox prefix is its per-account prefix,
// delivers into CLIENTS: envoy-dispatch's three durables on the notification stream and its key
// watches of the redelivery, CI state and merge-state buckets, under each Dispatch client, and a
// listener's durable on the notification stream and a key watch in each other store account it
// makes consumers in, by each member of the listener family and by
// Edge; each durable's acknowledgement is confirmed. The same push consumer on a connection of the
// bare inbox root delivers nothing, nor does a listener's in LEGACY and ROLECLAIMS on a connection
// under nats.go's root's per-account prefix, which neither exports: the server finds no subscriber
// of its deliver subject in the store account and keeps the message pending. The per-account
// prefix is the form a client takes after its client switch, so a client not yet switched delivers
// to no client at the cut. Each store account no listener makes a push consumer in exports the
// listener family's per-account prefix all the same: in MAILBOXES, ROLELEASES, ROLESUCCESSION,
// PRESENCE, REDELIVERY and STORE a push consumer the store side makes on a stream of the account
// delivers into CLIENTS under a listener's per-account prefix there, and the same push consumer
// delivering under the listener's bare root delivers nothing (listener-export-<account word>). The
// accounts of those rows and of todayListenerAccounts are together the containment declaration's
// store accounts, so a new store account fails until a row drives its export
// (listener-rows-cover-every-store-account).
func TestEveryOperationTodaysGrantsAllowSucceedsThroughCLIENTS(t *testing.T) {
	t.Parallel()
	static := []string{rigListener, rigListenerHost, rigWebhook, rigDispatch, rigHost, rigDaemon, rigSessions}
	for _, run := range layoutSteps {
		t.Run(string(run), func(t *testing.T) {
			t.Parallel()
			step := string(run)
			var clients []todayClient
			for _, name := range static {
				clients = append(clients, todayClient{name: name, kind: todayStaticKinds[name], static: true})
			}
			clients = append(clients, todayServices(t, step)...)
			d := startTodayRig(t, run, clients)
			for _, c := range clients {
				t.Run(c.name, func(t *testing.T) { d.drive(t, step, c) })
			}
			for _, m := range todayFamily {
				if member, ok := d.family[m.name]; ok {
					t.Run("family-"+m.name, func(t *testing.T) { d.switchedFamily(t, member, m.name) })
				}
			}
			if member, ok := d.family[rigListener]; ok {
				t.Run("listener-rows-cover-every-store-account", func(t *testing.T) {
					var stores, driven []string
					for _, a := range natsLayout(t, run).StoreAccounts() {
						stores = append(stores, a.Name)
					}
					for _, a := range todayListenerAccounts {
						driven = append(driven, a.account)
					}
					for _, a := range listenerExports {
						driven = append(driven, a.account)
					}
					require.ElementsMatch(t, stores, driven, "the store accounts whose listener-family export a row drives (todayListenerAccounts and listenerExports)")
				})
				for _, a := range listenerExports {
					t.Run("listener-export-"+natslayout.AccountWord(a.account), func(t *testing.T) { d.listenerExport(t, member, rigListener, a.account, a.stream) })
				}
			}
			t.Run("nested-request", d.nestedRequest)
			t.Run("sdk-reply", d.sdkReply)
		})
	}
}

// todayClient is a real client of CLIENTS the test drives: the name of its subtest, a static
// user's name or service-<kind> for the callout's client, the reviewed kind whose operations it
// runs, and whether it is the rig's static user.
type todayClient struct {
	name, kind string
	static     bool
}

// todayCrossings are the reviewed operations of kind that cross into a store account at step.
func todayCrossings(kind, step string) []reviewed.SupportedOperation {
	return slices.DeleteFunc(reviewed.SupportedOperations(), func(op reviewed.SupportedOperation) bool {
		return op.Kind != kind || !op.Crosses || !op.AppliesTo(step)
	})
}

// todayServices are a client of each kind of the rig's services that the reviewed placements put
// in CLIENTS at step with a reviewed operation crossing there, and every kind CLIENTS holds with
// such an operation has one.
func todayServices(t *testing.T, step string) []todayClient {
	t.Helper()
	placements := reviewed.Placements(step)
	var clients []todayClient
	for _, s := range rigServices {
		placed := reviewed.Placement{Occupant: reviewed.Occupant{Kind: s.kind, User: s.user}, Account: natslayout.ClientsAccount}
		if slices.Contains(placements, placed) && len(todayCrossings(s.kind, step)) > 0 {
			clients = append(clients, todayClient{name: "service-" + s.kind, kind: s.kind})
		}
	}
	for _, op := range reviewed.SupportedOperations() {
		inClients := slices.ContainsFunc(placements, func(p reviewed.Placement) bool {
			return p.Kind == op.Kind && p.Account == natslayout.ClientsAccount
		})
		if op.Crosses && op.AppliesTo(step) && inClients {
			require.True(t, slices.ContainsFunc(clients, func(c todayClient) bool { return c.kind == op.Kind }),
				"CLIENTS holds %s at %s, whose %s crosses, and the rig admits no client of it", op.Kind, step, op.Subject)
		}
	}
	return clients
}

// todayCaptures are the subjects of the streams a stored publish of today's clients lands in.
func todayCaptures() map[string][]string {
	return map[string][]string{
		bus.Stream:                bus.StreamCarriedSubjects(),
		topology.CIEventsStream:   {topology.CIEventsSubjects},
		topology.CICopiesStream:   {topology.CICopiesSubjects},
		topology.CIReceiptsStream: {topology.CIReceiptsSubjects},
	}
}

// todayCall is what a reviewed operation's subject names: a JetStream API request's operation, its
// tokens after $JS.API. up to the stream ("ACK" for an acknowledgement); the stream it reaches, the
// capturing one for a stored publish, a key write's bucket stream, "" for none; the consumer it
// names; and what follows them, a direct get's subject or a consumer create's filter.
type todayCall struct {
	api, stream, consumer, rest string
}

// todayCallOf is what op's subject names.
func todayCallOf(t *testing.T, op reviewed.SupportedOperation) todayCall {
	t.Helper()
	tokens := strings.Split(op.Subject, ".")
	switch {
	case strings.HasPrefix(op.Subject, "$JS.API."):
		api := tokens[2:]
		if len(api) == 1 {
			return todayCall{api: api[0]}
		}
		named := 2
		if api[1] == "MSG" || api[1] == "LEADER" {
			named = 3
		}
		call := todayCall{api: strings.Join(api[:named], ".")}
		if len(api) == named {
			return call
		}
		call.stream = api[named]
		rest := api[named+1:]
		if api[0] == "CONSUMER" && call.api != "CONSUMER.LIST" && call.api != "CONSUMER.NAMES" {
			call.consumer, rest = rest[0], rest[1:]
		}
		call.rest = strings.Join(rest, ".")
		return call
	case strings.HasPrefix(op.Subject, "$JS.ACK."):
		return todayCall{api: "ACK", stream: tokens[2], consumer: tokens[3]}
	case strings.HasPrefix(op.Subject, "$KV."):
		return todayCall{stream: kvStream(tokens[1])}
	case op.Operation == reviewed.OperationCorePublish:
		return todayCall{}
	}
	for stream, subjects := range todayCaptures() {
		if slices.ContainsFunc(subjects, func(subject string) bool { return natsserver.SubjectMatchesFilter(op.Subject, subject) }) {
			return todayCall{stream: stream}
		}
	}
	t.Fatalf("no stream of the test captures %s's %s of %s", op.Kind, op.Operation, op.Subject)
	return todayCall{}
}

// todayRig is one step's server with the streams today's operations reach, each made in the
// account the step holds it in, with a store-side connection there: a seed message in each, and a
// message on each subject a reviewed direct get reads. The watcher, a test user of CLIENTS allowed
// every subscription, receives the core publishes; the responder and the requester make the
// nested request and the SDK call; at the containment cut each member of todayFamily has its
// switched user (todaySwitched), by name.
type todayRig struct {
	hub     *rigHub
	s       *rigServer
	sides   map[string]*rigClient
	streams map[string]jetstream.Stream
	// filters are the filter subjects of the consumers a reviewed consumer create names one for,
	// by <stream>.<consumer>.
	filters              map[string]string
	watcher              *rigClient
	responder, requester *rigStatic
	family               map[string]*rigStatic
}

func startTodayRig(t *testing.T, step natslayout.Step, clients []todayClient) *todayRig {
	t.Helper()
	kinds := map[string]bool{}
	for _, c := range clients {
		kinds[c.kind] = true
	}
	var crossings []reviewed.SupportedOperation
	for _, kind := range slices.Sorted(maps.Keys(kinds)) {
		crossings = append(crossings, todayCrossings(kind, string(step))...)
	}
	needed := map[string]bool{}
	for _, op := range crossings {
		if call := todayCallOf(t, op); call.stream != "" {
			needed[call.stream] = true
		}
	}
	if kinds[natsgrant.KindListener] {
		for _, k := range todayOwnKeys(rigListener) {
			needed[kvStream(k.bucket)] = true
		}
	}
	watcher := &rigStatic{name: "fixture-today-watcher", account: natslayout.ClientsAccount, grant: natsgrant.Permissions{Publish: []string{"layout.today.watcher"}, Subscribe: []string{">"}}}
	d := &todayRig{
		sides:     map[string]*rigClient{},
		streams:   map[string]jetstream.Stream{},
		filters:   map[string]string{},
		responder: &rigStatic{name: "fixture-today-responder", account: natslayout.ClientsAccount, grant: natsgrant.Permissions{Publish: []string{"$JS.API.>", "$SRV.>", "_INBOX.>"}, Subscribe: []string{"layout.>", "$SRV.>", "_INBOX.>"}}},
		requester: &rigStatic{name: "fixture-today-requester", account: natslayout.ClientsAccount, grant: natsgrant.Permissions{Publish: []string{"layout.>"}, Subscribe: []string{"_INBOX.>"}}},
		family:    map[string]*rigStatic{},
	}
	users := []*rigStatic{watcher, d.responder, d.requester}
	for _, account := range todayListenerAccounts {
		needed[account.stream] = true
	}
	for kind := range kinds {
		for _, p := range todayPushConsumers(kind) {
			needed[p.stream] = true
		}
	}
	if step == natslayout.StepContainment {
		for _, m := range todayFamily {
			d.family[m.name] = todaySwitched(t, m.name, m.kind, m.webhook)
			users = append(users, d.family[m.name])
		}
		for _, account := range listenerExports {
			needed[account.stream] = true
		}
	}
	streams := slices.Sorted(maps.Keys(needed))
	sides, added := storeSides(t, natsLayout(t, step), streams...)
	in := productionInputs(t, []string{rigEdge})
	r := startStepRig(t, step, &in, "released", append(added, users...)...)
	d.hub, d.s = r.hub, r.s
	d.watcher = static(t, r.s.url, watcher.name, watcher.seed)
	byAccount := map[string]*rigClient{}
	for _, stream := range streams {
		side := sides[stream]
		if byAccount[side.account] == nil {
			byAccount[side.account] = static(t, r.s.url, side.name, side.seed)
		}
		d.sides[stream] = byAccount[side.account]
		s, err := rigJetStream(t, d.sides[stream].Conn).CreateStream(rigContext(t), jetstream.StreamConfig{
			Name: stream, Subjects: todaySubjects(t, stream), Storage: jetstream.MemoryStorage, AllowDirect: true,
		})
		require.NoError(t, err, "the store side's create of %s", stream)
		d.streams[stream] = s
		storeOn(t, d.sides[stream].Conn, d.seed(t, stream), "seed")
	}
	for _, op := range crossings {
		call := todayCallOf(t, op)
		switch {
		case call.api == "DIRECT.GET" && call.rest != "":
			storeOn(t, d.sides[call.stream].Conn, call.rest, "seeded")
		case call.api == "CONSUMER.CREATE" && call.rest != "":
			d.filters[call.stream+"."+call.consumer] = call.rest
		}
	}
	return d
}

// todaySubjects are the subjects the test makes stream with: a bucket's keys, the role mailboxes'
// test family (mailboxTestFamily) for the mailbox stream, the captures, or else the subjects
// topology declares for the store.
func todaySubjects(t *testing.T, stream string) []string {
	t.Helper()
	if bucket, ok := strings.CutPrefix(stream, "KV_"); ok {
		return []string{"$KV." + bucket + ".>"}
	}
	if stream == native.MailboxStream {
		return []string{mailboxTestFamily}
	}
	if subjects, ok := todayCaptures()[stream]; ok {
		return subjects
	}
	declared := topology.Declared()
	i := slices.IndexFunc(declared, func(s topology.Store) bool { return s.Name() == stream })
	require.GreaterOrEqual(t, i, 0, "the test makes no stream %s", stream)
	return declared[i].Config().Subjects
}

// seed is a subject stream captures, which a consumer of it with no filter delivers.
func (d *todayRig) seed(t *testing.T, stream string) string {
	t.Helper()
	return strings.NewReplacer("*", "seed", ">", "seed").Replace(todaySubjects(t, stream)[0])
}

// deliverable is a subject call's consumer delivers: its filter, else stream's seed subject.
func (d *todayRig) deliverable(t *testing.T, call todayCall) string {
	t.Helper()
	if filter := d.filters[call.stream+"."+call.consumer]; filter != "" {
		return filter
	}
	return d.seed(t, call.stream)
}

// consumerConfig is the pull durable the test makes as call's consumer, the store side and the
// clients alike, so a client's create of one the store side made changes nothing.
func (d *todayRig) consumerConfig(call todayCall) jetstream.ConsumerConfig {
	return jetstream.ConsumerConfig{Name: call.consumer, Durable: call.consumer, AckPolicy: jetstream.AckExplicitPolicy, FilterSubject: d.filters[call.stream+"."+call.consumer]}
}

// ensureConsumer makes call's consumer on the store side unless it is there, and returns it.
func (d *todayRig) ensureConsumer(t *testing.T, call todayCall) jetstream.Consumer {
	t.Helper()
	consumer, err := rigJetStream(t, d.sides[call.stream].Conn).CreateOrUpdateConsumer(rigContext(t), call.stream, d.consumerConfig(call))
	require.NoError(t, err, "the store side's create of %s.%s", call.stream, call.consumer)
	return consumer
}

// connect connects as c and returns the publish rules the render gives a static user, nil for the
// callout's client.
func (d *todayRig) connect(t *testing.T, c todayClient) (*rigClient, *core.Rules) {
	t.Helper()
	if !c.static {
		conn, err := service(t, d.s.url, c.kind, "", "")
		require.NoError(t, err, "the callout refused %s", c.kind)
		return conn, nil
	}
	i := slices.IndexFunc(d.hub.auth.Users, func(u core.User) bool { return u.Name == c.name })
	require.GreaterOrEqual(t, i, 0, "the rig renders no user %s", c.name)
	u := d.hub.auth.Users[i]
	if !u.HasSeed {
		return mustConnect(t, d.s.url, c.name), u.Publish
	}
	return static(t, d.s.url, c.name, d.hub.seeds[c.name]), u.Publish
}

// drive connects as c, requires CLIENTS to hold it, and runs each operation of c's kind it runs at
// step, each its own subtest, then deletes every consumer they name, so the next client makes its
// own. The callout's client runs each crossing of its kind with no read of its grant, which Cipher
// builds and TestEveryAdmittedKindsStoreOperationCrossesIntoItsAccount holds to admit every
// crossing, and no core publish, which that test holds no grant to; a static user runs each
// crossing and core publish its rendered grant admits. At the containment cut c then makes each
// push consumer of todayPushConsumers its grant admits twice: on a connection whose inbox prefix
// is its root's per-account prefix, and on its connection of the bare root; and Edge makes a
// listener's push consumers in JETSTREAM, LEGACY, ROLECLAIMS and CISTATE (todayListenerAccounts).
func (d *todayRig) drive(t *testing.T, step string, c todayClient) {
	conn, publish := d.connect(t, c)
	var grant *clientsGrant
	if publish != nil {
		grant = &clientsGrant{allow: publish.Allow, deny: publish.Deny}
	}
	require.Equal(t, natslayout.ClientsAccount, d.s.account(t, conn.Conn), "%s's account", c.name)
	var ops []reviewed.SupportedOperation
	for _, op := range reviewed.SupportedOperations() {
		switch {
		case op.Kind != c.kind || !op.AppliesTo(step):
		case grant == nil && op.Crosses:
			ops = append(ops, op)
		case grant != nil && (op.Crosses || op.Operation == reviewed.OperationCorePublish) && grant.admits(op.Subject):
			ops = append(ops, op)
		}
	}
	require.NotEmpty(t, ops, "%s runs no operation of %s at %s", c.name, c.kind, step)
	for _, op := range ops {
		t.Run(op.Operation+"/"+op.Subject, func(t *testing.T) { d.run(t, conn, op) })
	}
	for _, op := range ops {
		call := todayCallOf(t, op)
		if call.consumer == "" {
			continue
		}
		err := rigJetStream(t, d.sides[call.stream].Conn).DeleteConsumer(rigContext(t), call.stream, call.consumer)
		if !errors.Is(err, jetstream.ErrConsumerNotFound) {
			require.NoError(t, err, "the store side's delete of %s.%s", call.stream, call.consumer)
		}
	}
	machine, root := d.identity(t, c)
	if c.static && c.kind == natsgrant.KindListener {
		t.Run("own-keys", func(t *testing.T) { d.ownKeyWrites(t, conn, grant, machine) })
	}
	if step != string(natslayout.StepContainment) {
		d.pushesToday(t, conn, grant, c, machine)
		return
	}
	if c.kind == natsgrant.KindEdgeListener {
		under := func(t *testing.T, inbox string) *rigClient { return d.connectUnder(t, c, inbox) }
		d.switchedAccounts(t, conn, under, machine, func(account string) string { return todayPrefix(root, account) })
	}
	for _, p := range todayPushConsumers(c.kind) {
		if grant != nil && !grant.admits(p.createSubject()) {
			continue
		}
		t.Run("push/"+p.label, func(t *testing.T) { d.pushSwitched(t, d.connectUnder(t, c, todayPrefix(root, p.account)), p) })
		t.Run("unswitched/"+p.label, func(t *testing.T) { d.pushUnswitched(t, conn, p) })
	}
}

// todayOwnKey is a key a listener of machine writes that names that machine or a session, so no
// reviewed row can carry it, with its bucket.
type todayOwnKey struct{ bucket, key string }

// todayOwnKeys are machine's lease, a session's last-seen key and a refusal record of machine's
// durable.
func todayOwnKeys(machine string) []todayOwnKey {
	return []todayOwnKey{
		{bus.ListenerStateBucket, bus.ListenerLeaseKey(machine)},
		{bus.LastSeenBucket, bus.LastSeenPrefix + "s1"},
		{bus.RefusalsBucket, bus.RefusalPrefix(bus.ListenerDurable(machine)) + "d1.s1"},
	}
}

// ownKeyWrites: c, a static user of the listener's kind for machine, reaches through CLIENTS'
// imports each key of todayOwnKeys its rendered grant admits, its refusal record among them: the
// bucket's stream info where the grant admits it, the key's write, stored, and the key's direct get,
// which answers the stored value. Another machine's refusal record is refused it, write and get.
func (d *todayRig) ownKeyWrites(t *testing.T, conn *rigClient, grant *clientsGrant, machine string) {
	for _, k := range todayOwnKeys(machine) {
		stream := kvStream(k.bucket)
		subject := "$KV." + k.bucket + "." + k.key
		if k.bucket == bus.RefusalsBucket {
			require.True(t, grant.admits(subject), "%s's grant refuses its own refusal record %s", machine, subject)
		}
		if !grant.admits(subject) {
			continue
		}
		if info := "$JS.API.STREAM.INFO." + stream; grant.admits(info) {
			require.Equal(t, stream, streamInfoName(t, requireAPIAnswer(t, conn.Conn, info, nil).Data))
		}
		requireStored(t, conn.Conn, d.streams[stream], subject)
		get := "$JS.API.DIRECT.GET." + stream + "." + subject
		require.True(t, grant.admits(get), "%s's grant writes %s and has no direct get of it", machine, subject)
		answer := requireAPIAnswer(t, conn.Conn, get, nil)
		require.Empty(t, answer.Header.Get("Status"), "%s found no message: %v", get, answer.Header)
		require.Equal(t, "stored", string(answer.Data), "%s's value", subject)
	}
	other := "$KV." + bus.RefusalsBucket + "." + bus.RefusalPrefix(bus.ListenerDurable("another-machine")) + "d1.s1"
	requireRefusedPublish(t, conn, other, conn.NewInbox(), []byte("refused"))
	requireRefusedPublish(t, conn, "$JS.API.DIRECT.GET."+kvStream(bus.RefusalsBucket)+"."+other, conn.NewInbox(), nil)
}

// pushesToday: at the first hold, where JETSTREAM exports each inbox root whole to CLIENTS, each
// push consumer c makes today, as its grant admits the create, delivers to conn, c's connection of
// its own root, as pushSwitched requires. The store side makes each, so the row shows the delivery
// alone. They are todayPushConsumers' of c's kind and, where c is a static member of todayFamily or
// Edge, the listener's of machine on each stream of todayListenerAccounts, labelled by the stream.
func (d *todayRig) pushesToday(t *testing.T, conn *rigClient, grant *clientsGrant, c todayClient, machine string) {
	pushes := todayPushConsumers(c.kind)
	listens := c.kind == natsgrant.KindEdgeListener
	for _, m := range todayFamily {
		listens = listens || c.static && m.name == c.name
	}
	if listens {
		for _, a := range todayListenerAccounts {
			p := todayListenerPush(machine, a.account, a.stream)
			p.label = a.stream
			pushes = append(pushes, p)
		}
	}
	for _, p := range pushes {
		if grant != nil && !grant.admits(p.createSubject()) {
			continue
		}
		p.fixture = true
		t.Run("push/"+p.label, func(t *testing.T) { d.pushSwitched(t, conn, p) })
	}
}

// todayPrefix is root's per-account inbox prefix in account, <root>.<account word>, JETSTREAM's
// word being notifications. At the containment cut a push delivery reaches CLIENTS only under such
// a prefix, while a request reply comes back through the service import's response under either
// prefix.
func todayPrefix(root, account string) string {
	return root + "." + natslayout.AccountWord(account)
}

// todayListenerAccounts are the store accounts a listener makes consumers in, each with a stream
// of it: the notification stream, whose durable a listener makes, and a bucket it watches in each
// other; and whether the account exports nats.go's root's per-account prefix to CLIENTS at the
// containment cut. LEGACY and ROLECLAIMS export none: at the cut only the listener family and
// Edge watch there, each under its own prefix.
var todayListenerAccounts = []struct {
	account, stream string
	defaultRoot     bool
}{
	{natslayout.JetStreamAccount, bus.Stream, true},
	{natslayout.LegacyAccount, kvStream(bus.InterestBucket), false},
	{natslayout.RoleClaimsAccount, kvStream(bus.RoleClaimBucket), false},
	{natslayout.CIStateAccount, kvStream(bus.CIStateBucket), true},
}

// todayFamily are the rig's listener family, every static user that runs a listener, by the kind
// and webhook input core.KindGrant renders its grant from, Dispatch's listener among them.
var todayFamily = []struct {
	name    string
	kind    core.UserKind
	webhook bool
}{
	{rigListener, core.KindListener, false},
	{rigListenerHost, core.KindListenerHost, false},
	{rigWebhook, core.KindListenerHost, true},
	{rigHost, core.KindHost, false},
	{rigDispatch, core.KindDispatch, false},
}

// todaySwitched is a test user of CLIENTS under the grant core.KindGrant renders for a member of
// the listener family, whose one inbox subscribe is nats.go's _INBOX.>, with a subscribe of its
// per-account prefixes added. No rendered grant holds that subscribe, so the rows run this test
// user.
func todaySwitched(t *testing.T, name string, kind core.UserKind, webhook bool) *rigStatic {
	t.Helper()
	grant, ok := core.KindGrant(kind, name, webhook)
	require.True(t, ok)
	return &rigStatic{name: "fixture-switched-" + name, account: natslayout.ClientsAccount, grant: natsgrant.Permissions{
		Publish: grant.Publish.Allow, PublishDeny: grant.Publish.Deny,
		Subscribe: append(slices.Clone(grant.Subscribe.Allow), natsgrant.ReplyRoot+".listener."+name+".>"), SubscribeDeny: grant.Subscribe.Deny,
	}}
}

// switchedFamily is switchedAccounts for a member of the listener family, whose per-account
// prefixes are listenerPrefix's and whose bare root is nats.go's. In each account that exports no
// per-account prefix of nats.go's root, the member's same push consumer on a connection under that
// prefix, <root>.<account word>, delivers nothing either.
func (d *todayRig) switchedFamily(t *testing.T, member *rigStatic, machine string) {
	c := static(t, d.s.url, member.name, member.seed)
	require.Equal(t, natslayout.ClientsAccount, d.s.account(t, c.Conn), "%s's account", member.name)
	under := func(t *testing.T, inbox string) *rigClient {
		return static(t, d.s.url, member.name, member.seed, natsgo.CustomInboxPrefix(inbox))
	}
	d.switchedAccounts(t, c, under, machine, func(account string) string { return listenerPrefix(machine, account) })
	for _, a := range todayListenerAccounts {
		if a.defaultRoot {
			continue
		}
		p := todayListenerPush(machine, a.account, a.stream)
		t.Run("default-"+p.label, func(t *testing.T) {
			d.pushUnswitched(t, under(t, todayPrefix(strings.TrimSuffix(natsgo.InboxPrefix, "."), a.account)), p)
		})
	}
}

// switchedAccounts: in each store account of todayListenerAccounts, the listener of machine makes
// the push consumer it makes there (todayListenerPush) on a connection under(prefix(account)),
// whose inbox prefix is its per-account prefix, and the same on base, its connection of its bare
// root.
func (d *todayRig) switchedAccounts(t *testing.T, base *rigClient, under func(t *testing.T, inbox string) *rigClient, machine string, prefix func(account string) string) {
	for _, a := range todayListenerAccounts {
		p := todayListenerPush(machine, a.account, a.stream)
		t.Run(p.label, func(t *testing.T) { d.pushSwitched(t, under(t, prefix(a.account)), p) })
		t.Run("unswitched-"+p.label, func(t *testing.T) { d.pushUnswitched(t, base, p) })
	}
}

// listenerExports are the store accounts no listener makes a push consumer in at the containment
// cut, which export the listener family's per-account prefix to CLIENTS as every store account
// does, each with a stream of it: the role mailboxes, the role leases, the role succession, the
// presence bucket, the webhook redelivery records and the last-seen bucket.
var listenerExports = []struct{ account, stream string }{
	{natslayout.MailboxesAccount, native.MailboxStream},
	{natslayout.RoleLeasesAccount, kvStream(bus.RoleLeasesBucket)},
	{natslayout.RoleSuccessionAccount, kvStream(bus.RoleSuccessionBucket)},
	{natslayout.PresenceAccount, kvStream(native.PresenceBucket)},
	{natslayout.RedeliveryAccount, kvStream(bus.WebhookRedeliveryBucket)},
	{natslayout.StoreAccount, kvStream(bus.LastSeenBucket)},
}

// listenerExport: a push consumer the store side makes on stream in account, since no client's
// consumer create crosses from it, delivering to an inbox of member, the listener family's member
// of machine, under its per-account prefix there, delivers into CLIENTS (pushSwitched); a second
// delivering to an inbox of member's bare root delivers nothing (pushUnswitched).
func (d *todayRig) listenerExport(t *testing.T, member *rigStatic, machine, account, stream string) {
	p := todayPush{label: natslayout.AccountWord(account), account: account, stream: stream, name: "fixture-listener-export", fixture: true}
	if bucket, ok := strings.CutPrefix(stream, "KV_"); ok {
		p.filter, p.subject = "$KV."+bucket+".>", "$KV."+bucket+".switched"
	}
	d.pushSwitched(t, static(t, d.s.url, member.name, member.seed, natsgo.CustomInboxPrefix(listenerPrefix(machine, account))), p)
	p.name += "-unswitched"
	d.pushUnswitched(t, static(t, d.s.url, member.name, member.seed), p)
}

// todayListenerPush is the push consumer the listener of machine makes on stream in account: its
// durable on the notification stream, a key watch of a bucket's stream, labelled by the account's
// word.
func todayListenerPush(machine, account, stream string) todayPush {
	word := natslayout.AccountWord(account)
	if stream == bus.Stream {
		return todayPush{label: word, account: account, stream: stream, name: bus.ListenerDurable(machine), acks: true}
	}
	return todayKeyWatch(word, account, strings.TrimPrefix(stream, "KV_"), "watch-"+bus.ListenerSpelling(machine))
}

// connectUnder connects as c again with inbox as its inbox prefix.
func (d *todayRig) connectUnder(t *testing.T, c todayClient, inbox string) *rigClient {
	t.Helper()
	if !c.static {
		conn, err := service(t, d.s.url, c.kind, "", inbox)
		require.NoError(t, err, "the callout refused %s", c.kind)
		return conn
	}
	return static(t, d.s.url, c.name, d.hub.seeds[c.name], natsgo.CustomInboxPrefix(inbox))
}

// todayPush is a push consumer a client makes today: its subtest label, the store account that
// holds its stream, the stream, its name, the filter it takes ("" for every subject), a subject
// that filter takes ("" for the stream's seed subject), whether it is a durable that takes
// acknowledgements or, when not, a key watch as nats.go makes one, and whether the store side
// makes it in the client's place.
type todayPush struct {
	label, account, stream, name, filter, subject string
	acks, fixture                                 bool
}

// todayKeyWatch is a watch of bucket's keys, held in account, a push consumer named name and
// labelled label.
func todayKeyWatch(label, account, bucket, name string) todayPush {
	return todayPush{label: label, account: account, stream: kvStream(bucket), name: name, filter: "$KV." + bucket + ".>", subject: "$KV." + bucket + ".switched"}
}

// createSubject is the consumer create the client sends, with the filter in its subject where it
// has one, as nats.go sends it.
func (p todayPush) createSubject() string {
	subject := "$JS.API.CONSUMER.CREATE." + p.stream + "." + p.name
	if p.filter != "" {
		subject += "." + p.filter
	}
	return subject
}

// todayPushConsumers are the push consumers that a client of kind makes today other than a
// listener's (switchedAccounts): envoy-dispatch's three durables on the notification stream, each
// with the filter its intake takes, and its key watches: the webhook redelivery index's and
// records' scans (internal/dispatch/redeliver) of the redelivery bucket in REDELIVERY, and in
// CISTATE the CI records' watches (internal/cistore, internal/dispatch/delivery) of the CI state
// bucket, the merge-state reads (internal/mergestate) of the merge-state bucket and its
// private-projects writer's listing (internal/bus/private_projects_writer.go) of the
// private-projects bucket. A listener and a webhook listener, which are no edge listener, list
// that bucket too (cmd/listener/private_projects.go), on nats.go's root, as Dispatch's writer
// does. Each listing is KeyValue.HeldEntries' watch.
func todayPushConsumers(kind string) []todayPush {
	switch kind {
	case natsgrant.KindDispatch:
		return []todayPush{
			{label: bus.DispatchDeliveryDurable, account: natslayout.JetStreamAccount, stream: bus.Stream, name: bus.DispatchDeliveryDurable, filter: "notifications.github.>", subject: "notifications.github.acme.repo.push", acks: true},
			{label: bus.DispatchJobDurable, account: natslayout.JetStreamAccount, stream: bus.Stream, name: bus.DispatchJobDurable, filter: "notifications.github.*.*.job.>", subject: "notifications.github.acme.repo.job.done", acks: true},
			{label: bus.DispatchLegionStateDurable, account: natslayout.JetStreamAccount, stream: bus.Stream, name: bus.DispatchLegionStateDurable, filter: "notifications.legion.*.state", subject: "notifications.legion.p1.state", acks: true},
			todayKeyWatch("watch-redelivery", natslayout.RedeliveryAccount, bus.WebhookRedeliveryBucket, "watch-dispatch-redelivery"),
			todayKeyWatch("watch-ci-state", natslayout.CIStateAccount, bus.CIStateBucket, "watch-dispatch-ci-state"),
			todayKeyWatch("watch-merge-state", natslayout.CIStateAccount, bus.MergeStateBucket, "watch-dispatch-merge-state"),
			todayKeyWatch("watch-private-projects", natslayout.CIStateAccount, bus.PrivateProjectsBucket, "watch-dispatch-private-projects"),
		}
	case natsgrant.KindListener:
		return []todayPush{todayKeyWatch("watch-private-projects", natslayout.CIStateAccount, bus.PrivateProjectsBucket, "watch-listener-private-projects")}
	case natsgrant.KindWebhookListener:
		return []todayPush{todayKeyWatch("watch-private-projects", natslayout.CIStateAccount, bus.PrivateProjectsBucket, "watch-webhook-private-projects")}
	}
	return nil
}

// identity is c's machine id and inbox root: a static user's name, which the rig renders it for,
// and nats.go's root; the callout entry's machine id and the inbox prefix it connects with.
func (d *todayRig) identity(t *testing.T, c todayClient) (machine, root string) {
	t.Helper()
	root = strings.TrimSuffix(natsgo.InboxPrefix, ".")
	if c.static {
		return c.name, root
	}
	s := rigService(t, c.kind)
	if s.inbox != "" {
		root = s.inbox
	}
	return strings.Split(s.entry, "/")[1], root
}

// pushConsumer has c subscribe a fresh inbox of its own, under its inbox prefix as nats.go makes
// one, and create p delivering there, or the store side create it for a fixture, starting at the
// stream's message start, or at its next message where start is 0, and returns the inbox, its
// subscription and the create's answer; the store side deletes the consumer once the test ends.
func (d *todayRig) pushConsumer(t *testing.T, c *rigClient, p todayPush, start uint64) (string, *natsgo.Subscription, jetstream.ConsumerInfo) {
	t.Helper()
	deliver := c.NewInbox()
	sub, err := c.SubscribeSync(deliver)
	require.NoError(t, err)
	require.NoError(t, c.Flush())
	side := d.sides[p.stream]
	t.Cleanup(func() {
		err := rigJetStream(t, side.Conn).DeleteConsumer(context.Background(), p.stream, p.name)
		if !errors.Is(err, jetstream.ErrConsumerNotFound) {
			require.NoError(t, err, "the store side's delete of %s.%s", p.stream, p.name)
		}
	})
	// A key watch is the ordered push consumer nats.go's watch creates: no acknowledgements, one
	// delivery, flow control with idle heartbeats, in memory with one replica.
	config := jetstream.ConsumerConfig{
		Name: p.name, DeliverSubject: deliver, FilterSubject: p.filter, DeliverPolicy: jetstream.DeliverNewPolicy,
		AckPolicy: jetstream.AckNonePolicy, MaxDeliver: 1, FlowControl: true, IdleHeartbeat: 5 * time.Second, MemoryStorage: true, Replicas: 1,
	}
	if p.acks {
		config = jetstream.ConsumerConfig{
			Name: p.name, Durable: p.name, DeliverSubject: deliver, FilterSubject: p.filter, DeliverPolicy: jetstream.DeliverNewPolicy,
			AckPolicy: jetstream.AckExplicitPolicy,
		}
	}
	if start != 0 {
		config.DeliverPolicy, config.OptStartSeq = jetstream.DeliverByStartSequencePolicy, start
	}
	body, err := json.Marshal(struct {
		Stream string                   `json:"stream_name"`
		Config jetstream.ConsumerConfig `json:"config"`
	}{p.stream, config})
	require.NoError(t, err)
	var created jetstream.ConsumerInfo
	creator := c.Conn
	if p.fixture {
		creator = side.Conn
	}
	answer := requireAPIAnswer(t, creator, p.createSubject(), body)
	require.NoError(t, json.Unmarshal(answer.Data, &created), "%s", answer.Data)
	require.Equal(t, p.name, created.Name)
	return deliver, sub, created
}

// pushed stores body on a subject p takes from the store side and returns its stream sequence.
func (d *todayRig) pushed(t *testing.T, p todayPush, body string) uint64 {
	t.Helper()
	subject := p.subject
	if subject == "" {
		subject = d.seed(t, p.stream)
	}
	return storeOn(t, d.sides[p.stream].Conn, subject, body)
}

// pushInfo is p's consumer info as the store side reads it from the server.
func (d *todayRig) pushInfo(t *testing.T, p todayPush) jetstream.ConsumerInfo {
	t.Helper()
	var info jetstream.ConsumerInfo
	answer := requireAPIAnswer(t, d.sides[p.stream].Conn, "$JS.API.CONSUMER.INFO."+p.stream+"."+p.name, nil)
	require.NoError(t, json.Unmarshal(answer.Data, &info), "%s", answer.Data)
	return info
}

// pushSwitched: with p delivering to an inbox of c under a prefix p's store account exports to
// CLIENTS, a per-account prefix at the containment cut or a whole root at the first hold, the
// server finds c's subscription there (push_bound) and c receives the stored message in CLIENTS;
// where p takes acknowledgements, c's is confirmed and moves the consumer's acknowledgement floor,
// and else the consumer counts the one delivery.
func (d *todayRig) pushSwitched(t *testing.T, c *rigClient, p todayPush) {
	deliver, sub, created := d.pushConsumer(t, c, p, 0)
	require.True(t, created.PushBound, "%s's account finds no subscriber of %s", p.stream, deliver)
	d.pushed(t, p, "pushed")
	msg, err := sub.NextMsg(testwait.UntilGiveUp(t))
	for err == nil && msg.Header.Get("Status") != "" {
		msg, err = sub.NextMsg(testwait.UntilGiveUp(t))
	}
	require.NoError(t, err, "no delivery on %s", deliver)
	require.Equal(t, "pushed", string(msg.Data))
	require.True(t, strings.HasPrefix(msg.Reply, "$JS.ACK."+p.stream+"."+p.name+"."), "%s delivered %q, no message of %s", deliver, msg.Reply, p.name)
	if !p.acks {
		require.EqualValues(t, 1, d.pushInfo(t, p).Delivered.Consumer, "%s's deliveries", p.name)
		return
	}
	requireAPIAnswer(t, c.Conn, msg.Reply, []byte("+ACK"))
	info := d.pushInfo(t, p)
	require.Zero(t, info.NumAckPending, "the acknowledgement on %s left its message pending", msg.Reply)
	require.EqualValues(t, 1, info.AckFloor.Consumer, "%s's acknowledgement floor", p.name)
}

// pushUnswitched: with p delivering to an inbox of c under a prefix no export of p's account to
// CLIENTS covers, its bare root or a per-account prefix the account does not export, and starting
// at a message the store side stored, the server finds no subscriber of the deliver subject in
// that account though c holds one in CLIENTS, and keeps the stored message pending and
// undelivered, so none reaches c. The per-account prefix is the form a client takes after its
// client switch, so an unswitched client's delivery reaches no client at the cut.
func (d *todayRig) pushUnswitched(t *testing.T, c *rigClient, p todayPush) {
	// The server raises a consumer's pending count for a message stored after the consumer was made
	// only when its signal goroutine runs, which may come after the publish acknowledgement; a
	// consumer made at a stored message counts it from the stream as the server makes it.
	start := d.pushed(t, p, "unswitched")
	deliver, sub, created := d.pushConsumer(t, c, p, start)
	require.False(t, created.PushBound, "%s's account finds a subscriber of %s", p.stream, deliver)
	info := d.pushInfo(t, p)
	require.False(t, info.PushBound, "%s's account finds a subscriber of %s", p.stream, deliver)
	require.EqualValues(t, 1, info.NumPending, "%s holds no stored message for %s", p.name, deliver)
	require.Zero(t, info.Delivered.Consumer, "%s delivered on %s", p.name, deliver)
	pending, _, err := sub.Pending()
	require.NoError(t, err)
	require.Zero(t, pending, "%s reached CLIENTS", deliver)
}

// run runs op from c and requires the server's success.
func (d *todayRig) run(t *testing.T, c *rigClient, op reviewed.SupportedOperation) {
	t.Helper()
	call := todayCallOf(t, op)
	switch op.Operation {
	case reviewed.OperationStoredPublish, reviewed.OperationKVPut:
		requireStored(t, c.Conn, d.streams[call.stream], op.Subject)
	case reviewed.OperationCorePublish:
		sub, err := d.watcher.SubscribeSync(op.Subject)
		require.NoError(t, err)
		defer func() { _ = sub.Unsubscribe() }()
		require.NoError(t, d.watcher.Flush())
		require.NoError(t, c.Publish(op.Subject, []byte("core")))
		require.NoError(t, c.Flush())
		msg, err := sub.NextMsg(testwait.UntilGiveUp(t))
		require.NoError(t, err, "%s reached no CLIENTS subscriber", op.Subject)
		require.Equal(t, "core", string(msg.Data))
	case reviewed.OperationAck:
		consumer := d.ensureConsumer(t, call)
		storeOn(t, d.sides[call.stream].Conn, d.deliverable(t, call), "acked")
		batch, err := consumer.Fetch(1, jetstream.FetchMaxWait(testwait.UntilGiveUp(t)))
		require.NoError(t, err)
		var delivered []jetstream.Msg
		for msg := range batch.Messages() {
			delivered = append(delivered, msg)
		}
		require.NoError(t, batch.Error())
		require.Len(t, delivered, 1, "the store side's pull of %s.%s", call.stream, call.consumer)
		before := todayAckPending(t, consumer)
		requireAPIAnswer(t, c.Conn, delivered[0].Reply(), []byte("+ACK"))
		require.Equal(t, before-1, todayAckPending(t, consumer), "the acknowledgement on %s left its message pending", delivered[0].Reply())
	case reviewed.OperationRequest:
		d.request(t, c, op.Subject, call)
	default:
		t.Fatalf("the test runs no %s operation (%s)", op.Operation, op.Subject)
	}
}

// request sends c's JetStream API request on subject, which names call, with the body it takes,
// and requires an answer with no error that names what it asked for.
func (d *todayRig) request(t *testing.T, c *rigClient, subject string, call todayCall) {
	t.Helper()
	if call.consumer != "" && call.api != "CONSUMER.CREATE" {
		d.ensureConsumer(t, call)
	}
	switch call.api {
	case "INFO", "STREAM.NAMES", "STREAM.LIST", "CONSUMER.NAMES", "CONSUMER.LIST":
		requireAPIAnswer(t, c.Conn, subject, nil)
	case "STREAM.INFO":
		require.Equal(t, call.stream, streamInfoName(t, requireAPIAnswer(t, c.Conn, subject, nil).Data))
	case "STREAM.PURGE", "CONSUMER.DELETE":
		answer := requireAPIAnswer(t, c.Conn, subject, nil)
		require.True(t, succeeded(t, answer), "%s: %s", subject, answer.Data)
	case "STREAM.MSG.GET":
		info, err := d.streams[call.stream].Info(rigContext(t))
		require.NoError(t, err)
		last := info.State.LastSeq
		var got struct {
			Message struct {
				Seq uint64 `json:"seq"`
			} `json:"message"`
		}
		answer := requireAPIAnswer(t, c.Conn, subject, []byte(`{"seq":`+strconv.FormatUint(last, 10)+`}`))
		require.NoError(t, json.Unmarshal(answer.Data, &got), "%s", answer.Data)
		require.Equal(t, last, got.Message.Seq, "%s's message", subject)
	case "DIRECT.GET":
		require.NotEmpty(t, call.rest, "the test makes no direct get by sequence (%s)", subject)
		answer := requireAPIAnswer(t, c.Conn, subject, nil)
		require.Empty(t, answer.Header.Get("Status"), "%s found no message: %v", subject, answer.Header)
		require.Equal(t, call.rest, answer.Header.Get("Nats-Subject"), "%s's message", subject)
	case "CONSUMER.CREATE":
		body, err := json.Marshal(struct {
			Stream string                   `json:"stream_name"`
			Config jetstream.ConsumerConfig `json:"config"`
		}{call.stream, d.consumerConfig(call)})
		require.NoError(t, err)
		require.Equal(t, call.consumer, todayConsumerName(t, requireAPIAnswer(t, c.Conn, subject, body).Data))
	case "CONSUMER.INFO", "CONSUMER.RESET":
		require.Equal(t, call.consumer, todayConsumerName(t, requireAPIAnswer(t, c.Conn, subject, nil).Data))
	case "CONSUMER.PAUSE":
		until := time.Now().Add(time.Hour).UTC().Format(time.RFC3339Nano)
		require.True(t, todayPaused(t, requireAPIAnswer(t, c.Conn, subject, []byte(`{"pause_until":"`+until+`"}`)).Data), "%s did not pause it", subject)
		// The store side resumes it, so the client's pull of it delivers.
		require.False(t, todayPaused(t, requireAPIAnswer(t, d.sides[call.stream].Conn, subject, []byte(`{}`)).Data))
	case "CONSUMER.MSG.NEXT":
		storeOn(t, d.sides[call.stream].Conn, d.deliverable(t, call), "pulled")
		expires := strconv.FormatInt(int64(testwait.UntilGiveUp(t)), 10)
		msg := requireAPIAnswer(t, c.Conn, subject, []byte(`{"batch":1,"expires":`+expires+`}`))
		require.Empty(t, msg.Header.Get("Status"), "%s delivered no message: %v", subject, msg.Header)
		require.True(t, strings.HasPrefix(msg.Reply, "$JS.ACK."+call.stream+"."+call.consumer+"."), "%s delivered %q, no message of its consumer", subject, msg.Reply)
	case "STREAM.CREATE":
		// The store side made the stream, so it deletes it, the client's create makes it again with
		// the store side's configuration, and the store side stores the seed the other operations read.
		require.NoError(t, rigJetStream(t, d.sides[call.stream].Conn).DeleteStream(rigContext(t), call.stream))
		body, err := json.Marshal(jetstream.StreamConfig{Name: call.stream, Subjects: todaySubjects(t, call.stream), Storage: jetstream.MemoryStorage, AllowDirect: true})
		require.NoError(t, err)
		require.Equal(t, call.stream, streamInfoName(t, requireAPIAnswer(t, c.Conn, subject, body).Data))
		storeOn(t, d.sides[call.stream].Conn, d.seed(t, call.stream), "seed")
	case "STREAM.UPDATE":
		info, err := d.streams[call.stream].Info(rigContext(t))
		require.NoError(t, err)
		body, err := json.Marshal(info.Config)
		require.NoError(t, err)
		require.Equal(t, call.stream, streamInfoName(t, requireAPIAnswer(t, c.Conn, subject, body).Data))
	case "STREAM.LEADER.STEPDOWN", "CONSUMER.LEADER.STEPDOWN":
		requireStepDownAnswer(t, c.Conn, subject)
	default:
		t.Fatalf("the test makes no %s request (%s)", call.api, subject)
	}
}

// todayConsumerName is the name of the consumer whose info data answers.
func todayConsumerName(t *testing.T, data []byte) string {
	t.Helper()
	var info struct {
		Name string `json:"name"`
	}
	require.NoError(t, json.Unmarshal(data, &info), "%s", data)
	return info.Name
}

// todayPaused is whether the pause answer data says its consumer is paused.
func todayPaused(t *testing.T, data []byte) bool {
	t.Helper()
	var answer struct {
		Paused bool `json:"paused"`
	}
	require.NoError(t, json.Unmarshal(data, &answer), "%s", data)
	return answer.Paused
}

// todayAckPending is consumer's count of delivered and unacknowledged messages.
func todayAckPending(t *testing.T, consumer jetstream.Consumer) int {
	t.Helper()
	info, err := consumer.Info(rigContext(t))
	require.NoError(t, err)
	return info.NumAckPending
}

// nestedRequest is a nested request: the responder answers the requester's request with its own
// stream info of the notification stream, the info's data when JetStream answers and the error it
// got when not, which the requester then reads.
func (d *todayRig) nestedRequest(t *testing.T) {
	responder, requester := static(t, d.s.url, d.responder.name, d.responder.seed), static(t, d.s.url, d.requester.name, d.requester.seed)
	nested := "layout.today.nested"
	_, err := responder.Subscribe(nested, func(m *natsgo.Msg) {
		info, err := responder.Request("$JS.API.STREAM.INFO."+bus.Stream, nil, testwait.UntilGiveUp(t))
		if err != nil {
			_ = m.Respond([]byte(err.Error()))
			return
		}
		_ = m.Respond(info.Data)
	})
	require.NoError(t, err)
	require.NoError(t, responder.Flush())
	reply, err := requester.Request(nested, nil, testwait.UntilGiveUp(t))
	require.NoError(t, err, "the nested request")
	require.Nil(t, apiErrorOf(reply), "the responder's stream info: %s", reply.Data)
	require.Equal(t, bus.Stream, streamInfoName(t, reply.Data))
}

// sdkReply is an SDK service's reply: the responder's service answers the requester's request.
func (d *todayRig) sdkReply(t *testing.T) {
	responder, requester := static(t, d.s.url, d.responder.name, d.responder.seed), static(t, d.s.url, d.requester.name, d.requester.seed)
	svc, err := micro.AddService(responder.Conn, micro.Config{Name: "layout-today", Version: "0.0.1",
		Endpoint: &micro.EndpointConfig{Subject: "layout.today.service", Handler: micro.HandlerFunc(func(req micro.Request) { _ = req.Respond([]byte("served")) })}})
	require.NoError(t, err)
	t.Cleanup(func() { _ = svc.Stop() })
	require.NoError(t, responder.Flush(), "the service's subscriptions reached no server")
	reply, err := requester.Request("layout.today.service", nil, testwait.UntilGiveUp(t))
	require.NoError(t, err, "the SDK service's reply")
	require.Equal(t, "served", string(reply.Data))
}

// ciCopyAdvisories are the CI copy stream's create and delete advisories, which the webhook
// listener host watches (natsgrant.WebhookListenerHost) and the server publishes in the account
// that holds the stream.
var ciCopyAdvisories = []string{
	"$JS.EVENT.ADVISORY.STREAM.CREATED." + topology.CICopiesStream,
	"$JS.EVENT.ADVISORY.STREAM.DELETED." + topology.CICopiesStream,
}

// At each step the webhook listener host, under its rendered grant in CLIENTS, receives the CI copy
// stream's create and delete advisories when the stream's holder makes the stream and deletes it.
func TestTheWebhookListenerHostSeesTheCICopyStreamsAdvisories(t *testing.T) {
	t.Parallel()
	for _, step := range layoutSteps {
		t.Run(string(step), func(t *testing.T) {
			t.Parallel()
			sides, added := storeSides(t, natsLayout(t, step), topology.CICopiesStream)
			r := startStepRig(t, step, nil, "", added...)
			webhook := static(t, r.s.url, rigWebhook, r.hub.seeds[rigWebhook])
			require.Equal(t, natslayout.ClientsAccount, r.s.account(t, webhook.Conn), "the webhook listener host's account")
			var subs []*natsgo.Subscription
			for _, advisory := range ciCopyAdvisories {
				sub, err := webhook.SubscribeSync(advisory)
				require.NoError(t, err)
				subs = append(subs, sub)
			}
			require.NoError(t, webhook.Flush())
			side := static(t, r.s.url, sides[topology.CICopiesStream].name, sides[topology.CICopiesStream].seed)
			createIn(t, side.Conn, topology.CICopiesStream, topology.CICopiesSubjects)
			require.NoError(t, rigJetStream(t, side.Conn).DeleteStream(rigContext(t), topology.CICopiesStream))
			for i, sub := range subs {
				msg, err := sub.NextMsg(testwait.UntilGiveUp(t))
				require.NoError(t, err, "%s did not reach the webhook listener host", ciCopyAdvisories[i])
				require.Equal(t, ciCopyAdvisories[i], msg.Subject)
			}
		})
	}
}
