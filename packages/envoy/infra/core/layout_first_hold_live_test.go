package core_test

import (
	"strings"
	"testing"
	"time"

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

// stored reports whether conn's JetStream publish of subject is acknowledged: a crossing carried
// it into a stream that captures it.
func stored(t *testing.T, conn *natsgo.Conn, subject string) bool {
	t.Helper()
	got := answers(t, conn, subject, []byte("published"))
	for _, msg := range got {
		if strings.Contains(string(msg.Data), `"stream"`) && !strings.Contains(string(msg.Data), `"error"`) {
			return true
		}
	}
	return false
}

// lands reports whether conn's publish of subject reaches the store account watcher sits in:
// stored when a stream of the test captures subject, else delivered to watcher, as the private
// wake lane is, which no stream captures yet (bus.PrivateLegionWakeSubjects).
func lands(t *testing.T, conn, watcher *natsgo.Conn, subject string) bool {
	t.Helper()
	if bus.StreamCaptures(subject) || natsserver.SubjectMatchesFilter(subject, mailboxTestFamily) {
		return stored(t, conn, subject)
	}
	sub, err := watcher.SubscribeSync(subject)
	require.NoError(t, err)
	defer func() { require.NoError(t, sub.Unsubscribe()) }()
	require.NoError(t, watcher.Flush())
	require.NoError(t, conn.Publish(subject, []byte("published")))
	require.NoError(t, conn.Flush())
	_, err = sub.NextMsg(noAnswer)
	return err == nil
}

// imports reports whether account of l imports a service from from that subject lies under.
func imports(l natslayout.Layout, account, from, subject string) bool {
	a, ok := l.Account(account)
	if !ok {
		return false
	}
	for _, i := range a.ServiceImports {
		if i.From == from && natsserver.SubjectMatchesFilter(subject, i.LocalSubject()) {
			return true
		}
	}
	return false
}

// At the first hold today's operations work through CLIENTS: the listener's, Dispatch's, the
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
	r := startStepRig(t, natslayout.StepFirstHold, nil, nil, "released", append(added, responderUser, requesterUser)...)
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

// Each closed-list family and each census legion lane still lands at the first hold: a client of
// CLIENTS publishes one subject of each and the notification stream stores it. kept-lane: a
// listener-grant client's kept expiry notice is stored and a Dispatch-grant client reads it back;
// legion-lane: a legion lane's message lands in JETSTREAM; undeclared-legion-lane: a subject under
// notifications.legion. that is no lane, which the stream captures, is not stored, since the lanes
// cross one by one.
func TestEveryClosedListFamilyAndLegionLaneStillLands(t *testing.T) {
	t.Parallel()
	writer := &rigStatic{name: "fixture-clients-writer", account: natslayout.ClientsAccount, grant: natsgrant.Permissions{Publish: []string{"notifications.>"}, Subscribe: []string{"_INBOX.>"}}}
	sides, added := storeSides(t, natsLayout(t, natslayout.StepFirstHold), bus.Stream)
	r := startStepRig(t, natslayout.StepFirstHold, nil, nil, "", append(added, writer)...)
	side := static(t, r.s.url, sides[bus.Stream].name, sides[bus.Stream].seed)
	createIn(t, side.Conn, bus.Stream, bus.StreamCarriedSubjects()...)
	c := static(t, r.s.url, writer.name, writer.seed)
	for _, family := range append(reviewed.ClosedCrossings(), reviewed.LegionLanes()...) {
		t.Run(family, func(t *testing.T) {
			require.True(t, stored(t, c.Conn, instance(family)), "%s did not land", family)
		})
	}
	t.Run("kept-lane", func(t *testing.T) {
		listener := static(t, r.s.url, rigListener, r.hub.seeds[rigListener])
		subject := bus.KeptExpiredSubjectPrefix + "p1.s1"
		require.True(t, stored(t, listener.Conn, subject), "the listener's kept expiry notice did not land")
		dispatch := static(t, r.s.url, rigDispatch, r.hub.seeds[rigDispatch])
		got := answers(t, dispatch.Conn, "$JS.API.STREAM.MSG.GET."+bus.Stream, []byte(`{"last_by_subj":"`+subject+`"}`))
		require.Len(t, got, 1)
		require.Contains(t, string(got[0].Data), subject)
	})
	t.Run("legion-lane", func(t *testing.T) {
		require.True(t, stored(t, c.Conn, instance(reviewed.LegionLanes()[0])), "a legion lane did not land in JETSTREAM")
	})
	t.Run("undeclared-legion-lane", func(t *testing.T) {
		require.False(t, stored(t, c.Conn, "notifications.legion.p1.undeclared"), "a legion subject that is no lane landed in JETSTREAM")
	})
}

// natsLayout is step's production declaration.
func natsLayout(t *testing.T, step natslayout.Step) natslayout.Layout {
	t.Helper()
	return declaredStep(t, step, productionInputs(t, nil))
}

// Each family's named writer publishes from its own account, and everyone else is refused: for
// each family of the reviewed table, a client of CLIENTS allowed every subject has its publish of
// the family land exactly when the family's writers sit in CLIENTS at the first hold, and a
// fixture writer of the family in its own account has it land exactly when that account's
// crossings carry it. A family a stream captures lands when it is stored; one no stream captures
// yet lands when a subscriber of the holder receives it.
func TestEachFamilysNamedWriterPublishesAndOthersAreRefused(t *testing.T) {
	t.Parallel()
	step := natslayout.StepFirstHold
	l := natsLayout(t, step)
	holder := holderOf(t, l, bus.Stream)
	sides, added := storeSides(t, l, bus.Stream, native.MailboxStream)
	everything := &rigStatic{name: "fixture-clients-everything", account: natslayout.ClientsAccount, grant: natsgrant.Permissions{Publish: []string{">"}, Subscribe: []string{"_INBOX.>"}}}
	watcher := &rigStatic{name: "fixture-store-watcher", account: holder, grant: natsgrant.Permissions{Publish: []string{"_INBOX.>"}, Subscribe: []string{">"}}}
	writers := map[string]*rigStatic{}
	for _, id := range []string{reviewed.IdentityFanout, reviewed.IdentityRoleStorage, reviewed.IdentityCatchupStore} {
		account := map[string]string{reviewed.IdentityFanout: natslayout.FanoutAccount, reviewed.IdentityRoleStorage: natslayout.RoleAccount, reviewed.IdentityCatchupStore: natslayout.CatchupStoreAccount}[id]
		writers[id] = fixture(id, account)
		added = append(added, writers[id])
	}
	r := startStepRig(t, step, nil, nil, "", append(added, everything, watcher)...)
	side := static(t, r.s.url, sides[bus.Stream].name, sides[bus.Stream].seed)
	createIn(t, side.Conn, bus.Stream, bus.StreamCarriedSubjects()...)
	createIn(t, side.Conn, native.MailboxStream, mailboxTestFamily)
	clients := static(t, r.s.url, everything.name, everything.seed)
	watching := static(t, r.s.url, watcher.name, watcher.seed)
	for _, f := range reviewed.Families() {
		subject := instance(f.Pattern)
		t.Run(f.Pattern+"/clients", func(t *testing.T) {
			want := slicesContains(f.WriterAccounts[string(step)], natslayout.ClientsAccount) && imports(l, natslayout.ClientsAccount, holder, subject)
			require.Equal(t, want, lands(t, clients.Conn, watching.Conn, subject), "a CLIENTS publish of %s", subject)
		})
		for id, w := range writers {
			if !slicesContains(f.Writers, id) || !slicesContains(w.grant.Publish, f.Pattern) {
				continue
			}
			t.Run(f.Pattern+"/"+id, func(t *testing.T) {
				want := imports(l, w.account, holder, subject)
				require.Equal(t, want, lands(t, connectStatic(t, r.s.url, w).Conn, watching.Conn, subject), "%s's publish of %s", id, subject)
			})
		}
	}
}

// No answer of a request from CLIENTS lands on a protected family or a barrier: under the
// non-writer grant the planned cuts leave at the first hold, which holds no stream or consumer
// create, a direct get, a stored-message get, a stream info, a no_wait pull, an acknowledgement and
// a snapshot each aimed at the visibility subject, a barrier, a kept session and a kept daemon
// subject and a project's agent input, and a stream create whose republish or whose sources'
// transform names one, and a push consumer whose delivery subject is one, store nothing.
func TestNoAnswerFromCLIENTSLandsOnAProtectedFamily(t *testing.T) {
	t.Parallel()
	step := natslayout.StepFirstHold
	grant := reviewed.CutWriters(string(step))[reviewed.Occupant{Kind: natslayout.KindStatic, User: reviewed.IdentityNonWriter}]
	require.NotEmpty(t, grant.Publish, "reviewed holds no non-writer grant at the first hold")
	nonWriter := &rigStatic{name: "fixture-non-writer", account: natslayout.ClientsAccount, grant: grant}
	l := natsLayout(t, step)
	sides, added := storeSides(t, l, bus.Stream, native.MailboxStream)
	r := startStepRig(t, step, nil, nil, "", append(added, nonWriter)...)
	side := static(t, r.s.url, sides[bus.Stream].name, sides[bus.Stream].seed)
	notifications := createIn(t, side.Conn, bus.Stream, bus.StreamCarriedSubjects()...)
	mailboxes := createIn(t, side.Conn, native.MailboxStream, mailboxTestFamily)
	storeOn(t, side.Conn, "notifications.agent.p1.s1", "sentinel")
	_, err := rigJetStream(t, side.Conn).CreateOrUpdateConsumer(rigContext(t), bus.Stream, jetstream.ConsumerConfig{Durable: "layout-pull", AckPolicy: jetstream.AckExplicitPolicy})
	require.NoError(t, err)
	before := streamMsgs(t, notifications) + streamMsgs(t, mailboxes)
	c := static(t, r.s.url, nonWriter.name, nonWriter.seed)
	targets := []string{
		"notifications.envoy.catchup.visibility", bus.NotificationsHoldBarrier, bus.MailboxHoldBarrier,
		"notifications.envoy.kept.session.p.s", "notifications.envoy.kept.daemon.p.r", "notifications.legion.p.input.v1.x",
	}
	for _, target := range targets {
		t.Run(target, func(t *testing.T) {
			for _, request := range []struct{ subject, body string }{
				{"$JS.API.DIRECT.GET." + bus.Stream, `{"last_by_subj":"notifications.agent.p1.s1"}`},
				{"$JS.API.STREAM.MSG.GET." + bus.Stream, `{"last_by_subj":"notifications.agent.p1.s1"}`},
				{"$JS.API.STREAM.INFO." + bus.Stream, ``},
				{"$JS.API.CONSUMER.MSG.NEXT." + bus.Stream + ".layout-pull", `{"batch":1,"no_wait":true}`},
				{"$JS.ACK." + bus.Stream + ".layout-pull.1.1.1.0.0", ``},
				{"$JS.API.STREAM.SNAPSHOT." + bus.Stream, `{"deliver_subject":"` + target + `"}`},
				{"$JS.API.STREAM.CREATE.LAYOUT_REPUBLISH", `{"name":"LAYOUT_REPUBLISH","subjects":["layout.republish"],"storage":"memory","republish":{"src":">","dest":"` + target + `"}}`},
				{"$JS.API.STREAM.CREATE.LAYOUT_SOURCED", `{"name":"LAYOUT_SOURCED","storage":"memory","sources":[{"name":"` + bus.Stream + `","subject_transforms":[{"src":">","dest":"` + target + `"}]}]}`},
				{"$JS.API.CONSUMER.CREATE." + bus.Stream + ".layout-push", `{"stream_name":"` + bus.Stream + `","config":{"name":"layout-push","deliver_subject":"` + target + `"}}`},
			} {
				_ = c.PublishRequest(request.subject, target, []byte(request.body))
			}
			require.NoError(t, c.Flush())
			testwait.Span(t, noAnswer, "a refused answer never comes, so the test listens for the wait before it reads what was stored")
			require.Equal(t, before, streamMsgs(t, notifications)+streamMsgs(t, mailboxes), "an answer aimed at %s was stored", target)
		})
	}
}

// No user is left in $G at the first hold: every static user, every callout kind, ClickHouse's
// reader and a session is placed in a declared account, and the server holds no connection in $G.
func TestNoUserIsLeftInG(t *testing.T) {
	t.Parallel()
	r := startStepRig(t, natslayout.StepFirstHold, nil, nil, "held")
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

// ClickHouse's reader receives only its own replies at the first hold: placed in CLICKHOUSE it
// subscribes every reply inbox, and a CLIENTS client's JetStream answers reach it not; its own
// durable read is answered.
func TestClickHouseReceivesOnlyItsOwnReplies(t *testing.T) {
	t.Parallel()
	r := startStepRig(t, natslayout.StepFirstHold, nil, nil, "")
	ch, err := r.callout.clickHouseClient(t, r.s.url)
	require.NoError(t, err)
	require.Equal(t, natslayout.ClickHouseAccount, r.s.account(t, ch.Conn))
	inboxes, err := ch.SubscribeSync("_INBOX.>")
	require.NoError(t, err)
	require.NoError(t, ch.Flush())
	listener := static(t, r.s.url, rigListener, r.hub.seeds[rigListener])
	require.NotEmpty(t, answers(t, listener.Conn, "$JS.API.STREAM.INFO."+bus.Stream, nil), "the listener's request was not answered")
	own := answers(t, ch.Conn, firstRequestOf(t, natsgrant.KindClickHouse), nil)
	require.Len(t, own, 1, "ClickHouse's own read")
	for {
		msg, err := inboxes.NextMsg(noAnswer)
		if err != nil {
			break
		}
		require.True(t, strings.HasPrefix(msg.Subject, ch.Opts.InboxPrefix) || msg.Subject == own[0].Subject, "ClickHouse received %s, another client's reply", msg.Subject)
	}
}

// The held operator restores into JETSTREAM: its user of the notification account, admitted in a
// hold and placed there, has a stream restore answered, and the operator's service user, which a
// step places in CLIENTS, gets no answer to it.
func TestTheHeldOperatorRestoresIntoJETSTREAM(t *testing.T) {
	t.Parallel()
	r := startStepRig(t, natslayout.StepFirstHold, nil, nil, "held")
	stream := "KV_" + bus.CIStateBucket
	restore := "$JS.API.STREAM.RESTORE." + stream
	body := []byte(`{"config":{"name":"` + stream + `","subjects":["$KV.` + bus.CIStateBucket + `.>"],"storage":"memory"},"state":{}}`)
	held, err := service(t, r.s.url, natsgrant.KindOperator, natslayout.OperatorUser(natslayout.JetStreamAccount), "")
	require.NoError(t, err)
	require.Equal(t, natslayout.JetStreamAccount, r.s.account(t, held.Conn))
	got := answers(t, held.Conn, restore, body)
	require.Len(t, got, 1, "the held operator's restore")
	require.Contains(t, string(got[0].Data), "deliver_subject")
	clients, err := service(t, r.s.url, natsgrant.KindOperator, "", "")
	require.NoError(t, err)
	require.Equal(t, natslayout.ClientsAccount, r.s.account(t, clients.Conn))
	requireNoAnswer(t, clients.Conn, restore, body)
}

// An operation of one account through another is refused at the first hold: under a grant that
// allows the whole API, a request each of the role, fan-out, Serving and ClickHouse accounts
// imports no crossing for gets no answer, and the store side's own same request is answered.
func TestAnOperationOfOneAccountThroughAnotherIsRefused(t *testing.T) {
	t.Parallel()
	l := natsLayout(t, natslayout.StepFirstHold)
	sides, added := storeSides(t, l, bus.Stream)
	probes := map[string]*rigStatic{}
	for _, account := range []string{natslayout.RoleAccount, natslayout.FanoutAccount, natslayout.ServingAccount, natslayout.ClickHouseAccount} {
		probes[account] = fixture(reviewed.IdentityReadinessProbe, account)
		added = append(added, probes[account])
	}
	r := startStepRig(t, natslayout.StepFirstHold, nil, nil, "", added...)
	side := static(t, r.s.url, sides[bus.Stream].name, sides[bus.Stream].seed)
	createIn(t, side.Conn, bus.Stream, bus.StreamCarriedSubjects()...)
	requests := []string{"$JS.API.STREAM.INFO." + bus.Stream, "$JS.API.STREAM.MSG.GET." + bus.Stream, "$JS.API.CONSUMER.CREATE." + bus.Stream + ".layout"}
	for account, probe := range probes {
		c := connectStatic(t, r.s.url, probe)
		for _, request := range requests {
			t.Run(strings.ToLower(account)+"/"+request, func(t *testing.T) {
				requireNoAnswer(t, c.Conn, request, []byte(`{"last_by_subj":"x"}`))
			})
		}
	}
	require.NotEmpty(t, answers(t, side.Conn, requests[0], nil), "the store side's own request")
}

// Catch-up's session export answers through CLIENTS: a CLIENTS client's request on a session
// subject reaches a Serving responder and gets its answer, and the started server's Serving
// account keeps the export's responses for natslayout.CatchupSessionResponseThreshold.
func TestTheCatchupSessionExportAnswersThroughCLIENTS(t *testing.T) {
	t.Parallel()
	responder := &rigStatic{name: "fixture-serving-answer", account: natslayout.ServingAccount, grant: natsgrant.Permissions{Publish: []string{"_R_.>"}, Subscribe: []string{native.CatchupPrefix + ">"}}}
	requester := &rigStatic{name: "fixture-clients-session", account: natslayout.ClientsAccount, grant: natsgrant.Permissions{Publish: []string{native.CatchupPrefix + ">"}, Subscribe: []string{"_INBOX.>"}}}
	r := startStepRig(t, natslayout.StepFirstHold, nil, nil, "", responder, requester)
	serving := static(t, r.s.url, responder.name, responder.seed)
	_, err := serving.Subscribe(bus.CatchupSessionSubjects, func(m *natsgo.Msg) { _ = m.Respond([]byte("caught up")) })
	require.NoError(t, err)
	require.NoError(t, serving.Flush())
	got := answers(t, static(t, r.s.url, requester.name, requester.seed).Conn, native.CatchupPrefix+"p1.session.s1", nil)
	require.Len(t, got, 1)
	require.Equal(t, "caught up", string(got[0].Data))
	account, err := r.s.srv.LookupAccount(natslayout.ServingAccount)
	require.NoError(t, err)
	threshold, err := account.ServiceExportResponseThreshold(bus.CatchupSessionSubjects)
	require.NoError(t, err)
	require.Equal(t, natslayout.CatchupSessionResponseThreshold, threshold)
}

// Only Serving's live frames reach a session: rendered with a fixture live pattern, a frame
// published in SERVING reaches a session's subscription in CLIENTS, and the same frame from
// CATCHUP_STORE and from FANOUT reaches none; rendered with no pattern, the text holds no live
// export.
func TestOnlyServingsLiveFramesReachASession(t *testing.T) {
	t.Parallel()
	const live = "envoy.catchup.v1.*.live.>"
	in := productionInputs(t, nil)
	in.CatchupLiveSubjects = []string{live}
	frames := natsgrant.Permissions{Publish: []string{native.CatchupPrefix + ">"}, Subscribe: []string{"_INBOX.>"}}
	publishers := map[string]*rigStatic{}
	var added []*rigStatic
	for _, account := range []string{natslayout.ServingAccount, natslayout.CatchupStoreAccount, natslayout.FanoutAccount} {
		publishers[account] = &rigStatic{name: "fixture-frames-" + strings.ToLower(account), account: account, grant: frames}
		added = append(added, publishers[account])
	}
	session := &rigStatic{name: "fixture-session", account: natslayout.ClientsAccount, grant: natsgrant.Permissions{Publish: []string{"_INBOX.>"}, Subscribe: []string{native.CatchupPrefix + ">"}}}
	r := startStepRig(t, natslayout.StepFirstHold, &in, nil, "", append(added, session)...)
	sub, err := static(t, r.s.url, session.name, session.seed).SubscribeSync(native.CatchupPrefix + "p1.live.>")
	require.NoError(t, err)
	for account, publisher := range publishers {
		c := static(t, r.s.url, publisher.name, publisher.seed)
		require.NoError(t, c.Publish(native.CatchupPrefix+"p1.live.frame", []byte(account)))
		require.NoError(t, c.Flush())
	}
	msg, err := sub.NextMsg(testwait.UntilGiveUp(t))
	require.NoError(t, err, "Serving's frame reached no session")
	require.Equal(t, natslayout.ServingAccount, string(msg.Data))
	_, err = sub.NextMsg(noAnswer)
	require.ErrorIs(t, err, natsgo.ErrTimeout, "another account's frame reached the session")

	none := newRigHub(t, natslayout.StepFirstHold)
	require.NotContains(t, none.text(t, none.layout(t, nil)), ".live.", "the render with no live pattern holds a live export")
}

// Each import carries only its declared operation, on the first hold's render and on the
// containment cut's: a JetStream answer aimed at a route-exclusion subject, a captured family,
// another caller's inbox or an imported service subject changes nothing; clickhouse-api: a
// test-only CLICKHOUSE principal allowed the whole API gets no answer to a stream delete in the
// store account, whose sentinel stays, while the store account's own same request deletes a twin.
// The other caller sits in the store account that answers: a caller of the requester's own
// account subscribed to _INBOX.> receives every reply of that account by NATS's design, as
// natsgrant.ListenerState says, so no layout can keep an answer from it.
func TestEachImportCarriesOnlyItsDeclaredOperation(t *testing.T) {
	t.Parallel()
	for _, step := range layoutSteps {
		t.Run(string(step), func(t *testing.T) {
			t.Parallel()
			l := natsLayout(t, step)
			sides, added := storeSides(t, l, bus.Stream, kvStream(bus.ListenerStateBucket))
			requester := &rigStatic{name: "fixture-clients-requester", account: natslayout.ClientsAccount, grant: natsgrant.Permissions{Publish: []string{"$JS.API.>"}, Subscribe: []string{"_INBOX.>"}}}
			victim := &rigStatic{name: "fixture-store-victim", account: holderOf(t, l, bus.Stream), grant: natsgrant.Permissions{Publish: []string{"_INBOX.>"}, Subscribe: []string{"_INBOX.>"}}}
			apiPrincipal := &rigStatic{name: "fixture-clickhouse-api", account: natslayout.ClickHouseAccount, grant: natsgrant.Permissions{Publish: []string{"$JS.API.>"}, Subscribe: []string{"_INBOX_layout_clickhouse_api.>"}}}
			r := startStepRig(t, step, nil, nil, "", append(added, requester, victim, apiPrincipal)...)
			side := static(t, r.s.url, sides[bus.Stream].name, sides[bus.Stream].seed)
			notifications := createIn(t, side.Conn, bus.Stream, bus.StreamCarriedSubjects()...)
			storeOn(t, side.Conn, "notifications.agent.p1.s1", "sentinel")
			bucketSide := static(t, r.s.url, sides[kvStream(bus.ListenerStateBucket)].name, sides[kvStream(bus.ListenerStateBucket)].seed)
			bucket := createIn(t, bucketSide.Conn, kvStream(bus.ListenerStateBucket), "$KV."+bus.ListenerStateBucket+".>")
			v := static(t, r.s.url, victim.name, victim.seed)
			victimInbox, err := v.SubscribeSync("_INBOX.victim.>")
			require.NoError(t, err)
			require.NoError(t, v.Flush())
			c := static(t, r.s.url, requester.name, requester.seed)
			for _, target := range []string{reviewed.RouteExclusions()[1], "notifications.agent.p1.reply", "_INBOX.victim.x", "$KV." + bus.ListenerStateBucket + ".aimed"} {
				t.Run(target, func(t *testing.T) {
					require.NoError(t, c.PublishRequest("$JS.API.STREAM.INFO."+bus.Stream, target, nil))
					require.NoError(t, c.Flush())
					testwait.Span(t, noAnswer, "a refused answer never comes, so the test listens for the wait before it reads what was stored")
					require.EqualValues(t, 1, streamMsgs(t, notifications), "an answer aimed at %s was stored", target)
					require.EqualValues(t, 0, streamMsgs(t, bucket), "an answer aimed at %s wrote a key", target)
					_, err := victimInbox.NextMsg(time.Millisecond)
					require.ErrorIs(t, err, natsgo.ErrTimeout, "another caller's inbox received an answer aimed at it")
				})
			}
			t.Run("clickhouse-api", func(t *testing.T) {
				sacrifice := createIn(t, side.Conn, "LAYOUT_SACRIFICE", "layout.sacrifice")
				storeOn(t, side.Conn, "layout.sacrifice", "sentinel")
				createIn(t, side.Conn, "LAYOUT_TWIN", "layout.twin")
				api := connectStatic(t, r.s.url, apiPrincipal)
				requireNoAnswer(t, api.Conn, "$JS.API.STREAM.DELETE.LAYOUT_SACRIFICE", nil)
				require.EqualValues(t, 1, streamMsgs(t, sacrifice), "the sacrificial stream lost its sentinel")
				got := answers(t, side.Conn, "$JS.API.STREAM.DELETE.LAYOUT_TWIN", nil)
				require.Len(t, got, 1)
				require.Contains(t, string(got[0].Data), `"success":true`)
			})
		})
	}
}

// operatorUserIn connects as the operator user of account, admitted only in a hold.
func operatorUserIn(t *testing.T, url, account string) (*rigClient, error) {
	t.Helper()
	return service(t, url, natsgrant.KindOperator, natslayout.OperatorUser(account), "")
}
