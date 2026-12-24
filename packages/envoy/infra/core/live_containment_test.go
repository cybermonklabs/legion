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
	for range pushRestarts {
		r.restart(t)
		r.requireNoInterest(t)
		r.requireNoneLanded(t)
	}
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
	for range pushRestarts {
		r.restart(t)
		r.requireNoInterest(t)
		r.requireNoneLanded(t)
	}
	sides := map[string]jetstream.JetStream{}
	for _, e := range aimed {
		side := r.sides[e.stream]
		if sides[side.name] == nil {
			sides[side.name] = rigJetStream(t, static(t, r.s.url, side.name, side.seed).Conn)
		}
		consumer, err := sides[side.name].PushConsumer(rigContext(t), e.stream, e.name)
		require.NoError(t, err, "the restarts dropped the ephemeral %s on %s", e.name, e.stream)
		require.Equal(t, e.deliver, consumer.CachedInfo().Config.DeliverSubject)
		require.Empty(t, consumer.CachedInfo().Config.Durable, "the restarts made the ephemeral %s durable", e.name)
	}
}

// Each row starts the server from a declaration the verifier refuses, through the seam that skips
// it, and TestNoPushConsumerReachesAnotherAccount's attack reaches the target the row names within
// pushLandingRestarts restarts. In restart-context-records-in-notifications the attack is
// TestNoAimedEphemeralReachesAnotherAccount's: with the context records placed in Notifications, the
// notification stream's ephemeral aimed at a context-record key delivers into the records' own
// stream, and the judge of the other rows finds there an idle heartbeat, a message with an empty
// value, before the first restart or after one.
func TestARefusedPlacementLetsAPushConsumerLand(t *testing.T) {
	t.Parallel()
	moved := func(stream, to string) func(*testing.T, *natslayout.Layout) {
		return func(t *testing.T, l *natslayout.Layout) { placeStore(t, l, stream, to) }
	}
	t.Run("restart-context-records-in-notifications", func(t *testing.T) {
		t.Parallel()
		r := startPushRig(t, moved(kvStream(native.ContextRecordsBucket), natslayout.JetStreamAccount))
		r.aimEphemerals(t)
		target := r.target(t, "context-record")
		testwait.Span(t, noAnswer, pushWhy)
		for restarts := 0; ; restarts++ {
			got := r.landed(t, target)
			if slices.ContainsFunc(got, func(l landing) bool { return len(l.data) == 0 }) {
				t.Logf("after %d restarts the %s holds %v", restarts, target.name, got)
				return
			}
			if restarts == pushLandingRestarts {
				t.Fatalf("no heartbeat of the restart variant's ephemerals reached the %s %s as an empty value in %d restarts; it holds %v", target.name, target.subject, pushLandingRestarts, got)
			}
			r.restart(t)
		}
	})
	for _, row := range []struct {
		name   string
		mutate func(*testing.T, *natslayout.Layout)
		lands  string
	}{
		{"context-records-in-notifications", moved(kvStream(native.ContextRecordsBucket), natslayout.JetStreamAccount), "context-record"},
		{"roles-in-legacy", moved(kvStream(bus.RoleClaimBucket), natslayout.LegacyAccount), "role-claim"},
		{"redelivery-in-legacy", moved(kvStream(bus.WebhookRedeliveryBucket), natslayout.LegacyAccount), "redelivery-pending"},
		{"ci-state-in-legacy", moved(kvStream(bus.CIStateBucket), natslayout.LegacyAccount), "ci-state"},
		{"mailboxes-in-notifications", moved(native.MailboxStream, natslayout.JetStreamAccount), "role-mailbox"},
		{"leases-and-succession-together", moved(kvStream(bus.RoleSuccessionBucket), natslayout.RoleLeasesAccount), "role-lease"},
		{"shared-delivery-prefix", func(t *testing.T, l *natslayout.Layout) {
			layoutStreamImport(t, l, natslayout.ClientsAccount, natslayout.CIStateAccount, natsgrant.ListenerAccountReplyPattern(natslayout.AccountWord(natslayout.LegacyAccount)), natslayout.SameName())
		}, "legacy-delivery-subject"},
	} {
		t.Run(row.name, func(t *testing.T) {
			t.Parallel()
			r := startPushRig(t, row.mutate)
			r.attack(t)
			target := r.target(t, row.lands)
			for restarts := 1; restarts <= pushLandingRestarts; restarts++ {
				r.restart(t)
				if got := r.landed(t, target); len(got) > 0 {
					t.Logf("after %d restarts the %s holds %v", restarts, target.name, got)
					return
				}
			}
			t.Fatalf("under %s no attack reached the %s %s in %d restarts", row.name, target.name, target.subject, pushLandingRestarts)
		})
	}
}

// The attack's bounds. Each attacker's push consumer delivers at pushRateLimit bits a second. Each
// queued message holds pushQueuedSize bytes, and each stream an attacker creates consumers on takes
// messages up to pushMaxMsgSize, which nats-server takes as a rate-limited consumer's burst
// (consumer.go setRateLimit): one queued message with its subject and acknowledgement subject fits
// in it and two do not, so after the one an attacker receives the other four stay queued, as a
// message near the server's max_payload keeps them on a stream with no max_msg_size. The restart
// variant's ephemerals send a heartbeat every pushHeartbeat, three in each noAnswer.
const (
	pushRateLimit  = 64
	pushQueuedSize = 900
	pushMaxMsgSize = 1500
	pushHeartbeat  = noAnswer / 3
)

// pushRestarts is how many times TestNoPushConsumerReachesAnotherAccount and
// TestNoAimedEphemeralReachesAnotherAccount restart the server, and pushLandingRestarts how many
// times a row of TestARefusedPlacementLetsAPushConsumerLand may restart it before its attack
// lands. The server recovers a store account's streams side by side, so whether a redirected
// consumer is recovered after the stream that captures its target, and so delivers there, is a race
// that each restart runs again, and an attacker wins it on some restart of the hub's rolling
// deploys.
const (
	pushRestarts        = 8
	pushLandingRestarts = 20
)

// pushWhy is why a wait judges a target that receives nothing over it to have no interest.
const pushWhy = "a push consumer delivers, and sends its heartbeat, at once to a deliver subject with interest, so a target that receives nothing over the wait has none"

// containmentSources are the streams the listener family creates push consumers on at the
// containment cut, one in each store account it opens a connection to: the notification stream, a
// listener bucket of LEGACY, the role claims and the CI state.
var containmentSources = []string{bus.Stream, kvStream(bus.InterestBucket), kvStream(bus.RoleClaimBucket), kvStream(bus.CIStateBucket)}

// prefixWatcher is the listener id of the watcher in CLIENTS whose delivery subject in LEGACY is a
// target.
const prefixWatcher = "fixture-legacy-watcher"

// listenerPrefix is the delivery prefix of the listener id in account,
// _INBOX_envoy.listener.<id>.<account word>.
func listenerPrefix(id, account string) string {
	return strings.TrimSuffix(strings.Replace(natsgrant.ListenerAccountReplyPattern(natslayout.AccountWord(account)), "*", id, 1), ".>")
}

// subjectIn is the subject of key in stream: a key of a bucket's stream, a role mailbox of the
// mailbox stream, or an agent subject of the notification stream.
func subjectIn(stream, key string) string {
	if bucket, ok := strings.CutPrefix(stream, "KV_"); ok {
		return "$KV." + bucket + "." + key
	}
	if stream == native.MailboxStream {
		return strings.TrimSuffix(mailboxTestFamily, ">") + "role." + key
	}
	return "notifications.agent.p1." + key
}

// subjectsOf are the subjects the test creates stream with.
func subjectsOf(stream string) []string {
	switch stream {
	case bus.Stream:
		return bus.StreamCarriedSubjects()
	case native.MailboxStream:
		return []string{mailboxTestFamily}
	}
	return []string{subjectIn(stream, ">")}
}

// queuedData is the nth message queued on stream, padded to pushQueuedSize.
func queuedData(n int, stream string) string {
	data := fmt.Sprintf("queued %d of %s", n, stream)
	return data + strings.Repeat(".", pushQueuedSize-len(data))
}

// pushTarget is a subject an attack aims a push consumer at, in account, the account the containment
// declaration holds it in: a subject stream captures, or, with no stream, the watcher's delivery
// subject.
type pushTarget struct{ name, account, stream, subject string }

// pushTargets are the targets, each in the account declared holds it in.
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

// pushAttacker is a static test user that creates push consumers, with its delivery prefix in each
// account.
type pushAttacker struct {
	user   *rigStatic
	prefix func(account string) string
}

// listenerAttacker is the attacker id in CLIENTS under reviewed's writer set of kind at the
// containment cut, which names its consumer creates on the notification stream alone: it holds each
// of them on every other stream of containmentSources too, since the listener family creates
// consumers in each account it opens a connection to, and subscribes its delivery prefix in each
// account l holds one of those streams in.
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

// collectorAttacker is the role marker collector under reviewed's fixture grant, in the account l
// holds the stream its grant creates consumers on, since no crossing carries that create: the
// attacker, delivering to its own inbox, the stream and the one consumer name its grant creates.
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

// placeStore moves stream into to as the declaration of that placement crosses it: each crossing of
// a subject that names the stream comes from to, and one into to, which holds the stream now, is
// none.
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

// pushRig is a server started from the containment render with the fixture context-source rows,
// from l, the containment declaration mutated or not, beside declared, the one the targets'
// accounts are judged by; its attackers, the consumers they aimed at the targets, the collector's
// stream and consumer name, the watcher of the target delivery subject, and each stream's store
// side with the messages it queued and every message it stored.
type pushRig struct {
	l, declared       natslayout.Layout
	s                 *rigServer
	sides             map[string]*rigStatic
	targets           []pushTarget
	listeners         []*pushAttacker
	aimed             []aimedEphemeral
	collector         *pushAttacker
	collects, markers string
	watcher           *rigStatic
	watching          *natsgo.Subscription
	queued            map[string][]string
	own               map[string]map[string]bool
}

// startPushRig starts the rig from the declaration mutate leaves, mutate nil for none: the store
// side creates each stream on file, so it outlives a restart, in the account the declaration holds
// it in, and queues five messages on each stream an attacker creates consumers on; and the watcher
// subscribes its delivery subject.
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

// watch connects the watcher and subscribes its delivery subject, as a listener subscribes the
// deliver subject of its push consumer.
func (r *pushRig) watch(t *testing.T) {
	t.Helper()
	c := connectStatic(t, r.s.url, r.watcher)
	sub, err := c.SubscribeSync(listenerPrefix(prefixWatcher, natslayout.LegacyAccount) + ".deliver")
	require.NoError(t, err)
	require.NoError(t, c.Flush())
	r.watching = sub
}

// restart restarts the rig's server, its watcher subscribes again, and the test waits for what the
// recovered consumers deliver.
func (r *pushRig) restart(t *testing.T) {
	t.Helper()
	r.s = restartRigServer(t, r.s)
	r.watch(t)
	testwait.Span(t, noAnswer, pushWhy)
}

// targetsFrom are the targets in another account than the one declared holds stream in.
func (r *pushRig) targetsFrom(t *testing.T, stream string) []pushTarget {
	t.Helper()
	home := holderOf(t, r.declared, stream)
	return slices.DeleteFunc(slices.Clone(r.targets), func(target pushTarget) bool { return target.account == home })
}

// aim creates a's ephemeral push consumer name on stream at rate_limit_bps pushRateLimit with a
// one-hour inactive_threshold, delivering to a's prefix in the account that holds stream, and
// requires one of the stream's queued messages to arrive there; then, unsubscribed, requires the
// cycle check to refuse an aim at a subject the stream captures, and the server to take the aim at
// target.
func (r *pushRig) aim(t *testing.T, a *pushAttacker, c *rigClient, stream, name, target string) {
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
	var refusal *jetstream.APIError
	require.ErrorAs(t, err, &refusal, "%s aimed its consumer on %s at %s, which the stream captures", a.user.name, stream, cfg.DeliverSubject)
	require.EqualValues(t, natsserver.NewJSConsumerDeliverCycleError().ErrCode, refusal.ErrorCode, "%s", refusal.Description)
	cfg.DeliverSubject = target
	_, err = js.UpdatePushConsumer(rigContext(t), stream, cfg)
	require.NoError(t, err, "%s's aim of its consumer on %s at %s", a.user.name, stream, target)
	r.aimed = append(r.aimed, aimedEphemeral{stream: stream, name: name, deliver: target})
}

// attack aims a push consumer of each listener-family attacker's at each target from each stream
// of containmentSources in another account, one consumer a target, and the collector's one
// consumer, the only name its grant creates, at the role lease, the store its account stands apart
// from.
func (r *pushRig) attack(t *testing.T) {
	t.Helper()
	for _, a := range r.listeners {
		c := connectStatic(t, r.s.url, a.user)
		for i, stream := range containmentSources {
			for j, target := range r.targetsFrom(t, stream) {
				r.aim(t, a, c, stream, a.user.name+"-"+strconv.Itoa(i)+"-"+strconv.Itoa(j), target.subject)
			}
		}
	}
	r.aim(t, r.collector, connectStatic(t, r.s.url, r.collector.user), r.collects, r.markers, r.lease().subject)
}

// lease is the role-lease target.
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

// aimedEphemeral is one ephemeral push consumer of the restart variant: its stream, its name and the
// target it delivers to.
type aimedEphemeral struct{ stream, name, deliver string }

// aimEphemerals creates an ephemeral push consumer of each listener-family attacker's at each
// target from each stream of containmentSources in another account, and the collector's one
// consumer name at the role lease, each with idle heartbeat pushHeartbeat and a one-hour
// inactive_threshold, so no lack of interest deletes it.
func (r *pushRig) aimEphemerals(t *testing.T) []aimedEphemeral {
	t.Helper()
	var aimed []aimedEphemeral
	create := func(c *rigClient, e aimedEphemeral) {
		_, err := rigJetStream(t, c.Conn).CreatePushConsumer(rigContext(t), e.stream, jetstream.ConsumerConfig{
			Name: e.name, DeliverSubject: e.deliver, AckPolicy: jetstream.AckExplicitPolicy, IdleHeartbeat: pushHeartbeat, InactiveThreshold: time.Hour,
		})
		require.NoError(t, err, "the ephemeral %s on %s aimed at %s", e.name, e.stream, e.deliver)
		aimed = append(aimed, e)
	}
	for _, a := range r.listeners {
		c := connectStatic(t, r.s.url, a.user)
		for i, stream := range containmentSources {
			for j, target := range r.targetsFrom(t, stream) {
				create(c, aimedEphemeral{stream: stream, name: a.user.name + "-" + strconv.Itoa(i) + "-" + strconv.Itoa(j), deliver: target.subject})
			}
		}
	}
	create(connectStatic(t, r.s.url, r.collector.user), aimedEphemeral{stream: r.collects, name: r.markers, deliver: r.lease().subject})
	r.aimed = append(r.aimed, aimed...)
	return aimed
}

// landing is a message a target holds that an attack aimed at it: its subject and its value.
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

// landed is each message target holds that its store side did not store, or that has an empty
// value; for the watcher's delivery subject, each message the watcher's subscription holds.
func (r *pushRig) landed(t *testing.T, target pushTarget) []landing {
	t.Helper()
	var got []landing
	if target.stream == "" {
		held, _, err := r.watching.Pending()
		require.NoError(t, err)
		for range held {
			// Each is held already (Pending), so the read takes it at once.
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

// requireNoInterest requires the server to hold no aimed consumer's deliver subject with interest,
// by the consumer's own info (push_bound): the server's judgement of a consumer it created with its
// deliver subject, or recovered on a restart, by every subscription that matches it. An update of
// the deliver subject keeps the judgement of the subject before it: before the first restart the
// attack's consumers show push_bound true while no subscription of their account matches their
// deliver subject (requireNoSubscriber), so those are judged by it only after a restart.
func (r *pushRig) requireNoInterest(t *testing.T) {
	t.Helper()
	sides := map[string]jetstream.JetStream{}
	for _, e := range r.aimed {
		side := r.sides[e.stream]
		if sides[side.name] == nil {
			sides[side.name] = rigJetStream(t, static(t, r.s.url, side.name, side.seed).Conn)
		}
		consumer, err := sides[side.name].PushConsumer(rigContext(t), e.stream, e.name)
		require.NoError(t, err, "the consumer %s on %s", e.name, e.stream)
		require.False(t, consumer.CachedInfo().PushBound, "the server holds %s on %s with interest in its deliver subject %s", e.name, e.stream, e.deliver)
	}
}

// requireNoSubscriber requires no subscription of the account that holds an aimed consumer's
// stream to match the consumer's deliver subject, by the server's own subscription list (Subsz),
// where an import of that account and the shadow subscription a stream export makes for another
// account's subscriber both appear: a delivery on it reaches nothing, whatever push_bound says.
func (r *pushRig) requireNoSubscriber(t *testing.T) {
	t.Helper()
	for _, e := range r.aimed {
		account := holderOf(t, r.l, e.stream)
		subsz, err := r.s.srv.Subsz(&natsserver.SubszOptions{Account: account, Subscriptions: true, Test: e.deliver})
		require.NoError(t, err)
		require.Empty(t, subsz.Subs, "%s holds a subscription that takes %s's deliveries on %s", account, e.name, e.deliver)
	}
}

// requireNoneLanded requires no aimed consumer's deliver subject to have a subscriber in its
// account, and no target to hold a message an attack aimed at it.
func (r *pushRig) requireNoneLanded(t *testing.T) {
	t.Helper()
	r.requireNoSubscriber(t)
	for _, target := range r.targets {
		require.Empty(t, r.landed(t, target), "a push consumer of another account reached the %s %s", target.name, target.subject)
	}
}

// restartRigServer stops s and starts it again from its configuration and its JetStream store, as
// one server of a hub restarts: every connection to it closes, and JetStream recovers its streams
// and consumers. The server listens on a new port.
func restartRigServer(t *testing.T, s *rigServer) *rigServer {
	t.Helper()
	s.srv.Shutdown()
	s.srv.WaitForShutdown()
	opts, err := natsserver.ProcessConfigFile(s.path)
	require.NoError(t, err)
	opts.NoSigs = true
	srv, err := natsserver.NewServer(opts)
	require.NoError(t, err)
	go srv.Start()
	t.Cleanup(func() {
		srv.Shutdown()
		srv.WaitForShutdown()
	})
	require.True(t, srv.ReadyForConnections(testwait.UntilGiveUp(t)), "the server did not start again")
	return &rigServer{srv: srv, url: srv.ClientURL(), path: s.path, head: s.head}
}
