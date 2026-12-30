package core_test

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"maps"
	"net"
	"slices"
	"strconv"
	"strings"
	"testing"
	"time"

	natsserver "github.com/nats-io/nats-server/v2/server"
	natsgo "github.com/nats-io/nats.go"
	"github.com/nats-io/nats.go/jetstream"
	"github.com/stretchr/testify/require"

	"github.com/sjawhar/envoy/consumernames"
	"github.com/sjawhar/envoy/internal/bus"
	"github.com/sjawhar/envoy/internal/contracts"
	"github.com/sjawhar/envoy/internal/testnats"
	"github.com/sjawhar/envoy/internal/testport"
	"github.com/sjawhar/envoy/internal/testwait"
	"github.com/sjawhar/envoy/listenerwire/native"
	"github.com/sjawhar/envoy/natscensus"
	"github.com/sjawhar/envoy/natscred"
	"github.com/sjawhar/envoy/natsgrant"
	"github.com/sjawhar/envoy/natslayout"
	"github.com/sjawhar/envoy/topology"
)

// The containment render's Dispatch grant keeps its _INBOX.> subscribe, and a Dispatch client's
// request through the cut's crossing gets its reply there.
func TestTheContainmentRenderKeepsDispatchsInboxSubscribe(t *testing.T) {
	t.Parallel()
	l := natsLayout(t, natslayout.StepContainment)
	sides, added := storeSides(t, l, bus.Stream)
	r := startStepRig(t, natslayout.StepContainment, nil, "", added...)
	text := r.hub.text(t, r.l)
	_, rendered, ok := strings.Cut(text, "# "+rigDispatch+"\n")
	require.True(t, ok)
	line, _, _ := strings.Cut(rendered, "\n")
	require.Contains(t, line, `"subscribe": {"allow": ["_INBOX.>"`, "the containment render's Dispatch grant lost its _INBOX.> subscribe")
	side := static(t, r.s.url, sides[bus.Stream].name, sides[bus.Stream].seed)
	createIn(t, side.Conn, bus.Stream, bus.StreamCarriedSubjects()...)
	dispatch := static(t, r.s.url, rigDispatch, r.hub.seeds[rigDispatch])
	require.Equal(t, natslayout.ClientsAccount, r.s.account(t, dispatch.Conn))
	got := answered(t, dispatch.Conn, "$JS.API.STREAM.INFO."+bus.Stream, nil)
	require.Len(t, got, 1, "Dispatch's request got no reply on its inbox")
	require.Contains(t, string(got[0].Data), `"config"`)
}

// At the containment cut Dispatch's user is in CLIENTS and every stream it uses is in another
// account, so each answer to the outbox's own connection comes back as the response of a service
// import. Each arrives under the outbox's inbox, where a watcher in CLIENTS sees it: a fast batch's
// flow acknowledgements and its commit, a role forward's acknowledgement, and the five reads that
// decide what the outbox sends.
func TestTheContainmentRenderAnswersDispatchsOutboxOnItsInbox(t *testing.T) {
	t.Parallel()
	r := startOutboxInboxRig(t, nil)
	const events = 200
	topic, agent := "notifications.dispatch.issue.T-1.comment.created", "notifications.agent.s1"
	answers, err := r.watcher.SubscribeSync(r.inbox + ".>")
	require.NoError(t, err)
	require.NoError(t, r.watcher.Flush())
	arrives := func(what string, is func(*natsgo.Msg) bool) {
		t.Helper()
		for {
			msg, err := answers.NextMsg(testwait.UntilGiveUp(t))
			require.NoError(t, err, "%s did not arrive under %s", what, r.inbox)
			if is(msg) {
				return
			}
		}
	}
	names := func(subject string) func(*natsgo.Msg) bool {
		return func(msg *natsgo.Msg) bool {
			return msg.Header.Get(jetstream.SubjectHeader) == subject || strings.Contains(string(msg.Data), strconv.Quote(subject))
		}
	}

	outbox, err := bus.DialReplyPath([]string{r.url}, r.inbox, func(time.Duration) {}, bus.WithName("dispatch-outbox"),
		bus.WithEnvironment(testnats.SeedOnly(r.seed)))
	require.NoError(t, err)
	t.Cleanup(outbox.Close)
	require.True(t, outbox.Connected(), "the outbox's connection is not confirmed: %+v", outbox.Status())
	window := outbox.WindowUntil(nil)
	batches, sendsBatches := window.(interface {
		PublishBatchAsync(context.Context, []contracts.Envelope) bus.BatchSends
	})
	require.True(t, sendsBatches, "the outbox's window sends no fast batch")

	items := make([]contracts.Envelope, events)
	for i := range items {
		id := fmt.Sprintf("containment-%03d", i)
		items[i] = contracts.Envelope{
			EventID: id, DedupeKey: id, Source: "dispatch", SourceEventID: id, Topic: topic, Payload: `{}`,
		}
	}
	outcome := testwait.Receive(t, "the batch's outcome", batches.PublishBatchAsync(rigContext(t), items).Outcome)
	require.NoError(t, outcome.Err)
	require.Equal(t, events, outcome.Stored)
	flow := 0
	arrives("the batch's commit", func(msg *natsgo.Msg) bool {
		var answer struct {
			Type  string `json:"type"`
			Batch string `json:"batch"`
			Count int    `json:"count"`
		}
		if json.Unmarshal(msg.Data, &answer) == nil && answer.Type == "ack" {
			flow++
		}
		return answer.Batch != "" && answer.Count == events
	})
	require.Greater(t, flow, 1, "a batch of %d has a flow acknowledgement after its first message's", events)

	forward := contracts.Envelope{EventID: "forward", DedupeKey: "forward", Source: "dispatch", SourceEventID: "forward",
		Topic: contracts.RoleTopicPrefix + "reviewer", Payload: `{}`}
	require.NoError(t, testwait.Receive(t, "the role forward's answer", window.Request(agent, forward,
		bus.RequestOptions{MsgID: bus.ForwardMsgID(forward.DedupeKey, agent), Timeout: testwait.UntilGiveUp(t)})))
	arrives("the role forward's acknowledgement", func(msg *natsgo.Msg) bool {
		var ack natsgo.PubAck
		return json.Unmarshal(msg.Data, &ack) == nil && ack.Stream == bus.Stream && ack.Sequence == events+1
	})

	ctx := rigContext(t)
	_, err = outbox.StreamID(ctx)
	require.ErrorIs(t, err, bus.ErrNoStreamID, "the rig's stream carries no identity")
	arrives("the stream identity read's answer", names(bus.Stream))
	stored, err := outbox.NextStoredMessage(ctx, topic, 1)
	require.NoError(t, err)
	require.EqualValues(t, 1, stored.Sequence)
	arrives("the kept-lane read's answer", names(topic))
	cursor := bus.KeptRoleCursorSubject("reviewer")
	written := storeOn(t, r.sides[bus.Stream].Conn, cursor, `{}`)
	read, err := outbox.ReadKeptRoleCursor(ctx, "reviewer")
	require.NoError(t, err)
	require.Equal(t, written, read.Sequence)
	arrives("the kept-lane cursor read's answer", names(cursor))
	for _, bucket := range outboxBuckets {
		key := subjectIn(kvStream(bucket), "reviewer")
		storeOn(t, r.sides[kvStream(bucket)].Conn, key, "s1")
		reader, err := outbox.OpenKeyReader(ctx, bucket)
		require.NoError(t, err)
		entry, err := reader.Get("reviewer")
		require.NoError(t, err)
		require.Equal(t, "s1", string(entry.Value()))
		arrives("the "+bucket+" read's answer", names(key))
	}
}

// A push consumer on the notification stream that delivers to a subject under the outbox's inbox
// reaches a subscription of the stream's own account and none in CLIENTS, where the outbox listens.
// The control adds the stream import that would carry the inbox there, and the delivery arrives.
func TestNoPushConsumerReachesDispatchsOutboxInbox(t *testing.T) {
	t.Parallel()
	for _, row := range []struct {
		name    string
		mutate  func(t *testing.T, l *natslayout.Layout, inbox string)
		reaches int
	}{
		{"as rendered", nil, 0},
		{"control: a stream import of the inbox", func(t *testing.T, l *natslayout.Layout, inbox string) {
			layoutStreamImport(t, l, natslayout.ClientsAccount, holderOf(t, *l, bus.Stream), inbox+".>", natslayout.SameName())
		}, 1},
	} {
		t.Run(row.name, func(t *testing.T) {
			t.Parallel()
			r := startOutboxInboxRig(t, row.mutate)
			deliver := r.inbox + ".push"
			outside, err := r.watcher.SubscribeSync(deliver)
			require.NoError(t, err)
			require.NoError(t, r.watcher.Flush())
			side := r.sides[bus.Stream]
			inside, err := side.SubscribeSync(deliver)
			require.NoError(t, err)
			require.NoError(t, side.Flush())
			storeOn(t, side.Conn, "notifications.agent.s1", "pushed")
			_, err = rigJetStream(t, side.Conn).CreatePushConsumer(rigContext(t), bus.Stream, jetstream.ConsumerConfig{
				Name: "outbox-inbox", DeliverSubject: deliver, AckPolicy: jetstream.AckNonePolicy,
			})
			require.NoError(t, err)
			msg, err := inside.NextMsg(testwait.UntilGiveUp(t))
			require.NoError(t, err, "the consumer delivered nothing in its own account")
			require.Equal(t, "pushed", string(msg.Data))
			testwait.Span(t, noAnswer, pushWhy)
			reached, _, err := outside.Pending()
			require.NoError(t, err)
			require.Equal(t, row.reaches, reached, "deliveries to %s in %s", deliver, natslayout.ClientsAccount)
		})
	}
}

var outboxBuckets = []string{bus.RoleClaimBucket, bus.SessionBucket}

type outboxInboxRig struct {
	inbox, url, seed string
	sides            map[string]*rigClient
	watcher          *rigClient
}

func startOutboxInboxRig(t *testing.T, mutate func(t *testing.T, l *natslayout.Layout, inbox string)) *outboxInboxRig {
	t.Helper()
	h := newRigHub(t, natslayout.StepContainment)
	l := h.layout(t, nil)
	r := &outboxInboxRig{inbox: natsgrant.DispatchOutboxInbox(rigDispatch), seed: h.seeds[rigDispatch], sides: map[string]*rigClient{}}
	if mutate != nil {
		mutate(t, &l, r.inbox)
	}
	subjects := map[string][]string{bus.Stream: bus.StreamCarriedSubjects()}
	for _, bucket := range outboxBuckets {
		subjects[kvStream(bucket)] = []string{subjectIn(kvStream(bucket), ">")}
	}
	sides, added := storeSides(t, l, slices.Sorted(maps.Keys(subjects))...)
	side := sides[bus.Stream]
	side.grant.Subscribe = append(slices.Clone(side.grant.Subscribe), r.inbox+".>")
	watcher := &rigStatic{name: "fixture-outbox-watcher", account: natslayout.ClientsAccount, grant: natsgrant.Permissions{
		Publish: []string{"layout.none"}, Subscribe: []string{r.inbox + ".>"},
	}}
	s := startRigServer(t, "layout-outbox-inbox", "", withStatic(t, h.text(t, l), append(added, watcher)...))
	r.url = s.url
	for stream, user := range sides {
		r.sides[stream] = static(t, s.url, user.name, user.seed)
		_, err := rigJetStream(t, r.sides[stream].Conn).CreateStream(rigContext(t), jetstream.StreamConfig{
			Name: stream, Subjects: subjects[stream], Storage: jetstream.MemoryStorage, AllowDirect: true,
			MaxMsgsPerSubject: 1000, AllowBatchPublish: stream == bus.Stream,
		})
		require.NoError(t, err)
	}
	r.watcher = connectStatic(t, s.url, watcher)
	return r
}

// Each store account's operator user, admitted in a hold, completes its own account's held
// operations and reaches no other account: in each store account a canary stream and a doomed
// stream sit; the account's operator user lists its own account's two streams, its delete of the
// next store account's canary is answered by JetStream's stream-not-found error and leaves that
// canary its one message, and its same delete of its own account's doomed stream succeeds and
// removes it.
func TestEachStoreAccountsOperatorUserReachesOnlyItsAccount(t *testing.T) {
	t.Parallel()
	l := natsLayout(t, natslayout.StepContainment)
	stores := l.StoreAccounts()
	var added []*rigStatic
	admins := map[string]*rigStatic{}
	for _, a := range stores {
		admins[a.Name] = &rigStatic{name: "layout-admin-" + strings.ToLower(a.Name), account: a.Name, grant: adminGrant}
		added = append(added, admins[a.Name])
	}
	r := startStepRig(t, natslayout.StepContainment, nil, "held", added...)
	sides := map[string]*rigClient{}
	canaries := map[string]jetstream.Stream{}
	for _, a := range stores {
		word := strings.ToLower(a.Name)
		side := static(t, r.s.url, admins[a.Name].name, admins[a.Name].seed)
		sides[a.Name] = side
		canaries[a.Name] = createIn(t, side.Conn, "LAYOUT_CANARY_"+a.Name, "layout.canary."+word)
		storeOn(t, side.Conn, "layout.canary."+word, "canary")
		createIn(t, side.Conn, "LAYOUT_DOOMED_"+a.Name, "layout.doomed."+word)
	}
	for i, a := range stores {
		foreign := stores[(i+1)%len(stores)].Name
		t.Run(strings.ToLower(a.Name), func(t *testing.T) {
			c, err := operatorUserIn(t, r.s.url, a.Name)
			require.NoError(t, err)
			require.Equal(t, a.Name, r.s.account(t, c.Conn))
			require.ElementsMatch(t, []string{"LAYOUT_CANARY_" + a.Name, "LAYOUT_DOOMED_" + a.Name}, streamNames(t, c.Conn))
			requireAPIError(t, c.Conn, "$JS.API.STREAM.DELETE.LAYOUT_CANARY_"+foreign, nil, natsserver.JSStreamNotFoundErr)
			require.EqualValues(t, 1, streamMsgs(t, canaries[foreign]), "%s's operator user changed %s's canary", a.Name, foreign)
			doomed := "LAYOUT_DOOMED_" + a.Name
			answer := requireAPIAnswer(t, c.Conn, "$JS.API.STREAM.DELETE."+doomed, nil)
			require.True(t, succeeded(t, answer), "%s's operator user's delete of %s: %s", a.Name, doomed, answer.Data)
			require.NotContains(t, streamNames(t, sides[a.Name].Conn), doomed, "%s's operator user's delete left %s", a.Name, doomed)
		})
	}
}

type rigCluster struct {
	names   []string
	servers []*rigServer
}

func startRigCluster(t *testing.T, text string) *rigCluster {
	t.Helper()
	c := &rigCluster{}
	host := testport.LoopbackIP().String()
	var ports []int
	var routes []string
	for range 3 {
		port := freePort(t, host)
		ports = append(ports, port)
		routes = append(routes, "nats-route://"+net.JoinHostPort(host, strconv.Itoa(port)))
	}
	slices.Sort(routes)
	quoted := make([]string, len(routes))
	for i, route := range routes {
		quoted[i] = strconv.Quote(route)
	}
	for i, port := range ports {
		name := "layout-n" + strconv.Itoa(i+1)
		block := fmt.Sprintf("cluster {\n  name: layout\n  listen: %q\n  no_advertise: true\n  routes: [%s]\n}\n", net.JoinHostPort(host, strconv.Itoa(port)), strings.Join(quoted, ", "))
		c.names = append(c.names, name)
		c.servers = append(c.servers, startRigServer(t, name, block, text))
	}
	testwait.Until(t, "every server holding each server's census subscriptions", func() (string, bool) {
		var counts []string
		ready := true
		for _, s := range c.servers {
			for _, subject := range []string{natsgrant.HoldCensusAccountz, natsgrant.HoldCensusConnz} {
				n := s.srv.SystemAccount().Interest(subject)
				counts = append(counts, strconv.Itoa(n))
				ready = ready && n >= len(c.servers)
			}
		}
		return strings.Join(counts, ","), ready
	})
	return c
}

func freePort(t *testing.T, host string) int {
	t.Helper()
	l, err := net.Listen("tcp", net.JoinHostPort(host, "0"))
	require.NoError(t, err)
	defer func() { _ = l.Close() }()
	return l.Addr().(*net.TCPAddr).Port
}

func (c *rigCluster) urls() []string {
	var urls []string
	for _, s := range c.servers {
		urls = append(urls, s.url)
	}
	return urls
}

func (c *rigCluster) awaitMetaLeader(t *testing.T) {
	t.Helper()
	testwait.Until(t, "one JetStream meta leader that every server follows", func() (int, bool) {
		leaders := 0
		for _, s := range c.servers {
			if !s.srv.JetStreamIsCurrent() {
				return leaders, false
			}
			if s.srv.JetStreamIsLeader() {
				leaders++
			}
		}
		return leaders, leaders == 1
	})
}

const censusWait = 250 * time.Millisecond

func censusOf(t *testing.T, census *rigClient, servers, accounts []string) natscensus.Census {
	t.Helper()
	var got natscensus.Census
	var refusal error
	_ = testwait.Until(t, "a census that every declared server answers in full within "+censusWait.String(), func() (error, bool) {
		var err error
		got, err = natscensus.Read(rigContext(t), census.Conn, natscensus.Options{Servers: servers, Accounts: accounts, Wait: censusWait})
		if errors.Is(err, natscensus.ErrServerSilent) {
			t.Logf("a declared server did not answer the census, so it reads again: %v", err)
			refusal = err
			return refusal, false
		}
		require.NoError(t, err, "the census's last refusal before this error: %v", refusal)
		return nil, true
	})
	return got
}

func connectionOf(t *testing.T, census natscensus.Census, server string, conn *rigClient) natscensus.Connection {
	t.Helper()
	cid, err := conn.GetClientID()
	require.NoError(t, err)
	for _, c := range census.Connections {
		if c.Server == server && c.CID == cid {
			return c
		}
	}
	t.Fatalf("the census lists no connection %d on %s", cid, server)
	return natscensus.Connection{}
}

func accountNames(l natslayout.Layout) []string {
	var names []string
	for _, a := range l.Accounts {
		names = append(names, a.Name)
	}
	return names
}

// In a hold the census reads three servers started from the first hold's render: a connection in
// CLIENTS, in CLICKHOUSE and in JETSTREAM, each on its own server, comes back in its account, and
// each declared account's graph is read; a KICK of a sacrificial connection is answered and closes
// it. kick-outside-hold: released, the census user is refused; held, its LDM is refused.
func TestTheHoldCensusSeesEveryAccount(t *testing.T) {
	t.Parallel()
	h := newRigHub(t, natslayout.StepFirstHold)
	l := h.layout(t, nil)
	c := startRigCluster(t, h.text(t, l))
	callout := h.startCallout(t, c.urls(), "held")
	census, err := service(t, c.servers[0].url, natsgrant.KindOperator, natscred.HoldCensusUser, natsgrant.HoldCensusInbox)
	require.NoError(t, err)
	listener := static(t, c.servers[1].url, rigListener, h.seeds[rigListener])
	clickHouse, err := callout.clickHouseClient(t, c.servers[2].url)
	require.NoError(t, err)
	operator, err := operatorUserIn(t, c.servers[0].url, natslayout.JetStreamAccount)
	require.NoError(t, err)
	got := censusOf(t, census, c.names, accountNames(l))
	require.Equal(t, natslayout.ClientsAccount, connectionOf(t, got, c.names[1], listener).Account)
	require.Equal(t, natslayout.ClickHouseAccount, connectionOf(t, got, c.names[2], clickHouse).Account)
	require.Equal(t, natslayout.JetStreamAccount, connectionOf(t, got, c.names[0], operator).Account)
	for _, server := range c.names {
		for _, account := range accountNames(l) {
			require.True(t, slices.ContainsFunc(got.Accounts, func(g natscensus.AccountGraph) bool { return g.Server == server && g.Account == account }),
				"the census read no graph of %s on %s", account, server)
		}
	}

	sacrifice := static(t, c.servers[1].url, rigHost, h.seeds[rigHost])
	cid, err := sacrifice.GetClientID()
	require.NoError(t, err)
	kick := strings.Replace(natsgrant.HoldCensusKick, "*", c.servers[1].srv.ID(), 1)
	require.Len(t, answered(t, census.Conn, kick, []byte(`{"cid":`+strconv.FormatUint(cid, 10)+`}`)), 1, "the KICK was not answered")
	testwait.Until(t, "the kicked connection closed", func() (bool, bool) { return sacrifice.IsClosed(), sacrifice.IsClosed() })

	t.Run("kick-outside-hold", func(t *testing.T) {
		ldm := strings.Replace(natsgrant.HoldCensusKick, ".KICK", ".LDM", 1)
		ldm = strings.Replace(ldm, "*", c.servers[0].srv.ID(), 1)
		requireRefusedPublish(t, census, ldm, "", nil)
		callout.stop(t)
		released := h.startCallout(t, c.urls(), "released")
		defer released.stop(t)
		_, err := service(t, c.servers[0].url, natsgrant.KindOperator, natscred.HoldCensusUser, natsgrant.HoldCensusInbox)
		requireAuthorizationViolation(t, err, "the census user's connect while released")
	})
}

// In a hold the census reads three servers started from the containment render: a connection in
// CLIENTS and in each other declared account, each found in its account, and every declared
// account read.
func TestTheHoldCensusSeesEveryContainmentAccount(t *testing.T) {
	t.Parallel()
	h := newRigHub(t, natslayout.StepContainment)
	l := h.layout(t, nil)
	var added []*rigStatic
	for _, name := range accountNames(l) {
		added = append(added, &rigStatic{name: "layout-in-" + strings.ToLower(name), account: name, grant: natsgrant.Permissions{Publish: []string{"layout.none"}, Subscribe: []string{"layout.none"}}})
	}
	c := startRigCluster(t, withStatic(t, h.text(t, l), added...))
	h.startCallout(t, c.urls(), "held")
	census, err := service(t, c.servers[0].url, natsgrant.KindOperator, natscred.HoldCensusUser, natsgrant.HoldCensusInbox)
	require.NoError(t, err)
	conns := map[string]*rigClient{}
	for i, u := range added {
		conns[u.account] = static(t, c.servers[i%3].url, u.name, u.seed)
	}
	got := censusOf(t, census, c.names, accountNames(l))
	for i, u := range added {
		require.Equal(t, u.account, connectionOf(t, got, c.names[i%3], conns[u.account]).Account)
	}
	for _, account := range accountNames(l) {
		require.True(t, slices.ContainsFunc(got.Accounts, func(g natscensus.AccountGraph) bool { return g.Account == account }), "the census read no graph of %s", account)
	}
}

// The census reads the default render on three servers, held, with Cipher's real decisions: a
// static listener connection and a callout-admitted service connection come back in $G, the static
// one's authorized user its nkey public key and the service's its entry's name, and a session
// admitted through calloutd's introspection comes back in its placed account as session/<sid>; the
// census user, which reads them, comes back in $SYS.
func TestTheCensusReadsTheDefaultRender(t *testing.T) {
	t.Parallel()
	h := newRigHub(t, natslayout.StepNone)
	c := startRigCluster(t, h.text(t, natslayout.Layout{}))
	callout := h.startCallout(t, c.urls(), "held")
	census, err := service(t, c.servers[0].url, natsgrant.KindOperator, natscred.HoldCensusUser, natsgrant.HoldCensusInbox)
	require.NoError(t, err)
	listener := static(t, c.servers[1].url, rigListener, h.seeds[rigListener])
	jsread, err := service(t, c.servers[2].url, natsgrant.KindJSRead, "", "")
	require.NoError(t, err)
	session, err := callout.sessionClient(t, c.servers[0].url, "s1")
	require.NoError(t, err)
	got := censusOf(t, census, c.names, nil)
	require.Equal(t, "$SYS", connectionOf(t, got, c.names[0], census).Account)
	static := connectionOf(t, got, c.names[1], listener)
	require.Equal(t, "$G", static.Account)
	require.Equal(t, keyOf(t, h, rigListener), static.AuthorizedUser)
	svc := connectionOf(t, got, c.names[2], jsread)
	require.Equal(t, "$G", svc.Account)
	require.Equal(t, "jsread/system:serviceaccount:envoy:jsread", svc.AuthorizedUser)
	s := connectionOf(t, got, c.names[0], session)
	require.Equal(t, "$G", s.Account)
	require.Equal(t, "session/s1", s.AuthorizedUser)
}

func keyOf(t *testing.T, h *rigHub, name string) string {
	t.Helper()
	for _, u := range h.auth.Users {
		if u.Name == name {
			return u.NKey
		}
	}
	t.Fatalf("the rig renders no user %s", name)
	return ""
}

func succeeded(t *testing.T, msg *natsgo.Msg) bool {
	t.Helper()
	var answer struct {
		Success bool `json:"success"`
	}
	require.NoError(t, json.Unmarshal(msg.Data, &answer), "a JetStream API answer: %s", msg.Data)
	return answer.Success
}

func streamInfoName(t *testing.T, data []byte) string {
	t.Helper()
	var info struct {
		Config struct {
			Name string `json:"name"`
		} `json:"config"`
	}
	require.NoError(t, json.Unmarshal(data, &info), "%s", data)
	return info.Config.Name
}

// The intake account: at each step INTAKE holds no JetStream, and a static user there under the
// receiver's grant (natsgrant.IntakeReceiver) has each of its stored publishes, a GitHub delivery, a
// Slack delivery, a body chunk and a body metadata record, stored with its PubAck, and its
// STREAM.INFO, CONSUMER.INFO, STREAM.MSG.GET and STREAM.PURGE requests answered once with no error,
// through INTAKE's same-name imports; its publish of the deliveries' fence, which its grant allows,
// draws the server's no-responders status and stores nothing. A client allowed every subject has
// each of those publishes refused the same way from CLIENTS, from fan-out's account, and at the
// containment cut from LEGACY, a store account that holds neither store: the exports reach INTAKE
// alone. CLIENTS's info of either store draws no responders at the containment cut; at the first
// hold its whole-API import from JETSTREAM still answers it, which the test records as such, and
// only a client's own grant refuses there.
func TestTheIntakeReceiverReachesItsStoresFromINTAKEAlone(t *testing.T) {
	t.Parallel()
	deliveries, bodies := bus.IntakeDeliveriesStream, "OBJ_"+bus.IntakeBodiesBucket
	metadata := "$O." + bus.IntakeBodiesBucket + ".M.n1"
	publishes := []string{
		bus.IntakeDeliverySubjects + ".github.h1.r1",
		bus.IntakeDeliverySubjects + ".slack.h1.r1",
		"$O." + bus.IntakeBodiesBucket + ".C.n1",
		metadata,
	}
	for _, step := range layoutSteps {
		t.Run(string(step), func(t *testing.T) {
			t.Parallel()
			l := natsLayout(t, step)
			intakeAccount, ok := l.Account(natslayout.IntakeAccount)
			require.True(t, ok, "%s declares no INTAKE", step)
			require.Nil(t, intakeAccount.JetStream, "INTAKE holds JetStream")
			sides, added := storeSides(t, l, deliveries, bodies)
			receiver := &rigStatic{name: "fixture-intake-receiver", account: natslayout.IntakeAccount, grant: natsgrant.IntakeReceiver()}
			others := []*rigStatic{
				{name: "fixture-clients-everything", account: natslayout.ClientsAccount, grant: adminGrant},
				{name: "fixture-fanout-everything", account: natslayout.FanoutAccount, grant: adminGrant},
			}
			if step == natslayout.StepContainment {
				others = append(others, &rigStatic{name: "fixture-legacy-everything", account: natslayout.LegacyAccount, grant: adminGrant})
			}
			r := startStepRig(t, step, nil, "", slices.Concat(added, []*rigStatic{receiver}, others)...)
			side := static(t, r.s.url, sides[deliveries].name, sides[deliveries].seed)
			stores := map[string]jetstream.Stream{
				deliveries: createIn(t, side.Conn, deliveries, bus.IntakeDeliverySubjects+".github.>", bus.IntakeDeliverySubjects+".slack.>", bus.IntakeDeliveryFenceSubject),
				bodies:     createIn(t, side.Conn, bodies, "$O."+bus.IntakeBodiesBucket+".C.>", "$O."+bus.IntakeBodiesBucket+".M.>"),
			}
			storeOf := func(subject string) jetstream.Stream {
				if strings.HasPrefix(subject, "$O.") {
					return stores[bodies]
				}
				return stores[deliveries]
			}
			for _, durable := range []string{bus.IntakeGitHubDurable, bus.IntakeSlackDurable} {
				_, err := rigJetStream(t, side.Conn).CreateOrUpdateConsumer(rigContext(t), deliveries, jetstream.ConsumerConfig{Durable: durable, AckPolicy: jetstream.AckExplicitPolicy})
				require.NoError(t, err)
			}
			intake := connectStatic(t, r.s.url, receiver)
			for _, subject := range publishes {
				requireStored(t, intake.Conn, storeOf(subject), subject)
			}
			requireNotStored(t, intake.Conn, stores[deliveries], bus.IntakeDeliveryFenceSubject)
			for _, request := range []struct{ subject, body string }{
				{"$JS.API.STREAM.INFO." + deliveries, ""},
				{"$JS.API.CONSUMER.INFO." + deliveries + "." + bus.IntakeGitHubDurable, ""},
				{"$JS.API.CONSUMER.INFO." + deliveries + "." + bus.IntakeSlackDurable, ""},
				{"$JS.API.STREAM.INFO." + bodies, ""},
				{"$JS.API.STREAM.MSG.GET." + bodies, `{"last_by_subj":"` + metadata + `"}`},
				{"$JS.API.STREAM.PURGE." + bodies, `{"filter":"` + metadata + `"}`},
			} {
				got := answered(t, intake.Conn, request.subject, []byte(request.body))
				require.Len(t, got, 1, "the receiver's %s", request.subject)
				require.Nil(t, apiErrorOf(got[0]), "the receiver's %s", request.subject)
			}
			for _, other := range others {
				c := static(t, r.s.url, other.name, other.seed)
				for _, subject := range publishes {
					requireNotStored(t, c.Conn, storeOf(subject), subject)
				}
			}
			clients := static(t, r.s.url, others[0].name, others[0].seed)
			for _, stream := range []string{deliveries, bodies} {
				if step == natslayout.StepFirstHold {
					requireAPIAnswer(t, clients.Conn, "$JS.API.STREAM.INFO."+stream, nil)
					continue
				}
				requireNoRespondersTo(t, clients.Conn, "$JS.API.STREAM.INFO."+stream, nil)
			}
		})
	}
}

func answerOf(t *testing.T, conn *natsgo.Conn, subject string, body []byte) string {
	t.Helper()
	msg, err := conn.Request(subject, body, testwait.UntilGiveUp(t))
	require.NoError(t, err, "no answer to %s", subject)
	return string(msg.Data)
}

func accountStreams(t *testing.T, data []byte) int {
	t.Helper()
	var info struct {
		Streams int `json:"streams"`
		Error   any `json:"error"`
	}
	require.NoError(t, json.Unmarshal(data, &info))
	require.Nil(t, info.Error, "the account info answers an error: %s", data)
	return info.Streams
}

// The records of session moves, on three servers: the accounts of today, the first hold and the
// containment cut, the last two as the declaration renders them. Each client is the one its
// deployment connects: a listener, a webhook listener, an edge listener, Dispatch and the move tool
// through the auth service, a listener host, a webhook listener host and a host as a static user.
// The move tool makes a record where the leader lists none, writes it again on the revision it read,
// is refused on an older one, and reads each store that a move is decided on. Each of the five
// listeners and Dispatch reads the record and its key at the leader. Each of them and the host is
// refused a put of it, and the host each read of it. The move tool is refused a put in each other
// bucket, the delete of a consumer and each way to read a mailbox, and the consumer stays.
//
// NATS checks no client's right to the reply address of its request. So where the accounts stand
// apart, each of the seven also sends a get of a stored value whose reply address is the record's
// key, a direct get, or a stored-message get for the edge listener, which holds no direct get: the
// value comes back into CLIENTS under that subject, and the record is as it was. A client of CLIENTS
// that may publish every subject has its put of the record answered by no responders. The accounts of
// today are one account, where no crossing keeps an answer from the bucket: that is a known limit, and
// no row here claims it is held.
func TestTheRecordsOfMovesAreReadByTheListenersAndWrittenByTheMoveToolAlone(t *testing.T) {
	t.Parallel()
	const (
		bucket   = native.TransfersBucket
		stream   = "KV_" + bucket
		key      = "$KV." + bucket + ".s1"
		topic    = "notifications.agent.p1.s1"
		consumer = "s-s1"
		mailbox  = "notifications.envoy.mailbox.session.s1"
	)
	storedGet := func(subject string) []byte { return []byte(`{"last_by_subj":"` + subject + `"}`) }
	contained := natsLayout(t, natslayout.StepContainment)
	for _, step := range append([]natslayout.Step{natslayout.StepNone}, layoutSteps...) {
		name := string(step)
		if step == natslayout.StepNone {
			name = "accounts-of-today"
		}
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			toolAccount := natslayout.MoveToolAccount
			seeds := map[string]string{
				stream:                                "$KV." + bucket + ".s0",
				bus.Stream:                            topic,
				native.MailboxStream:                  mailbox,
				kvStream(bus.InterestBucket):          "$KV." + bus.InterestBucket + ".s1",
				kvStream(bus.KnownSessionBucket):      "$KV." + bus.KnownSessionBucket + ".s1",
				kvStream(consumernames.SessionBucket): "$KV." + consumernames.SessionBucket + ".s1",
			}
			var sides map[string]*rigStatic
			var added []*rigStatic
			if step == natslayout.StepNone {
				toolAccount = natslayout.SourceGlobal
				admin := adminIn("")
				sides, added = map[string]*rigStatic{}, []*rigStatic{admin}
				for store := range seeds {
					sides[store] = admin
				}
			} else {
				sides, added = storeSides(t, natsLayout(t, step), slices.Sorted(maps.Keys(seeds))...)
			}
			everything := &rigStatic{name: "fixture-clients-everything", account: natslayout.ClientsAccount, grant: natsgrant.Permissions{Publish: []string{">"}, Subscribe: []string{"_INBOX.>", key}}}
			if step != natslayout.StepNone {
				added = append(added, everything)
			}
			r := startStepRig(t, step, nil, "", added...)
			stores := map[string]jetstream.Stream{}
			for store, seed := range seeds {
				admin := static(t, r.s.url, sides[store].name, sides[store].seed)
				subjects := bus.StreamCarriedSubjects()
				if store != bus.Stream {
					subjects = []string{strings.TrimSuffix(strings.TrimSuffix(seed, "s1"), "s0") + ">"}
				}
				stores[store] = createIn(t, admin.Conn, store, subjects...)
				storeOn(t, admin.Conn, seed, "stored "+seed)
			}
			_, err := stores[bus.Stream].CreateOrUpdateConsumer(rigContext(t), jetstream.ConsumerConfig{Durable: consumer, AckPolicy: jetstream.AckExplicitPolicy})
			require.NoError(t, err)

			fromCallout := func(kind string) *rigClient {
				c, err := service(t, r.s.url, kind, "", "")
				require.NoError(t, err, "the auth service refused %s", kind)
				return c
			}
			fromConfig := func(name string) *rigClient { return static(t, r.s.url, name, r.hub.seeds[name]) }
			tool := fromCallout(natsgrant.KindSessionMove)
			require.Equal(t, toolAccount, r.s.account(t, tool.Conn), "the move tool's account")
			host := fromConfig(rigHost)
			readers := map[string]*rigClient{
				"listener":              fromCallout(natsgrant.KindListener),
				"listener-host":         fromConfig(rigListenerHost),
				"webhook-listener":      fromCallout(natsgrant.KindWebhookListener),
				"webhook-listener-host": fromConfig(rigWebhook),
				"edge-listener":         fromCallout(natsgrant.KindEdgeListener),
				"dispatch":              fromCallout(natsgrant.KindDispatch),
			}

			requireValue := func(t *testing.T, c *rigClient, store, subject, value string) {
				t.Helper()
				var got struct {
					Message struct {
						Subject string `json:"subject"`
						Data    []byte `json:"data"`
					} `json:"message"`
				}
				require.NoError(t, json.Unmarshal(requireAPIAnswer(t, c.Conn, "$JS.API.STREAM.MSG.GET."+store, storedGet(subject)).Data, &got))
				require.Equal(t, subject, got.Message.Subject)
				require.Equal(t, value, string(got.Message.Data), "%s", subject)
			}
			api := bus.JetStreamAPI{Requests: tool.Conn}
			put := func(value string) func(ctx context.Context, revision uint64) (uint64, error) {
				return func(ctx context.Context, revision uint64) (uint64, error) {
					ack, err := rigJetStream(t, tool.Conn).Publish(ctx, key, []byte(value), jetstream.WithExpectLastSequencePerSubject(revision))
					if err != nil {
						return 0, err
					}
					return ack.Sequence, nil
				}
			}
			const value = "handed over"
			opened, err := bus.CreateIfAbsent(rigContext(t), api, stream, key, "session-move", put("open"))
			require.NoError(t, err, "the move tool's first write of a record")
			_, err = bus.CreateIfAbsent(rigContext(t), api, stream, key, "session-move", put("again"))
			require.ErrorIs(t, err, bus.ErrSubjectExists)
			read, err := bus.ReadSubject(rigContext(t), api, stream, key, "session-move")
			require.NoError(t, err)
			require.Equal(t, bus.SubjectRead{Listed: true, Seq: opened}, read)
			revision, err := put(value)(rigContext(t), read.Seq)
			require.NoError(t, err, "the move tool's write on the revision it read")
			_, err = put("late")(rigContext(t), opened)
			var refused *jetstream.APIError
			require.ErrorAs(t, err, &refused, "a write on an older revision")
			require.Equal(t, jetstream.JSErrCodeStreamWrongLastSequence, refused.ErrorCode, "a write on an older revision: %v", err)
			requireValue(t, tool, stream, key, value)
			requireKept := func(t *testing.T) {
				t.Helper()
				last, err := stores[stream].GetLastMsgForSubject(rigContext(t), key)
				require.NoError(t, err)
				require.Equal(t, value, string(last.Data), "the record")
				require.Equal(t, revision, last.Sequence, "the record's revision")
			}

			t.Run("move-tool-reads", func(t *testing.T) {
				_, err := bus.ReadSubject(rigContext(t), api, bus.Stream, topic, "session-move")
				require.NoError(t, err, "the last message of a topic")
				requireValue(t, tool, bus.Stream, topic, "stored "+topic)
				requireAPIAnswer(t, tool.Conn, "$JS.API.CONSUMER.INFO."+bus.Stream+"."+consumer, nil)
				for _, name := range []string{consumernames.SessionBucket, bus.InterestBucket, bus.KnownSessionBucket} {
					requireValue(t, tool, kvStream(name), seeds[kvStream(name)], "stored "+seeds[kvStream(name)])
				}
			})
			t.Run("move-tool-refused", func(t *testing.T) {
				for _, a := range contained.Accounts {
					if a.JetStream == nil {
						continue
					}
					for _, store := range a.JetStream.Streams {
						if other, ok := strings.CutPrefix(store, "KV_"); ok && other != bucket {
							requireRefusedPublish(t, tool, "$KV."+other+".s1", tool.NewInbox(), []byte("refused"))
						}
					}
				}
				requireRefusedPublish(t, tool, "$JS.API.CONSUMER.DELETE."+bus.Stream+"."+consumer, tool.NewInbox(), nil)
				require.True(t, consumerExists(t, stores[bus.Stream], consumer), "the consumer is gone")
				for _, read := range []struct {
					subject string
					body    []byte
				}{
					{"$JS.API.STREAM.MSG.GET." + native.MailboxStream, storedGet(mailbox)},
					{"$JS.API.DIRECT.GET." + native.MailboxStream + "." + mailbox, nil},
					{"$JS.API.CONSUMER.CREATE." + native.MailboxStream + ".layout-mailbox", []byte(`{"stream_name":"` + native.MailboxStream + `","config":{"name":"layout-mailbox"}}`)},
				} {
					requireRefusedPublish(t, tool, read.subject, tool.NewInbox(), read.body)
				}
			})

			for name, c := range readers {
				t.Run(name+"-reads", func(t *testing.T) {
					requireValue(t, c, stream, key, value)
					info := requireAPIAnswer(t, c.Conn, "$JS.API.STREAM.INFO."+stream, []byte(`{"subjects_filter":"`+key+`"}`))
					var listed struct {
						State struct {
							Subjects map[string]uint64 `json:"subjects"`
						} `json:"state"`
					}
					require.NoError(t, json.Unmarshal(info.Data, &listed))
					require.Equal(t, stream, streamInfoName(t, info.Data))
					require.Contains(t, listed.State.Subjects, key, "the leader's list of keys")
				})
			}
			t.Run("host-reads-refused", func(t *testing.T) {
				requireRefusedPublish(t, host, "$JS.API.STREAM.MSG.GET."+stream, host.NewInbox(), storedGet(key))
				requireRefusedPublish(t, host, "$JS.API.STREAM.INFO."+stream, host.NewInbox(), nil)
				requireRefusedPublish(t, host, "$JS.API.DIRECT.GET."+stream+"."+key, host.NewInbox(), nil)
			})
			writers := maps.Clone(readers)
			writers["host"] = host
			for name, c := range writers {
				t.Run(name+"-write-refused", func(t *testing.T) {
					requireRefusedPublish(t, c, key, c.NewInbox(), []byte("refused"))
					requireKept(t)
				})
			}
			if step == natslayout.StepNone {
				return
			}

			watcher := static(t, r.s.url, everything.name, everything.seed)
			t.Run("clients-write-crosses-nowhere", func(t *testing.T) {
				requireNoRespondersTo(t, watcher.Conn, key, []byte("refused"))
				requireKept(t)
			})
			answers, err := watcher.SubscribeSync(key)
			require.NoError(t, err)
			require.NoError(t, watcher.Flush())
			known := kvStream(bus.KnownSessionBucket)
			for name, c := range writers {
				t.Run(name+"-answer-aimed-at-the-record", func(t *testing.T) {
					get, body := "$JS.API.DIRECT.GET."+known+"."+seeds[known], []byte(nil)
					if name == "edge-listener" {
						get, body = "$JS.API.STREAM.MSG.GET."+known, storedGet(seeds[known])
					}
					require.NoError(t, c.PublishRequest(get, key, body))
					require.NoError(t, c.Flush())
					msg, err := answers.NextMsg(testwait.UntilGiveUp(t))
					require.NoError(t, err, "no answer to %s; the client's errors: %s", get, c.errs)
					require.Nil(t, apiErrorOf(msg), "%s was answered %s", get, msg.Data)
					requireKept(t)
				})
			}
		})
	}
}

// The catch-up storage account, rendered from the fixture input (catchupInputs): at each step
// CATCHUP_STORE holds no JetStream and catch-up's storage alone, and catch-up's two stores sit in
// JETSTREAM at the first hold and in STORE at the containment cut. A static user in CATCHUP_STORE
// under a grant that allows the input's calls makes each through the account's same-name imports,
// from the account that holds its store: each stored publish and put gets a PubAck that names its
// stream and is stored, each direct get returns the stored value, each info names its stream or
// durable with no error code, each pull for two messages returns both, and each acknowledgement
// takes its message from the durable's num_ack_pending; its $JS.API.INFO is JETSTREAM's. The input
// reads the records of moves and puts none, so that user's put of a record, which its grant allows
// too, is answered by no responders and stored nowhere, while it reads the store side's. A static
// user in SERVING under the same grant gets no responders on each request of the input, so none of
// its publishes or puts gets a PubAck or stores anything, and its acknowledgement, judged while two
// messages are pulled and unacknowledged, leaves num_ack_pending at two.
func TestTheCatchupStoreReachesItsStorageThroughItsImports(t *testing.T) {
	t.Parallel()
	in := catchupInputs(t, nil)
	const records = "KV_" + native.TransfersBucket
	record := "$KV." + native.TransfersBucket + ".k1"
	allow := []string{"$JS.API.INFO", record}
	for _, c := range in.CatchupStorageCalls {
		allow = append(allow, c.Call)
	}
	grant := natsgrant.Permissions{Publish: allow, Subscribe: []string{"_INBOX.>"}}
	requests := []string{strings.TrimSuffix(catchupRequestsFixture, ">") + "r1", strings.TrimSuffix(catchupRequestsFixture, ">") + "r2"}
	publishes := map[string]string{
		"notifications.envoy.catchup.visibility": bus.Stream,
		"notifications.envoy.deadletter.s1.c1":   bus.Stream,
		requests[0]:                              topology.CatchupRequestsStream,
		requests[1]:                              topology.CatchupRequestsStream,
	}
	for _, stream := range catchupBuckets {
		if stream != records {
			publishes["$KV."+strings.TrimPrefix(stream, "KV_")+".k1"] = stream
		}
	}
	for _, step := range layoutSteps {
		t.Run(string(step), func(t *testing.T) {
			t.Parallel()
			l := declaredStep(t, step, in)
			catchupAccount, ok := l.Account(natslayout.CatchupStoreAccount)
			require.True(t, ok, "%s declares no CATCHUP_STORE", step)
			require.Nil(t, catchupAccount.JetStream, "CATCHUP_STORE holds JetStream")
			for _, p := range l.Placements {
				if p.Account == natslayout.CatchupStoreAccount {
					require.Equal(t, natsgrant.KindCatchupStore, p.Kind, "CATCHUP_STORE holds %s/%s", p.Kind, p.User)
				}
			}
			stores := natslayout.JetStreamAccount
			if step == natslayout.StepContainment {
				stores = natslayout.StoreAccount
			}
			for _, stream := range []string{topology.CatchupRequestsStream, "KV_" + topology.SenderBudgetBucket} {
				require.Equal(t, stores, holderOf(t, l, stream), "the holder of %s", stream)
			}

			sides, added := storeSides(t, l, catchupStoreStreams()...)
			catchup := &rigStatic{name: "fixture-catchup-store", account: natslayout.CatchupStoreAccount, grant: grant}
			serving := &rigStatic{name: "fixture-catchup-serving", account: natslayout.ServingAccount, grant: grant}
			r := startStepRig(t, step, &in, "", append(added, catchup, serving)...)
			conns := map[string]*natsgo.Conn{}
			side := func(stream string) *natsgo.Conn {
				admin := sides[stream]
				if conns[admin.name] == nil {
					conns[admin.name] = static(t, r.s.url, admin.name, admin.seed).Conn
				}
				return conns[admin.name]
			}
			streams := map[string]jetstream.Stream{
				native.MailboxStream:           createIn(t, side(native.MailboxStream), native.MailboxStream, mailboxTestFamily),
				bus.Stream:                     createIn(t, side(bus.Stream), bus.Stream, slices.Concat(bus.StreamCarriedSubjects(), catchupFamilies, []string{catchupRetirements})...),
				topology.CatchupRequestsStream: createIn(t, side(topology.CatchupRequestsStream), topology.CatchupRequestsStream, catchupRequestsFixture),
			}
			for _, stream := range catchupBuckets {
				streams[stream] = createIn(t, side(stream), stream, "$KV."+strings.TrimPrefix(stream, "KV_")+".>")
			}
			consumers := map[string]jetstream.Consumer{}
			for _, d := range catchupDurables {
				config := jetstream.ConsumerConfig{Durable: d.name, AckPolicy: jetstream.AckExplicitPolicy}
				if d.stream == bus.Stream {
					config.FilterSubject = catchupRetirements
				}
				consumer, err := rigJetStream(t, side(d.stream)).CreateOrUpdateConsumer(rigContext(t), d.stream, config)
				require.NoError(t, err)
				consumers[d.name] = consumer
			}
			for _, partition := range []string{"p1", "p2"} {
				storeOn(t, side(bus.Stream), strings.TrimSuffix(catchupRetirements, "*")+partition, "retire")
			}
			held := func() map[string]uint64 {
				counts := map[string]uint64{}
				for stream, s := range streams {
					counts[stream] = streamMsgs(t, s)
				}
				return counts
			}
			c := connectStatic(t, r.s.url, catchup)
			sv := connectStatic(t, r.s.url, serving)

			storeOn(t, side(records), record, "stored "+record)
			before := held()
			requireNoRespondersTo(t, c.Conn, record, []byte("catch-up"))
			require.Equal(t, before, held(), "catch-up's put of a record of a move was stored")
			for subject := range publishes {
				requireNoRespondersTo(t, sv.Conn, subject, []byte("serving"))
			}
			for _, call := range in.CatchupStorageCalls {
				if strings.HasPrefix(call.Call, "$JS.API.") {
					requireNoRespondersTo(t, sv.Conn, instance(call.Call), nil)
				}
			}
			require.Equal(t, before, held(), "a SERVING publish or put was stored")

			for subject, stream := range publishes {
				count := streamMsgs(t, streams[stream])
				ack := answerOf(t, c.Conn, subject, []byte("stored "+subject))
				require.Contains(t, ack, `"stream":"`+stream+`"`, "the PubAck of %s", subject)
				require.NotContains(t, ack, `"error"`, "the PubAck of %s", subject)
				require.Equal(t, count+1, streamMsgs(t, streams[stream]), "%s was not stored in %s", subject, stream)
			}
			for _, stream := range catchupBuckets {
				key := "$KV." + strings.TrimPrefix(stream, "KV_") + ".k1"
				require.Equal(t, "stored "+key, answerOf(t, c.Conn, "$JS.API.DIRECT.GET."+stream+"."+key, nil), "the direct get of %s", key)
			}
			for _, stream := range catchupStoreStreams() {
				info := answerOf(t, c.Conn, "$JS.API.STREAM.INFO."+stream, nil)
				require.Contains(t, info, `"name":"`+stream+`"`, "the info of %s", stream)
				require.NotContains(t, info, `"error"`, "the info of %s", stream)
			}
			own := accountStreams(t, []byte(answerOf(t, side(bus.Stream), "$JS.API.INFO", nil)))
			require.Equal(t, own, accountStreams(t, []byte(answerOf(t, c.Conn, "$JS.API.INFO", nil))), "CATCHUP_STORE's account info is not JETSTREAM's")

			for _, d := range catchupDurables {
				consumer := d.stream + "." + d.name
				t.Run(d.name, func(t *testing.T) {
					info := answerOf(t, c.Conn, "$JS.API.CONSUMER.INFO."+consumer, nil)
					require.Contains(t, info, `"name":"`+d.name+`"`, "the info of %s", consumer)
					require.Contains(t, info, `"stream_name":"`+d.stream+`"`, "the info of %s", consumer)
					require.NotContains(t, info, `"error"`, "the info of %s", consumer)

					var pulled []string
					for _, msg := range answered(t, c.Conn, "$JS.API.CONSUMER.MSG.NEXT."+consumer, []byte(`{"batch":2,"expires":5000000000}`)) {
						if strings.HasPrefix(msg.Reply, "$JS.ACK."+consumer+".") {
							pulled = append(pulled, msg.Reply)
						}
					}
					require.Len(t, pulled, 2, "the pull for two messages of %s", consumer)
					pending := func() int {
						info, err := consumers[d.name].Info(rigContext(t))
						require.NoError(t, err)
						return info.NumAckPending
					}
					require.Equal(t, 2, pending(), "%s's num_ack_pending after the pull", consumer)

					for _, reply := range pulled {
						requireNoRespondersTo(t, sv.Conn, reply, []byte("+ACK"))
					}
					require.Equal(t, 2, pending(), "a SERVING acknowledgement changed %s's num_ack_pending", consumer)

					for k, reply := range pulled {
						_, err := c.Request(reply, []byte("+ACK"), testwait.UntilGiveUp(t))
						require.NoError(t, err, "the acknowledgement of %s", reply)
						require.Equal(t, 1-k, pending(), "%s's num_ack_pending after an acknowledgement", consumer)
					}
				})
			}
		})
	}
}
