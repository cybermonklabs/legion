package core_test

import (
	"encoding/json"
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
	got := answers(t, clients[rigDaemon].Conn, "$JS.API.STREAM.MSG.GET."+bus.Stream, []byte(`{"last_by_subj":"notifications.agent.p1.s1"}`))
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
	answered := answers(t, operator.Conn, "$JS.API.STREAM.INFO."+bus.Stream, nil)
	require.Len(t, answered, 1, "the released operator's stream info")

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
				requireStored(t, c.Conn, notifications, "notifications.envoy.kept.expired.p1.s1")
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

	pulled := answers(t, c.Conn, "$JS.API.CONSUMER.MSG.NEXT."+bus.Stream+".layout-acks", []byte(`{"batch":`+strconv.Itoa(len(aimedTargets)+1)+`,"no_wait":true}`))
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

// ClickHouse's reader receives only its own replies at the first hold: placed in CLICKHOUSE and
// subscribed to every reply inbox, it pulls one message from each of its two durables while a
// listener-grant client creates its durable and pulls a message and a Dispatch-grant client's push
// durable delivers a message to its inbox; then it acknowledges both messages, each acknowledgement
// confirmed on its own inbox, and each durable's acknowledgement floor moves. Every message its
// inbox subscription received up to its last confirmation is its own: an answer on its own inbox
// prefix, or a delivery whose acknowledgement subject names one of its durables. The server sends
// a connection its messages in order, so another client's reply, sent before that confirmation,
// would come before it.
func TestClickHouseReceivesOnlyItsOwnReplies(t *testing.T) {
	t.Parallel()
	l := natsLayout(t, natslayout.StepFirstHold)
	sides, added := storeSides(t, l, bus.Stream, topology.CIEventsStream)
	r := startStepRig(t, natslayout.StepFirstHold, nil, "", added...)
	side := static(t, r.s.url, sides[bus.Stream].name, sides[bus.Stream].seed)
	createIn(t, side.Conn, bus.Stream, bus.StreamCarriedSubjects()...)
	createIn(t, side.Conn, topology.CIEventsStream, topology.CIEventsSubjects)
	storeOn(t, side.Conn, "notifications.agent.p1.s1", "notification")
	storeOn(t, side.Conn, instance(topology.CIEventsSubjects), "ci event")
	durables := []struct{ stream, name string }{{bus.Stream, bus.ClickHouseDurable}, {topology.CIEventsStream, topology.ClickHouseCIDurable}}
	for _, d := range durables {
		_, err := rigJetStream(t, side.Conn).CreateOrUpdateConsumer(rigContext(t), d.stream, jetstream.ConsumerConfig{Durable: d.name, AckPolicy: jetstream.AckExplicitPolicy, AckWait: time.Hour})
		require.NoError(t, err)
	}

	ch, err := r.callout.clickHouseClient(t, r.s.url, natsgo.CustomInboxPrefix(clickHouseInbox))
	require.NoError(t, err)
	require.Equal(t, natslayout.ClickHouseAccount, r.s.account(t, ch.Conn))
	inboxes, err := ch.SubscribeSync("_INBOX.>")
	require.NoError(t, err)
	require.NoError(t, ch.Flush())
	var pending []jetstream.Msg
	for _, d := range durables {
		consumer, err := rigJetStream(t, ch.Conn).Consumer(rigContext(t), d.stream, d.name)
		require.NoError(t, err, "ClickHouse's info of %s", d.name)
		batch, err := consumer.Fetch(1, jetstream.FetchMaxWait(testwait.UntilGiveUp(t)))
		require.NoError(t, err, "ClickHouse's pull of %s", d.name)
		msg, ok := <-batch.Messages()
		require.True(t, ok, "ClickHouse's pull of %s delivered nothing: %v", d.name, batch.Error())
		pending = append(pending, msg)
	}

	listener := static(t, r.s.url, rigListener, r.hub.seeds[rigListener])
	listenerDurable, err := rigJetStream(t, listener.Conn).CreateOrUpdateConsumer(rigContext(t), bus.Stream, jetstream.ConsumerConfig{Durable: bus.ListenerDurable(rigListener), AckPolicy: jetstream.AckExplicitPolicy})
	require.NoError(t, err, "the listener's durable create")
	batch, err := listenerDurable.Fetch(1, jetstream.FetchMaxWait(testwait.UntilGiveUp(t)))
	require.NoError(t, err)
	_, ok := <-batch.Messages()
	require.True(t, ok, "the listener's pull delivered nothing: %v", batch.Error())

	dispatch := static(t, r.s.url, rigDispatch, r.hub.seeds[rigDispatch])
	deliver := dispatch.NewInbox()
	deliveries, err := dispatch.SubscribeSync(deliver)
	require.NoError(t, err)
	require.NoError(t, dispatch.Flush())
	filter := "notifications.dispatch.acme.issue"
	storeOn(t, side.Conn, filter, "issue")
	requireAPIAnswer(t, dispatch.Conn, "$JS.API.CONSUMER.CREATE."+bus.Stream+"."+bus.DispatchDeliveryDurable+"."+filter,
		[]byte(`{"stream_name":"`+bus.Stream+`","config":{"durable_name":"`+bus.DispatchDeliveryDurable+`","deliver_subject":"`+deliver+`","filter_subject":"`+filter+`","ack_policy":"explicit"}}`))
	delivery, err := deliveries.NextMsg(testwait.UntilGiveUp(t))
	require.NoError(t, err, "Dispatch's durable delivered nothing")
	require.Equal(t, filter, delivery.Subject)

	for _, msg := range pending {
		require.NoError(t, msg.DoubleAck(rigContext(t)), "ClickHouse's acknowledgement")
	}
	for _, d := range durables {
		consumer, err := rigJetStream(t, side.Conn).Consumer(rigContext(t), d.stream, d.name)
		require.NoError(t, err)
		info, err := consumer.Info(rigContext(t))
		require.NoError(t, err)
		require.EqualValues(t, 1, info.AckFloor.Consumer, "%s's acknowledgement floor", d.name)
		require.Zero(t, info.NumAckPending, "%s holds an unacknowledged message", d.name)
	}
	confirmations := 0
	for confirmations < len(pending) {
		msg, err := inboxes.NextMsg(testwait.UntilGiveUp(t))
		require.NoError(t, err, "ClickHouse's inbox subscription received no confirmation of its acknowledgements")
		own := strings.HasPrefix(msg.Subject, clickHouseInbox+".") ||
			slices.ContainsFunc(durables, func(d struct{ stream, name string }) bool {
				return strings.HasPrefix(msg.Reply, "$JS.ACK."+d.stream+"."+d.name+".")
			})
		require.True(t, own, "ClickHouse received %s (reply %s), another client's message", msg.Subject, msg.Reply)
		if len(msg.Data) == 0 && msg.Header == nil {
			confirmations++
		}
	}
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

// importConsumer is the pull consumer the test makes on each stream, which a consumer import's
// request names where its subject leaves the consumer open.
const importConsumer = "layout-import"

// Each import carries only its declared operation, on the first hold's render and on the
// containment cut's. For each service import of a JetStream API subject that the started server
// parsed into an account with no JetStream, other than a whole-API import, its own request, on the
// stream it names (a stream its exporter holds where it names any) and the test's consumer, gets
// JetStream's answer, while a delete of that stream from the same account comes back as the
// server's no-responders status and the stream stays. A JetStream answer aimed at a
// route-exclusion subject, a captured family, another caller's inbox or an imported service
// subject changes nothing, while the same stream info is answered on the requester's own inbox;
// clickhouse-api: a test-only CLICKHOUSE principal allowed the whole API has a stream delete in the
// store account come back as the server's no-responders status and the stream keeps its sentinel,
// while the store account's own same request deletes a twin. The other caller sits in the store
// account that answers: a caller of the requester's own account subscribed to _INBOX.> receives
// every reply of that account by NATS's design, as natsgrant.ListenerState says, so no layout can
// keep an answer from it.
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
					probes[a.Name] = &rigStatic{name: "fixture-import-probe-" + strings.ToLower(a.Name), account: a.Name, grant: natsgrant.Permissions{Publish: []string{"$JS.API.>"}, Subscribe: []string{"_INBOX.>"}}}
					added = append(added, probes[a.Name])
				}
			}
			r := startStepRig(t, step, nil, "", append(added, requester, victim, apiPrincipal)...)
			streams := map[string]jetstream.Stream{}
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
				streams[stream] = createIn(t, admins[admin.account].Conn, stream, subjects...)
				_, err := rigJetStream(t, admins[admin.account].Conn).CreateOrUpdateConsumer(rigContext(t), stream, jetstream.ConsumerConfig{Durable: importConsumer, AckPolicy: jetstream.AckExplicitPolicy})
				require.NoError(t, err)
			}
			side := admins[holderOf(t, l, bus.Stream)]
			notifications := streams[bus.Stream]
			storeOn(t, side.Conn, "notifications.agent.p1.s1", "sentinel")
			bucket := streams[kvStream(bus.ListenerStateBucket)]

			for account, probe := range probes {
				accountz, err := r.s.srv.Accountz(&natsserver.AccountzOptions{Account: account})
				require.NoError(t, err)
				c := static(t, r.s.url, probe.name, probe.seed)
				beyond := map[string]bool{}
				for _, imp := range accountz.Account.Imports {
					subject := string(imp.Subject)
					if imp.LocalSubject != "" {
						subject = string(imp.LocalSubject)
					}
					if imp.Type != jwt.Service || !strings.HasPrefix(subject, "$JS.API.") || subject == "$JS.API.>" {
						continue
					}
					tokens := strings.Split(subject, ".")
					streamAt, consumerAt := apiTarget(subject)
					stream := ""
					if streamAt >= 0 {
						stream = tokens[streamAt+2]
						if stream == "*" || stream == ">" {
							exporter := layoutAccount(t, &l, imp.Account)
							require.NotNil(t, exporter.JetStream, "%s imports %s from %s, which holds no stream", account, subject, imp.Account)
							stream = exporter.JetStream.Streams[0]
						}
						tokens[streamAt+2] = stream
						if consumerAt >= 0 && consumerAt+2 < len(tokens) {
							switch consumer := tokens[consumerAt+2]; {
							case consumer == "*" || consumer == ">":
								tokens[consumerAt+2] = importConsumer
								if tokens[3] == "DELETE" {
									tokens[consumerAt+2] = "layout-absent"
								}
							case tokens[3] != "DELETE" && tokens[3] != "CREATE":
								_, err := rigJetStream(t, admins[holderOf(t, l, stream)].Conn).CreateOrUpdateConsumer(rigContext(t), stream, jetstream.ConsumerConfig{Durable: consumer, AckPolicy: jetstream.AckExplicitPolicy})
								require.NoError(t, err, "the consumer %s.%s %s's import names", stream, consumer, account)
							}
						}
					}
					request := instance(strings.Join(tokens, "."))
					var body []byte
					if strings.Contains(request, ".MSG.NEXT.") {
						body = []byte(`{"batch":1,"no_wait":true}`)
					}
					t.Run(strings.ToLower(account)+"/import/"+request, func(t *testing.T) {
						_, err := jsRequest(t, c.Conn, request, body)
						require.NotErrorIs(t, err, natsgo.ErrNoResponders, "%s's import %s carried no request", account, subject)
					})
					if stream == "" || beyond[stream] {
						continue
					}
					beyond[stream] = true
					t.Run(strings.ToLower(account)+"/beyond/"+stream, func(t *testing.T) {
						requireNoRespondersTo(t, c.Conn, "$JS.API.STREAM.DELETE."+stream, nil)
						_, err := streams[stream].Info(rigContext(t))
						require.NoError(t, err, "%s's delete removed %s", account, stream)
					})
				}
			}

			v := static(t, r.s.url, victim.name, victim.seed)
			victimInbox, err := v.SubscribeSync("_INBOX.victim.>")
			require.NoError(t, err)
			require.NoError(t, v.Flush())
			c := static(t, r.s.url, requester.name, requester.seed)
			info := "$JS.API.STREAM.INFO." + bus.Stream
			for _, target := range []string{reviewed.RouteExclusions()[1], "notifications.agent.p1.reply", "_INBOX.victim.x", "$KV." + bus.ListenerStateBucket + ".aimed"} {
				t.Run("aimed/"+target, func(t *testing.T) {
					require.NoError(t, c.PublishRequest(info, target, nil))
					require.NoError(t, c.Flush())
					testwait.Span(t, noAnswer, "a refused answer never comes, so the test listens for the wait before it reads what was stored")
					require.EqualValues(t, 1, streamMsgs(t, notifications), "an answer aimed at %s was stored", target)
					require.EqualValues(t, 0, streamMsgs(t, bucket), "an answer aimed at %s wrote a key", target)
					pending, _, err := victimInbox.Pending()
					require.NoError(t, err)
					require.Zero(t, pending, "another caller's inbox received an answer aimed at it")
				})
			}
			t.Run("aimed/twin", func(t *testing.T) {
				answer := requireAPIAnswer(t, c.Conn, info, nil)
				require.Equal(t, bus.Stream, streamInfoName(t, answer.Data))
			})
			t.Run("clickhouse-api", func(t *testing.T) {
				sacrifice := createIn(t, side.Conn, "LAYOUT_SACRIFICE", "layout.sacrifice")
				storeOn(t, side.Conn, "layout.sacrifice", "sentinel")
				createIn(t, side.Conn, "LAYOUT_TWIN", "layout.twin")
				api := connectStatic(t, r.s.url, apiPrincipal)
				requireNoRespondersTo(t, api.Conn, "$JS.API.STREAM.DELETE.LAYOUT_SACRIFICE", nil)
				require.EqualValues(t, 1, streamMsgs(t, sacrifice), "the sacrificial stream lost its sentinel")
				answer := requireAPIAnswer(t, side.Conn, "$JS.API.STREAM.DELETE.LAYOUT_TWIN", nil)
				require.True(t, succeeded(t, answer), "the store side's delete of LAYOUT_TWIN: %s", answer.Data)
				require.NotContains(t, streamNames(t, side.Conn), "LAYOUT_TWIN")
			})
		})
	}
}

// operatorUserIn connects as the operator user of account, admitted only in a hold.
func operatorUserIn(t *testing.T, url, account string) (*rigClient, error) {
	t.Helper()
	return service(t, url, natsgrant.KindOperator, natslayout.OperatorUser(account), "")
}
