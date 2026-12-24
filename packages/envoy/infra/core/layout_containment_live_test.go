package core_test

import (
	"encoding/json"
	"errors"
	"fmt"
	"net"
	"regexp"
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

// awaitMetaLeader waits until one of c's servers leads JetStream's meta group and every one is
// current with it, before which a stream create is refused.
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

// Each reader account reads its store account only, on three servers started from the containment
// render with the fixture context-source rows, whose envoyctx alias in JETSTREAM is the one alias
// a layout declares. In each reader account a test user under exactly natsgrant.JSRead, connected
// with the JetStream reader's inbox prefix, has each of its seven reads (readSubjects) answered
// once with no error. A test user under exactly natsgrant.StepDown, connected with the step-down
// service's inbox prefix, has in READER_JETSTREAM the leader step-down of ENVOY_NOTIFICATIONS,
// replicated on the three servers, and of its durable each succeed and end that group's leadership,
// and from every other reader account draws no responders on each and leaves both leaderships as
// they were. A probe in each reader account under a grant that allows every get draws no responders
// on the stored-message get and on both direct-get forms of its store's stream, each of which the
// store side's own connection reads.
//
// A read's reply aimed elsewhere creates nothing. The JSRead user's read aimed at another
// diagnostic operation, at the alias, at a consumer create, at a purge and at a stream delete each
// draws the server's refusal of that reply subject and is never asked. Its read aimed at a captured
// store subject, at a key of a store account's bucket and at another reader's inbox, which the
// server takes, is answered into the reader's own account alone: an observer there receives the
// first two answers, the reader's own subscription the third, and the other reader's first message
// is the answer to its own later request. After every aim the stream keeps its one message and its
// one consumer, and the key its value. Each aim has its answered twin: the same read on the
// reader's own inbox is answered with its stream's info. Each aim's target acts where an account
// reaches it: the store side's same read aimed at the captured subject is stored and aimed at the
// key changes it, the store side's info of the stream's consumer is answered with that consumer's
// info, JETSTREAM's request on the alias is answered by STORE about the epoch consumer, and the
// store side's consumer create, purge and delete of the stream each act.
//
// No layout can make the aimed rows fail: nats-server v2.15.4 refuses at publish a client's request
// whose reply subject begins with $JS. (client.go:4636-4638, by isReservedReply,
// client.go:4469-4479), and an answer aimed at a subject an account imports does not cross the
// import, as TestEachImportCarriesOnlyItsDeclaredOperation's aimed/imported-key row shows. So these
// rows guard that server behaviour, and the layout's controls are the verifier's refusals of a
// reader import: one mapped onto a captured store subject, one from another store account, and any
// stream import (TestTheVerifierRefuses/reader-import-mapped, /reader-foreign-store and
// /reader-stream-import).
func TestEachReaderAccountReadsItsStoreAccountOnly(t *testing.T) {
	t.Parallel()
	h := newRigHub(t, natslayout.StepContainment)
	in, fixture := productionInputs(t, nil), contextInputs()
	in.ContextSourceServices, in.ContextSourceStreams = fixture.ContextSourceServices, fixture.ContextSourceStreams
	l := h.layout(t, &in)
	stores := l.StoreAccounts()
	capturedOf := func(account string) string { return "layout.read." + strings.ToLower(account) }
	bucketOf := func(account string) string { return "layout_read_" + strings.ToLower(account) }
	keyOf := func(account string) string { return "$KV." + bucketOf(account) + ".aimed" }
	readers := map[string]*rigStatic{}
	steppers := map[string]*rigStatic{}
	probes := map[string]*rigStatic{}
	observers := map[string]*rigStatic{}
	admins := map[string]*rigStatic{}
	var added []*rigStatic
	for _, a := range stores {
		word := strings.ToLower(a.Name)
		reader := natslayout.ReaderAccount(a.Name)
		readers[a.Name] = &rigStatic{name: "layout-reader-" + word, account: reader, grant: natsgrant.JSRead()}
		steppers[a.Name] = &rigStatic{name: "layout-stepdown-" + word, account: reader, grant: natsgrant.StepDown()}
		probes[a.Name] = &rigStatic{name: "layout-get-probe-" + word, account: reader, grant: getProbeGrant}
		observers[a.Name] = &rigStatic{name: "layout-aim-observer-" + word, account: reader,
			grant: natsgrant.Permissions{Publish: []string{"layout.none"}, Subscribe: []string{capturedOf(a.Name), keyOf(a.Name)}}}
		admins[a.Name] = &rigStatic{name: "layout-admin-" + word, account: a.Name, grant: adminGrant}
		added = append(added, readers[a.Name], steppers[a.Name], probes[a.Name], observers[a.Name], admins[a.Name])
	}
	text := withStatic(t, h.text(t, l), added...)
	c := startRigCluster(t, text)
	c.awaitMetaLeader(t)
	h.startCallout(t, c.urls(), "held")
	url := c.servers[0].url
	sides := map[string]*rigClient{}
	streams := map[string]jetstream.Stream{}
	buckets := map[string]jetstream.KeyValue{}
	for _, a := range stores {
		side := static(t, url, admins[a.Name].name, admins[a.Name].seed)
		stream, captured := "LAYOUT_READ_"+a.Name, capturedOf(a.Name)
		sides[a.Name] = side
		streams[a.Name] = createIn(t, side.Conn, stream, captured)
		storeOn(t, side.Conn, captured, "read")
		js := rigJetStream(t, side.Conn)
		_, err := js.CreateOrUpdateConsumer(rigContext(t), stream, jetstream.ConsumerConfig{Durable: "layout-reader", AckPolicy: jetstream.AckExplicitPolicy})
		require.NoError(t, err)
		buckets[a.Name], err = js.CreateKeyValue(rigContext(t), jetstream.KeyValueConfig{Bucket: bucketOf(a.Name), Storage: jetstream.MemoryStorage})
		require.NoError(t, err)
		_, err = buckets[a.Name].PutString(rigContext(t), "aimed", "kept")
		require.NoError(t, err)
	}
	notifications := replicatedNotifications(t, c, natslayout.JetStreamAccount, sides[natslayout.JetStreamAccount].Conn)
	createEpoch(t, sides[natslayout.StoreAccount].Conn)
	for i, a := range stores {
		stream, captured, key := "LAYOUT_READ_"+a.Name, capturedOf(a.Name), keyOf(a.Name)
		side := sides[a.Name]
		reader := static(t, url, readers[a.Name].name, readers[a.Name].seed, natsgo.CustomInboxPrefix(jsReadPrefix))
		stepper := static(t, url, steppers[a.Name].name, steppers[a.Name].seed, natsgo.CustomInboxPrefix(stepDownPrefix))
		probe := static(t, url, probes[a.Name].name, probes[a.Name].seed)
		observer := static(t, url, observers[a.Name].name, observers[a.Name].seed)
		other := stores[(i+1)%len(stores)].Name
		t.Run(strings.ToLower(a.Name), func(t *testing.T) {
			t.Run("reads", func(t *testing.T) {
				subjects := readSubjects(stream)
				answers := answeredEach(t, reader.Conn, subjects)
				for _, subject := range subjects {
					got := answers[subject]
					require.Len(t, got, 1, "%s's %s", a.Name, subject)
					require.Nil(t, apiErrorOf(got[0]), "%s's %s", a.Name, subject)
				}
			})
			t.Run("stepdown", func(t *testing.T) {
				if a.Name == natslayout.JetStreamAccount {
					notifications.stepDown(t, stepper.Conn)
					return
				}
				before := notifications.leaders(t)
				for _, subject := range []string{streamStepDown, consumerStepDown} {
					requireNoRespondersTo(t, stepper.Conn, subject, nil)
				}
				require.Equal(t, before, notifications.leaders(t), "a step-down from %s moved a leader", natslayout.ReaderAccount(a.Name))
			})
			for _, get := range getForms(stream, captured) {
				t.Run(get.name, func(t *testing.T) {
					requireNoRespondersTo(t, probe.Conn, get.subject, get.body)
					require.Equal(t, "read", get.read(t, requireAPIAnswer(t, side.Conn, get.subject, get.body)), "the store side's %s", get.subject)
				})
			}
			t.Run("aimed-replies", func(t *testing.T) {
				info := "$JS.API.STREAM.INFO." + stream
				twin := func(t *testing.T, target string) {
					t.Helper()
					require.Equal(t, stream, streamInfoName(t, requireAPIAnswer(t, reader.Conn, info, nil).Data), "the twin of the read aimed at %s: the same read on the reader's own inbox", target)
				}
				keyEntry := func(t *testing.T) jetstream.KeyValueEntry {
					t.Helper()
					entry, err := buckets[a.Name].Get(rigContext(t), "aimed")
					require.NoError(t, err)
					return entry
				}
				kept := keyEntry(t)
				victim := static(t, url, readers[other].name, readers[other].seed, natsgo.CustomInboxPrefix(jsReadPrefix))
				victimInbox, err := victim.SubscribeSync(jsReadPrefix + ".victim.>")
				require.NoError(t, err)
				require.NoError(t, victim.Flush())
				own, err := reader.SubscribeSync(jsReadPrefix + ".victim.>")
				require.NoError(t, err)
				landed := map[string]*natsgo.Subscription{}
				for _, subject := range []string{captured, key} {
					landed[subject], err = observer.SubscribeSync(subject)
					require.NoError(t, err)
				}
				require.NoError(t, observer.Flush())

				before := reader.LastError()
				for _, target := range []string{captured, key, jsReadPrefix + ".victim.x"} {
					require.NoError(t, reader.PublishRequest(info, target, nil))
				}
				require.NoError(t, reader.Flush())
				require.True(t, reader.LastError() == before, "the server refused a read aimed at a subject it does not reserve: %v", reader.LastError())
				for subject, sub := range landed {
					msg, err := sub.NextMsgWithContext(rigContext(t))
					require.NoError(t, err, "no read aimed at %s was answered into %s", subject, natslayout.ReaderAccount(a.Name))
					require.Equal(t, stream, streamInfoName(t, msg.Data), "the answer aimed at %s", subject)
					twin(t, subject)
				}
				aimed, err := own.NextMsgWithContext(rigContext(t))
				require.NoError(t, err, "the reader's own subscription received no reply aimed at its inbox")
				require.Equal(t, stream, streamInfoName(t, aimed.Data))
				twin(t, aimed.Subject)

				consumerInfo, consumerCreate, purge, del := "$JS.API.CONSUMER.INFO."+stream+".layout-reader", "$JS.API.CONSUMER.CREATE."+stream+".aimed", "$JS.API.STREAM.PURGE."+stream, "$JS.API.STREAM.DELETE."+stream
				for _, target := range []string{consumerInfo, contextInfoRow.Local, consumerCreate, purge, del} {
					requireReplySubjectRefused(t, reader, info, target)
					twin(t, target)
				}

				testwait.Span(t, noAnswer, "what an aimed reply creates comes with no answer, so the test listens for the wait before it reads the stream and the key")
				state, err := streams[a.Name].Info(rigContext(t))
				require.NoError(t, err, "a reply aimed at a stream delete removed %s", stream)
				require.EqualValues(t, 1, state.State.Msgs, "a reply aimed at a captured store subject was stored, or one aimed at a purge purged")
				require.Equal(t, 1, state.State.Consumers, "a reply aimed at a consumer create made one")
				got := keyEntry(t)
				require.Equal(t, kept.Revision(), got.Revision(), "a reply aimed at %s changed the key", key)
				require.Equal(t, "kept", string(got.Value()), "a reply aimed at %s changed the key", key)
				require.NoError(t, victim.PublishRequest("$JS.API.INFO", jsReadPrefix+".victim.fence", nil))
				first, err := victimInbox.NextMsgWithContext(rigContext(t))
				require.NoError(t, err)
				require.Equal(t, jsReadPrefix+".victim.fence", first.Subject, "another reader's inbox received a reply aimed at it")

				require.NoError(t, side.PublishRequest(info, captured, nil))
				require.NoError(t, side.PublishRequest(info, key, nil))
				require.NoError(t, side.Flush())
				testwait.Until(t, "the store side's read aimed at its captured subject stored", func() (uint64, bool) {
					n := streamMsgs(t, streams[a.Name])
					return n, n == 2
				})
				changed := testwait.Until(t, "the store side's read aimed at its key changed the key", func() (jetstream.KeyValueEntry, bool) {
					entry := keyEntry(t)
					return entry, entry.Revision() > kept.Revision()
				})
				require.Equal(t, stream, streamInfoName(t, changed.Value()), "the value the store side's aimed read put on %s", key)
				var consumer struct {
					Stream string `json:"stream_name"`
					Name   string `json:"name"`
				}
				require.NoError(t, json.Unmarshal(requireAPIAnswer(t, side.Conn, consumerInfo, nil).Data, &consumer))
				require.Equal(t, [2]string{stream, "layout-reader"}, [2]string{consumer.Stream, consumer.Name}, "the store side's %s", consumerInfo)
				requireTheExportersAnswer(t, requireAPIAnswer(t, sides[natslayout.JetStreamAccount].Conn, contextInfoRow.Local, nil))
				requireAPIAnswer(t, side.Conn, consumerCreate, []byte(`{"stream_name":"`+stream+`","config":{"durable_name":"aimed","ack_policy":"explicit"}}`))
				require.True(t, consumerExists(t, streams[a.Name], "aimed"), "the store side's %s made no consumer", consumerCreate)
				require.True(t, succeeded(t, requireAPIAnswer(t, side.Conn, purge, nil)), "the store side's %s", purge)
				require.Zero(t, streamMsgs(t, streams[a.Name]), "the store side's %s left a message", purge)
				require.True(t, succeeded(t, requireAPIAnswer(t, side.Conn, del, nil)), "the store side's %s", del)
				_, err = streams[a.Name].Info(rigContext(t))
				require.ErrorIs(t, err, jetstream.ErrStreamNotFound, "the store side's %s left %s", del, stream)
			})
		})
	}
}

// The census reads each of the ten reader accounts on each of three servers started from the
// containment render with the fixture context-source rows, and finds no $JS.API.> import from $SYS
// in any, while JETSTREAM, which holds JetStream, lists that import: the server adds it to each
// account that holds JetStream or imports no $JS.API.INFO. A census waits out each request, so the
// read at start and the read after a reload are two tests.
func TestNoReaderAccountImportsTheSystemAPIRoute(t *testing.T) {
	t.Parallel()
	requireNoReaderSystemAPIRoute(t, false)
}

// TestNoReaderAccountImportsTheSystemAPIRoute's census, after each server reloads its
// configuration.
func TestNoReaderAccountImportsTheSystemAPIRouteAfterAReload(t *testing.T) {
	t.Parallel()
	requireNoReaderSystemAPIRoute(t, true)
}

func requireNoReaderSystemAPIRoute(t *testing.T, reload bool) {
	t.Helper()
	h := newRigHub(t, natslayout.StepContainment)
	in, fixture := productionInputs(t, nil), contextInputs()
	in.ContextSourceServices, in.ContextSourceStreams = fixture.ContextSourceServices, fixture.ContextSourceStreams
	l := h.layout(t, &in)
	text := h.text(t, l)
	c := startRigCluster(t, text)
	h.startCallout(t, c.urls(), "held")
	if reload {
		for _, s := range c.servers {
			s.reload(t, text)
		}
	}
	census, err := service(t, c.servers[0].url, natsgrant.KindOperator, natscred.HoldCensusUser, natsgrant.HoldCensusInbox)
	require.NoError(t, err)
	got := censusOf(t, census, c.names, accountNames(l))
	for _, server := range c.names {
		var readers []string
		jetStreamRouted := false
		for _, g := range got.Accounts {
			switch {
			case g.Server != server:
			case g.Account == natslayout.JetStreamAccount:
				jetStreamRouted = systemAPIRouted(t, g)
			case strings.HasPrefix(g.Account, "READER_"):
				readers = append(readers, g.Account)
				require.False(t, systemAPIRouted(t, g), "%s imports $JS.API.> from %s on %s", g.Account, natslayout.SystemAccount, server)
			}
		}
		require.ElementsMatch(t, readerAccounts, readers, "the reader accounts the census read on %s", server)
		require.True(t, jetStreamRouted, "the census read no $JS.API.> import from %s in %s on %s", natslayout.SystemAccount, natslayout.JetStreamAccount, server)
	}
}

// systemAPIRouted is whether g, a census's graph of one account, imports $JS.API.> from $SYS.
func systemAPIRouted(t *testing.T, g natscensus.AccountGraph) bool {
	t.Helper()
	for _, raw := range g.Imports {
		var imp struct {
			Subject string `json:"subject"`
			Account string `json:"account"`
		}
		require.NoError(t, json.Unmarshal(raw, &imp))
		if imp.Account == natslayout.SystemAccount && imp.Subject == "$JS.API.>" {
			return true
		}
	}
	return false
}

// The inbox prefixes the deployment's JetStream reader and leader step-down service connect with,
// written out by hand.
const (
	jsReadPrefix   = "_INBOX_legion_jsread"
	stepDownPrefix = "_INBOX_envoy_stepdown"
)

// readSubjects are the seven reads of stream that the deployment's JetStream reader sends, one of
// each pattern its grant allows, written out by hand: the account's information, the stream names
// and list, stream's info, its consumer names and list, and the info of its consumer layout-reader.
func readSubjects(stream string) []string {
	return []string{
		"$JS.API.INFO",
		"$JS.API.STREAM.NAMES",
		"$JS.API.STREAM.LIST",
		"$JS.API.STREAM.INFO." + stream,
		"$JS.API.CONSUMER.NAMES." + stream,
		"$JS.API.CONSUMER.LIST." + stream,
		"$JS.API.CONSUMER.INFO." + stream + ".layout-reader",
	}
}

// readerAccounts are the containment cut's reader accounts, one for each of its ten store accounts.
var readerAccounts = []string{"READER_JETSTREAM", "READER_MAILBOXES", "READER_LEGACY", "READER_ROLECLAIMS", "READER_CISTATE",
	"READER_ROLELEASES", "READER_ROLESUCCESSION", "READER_PRESENCE", "READER_REDELIVERY", "READER_STORE"}

// replySubjectViolation is the protocol form of nats-server's refusal of a client's publish whose
// reply subject it reserves, which it drops before any subscriber, an import among them, sees it.
var replySubjectViolation = regexp.MustCompile(`Permissions Violation for Publish with Reply of "([^"]*)"`)

// requireReplySubjectRefused publishes a request on subject from c with reply as its reply
// subject, and requires the server's refusal of that reply subject, read once the flush after it
// returns, as requireNewViolation reads a refused publish.
func requireReplySubjectRefused(t *testing.T, c *rigClient, subject, reply string) {
	t.Helper()
	before := c.LastError()
	require.NoError(t, c.PublishRequest(subject, reply, nil))
	require.NoError(t, c.Flush())
	after := c.LastError()
	m := replySubjectViolation.FindStringSubmatch(fmt.Sprint(after))
	require.True(t, after != before && errors.Is(after, natsgo.ErrPermissionViolation) && m != nil && m[1] == reply,
		"the server sent no refusal of the reply subject %s on %s; the connection's last error: %v", reply, subject, after)
}

// getProbeGrant allows every stored-message get and direct get, so only the probe's account
// refuses one.
var getProbeGrant = natsgrant.Permissions{Publish: []string{"$JS.API.STREAM.MSG.GET.>", "$JS.API.DIRECT.GET.>"}, Subscribe: []string{"_INBOX.>"}}

// getForm is one way to get a stream's first message, stored on its captured subject: the
// stored-message get and the direct get by sequence, and the direct get of a subject's last
// message; read is the message's body as the answer carries it.
type getForm struct {
	name, subject string
	body          []byte
	read          func(t *testing.T, msg *natsgo.Msg) string
}

func getForms(stream, captured string) []getForm {
	direct := func(_ *testing.T, msg *natsgo.Msg) string { return string(msg.Data) }
	stored := func(t *testing.T, msg *natsgo.Msg) string {
		t.Helper()
		var answer struct {
			Message struct {
				Data []byte `json:"data"`
			} `json:"message"`
		}
		require.NoError(t, json.Unmarshal(msg.Data, &answer), "%s", msg.Data)
		return string(answer.Message.Data)
	}
	return []getForm{
		{"msg-get", "$JS.API.STREAM.MSG.GET." + stream, []byte(`{"seq":1}`), stored},
		{"direct-get", "$JS.API.DIRECT.GET." + stream, []byte(`{"seq":1}`), direct},
		{"direct-get-by-subject", "$JS.API.DIRECT.GET." + stream + "." + captured, nil, direct},
	}
}

// stepDownDurable is the durable of ENVOY_NOTIFICATIONS whose leader the consumer step-down moves.
const stepDownDurable = "layout-stepdown"

// The stream and the consumer leader step-down of ENVOY_NOTIFICATIONS, the two requests
// natsgrant.StepDown's service sends.
var (
	streamStepDown   = "$JS.API.STREAM.LEADER.STEPDOWN." + bus.Stream
	consumerStepDown = "$JS.API.CONSUMER.LEADER.STEPDOWN." + bus.Stream + "." + stepDownDurable
)

// leadership is the server that leads a replicated stream's or durable's Raft group and the term
// it leads in. A step-down ends it: the next election starts a later term, on a live server the
// leader hands it to or, where it finds none live, on any server, possibly the same one again.
type leadership struct {
	server string
	term   uint64
}

// replicatedLeaders is ENVOY_NOTIFICATIONS in account, replicated on c's three servers, and its
// durable stepDownDurable, by the names of their Raft groups.
type replicatedLeaders struct {
	c       *rigCluster
	account string
	groups  [2]string
}

// replicatedNotifications creates them on conn, a store-side connection of account, and returns
// them once each is led.
func replicatedNotifications(t *testing.T, c *rigCluster, account string, conn *natsgo.Conn) *replicatedLeaders {
	t.Helper()
	js := rigJetStream(t, conn)
	stream, err := js.CreateStream(rigContext(t), jetstream.StreamConfig{Name: bus.Stream, Subjects: []string{"layout.stepdown"}, Storage: jetstream.MemoryStorage, Replicas: 3})
	require.NoError(t, err)
	consumer, err := js.CreateOrUpdateConsumer(rigContext(t), bus.Stream, jetstream.ConsumerConfig{Durable: stepDownDurable, AckPolicy: jetstream.AckExplicitPolicy})
	require.NoError(t, err)
	streamCluster, consumerCluster := stream.CachedInfo().Cluster, consumer.CachedInfo().Cluster
	require.NotNil(t, streamCluster, "%s is not replicated", bus.Stream)
	require.NotNil(t, consumerCluster, "%s is not replicated", stepDownDurable)
	r := &replicatedLeaders{c: c, account: account, groups: [2]string{streamCluster.RaftGroup, consumerCluster.RaftGroup}}
	r.leaders(t)
	return r
}

// read is each group's leadership as the servers' own Raft views hold it, asked of no server by a
// request, which a server that a step-down has just made a follower can leave unanswered: the one
// server that leads the group, and its term. It is false while no server or more than one leads.
func (r *replicatedLeaders) read() ([2]leadership, bool) {
	var got [2]leadership
	for i, group := range r.groups {
		leaders := 0
		for j, s := range r.c.servers {
			status := s.srv.Raftz(&natsserver.RaftzOptions{AccountFilter: r.account, GroupFilter: group})
			if status == nil {
				continue
			}
			if g, ok := (*status)[r.account][group]; ok && g.State == natsserver.Leader.String() {
				leaders++
				got[i] = leadership{server: r.c.names[j], term: g.Term}
			}
		}
		if leaders != 1 {
			return got, false
		}
	}
	return got, true
}

// leaders waits until the stream and the durable are each led by one server, and returns their
// leaderships.
func (r *replicatedLeaders) leaders(t *testing.T) [2]leadership {
	t.Helper()
	return testwait.Until(t, "ENVOY_NOTIFICATIONS and its durable each led by one server", r.read)
}

// stepDown sends, on conn, the stream's and then the durable's leader step-down, and requires each
// answer to say it succeeded and its group to be led in a later term.
func (r *replicatedLeaders) stepDown(t *testing.T, conn *natsgo.Conn) {
	t.Helper()
	for i, subject := range []string{streamStepDown, consumerStepDown} {
		before := r.leaders(t)
		msg := requireAPIAnswer(t, conn, subject, nil)
		require.True(t, succeeded(t, msg), "%s: %s", subject, msg.Data)
		testwait.Until(t, subject+" started a later term", func() (leadership, bool) {
			got, ok := r.read()
			return got[i], ok && got[i].term > before[i].term
		})
	}
}

// succeeded is the success flag of a JetStream API answer to an operation that has one, such as a
// delete or a step-down.
func succeeded(t *testing.T, msg *natsgo.Msg) bool {
	t.Helper()
	var answer struct {
		Success bool `json:"success"`
	}
	require.NoError(t, json.Unmarshal(msg.Data, &answer), "a JetStream API answer: %s", msg.Data)
	return answer.Success
}

// streamInfoName is the name of the stream whose info data answers.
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

			before := held()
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
