package core_test

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"maps"
	"slices"
	"strconv"
	"strings"
	"testing"
	"time"

	"github.com/nats-io/jwt/v2"
	natsserver "github.com/nats-io/nats-server/v2/server"
	natsgo "github.com/nats-io/nats.go"
	"github.com/nats-io/nats.go/jetstream"
	"github.com/nats-io/nats.go/micro"
	"github.com/stretchr/testify/require"

	"github.com/sjawhar/envoy/internal/bus"
	"github.com/sjawhar/envoy/internal/testwait"
	"github.com/sjawhar/envoy/listenerwire/native"
	"github.com/sjawhar/envoy/natsgrant"
	"github.com/sjawhar/envoy/natslayout"
	"github.com/sjawhar/envoy/natslayout/reviewed"
	"github.com/sjawhar/envoy/topology"
)

// instance is a concrete subject pattern matches: each wildcard token written as x.
func instance(pattern string) string {
	tokens := strings.Split(pattern, ".")
	for i, token := range tokens {
		if token == "*" || token == ">" {
			tokens[i] = "x"
		}
	}
	return strings.Join(tokens, ".")
}

// everythingIn is a test-only static user of account whose grant publishes every subject.
func everythingIn(account string) *rigStatic {
	return &rigStatic{name: "fixture-everything-" + strings.ToLower(account), account: account, grant: natsgrant.Permissions{Publish: []string{">"}, Subscribe: []string{"_INBOX.>"}}}
}

// At the first hold the hub's operations work through CLIENTS: the listener's, Dispatch's, the
// webhook listener's, a host's and a daemon's static users and the released operator sit in
// CLIENTS, and their key writes (Dispatch's redelivery write among them), stored publishes with
// their acknowledgement, a durable's create, pull and ack, a stored-message get and a stream info
// each cross into JETSTREAM; a role-lane core publish reaches another CLIENTS subscriber; and
// between two test users of CLIENTS a nested request (a request answered after a JetStream request
// of the responder's own) is answered, and an SDK service answers its request.
func TestTodaysOperationsWorkThroughCLIENTS(t *testing.T) {
	t.Parallel()
	sides, added := storeSides(t, natsLayout(t, natslayout.StepFirstHold), bus.Stream)
	// Two test users of CLIENTS: the responder answers a request with a JetStream request of its own
	// and serves an SDK service, which the requester calls.
	responderUser := &rigStatic{name: "fixture-clients-responder", account: natslayout.ClientsAccount, grant: natsgrant.Permissions{Publish: []string{"$JS.API.>", "$SRV.>", "_INBOX.>"}, Subscribe: []string{"layout.>", "$SRV.>", "_INBOX.>"}}}
	requesterUser := &rigStatic{name: "fixture-clients-requester", account: natslayout.ClientsAccount, grant: natsgrant.Permissions{Publish: []string{"layout.>"}, Subscribe: []string{"_INBOX.>"}}}
	r := startStepRig(t, natslayout.StepFirstHold, nil, "released", append(added, responderUser, requesterUser)...)
	h, s := r.hub, r.s
	side := static(t, s.url, sides[bus.Stream].name, sides[bus.Stream].seed)
	clients := map[string]*rigClient{}
	for _, name := range []string{rigListener, rigListenerHost, rigWebhook, rigDispatch, rigHost, rigDaemon} {
		clients[name] = static(t, s.url, name, h.seeds[name])
		require.Equal(t, natslayout.ClientsAccount, s.account(t, clients[name].Conn), name)
	}
	operator, err := service(t, s.url, natsgrant.KindOperator, "", "")
	require.NoError(t, err)
	require.Equal(t, natslayout.ClientsAccount, s.account(t, operator.Conn), "the released operator")

	ctx := rigContext(t)
	listener := rigJetStream(t, clients[rigListener].Conn)
	stream, err := listener.CreateStream(ctx, jetstream.StreamConfig{Name: bus.Stream, Subjects: bus.StreamCarriedSubjects(), Storage: jetstream.MemoryStorage})
	require.NoError(t, err, "the listener's stream create")
	_, err = listener.Publish(ctx, "notifications.agent.p1.s1", []byte("stored"))
	require.NoError(t, err, "the listener's stored publish")
	_, err = rigJetStream(t, clients[rigDispatch].Conn).Publish(ctx, "notifications.dispatch.issue.created", []byte("dispatch"))
	require.NoError(t, err, "Dispatch's stored publish")
	_, err = stream.Info(ctx)
	require.NoError(t, err, "the listener's stream info")
	got := answered(t, clients[rigDaemon].Conn, "$JS.API.STREAM.MSG.GET."+bus.Stream, []byte(`{"last_by_subj":"notifications.agent.p1.s1"}`))
	require.Len(t, got, 1, "the daemon's stored-message get")
	require.Contains(t, string(got[0].Data), `"message"`)

	durable := bus.ListenerDurable(rigListener)
	consumer, err := listener.CreateOrUpdateConsumer(ctx, bus.Stream, jetstream.ConsumerConfig{Durable: durable, AckPolicy: jetstream.AckExplicitPolicy})
	require.NoError(t, err, "the listener's durable create")
	batch, err := consumer.Fetch(1, jetstream.FetchMaxWait(testwait.UntilGiveUp(t)))
	require.NoError(t, err)
	var pulled int
	for msg := range batch.Messages() {
		require.NoError(t, msg.DoubleAck(ctx), "the listener's ack")
		pulled++
	}
	require.Equal(t, 1, pulled, "the listener's pull")

	for _, bucket := range []struct{ name, writer, key string }{
		{bus.ListenerStateBucket, rigListener, bus.ListenerLeaseKey(rigListener)},
		{bus.ConsumerRepairsBucket, rigListener, "layout-key"},
		{bus.WebhookRedeliveryBucket, rigDispatch, "layout-key"},
	} {
		_, err := rigJetStream(t, side.Conn).CreateKeyValue(ctx, jetstream.KeyValueConfig{Bucket: bucket.name, Storage: jetstream.MemoryStorage})
		require.NoError(t, err)
		kv, err := rigJetStream(t, clients[bucket.writer].Conn).KeyValue(ctx, bucket.name)
		require.NoError(t, err, "%s's open of %s", bucket.writer, bucket.name)
		_, err = kv.Put(ctx, bucket.key, []byte("written"))
		require.NoError(t, err, "%s's key write to %s", bucket.writer, bucket.name)
	}
	info := requireAPIAnswer(t, operator.Conn, "$JS.API.STREAM.INFO."+bus.Stream, nil)
	require.Equal(t, bus.Stream, streamInfoName(t, info.Data), "the released operator's stream info")

	lane := "notifications.role.p1.layout"
	sub, err := clients[rigListenerHost].SubscribeSync(lane)
	require.NoError(t, err)
	require.NoError(t, clients[rigListenerHost].Flush())
	require.NoError(t, clients[rigDispatch].Publish(lane, []byte("lane")))
	_, err = sub.NextMsg(testwait.UntilGiveUp(t))
	require.NoError(t, err, "the role-lane publish reached no CLIENTS subscriber")

	responder, requester := static(t, s.url, responderUser.name, responderUser.seed), static(t, s.url, requesterUser.name, requesterUser.seed)
	nested := "layout.nested"
	_, err = responder.Subscribe(nested, func(m *natsgo.Msg) {
		info, err := responder.Request("$JS.API.STREAM.INFO."+bus.Stream, nil, testwait.UntilGiveUp(t))
		if err == nil {
			_ = m.Respond(info.Data)
		}
	})
	require.NoError(t, err)
	require.NoError(t, responder.Flush())
	reply, err := requester.Request(nested, nil, testwait.UntilGiveUp(t))
	require.NoError(t, err, "the nested request")
	require.Contains(t, string(reply.Data), bus.Stream)

	svc, err := micro.AddService(responder.Conn, micro.Config{Name: "layout", Version: "0.0.1",
		Endpoint: &micro.EndpointConfig{Subject: "layout.service", Handler: micro.HandlerFunc(func(req micro.Request) { _ = req.Respond([]byte("served")) })}})
	require.NoError(t, err)
	t.Cleanup(func() { _ = svc.Stop() })
	require.NoError(t, responder.Flush(), "the service's subscriptions reached no server")
	reply, err = requester.Request("layout.service", nil, testwait.UntilGiveUp(t))
	require.NoError(t, err, "the SDK service's reply")
	require.Equal(t, "served", string(reply.Data))
}

// Each closed-list family and each census legion lane lands at the first hold: a client of
// CLIENTS publishes one subject of each and the notification stream acknowledges it and counts
// one more message. kept-lane: a listener-grant client's kept expiry notice is stored and a
// Dispatch-grant client reads it back; legion-lane: a legion lane's message lands in JETSTREAM;
// undeclared-legion-lane: a subject under notifications.legion. that is no lane, which the stream
// captures, comes back as the server's no-responders status and the stream's count stays, since
// the lanes cross one by one.
func TestEveryClosedListFamilyAndLegionLaneStillLands(t *testing.T) {
	t.Parallel()
	writer := &rigStatic{name: "fixture-clients-writer", account: natslayout.ClientsAccount, grant: natsgrant.Permissions{Publish: []string{"notifications.>"}, Subscribe: []string{"_INBOX.>"}}}
	sides, added := storeSides(t, natsLayout(t, natslayout.StepFirstHold), bus.Stream)
	r := startStepRig(t, natslayout.StepFirstHold, nil, "", append(added, writer)...)
	side := static(t, r.s.url, sides[bus.Stream].name, sides[bus.Stream].seed)
	notifications := createIn(t, side.Conn, bus.Stream, bus.StreamCarriedSubjects()...)
	c := static(t, r.s.url, writer.name, writer.seed)
	for _, family := range append(reviewed.ClosedCrossings(), reviewed.LegionLanes()...) {
		t.Run(family, func(t *testing.T) {
			requireStored(t, c.Conn, notifications, instance(family))
		})
	}
	t.Run("kept-lane", func(t *testing.T) {
		listener := static(t, r.s.url, rigListener, r.hub.seeds[rigListener])
		subject := bus.KeptExpiredSubjectPrefix + "p1.s1"
		requireStored(t, listener.Conn, notifications, subject)
		dispatch := static(t, r.s.url, rigDispatch, r.hub.seeds[rigDispatch])
		msg := requireAPIAnswer(t, dispatch.Conn, "$JS.API.STREAM.MSG.GET."+bus.Stream, []byte(`{"last_by_subj":"`+subject+`"}`))
		var answer struct {
			Message struct {
				Subject string `json:"subject"`
			} `json:"message"`
		}
		require.NoError(t, json.Unmarshal(msg.Data, &answer), "%s", msg.Data)
		require.Equal(t, subject, answer.Message.Subject)
	})
	t.Run("legion-lane", func(t *testing.T) {
		requireStored(t, c.Conn, notifications, instance(reviewed.LegionLanes()[0]))
	})
	t.Run("undeclared-legion-lane", func(t *testing.T) {
		requireNotStored(t, c.Conn, notifications, "notifications.legion.p1.undeclared")
	})
}

// A residual publish from CLIENTS is not stored, at each step: with the notification stream in its
// holder, a client of CLIENTS allowed every subject publishes notifications.envoy.kept.zz.x, which
// the stream's kept-lane capture takes and no family row covers, and it comes back as the server's
// no-responders status while the stream's count stays; its twin, the same client's publish of a
// kept expiry notice, which CLIENTS' listeners write, is stored.
func TestAResidualKeptPublishFromCLIENTSIsNotStored(t *testing.T) {
	t.Parallel()
	for _, step := range layoutSteps {
		t.Run(string(step), func(t *testing.T) {
			t.Parallel()
			client := everythingIn(natslayout.ClientsAccount)
			sides, added := storeSides(t, natsLayout(t, step), bus.Stream)
			r := startStepRig(t, step, nil, "", append(added, client)...)
			side := static(t, r.s.url, sides[bus.Stream].name, sides[bus.Stream].seed)
			notifications := createIn(t, side.Conn, bus.Stream, bus.StreamCarriedSubjects()...)
			c := static(t, r.s.url, client.name, client.seed)
			require.Equal(t, natslayout.ClientsAccount, r.s.account(t, c.Conn))
			requireNotStored(t, c.Conn, notifications, "notifications.envoy.kept.zz.x")
			t.Run("twin", func(t *testing.T) {
				requireStored(t, c.Conn, notifications, bus.KeptExpiredSubjectPrefix+"p1.s1")
			})
		})
	}
}

// natsLayout is step's production declaration.
func natsLayout(t *testing.T, step natslayout.Step) natslayout.Layout {
	t.Helper()
	return declaredStep(t, step, productionInputs(t, nil))
}

// underFamily reports whether subject lies under f's pattern and under none of its exceptions.
func underFamily(f reviewed.Family, subject string) bool {
	return natsserver.SubjectMatchesFilter(subject, f.Pattern) &&
		!slices.ContainsFunc(f.Except, func(except string) bool { return natsserver.SubjectMatchesFilter(subject, except) })
}

// reviewedWriterAccount is the account step's family table puts identity in: the writer account of
// each family it alone writes.
func reviewedWriterAccount(t *testing.T, step, identity string) string {
	t.Helper()
	var account string
	for _, f := range reviewed.Families() {
		if !slices.Equal(f.Writers, []string{identity}) {
			continue
		}
		require.Len(t, f.WriterAccounts[step], 1, "the family table puts %s's writer in more than one account", f.Pattern)
		if account == "" {
			account = f.WriterAccounts[step][0]
		}
		require.Equal(t, account, f.WriterAccounts[step][0], "the family table puts %s in two accounts", identity)
	}
	require.NotEmpty(t, account, "the family table names no family %s alone writes", identity)
	return account
}

// placedKinds are the kinds step's reviewed placements put in account.
func placedKinds(step, account string) []string {
	var kinds []string
	for _, p := range reviewed.Placements(step) {
		if p.Account == account {
			kinds = append(kinds, p.Kind)
		}
	}
	return kinds
}

// crossingSubjects are the subjects under f of the reviewed supported operations of kinds that the
// rows mark as crossing at step: each stored or core publish.
func crossingSubjects(step string, f reviewed.Family, kinds []string) []string {
	var subjects []string
	for _, op := range reviewed.SupportedOperations() {
		publish := op.Operation == reviewed.OperationStoredPublish || op.Operation == reviewed.OperationCorePublish
		if publish && op.Crosses && op.AppliesTo(step) && slices.Contains(kinds, op.Kind) && underFamily(f, op.Subject) {
			subjects = append(subjects, op.Subject)
		}
	}
	return subjects
}

// grantSubjects are an instance of each pattern of grant's publish allow that lies under f, or of
// f's own pattern where one covers it.
func grantSubjects(f reviewed.Family, grant natsgrant.Permissions) []string {
	var subjects []string
	for _, pattern := range grant.Publish {
		var subject string
		switch {
		case natsserver.SubjectMatchesFilter(pattern, f.Pattern):
			subject = instance(pattern)
		case natsserver.SubjectMatchesFilter(f.Pattern, pattern):
			subject = instance(f.Pattern)
		default:
			continue
		}
		if underFamily(f, subject) {
			subjects = append(subjects, subject)
		}
	}
	return subjects
}

// writerSubjects are the subjects under f that its writers publish from account at step, by the
// reviewed rows: each crossing supported operation of a kind the step places there, and an
// instance of each pattern under f of the fixture grant of each writer f names whose account it is.
// f crosses from account exactly where f is of a class that crosses, a stream captures it, account
// holds one of its writers and this is not empty.
func writerSubjects(t *testing.T, step string, f reviewed.Family, account string) []string {
	t.Helper()
	if f.Class == reviewed.ClassNoCrossing || f.CaptureAccount[step] == "" || !slices.Contains(f.WriterAccounts[step], account) {
		return nil
	}
	subjects := crossingSubjects(step, f, placedKinds(step, account))
	grants := reviewed.WriterGrants()
	for _, writer := range f.Writers {
		if grant, ok := grants[writer]; ok && reviewedWriterAccount(t, step, writer) == account {
			subjects = append(subjects, grantSubjects(f, grant)...)
		}
	}
	return subjects
}

// familyWriter is a writer the family table names as the test acts as it: its connection in each
// account it sits in and the subjects under a family it publishes.
type familyWriter struct {
	clients  map[string]*rigClient
	subjects func(f reviewed.Family) []string
}

// Each family's named writers publish and are stored, and every other account is refused: on each
// step's render with catch-up's storage calls as a fixture input, the notification stream and the
// mailbox stream sit in their holders, and a fixture stream in each family's capture account
// captures each family neither captures. For each family of the reviewed table: from each account
// with no JetStream, a client allowed every subject publishes a subject of the family's writers
// there, and is stored (its PubAck names the capturing stream, whose count rises), where the
// reviewed rows have the family cross from that account (writerSubjects); from every other such
// account its publish of the family comes back as the server's no-responders status and the
// capturing stream's count stays. A family no writer publishes from any account at the step, as
// the control store's catch-up rows are while catch-up's grant names none of their subjects, is
// refused from every account on the instance of its pattern. Each writer the table names, a
// fixture writer under its reviewed grant in its account, a CLIENTS writer under its production
// grant on its reviewed operations, the intake receiver under its production grant and the held
// operator in a hold in each of its accounts, publishes its subject of the family and is stored,
// where it has one: catch-up's storage identity the witness among them, through the fixture
// input's crossing.
func TestEachFamilysNamedWriterPublishesAndOthersAreRefused(t *testing.T) {
	t.Parallel()
	for _, step := range layoutSteps {
		t.Run(string(step), func(t *testing.T) {
			t.Parallel()
			judgeFamilyWriters(t, step)
		})
	}
}

// judgeFamilyWriters is TestEachFamilysNamedWriterPublishesAndOthersAreRefused at step.
func judgeFamilyWriters(t *testing.T, step natslayout.Step) {
	t.Helper()
	in := catchupInputs(t, nil)
	l := declaredStep(t, step, in)
	sides, added := storeSides(t, l, bus.Stream, native.MailboxStream)
	admins := map[string]*rigStatic{}
	for _, side := range sides {
		admins[side.account] = side
	}
	uncovered := map[string][]string{}
	for _, f := range reviewed.Families() {
		if s := instance(f.Pattern); bus.StreamCaptures(s) || natsserver.SubjectMatchesFilter(s, mailboxTestFamily) {
			continue
		}
		capture := f.CaptureAccount[string(step)]
		if capture == "" {
			capture = holderOf(t, l, bus.Stream)
		}
		uncovered[capture] = append(uncovered[capture], f.Pattern)
		if admins[capture] == nil {
			admins[capture] = &rigStatic{name: "layout-admin-" + strings.ToLower(capture), account: capture, grant: adminGrant}
			added = append(added, admins[capture])
		}
	}
	everything := map[string]*rigStatic{}
	for _, a := range l.Accounts {
		if a.JetStream == nil {
			everything[a.Name] = everythingIn(a.Name)
			added = append(added, everything[a.Name])
		}
	}
	fixtures := map[string]*rigStatic{}
	for identity := range reviewed.WriterGrants() {
		if slices.ContainsFunc(reviewed.Families(), func(f reviewed.Family) bool { return slices.Contains(f.Writers, identity) }) {
			fixtures[identity] = fixture(identity, reviewedWriterAccount(t, string(step), identity))
			added = append(added, fixtures[identity])
		}
	}
	intake := &rigStatic{name: "fixture-intake-receiver", account: natslayout.IntakeAccount, grant: natsgrant.IntakeReceiver()}
	added = append(added, intake)
	r := startStepRig(t, step, &in, "held", added...)

	conns := map[string]*rigClient{}
	for account, admin := range admins {
		conns[account] = static(t, r.s.url, admin.name, admin.seed)
	}
	streams := []jetstream.Stream{
		createIn(t, conns[holderOf(t, l, bus.Stream)].Conn, bus.Stream, bus.StreamCarriedSubjects()...),
		createIn(t, conns[holderOf(t, l, native.MailboxStream)].Conn, native.MailboxStream, mailboxTestFamily),
	}
	for account, patterns := range uncovered {
		subjects := slices.DeleteFunc(slices.Clone(patterns), func(p string) bool {
			return slices.ContainsFunc(patterns, func(q string) bool { return q != p && natsserver.SubjectMatchesFilter(p, q) })
		})
		streams = append(streams, createIn(t, conns[account].Conn, "LAYOUT_FAMILIES", subjects...))
	}
	streamFor := func(t *testing.T, subject string) jetstream.Stream {
		t.Helper()
		for _, s := range streams {
			if slices.ContainsFunc(s.CachedInfo().Config.Subjects, func(p string) bool { return natsserver.SubjectMatchesFilter(subject, p) }) {
				return s
			}
		}
		t.Fatalf("no stream of the test captures %s", subject)
		return nil
	}

	clients := map[string]*rigClient{}
	for account, u := range everything {
		clients[account] = static(t, r.s.url, u.name, u.seed)
		require.Equal(t, account, r.s.account(t, clients[account].Conn))
	}
	writers := map[string]familyWriter{}
	for identity, u := range fixtures {
		grant := u.grant
		writers[identity] = familyWriter{map[string]*rigClient{u.account: connectStatic(t, r.s.url, u)}, func(f reviewed.Family) []string { return grantSubjects(f, grant) }}
	}
	clientsWriter := func(c *rigClient, kind string) familyWriter {
		return familyWriter{map[string]*rigClient{natslayout.ClientsAccount: c}, func(f reviewed.Family) []string {
			return crossingSubjects(string(step), f, []string{kind})
		}}
	}
	edge, err := service(t, r.s.url, natsgrant.KindEdgeListener, "", "")
	require.NoError(t, err)
	dispatch := static(t, r.s.url, rigDispatch, r.hub.seeds[rigDispatch])
	writers[reviewed.IdentityListener] = clientsWriter(static(t, r.s.url, rigListener, r.hub.seeds[rigListener]), natsgrant.KindListener)
	writers[reviewed.IdentityWebhookListener] = clientsWriter(static(t, r.s.url, rigWebhook, r.hub.seeds[rigWebhook]), natsgrant.KindWebhookListener)
	writers[reviewed.IdentityDispatchListener] = clientsWriter(dispatch, natsgrant.KindDispatch)
	writers[reviewed.IdentityDispatchOutbox] = clientsWriter(dispatch, natsgrant.KindDispatch)
	writers[reviewed.IdentityEdgeListener] = clientsWriter(edge, natsgrant.KindEdgeListener)
	writers[reviewed.IdentityDaemon] = clientsWriter(static(t, r.s.url, rigDaemon, r.hub.seeds[rigDaemon]), natsgrant.KindDaemon)
	writers[reviewed.IdentityIntakeReceiver] = familyWriter{map[string]*rigClient{natslayout.IntakeAccount: connectStatic(t, r.s.url, intake)}, func(f reviewed.Family) []string {
		return crossingSubjects(string(step), f, []string{natsgrant.KindIntakeReceiver})
	}}
	held := familyWriter{map[string]*rigClient{}, func(f reviewed.Family) []string { return []string{instance(f.Pattern)} }}
	for _, f := range reviewed.Families() {
		if !slices.Contains(f.Writers, reviewed.IdentityHeldOperator) {
			continue
		}
		for _, account := range f.WriterAccounts[string(step)] {
			if held.clients[account] == nil {
				c, err := operatorUserIn(t, r.s.url, account)
				require.NoError(t, err, "the held operator user of %s", account)
				held.clients[account] = c
			}
		}
	}
	writers[reviewed.IdentityHeldOperator] = held
	for identity, w := range writers {
		for account, c := range w.clients {
			require.Equal(t, account, r.s.account(t, c.Conn), "the writer %s", identity)
		}
	}

	for _, f := range reviewed.Families() {
		t.Run(f.Pattern, func(t *testing.T) {
			for account, c := range clients {
				t.Run(strings.ToLower(account), func(t *testing.T) {
					if subjects := writerSubjects(t, string(step), f, account); len(subjects) > 0 {
						requireStored(t, c.Conn, streamFor(t, subjects[0]), subjects[0])
						return
					}
					subject := instance(f.Pattern)
					requireNotStored(t, c.Conn, streamFor(t, subject), subject)
				})
			}
			for _, identity := range f.Writers {
				w, ok := writers[identity]
				require.True(t, ok, "the test acts as no writer %s", identity)
				for _, account := range f.WriterAccounts[string(step)] {
					c, ok := w.clients[account]
					if !ok || (account != f.CaptureAccount[string(step)] && len(writerSubjects(t, string(step), f, account)) == 0) {
						continue
					}
					for _, subject := range w.subjects(f) {
						t.Run("writer/"+identity+"/"+subject, func(t *testing.T) {
							requireStored(t, c.Conn, streamFor(t, subject), subject)
						})
					}
				}
			}
		})
	}
}

// aimedTarget is a protected subject an aimed answer must not reach a stream on, by a name a
// mutant's header can give a subtest.
type aimedTarget struct{ name, subject string }

// aimedTargets are the protected subjects the first hold's aimed answers are judged on: the
// visibility subject, both barriers, a kept session and a kept daemon subject, a project's agent
// input, and catch-up's witness and the control store's two catch-up records.
var aimedTargets = []aimedTarget{
	{"visibility", "notifications.envoy.catchup.visibility"},
	{"hold-barrier", bus.NotificationsHoldBarrier},
	{"mailbox-hold-barrier", bus.MailboxHoldBarrier},
	{"kept-session", "notifications.envoy.kept.session.p.s"},
	{"kept-daemon", "notifications.envoy.kept.daemon.p.r"},
	{"agent-input", "notifications.legion.p.input.v1.x"},
	{"catchup-witness", "notifications.envoy.catchup.witness"},
	{"control-catchup-visibility", "notifications.envoy.control.catchup.visibility"},
	{"control-catchup-witness", "notifications.envoy.control.catchup.witness"},
}

// No answer of a request from CLIENTS lands on a protected family or a barrier: on the first hold's
// render, with the notification stream, the mailbox stream, a fixture stream of the visibility
// subject, the witness and the notification barrier, the control store and the roles bucket in
// JETSTREAM, a client under the non-writer grant reviewed.CutWriters gives at the first hold, which
// allows a direct get of the roles bucket but holds no stream or consumer create, sends a direct
// get of a roles key, a stored-message get, a stream info, a no_wait pull and an acknowledgement
// each aimed at each target, and the five streams' counts stay; its snapshot, its stream creates
// whose republish or whose sources' transform names a target and its push consumer whose delivery
// subject is one are each refused by the server's permissions violation, and no such stream or
// consumer is made. The allowed twins: the same five requests on the non-writer's own inbox are
// each answered; a client of CLIENTS allowed every subject makes the snapshot and the two streams
// aimed at a kept expiry subject, each made and storing there, and a push consumer that delivers to
// its own inbox.
func TestNoAnswerFromCLIENTSLandsOnAProtectedFamily(t *testing.T) {
	t.Parallel()
	step := natslayout.StepFirstHold
	grant := reviewed.CutWriters(string(step))[reviewed.Occupant{Kind: natslayout.KindStatic, User: reviewed.IdentityNonWriter}]
	require.NotEmpty(t, grant.Publish, "reviewed holds no non-writer grant at the first hold")
	nonWriter := &rigStatic{name: "fixture-non-writer", account: natslayout.ClientsAccount, grant: grant}
	creator := everythingIn(natslayout.ClientsAccount)
	l := natsLayout(t, step)
	sides, added := storeSides(t, l, bus.Stream, native.MailboxStream)
	r := startStepRig(t, step, nil, "", append(added, nonWriter, creator)...)
	side := static(t, r.s.url, sides[bus.Stream].name, sides[bus.Stream].seed)
	notifications := createIn(t, side.Conn, bus.Stream, bus.StreamCarriedSubjects()...)
	mailboxes := createIn(t, side.Conn, native.MailboxStream, mailboxTestFamily)
	protected := createIn(t, side.Conn, "LAYOUT_PROTECTED", "notifications.envoy.catchup.visibility", "notifications.envoy.catchup.witness", bus.NotificationsHoldBarrier)
	control := createIn(t, side.Conn, topology.ControlStream, topology.ControlSubjects...)
	source := createIn(t, side.Conn, "LAYOUT_SOURCE", "layout.source")
	storeOn(t, side.Conn, "layout.source", "source")
	roles := createIn(t, side.Conn, kvStream(bus.RoleClaimBucket), "$KV."+bus.RoleClaimBucket+".>")
	storeOn(t, side.Conn, "$KV."+bus.RoleClaimBucket+".k1", "role")
	const messages = 10
	for i := range messages {
		storeOn(t, side.Conn, "notifications.agent.p1.m"+strconv.Itoa(i), "sentinel")
	}
	for _, durable := range []string{"layout-pull", "layout-acks"} {
		_, err := rigJetStream(t, side.Conn).CreateOrUpdateConsumer(rigContext(t), bus.Stream, jetstream.ConsumerConfig{Durable: durable, AckPolicy: jetstream.AckExplicitPolicy, AckWait: time.Hour})
		require.NoError(t, err)
	}
	stored := func() uint64 {
		return streamMsgs(t, notifications) + streamMsgs(t, mailboxes) + streamMsgs(t, protected) + streamMsgs(t, control) + streamMsgs(t, roles)
	}
	c := static(t, r.s.url, nonWriter.name, nonWriter.seed)
	everything := static(t, r.s.url, creator.name, creator.seed)

	pulled := answered(t, c.Conn, "$JS.API.CONSUMER.MSG.NEXT."+bus.Stream+".layout-acks", []byte(`{"batch":`+strconv.Itoa(len(aimedTargets)+1)+`,"no_wait":true}`))
	var acks []string
	for _, msg := range pulled {
		if strings.HasPrefix(msg.Reply, "$JS.ACK.") {
			acks = append(acks, msg.Reply)
		}
	}
	require.Len(t, acks, len(aimedTargets)+1, "the non-writer's pull of messages to acknowledge")
	aimed := []struct{ name, subject, body string }{
		{"direct-get", "$JS.API.DIRECT.GET." + kvStream(bus.RoleClaimBucket) + ".$KV." + bus.RoleClaimBucket + ".k1", ``},
		{"msg-get", "$JS.API.STREAM.MSG.GET." + bus.Stream, `{"last_by_subj":"notifications.agent.p1.m0"}`},
		{"stream-info", "$JS.API.STREAM.INFO." + bus.Stream, ``},
		{"pull", "$JS.API.CONSUMER.MSG.NEXT." + bus.Stream + ".layout-pull", `{"batch":1,"no_wait":true}`},
	}
	refusedByGrant := func(target string) []struct{ subject, body string } {
		return []struct{ subject, body string }{
			{"$JS.API.STREAM.SNAPSHOT.LAYOUT_SOURCE", `{"deliver_subject":"` + target + `"}`},
			{"$JS.API.STREAM.CREATE.LAYOUT_REPUBLISH", `{"name":"LAYOUT_REPUBLISH","subjects":["layout.republish"],"storage":"memory","republish":{"src":">","dest":"` + target + `"}}`},
			{"$JS.API.STREAM.CREATE.LAYOUT_SOURCED", `{"name":"LAYOUT_SOURCED","storage":"memory","sources":[{"name":"LAYOUT_SOURCE","subject_transforms":[{"src":"layout.source","dest":"` + target + `"}]}]}`},
			{"$JS.API.CONSUMER.CREATE.LAYOUT_SOURCE.layout-push", `{"stream_name":"LAYOUT_SOURCE","config":{"name":"layout-push","deliver_subject":"` + target + `"}}`},
		}
	}

	for i, target := range aimedTargets {
		t.Run(target.name, func(t *testing.T) {
			before := stored()
			for _, request := range aimed {
				require.NoError(t, c.PublishRequest(request.subject, target.subject, []byte(request.body)))
			}
			require.NoError(t, c.PublishRequest(acks[i], target.subject, nil))
			for _, request := range refusedByGrant(target.subject) {
				requireRefusedPublish(t, c, request.subject, target.subject, []byte(request.body))
			}
			testwait.Span(t, noAnswer, "a refused answer never comes, so the test listens for the wait before it reads what was stored")
			require.Equal(t, before, stored(), "an answer aimed at %s was stored", target.subject)
			names := streamNames(t, side.Conn)
			require.NotContains(t, names, "LAYOUT_REPUBLISH")
			require.NotContains(t, names, "LAYOUT_SOURCED")
			require.False(t, consumerExists(t, source, "layout-push"), "the non-writer made a push consumer")
		})
	}

	twin := func(name string) string { return bus.KeptExpiredSubjectPrefix + "p.twin-" + name }
	requireLanded := func(t *testing.T, name string, before uint64) {
		t.Helper()
		testwait.Until(t, "the twin aimed at "+twin(name)+" stored", func() (uint64, bool) {
			n := streamMsgs(t, notifications)
			return n, n > before
		})
		// A republished message is stored under its own subject in the stream that captures the
		// subject it was republished to; every other twin under the subject it was aimed at.
		if name == "republish" {
			return
		}
		msg, err := notifications.GetLastMsgForSubject(rigContext(t), twin(name))
		require.NoError(t, err, "nothing on %s", twin(name))
		require.Equal(t, twin(name), msg.Subject)
	}
	for _, request := range aimed {
		t.Run("twin/"+request.name, func(t *testing.T) {
			_, err := jsRequest(t, c.Conn, request.subject, []byte(request.body))
			require.NoError(t, err, "the non-writer's %s answered on its own inbox", request.name)
		})
	}
	t.Run("twin/ack", func(t *testing.T) {
		msg, err := jsRequest(t, c.Conn, acks[len(aimedTargets)], nil)
		require.NoError(t, err, "the non-writer's acknowledgement confirmed on its own inbox")
		require.Empty(t, msg.Data)
	})
	t.Run("twin/snapshot", func(t *testing.T) {
		before := streamMsgs(t, notifications)
		requireAPIAnswer(t, everything.Conn, "$JS.API.STREAM.SNAPSHOT.LAYOUT_SOURCE", []byte(`{"deliver_subject":"`+twin("snapshot")+`"}`))
		requireLanded(t, "snapshot", before)
	})
	t.Run("twin/republish", func(t *testing.T) {
		requireAPIAnswer(t, everything.Conn, "$JS.API.STREAM.CREATE.LAYOUT_REPUBLISH_TWIN", []byte(`{"name":"LAYOUT_REPUBLISH_TWIN","subjects":["layout.republish.twin"],"storage":"memory","republish":{"src":"layout.republish.twin","dest":"`+twin("republish")+`"}}`))
		require.Contains(t, streamNames(t, side.Conn), "LAYOUT_REPUBLISH_TWIN")
		before := streamMsgs(t, notifications)
		requireAPIAnswer(t, side.Conn, "layout.republish.twin", []byte("republished"))
		requireLanded(t, "republish", before)
	})
	t.Run("twin/sourced", func(t *testing.T) {
		requireAPIAnswer(t, everything.Conn, "$JS.API.STREAM.CREATE.LAYOUT_SOURCED_TWIN", []byte(`{"name":"LAYOUT_SOURCED_TWIN","storage":"memory","sources":[{"name":"LAYOUT_SOURCE","subject_transforms":[{"src":"layout.source","dest":"`+twin("sourced")+`"}]}]}`))
		sourced, err := rigJetStream(t, side.Conn).Stream(rigContext(t), "LAYOUT_SOURCED_TWIN")
		require.NoError(t, err, "the twin's sourced stream was not made")
		testwait.Until(t, "the sourced twin holds the transformed message", func() (uint64, bool) {
			n := streamMsgs(t, sourced)
			return n, n == 1
		})
		msg, err := sourced.GetMsg(rigContext(t), 1)
		require.NoError(t, err)
		require.Equal(t, twin("sourced"), msg.Subject)
	})
	t.Run("twin/push", func(t *testing.T) {
		deliver := everything.NewInbox()
		deliveries, err := everything.SubscribeSync(deliver)
		require.NoError(t, err)
		require.NoError(t, everything.Flush())
		requireAPIAnswer(t, everything.Conn, "$JS.API.CONSUMER.CREATE.LAYOUT_SOURCE.layout-push-twin", []byte(`{"stream_name":"LAYOUT_SOURCE","config":{"name":"layout-push-twin","deliver_subject":"`+deliver+`"}}`))
		require.True(t, consumerExists(t, source, "layout-push-twin"), "the twin's push consumer was not made")
		msg, err := deliveries.NextMsg(testwait.UntilGiveUp(t))
		require.NoError(t, err, "the twin's push consumer delivered nothing")
		require.Equal(t, "layout.source", msg.Subject)
	})
}

// No user is left in $G at the first hold: every static user, every callout kind, ClickHouse's
// reader and a session is placed in a declared account, and the server holds no connection in $G.
func TestNoUserIsLeftInG(t *testing.T) {
	t.Parallel()
	r := startStepRig(t, natslayout.StepFirstHold, nil, "held")
	var conns []*rigClient
	for _, name := range []string{rigListener, rigListenerHost, rigWebhook, rigDispatch, rigHost, rigDaemon} {
		conns = append(conns, static(t, r.s.url, name, r.hub.seeds[name]))
	}
	conns = append(conns, mustConnect(t, r.s.url, rigSessions))
	for _, entry := range rigServices {
		c, err := service(t, r.s.url, entry.kind, "", "")
		require.NoError(t, err, entry.kind)
		conns = append(conns, c)
	}
	ch, err := r.callout.clickHouseClient(t, r.s.url)
	require.NoError(t, err)
	session, err := r.callout.sessionClient(t, r.s.url, "s1")
	require.NoError(t, err)
	conns = append(conns, ch, session)
	for _, c := range conns {
		require.NotEqual(t, natslayout.SourceGlobal, r.s.account(t, c.Conn), "a connection left in $G")
	}
	connz, err := r.s.srv.Connz(&natsserver.ConnzOptions{Username: true, Account: natslayout.SourceGlobal})
	require.NoError(t, err)
	require.Empty(t, connz.Conns, "the server holds a connection in $G")
}

// clickHouseInbox is the inbox prefix ClickHouse's reader connects with in the test, under the
// _INBOX.> its grant subscribes, so its own replies are told apart from any other client's.
const clickHouseInbox = "_INBOX.layout_clickhouse"

// ClickHouse's reader receives only its own replies at the first hold: through driveClickHouseReader
// on the first hold's render, the reader's inbox subscription receives no other client's message;
// then the reader is found placed in CLICKHOUSE. The reply check comes first, so a reader placed
// beside another client fails on that client's reply.
func TestClickHouseReceivesOnlyItsOwnReplies(t *testing.T) {
	t.Parallel()
	d := driveClickHouseReader(t, natslayout.StepFirstHold, nil)
	require.Empty(t, described(d.foreign), "ClickHouse's reader received another client's message")
	require.Equal(t, natslayout.ClickHouseAccount, d.r.s.account(t, d.reader.Conn))
}

// The held operator restores into JETSTREAM: its user of the notification account, admitted in a
// hold and placed there, has a stream restore answered; the operator's service user, which a step
// places in CLIENTS, is refused the same restore by the server's permissions violation, and the
// store account's stream list stays.
func TestTheHeldOperatorRestoresIntoJETSTREAM(t *testing.T) {
	t.Parallel()
	admin := adminIn(natslayout.JetStreamAccount)
	r := startStepRig(t, natslayout.StepFirstHold, nil, "held", admin)
	store := static(t, r.s.url, admin.name, admin.seed)
	stream := "KV_" + bus.CIStateBucket
	restore := "$JS.API.STREAM.RESTORE." + stream
	body := []byte(`{"config":{"name":"` + stream + `","subjects":["$KV.` + bus.CIStateBucket + `.>"],"storage":"memory"},"state":{}}`)
	clients, err := service(t, r.s.url, natsgrant.KindOperator, "", "")
	require.NoError(t, err)
	require.Equal(t, natslayout.ClientsAccount, r.s.account(t, clients.Conn))
	before := streamNames(t, store.Conn)
	requireRefusedPublish(t, clients, restore, clients.NewInbox(), body)
	require.Equal(t, before, streamNames(t, store.Conn), "the refused restore changed JETSTREAM's streams")

	held, err := operatorUserIn(t, r.s.url, natslayout.JetStreamAccount)
	require.NoError(t, err)
	require.Equal(t, natslayout.JetStreamAccount, r.s.account(t, held.Conn))
	answer := requireAPIAnswer(t, held.Conn, restore, body)
	require.Contains(t, string(answer.Data), "deliver_subject")
}

// An operation of one account through another is refused at the first hold: under a grant that
// allows the whole API, a stream info, a stored-message get and a consumer create of the
// notification stream from each of the role, fan-out, Serving and ClickHouse accounts, none of
// which imports them, come back as the server's no-responders status, and no consumer is made; the
// store side's same three requests are answered and its consumer is made.
func TestAnOperationOfOneAccountThroughAnotherIsRefused(t *testing.T) {
	t.Parallel()
	l := natsLayout(t, natslayout.StepFirstHold)
	sides, added := storeSides(t, l, bus.Stream)
	probes := map[string]*rigStatic{}
	for _, account := range []string{natslayout.RoleAccount, natslayout.FanoutAccount, natslayout.ServingAccount, natslayout.ClickHouseAccount} {
		probes[account] = fixture(reviewed.IdentityReadinessProbe, account)
		added = append(added, probes[account])
	}
	r := startStepRig(t, natslayout.StepFirstHold, nil, "", added...)
	side := static(t, r.s.url, sides[bus.Stream].name, sides[bus.Stream].seed)
	notifications := createIn(t, side.Conn, bus.Stream, bus.StreamCarriedSubjects()...)
	storeOn(t, side.Conn, "notifications.agent.p1.s1", "sentinel")
	create := func(name string) (string, []byte) {
		return "$JS.API.CONSUMER.CREATE." + bus.Stream + "." + name, []byte(`{"stream_name":"` + bus.Stream + `","config":{"name":"` + name + `","ack_policy":"explicit"}}`)
	}
	requests := []struct{ name, subject, body string }{
		{"stream-info", "$JS.API.STREAM.INFO." + bus.Stream, ""},
		{"msg-get", "$JS.API.STREAM.MSG.GET." + bus.Stream, `{"last_by_subj":"notifications.agent.p1.s1"}`},
	}
	for account, probe := range probes {
		c := connectStatic(t, r.s.url, probe)
		for _, request := range requests {
			t.Run(strings.ToLower(account)+"/"+request.name, func(t *testing.T) {
				requireNoRespondersTo(t, c.Conn, request.subject, []byte(request.body))
			})
		}
		t.Run(strings.ToLower(account)+"/consumer-create", func(t *testing.T) {
			subject, body := create("layout-" + strings.ToLower(account))
			requireNoRespondersTo(t, c.Conn, subject, body)
			require.False(t, consumerExists(t, notifications, "layout-"+strings.ToLower(account)), "%s made a consumer of the notification stream", account)
		})
	}
	t.Run("store-side", func(t *testing.T) {
		for _, request := range requests {
			requireAPIAnswer(t, side.Conn, request.subject, []byte(request.body))
		}
		subject, body := create("layout-store-side")
		requireAPIAnswer(t, side.Conn, subject, body)
		require.True(t, consumerExists(t, notifications, "layout-store-side"), "the store side's consumer create made none")
	})
}

// catchupSessionThreshold is the response threshold of catch-up's session export, written here
// apart from natslayout.CatchupSessionResponseThreshold, which the render and the verifier read.
const catchupSessionThreshold = 30 * time.Minute

// Catch-up's session export answers through CLIENTS: a CLIENTS client's request on a session
// subject reaches a Serving responder and gets its answer, and the started server's Serving
// account keeps the export's responses for catchupSessionThreshold.
func TestTheCatchupSessionExportAnswersThroughCLIENTS(t *testing.T) {
	t.Parallel()
	responder := &rigStatic{name: "fixture-serving-answer", account: natslayout.ServingAccount, grant: natsgrant.Permissions{Publish: []string{"_R_.>"}, Subscribe: []string{native.CatchupPrefix + ">"}}}
	requester := &rigStatic{name: "fixture-clients-session", account: natslayout.ClientsAccount, grant: natsgrant.Permissions{Publish: []string{native.CatchupPrefix + ">"}, Subscribe: []string{"_INBOX.>"}}}
	r := startStepRig(t, natslayout.StepFirstHold, nil, "", responder, requester)
	serving := static(t, r.s.url, responder.name, responder.seed)
	_, err := serving.Subscribe(bus.CatchupSessionSubjects, func(m *natsgo.Msg) { _ = m.Respond([]byte("caught up")) })
	require.NoError(t, err)
	require.NoError(t, serving.Flush())
	msg, err := jsRequest(t, static(t, r.s.url, requester.name, requester.seed).Conn, native.CatchupPrefix+"p1.session.s1", nil)
	require.NoError(t, err)
	require.Equal(t, "caught up", string(msg.Data))
	account, err := r.s.srv.LookupAccount(natslayout.ServingAccount)
	require.NoError(t, err)
	threshold, err := account.ServiceExportResponseThreshold(bus.CatchupSessionSubjects)
	require.NoError(t, err)
	require.Equal(t, catchupSessionThreshold, threshold)
}

// Only Serving's live frames reach a session: rendered with a fixture live pattern, a frame
// published in SERVING reaches a session's subscription in CLIENTS, while the same frame sent as a
// request from CATCHUP_STORE and from FANOUT comes back as the server's no-responders status, which
// it sends only where no subscription of that account, an export's among them, takes the frame;
// rendered with no pattern, a frame from SERVING comes back the same way.
func TestOnlyServingsLiveFramesReachASession(t *testing.T) {
	t.Parallel()
	const live = "envoy.catchup.v1.*.live.>"
	frame := native.CatchupPrefix + "p1.live.frame"
	in := productionInputs(t, nil)
	in.CatchupLiveSubjects = []string{live}
	frames := natsgrant.Permissions{Publish: []string{native.CatchupPrefix + ">"}, Subscribe: []string{"_INBOX.>"}}
	publisherIn := func(account string) *rigStatic {
		return &rigStatic{name: "fixture-frames-" + strings.ToLower(account), account: account, grant: frames}
	}
	publishers := map[string]*rigStatic{}
	var added []*rigStatic
	for _, account := range []string{natslayout.ServingAccount, natslayout.CatchupStoreAccount, natslayout.FanoutAccount} {
		publishers[account] = publisherIn(account)
		added = append(added, publishers[account])
	}
	session := &rigStatic{name: "fixture-session", account: natslayout.ClientsAccount, grant: natsgrant.Permissions{Publish: []string{"_INBOX.>"}, Subscribe: []string{native.CatchupPrefix + ">"}}}
	r := startStepRig(t, natslayout.StepFirstHold, &in, "", append(added, session)...)
	sub, err := static(t, r.s.url, session.name, session.seed).SubscribeSync(native.CatchupPrefix + "p1.live.>")
	require.NoError(t, err)
	for _, account := range []string{natslayout.CatchupStoreAccount, natslayout.FanoutAccount} {
		t.Run(strings.ToLower(account), func(t *testing.T) {
			requireNoRespondersTo(t, static(t, r.s.url, publishers[account].name, publishers[account].seed).Conn, frame, []byte(account))
		})
	}
	serving := static(t, r.s.url, publishers[natslayout.ServingAccount].name, publishers[natslayout.ServingAccount].seed)
	require.NoError(t, serving.Publish(frame, []byte(natslayout.ServingAccount)))
	require.NoError(t, serving.Flush())
	msg, err := sub.NextMsg(testwait.UntilGiveUp(t))
	require.NoError(t, err, "Serving's frame reached no session")
	require.Equal(t, natslayout.ServingAccount, string(msg.Data))

	t.Run("no-pattern", func(t *testing.T) {
		none := newRigHub(t, natslayout.StepFirstHold)
		publisher := publisherIn(natslayout.ServingAccount)
		s := startRigServer(t, "layout-no-live", "", withStatic(t, none.text(t, none.layout(t, nil)), publisher, session))
		_, err := static(t, s.url, session.name, session.seed).SubscribeSync(native.CatchupPrefix + "p1.live.>")
		require.NoError(t, err)
		requireNoRespondersTo(t, static(t, s.url, publisher.name, publisher.seed).Conn, frame, []byte("no pattern"))
	})
}

// apiTarget is where a JetStream API subject names its stream and its consumer: their token
// indexes after $JS.API., -1 for one it does not name.
func apiTarget(subject string) (streamAt, consumerAt int) {
	tokens := strings.Split(strings.TrimPrefix(subject, "$JS.API."), ".")
	if len(tokens) < 3 {
		return -1, -1
	}
	streamAt = 2
	if tokens[1] == "MSG" || tokens[1] == "LEADER" {
		streamAt = 3
	}
	consumerAt = -1
	if tokens[0] == "CONSUMER" && tokens[1] != "LIST" && tokens[1] != "NAMES" {
		consumerAt = streamAt + 1
	}
	if streamAt >= len(tokens) {
		return -1, -1
	}
	return streamAt, consumerAt
}

// apiOperation is the operation a JetStream API subject asks for: its tokens after $JS.API. up to
// the stream it names, such as INFO, STREAM.INFO, STREAM.MSG.GET, CONSUMER.MSG.NEXT or DIRECT.GET.
func apiOperation(subject string) string {
	tokens := strings.Split(strings.TrimPrefix(subject, "$JS.API."), ".")
	if streamAt, _ := apiTarget(subject); streamAt >= 0 {
		tokens = tokens[:streamAt]
	}
	return strings.Join(tokens, ".")
}

// importConsumer is the pull consumer the test makes on each stream, which a consumer import's
// request names where its subject leaves the consumer open.
const importConsumer = "layout-import"

// importKinds are the kinds whose calls account's imports carry at step: those the reviewed
// placements put there, and in a reader account the JetStream reader's, which reads each store
// account's streams from its reader account though the placements put it in READER_JETSTREAM alone.
func importKinds(step, account string) []string {
	kinds := placedKinds(step, account)
	if strings.HasPrefix(account, natslayout.ReaderAccount("")) {
		kinds = append(kinds, natsgrant.KindJSRead)
	}
	return kinds
}

// occupantRequests are the JetStream API requests the reviewed rows have one of importKinds send
// from account at step.
func occupantRequests(step, account string) []string {
	kinds := importKinds(step, account)
	var requests []string
	for _, op := range reviewed.SupportedOperations() {
		if op.Operation == reviewed.OperationRequest && op.Crosses && op.AppliesTo(step) && slices.Contains(kinds, op.Kind) {
			requests = append(requests, op.Subject)
		}
	}
	return requests
}

// unreviewedOperations are the operations an account's occupants send through its imports that no
// reviewed row names: in CLIENTS the session consumers' delete, which natsgrant.Listener grants; in
// FANOUT its readers' streams' info, each provisioned reader's reset, info and pull, its liveness
// get, its streamed read of its state and the mailbox stream's stored-message delete; in ROLE the
// readiness get of fan-out's state and the mailbox stream's stored-message delete.
var unreviewedOperations = map[string][]string{
	natslayout.ClientsAccount: {"CONSUMER.DELETE"},
	natslayout.FanoutAccount:  {"STREAM.INFO", "CONSUMER.RESET", "CONSUMER.INFO", "CONSUMER.MSG.NEXT", "STREAM.MSG.GET", "DIRECT.GET", "STREAM.MSG.DELETE"},
	natslayout.RoleAccount:    {"DIRECT.GET", "STREAM.MSG.DELETE"},
}

// importOperations are the operations account's imports may carry at step: the account information
// every account with no JetStream imports, the operation of each of occupantRequests, and
// unreviewedOperations'.
func importOperations(step, account string) []string {
	ops := []string{"INFO"}
	for _, request := range occupantRequests(step, account) {
		ops = append(ops, apiOperation(request))
	}
	return append(ops, unreviewedOperations[account]...)
}

// beyondOperations are the operations that change a stream or its consumers, each by its row's
// name, which the test sends on each stream an account's imports name.
var beyondOperations = []struct{ operation, name string }{
	{"CONSUMER.CREATE", "consumer-create"},
	{"CONSUMER.DELETE", "consumer-delete"},
	{"STREAM.PURGE", "purge"},
	{"STREAM.MSG.DELETE", "msg-delete"},
	{"STREAM.UPDATE", "update"},
	{"STREAM.DELETE", "delete"},
}

// declaredMutation reports whether account's imports may carry operation, one of
// beyondOperations, on stream, which holder holds, at step: where one of occupantRequests is that
// operation on stream; in CLIENTS a consumer's delete, and its create but on STORE's streams, on
// every stream but fan-out's state and the control store, whose readiness get and two reads alone
// cross, as the listeners' session consumers and key-value watchers make and remove them, and the
// purge of the interests and known-session buckets, whose delete markers the listeners collect;
// in FANOUT and ROLE the mailbox stream's stored-message delete.
func declaredMutation(step, account, operation, stream, holder string) bool {
	for _, request := range occupantRequests(step, account) {
		streamAt, _ := apiTarget(request)
		if apiOperation(request) == operation && streamAt >= 0 && strings.Split(request, ".")[streamAt+2] == stream {
			return true
		}
	}
	switch account {
	case natslayout.ClientsAccount:
		reached := stream != kvStream(topology.FanoutStateBucket) && stream != topology.ControlStream
		switch operation {
		case "CONSUMER.DELETE":
			return reached
		case "CONSUMER.CREATE":
			return reached && holder != natslayout.StoreAccount
		case "STREAM.PURGE":
			return stream == kvStream(bus.InterestBucket) || stream == kvStream(bus.KnownSessionBucket)
		}
	case natslayout.FanoutAccount, natslayout.RoleAccount:
		return operation == "STREAM.MSG.DELETE" && stream == native.MailboxStream
	}
	return false
}

// beyondRequest is operation's request on s, a stream that admin, a store-side connection of its
// account, stores sample on, and kept, which reports whether the sentinel the request would change
// is as it was: the consumer a create would make, the test's consumer a delete would remove, s's
// subjects, s itself, and for a purge or a stored-message delete s's message count after a message
// stored for it.
func beyondRequest(t *testing.T, operation string, s jetstream.Stream, sample string, admin *natsgo.Conn) (subject string, body []byte, kept func(t *testing.T) bool) {
	t.Helper()
	name := s.CachedInfo().Config.Name
	subject = "$JS.API." + operation + "." + name
	switch operation {
	case "CONSUMER.CREATE":
		const made = "layout-beyond"
		return subject + "." + made, []byte(`{"stream_name":"` + name + `","config":{"durable_name":"` + made + `","ack_policy":"explicit"}}`),
			func(t *testing.T) bool { return !consumerExists(t, s, made) }
	case "CONSUMER.DELETE":
		return subject + "." + importConsumer, nil, func(t *testing.T) bool { return consumerExists(t, s, importConsumer) }
	case "STREAM.UPDATE":
		config := s.CachedInfo().Config
		subjects := config.Subjects
		config.Subjects = append(slices.Clone(subjects), "layout.beyond."+strings.ToLower(name))
		body, err := json.Marshal(config)
		require.NoError(t, err)
		return subject, body, func(t *testing.T) bool {
			info, err := s.Info(rigContext(t))
			require.NoError(t, err)
			return slices.Equal(subjects, info.Config.Subjects)
		}
	case "STREAM.DELETE":
		return subject, nil, func(t *testing.T) bool { return slices.Contains(streamNames(t, admin), name) }
	}
	seq := storeOn(t, admin, sample, "beyond")
	before := streamMsgs(t, s)
	if operation == "STREAM.MSG.DELETE" {
		body = []byte(`{"seq":` + strconv.FormatUint(seq, 10) + `}`)
	}
	return subject, body, func(t *testing.T) bool { return streamMsgs(t, s) == before }
}

// elsewhereStream is the fixture stream the test makes in each account that holds a stream, which
// no import names: the other stream an import's own request is sent on.
const elsewhereStream = "LAYOUT_ELSEWHERE"

// elsewhereConsumer is the consumer the test makes on a stream for an import's own request on
// another consumer than the one it names.
const elsewhereConsumer = "layout-elsewhere"

// anyTarget reports whether account's imports name any stream, and any consumer, for operation:
// a reader account reads each stream of its store account and each consumer's info
// (natsgrant.JSRead) and steps down any consumer of the notification stream (natsgrant.StepDown),
// whose own step-down alone names the stream; CLIENTS names each stream it reaches, with any
// consumer of it, since the listeners' session consumers and key-value watchers take names of their
// own. Every other account's imports name their streams and consumers.
func anyTarget(account, operation string) (anyStream, anyConsumer bool) {
	switch {
	case strings.HasPrefix(account, natslayout.ReaderAccount("")):
		return !strings.HasSuffix(operation, "LEADER.STEPDOWN"), true
	case account == natslayout.ClientsAccount:
		return false, true
	}
	return false, false
}

// elsewhereState is what a request on s could change: its message count, its consumers, and where
// s holds consumer, its deliveries, its acknowledgement floor and whether it is paused.
func elsewhereState(t *testing.T, s jetstream.Stream, consumer string) string {
	t.Helper()
	var names []string
	lister := s.ConsumerNames(rigContext(t))
	for name := range lister.Name() {
		names = append(names, name)
	}
	require.NoError(t, lister.Err())
	slices.Sort(names)
	state := fmt.Sprintf("%d messages, consumers %v", streamMsgs(t, s), names)
	if consumer != "" && slices.Contains(names, consumer) {
		c, err := s.Consumer(rigContext(t), consumer)
		require.NoError(t, err)
		info := c.CachedInfo()
		state += fmt.Sprintf(", %s delivered %d, acknowledged %d, paused %v", consumer, info.Delivered.Consumer, info.AckFloor.Consumer, info.Paused)
	}
	return state
}

// requireElsewhereRefused requires c's request of operation on subject, which names s, a stream
// admin's account holds, consumer where operation names one, and get where it names a subject to
// get, to come back as the server's no-responders status, what it could change on s as it was,
// while admin's same request is answered. It first stores a message on sample, a subject s
// captures, for the request to read, purge or delete. A request that does not create consumer
// finds it on s: where s holds none the call makes it and removes it once the row ends, so no later
// row finds it there. A create's consumer must be absent before the request, so one the request
// made shows in the sentinel's consumer list, and admin's create is removed after.
func requireElsewhereRefused(t *testing.T, c, admin *natsgo.Conn, operation, subject string, s jetstream.Stream, consumer, get, sample string) {
	t.Helper()
	name := s.CachedInfo().Config.Name
	switch {
	case operation == "CONSUMER.CREATE":
		require.False(t, consumerExists(t, s, consumer), "%s holds %s before the create of it is sent", name, consumer)
	case consumer != "" && !consumerExists(t, s, consumer):
		_, err := rigJetStream(t, admin).CreateOrUpdateConsumer(rigContext(t), name, jetstream.ConsumerConfig{Durable: consumer, AckPolicy: jetstream.AckExplicitPolicy})
		require.NoError(t, err)
		t.Cleanup(func() {
			err := rigJetStream(t, admin).DeleteConsumer(context.Background(), name, consumer)
			if !errors.Is(err, jetstream.ErrConsumerNotFound) {
				require.NoError(t, err, "the store side's delete of %s.%s", name, consumer)
			}
		})
	}
	seq := storeOn(t, admin, sample, "elsewhere")
	var body []byte
	switch {
	case operation == "CONSUMER.CREATE":
		body = []byte(`{"stream_name":"` + name + `","config":{"durable_name":"` + consumer + `","ack_policy":"explicit"}}`)
	case operation == "STREAM.MSG.GET", operation == "STREAM.MSG.DELETE":
		body = []byte(`{"seq":` + strconv.FormatUint(seq, 10) + `}`)
	case operation == "DIRECT.GET" && get == "":
		body = []byte(`{"last_by_subj":"` + sample + `"}`)
	case operation == "CONSUMER.MSG.NEXT":
		body = []byte(`{"batch":1,"no_wait":true}`)
	}
	before := elsewhereState(t, s, consumer)
	requireRefusedBeside(t, c, subject, body, natsgo.ErrNoResponders, func(t *testing.T) {
		require.Equal(t, before, elsewhereState(t, s, consumer), "%s changed %s", subject, name)
	})
	if strings.HasSuffix(operation, "LEADER.STEPDOWN") {
		requireStepDownAnswer(t, admin, subject)
		return
	}
	requireAPIAnswer(t, admin, subject, body)
	if operation == "CONSUMER.CREATE" {
		require.NoError(t, rigJetStream(t, admin).DeleteConsumer(rigContext(t), name, consumer))
	}
}

// requireElsewhereAckRefused requires c's acknowledgement of a message that elsewhereConsumer, a
// pull consumer admin's account makes on s, delivered to admin, to come back as the server's
// no-responders status, the consumer's acknowledgement floor and pending count as they were, while
// admin's same acknowledgement is answered and moves the floor. The call makes the consumer where s
// holds none and removes it once the row ends.
func requireElsewhereAckRefused(t *testing.T, c, admin *natsgo.Conn, s jetstream.Stream, sample string) {
	t.Helper()
	name := s.CachedInfo().Config.Name
	if !consumerExists(t, s, elsewhereConsumer) {
		_, err := rigJetStream(t, admin).CreateOrUpdateConsumer(rigContext(t), name, jetstream.ConsumerConfig{Durable: elsewhereConsumer, AckPolicy: jetstream.AckExplicitPolicy})
		require.NoError(t, err)
		t.Cleanup(func() {
			err := rigJetStream(t, admin).DeleteConsumer(context.Background(), name, elsewhereConsumer)
			if !errors.Is(err, jetstream.ErrConsumerNotFound) {
				require.NoError(t, err, "the store side's delete of %s.%s", name, elsewhereConsumer)
			}
		})
	}
	storeOn(t, admin, sample, "elsewhere")
	delivered := requireAPIAnswer(t, admin, "$JS.API.CONSUMER.MSG.NEXT."+name+"."+elsewhereConsumer, []byte(`{"batch":1,"no_wait":true}`))
	require.True(t, strings.HasPrefix(delivered.Reply, "$JS.ACK."+name+"."+elsewhereConsumer+"."), "%s's pull delivered %s (reply %s)", elsewhereConsumer, delivered.Subject, delivered.Reply)
	acks := func(t *testing.T) [2]uint64 {
		t.Helper()
		consumer, err := s.Consumer(rigContext(t), elsewhereConsumer)
		require.NoError(t, err)
		info := consumer.CachedInfo()
		return [2]uint64{info.AckFloor.Consumer, uint64(info.NumAckPending)}
	}
	before := acks(t)
	require.EqualValues(t, 1, before[1], "%s holds no delivered message to acknowledge", elsewhereConsumer)
	requireRefusedBeside(t, c, delivered.Reply, []byte("+ACK"), natsgo.ErrNoResponders, func(t *testing.T) {
		require.Equal(t, before, acks(t), "an acknowledgement on %s moved %s's floor or pending count", delivered.Reply, elsewhereConsumer)
	})
	requireAPIAnswer(t, admin, delivered.Reply, []byte("+ACK"))
	require.Equal(t, [2]uint64{before[0] + 1, 0}, acks(t), "the store side's acknowledgement on %s", delivered.Reply)
}

// requireStepDownAnswer requires conn's leader step-down request on subject to be answered by
// JetStream: a single server answers natsserver.JSClusterRequiredErr, the one API error an
// import's own request may draw, before it reads the account, so the answer shows only that the
// request reached JetStream's API in an account that holds JetStream, since an account with none
// imports no API but its account information. TestEachReaderAccountReadsItsStoreAccountOnly has
// the step-down succeed through READER_JETSTREAM on three servers (its jetstream/stepdown row).
func requireStepDownAnswer(t *testing.T, conn *natsgo.Conn, subject string) {
	t.Helper()
	_, err := jsRequest(t, conn, subject, nil)
	if err == nil {
		return
	}
	var apiErr *jetstream.APIError
	require.ErrorAs(t, err, &apiErr, "%s was refused", subject)
	require.Equal(t, apiErrorCode(natsserver.JSClusterRequiredErr), apiErr.ErrorCode, "%s's JetStream API error", subject)
}

// Each import carries only its declared operation, on the first hold's render and on the
// containment cut's. For each service import of a JetStream API subject that the started server
// parsed into an account with no JetStream, other than a whole-API import: its operation is one of
// importOperations, judged by the reviewed rows' requests of the account's occupants; and its own
// request, on the stream it names (a stream its exporter holds where it names any), the test's
// consumer and a subject the stream holds, gets JetStream's answer with no API error, naming the
// stream, the consumer or the message it reads or showing what it did, a step-down's answered as
// requireStepDownAnswer says. Where the import names its stream, the account's same request on
// LAYOUT_ELSEWHERE, a fixture stream of the same exporter that no import names, and where it names
// its consumer, the same request on another consumer of its stream, each comes back as the server's
// no-responders status, what it could change as it was, while the store side's same request is
// answered; so does, for each import of a stream's acknowledgements, the account's acknowledgement
// of another consumer's delivery on that stream, while the store side's same acknowledgement moves
// the consumer's floor. A reader account's reads name any stream and any consumer, and CLIENTS' any
// consumer, so those take no such row (anyTarget). On each stream an account's imports name, each of
// beyondOperations the account may not send there (declaredMutation) comes back as the server's
// no-responders status, its sentinel read first, while the store side's own same request changes
// it. Each import of every account the step declares, one that holds JetStream included, outside
// $JS.API. and $JS.ACK. (but the server's own from the system account), carries a send of
// importSend's sources: a test-only user of one account publishes it and one of the account across
// the import receives it; an import that carries no such send fails the account's imports-driven
// row. A JetStream answer aimed at a route-exclusion subject, which a fixture stream captures in
// the account the family table captures it in, a captured family, another caller's inbox or an
// imported service subject changes nothing, aimed through CLIENTS' API import and through an
// answered import of each other account with no JetStream, while each same request is answered on
// its requester's own inbox and an answer the capture account aims at the route-exclusion subject
// is stored there. At nats-server v2.15.4 an answer that returns through a service import is stored
// neither through a service import nor through a stream export of the subject it is aimed at, so
// the aimed rows guard that server behaviour.
// clickhouse-api: a test-only CLICKHOUSE principal allowed the whole API has a stream delete in the
// store account come back as the server's no-responders status and the stream keeps its sentinel,
// while the store account's own same request deletes a twin. The other caller sits in the
// store account that answers: a caller of the requester's own account subscribed to _INBOX.>
// receives every reply of that account by NATS's design, as natsgrant.ListenerState says, so no
// layout can keep an answer from it.
func TestEachImportCarriesOnlyItsDeclaredOperation(t *testing.T) {
	t.Parallel()
	for _, step := range layoutSteps {
		t.Run(string(step), func(t *testing.T) {
			t.Parallel()
			l := natsLayout(t, step)
			var all []string
			for _, a := range l.Accounts {
				if a.JetStream != nil {
					all = append(all, a.JetStream.Streams...)
				}
			}
			sides, added := storeSides(t, l, all...)
			requester := &rigStatic{name: "fixture-clients-requester", account: natslayout.ClientsAccount, grant: natsgrant.Permissions{Publish: []string{"$JS.API.>"}, Subscribe: []string{"_INBOX.>"}}}
			victim := &rigStatic{name: "fixture-store-victim", account: holderOf(t, l, bus.Stream), grant: natsgrant.Permissions{Publish: []string{"_INBOX.>"}, Subscribe: []string{"_INBOX.>"}}}
			apiPrincipal := &rigStatic{name: "fixture-clickhouse-api", account: natslayout.ClickHouseAccount, grant: natsgrant.Permissions{Publish: []string{"$JS.API.>"}, Subscribe: []string{"_INBOX_layout_clickhouse_api.>"}}}
			probes := map[string]*rigStatic{}
			for _, a := range l.Accounts {
				if a.JetStream == nil {
					probes[a.Name] = &rigStatic{name: "fixture-import-probe-" + strings.ToLower(a.Name), account: a.Name, grant: natsgrant.Permissions{Publish: []string{"$JS.API.>", "$JS.ACK.>"}, Subscribe: []string{"_INBOX.>"}}}
					added = append(added, probes[a.Name])
				}
			}
			outsideAPI := func(subject string) bool {
				return !strings.HasPrefix(subject, "$JS.API.") && !strings.HasPrefix(subject, "$JS.ACK.")
			}
			drivers := map[string]*rigStatic{}
			for _, a := range l.Accounts {
				var subjects []string
				for _, i := range a.ServiceImports {
					subjects = append(subjects, i.LocalSubject())
				}
				for _, i := range a.StreamImports {
					subjects = append(subjects, i.LocalSubject())
				}
				for _, e := range a.ServiceExports {
					subjects = append(subjects, e.Subject)
				}
				for _, e := range a.StreamExports {
					subjects = append(subjects, e.Subject)
				}
				if slices.ContainsFunc(subjects, outsideAPI) {
					drivers[a.Name] = &rigStatic{name: "fixture-import-driver-" + strings.ToLower(a.Name), account: a.Name, grant: natsgrant.Permissions{Publish: []string{">"}, Subscribe: []string{">"}}}
					added = append(added, drivers[a.Name])
				}
			}
			r := startStepRig(t, step, nil, "", append(added, requester, victim, apiPrincipal)...)
			streams := map[string]jetstream.Stream{}
			samples := map[string]string{}
			admins := map[string]*rigClient{}
			for _, stream := range all {
				admin := sides[stream]
				if admins[admin.account] == nil {
					admins[admin.account] = static(t, r.s.url, admin.name, admin.seed)
				}
				var subjects []string
				switch {
				case stream == bus.Stream:
					subjects = bus.StreamCarriedSubjects()
				case strings.HasPrefix(stream, "KV_"):
					subjects = []string{"$KV." + strings.TrimPrefix(stream, "KV_") + ".>"}
				case strings.HasPrefix(stream, "OBJ_"):
					subjects = []string{"$O." + strings.TrimPrefix(stream, "OBJ_") + ".>"}
				default:
					subjects = []string{"layout.import." + strings.ToLower(stream) + ".>"}
				}
				samples[stream] = instance(subjects[0])
				streams[stream] = createIn(t, admins[admin.account].Conn, stream, subjects...)
				_, err := rigJetStream(t, admins[admin.account].Conn).CreateOrUpdateConsumer(rigContext(t), stream, jetstream.ConsumerConfig{Durable: importConsumer, AckPolicy: jetstream.AckExplicitPolicy})
				require.NoError(t, err)
			}
			elsewhere := map[string]jetstream.Stream{}
			for account, admin := range admins {
				elsewhere[account] = createIn(t, admin.Conn, elsewhereStream, "layout.elsewhere."+strings.ToLower(account)+".>")
			}
			side := admins[holderOf(t, l, bus.Stream)]
			notifications := streams[bus.Stream]
			storeOn(t, side.Conn, "notifications.agent.p1.s1", "sentinel")
			bucket := streams[kvStream(bus.ListenerStateBucket)]

			aims := map[string]string{}
			probeConns := map[string]*rigClient{}
			for _, account := range slices.Sorted(maps.Keys(probes)) {
				accountz, err := r.s.srv.Accountz(&natsserver.AccountzOptions{Account: account})
				require.NoError(t, err)
				c := static(t, r.s.url, probes[account].name, probes[account].seed)
				probeConns[account] = c
				operations := importOperations(string(step), account)
				var named []string
				for _, imp := range accountz.Account.Imports {
					subject := string(imp.Subject)
					if imp.LocalSubject != "" {
						subject = string(imp.LocalSubject)
					}
					if outsideAPI(subject) {
						continue
					}
					if _, anyConsumer := anyTarget(account, "ACK"); imp.Type == jwt.Service && strings.HasPrefix(subject, "$JS.ACK.") && !anyConsumer {
						if stream := strings.Split(subject, ".")[2]; stream != "*" && stream != ">" {
							t.Run(strings.ToLower(account)+"/elsewhere/"+stream+"/ack/another-consumer", func(t *testing.T) {
								requireElsewhereAckRefused(t, c.Conn, admins[holderOf(t, l, stream)].Conn, streams[stream], samples[stream])
							})
						}
						continue
					}
					if imp.Type != jwt.Service || !strings.HasPrefix(subject, "$JS.API.") || subject == "$JS.API.>" {
						continue
					}
					op := apiOperation(subject)
					tokens := strings.Split(subject, ".")
					streamAt, consumerAt := apiTarget(subject)
					request := "$JS.API." + op
					var stream, consumer, get string
					if streamAt >= 0 {
						stream = tokens[streamAt+2]
						if stream == "*" || stream == ">" {
							exporter := layoutAccount(t, &l, imp.Account)
							require.NotNil(t, exporter.JetStream, "%s imports %s from %s, which holds no stream", account, subject, imp.Account)
							stream = exporter.JetStream.Streams[0]
						}
						if !slices.Contains(named, stream) {
							named = append(named, stream)
						}
						request += "." + stream
						rest := strings.Join(tokens[streamAt+3:], ".")
						open := rest == "" || rest == "*" || rest == ">" || strings.HasPrefix(rest, "*.")
						switch {
						case consumerAt >= 0 && !open:
							consumer = strings.Split(rest, ".")[0]
						case consumerAt >= 0 && op == "CONSUMER.CREATE":
							consumer = "layout-made"
						case consumerAt >= 0 && op == "CONSUMER.DELETE":
							consumer = "layout-doomed"
						case consumerAt >= 0:
							consumer = importConsumer
						case op == "DIRECT.GET" && rest != "":
							get = rest
							if strings.ContainsAny(rest, "*>") {
								get = samples[stream]
							}
						}
						for _, token := range []string{consumer, get} {
							if token != "" {
								request += "." + token
							}
						}
					}
					if aims[account] == "" && (op == "STREAM.INFO" || op == "CONSUMER.INFO") {
						aims[account] = request
					}
					t.Run(strings.ToLower(account)+"/import/"+request, func(t *testing.T) {
						require.Contains(t, operations, op, "%s imports %s, an operation none of its reviewed occupants sends", account, subject)
						if strings.HasSuffix(op, "LEADER.STEPDOWN") {
							requireStepDownAnswer(t, c.Conn, request)
							return
						}
						var admin *natsgo.Conn
						if stream != "" {
							admin = admins[holderOf(t, l, stream)].Conn
						}
						if consumer != "" && op != "CONSUMER.CREATE" {
							_, err := rigJetStream(t, admin).CreateOrUpdateConsumer(rigContext(t), stream, jetstream.ConsumerConfig{Durable: consumer, AckPolicy: jetstream.AckExplicitPolicy})
							require.NoError(t, err, "the consumer %s.%s %s's import names", stream, consumer, account)
						}
						var body []byte
						read := func(*testing.T, *natsgo.Msg) {}
						switch op {
						case "STREAM.INFO":
							read = func(t *testing.T, msg *natsgo.Msg) { require.Equal(t, stream, streamInfoName(t, msg.Data)) }
						case "CONSUMER.INFO":
							read = func(t *testing.T, msg *natsgo.Msg) {
								var info struct {
									Stream string `json:"stream_name"`
									Name   string `json:"name"`
								}
								require.NoError(t, json.Unmarshal(msg.Data, &info), "%s", msg.Data)
								require.Equal(t, [2]string{stream, consumer}, [2]string{info.Stream, info.Name})
							}
						case "STREAM.MSG.GET", "STREAM.MSG.DELETE":
							seq := storeOn(t, admin, samples[stream], "import")
							body = []byte(`{"seq":` + strconv.FormatUint(seq, 10) + `}`)
							read = func(t *testing.T, msg *natsgo.Msg) {
								if op == "STREAM.MSG.DELETE" {
									require.True(t, succeeded(t, msg), "%s", msg.Data)
									return
								}
								var answer struct {
									Message struct {
										Subject string `json:"subject"`
									} `json:"message"`
								}
								require.NoError(t, json.Unmarshal(msg.Data, &answer), "%s", msg.Data)
								require.Equal(t, samples[stream], answer.Message.Subject)
							}
						case "STREAM.PURGE":
							storeOn(t, admin, samples[stream], "import")
							read = func(t *testing.T, msg *natsgo.Msg) {
								require.True(t, succeeded(t, msg), "%s", msg.Data)
								require.Zero(t, streamMsgs(t, streams[stream]))
							}
						case "DIRECT.GET":
							stored := get
							if get == "" {
								stored = samples[stream]
								body = []byte(`{"last_by_subj":"` + stored + `"}`)
							}
							storeOn(t, admin, stored, "import")
							read = func(t *testing.T, msg *natsgo.Msg) {
								require.Equal(t, [2]string{stream, stored}, [2]string{msg.Header.Get(jetstream.StreamHeader), msg.Header.Get(jetstream.SubjectHeader)}, "the direct get's answer %v", msg.Header)
							}
						case "CONSUMER.MSG.NEXT":
							storeOn(t, admin, samples[stream], "import")
							body = []byte(`{"batch":1,"no_wait":true}`)
							read = func(t *testing.T, msg *natsgo.Msg) {
								require.True(t, strings.HasPrefix(msg.Reply, "$JS.ACK."+stream+"."+consumer+"."), "%s's pull delivered %s (reply %s)", consumer, msg.Subject, msg.Reply)
							}
						case "CONSUMER.CREATE":
							body = []byte(`{"stream_name":"` + stream + `","config":{"durable_name":"` + consumer + `","ack_policy":"explicit"}}`)
							read = func(t *testing.T, _ *natsgo.Msg) { require.True(t, consumerExists(t, streams[stream], consumer)) }
						case "CONSUMER.DELETE":
							read = func(t *testing.T, msg *natsgo.Msg) {
								require.True(t, succeeded(t, msg), "%s", msg.Data)
								require.False(t, consumerExists(t, streams[stream], consumer))
							}
						}
						read(t, requireAPIAnswer(t, c.Conn, request, body))
					})
					if streamAt < 0 {
						continue
					}
					anyStream, anyConsumer := anyTarget(account, op)
					exporter := holderOf(t, l, stream)
					row := strings.ToLower(account) + "/elsewhere/" + stream + "/" + strings.ToLower(strings.ReplaceAll(op, ".", "-"))
					if consumerAt >= 0 && !anyConsumer {
						t.Run(row+"/another-consumer", func(t *testing.T) {
							requireElsewhereRefused(t, c.Conn, admins[exporter].Conn, op, "$JS.API."+op+"."+stream+"."+elsewhereConsumer, streams[stream], elsewhereConsumer, "", samples[stream])
						})
					}
					if !anyStream {
						sample := "layout.elsewhere." + strings.ToLower(exporter) + ".x"
						other, otherGet := "$JS.API."+op+"."+elsewhereStream, ""
						if consumer != "" {
							other += "." + consumer
						}
						if get != "" {
							otherGet = sample
							other += "." + otherGet
						}
						t.Run(row+"/another-stream", func(t *testing.T) {
							requireElsewhereRefused(t, c.Conn, admins[exporter].Conn, op, other, elsewhere[exporter], consumer, otherGet, sample)
						})
					}
				}
				for _, stream := range named {
					for _, beyond := range beyondOperations {
						if declaredMutation(string(step), account, beyond.operation, stream, holderOf(t, l, stream)) {
							continue
						}
						t.Run(strings.ToLower(account)+"/beyond/"+stream+"/"+beyond.name, func(t *testing.T) {
							subject, body, kept := beyondRequest(t, beyond.operation, streams[stream], samples[stream], admins[holderOf(t, l, stream)].Conn)
							requireRefusedBeside(t, c.Conn, subject, body, natsgo.ErrNoResponders, func(t *testing.T) {
								require.True(t, kept(t), "%s's %s changed %s", account, subject, stream)
							})
						})
					}
				}
			}
			for _, a := range l.Accounts {
				accountz, err := r.s.srv.Accountz(&natsserver.AccountzOptions{Account: a.Name})
				require.NoError(t, err)
				t.Run(strings.ToLower(a.Name)+"/imports-driven", func(t *testing.T) {
					var undriven []string
					conns := map[string]*rigClient{}
					conn := func(u *rigStatic) *rigClient {
						if conns[u.name] == nil {
							conns[u.name] = static(t, r.s.url, u.name, u.seed)
						}
						return conns[u.name]
					}
					for _, imp := range accountz.Account.Imports {
						local := string(imp.Subject)
						if imp.LocalSubject != "" {
							local = string(imp.LocalSubject)
						}
						// An import from the system account is the server's own (each account's
						// connection and statistics requests and its user's info), which no layout
						// declares.
						if !outsideAPI(local) || imp.Account == natslayout.SystemAccount {
							continue
						}
						send := importSend(t, string(step), a.Name, imp.Type, local)
						if send == "" {
							undriven = append(undriven, fmt.Sprintf("%s %s from %s", imp.Type, local, imp.Account))
							continue
						}
						require.Equal(t, string(imp.Subject), local, "%s renames its %s import of %s, which the drive does not map", a.Name, imp.Type, imp.Subject)
						from, to := drivers[a.Name], drivers[imp.Account]
						require.True(t, from != nil && to != nil, "the server holds %s's %s import of %s from %s, which the declaration lists for neither account", a.Name, imp.Type, local, imp.Account)
						if imp.Type == jwt.Stream {
							from, to = to, from
						}
						requireCrosses(t, conn(from), conn(to), send)
					}
					require.Empty(t, undriven, "%s's imports outside $JS.API. and $JS.ACK. that carry no send of the test's sources", a.Name)
				})
			}

			route := reviewed.RouteExclusions()[1]
			family := slices.IndexFunc(reviewed.Families(), func(f reviewed.Family) bool { return f.Pattern == route })
			require.GreaterOrEqual(t, family, 0, "the family table holds no row of %s", route)
			capture := admins[reviewed.Families()[family].CaptureAccount[string(step)]]
			require.NotNil(t, capture, "the test holds no store side of the account %s's family is captured in", route)
			excluded := createIn(t, capture.Conn, "LAYOUT_ROUTE_EXCLUSION", route)
			v := static(t, r.s.url, victim.name, victim.seed)
			victimInbox, err := v.SubscribeSync("_INBOX.victim.>")
			require.NoError(t, err)
			require.NoError(t, v.Flush())
			info := "$JS.API.STREAM.INFO." + bus.Stream
			aimers := []struct {
				name, request string
				conn          *rigClient
			}{{"clients", info, static(t, r.s.url, requester.name, requester.seed)}}
			for _, account := range slices.Sorted(maps.Keys(probeConns)) {
				if account == natslayout.ClientsAccount {
					continue
				}
				request := aims[account]
				if request == "" {
					request = "$JS.API.INFO"
				}
				aimers = append(aimers, struct {
					name, request string
					conn          *rigClient
				}{strings.ToLower(account), request, probeConns[account]})
			}
			stored := func(t *testing.T) [3]uint64 {
				return [3]uint64{streamMsgs(t, notifications), streamMsgs(t, bucket), streamMsgs(t, excluded)}
			}
			for _, target := range []aimedTarget{
				{"route-exclusion", route},
				{"captured-family", "notifications.agent.p1.reply"},
				{"inbox", "_INBOX.victim.x"},
				{"imported-key", "$KV." + bus.ListenerStateBucket + ".aimed"},
			} {
				t.Run("aimed/"+target.name, func(t *testing.T) {
					before := stored(t)
					for _, a := range aimers {
						require.NoError(t, a.conn.PublishRequest(a.request, target.subject, nil))
						require.NoError(t, a.conn.Flush())
					}
					testwait.Span(t, noAnswer, "a refused answer never comes, so the test listens for the wait before it reads what was stored")
					require.Equal(t, before, stored(t), "an answer aimed at %s was stored: the counts of %s, %s and LAYOUT_ROUTE_EXCLUSION", target.subject, bus.Stream, kvStream(bus.ListenerStateBucket))
					pending, _, err := victimInbox.Pending()
					require.NoError(t, err)
					require.Zero(t, pending, "another caller's inbox received an answer aimed at it")
				})
			}
			for _, a := range aimers {
				t.Run("aimed/twin/"+a.name, func(t *testing.T) {
					answer := requireAPIAnswer(t, a.conn.Conn, a.request, nil)
					if a.request == info {
						require.Equal(t, bus.Stream, streamInfoName(t, answer.Data))
					}
				})
			}
			t.Run("aimed/twin/route-exclusion-in-its-capture-account", func(t *testing.T) {
				before := streamMsgs(t, excluded)
				require.NoError(t, capture.PublishRequest("$JS.API.STREAM.INFO.LAYOUT_ROUTE_EXCLUSION", route, nil))
				testwait.Until(t, "the store side's answer aimed at "+route+" stored", func() (uint64, bool) {
					n := streamMsgs(t, excluded)
					return n, n == before+1
				})
			})
			t.Run("clickhouse-api", func(t *testing.T) {
				sacrifice := createIn(t, side.Conn, "LAYOUT_SACRIFICE", "layout.sacrifice")
				storeOn(t, side.Conn, "layout.sacrifice", "sentinel")
				createIn(t, side.Conn, "LAYOUT_TWIN", "layout.twin")
				api := connectStatic(t, r.s.url, apiPrincipal)
				requireRefusedBeside(t, api.Conn, "$JS.API.STREAM.DELETE.LAYOUT_SACRIFICE", nil, natsgo.ErrNoResponders, func(t *testing.T) {
					require.Contains(t, streamNames(t, side.Conn), "LAYOUT_SACRIFICE", "CLICKHOUSE's delete removed the sacrificial stream")
					require.EqualValues(t, 1, streamMsgs(t, sacrifice), "the sacrificial stream lost its sentinel")
				})
				answer := requireAPIAnswer(t, side.Conn, "$JS.API.STREAM.DELETE.LAYOUT_TWIN", nil)
				require.True(t, succeeded(t, answer), "the store side's delete of LAYOUT_TWIN: %s", answer.Data)
				require.NotContains(t, streamNames(t, side.Conn), "LAYOUT_TWIN")
			})
			t.Run("beyond-twin", func(t *testing.T) {
				twin := createIn(t, side.Conn, "LAYOUT_BEYOND_TWIN", "layout.beyond.twin.>")
				_, err := rigJetStream(t, side.Conn).CreateOrUpdateConsumer(rigContext(t), "LAYOUT_BEYOND_TWIN", jetstream.ConsumerConfig{Durable: importConsumer, AckPolicy: jetstream.AckExplicitPolicy})
				require.NoError(t, err)
				for _, beyond := range beyondOperations {
					t.Run(beyond.name, func(t *testing.T) {
						subject, body, kept := beyondRequest(t, beyond.operation, twin, "layout.beyond.twin.x", side.Conn)
						answer := requireAPIAnswer(t, side.Conn, subject, body)
						require.False(t, kept(t), "the store side's %s left LAYOUT_BEYOND_TWIN as it was: %s", subject, answer.Data)
					})
				}
			})
		})
	}
}

// importSend is a send that account's import of local, of kind, carries at step, from sources apart
// from the declaration, "" where none does. A stream import carries a delivery under the inbox
// prefix it names, or the CI copy stream's create or delete advisory it names, and a flow-control
// service import a reply on the stream it names, each its subject's instance. Any other service
// import carries one of: a stored publish or key write the reviewed rows have one of importKinds
// send from account and cross; a subject the family table's writers publish from account
// (writerSubjects); and in CLIENTS a family the notification stream carries
// (bus.StreamCarriedSubjects), a session's request on catch-up's session subject, and the
// listener's lease and last-seen key writes, which its grant allows and no reviewed row lists.
func importSend(t *testing.T, step, account string, kind jwt.ExportType, local string) string {
	t.Helper()
	if kind == jwt.Stream {
		if strings.HasPrefix(local, natsgo.InboxPrefix) || strings.HasPrefix(local, natsgrant.ReplyRoot+".") || slices.Contains(ciCopyAdvisories, local) {
			return instance(local)
		}
		return ""
	}
	if strings.HasPrefix(local, "$JS.FC.") {
		return instance(local)
	}
	var sends []string
	for _, op := range reviewed.SupportedOperations() {
		stored := op.Operation == reviewed.OperationStoredPublish || op.Operation == reviewed.OperationKVPut
		if stored && op.Crosses && op.AppliesTo(step) && slices.Contains(importKinds(step, account), op.Kind) {
			sends = append(sends, op.Subject)
		}
	}
	for _, f := range reviewed.Families() {
		sends = append(sends, writerSubjects(t, step, f, account)...)
	}
	if account == natslayout.ClientsAccount {
		for _, carried := range bus.StreamCarriedSubjects() {
			sends = append(sends, instance(carried))
		}
		sends = append(sends, native.CatchupPrefix+"p1.session.s1",
			"$KV."+bus.ListenerStateBucket+"."+bus.ListenerLeaseKey(rigListener), "$KV."+bus.LastSeenBucket+"."+bus.LastSeenPrefix+"s1",
			"$KV."+bus.RefusalsBucket+"."+bus.RefusalPrefix(bus.ListenerDurable(rigListener))+"d1.s1")
	}
	if i := slices.IndexFunc(sends, func(send string) bool { return natsserver.SubjectMatchesFilter(send, local) }); i >= 0 {
		return sends[i]
	}
	return ""
}

// requireCrosses publishes subject from sender and requires receiver, a connection of the account
// across an import, to receive it.
func requireCrosses(t *testing.T, sender, receiver *rigClient, subject string) {
	t.Helper()
	sub, err := receiver.SubscribeSync(subject)
	require.NoError(t, err)
	defer func() { _ = sub.Unsubscribe() }()
	require.NoError(t, receiver.Flush())
	require.NoError(t, sender.Publish(subject, []byte("driven")))
	require.NoError(t, sender.Flush())
	msg, err := sub.NextMsg(testwait.UntilGiveUp(t))
	require.NoError(t, err, "%s did not cross into %s's account", subject, receiver.Opts.Name)
	require.Equal(t, "driven", string(msg.Data))
}

// operatorUserIn connects as the operator user of account, admitted only in a hold.
func operatorUserIn(t *testing.T, url, account string) (*rigClient, error) {
	t.Helper()
	return service(t, url, natsgrant.KindOperator, natslayout.OperatorUser(account), "")
}
