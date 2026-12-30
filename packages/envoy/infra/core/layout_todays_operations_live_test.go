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

// Every operation today's grants allow succeeds from both places with real clients, on a server
// started from the step's render: in-global with no kind named as changed over, so everybody
// stands in $G beside today's stores, and in-its-own-account with every kind named, so each client
// of a kind stands in the account the reviewed placements give it and its calls cross.
//
// The clients are, through the callout, one of each kind that changes over and has a reviewed
// supported operation (reviewed.SupportedOperations), but the sessions, whose messages no store
// keeps, and in $G each static user of the rig, which never leaves it. Each runs its kind's
// operations that cross to a store and its core publishes, a static user those its rendered grant
// admits. A stored publish and a key write get a PubAck naming the
// stream that captures them, whose count rises; a core publish reaches another subscriber of the
// client's account; each JetStream request is answered with no API error and names what it asked
// for, a stream create the stream it made, a stream update, sent with the stream's own
// configuration, the stream it updated, a leader step-down as requireStepDownAnswer says, a pull
// delivers a message of its consumer, and an acknowledgement is confirmed and takes its message from
// the consumer's pending count. A call from $G on a store that is not one of today's finds none:
// its request draws the stream-not-found error and its key write no responders.
//
// Each request of those operations has exactly one answer: a second connection of the client hears
// every reply to the first one's inbox, one message for each request and, once all clients are
// done, nothing more (one-answer-each).
//
// Each listener also writes and reads back, as its grant admits, the keys that name its machine or
// a session, which no reviewed row can carry (todayOwnKeys), its refusal record among them, and is
// refused another machine's refusal record. Between two test users of the place a nested request,
// answered after a stream info of the responder's own, carries that info, and an SDK service
// answers.
//
// Each push consumer a client makes today, on a connection whose inbox prefix is its prefix for the
// account that holds the stream, delivers to it from both places and each durable's acknowledgement
// is confirmed: envoy-dispatch's three durables on the notification stream and its key watches of
// the redelivery, CI state, merge-state and private-projects buckets, under Dispatch, and a
// listener's durable on the notification stream and its key watches (todayListenerPushes), by each
// member of the listener family, by Dispatch and by Edge. The same push consumer on a connection of
// the bare inbox root delivers in $G, and delivers nothing from CLIENTS: the server finds no
// subscriber of its deliver subject in the store account and keeps the message pending. So a client
// takes the prefix of the account before its kind changes over.
//
// Each store account no listener makes a push consumer in exports the listener family's per-account
// prefix all the same: in MAILBOXES, ROLELEASES, ROLESUCCESSION and STORE a push consumer the store
// side makes on a stream of the account delivers into CLIENTS under a listener's per-account prefix
// there, and the same push consumer delivers nothing under the bare root or under nats.go's root's
// per-account prefix, which none of them exports (listener-export-<account word>). Those accounts
// and $G are together the declaration's store accounts, so a new store account fails until a row
// drives its export (listener-rows-cover-every-store-account).
//
// Each listener, webhook listener and Dispatch, static and through the callout, subscribes its own
// machine's per-account prefix of every store account, and is refused another machine's and the
// role service's replies to its own machine, which lie beside the per-account prefixes. The user
// that a host's sessions share is refused all of them (account-replies).
func TestEveryOperationTodaysGrantsAllowSucceedsFromBothPlaces(t *testing.T) {
	t.Parallel()
	for _, step := range layoutSteps {
		for _, changed := range []bool{false, true} {
			place := "in-global"
			if changed {
				place = "in-its-own-account"
			}
			t.Run(string(step)+"/"+place, func(t *testing.T) {
				t.Parallel()
				clients := todayServices(t, step, changed)
				if !changed {
					for _, name := range slices.Sorted(maps.Keys(todayStaticKinds)) {
						clients = append(clients, todayClient{name: name, kind: todayStaticKinds[name], account: natslayout.GlobalAccount, static: true})
					}
				}
				d := startTodayRig(t, step, changed, clients)
				for _, c := range clients {
					t.Run(c.name, func(t *testing.T) { d.drive(t, c) })
				}
				t.Run("nested-request", d.nestedRequest)
				t.Run("sdk-reply", d.sdkReply)
				t.Run("one-answer-each", func(t *testing.T) {
					testwait.Span(t, noAnswer, "a second answer comes with nothing that says it is on its way, so the test listens for the wait before it reads what else came")
					for _, name := range slices.Sorted(maps.Keys(d.taps)) {
						require.Empty(t, described(d.taps[name].pending(t)), "%s's requests drew more than one answer each", name)
					}
				})
				if changed {
					d.exports(t, step, clients)
				}
			})
		}
	}
}

type todayClient struct {
	name, kind, account string
	static              bool
}

func todayOperations(kind string) []reviewed.SupportedOperation {
	return slices.DeleteFunc(reviewed.SupportedOperations(), func(op reviewed.SupportedOperation) bool {
		return op.Kind != kind || !op.Crosses && op.Operation != reviewed.OperationCorePublish
	})
}

func todayServices(t *testing.T, step natslayout.Step, changed bool) []todayClient {
	t.Helper()
	var clients []todayClient
	for _, p := range reviewed.Placements(string(step)) {
		if p.Always || p.Kind == natslayout.KindSession || len(todayOperations(p.Kind)) == 0 {
			continue
		}
		c := todayClient{name: "service-" + p.Kind, kind: p.Kind, account: natslayout.GlobalAccount}
		if changed {
			c.account = p.Account
		}
		clients = append(clients, c)
	}
	for _, op := range reviewed.SupportedOperations() {
		require.True(t, op.Kind == natslayout.KindSession || slices.ContainsFunc(clients, func(c todayClient) bool { return c.kind == op.Kind }),
			"no client of %s, which has the reviewed operation %s", op.Kind, op.Subject)
	}
	return clients
}

func todayCaptures() map[string][]string {
	return map[string][]string{
		bus.Stream:                      append(bus.StreamCarriedSubjects(), native.BrokerWakePrefix+">"),
		topology.CIEventsStream:         {topology.CIEventsSubjects},
		topology.CICopiesStream:         {topology.CICopiesSubjects},
		topology.CIReceiptsStream:       {topology.CIReceiptsSubjects},
		bus.IntakeDeliveriesStream:      {bus.IntakeDeliverySubjects + ".github.>", bus.IntakeDeliverySubjects + ".slack.>"},
		"OBJ_" + bus.IntakeBodiesBucket: {"$O." + bus.IntakeBodiesBucket + ".C.>", "$O." + bus.IntakeBodiesBucket + ".M.>"},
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
	callout              *rigCallout
	account              string
	holders              map[string]string
	taps                 map[string]*answerTap
	sides                map[string]*rigClient
	streams              map[string]jetstream.Stream
	filters              map[string]string
	directGets           map[string][]string
	watcher              *rigClient
	responder, requester *rigStatic
}

func startTodayRig(t *testing.T, step natslayout.Step, changed bool, clients []todayClient) *todayRig {
	t.Helper()
	kinds := map[string]bool{}
	for _, c := range clients {
		kinds[c.kind] = true
	}
	var crossings []reviewed.SupportedOperation
	for _, kind := range slices.Sorted(maps.Keys(kinds)) {
		crossings = append(crossings, todayOperations(kind)...)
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
	account, kindsChanged := natslayout.GlobalAccount, []string(nil)
	if changed {
		account, kindsChanged = natslayout.ClientsAccount, everyKind(step)
		for _, export := range listenerExports {
			needed[export.stream] = true
		}
	}
	watcher := &rigStatic{name: "fixture-today-watcher", account: account, grant: natsgrant.Permissions{Publish: []string{"layout.today.watcher"}, Subscribe: []string{">"}}}
	d := &todayRig{
		account:    account,
		holders:    map[string]string{},
		taps:       map[string]*answerTap{},
		sides:      map[string]*rigClient{},
		streams:    map[string]jetstream.Stream{},
		filters:    map[string]string{},
		directGets: map[string][]string{},
		responder:  &rigStatic{name: "fixture-today-responder", account: account, grant: natsgrant.Permissions{Publish: []string{"$JS.API.>", "$SRV.>", "_INBOX.>"}, Subscribe: []string{"layout.>", "$SRV.>", "_INBOX.>"}}},
		requester:  &rigStatic{name: "fixture-today-requester", account: account, grant: natsgrant.Permissions{Publish: []string{"layout.>"}, Subscribe: []string{"_INBOX.>"}}},
	}
	for kind := range kinds {
		for _, p := range slices.Concat(todayPushConsumers(kind), todayListenerPushes(rigListener)) {
			needed[p.stream] = true
		}
	}
	streams := slices.Sorted(maps.Keys(needed))
	sides, added := storeSides(t, natsLayout(t, step), streams...)
	in := productionInputs(t, []string{rigEdge})
	r := startPlacedRig(t, step, kindsChanged, &in, "released", append(added, watcher, d.responder, d.requester)...)
	d.hub, d.s, d.callout = r.hub, r.s, r.callout
	d.watcher = static(t, r.s.url, watcher.name, watcher.seed)
	byAccount := map[string]*rigClient{}
	for _, stream := range streams {
		side := sides[stream]
		if byAccount[side.account] == nil {
			byAccount[side.account] = static(t, r.s.url, side.name, side.seed)
		}
		d.sides[stream], d.holders[stream] = byAccount[side.account], side.account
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
	for _, c := range clients {
		if c.kind != natslayout.KindSession {
			d.taps[c.name] = d.tap(t, c)
		}
	}
	return d
}

// answerTap hears every reply to the inboxes of one client. It is a connection of its own, since the
// server gives its no-responders status to one subscription of the connection that asked.
type answerTap struct {
	conn    *rigClient
	replies *natsgo.Subscription
}

func (d *todayRig) tap(t *testing.T, c todayClient) *answerTap {
	t.Helper()
	conn := d.connectUnder(t, c, todayInbox(t, c))
	replies, err := conn.SubscribeSync(todayInbox(t, c) + ".>")
	require.NoError(t, err)
	require.NoError(t, conn.Flush())
	require.NoError(t, conn.LastError(), "%s may not hear its own replies", c.name)
	return &answerTap{conn: conn, replies: replies}
}

func (a *answerTap) pending(t *testing.T) []*natsgo.Msg {
	t.Helper()
	require.NoError(t, a.conn.Flush())
	n, _, err := a.replies.Pending()
	require.NoError(t, err)
	var got []*natsgo.Msg
	for range n {
		msg, err := a.replies.NextMsg(testwait.UntilGiveUp(t))
		require.NoError(t, err)
		got = append(got, msg)
	}
	return got
}

func (a *answerTap) requireOne(t *testing.T, subject string) {
	t.Helper()
	first, err := a.replies.NextMsg(testwait.UntilGiveUp(t))
	require.NoError(t, err, "the client's other connection heard no answer to %s", subject)
	require.Empty(t, described(a.pending(t)), "%s was answered %v and then", subject, described([]*natsgo.Msg{first}))
}

func todayInbox(t *testing.T, c todayClient) string {
	t.Helper()
	if !c.static && c.kind != natsgrant.KindClickHouse {
		if own := rigService(t, c.kind).inbox; own != "" {
			return own + ".today"
		}
	}
	return "_INBOX.today-" + c.name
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

func (d *todayRig) connectUnder(t *testing.T, c todayClient, inbox string) *rigClient {
	t.Helper()
	switch {
	case c.kind == natsgrant.KindClickHouse:
		conn, err := d.callout.clickHouseClient(t, d.s.url, natsgo.CustomInboxPrefix(inbox))
		require.NoError(t, err, "the callout refused %s", c.kind)
		return conn
	case !c.static:
		conn, err := service(t, d.s.url, c.kind, "", inbox)
		require.NoError(t, err, "the callout refused %s", c.kind)
		return conn
	case c.kind == natslayout.KindSession:
		return mustConnect(t, d.s.url, c.name)
	}
	return static(t, d.s.url, c.name, d.hub.seeds[c.name], natsgo.CustomInboxPrefix(inbox))
}

func (d *todayRig) grant(t *testing.T, c todayClient) programGrant {
	t.Helper()
	if !c.static {
		grant := calloutGrant(t, c.kind)
		return programGrant{allow: grant.Publish, deny: grant.PublishDeny}
	}
	i := slices.IndexFunc(d.hub.auth.Users, func(u core.User) bool { return u.Name == c.name })
	require.GreaterOrEqual(t, i, 0, "the rig renders no user %s", c.name)
	return programGrant{allow: d.hub.auth.Users[i].Publish.Allow, deny: d.hub.auth.Users[i].Publish.Deny}
}

func (d *todayRig) drive(t *testing.T, c todayClient) {
	conn := d.connectUnder(t, c, todayInbox(t, c))
	require.Equal(t, c.account, d.s.account(t, conn.Conn), "%s's account", c.name)
	ops := todayOperations(c.kind)
	if c.static {
		grant := d.grant(t, c)
		ops = slices.DeleteFunc(ops, func(op reviewed.SupportedOperation) bool { return !grant.admits(op.Subject) })
	}
	require.NotEmpty(t, ops, "%s runs no operation of %s", c.name, c.kind)
	for _, op := range ops {
		t.Run(op.Operation+"/"+op.Subject, func(t *testing.T) {
			if d.run(t, conn, op) {
				d.taps[c.name].requireOne(t, op.Subject)
			}
		})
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
	if slices.Contains([]string{natsgrant.KindListener, natsgrant.KindWebhookListener, natsgrant.KindDispatch, natsgrant.KindEdgeListener}, c.kind) {
		d.driveListener(t, conn, c)
	}
}

func (d *todayRig) driveListener(t *testing.T, conn *rigClient, c todayClient) {
	machine, root := d.identity(t, c)
	grant := d.grant(t, c)
	if c.kind == natsgrant.KindListener {
		t.Run("own-keys", func(t *testing.T) { d.ownKeyWrites(t, d.connectUnder(t, c, root), &grant, machine) })
	}
	hears := c.kind != natsgrant.KindEdgeListener && c.name != rigHost
	if c.kind != natsgrant.KindEdgeListener {
		t.Run("account-replies", func(t *testing.T) { d.accountReplies(t, conn, c.name, machine) })
	}
	push := func(p todayPush, prefix string) {
		if !grant.admits(p.createSubject()) {
			return
		}
		t.Run("push/"+p.label, func(t *testing.T) { d.pushDelivers(t, d.connectUnder(t, c, prefix), p) })
		t.Run("bare-root/"+p.label, func(t *testing.T) {
			bare := d.connectUnder(t, c, root)
			if c.account == natslayout.GlobalAccount {
				d.pushDelivers(t, bare, p)
				return
			}
			d.pushFindsNobody(t, bare, p)
		})
	}
	for _, p := range todayPushConsumers(c.kind) {
		push(p, todayPrefix(root, p.account))
	}
	for _, p := range todayListenerPushes(machine) {
		if hears {
			push(p, listenerPrefix(machine, p.account))
		} else {
			push(p, todayPrefix(root, p.account))
		}
	}
}

func todayPrefix(root, account string) string {
	return root + "." + natslayout.AccountWord(account)
}

// todayListenerPushes are the push consumers a listener of machine makes: its durable on the
// notification stream and its key watches.
func todayListenerPushes(machine string) []todayPush {
	watch := func(label, bucket string) todayPush {
		return todayKeyWatch(label, natslayout.GlobalAccount, bucket, "watch-"+bus.ListenerSpelling(machine))
	}
	return []todayPush{
		{label: "listener-durable", account: natslayout.GlobalAccount, stream: bus.Stream, name: bus.ListenerDurable(machine), acks: true},
		watch("watch-interests", bus.InterestBucket),
		watch("watch-roles", bus.RoleClaimBucket),
		watch("watch-listener-ci-state", bus.CIStateBucket),
	}
}

func todaySwitched(t *testing.T, name string, kind core.UserKind, webhook bool) *rigStatic {
	t.Helper()
	grant, ok := core.KindGrant(kind, name, webhook)
	require.True(t, ok)
	return &rigStatic{name: "fixture-switched-" + name, account: natslayout.ClientsAccount, grant: natsgrant.Permissions{
		Publish: grant.Publish.Allow, PublishDeny: grant.Publish.Deny,
		Subscribe: grant.Subscribe.Allow, SubscribeDeny: grant.Subscribe.Deny,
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
	accounts := declaredStep(t, natslayout.StepSession, productionInputs(t, nil)).StoreAccounts()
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

var listenerExports = []struct{ account, stream string }{
	{natslayout.MailboxesAccount, native.MailboxStream},
	{natslayout.RoleLeasesAccount, kvStream(bus.RoleLeasesBucket)},
	{natslayout.RoleSuccessionAccount, kvStream(bus.RoleSuccessionBucket)},
	{natslayout.StoreAccount, kvStream(bus.RefusalsBucket)},
}

func (d *todayRig) exports(t *testing.T, step natslayout.Step, clients []todayClient) {
	i := slices.IndexFunc(clients, func(c todayClient) bool { return c.kind == natsgrant.KindListener })
	require.GreaterOrEqual(t, i, 0, "no listener stands in CLIENTS")
	t.Run("listener-rows-cover-every-store-account", func(t *testing.T) {
		var stores []string
		for _, a := range natsLayout(t, step).StoreAccounts() {
			stores = append(stores, a.Name)
		}
		driven := []string{natslayout.GlobalAccount}
		for _, a := range listenerExports {
			driven = append(driven, a.account)
		}
		require.ElementsMatch(t, stores, driven, "the store accounts whose listener-family export a row drives (todayListenerPushes and listenerExports)")
	})
	for _, a := range listenerExports {
		t.Run("listener-export-"+natslayout.AccountWord(a.account), func(t *testing.T) { d.listenerExport(t, clients[i], a.account, a.stream) })
	}
}

func (d *todayRig) listenerExport(t *testing.T, listener todayClient, account, stream string) {
	machine, root := d.identity(t, listener)
	p := todayPush{label: natslayout.AccountWord(account), account: account, stream: stream, name: "fixture-listener-export", fixture: true}
	if bucket, ok := strings.CutPrefix(stream, "KV_"); ok {
		p.filter, p.subject = "$KV."+bucket+".>", "$KV."+bucket+".switched"
	}
	d.pushDelivers(t, d.connectUnder(t, listener, listenerPrefix(machine, account)), p)
	for _, prefix := range []string{root, todayPrefix(root, account)} {
		p.name += "-unheard"
		d.pushFindsNobody(t, d.connectUnder(t, listener, prefix), p)
	}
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
			{label: bus.DispatchDeliveryDurable, account: natslayout.GlobalAccount, stream: bus.Stream, name: bus.DispatchDeliveryDurable, filter: "notifications.github.>", subject: "notifications.github.acme.repo.push", acks: true},
			{label: bus.DispatchJobDurable, account: natslayout.GlobalAccount, stream: bus.Stream, name: bus.DispatchJobDurable, filter: "notifications.github.*.*.job.>", subject: "notifications.github.acme.repo.job.done", acks: true},
			{label: bus.DispatchLegionStateDurable, account: natslayout.GlobalAccount, stream: bus.Stream, name: bus.DispatchLegionStateDurable, filter: "notifications.legion.*.state", subject: "notifications.legion.p1.state", acks: true},
			todayKeyWatch("watch-redelivery", natslayout.GlobalAccount, bus.WebhookRedeliveryBucket, "watch-dispatch-redelivery"),
			todayKeyWatch("watch-ci-state", natslayout.GlobalAccount, bus.CIStateBucket, "watch-dispatch-ci-state"),
			todayKeyWatch("watch-merge-state", natslayout.GlobalAccount, bus.MergeStateBucket, "watch-dispatch-merge-state"),
			todayKeyWatch("watch-private-projects", natslayout.GlobalAccount, bus.PrivateProjectsBucket, "watch-dispatch-private-projects"),
		}
	case natsgrant.KindListener:
		return []todayPush{todayKeyWatch("watch-private-projects", natslayout.GlobalAccount, bus.PrivateProjectsBucket, "watch-listener-private-projects")}
	case natsgrant.KindWebhookListener:
		return []todayPush{todayKeyWatch("watch-private-projects", natslayout.GlobalAccount, bus.PrivateProjectsBucket, "watch-webhook-private-projects")}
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

func (d *todayRig) pushDelivers(t *testing.T, c *rigClient, p todayPush) {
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

func (d *todayRig) pushFindsNobody(t *testing.T, c *rigClient, p todayPush) {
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

// run makes op's call and reports whether the server answered it, which it does not for a core
// publish and for a write that no store takes.
func (d *todayRig) run(t *testing.T, c *rigClient, op reviewed.SupportedOperation) bool {
	t.Helper()
	call := todayCallOf(t, op)
	if d.account == natslayout.GlobalAccount && call.stream != "" && d.holders[call.stream] != natslayout.GlobalAccount {
		if op.Operation == reviewed.OperationRequest {
			var body []byte
			if call.api == "STREAM.MSG.GET" {
				body = []byte(`{"seq":1}`)
			}
			requireAPIError(t, c.Conn, op.Subject, body, natsserver.JSStreamNotFoundErr)
			return true
		}
		requireNotStored(t, c.Conn, d.streams[call.stream], op.Subject)
		return false
	}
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
		require.NoError(t, err, "%s reached no other subscriber of %s", op.Subject, d.account)
		require.Equal(t, "core", string(msg.Data))
		return false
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
	return true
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
		if call.api == "STREAM.PURGE" {
			d.seedStream(t, call.stream)
		}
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
