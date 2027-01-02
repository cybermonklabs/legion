package core_test

import (
	"encoding/json"
	"errors"
	"fmt"
	"log/slog"
	"maps"
	"net"
	"slices"
	"strconv"
	"strings"
	"syscall"
	"testing"
	"time"

	natsserver "github.com/nats-io/nats-server/v2/server"
	natsgo "github.com/nats-io/nats.go"
	"github.com/nats-io/nats.go/jetstream"
	"github.com/stretchr/testify/require"

	"github.com/sjawhar/envoy/clock"
	"github.com/sjawhar/envoy/internal/bus"
	"github.com/sjawhar/envoy/internal/contracts"
	"github.com/sjawhar/envoy/internal/testnats"
	"github.com/sjawhar/envoy/internal/testport"
	"github.com/sjawhar/envoy/internal/testwait"
	"github.com/sjawhar/envoy/listenerwire/native"
	"github.com/sjawhar/envoy/natscensus"
	"github.com/sjawhar/envoy/natsconn"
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
// flow acknowledgements and its commit, a role forward's acknowledgement, and the reads that decide
// what the outbox sends, with the stream state that tells a removed kept copy from a damaged one.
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

	outbox, err := bus.DialReplyPath([]string{r.url}, r.inbox, bus.WithName("dispatch-outbox"),
		bus.WithEnvironment(testnats.SeedOnly(r.seed)))
	require.NoError(t, err)
	t.Cleanup(outbox.Close)
	require.True(t, outbox.Connected(), "the outbox's connection is not confirmed: %+v", outbox.Status())
	window := outbox.WindowUntil(nil)

	items := make([]bus.BatchItem, events)
	for i := range items {
		id := fmt.Sprintf("containment-%03d", i)
		item := contracts.Envelope{
			EventID: id, DedupeKey: id, Source: "dispatch", SourceEventID: id, Topic: topic, Payload: `{}`,
		}
		items[i] = bus.BatchItem{Subject: topic, Item: item, MsgID: bus.StoredMsgID(item)}
	}
	outcome := testwait.Receive(t, "the batch's outcome", window.PublishBatchAsync(rigContext(t), items).Outcome)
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
	cursor := bus.KeptRoleCursorSubject("reviewer")
	written := storeOn(t, r.sides[bus.Stream].Conn, cursor, `{}`)
	read, err := outbox.ReadKeptRoleCursor(ctx, "reviewer")
	require.NoError(t, err)
	require.Equal(t, written, read.Sequence)
	arrives("the kept-lane cursor read's answer", names(cursor))
	side := r.sides[bus.Stream]
	lane, otherLane := bus.KeptRoleSubject("reviewer"), bus.KeptRoleSubject("merger")
	kept := storeOn(t, side.Conn, lane, `{"event_id":"kept"}`)
	storeOn(t, side.Conn, otherLane, `{"event_id":"other"}`)
	removed := storeOn(t, side.Conn, lane, `{"event_id":"removed"}`)
	storeOn(t, side.Conn, otherLane, `{"event_id":"other"}`)
	next, _, err := outbox.NextKeptMessage(ctx, lane, kept, bus.KeptSearch{})
	require.NoError(t, err)
	require.Equal(t, removed, next.Sequence)
	arrives("the kept-lane search's read of the other lane's copy that it crosses", names(otherLane))
	arrives("the kept-lane search's answer", names(lane))
	stream, err := rigJetStream(t, side.Conn).Stream(ctx, bus.Stream)
	require.NoError(t, err)
	require.NoError(t, stream.DeleteMsg(ctx, removed))
	held, err := outbox.StoredMessageAt(ctx, bus.KeptTopicPrefix+">", kept)
	require.NoError(t, err)
	require.Equal(t, kept, held.Sequence)
	require.Equal(t, lane, held.Subject)
	require.JSONEq(t, `{"event_id":"kept"}`, string(held.Data))
	arrives("the kept copy's read by its sequence's answer", names(lane))
	_, err = outbox.StoredMessageAt(ctx, bus.KeptTopicPrefix+">", removed)
	require.ErrorIs(t, err, natsgo.ErrMsgNotFound)
	arrives("the removed copy's read's answer", func(msg *natsgo.Msg) bool {
		var answer struct {
			Error *natsgo.APIError `json:"error"`
		}
		return json.Unmarshal(msg.Data, &answer) == nil && answer.Error != nil && answer.Error.ErrorCode == natsgo.JSErrCodeMessageNotFound
	})
	arrives("the stream state that lists the removed copy", func(msg *natsgo.Msg) bool {
		var info struct {
			State struct {
				Deleted []uint64 `json:"deleted"`
			} `json:"state"`
		}
		return json.Unmarshal(msg.Data, &info) == nil && slices.Contains(info.State.Deleted, removed)
	})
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
	ip := testport.LoopbackIP()
	host := ip.String()
	var ports []int
	var routes []string
	for range 3 {
		port := reservedPort(t, ip)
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

func reservedPort(t *testing.T, ip net.IP) int {
	t.Helper()
	fd, port, err := testport.Reserve(&syscall.SockaddrInet4{Addr: [4]byte(ip.To4())})
	require.NoError(t, err)
	t.Cleanup(func() { require.NoError(t, syscall.Close(fd)) })
	return port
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
	testwait.Until(t, "one JetStream meta leader that every server follows, and that places streams on each", func() (int, bool) {
		leaders, online := 0, 0
		for _, s := range c.servers {
			if !s.srv.JetStreamIsCurrent() {
				return leaders, false
			}
			if s.srv.JetStreamIsLeader() {
				leaders++
				online = len(s.srv.JetStreamClusterPeers())
			}
		}
		return leaders, leaders == 1 && online == len(c.servers)
	})
}

func (c *rigCluster) awaitWhatIsDecided(t *testing.T) {
	t.Helper()
	const meta = "_meta_"
	read := func(s *rigServer) natsserver.RaftzGroup {
		status := s.srv.Raftz(&natsserver.RaftzOptions{GroupFilter: meta})
		require.NotNil(t, status)
		for _, groups := range *status {
			return groups[meta]
		}
		return natsserver.RaftzGroup{}
	}
	var decided uint64
	for _, s := range c.servers {
		decided = max(decided, read(s).Committed)
	}
	require.NotZero(t, decided)
	testwait.Until(t, "each server knows each reader, since one that does not answers a move of the reader's leader with \"not found\"", func() ([]uint64, bool) {
		var done []uint64
		for _, s := range c.servers {
			done = append(done, read(s).Applied)
		}
		return done, slices.Min(done) >= decided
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

func TestTheCatchupStoreReachesItsStorageThroughItsImports(t *testing.T) {
	t.Parallel()
	const moveRecord = "$KV." + native.TransfersBucket + ".k1"
	in := productionInputs(t, nil)
	grant := natsgrant.CatchupStore()
	var storeStreams []string
	for _, call := range in.CatchupStorageCalls {
		if strings.HasPrefix(call.Call, "$JS.API.STREAM.INFO.") {
			storeStreams = append(storeStreams, call.Target)
		}
	}
	require.NotEmpty(t, storeStreams, "catch-up's storage calls read no store's info")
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
			for _, stream := range []string{"KV_" + topology.SessionRecordsBucket} {
				require.Equal(t, stores, holderOf(t, l, stream), "the holder of %s", stream)
			}
			sides, added := storeSides(t, l, append(slices.Clone(storeStreams), kvStream(native.PresenceBucket))...)
			catchup := &rigStatic{name: "fixture-catchup-store", account: natslayout.CatchupStoreAccount, grant: grant}
			serving := &rigStatic{name: "fixture-catchup-serving", account: natslayout.ServingAccount, grant: grant}
			accountProbe := &rigStatic{name: "fixture-catchup-account", account: natslayout.CatchupStoreAccount, grant: natsgrant.Permissions{
				Publish: []string{"$JS.API.INFO", moveRecord}, Subscribe: []string{"_INBOX.>"},
			}}
			clients := everythingIn(natslayout.ClientsAccount)
			r := startStepRig(t, step, &in, "", append(added, catchup, serving, accountProbe, clients)...)
			conns := map[string]*natsgo.Conn{}
			side := func(stream string) *natsgo.Conn {
				admin := sides[stream]
				if conns[admin.name] == nil {
					conns[admin.name] = static(t, r.s.url, admin.name, admin.seed).Conn
				}
				return conns[admin.name]
			}
			streams := map[string]jetstream.Stream{
				native.MailboxStream: createIn(t, side(native.MailboxStream), native.MailboxStream, mailboxTestFamily),
				bus.Stream:           createIn(t, side(bus.Stream), bus.Stream, slices.Concat(bus.StreamCapturableSubjects(), in.CatchupStreamSubjects[bus.Stream])...),
			}
			for _, stream := range append(slices.Clone(storeStreams), kvStream(native.PresenceBucket)) {
				if bucket, ok := strings.CutPrefix(stream, "KV_"); ok {
					streams[stream] = createIn(t, side(stream), stream, "$KV."+bucket+".>")
				}
			}
			samples := map[string]string{}
			for _, stream := range storeStreams {
				subject := "$KV." + strings.TrimPrefix(stream, "KV_") + ".fixture"
				switch stream {
				case bus.Stream:
					subject = "notifications.agent.P1.ses_a"
				case native.MailboxStream:
					subject = native.SessionMailboxPrefix + "ses_a." + strings.Repeat("a1", 32)
				}
				samples[stream] = subject
				storeOn(t, side(stream), subject, "fixture "+stream)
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
			before := held()
			probe := connectStatic(t, r.s.url, accountProbe)
			requireNoRespondersTo(t, probe.Conn, moveRecord, []byte("catch-up"))
			require.Equal(t, before, held(), "catch-up's put of a record of a move was stored")
			for subject := range catchupPublishes {
				requireNoRespondersTo(t, sv.Conn, subject, []byte("serving"))
			}
			for _, call := range in.CatchupStorageCalls {
				if strings.HasPrefix(call.Call, "$JS.API.") {
					requireNoRespondersTo(t, sv.Conn, call.Call, nil)
				}
			}
			require.Equal(t, before, held(), "a SERVING publish or put was stored")
			for subject, stream := range catchupPublishes {
				count := streamMsgs(t, streams[stream])
				ack := answerOf(t, c.Conn, subject, []byte("stored "+subject))
				require.Contains(t, ack, `"stream":"`+stream+`"`, "the PubAck of %s", subject)
				require.NotContains(t, ack, `"error"`, "the PubAck of %s", subject)
				require.Equal(t, count+1, streamMsgs(t, streams[stream]), "%s was not stored in %s", subject, stream)
			}
			for _, stream := range storeStreams {
				info := answerOf(t, c.Conn, "$JS.API.STREAM.INFO."+stream, nil)
				require.Contains(t, info, `"name":"`+stream+`"`, "the info of %s", stream)
				require.NotContains(t, info, `"error"`, "the info of %s", stream)
				body, err := json.Marshal(map[string]string{"last_by_subj": samples[stream]})
				require.NoError(t, err)
				message := answerOf(t, c.Conn, "$JS.API.STREAM.MSG.GET."+stream, body)
				require.Contains(t, message, `"subject":"`+samples[stream]+`"`, "the leader read of %s", stream)
				require.NotContains(t, message, `"error"`, "the leader read of %s", stream)
			}
			const own = "$KV.envoy_presence._read_service"
			require.Equal(t, "stored "+own, answerOf(t, c.Conn, "$JS.API.DIRECT.GET.KV_envoy_presence."+own, nil))
			ownInfo := accountStreams(t, []byte(answerOf(t, side(bus.Stream), "$JS.API.INFO", nil)))
			require.Equal(t, ownInfo, accountStreams(t, []byte(answerOf(t, probe.Conn, "$JS.API.INFO", nil))), "CATCHUP_STORE's account info is not JETSTREAM's")
			requireRefusedPublish(t, c, "$KV.envoy_presence.hold.barrier", "", []byte("refused"))
			requireRefusedPublish(t, c, "$KV.envoy_session_records.hold.barrier", "", []byte("refused"))
			const record = "$KV.envoy_session_records.forged"
			client := connectStatic(t, r.s.url, clients)
			beforeRecords := streamMsgs(t, streams[kvStream(topology.SessionRecordsBucket)])
			requireNoRespondersTo(t, client.Conn, record, []byte("not a session record"))
			require.Equal(t, beforeRecords, streamMsgs(t, streams[kvStream(topology.SessionRecordsBucket)]), "a CLIENTS write entered the session-record store")
			requireReadsOldMail(t, side(native.MailboxStream), c.Conn, samples[native.MailboxStream])
		})
	}
}

func requireReadsOldMail(t *testing.T, admin, store *natsgo.Conn, subject string) {
	t.Helper()
	config := topology.CatchupOldMail().Config
	config.Replicas = 1
	js, err := admin.JetStream()
	require.NoError(t, err)
	_, err = js.AddConsumer(native.MailboxStream, &config)
	require.NoError(t, err)
	storeOn(t, admin, subject, "a second copy")
	const reader = native.MailboxStream + "." + topology.CatchupOldMailDurable
	require.Contains(t, answerOf(t, store, "$JS.API.CONSUMER.INFO."+reader, nil), `"name":"`+topology.CatchupOldMailDurable+`"`)
	require.Contains(t, answerOf(t, store, "$JS.API.CONSUMER.LEADER.STEPDOWN."+reader, []byte(`{"placement":{"preferred":"another"}}`)), "consumer_leader_stepdown_response")
	own := natsconn.NewOwnDeliveries(native.MailboxStream, topology.CatchupOldMailDurable, slog.New(slog.DiscardHandler), clock.Real())
	for range 2 {
		require.NotContains(t, answerOf(t, store, "$JS.API.CONSUMER.RESET."+reader, []byte(`{"seq":1}`)), `"error"`)
		var numbers [][2]uint64
		_, err := bus.PullOwn(t.Context(), store, clock.Real(), own, 2, testwait.UntilGiveUp(t), func(_ *natsgo.Msg, meta *natsgo.MsgMetadata) {
			numbers = append(numbers, [2]uint64{meta.Sequence.Stream, meta.Sequence.Consumer})
		})
		require.NoError(t, err)
		require.Equal(t, [][2]uint64{{1, 1}, {2, 2}}, numbers)
	}
}

// Dispatch's own connection, with a kept-notices stream that lacks Dispatch's durable, at each step:
// the pull is refused, and Dispatch's create of the durable works at first hold, where CLIENTS
// crosses the create to the stream's holder, and answers ErrKeptNoticesDurableUncreatable at
// containment, where the stream is in STORE, which takes no consumer create from CLIENTS: there
// the topology Job makes the durable, and no durable is made.
func TestDispatchMakesItsKeptNoticesDurableAtFirstHoldAndNamesItUncreatableAtContainment(t *testing.T) {
	t.Parallel()
	for _, step := range layoutSteps {
		t.Run(string(step), func(t *testing.T) {
			t.Parallel()
			sides, added := storeSides(t, natsLayout(t, step), topology.KeptNoticesStream)
			r := startStepRig(t, step, nil, "", added...)
			side := static(t, r.s.url, sides[topology.KeptNoticesStream].name, sides[topology.KeptNoticesStream].seed)
			createIn(t, side.Conn, topology.KeptNoticesStream, topology.KeptNoticesSubjects)
			dispatch, err := bus.Connect([]string{r.s.url}, bus.WithEnvironment(testnats.SeedOnly(r.hub.seeds[rigDispatch])), bus.WithStartHangGuard(testwait.UntilGiveUp(t)))
			require.NoError(t, err)
			t.Cleanup(dispatch.Close)
			ctx := rigContext(t)

			_, err = dispatch.TakeKeptNotices(ctx, 1)
			require.ErrorIs(t, err, natsgo.ErrNoResponders, "Dispatch's pull of a durable the stream lacks")
			err = dispatch.EnsureKeptNoticesDurable(ctx)
			state, infoErr := dispatch.CIConsumerInfoOn(ctx, topology.KeptNoticesStream, topology.KeptNoticesDurable)
			require.NoError(t, infoErr)
			if step == natslayout.StepContainment {
				require.ErrorIs(t, err, bus.ErrKeptNoticesDurableUncreatable, "Dispatch's create of its durable at containment")
				require.False(t, state.Exists, "Dispatch made its durable at containment")
				return
			}
			require.NoError(t, err, "Dispatch's create of its durable at %s", step)
			require.True(t, state.Exists, "Dispatch's create at %s left no durable", step)
			_, err = dispatch.TakeKeptNotices(ctx, 1)
			require.NoError(t, err, "Dispatch's pull of the durable it made at %s", step)
		})
	}
}
