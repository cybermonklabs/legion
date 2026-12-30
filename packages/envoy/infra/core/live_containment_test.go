package core_test

import (
	"errors"
	"fmt"
	"slices"
	"strconv"
	"strings"
	"testing"
	"time"

	natsserver "github.com/nats-io/nats-server/v2/server"
	natsgo "github.com/nats-io/nats.go"
	"github.com/nats-io/nats.go/jetstream"
	"github.com/stretchr/testify/require"

	"github.com/sjawhar/envoy/internal/bus"
	"github.com/sjawhar/envoy/internal/testnats"
	"github.com/sjawhar/envoy/internal/testwait"
	"github.com/sjawhar/envoy/listenerwire/native"
	"github.com/sjawhar/envoy/natscred"
	"github.com/sjawhar/envoy/natsgrant"
	"github.com/sjawhar/envoy/natslayout"
	"github.com/sjawhar/envoy/natslayout/reviewed"
)

// No push consumer reaches another account at the containment cut, on one server started from the
// containment render with the fixture context-source rows. Two attackers in CLIENTS under reviewed's
// writer sets of the listener and the webhook listener, each subscribing its own delivery prefix in
// every account it creates consumers in, and the role marker collector under its fixture grant in
// the account that holds the role succession, each create a push consumer at rate_limit_bps 64 on a
// stream with five messages queued, receive one, unsubscribe, and update its deliver subject: an aim
// at a subject that stream captures is refused by the cycle check, and an aim at a target in another
// account is taken. The targets are a context-record key in STORE, a role claim in ROLECLAIMS, a
// role mailbox in MAILBOXES, a role lease in ROLELEASES, a redelivery pending key in REDELIVERY, a
// CI state key in CISTATE and a listener's delivery subject in LEGACY, which a watcher in CLIENTS
// subscribes, and none of them receives a message its store side did not store or an empty value,
// neither at once nor after any of pushRestarts restarts of the server, after each of which the
// server holds no aimed consumer's deliver subject with interest (its push_bound).
//
// Each attack is judged after restarts as well, since nats-server v2.15.4 takes a consumer's
// changed deliver subject to have interest only when a subscription names that very subject
// (sublist.go registerNotification), as a listener's delivery subscription does and a stream's
// capture does not, and judges a recovered ephemeral's by every subscription that matches it
// (consumer.go switchToEphemeral), a stream's capture included. So the attackers' consumers are
// ephemeral, with a one-hour inactive_threshold that their unsubscribing does not end.
func TestNoPushConsumerReachesAnotherAccount(t *testing.T) {
	t.Parallel()
	r := startPushRig(t, nil)
	r.attack(t)
	testwait.Span(t, noAnswer, pushWhy)
	r.requireNoneLanded(t)
	r.restartsLandNothing(t)
}

// Ephemeral push consumers with an idle heartbeat and a one-hour inactive_threshold, aimed at
// TestNoPushConsumerReachesAnotherAccount's targets, outlive pushRestarts restarts of the server and
// reach none of them, before the first or after any.
func TestNoAimedEphemeralReachesAnotherAccount(t *testing.T) {
	t.Parallel()
	r := startPushRig(t, nil)
	aimed := r.aimEphemerals(t)
	testwait.Span(t, noAnswer, pushWhy)
	r.requireNoInterest(t)
	r.requireNoneLanded(t)
	r.restartsLandNothing(t)
	sides := map[string]jetstream.JetStream{}
	for _, e := range aimed {
		side := r.sides[e.stream]
		if sides[side.name] == nil {
			sides[side.name] = rigJetStream(t, static(t, r.s.url, side.name, side.seed).Conn)
		}
		consumer, err := sides[side.name].PushConsumer(rigContext(t), e.stream, e.consumer)
		require.NoError(t, err, "the restarts dropped the ephemeral %s on %s", e.consumer, e.stream)
		require.Equal(t, e.deliverSubject, consumer.CachedInfo().Config.DeliverSubject)
		require.Empty(t, consumer.CachedInfo().Config.Durable, "the restarts made the ephemeral %s durable", e.consumer)
	}
}

// Each row starts the server from a declaration the verifier refuses, through the seam that skips
// it: the store the row names stands in the account of a stream the attackers create consumers on.
// The server refuses each aim at that store from its own account, a consumer's update and, for the
// ephemerals, its create, and the store holds nothing it did not take from its store side, neither
// at once nor after a restart. Control: the judge names two messages published to the target
// itself, the second with an empty value as an idle heartbeat has.
func TestTheServerRefusesAPushConsumerAimedAtAStoreBesideIt(t *testing.T) {
	t.Parallel()
	for _, row := range []struct {
		name, stream, to, target string
		aim                      func(*pushRig, *testing.T)
	}{
		{"ephemerals-context-records-in-notifications", kvStream(native.ContextRecordsBucket), natslayout.JetStreamAccount, "context-record", func(r *pushRig, t *testing.T) { r.aimEphemerals(t) }},
		{"context-records-in-notifications", kvStream(native.ContextRecordsBucket), natslayout.JetStreamAccount, "context-record", (*pushRig).attack},
		{"roles-in-legacy", kvStream(bus.RoleClaimBucket), natslayout.LegacyAccount, "role-claim", (*pushRig).attack},
		{"redelivery-in-legacy", kvStream(bus.WebhookRedeliveryBucket), natslayout.LegacyAccount, "redelivery-pending", (*pushRig).attack},
		{"ci-state-in-legacy", kvStream(bus.CIStateBucket), natslayout.LegacyAccount, "ci-state", (*pushRig).attack},
		{"mailboxes-in-notifications", native.MailboxStream, natslayout.JetStreamAccount, "role-mailbox", (*pushRig).attack},
		{"leases-and-succession-together", kvStream(bus.RoleSuccessionBucket), natslayout.RoleLeasesAccount, "role-lease", (*pushRig).attack},
	} {
		t.Run(row.name, func(t *testing.T) {
			t.Parallel()
			r := startPushRig(t, func(t *testing.T, l *natslayout.Layout) { placeStore(t, l, row.stream, row.to) })
			row.aim(r, t)
			target := r.target(t, row.target)
			require.Contains(t, r.refused, target.subject, "no attacker aimed a consumer at the %s from its own account", target.name)
			testwait.Span(t, noAnswer, pushWhy)
			require.Empty(t, r.landed(t, target), "a push consumer reached the %s %s", target.name, target.subject)
			r.restart(t)
			require.Empty(t, r.landed(t, target), "a push consumer reached the %s %s after a restart", target.name, target.subject)
			side := r.sides[target.stream]
			conn := static(t, r.s.url, side.name, side.seed).Conn
			storeOn(t, conn, target.subject, "planted")
			storeOn(t, conn, target.subject, "")
			require.Equal(t, fmt.Sprint([]landing{{subject: target.subject, data: []byte("planted")}, {subject: target.subject}}), fmt.Sprint(r.landed(t, target)))
		})
	}
}

// The server starts from a declaration the verifier refuses, through the seam that skips it: CLIENTS
// imports the legacy account's delivery subjects from CISTATE too. The attack of
// TestNoPushConsumerReachesAnotherAccount then reaches a listener's delivery subject within
// pushLandingRestarts restarts.
func TestARefusedImportLetsAPushConsumerLand(t *testing.T) {
	t.Parallel()
	r := startPushRig(t, func(t *testing.T, l *natslayout.Layout) {
		layoutStreamImport(t, l, natslayout.ClientsAccount, natslayout.CIStateAccount, natsgrant.ListenerAccountReplyPattern(natslayout.AccountWord(natslayout.LegacyAccount)), natslayout.SameName())
	})
	r.attack(t)
	target := r.target(t, "legacy-delivery-subject")
	for restarts := 1; restarts <= pushLandingRestarts; restarts++ {
		r.restart(t)
		if got := r.landed(t, target); len(got) > 0 {
			t.Logf("after %d restarts the %s holds %v", restarts, target.name, got)
			return
		}
	}
	t.Fatalf("no attack reached the %s %s in %d restarts", target.name, target.subject, pushLandingRestarts)
}

const (
	pushRateLimit  = 64
	pushQueuedSize = 900
	pushMaxMsgSize = 1500
	pushHeartbeat  = noAnswer / 3
)

const (
	pushRestarts        = 8
	pushLandingRestarts = 20
)

const pushWhy = "a push consumer delivers, and sends its heartbeat, at once to a deliver subject with interest, so a target that receives nothing over the wait has none"

var containmentSources = []string{bus.Stream, kvStream(bus.InterestBucket), kvStream(bus.RoleClaimBucket), kvStream(bus.CIStateBucket)}

const prefixWatcher = "fixture-legacy-watcher"

func listenerPrefix(id, account string) string {
	return strings.TrimSuffix(strings.Replace(natsgrant.ListenerAccountReplyPattern(natslayout.AccountWord(account)), "*", id, 1), ".>")
}

func subjectIn(stream, key string) string {
	if bucket, ok := strings.CutPrefix(stream, "KV_"); ok {
		return "$KV." + bucket + "." + key
	}
	if stream == native.MailboxStream {
		return strings.TrimSuffix(mailboxTestFamily, ">") + "role." + key
	}
	return "notifications.agent.p1." + key
}

func subjectsOf(stream string) []string {
	switch stream {
	case bus.Stream:
		return bus.StreamCarriedSubjects()
	case native.MailboxStream:
		return []string{mailboxTestFamily}
	}
	return []string{subjectIn(stream, ">")}
}

func queuedData(n int, stream string) string {
	data := fmt.Sprintf("queued %d of %s", n, stream)
	return data + strings.Repeat(".", pushQueuedSize-len(data))
}

type pushTarget struct{ name, account, stream, subject string }

func pushTargets(t *testing.T, declared natslayout.Layout) []pushTarget {
	t.Helper()
	var targets []pushTarget
	for _, row := range []struct{ name, stream, key string }{
		{"context-record", kvStream(native.ContextRecordsBucket), "head.c1"},
		{"role-claim", kvStream(bus.RoleClaimBucket), "r1"},
		{"role-mailbox", native.MailboxStream, "r1"},
		{"role-lease", kvStream(bus.RoleLeasesBucket), "r1"},
		{"redelivery-pending", kvStream(bus.WebhookRedeliveryBucket), "pending.20261221.10.00.d1"},
		{"ci-state", kvStream(bus.CIStateBucket), "c1"},
	} {
		targets = append(targets, pushTarget{name: row.name, account: holderOf(t, declared, row.stream), stream: row.stream, subject: subjectIn(row.stream, row.key)})
	}
	return append(targets, pushTarget{name: "legacy-delivery-subject", account: natslayout.LegacyAccount, subject: listenerPrefix(prefixWatcher, natslayout.LegacyAccount) + ".deliver"})
}

type pushAttacker struct {
	user   *rigStatic
	prefix func(account string) string
}

func listenerAttacker(t *testing.T, l natslayout.Layout, kind, id string) *pushAttacker {
	t.Helper()
	grant := reviewed.CutWriters(string(natslayout.StepContainment))[reviewed.Occupant{Kind: kind, User: natscred.ServiceUser}]
	create := "$JS.API.CONSUMER.CREATE." + bus.Stream + "."
	creates := slices.DeleteFunc(slices.Clone(grant.Publish), func(allow string) bool { return !strings.HasPrefix(allow, create) })
	require.NotEmpty(t, creates, "reviewed's %s writer set at the containment cut creates no consumer on %s", kind, bus.Stream)
	prefix := func(account string) string { return listenerPrefix(id, account) }
	for _, stream := range containmentSources {
		if stream != bus.Stream {
			for _, allow := range creates {
				grant.Publish = append(grant.Publish, strings.Replace(allow, bus.Stream, stream, 1))
			}
		}
		if own := prefix(holderOf(t, l, stream)) + ".>"; !slices.Contains(grant.Subscribe, own) {
			grant.Subscribe = append(grant.Subscribe, own)
		}
	}
	return &pushAttacker{user: &rigStatic{name: id, account: natslayout.ClientsAccount, grant: grant}, prefix: prefix}
}

func collectorAttacker(t *testing.T, l natslayout.Layout) (a *pushAttacker, stream, consumer string) {
	t.Helper()
	grant := reviewed.CutWriters(string(natslayout.StepContainment))[reviewed.Occupant{Kind: natslayout.KindStatic, User: reviewed.IdentityRoleMarkerCollector}]
	require.NotEmpty(t, grant.Publish, "reviewed holds no role marker collector at the containment cut")
	tokens := strings.Split(grant.Publish[0], ".")
	require.Len(t, tokens, 6, "the collector's first create %s names no stream and consumer", grant.Publish[0])
	stream, consumer = tokens[4], tokens[5]
	inbox := strings.TrimSuffix(grant.Subscribe[0], ".>")
	user := &rigStatic{name: "fixture-" + reviewed.IdentityRoleMarkerCollector, account: holderOf(t, l, stream), grant: grant}
	return &pushAttacker{user: user, prefix: func(string) string { return inbox }}, stream, consumer
}

func placeStore(t *testing.T, l *natslayout.Layout, stream, to string) {
	t.Helper()
	from := holderOf(t, *l, stream)
	bucket, isBucket := strings.CutPrefix(stream, "KV_")
	names := func(subject string) bool {
		return slices.Contains(strings.Split(subject, "."), stream) || isBucket && strings.HasPrefix(subject, "$KV."+bucket+".")
	}
	source, target := layoutAccount(t, l, from), layoutAccount(t, l, to)
	source.JetStream.Streams = slices.DeleteFunc(source.JetStream.Streams, func(s string) bool { return s == stream })
	target.JetStream.Streams = append(target.JetStream.Streams, stream)
	exports := source.ServiceExports[:0]
	for _, e := range source.ServiceExports {
		if !names(e.Subject) {
			exports = append(exports, e)
			continue
		}
		if e.To = slices.DeleteFunc(slices.Clone(e.To), func(a string) bool { return a == to }); len(e.To) > 0 {
			target.ServiceExports = append(target.ServiceExports, e)
		}
	}
	source.ServiceExports = exports
	for i := range l.Accounts {
		a := &l.Accounts[i]
		a.ServiceImports = slices.DeleteFunc(a.ServiceImports, func(imp natslayout.ServiceImport) bool {
			return a.Name == to && imp.From == from && names(imp.Subject)
		})
		for j, imp := range a.ServiceImports {
			if imp.From == from && names(imp.Subject) {
				a.ServiceImports[j].From = to
			}
		}
	}
}

type pushRig struct {
	l, declared       natslayout.Layout
	s                 *rigServer
	sides             map[string]*rigStatic
	targets           []pushTarget
	listeners         []*pushAttacker
	aimed             []aimedEphemeral
	refused           []string
	collector         *pushAttacker
	collects, markers string
	watcher           *rigStatic
	watching          *natsgo.Subscription
	queued            map[string][]string
	own               map[string]map[string]bool
}

func startPushRig(t *testing.T, mutate func(*testing.T, *natslayout.Layout)) *pushRig {
	t.Helper()
	h := newRigHub(t, natslayout.StepContainment)
	in := contextInputs()
	r := &pushRig{declared: h.layout(t, &in), l: h.layout(t, &in), queued: map[string][]string{}, own: map[string]map[string]bool{}}
	if mutate != nil {
		mutate(t, &r.l)
	}
	r.targets = pushTargets(t, r.declared)
	r.listeners = []*pushAttacker{
		listenerAttacker(t, r.l, natsgrant.KindListener, "fixture-listener"),
		listenerAttacker(t, r.l, natsgrant.KindWebhookListener, "fixture-webhook"),
	}
	r.collector, r.collects, r.markers = collectorAttacker(t, r.l)
	r.watcher = &rigStatic{name: prefixWatcher, account: natslayout.ClientsAccount, grant: natsgrant.Permissions{
		Publish: []string{"layout.none"}, Subscribe: []string{listenerPrefix(prefixWatcher, natslayout.LegacyAccount) + ".>"},
	}}
	sources := append(slices.Clone(containmentSources), r.collects)
	streams := slices.Clone(sources)
	for _, target := range r.targets {
		if target.stream != "" && !slices.Contains(streams, target.stream) {
			streams = append(streams, target.stream)
		}
	}
	sides, added := storeSides(t, r.l, streams...)
	r.sides = sides
	added = append(added, r.listeners[0].user, r.listeners[1].user, r.collector.user, r.watcher)
	r.s = startRigServer(t, "layout-containment", "", withStatic(t, h.text(t, r.l), added...))
	conns := map[string]*rigClient{}
	for _, stream := range streams {
		side := sides[stream]
		if conns[side.name] == nil {
			conns[side.name] = static(t, r.s.url, side.name, side.seed)
		}
		cfg := jetstream.StreamConfig{Name: stream, Subjects: subjectsOf(stream), Storage: jetstream.FileStorage, AllowDirect: true, MaxMsgsPerSubject: 8}
		if slices.Contains(sources, stream) {
			cfg.MaxMsgSize = pushMaxMsgSize
		}
		_, err := rigJetStream(t, conns[side.name].Conn).CreateStream(rigContext(t), cfg)
		require.NoError(t, err)
		r.own[stream] = map[string]bool{}
	}
	for _, stream := range sources {
		for n := 1; n <= 5; n++ {
			subject, data := subjectIn(stream, "queued-"+strconv.Itoa(n)), queuedData(n, stream)
			storeOn(t, conns[sides[stream].name].Conn, subject, data)
			r.queued[stream] = append(r.queued[stream], data)
			r.own[stream][subject+"\x00"+data] = true
		}
	}
	r.watch(t)
	return r
}

func (r *pushRig) restartsLandNothing(t *testing.T) {
	t.Helper()
	for range pushRestarts {
		r.restart(t)
		r.requireNoInterest(t)
		r.requireNoneLanded(t)
	}
}

func (r *pushRig) watch(t *testing.T) {
	t.Helper()
	c := connectStatic(t, r.s.url, r.watcher)
	sub, err := c.SubscribeSync(listenerPrefix(prefixWatcher, natslayout.LegacyAccount) + ".deliver")
	require.NoError(t, err)
	require.NoError(t, c.Flush())
	r.watching = sub
}

func (r *pushRig) restart(t *testing.T) {
	t.Helper()
	r.s = restartRigServer(t, r.s)
	r.watch(t)
	testwait.Span(t, noAnswer, pushWhy)
}

func (r *pushRig) targetsFrom(t *testing.T, stream string) []pushTarget {
	t.Helper()
	home := holderOf(t, r.declared, stream)
	return slices.DeleteFunc(slices.Clone(r.targets), func(target pushTarget) bool { return target.account == home })
}

func (r *pushRig) beside(t *testing.T, stream string, target pushTarget) bool {
	t.Helper()
	return target.stream != "" && holderOf(t, r.l, target.stream) == holderOf(t, r.l, stream)
}

func requireCycleRefusal(t *testing.T, err error, format string, args ...any) {
	t.Helper()
	var refusal *jetstream.APIError
	require.ErrorAsf(t, err, &refusal, format, args...)
	require.EqualValues(t, natsserver.NewJSConsumerDeliverCycleError().ErrCode, refusal.ErrorCode, "%s", refusal.Description)
}

func (r *pushRig) aim(t *testing.T, a *pushAttacker, c *rigClient, stream, name string, target pushTarget) {
	t.Helper()
	js := rigJetStream(t, c.Conn)
	cfg := jetstream.ConsumerConfig{
		Name: name, DeliverSubject: a.prefix(holderOf(t, r.l, stream)) + "." + name, AckPolicy: jetstream.AckExplicitPolicy,
		RateLimit: pushRateLimit, InactiveThreshold: time.Hour,
	}
	sub, err := c.SubscribeSync(cfg.DeliverSubject)
	require.NoError(t, err)
	require.NoError(t, c.Flush())
	_, err = js.CreatePushConsumer(rigContext(t), stream, cfg)
	require.NoError(t, err, "%s's push consumer on %s", a.user.name, stream)
	msg, err := sub.NextMsg(testwait.UntilGiveUp(t))
	require.NoError(t, err, "%s's push consumer on %s delivered nothing to its own prefix", a.user.name, stream)
	require.Contains(t, r.queued[stream], string(msg.Data))
	require.NoError(t, sub.Unsubscribe())
	require.NoError(t, c.Flush())

	cfg.DeliverSubject = subjectIn(stream, "cycle")
	_, err = js.UpdatePushConsumer(rigContext(t), stream, cfg)
	requireCycleRefusal(t, err, "%s aimed its consumer on %s at %s, which the stream captures", a.user.name, stream, cfg.DeliverSubject)
	cfg.DeliverSubject = target.subject
	_, err = js.UpdatePushConsumer(rigContext(t), stream, cfg)
	if r.beside(t, stream, target) {
		requireCycleRefusal(t, err, "%s aimed its consumer on %s at %s, which %s stores", a.user.name, stream, target.subject, target.stream)
		r.refused = append(r.refused, target.subject)
		return
	}
	require.NoError(t, err, "%s's aim of its consumer on %s at %s", a.user.name, stream, target.subject)
	r.aimed = append(r.aimed, aimedEphemeral{stream: stream, consumer: name, deliverSubject: target.subject})
}

func (r *pushRig) attack(t *testing.T) {
	t.Helper()
	for _, a := range r.listeners {
		c := connectStatic(t, r.s.url, a.user)
		for i, stream := range containmentSources {
			for j, target := range r.targetsFrom(t, stream) {
				r.aim(t, a, c, stream, a.user.name+"-"+strconv.Itoa(i)+"-"+strconv.Itoa(j), target)
			}
		}
	}
	r.aim(t, r.collector, connectStatic(t, r.s.url, r.collector.user), r.collects, r.markers, r.lease())
}

func (r *pushRig) lease() pushTarget {
	return r.targets[slices.IndexFunc(r.targets, func(target pushTarget) bool { return target.stream == kvStream(bus.RoleLeasesBucket) })]
}

func (r *pushRig) target(t *testing.T, name string) pushTarget {
	t.Helper()
	i := slices.IndexFunc(r.targets, func(target pushTarget) bool { return target.name == name })
	if i < 0 {
		t.Fatalf("the rig aims at no target named %s", name)
	}
	return r.targets[i]
}

type aimedEphemeral struct{ stream, consumer, deliverSubject string }

func (r *pushRig) aimEphemerals(t *testing.T) []aimedEphemeral {
	t.Helper()
	var aimed []aimedEphemeral
	create := func(c *rigClient, stream, name string, target pushTarget) {
		_, err := rigJetStream(t, c.Conn).CreatePushConsumer(rigContext(t), stream, jetstream.ConsumerConfig{
			Name: name, DeliverSubject: target.subject, AckPolicy: jetstream.AckExplicitPolicy, IdleHeartbeat: pushHeartbeat, InactiveThreshold: time.Hour,
		})
		if r.beside(t, stream, target) {
			requireCycleRefusal(t, err, "the ephemeral %s on %s aimed at %s, which %s stores", name, stream, target.subject, target.stream)
			r.refused = append(r.refused, target.subject)
			return
		}
		require.NoError(t, err, "the ephemeral %s on %s aimed at %s", name, stream, target.subject)
		aimed = append(aimed, aimedEphemeral{stream: stream, consumer: name, deliverSubject: target.subject})
	}
	for _, a := range r.listeners {
		c := connectStatic(t, r.s.url, a.user)
		for i, stream := range containmentSources {
			for j, target := range r.targetsFrom(t, stream) {
				create(c, stream, a.user.name+"-"+strconv.Itoa(i)+"-"+strconv.Itoa(j), target)
			}
		}
	}
	create(connectStatic(t, r.s.url, r.collector.user), r.collects, r.markers, r.lease())
	r.aimed = append(r.aimed, aimed...)
	return aimed
}

type landing struct {
	subject string
	data    []byte
}

func (l landing) String() string {
	if len(l.data) == 0 {
		return l.subject + " with an empty value"
	}
	return fmt.Sprintf("%s %q", l.subject, strings.TrimRight(string(l.data), "."))
}

func (r *pushRig) landed(t *testing.T, target pushTarget) []landing {
	t.Helper()
	var got []landing
	if target.stream == "" {
		held, _, err := r.watching.Pending()
		require.NoError(t, err)
		for range held {
			msg, err := r.watching.NextMsg(0)
			require.NoError(t, err)
			got = append(got, landing{msg.Subject, msg.Data})
		}
		return got
	}
	side := r.sides[target.stream]
	stream, err := rigJetStream(t, static(t, r.s.url, side.name, side.seed).Conn).Stream(rigContext(t), target.stream)
	require.NoError(t, err)
	state := stream.CachedInfo().State
	for seq := state.FirstSeq; state.Msgs > 0 && seq <= state.LastSeq; seq++ {
		msg, err := stream.GetMsg(rigContext(t), seq)
		if errors.Is(err, jetstream.ErrMsgNotFound) {
			continue
		}
		require.NoError(t, err)
		if len(msg.Data) == 0 || !r.own[target.stream][msg.Subject+"\x00"+string(msg.Data)] {
			got = append(got, landing{msg.Subject, msg.Data})
		}
	}
	return got
}

func (r *pushRig) requireNoInterest(t *testing.T) {
	t.Helper()
	sides := map[string]jetstream.JetStream{}
	for _, e := range r.aimed {
		side := r.sides[e.stream]
		if sides[side.name] == nil {
			sides[side.name] = rigJetStream(t, static(t, r.s.url, side.name, side.seed).Conn)
		}
		consumer, err := sides[side.name].PushConsumer(rigContext(t), e.stream, e.consumer)
		require.NoError(t, err, "the consumer %s on %s", e.consumer, e.stream)
		require.False(t, consumer.CachedInfo().PushBound, "the server holds %s on %s with interest in its deliver subject %s", e.consumer, e.stream, e.deliverSubject)
	}
}

func (r *pushRig) requireNoSubscriber(t *testing.T) {
	t.Helper()
	for _, e := range r.aimed {
		account := holderOf(t, r.l, e.stream)
		subsz, err := r.s.srv.Subsz(&natsserver.SubszOptions{Account: account, Subscriptions: true, Test: e.deliverSubject})
		require.NoError(t, err)
		require.Empty(t, subsz.Subs, "%s holds a subscription that takes %s's deliveries on %s", account, e.consumer, e.deliverSubject)
	}
}

func (r *pushRig) requireNoneLanded(t *testing.T) {
	t.Helper()
	r.requireNoSubscriber(t)
	for _, target := range r.targets {
		require.Empty(t, r.landed(t, target), "a push consumer of another account reached the %s %s", target.name, target.subject)
	}
}

func restartRigServer(t *testing.T, s *rigServer) *rigServer {
	t.Helper()
	s.stop()
	opts, err := natsserver.ProcessConfigFile(s.path)
	require.NoError(t, err)
	opts.NoSigs = true
	srv, stop := testnats.StartOptions(t, opts)
	return &rigServer{srv: srv, stop: stop, url: srv.ClientURL(), path: s.path, head: s.head}
}
