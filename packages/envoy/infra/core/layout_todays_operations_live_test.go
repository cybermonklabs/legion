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
// it updated, a leader step-down as requireStepDownAnswer says, a batched direct get is answered with
// each message of its batch and then its end, a pull delivers a message of its consumer, and an
// acknowledgement is confirmed and takes its message from the consumer's pending count.
// Each static user of the listener's kind also writes and reads back, as its grant admits,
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
//
// At each step each listener, webhook listener and Dispatch, static and through the callout,
// subscribes its own machine's per-account prefix of every store account, and is refused another
// machine's and the role service's replies to its own machine, which lie beside the per-account
// prefixes. The user that a host's sessions share is refused all of them (account-replies).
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

type todayClient struct {
	name, kind string
	static     bool
}

func todayCrossings(kind, step string) []reviewed.SupportedOperation {
	return slices.DeleteFunc(reviewed.SupportedOperations(), func(op reviewed.SupportedOperation) bool {
		return op.Kind != kind || !op.Crosses || !op.AppliesTo(step)
	})
}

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

func todayCaptures() map[string][]string {
	return map[string][]string{
		bus.Stream:                            bus.StreamCapturableSubjects(),
		topology.CIEventsStream:               {topology.CIEventsSubjects},
		topology.CICopiesStream:               {topology.CICopiesSubjects},
		topology.CIReceiptsStream:             {topology.CIReceiptsSubjects},
		topology.KeptNoticesStream:            {topology.KeptNoticesSubjects, topology.MarkedExpirySubject},
		topology.ControllerFeedReceiptsStream: {topology.ControllerFeedReceiptSubjects},
	}
}

type todayCall struct {
	api, stream, consumer, rest string
}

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

type todayRig struct {
	hub                  *rigHub
	s                    *rigServer
	sides                map[string]*rigClient
	streams              map[string]jetstream.Stream
	filters              map[string]string
	directGets           map[string][]string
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
		sides:      map[string]*rigClient{},
		streams:    map[string]jetstream.Stream{},
		filters:    map[string]string{},
		directGets: map[string][]string{},
		responder:  &rigStatic{name: "fixture-today-responder", account: natslayout.ClientsAccount, grant: natsgrant.Permissions{Publish: []string{"$JS.API.>", "$SRV.>", "_INBOX.>"}, Subscribe: []string{"layout.>", "$SRV.>", "_INBOX.>"}}},
		requester:  &rigStatic{name: "fixture-today-requester", account: natslayout.ClientsAccount, grant: natsgrant.Permissions{Publish: []string{"layout.>"}, Subscribe: []string{"_INBOX.>"}}},
		family:     map[string]*rigStatic{},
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
	}
	for _, op := range crossings {
		call := todayCallOf(t, op)
		switch {
		case call.api == "DIRECT.GET" && call.rest != "":
			d.directGets[call.stream] = append(d.directGets[call.stream], call.rest)
		case call.api == "CONSUMER.CREATE" && call.rest != "":
			d.filters[call.stream+"."+call.consumer] = call.rest
		}
	}
	for _, stream := range streams {
		d.seedStream(t, stream)
	}
	return d
}

func (d *todayRig) seedStream(t *testing.T, stream string) {
	t.Helper()
	storeOn(t, d.sides[stream].Conn, d.seed(t, stream), "seed")
	for _, subject := range d.directGets[stream] {
		storeOn(t, d.sides[stream].Conn, subject, "seeded")
	}
}

func todaySubjects(t *testing.T, stream string) []string {
	t.Helper()
	if bucket, ok := strings.CutPrefix(stream, "KV_"); ok {
		return []string{"$KV." + bucket + ".>"}
	}
	// Their own subjects lie under mailboxTestFamily, and an account refuses two streams that overlap.
	if slices.Contains(natsgrant.RoleServiceStores(), stream) {
		return []string{"layout.today." + stream + ".>"}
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

func (d *todayRig) seed(t *testing.T, stream string) string {
	t.Helper()
	return strings.NewReplacer("*", "seed", ">", "seed").Replace(todaySubjects(t, stream)[0])
}

func (d *todayRig) deliverable(t *testing.T, call todayCall) string {
	t.Helper()
	if filter := d.filters[call.stream+"."+call.consumer]; filter != "" {
		return filter
	}
	return d.seed(t, call.stream)
}

func (d *todayRig) consumerConfig(call todayCall) jetstream.ConsumerConfig {
	return jetstream.ConsumerConfig{Name: call.consumer, Durable: call.consumer, AckPolicy: jetstream.AckExplicitPolicy, FilterSubject: d.filters[call.stream+"."+call.consumer]}
}

func (d *todayRig) ensureConsumer(t *testing.T, call todayCall) jetstream.Consumer {
	t.Helper()
	consumer, err := rigJetStream(t, d.sides[call.stream].Conn).CreateOrUpdateConsumer(rigContext(t), call.stream, d.consumerConfig(call))
	require.NoError(t, err, "the store side's create of %s.%s", call.stream, call.consumer)
	return consumer
}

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
	if slices.Contains([]string{natsgrant.KindListener, natsgrant.KindWebhookListener, natsgrant.KindDispatch}, c.kind) {
		t.Run("account-replies", func(t *testing.T) { d.accountReplies(t, conn, c.name, machine) })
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

func todayPrefix(root, account string) string {
	return root + "." + natslayout.AccountWord(account)
}

var todayListenerAccounts = []struct {
	account, stream string
	defaultRoot     bool
}{
	{natslayout.JetStreamAccount, bus.Stream, true},
	{natslayout.LegacyAccount, kvStream(bus.InterestBucket), false},
	{natslayout.RoleClaimsAccount, kvStream(bus.RoleClaimBucket), false},
	{natslayout.CIStateAccount, kvStream(bus.CIStateBucket), true},
}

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

func todaySwitched(t *testing.T, name string, kind core.UserKind, webhook bool) *rigStatic {
	t.Helper()
	grant, ok := core.KindGrant(kind, name, webhook)
	require.True(t, ok)
	subscribe := slices.Clone(grant.Subscribe.Allow)
	if kind == core.KindHost {
		subscribe = append(subscribe, natsgrant.ReplyRoot+".listener."+name+".>")
	}
	return &rigStatic{name: "fixture-switched-" + name, account: natslayout.ClientsAccount, grant: natsgrant.Permissions{
		Publish: grant.Publish.Allow, PublishDeny: grant.Publish.Deny,
		Subscribe: subscribe, SubscribeDeny: grant.Subscribe.Deny,
	}}
}

func (d *todayRig) accountReplies(t *testing.T, conn *rigClient, name, machine string) {
	subscribe := func(t *testing.T, prefix string, allowed bool) {
		t.Helper()
		subject, before := prefix+".x", conn.LastError()
		sub, err := conn.SubscribeSync(subject)
		require.NoError(t, err)
		defer func() { _ = sub.Unsubscribe() }()
		if !allowed {
			requireNewViolation(t, conn, before, "Subscription", subject)
			return
		}
		require.NoError(t, conn.Flush())
		require.True(t, conn.LastError() == before, "the server refused %s: %v", subject, conn.LastError())
	}
	accounts := declaredStep(t, natslayout.StepContainment, productionInputs(t, nil)).StoreAccounts()
	t.Run("own-machine", func(t *testing.T) {
		for _, a := range accounts {
			subscribe(t, listenerPrefix(machine, a.Name), name != rigHost)
		}
	})
	t.Run("other-machine", func(t *testing.T) {
		for _, a := range accounts {
			subscribe(t, listenerPrefix(machine+"-other", a.Name), false)
		}
	})
	t.Run("role-service", func(t *testing.T) {
		contextID := strings.Repeat("0", 64)
		subscribe(t, natsgrant.ReplyRoot+".listener."+machine+"."+native.RoleReplyToken+"."+contextID, false)
		prefix, err := native.RoleServiceReplyPrefix(native.RoleCallerListener, machine, contextID)
		require.NoError(t, err)
		subscribe(t, prefix, false)
	})
}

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

func (d *todayRig) switchedAccounts(t *testing.T, base *rigClient, under func(t *testing.T, inbox string) *rigClient, machine string, prefix func(account string) string) {
	for _, a := range todayListenerAccounts {
		p := todayListenerPush(machine, a.account, a.stream)
		t.Run(p.label, func(t *testing.T) { d.pushSwitched(t, under(t, prefix(a.account)), p) })
		t.Run("unswitched-"+p.label, func(t *testing.T) { d.pushUnswitched(t, base, p) })
	}
}

var listenerExports = []struct{ account, stream string }{
	{natslayout.MailboxesAccount, native.MailboxStream},
	{natslayout.RoleLeasesAccount, kvStream(bus.RoleLeasesBucket)},
	{natslayout.RoleSuccessionAccount, kvStream(bus.RoleSuccessionBucket)},
	{natslayout.PresenceAccount, kvStream(native.PresenceBucket)},
	{natslayout.RedeliveryAccount, kvStream(bus.WebhookRedeliveryBucket)},
	{natslayout.StoreAccount, kvStream(bus.LastSeenBucket)},
}

func (d *todayRig) listenerExport(t *testing.T, member *rigStatic, machine, account, stream string) {
	p := todayPush{label: natslayout.AccountWord(account), account: account, stream: stream, name: "fixture-listener-export", fixture: true}
	if bucket, ok := strings.CutPrefix(stream, "KV_"); ok {
		p.filter, p.subject = "$KV."+bucket+".>", "$KV."+bucket+".switched"
	}
	d.pushSwitched(t, static(t, d.s.url, member.name, member.seed, natsgo.CustomInboxPrefix(listenerPrefix(machine, account))), p)
	p.name += "-unswitched"
	d.pushUnswitched(t, static(t, d.s.url, member.name, member.seed), p)
}

func todayListenerPush(machine, account, stream string) todayPush {
	word := natslayout.AccountWord(account)
	if stream == bus.Stream {
		return todayPush{label: word, account: account, stream: stream, name: bus.ListenerDurable(machine), acks: true}
	}
	return todayKeyWatch(word, account, strings.TrimPrefix(stream, "KV_"), "watch-"+bus.ListenerSpelling(machine))
}

func (d *todayRig) connectUnder(t *testing.T, c todayClient, inbox string) *rigClient {
	t.Helper()
	if !c.static {
		conn, err := service(t, d.s.url, c.kind, "", inbox)
		require.NoError(t, err, "the callout refused %s", c.kind)
		return conn
	}
	return static(t, d.s.url, c.name, d.hub.seeds[c.name], natsgo.CustomInboxPrefix(inbox))
}

type todayPush struct {
	label, account, stream, name, filter, subject string
	acks, fixture                                 bool
}

func todayKeyWatch(label, account, bucket, name string) todayPush {
	return todayPush{label: label, account: account, stream: kvStream(bucket), name: name, filter: "$KV." + bucket + ".>", subject: "$KV." + bucket + ".switched"}
}

func (p todayPush) createSubject() string {
	subject := "$JS.API.CONSUMER.CREATE." + p.stream + "." + p.name
	if p.filter != "" {
		subject += "." + p.filter
	}
	return subject
}

func todayPushConsumers(kind string) []todayPush {
	switch kind {
	case natsgrant.KindDispatch:
		return []todayPush{
			{label: bus.DispatchDeliveryDurable, account: natslayout.JetStreamAccount, stream: bus.Stream, name: bus.DispatchDeliveryDurable, filter: "notifications.github.>", subject: "notifications.github.acme.repo.push", acks: true},
			{label: bus.DispatchJobDurable, account: natslayout.JetStreamAccount, stream: bus.Stream, name: bus.DispatchJobDurable, filter: "notifications.github.*.*.job.>", subject: "notifications.github.acme.repo.job.done", acks: true},
			{label: bus.DispatchLegionStateDurable, account: natslayout.JetStreamAccount, stream: bus.Stream, name: bus.DispatchLegionStateDurable, filter: "notifications.legion.*.state", subject: "notifications.legion.p1.state", acks: true},
			{label: bus.DispatchPullRequestDurable, account: natslayout.JetStreamAccount, stream: bus.Stream, name: bus.DispatchPullRequestDurable, filter: "notifications.github.*.*.pr.*", subject: "notifications.github.acme.repo.pr.1", acks: true},
			todayKeyWatch("watch-redelivery", natslayout.RedeliveryAccount, bus.WebhookRedeliveryBucket, "watch-dispatch-redelivery"),
			todayKeyWatch("watch-ci-state", natslayout.CIStateAccount, bus.CIStateBucket, "watch-dispatch-ci-state"),
			todayKeyWatch("watch-merge-state", natslayout.CIStateAccount, bus.MergeStateBucket, "watch-dispatch-merge-state"),
			todayKeyWatch("watch-private-projects", natslayout.CIStateAccount, bus.PrivateProjectsBucket, "watch-dispatch-private-projects"),
		}
	case natsgrant.KindListener:
		return []todayPush{todayKeyWatch("watch-private-projects", natslayout.CIStateAccount, bus.PrivateProjectsBucket, "watch-listener-private-projects")}
	case natsgrant.KindDispatchListener:
		return []todayPush{todayKeyWatch("watch-private-projects", natslayout.CIStateAccount, bus.PrivateProjectsBucket, "watch-beside-private-projects")}
	case natsgrant.KindWebhookListener:
		return []todayPush{todayKeyWatch("watch-private-projects", natslayout.CIStateAccount, bus.PrivateProjectsBucket, "watch-webhook-private-projects")}
	}
	return nil
}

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

func (d *todayRig) pushed(t *testing.T, p todayPush, body string) uint64 {
	t.Helper()
	subject := p.subject
	if subject == "" {
		subject = d.seed(t, p.stream)
	}
	return storeOn(t, d.sides[p.stream].Conn, subject, body)
}

func (d *todayRig) pushInfo(t *testing.T, p todayPush) jetstream.ConsumerInfo {
	t.Helper()
	var info jetstream.ConsumerInfo
	answer := requireAPIAnswer(t, d.sides[p.stream].Conn, "$JS.API.CONSUMER.INFO."+p.stream+"."+p.name, nil)
	require.NoError(t, json.Unmarshal(answer.Data, &info), "%s", answer.Data)
	return info
}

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

func (d *todayRig) pushUnswitched(t *testing.T, c *rigClient, p todayPush) {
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
		if call.rest == "" {
			keys := []string{d.seed(t, call.stream) + ".batch-a", d.seed(t, call.stream) + ".batch-b"}
			for _, key := range keys {
				storeOn(t, d.sides[call.stream].Conn, key, "batched")
			}
			requireWholeBatch(t, c.Conn, subject, keys)
			return
		}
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
		require.False(t, todayPaused(t, requireAPIAnswer(t, d.sides[call.stream].Conn, subject, []byte(`{}`)).Data))
	case "CONSUMER.MSG.NEXT":
		storeOn(t, d.sides[call.stream].Conn, d.deliverable(t, call), "pulled")
		requireDeliveredBy(t, call.stream, call.consumer, requireAPIAnswer(t, c.Conn, subject, pullUntilDelivered(t)))
	case "STREAM.CREATE":
		require.NoError(t, rigJetStream(t, d.sides[call.stream].Conn).DeleteStream(rigContext(t), call.stream))
		body, err := json.Marshal(jetstream.StreamConfig{Name: call.stream, Subjects: todaySubjects(t, call.stream), Storage: jetstream.MemoryStorage, AllowDirect: true})
		require.NoError(t, err)
		require.Equal(t, call.stream, streamInfoName(t, requireAPIAnswer(t, c.Conn, subject, body).Data))
		d.seedStream(t, call.stream)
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

func todayConsumerName(t *testing.T, data []byte) string {
	t.Helper()
	var info struct {
		Name string `json:"name"`
	}
	require.NoError(t, json.Unmarshal(data, &info), "%s", data)
	return info.Name
}

func todayPaused(t *testing.T, data []byte) bool {
	t.Helper()
	var answer struct {
		Paused bool `json:"paused"`
	}
	require.NoError(t, json.Unmarshal(data, &answer), "%s", data)
	return answer.Paused
}

func todayAckPending(t *testing.T, consumer jetstream.Consumer) int {
	t.Helper()
	info, err := consumer.Info(rigContext(t))
	require.NoError(t, err)
	return info.NumAckPending
}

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
