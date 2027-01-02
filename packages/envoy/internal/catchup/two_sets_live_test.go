//go:build natslive

package catchup_test

import (
	"fmt"
	"math/rand/v2"
	"net/http"
	"slices"
	"strconv"
	"strings"
	"testing"
	"time"

	natsgo "github.com/nats-io/nats.go"
	"github.com/stretchr/testify/require"

	"github.com/sjawhar/envoy/clock"
	"github.com/sjawhar/envoy/clock/clocktest"
	"github.com/sjawhar/envoy/internal/catchup"
	"github.com/sjawhar/envoy/internal/contracts"
	"github.com/sjawhar/envoy/internal/kvpublish"
	"github.com/sjawhar/envoy/internal/testnats"
	"github.com/sjawhar/envoy/internal/testwait"
	"github.com/sjawhar/envoy/internal/visible"
	"github.com/sjawhar/envoy/listenerwire/native"
	"github.com/sjawhar/envoy/natsgrant"
	"github.com/sjawhar/envoy/presence"
	"github.com/sjawhar/envoy/topology"
)

func startTwoSets(t *testing.T) *mailHub {
	t.Helper()
	t.Parallel()
	users := mailUsers(natsgrant.CatchupStore(), nil, everyone)
	log, mail := startHubFor(t, users), testnats.StartClusterConfig(t, 3, users)
	return mailHubOver(t, log, hubWithoutPresences(t, mail, testnats.Connect(t, mail.URL())))
}

func TestEachCallAndEachDutyReachesTheServersOfItsStreams(t *testing.T) {
	const session, elsewhere = "ses_reads", "ses_elsewhere"
	h := startTwoSets(t)
	signed, places := h.signsIn(h.login(everyone), 3, session)
	s, own := signed[0], places[0]

	r := h.run(runsAs{})
	onTheLogsServers := *h
	onTheLogsServers.hub = h.log
	unheard := onTheLogsServers.login(everyone).of(elsewhere)
	_, answer := unheard.posts()
	require.NoError(t, unheard.conn.FlushWithContext(testnats.Context(t)))
	s.stands()
	require.Equal(t, []string{"instance-" + session}, h.log.instances(t, session))
	require.Len(t, h.log.store.WithoutInterest(heartbeatSubject(t, elsewhere)), len(h.log.store.Servers), "the service hears calls where the log stands")
	require.Empty(t, answer)
	require.Empty(t, h.log.instances(t, elsewhere))

	h.comes("the service to write its own record", r, func() bool { return !h.log.record(t).StoredAt.IsZero() })
	p := s.program(r)
	p.reads()
	require.Equal(t, seqsOf(own), p.got[session])
	require.Equal(t, own[0], s.confirms(s.upTo(own[0]))[session])
	require.Equal(t, native.SessionRefuseStatusRefused, s.refuses(session, own[2].Seq))
	h.requireHeardOnce(own[2].Seq, native.DeadLetterFormSession, native.DeadLetterReason{Kind: native.RefuseKindHostRefused})

	r.clock.Advance(r.untilRenewal())
	h.comes("all three logins to be renewed", r, func() bool { return r.closed() == 3 })
	testwait.Until(t, "the answering login to stand where the mail is, and a storage login on each set", func() (held [2][2]int, settled bool) {
		for i, on := range []*hub{h.log, h.hub} {
			for j, user := range []string{natsgrant.KindCatchupAnswer, natsgrant.KindCatchupStore} {
				held[i][j] = len(connectionsOf(t, on.store.Servers, user))
			}
		}
		return held, held == [2][2]int{{0, 1}, {1, 1}}
	})
	p.connects()
	p.hidden[own[2].Seq] = true
	p.reads()
	require.Equal(t, seqsOf(own[1:2]), p.got[session])
	require.NoError(t, r.stop(t))

	h.fanoutPassesAll()
	stored := h.lastEntry(session)
	require.NoError(t, kvpublish.Remove(testnats.Context(t), h.admin, recordsKey+"duty.lists"))
	keeper := h.run(runsAs{duties: true, ahead: 6*time.Hour + time.Minute})
	for _, duty := range []string{"renewal", "lists"} {
		h.comes("the duty "+duty+" to run", keeper, func() bool {
			return keeper.metric(t, fmt.Sprintf("envoy_catchup_duty_last_run_timestamp_seconds{duty=%q}", duty)) != 0
		})
	}
	h.comes("the list to be renewed", keeper, func() bool { return h.lastEntry(session).seq > stored.seq })
	require.Equal(t, stored.List.Topics, h.lastEntry(session).List.Topics)

	event := h.publishes(storedTopic, storedEvent)
	page := s.page(native.SessionReadRequest{Topic: ownTopic, Limit: 50})
	require.Len(t, page.Messages, 1)
	require.Equal(t, event, page.Messages[0].LogSeq)
}

func TestTheListOfPrivateProjectsIsReadWhereTheLogStands(t *testing.T) {
	const session = "ses_reads"
	h := startTwoSets(t)
	askedOfTheMail, err := h.admin.SubscribeSync(streamRead + privateStream)
	require.NoError(t, err)
	require.NoError(t, h.admin.FlushWithContext(testnats.Context(t)))
	r := h.run(runsAs{old: h.box})
	s := h.login(everyone).of(session).with(ofAFullMember)
	s.signIn(ownTopic)
	h.fanoutReads(session)
	event := h.keeps(session, issueEvent("LATER", `{"title":"`+secret+`"}`)).Seq
	p := s.program(r)
	p.reads()
	require.Equal(t, []uint64{event}, p.got[session])

	h.private("LATER")
	r.knowsList(t, visible.ListWhole, "LATER")
	p.connects()
	p.hides(event)
	p.requireNoSecret(p.reads())
	require.Empty(t, p.got[session])
	questions, _, err := askedOfTheMail.Pending()
	require.NoError(t, err)
	require.Zero(t, questions, "the mail's servers have no such list")
}

func (r *replica) calledFor(t *testing.T, verb string) (calls float64) {
	t.Helper()
	_, body := r.get("/metrics")
	for line := range strings.Lines(body) {
		if !strings.HasPrefix(line, fmt.Sprintf("envoy_catchup_calls_total{call=%q,", verb)) {
			continue
		}
		count, err := strconv.ParseFloat(strings.TrimSpace(line[strings.LastIndexByte(line, ' '):]), 64)
		require.NoError(t, err)
		calls += count
	}
	return calls
}

func TestAPageIsNotSentOnceOneOfItsThreeConnectionsWasReplaced(t *testing.T) {
	const session = "ses_reads"
	h := startTwoSets(t)
	signed, places := h.signsIn(h.login(everyone), 2, session)
	s, own := signed[0], places[0]
	network := testnats.StartProxy(t, h.store.URLs()[0])
	r := h.run(runsAs{url: network.URL()})
	p := s.program(r)
	for name, login := range map[string]func(*catchup.Service) *natsgo.Conn{
		"the answering login":                 answeringLogin,
		"the storage login where the log is":  storageLogin,
		"the storage login where the mail is": nativeStorageLogin,
	} {
		t.Run(name, func(t *testing.T) {
			pages, calls := r.metric(t, calledWith(native.SessionCallVerbMail, "page")), r.calledFor(t, native.SessionCallVerbMail)
			held := network.Withhold(mailboxRead, "")
			id := newRequestID()
			body, err := native.EncodeSessionMailRequest(native.SessionMailRequest{RequestID: id})
			require.NoError(t, err)
			s.publishes(native.SessionCallVerbMail, id, body, s.scope)
			testwait.Receive(t, "a page to be read", held.Held())
			reconnect(t, login(r.service))
			held.Release()
			testwait.Until(t, "the call to be over", func() (float64, bool) {
				now := r.calledFor(t, native.SessionCallVerbMail)
				return now, now > calls
			})
			require.Equal(t, pages, r.metric(t, calledWith(native.SessionCallVerbMail, "page")))

			h.awaitCallsHeard()
			p.connects()
			p.reads()
			require.Equal(t, seqsOf(own), p.got[session])
		})
	}
}

func TestOldMailComesFromTheServersOfTheMail(t *testing.T) {
	const session = "ses_reads"
	h := startTwoSets(t)
	h.declaresTheReader()
	signed, places := h.signsIn(h.login(everyone), 3, session)
	s, own := signed[0], seqsOf(places[0])
	h.loses(session, own[1])
	other := h.run(runsAs{noOldMail: true})
	reads := h.run(runsAs{duties: true})
	h.comes("the replica to hold the right to read", reads, func() bool { return reads.holds(t, "backlog") })
	require.NoError(t, reads.service.LeaveQueues())
	p := s.program(other)
	p.reads()
	require.Equal(t, []uint64{own[0], own[2]}, p.got[session])
	require.Len(t, p.told, 1)
	for _, gap := range p.told {
		require.Equal(t, own[1], gap.LastLost)
	}
	require.NotZero(t, other.metric(t, `envoy_catchup_calls_total{call="mail",outcome="handed_on"}`))
}

func TestAPageThatIsHandedOnGoesByTheReadersListAndTheSessionsNames(t *testing.T) {
	const before, session = "ses_before", "ses_reads"
	h := startTwoSets(t)
	h.declaresTheReader()
	l, first := h.login(everyone), h.run(runsAs{old: h.box})
	for _, id := range []string{before, session} {
		l.of(id).with(ofAFullMember).signIn(ownTopic)
		h.fanoutReads(id)
	}
	inherited, own := seqsOf(h.fills(before, 2)), seqsOf(h.fills(session, 1))
	event, last := h.keeps(before, issueEvent("LATER", `{"title":"`+secret+`"}`)).Seq, h.holds(before).Seq
	require.NoError(t, first.stop(t))
	h.handsOver(before, session)
	h.standsOnlyOn(2, last, event)

	still := clocktest.New(testwait.Now())
	asked := h.run(runsAs{noOldMail: true, prepare: func(s *catchup.Service) { s.ListPrivateBy(still) }})
	reads := h.run(runsAs{duties: true})
	h.comes("the replica to hold the right to read", reads, func() bool { return reads.holds(t, "backlog") })
	require.NoError(t, reads.service.LeaveQueues())
	asked.knowsList(t, visible.ListWhole)
	h.private("LATER")
	reads.knowsList(t, visible.ListWhole, "LATER")

	p := h.login(everyone).of(session).with(ofAFullMember).program(asked)
	p.hides(event)
	p.requireNoSecret(p.reads())
	require.Equal(t, map[string][]uint64{before: append(inherited, last), session: own}, p.got)
	require.NotZero(t, asked.metric(t, `envoy_catchup_calls_total{call="mail",outcome="handed_on"}`))
	require.Equal(t, visible.PrivateList{State: visible.ListWhole}, asked.service.PrivateList(testnats.Context(t)), "the replica that was asked goes by the list from before")
}

func (h *hub) stops(t *testing.T) (startsAgain func() *natsgo.Conn) {
	t.Helper()
	held := map[string]string{}
	for stream := range h.stored.Streams() {
		held[stream.Config.Name] = strings.TrimSuffix(stream.Config.Subjects[0], ">") + "settled"
	}
	require.NotEmpty(t, held)
	for _, server := range h.store.Servers {
		server.Stop(t)
	}
	return func() *natsgo.Conn {
		t.Helper()
		for _, server := range h.store.Servers {
			server.Start(t)
		}
		h.store.AwaitReady(t)
		for stream, subject := range held {
			h.store.AwaitStreamApplied(t, "$G", stream)
			h.store.AwaitInterest(t, subject)
		}
		return testnats.Connect(t, h.store.URL())
	}
}

type waitingSession struct {
	*mailHub
	door   *deafDoor
	r      *replica
	s      *mailSession
	own    []native.SessionPlace
	before [2]uint64
}

func startWaiting(t *testing.T) *waitingSession {
	t.Helper()
	h := startTwoSets(t)
	signed, places := h.signsIn(h.login(everyone), 2, "ses_waits")
	w := &waitingSession{mailHub: h, door: openDeafDoor(t, h.store.URLs()[0]), s: signed[0], own: places[0]}
	w.r = h.run(runsAs{url: w.door.url})
	w.r.keepsItsLogins(t)
	w.r.clock.Advance(catchup.ApartFor)
	h.comes("the replica to take heartbeats from the queue alone", w.r, func() bool {
		return slices.Equal(w.r.service.Queues(), []string{natsgrant.CatchupQueue})
	})
	h.comes("the service to write its own record", w.r, func() bool { return !h.log.record(t).StoredAt.IsZero() })
	w.before = w.written()
	return w
}

func (w *waitingSession) written() [2]uint64 {
	w.t.Helper()
	records, err := w.stored.StreamInfo(recordsStream)
	require.NoError(w.t, err)
	return [2]uint64{w.lastNumber(), records.State.LastSeq}
}

func (w *waitingSession) hearsThatItIsAway(login string) {
	w.t.Helper()
	testwait.Until(w.t, "the replica to say that "+login+" is away", func() (string, bool) {
		code, body := w.r.get("/readyz")
		return body, code == http.StatusServiceUnavailable && strings.Contains(body, login+" has no connection to NATS")
	})
}

func (w *waitingSession) triesAgain() (title string, answer native.HeartbeatAnswer) {
	w.t.Helper()
	title, beat := w.s.posts()
	list, mail := w.s.send(startOn(nil), w.s.scope), w.s.asksForMail(native.SessionMailRequest{})
	receipt, refusal := w.s.asksToConfirm(w.s.upTo(w.own[0])), w.s.asksToRefuse(w.s.id, w.own[1].Seq, native.SessionRefuseReason{})
	requireTryAgain(w.mailHub, list())
	requireTryAgain(w.mailHub, mail())
	requireTryAgain(w.mailHub, receipt())
	requireTryAgain(w.mailHub, refusal())
	answer, err := native.DecodeHeartbeatAnswer(testwait.Receive(w.t, "the answer to the heartbeat", beat))
	require.NoError(w.t, err)
	return title, answer
}

func (w *waitingSession) isOwedAll() {
	w.t.Helper()
	require.Equal(w.t, w.before, w.written(), "the service wrote for the session while it could not serve it")
	w.r.awaitReady(w.t, http.StatusOK)
	w.awaitCallsHeard()
	w.s.comesToStand(w.r)
	p := w.s.program(w.r)
	p.reads()
	require.Equal(w.t, seqsOf(w.own), p.got[w.s.id])
	require.Equal(w.t, w.own[1], p.handles()[w.s.id])
}

func TestWhileTheServersOfTheLogAreAwayTheSessionTriesAgain(t *testing.T) {
	w := startWaiting(t)
	startsAgain := w.log.stops(t)
	w.hearsThatItIsAway("catchup-store")
	_, answer := w.triesAgain()
	requireUnavailable(t, answer)
	w.r.renewsItsLogins(t)
	w.log = hubOf(t, w.log.store, startsAgain())
	w.isOwedAll()
}

func TestWhileTheStoresOfTheMailAreOutOfReachEachPresenceStands(t *testing.T) {
	w := startWaiting(t)
	letsIn := w.door.bars(natsgrant.KindCatchupStore)
	w.hearsThatItIsAway("catchup-store-native")
	for range 6 * time.Minute / recordEvery {
		tryAgain(t, recordEvery, w.r)
	}
	title, answer := w.triesAgain()
	require.Equal(t, native.HeartbeatPresenceStands, answer.Presence, "%+v", answer.Refusal)
	require.Equal(t, native.HeartbeatMailStateUnknown, answer.Mail.State)
	held, err := presence.ReadSession(testnats.Context(t), w.log.js, w.s.id)
	require.NoError(t, err)
	require.Equal(t, title, held.Entries[0].Record.Title)
	require.InDelta(t, w.r.clock.Now().Unix(), w.r.metric(t, "envoy_catchup_own_record_timestamp_seconds"), (2 * recordEvery).Seconds(), "the service's own record grows old")
	w.r.comeBack(t)
	letsIn()
	w.comes("all three logins to be renewed", w.r, func() bool { return w.r.closed() == 3 })
	w.isOwedAll()
}

func TestWhileTheServersOfTheMailAreAwayTheServiceHearsNobody(t *testing.T) {
	w := startWaiting(t)
	startsAgain := w.stops(t)
	w.hearsThatItIsAway("catchup-answer")
	w.r.awaitAttending(t, false)
	tryAgain(t, recordEvery, w.r)
	w.r.awaitLastTry(t, "held_back")
	w.r.renewsItsLogins(t)
	w.hub = hubWithoutPresences(t, w.store, startsAgain())
	w.r.awaitReady(t, http.StatusOK)
	w.s = w.login(everyone).of(w.s.id)
	w.isOwedAll()
}

func TestNoSessionLooksGoneWhileOneSetOfServersIsStopped(t *testing.T) {
	t.Parallel()
	const stops, starts, ends = 30 * time.Second, 30*time.Second + 10*time.Minute, 30*time.Second + 17*time.Minute
	for name, stopped := range map[string]topology.ServerSet{"where the log is": topology.LogServers, "where the mail is": topology.NativeServers} {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			neverRenewed := tokenThatEnds(time.Now().Add(natsgrant.MailLoginLife - time.Minute))
			s := startTimedStoreFor(t, neverRenewed)
			stored := s.takePresences(t)
			mail, mailURL := testnats.StartConfig(t, timedStoreUsers(t, neverRenewed), nil, true)
			speaks := connectAs(t, mailURL, comesBack)
			began := s.hasAnOldRecord(t)
			toTheLog := testnats.StartProxy(t, s.url)
			r := runReplicaSet(t, s.clock, catchup.Values{NATSURLs: []string{toTheLog.URL()}, NativeNATSURLs: []string{mailURL}, TokenFile: tokenFile(t, neverRenewed)})
			r.waits.limitBy(clock.Real())
			r.endsEachWave(t)
			r.awaitReady(t, http.StatusOK)
			r.awaitNextNote(t)

			random := rand.New(rand.NewPCG(1, 2))
			sessions := simulate(t, stored, 50, nil, began, random)
			servers, away := mail, false
			if stopped == topology.LogServers {
				servers = s.server
			}
			for now := began; now.Sub(began) <= ends; now = s.clock.Now() {
				switch now.Sub(began) {
				case stops:
					away = true
					servers.Stop(t)
					r.awaitReady(t, http.StatusServiceUnavailable)
					r.awaitAttending(t, stopped == topology.LogServers)
				case starts:
					away = false
					if stopped == topology.LogServers {
						toTheLog.Cut()
					}
					servers.Start(t)
					for _, conn := range []*natsgo.Conn{s.admin, speaks} {
						testwait.Until(t, "the test to be connected again", func() (bool, bool) { return conn.IsConnected(), conn.IsConnected() })
						require.NoError(t, conn.FlushWithContext(testnats.Context(t)))
					}
					toTheLog.Restore()
					r.awaitReady(t, http.StatusOK)
					r.awaitAttending(t, true)
				}
				due := sessions.due(now)
				if !away || stopped == topology.LogServers {
					speak(t, speaks, due)
					r.awaitSettled(t)
				}
				for _, session := range due {
					at, _ := stored.last(session.id)
					session.hears(at.Equal(now), now, random)
				}
				sessions.look(now, (!away || stopped == topology.NativeServers) && s.record(t).AbsenceKnown(now))
				s.clock.Advance(time.Second)
				r.awaitNextNote(t)
			}
			require.Empty(t, sessions.gone, "sessions at work look gone")
			require.Greater(t, sessions.oldest, 10*time.Minute)
			require.True(t, s.record(t).AbsenceKnown(s.clock.Now()), "nobody can say yet that a session is gone: %+v at %s", s.record(t), s.clock.Now())
		})
	}
	t.Run("where the mail is, its stores alone", noSessionLooksGoneWhileTheStoresOfTheMailAreOutOfReach)
}

func noSessionLooksGoneWhileTheStoresOfTheMailAreOutOfReach(t *testing.T) {
	t.Parallel()
	const bars, stops, starts, ends = 30 * time.Second, 30*time.Second + 6*time.Minute, 30*time.Second + 16*time.Minute, 30*time.Second + 23*time.Minute
	token := tokenThatEnds(time.Now().Add(ends + time.Minute))
	users := strings.ReplaceAll(mailUsers(natsgrant.CatchupStore(), nil), serviceToken, token)
	log, mail := testnats.StartClusterConfig(t, 3, users), testnats.StartClusterConfig(t, 3, users)
	mailHubOver(t, hubWithoutPresences(t, log, testnats.Connect(t, log.URL())), hubWithoutPresences(t, mail, testnats.Connect(t, mail.URL())))
	s := timedStoreAt(t, log.URLs()[0])
	stored, began := s.takePresences(t), s.hasAnOldRecord(t)
	door := openDeafDoor(t, mail.URLs()[0])
	runs := func() *replica {
		r := runReplicaSet(t, s.clock, catchup.Values{NATSURLs: []string{s.url}, NativeNATSURLs: []string{door.url}, TokenFile: tokenFile(t, token)})
		r.waits.limitBy(clock.Real())
		r.endsEachWave(t)
		r.awaitReady(t, http.StatusOK)
		r.awaitNextNote(t)
		return r
	}

	random := rand.New(rand.NewPCG(1, 2))
	sessions := simulate(t, stored, 200, &native.HeartbeatMailRequest{}, began, random)
	speaks, answers := connectAs(t, mail.URLs()[0]), make(chan *natsgo.Msg, len(sessions.sessions))
	_, err := speaks.ChanSubscribe(native.SessionInboxPrefix+"*.*."+native.CatchupReplyToken+".*", answers)
	require.NoError(t, err)

	r, letsIn, before, barred, after := runs(), func() {}, map[string]int{}, map[string]int{}, map[string]int{}
	heard := before
	for now := began; now.Sub(began) <= ends; now = s.clock.Now() {
		switch now.Sub(began) {
		case bars:
			letsIn = door.bars(natsgrant.KindCatchupStore)
			r.awaitReady(t, http.StatusServiceUnavailable)
			heard = barred
		case stops:
			require.NoError(t, r.stop(t))
			letsIn()
			r = nil
		case starts:
			r, heard = runs(), after
		}
		due := sessions.due(now)
		speak(t, speaks, due)
		if r != nil {
			for range due {
				answer, err := native.DecodeHeartbeatAnswer(testwait.Receive(t, fmt.Sprintf("the answer to each heartbeat %s after the start", now.Sub(began)), answers).Data)
				require.NoError(t, err)
				require.Equal(t, native.HeartbeatPresenceStands, answer.Presence, "%+v", answer.Refusal)
				heard[answer.Mail.State]++
			}
		}
		for _, session := range due {
			at, _ := stored.last(session.id)
			session.hears(at.Equal(now), now, random)
		}
		sessions.look(now, s.record(t).AbsenceKnown(now))
		s.clock.Advance(time.Second)
		if r != nil {
			r.awaitNextNote(t)
		}
	}
	require.Empty(t, sessions.gone, "sessions at work look gone")
	require.Greater(t, sessions.oldest, 10*time.Minute)
	require.True(t, s.record(t).AbsenceKnown(s.clock.Now()), "nobody can say yet that a session is gone: %+v at %s", s.record(t), s.clock.Now())
	require.NotZero(t, before[native.HeartbeatMailStateKnown], "the stores of the mail were never within reach: %v", before)
	require.Equal(t, map[string]int{native.HeartbeatMailStateUnknown: int((stops-bars)/contracts.SessionHeartbeat) * len(sessions.sessions)}, barred)
	require.NotZero(t, after[native.HeartbeatMailStateKnown], "the new replica does not reach the stores of the mail: %v", after)
}
