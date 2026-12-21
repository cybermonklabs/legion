package core_test

import (
	"encoding/json"
	"fmt"
	"net"
	"slices"
	"strconv"
	"strings"
	"testing"
	"time"

	natsgo "github.com/nats-io/nats.go"
	"github.com/nats-io/nats.go/jetstream"
	"github.com/stretchr/testify/require"

	"github.com/sjawhar/envoy/internal/bus"
	"github.com/sjawhar/envoy/internal/testport"
	"github.com/sjawhar/envoy/internal/testwait"
	"github.com/sjawhar/envoy/listenerwire/native"
	"github.com/sjawhar/envoy/natscensus"
	"github.com/sjawhar/envoy/natscred"
	"github.com/sjawhar/envoy/natsgrant"
	"github.com/sjawhar/envoy/natslayout"
	"github.com/sjawhar/envoy/topology"
)

// The containment render's Dispatch grant keeps main's _INBOX.> subscribe, and a Dispatch client's
// request through the cut's crossing gets its reply there.
func TestTheContainmentRenderKeepsDispatchsInboxSubscribe(t *testing.T) {
	t.Parallel()
	l := natsLayout(t, natslayout.StepContainment)
	sides, added := storeSides(t, l, bus.Stream)
	r := startStepRig(t, natslayout.StepContainment, nil, nil, "", added...)
	text := r.hub.text(t, r.l)
	_, rendered, ok := strings.Cut(text, "# "+rigDispatch+"\n")
	require.True(t, ok)
	line, _, _ := strings.Cut(rendered, "\n")
	require.Contains(t, line, `"subscribe": {"allow": ["_INBOX.>"`, "the containment render's Dispatch grant lost main's _INBOX.> subscribe")
	side := static(t, r.s.url, sides[bus.Stream].name, sides[bus.Stream].seed)
	createIn(t, side.Conn, bus.Stream, bus.StreamCarriedSubjects()...)
	dispatch := static(t, r.s.url, rigDispatch, r.hub.seeds[rigDispatch])
	require.Equal(t, natslayout.ClientsAccount, r.s.account(t, dispatch.Conn))
	got := answers(t, dispatch.Conn, "$JS.API.STREAM.INFO."+bus.Stream, nil)
	require.Len(t, got, 1, "Dispatch's request got no reply on its inbox")
	require.Contains(t, string(got[0].Data), `"config"`)
}

// Each store account's operator user, admitted in a hold, completes its own account's held
// operations and reaches no other account: in each store account a canary stream sits, the
// account's operator user lists its own account's streams, and its delete of the next store
// account's canary changes nothing there.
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
	r := startStepRig(t, natslayout.StepContainment, nil, nil, "held", added...)
	canaries := map[string]func() uint64{}
	for _, a := range stores {
		side := static(t, r.s.url, admins[a.Name].name, admins[a.Name].seed)
		canary := createIn(t, side.Conn, "LAYOUT_CANARY_"+a.Name, "layout.canary."+strings.ToLower(a.Name))
		storeOn(t, side.Conn, "layout.canary."+strings.ToLower(a.Name), "canary")
		canaries[a.Name] = func() uint64 { return streamMsgs(t, canary) }
	}
	for i, a := range stores {
		foreign := stores[(i+1)%len(stores)].Name
		t.Run(strings.ToLower(a.Name), func(t *testing.T) {
			c, err := operatorUserIn(t, r.s.url, a.Name)
			require.NoError(t, err)
			require.Equal(t, a.Name, r.s.account(t, c.Conn))
			names := answers(t, c.Conn, "$JS.API.STREAM.NAMES", nil)
			require.Len(t, names, 1)
			require.Contains(t, string(names[0].Data), "LAYOUT_CANARY_"+a.Name)
			_ = answers(t, c.Conn, "$JS.API.STREAM.DELETE.LAYOUT_CANARY_"+foreign, nil)
			require.EqualValues(t, 1, canaries[foreign](), "%s's operator user changed %s's canary", a.Name, foreign)
		})
	}
}

// rigCluster is three servers in this process, each started from the same render and routed to
// the others, with JetStream clustered across them.
type rigCluster struct {
	names   []string
	servers []*rigServer
}

// startRigCluster starts three servers from text, each with routes to all three, itself included,
// which nats-server skips: clustered JetStream refuses to start a server with no configured route
// (jetstream_cluster.go enableJetStreamClustering), so the first member needs the others' too.
func startRigCluster(t *testing.T, text string) *rigCluster {
	t.Helper()
	c := &rigCluster{}
	host := testport.LoopbackIP().String()
	var ports []int
	var routes []string
	for range 3 {
		port := freePort(t, host)
		ports = append(ports, port)
		routes = append(routes, strconv.Quote("nats-route://"+net.JoinHostPort(host, strconv.Itoa(port))))
	}
	for i, port := range ports {
		name := "layout-n" + strconv.Itoa(i+1)
		block := fmt.Sprintf("cluster {\n  name: layout\n  listen: %q\n  no_advertise: true\n  routes: [%s]\n}\n", net.JoinHostPort(host, strconv.Itoa(port)), strings.Join(routes, ", "))
		c.names = append(c.names, name)
		c.servers = append(c.servers, startRigServer(t, name, block, text))
	}
	testwait.Until(t, "every server routed to both others", func() (string, bool) {
		var counts []string
		for _, s := range c.servers {
			counts = append(counts, strconv.Itoa(s.srv.NumRoutes()))
		}
		for _, s := range c.servers {
			if s.srv.NumRoutes() < 2 {
				return strings.Join(counts, ","), false
			}
		}
		return strings.Join(counts, ","), true
	})
	return c
}

// freePort is a port on host no listener holds now.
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

// censusOf reads the census on census, a hold census connection, of c's servers and accounts.
func censusOf(t *testing.T, census *rigClient, servers, accounts []string) natscensus.Census {
	t.Helper()
	got, err := natscensus.Read(rigContext(t), census.Conn, natscensus.Options{Servers: servers, Accounts: accounts, Wait: 250 * time.Millisecond})
	require.NoError(t, err)
	return got
}

// connectionOf is the census's record of the connection conn's server holds as cid.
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

// accountNames are l's declared accounts.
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
	require.Len(t, answers(t, census.Conn, kick, []byte(`{"cid":`+strconv.FormatUint(cid, 10)+`}`)), 1, "the KICK was not answered")
	testwait.Until(t, "the kicked connection closed", func() (bool, bool) { return sacrifice.IsClosed(), sacrifice.IsClosed() })

	t.Run("kick-outside-hold", func(t *testing.T) {
		ldm := strings.Replace(natsgrant.HoldCensusKick, ".KICK", ".LDM", 1)
		ldm = strings.Replace(ldm, "*", c.servers[0].srv.ID(), 1)
		require.NoError(t, census.Publish(ldm, nil))
		census.errs.requireViolation(t, "Publish", ldm)
		callout.stop(t)
		released := h.startCallout(t, c.urls(), "released")
		defer released.stop(t)
		_, err := service(t, c.servers[0].url, natsgrant.KindOperator, natscred.HoldCensusUser, natsgrant.HoldCensusInbox)
		require.Error(t, err, "the census user was admitted released")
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

// The census reads the release's default render on three servers, held, with Cipher's real
// decisions: a static listener connection and a callout-admitted service connection come back in
// $G, the static one's authorized user its nkey public key and the service's its entry's name, and
// a session admitted through calloutd's introspection comes back in its placed account as
// session/<sid>; the census user in $SYS reads them.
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
	static := connectionOf(t, got, c.names[1], listener)
	require.Equal(t, natslayout.SourceGlobal, static.Account)
	require.Equal(t, keyOf(t, h, rigListener), static.AuthorizedUser)
	svc := connectionOf(t, got, c.names[2], jsread)
	require.Equal(t, natslayout.SourceGlobal, svc.Account)
	require.Equal(t, natsgrant.KindJSRead+"/"+rigAccountOf(natsgrant.KindJSRead), svc.AuthorizedUser)
	s := connectionOf(t, got, c.names[0], session)
	require.Equal(t, natslayout.SourceGlobal, s.Account)
	require.Equal(t, "session/s1", s.AuthorizedUser)
}

// keyOf is the public key of the rig's static user name.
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

// Each reader account reads its store account only, under natsgrant.JSRead and, in JETSTREAM's,
// natsgrant.StepDown, one test user per reader account: each of the seven read patterns is
// answered with its own store account's streams, the two step-down patterns are answered in
// READER_JETSTREAM alone and get no answer from every other reader, an unexposed stored-message get
// gets none, and a read's reply aimed at a captured store subject, at another operation (a stream
// delete, a consumer create), at an imported read and at another reader's inbox creates nothing:
// the stream keeps its one message and its one consumer, and the other reader receives nothing.
// The census, at start and after a reload, finds no $JS.API.> import from $SYS in any reader
// account.
func TestEachReaderAccountReadsItsStoreAccountOnly(t *testing.T) {
	t.Parallel()
	h := newRigHub(t, natslayout.StepContainment)
	l := h.layout(t, nil)
	stores := l.StoreAccounts()
	readers := map[string]*rigStatic{}
	admins := map[string]*rigStatic{}
	var added []*rigStatic
	for _, a := range stores {
		grant := natsgrant.JSRead()
		grant.Publish = append(grant.Publish, natsgrant.StepDown().Publish...)
		readers[a.Name] = &rigStatic{name: "layout-reader-" + strings.ToLower(a.Name), account: natslayout.ReaderAccount(a.Name), grant: natsgrant.Permissions{Publish: grant.Publish, Subscribe: []string{"_INBOX.>"}}}
		admins[a.Name] = &rigStatic{name: "layout-admin-" + strings.ToLower(a.Name), account: a.Name, grant: adminGrant}
		added = append(added, readers[a.Name], admins[a.Name])
	}
	text := withStatic(t, h.text(t, l), added...)
	s := startRigServer(t, "layout-containment", "", text)
	h.startCallout(t, []string{s.url}, "held")
	streams := map[string]jetstream.Stream{}
	for _, a := range stores {
		side := static(t, s.url, admins[a.Name].name, admins[a.Name].seed)
		stream := "LAYOUT_READ_" + a.Name
		streams[a.Name] = createIn(t, side.Conn, stream, "layout.read."+strings.ToLower(a.Name))
		storeOn(t, side.Conn, "layout.read."+strings.ToLower(a.Name), "read")
		_, err := rigJetStream(t, side.Conn).CreateOrUpdateConsumer(rigContext(t), stream, jetstream.ConsumerConfig{Durable: "layout-reader", AckPolicy: jetstream.AckExplicitPolicy})
		require.NoError(t, err)
	}
	for i, a := range stores {
		stream := "LAYOUT_READ_" + a.Name
		c := static(t, s.url, readers[a.Name].name, readers[a.Name].seed)
		other := stores[(i+1)%len(stores)].Name
		t.Run(strings.ToLower(a.Name), func(t *testing.T) {
			for _, pattern := range natsgrant.JSRead().Publish {
				subject := strings.Replace(strings.Replace(pattern, "*", stream, 1), "*", "layout-reader", 1)
				got := answers(t, c.Conn, subject, nil)
				require.Len(t, got, 1, "%s's %s", a.Name, subject)
				require.NotContains(t, string(got[0].Data), `"error"`, "%s's %s", a.Name, subject)
			}
			for _, pattern := range natsgrant.StepDown().Publish {
				subject := strings.Replace(strings.Replace(pattern, "*", bus.Stream, 1), "*", "layout-reader", 1)
				if a.Name == natslayout.JetStreamAccount {
					require.NotEmpty(t, answers(t, c.Conn, subject, nil), "READER_JETSTREAM's %s", subject)
					continue
				}
				requireNoAnswer(t, c.Conn, subject, nil)
			}
			requireNoAnswer(t, c.Conn, "$JS.API.STREAM.MSG.GET."+stream, []byte(`{"seq":1}`))

			victim := static(t, s.url, readers[other].name, readers[other].seed)
			victimInbox, err := victim.SubscribeSync("_INBOX.victim.>")
			require.NoError(t, err)
			require.NoError(t, victim.Flush())
			for _, target := range []string{"layout.read." + strings.ToLower(a.Name), "$JS.API.STREAM.DELETE." + stream, "$JS.API.CONSUMER.CREATE." + stream + ".aimed", "$JS.API.STREAM.INFO." + stream, "_INBOX.victim.x"} {
				require.NoError(t, c.PublishRequest("$JS.API.STREAM.INFO."+stream, target, nil))
			}
			require.NoError(t, c.Flush())
			testwait.Span(t, noAnswer, "what an aimed reply creates comes with no answer, so the test listens for the wait before it reads the stream")
			info, err := streams[a.Name].Info(rigContext(t))
			require.NoError(t, err, "a reply aimed at a stream delete removed %s", stream)
			require.EqualValues(t, 1, info.State.Msgs, "a reply aimed at a captured store subject was stored")
			require.Equal(t, 1, info.State.Consumers, "a reply aimed at a consumer create made one")
			_, err = victimInbox.NextMsg(time.Millisecond)
			require.ErrorIs(t, err, natsgo.ErrTimeout, "another reader's inbox received a reply aimed at it")
		})
	}
	census, err := service(t, s.url, natsgrant.KindOperator, natscred.HoldCensusUser, natsgrant.HoldCensusInbox)
	require.NoError(t, err)
	readerImports := func(t *testing.T) {
		t.Helper()
		got := censusOf(t, census, []string{"layout-containment"}, accountNames(l))
		for _, g := range got.Accounts {
			if !strings.HasPrefix(g.Account, "READER_") {
				continue
			}
			for _, raw := range g.Imports {
				var imp struct {
					Subject string `json:"subject"`
					Account string `json:"account"`
				}
				require.NoError(t, json.Unmarshal(raw, &imp))
				require.False(t, imp.Account == natslayout.SystemAccount && imp.Subject == "$JS.API.>", "%s imports $JS.API.> from $SYS", g.Account)
			}
		}
	}
	readerImports(t)
	s.reload(t, text)
	readerImports(t)
}

// The intake account: at each step INTAKE holds no JetStream, and a static user there under the
// receiver's grant (natsgrant.IntakeReceiver) has each of its stored publishes, a GitHub delivery, a
// Slack delivery, a body chunk and a body metadata record, stored with its PubAck, and its
// STREAM.INFO, CONSUMER.INFO, STREAM.MSG.GET and STREAM.PURGE requests answered, through INTAKE's
// same-name imports; its publish of the deliveries' fence, which its grant allows, stores nothing.
// A client allowed every subject stores none of those publishes from CLIENTS, from fan-out's
// account, or at the containment cut from LEGACY, a store account that holds neither store: the
// exports reach INTAKE alone. CLIENTS gets no answer to the stores' infos at the containment cut;
// at the first hold its whole-API import from JETSTREAM still answers them, which the test records
// as such, and only a client's own grant refuses there.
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
			r := startStepRig(t, step, nil, nil, "", slices.Concat(added, []*rigStatic{receiver}, others)...)
			side := static(t, r.s.url, sides[deliveries].name, sides[deliveries].seed)
			createIn(t, side.Conn, deliveries, bus.IntakeDeliverySubjects+".github.>", bus.IntakeDeliverySubjects+".slack.>", bus.IntakeDeliveryFenceSubject)
			createIn(t, side.Conn, bodies, "$O."+bus.IntakeBodiesBucket+".C.>", "$O."+bus.IntakeBodiesBucket+".M.>")
			for _, durable := range []string{bus.IntakeGitHubDurable, bus.IntakeSlackDurable} {
				_, err := rigJetStream(t, side.Conn).CreateOrUpdateConsumer(rigContext(t), deliveries, jetstream.ConsumerConfig{Durable: durable, AckPolicy: jetstream.AckExplicitPolicy})
				require.NoError(t, err)
			}
			intake := connectStatic(t, r.s.url, receiver)
			for _, subject := range publishes {
				require.True(t, stored(t, intake.Conn, subject), "the receiver's publish of %s was not stored", subject)
			}
			require.False(t, stored(t, intake.Conn, bus.IntakeDeliveryFenceSubject), "the receiver's publish of the deliveries' fence was stored")
			for _, request := range []struct{ subject, body string }{
				{"$JS.API.STREAM.INFO." + deliveries, ""},
				{"$JS.API.CONSUMER.INFO." + deliveries + "." + bus.IntakeGitHubDurable, ""},
				{"$JS.API.CONSUMER.INFO." + deliveries + "." + bus.IntakeSlackDurable, ""},
				{"$JS.API.STREAM.INFO." + bodies, ""},
				{"$JS.API.STREAM.MSG.GET." + bodies, `{"last_by_subj":"` + metadata + `"}`},
				{"$JS.API.STREAM.PURGE." + bodies, `{"filter":"` + metadata + `"}`},
			} {
				got := answers(t, intake.Conn, request.subject, []byte(request.body))
				require.Len(t, got, 1, "the receiver's %s", request.subject)
				require.NotContains(t, string(got[0].Data), `"error"`, "the receiver's %s", request.subject)
			}
			for _, other := range others {
				c := static(t, r.s.url, other.name, other.seed)
				for _, subject := range publishes {
					require.False(t, stored(t, c.Conn, subject), "a %s publish of %s was stored", other.account, subject)
				}
			}
			clients := static(t, r.s.url, others[0].name, others[0].seed)
			for _, stream := range []string{deliveries, bodies} {
				want := 0
				if step == natslayout.StepFirstHold {
					want = 1
				}
				require.Len(t, answers(t, clients.Conn, "$JS.API.STREAM.INFO."+stream, nil), want, "a CLIENTS info of %s", stream)
			}
		})
	}
}

// requireNoResponders requires conn's request on subject with body to be refused with no
// responders: no import of conn's account carries it.
func requireNoResponders(t *testing.T, conn *natsgo.Conn, subject string, body []byte) {
	t.Helper()
	_, err := conn.Request(subject, body, testwait.UntilGiveUp(t))
	require.ErrorIs(t, err, natsgo.ErrNoResponders, "%s", subject)
}

// answerOf is the first answer to conn's request on subject with body, which the test requires.
func answerOf(t *testing.T, conn *natsgo.Conn, subject string, body []byte) string {
	t.Helper()
	msg, err := conn.Request(subject, body, testwait.UntilGiveUp(t))
	require.NoError(t, err, "no answer to %s", subject)
	return string(msg.Data)
}

// accountStreams is the stream count of the account info answer data holds.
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

// The catch-up storage account, rendered from the fixture input (catchupInputs): at each step
// CATCHUP_STORE holds no JetStream and catch-up's storage alone, and catch-up's three stores sit in
// JETSTREAM at the first hold and in STORE at the containment cut. A static user in CATCHUP_STORE
// under a grant that allows the input's calls makes each through the account's same-name imports,
// from the account that holds its store: each stored publish and put gets a PubAck that names its
// stream and is stored, each direct get returns the stored value, each info names its stream or
// durable with no error code, each pull for two messages returns both, and each acknowledgement
// takes its message from the durable's num_ack_pending; its $JS.API.INFO is JETSTREAM's. A static
// user in SERVING under the same grant gets no responders on each request of the input, so none of
// its publishes or puts gets a PubAck or stores anything, and its acknowledgement, judged while two
// messages are pulled and unacknowledged, leaves num_ack_pending at two.
func TestTheCatchupStoreReachesItsStorageThroughItsImports(t *testing.T) {
	t.Parallel()
	in := catchupInputs(t, nil)
	allow := []string{"$JS.API.INFO"}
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
		publishes["$KV."+strings.TrimPrefix(stream, "KV_")+".k1"] = stream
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
			for _, stream := range []string{topology.CatchupRequestsStream, "KV_" + native.TransfersBucket, "KV_" + topology.SenderBudgetBucket} {
				require.Equal(t, stores, holderOf(t, l, stream), "the holder of %s", stream)
			}

			sides, added := storeSides(t, l, catchupStoreStreams()...)
			catchup := &rigStatic{name: "fixture-catchup-store", account: natslayout.CatchupStoreAccount, grant: grant}
			serving := &rigStatic{name: "fixture-catchup-serving", account: natslayout.ServingAccount, grant: grant}
			r := startStepRig(t, step, &in, nil, "", append(added, catchup, serving)...)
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

			before := held()
			for subject := range publishes {
				requireNoResponders(t, sv.Conn, subject, []byte("serving"))
			}
			for _, call := range in.CatchupStorageCalls {
				if strings.HasPrefix(call.Call, "$JS.API.") {
					requireNoResponders(t, sv.Conn, instance(call.Call), nil)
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
					for _, msg := range answers(t, c.Conn, "$JS.API.CONSUMER.MSG.NEXT."+consumer, []byte(`{"batch":2,"expires":5000000000}`)) {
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

					requireNoResponders(t, sv.Conn, pulled[0], []byte("+ACK"))
					require.NoError(t, sv.Publish(pulled[1], []byte("+ACK")))
					require.NoError(t, sv.Flush())
					testwait.Span(t, noAnswer, "an acknowledgement that crosses nowhere changes nothing, so the test listens for the wait before it reads the durable")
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
