package main

import (
	"errors"
	"fmt"
	"math/rand/v2"
	"net/http"
	"net/http/httptest"
	"os"
	"slices"
	"strconv"
	"strings"
	"testing"
	"time"

	natsgo "github.com/nats-io/nats.go"

	"github.com/sjawhar/envoy/clock/clocktest"
	"github.com/sjawhar/envoy/internal/bus"
	"github.com/sjawhar/envoy/internal/contracts"
	"github.com/sjawhar/envoy/internal/session"
	"github.com/sjawhar/envoy/internal/testnats"
	"github.com/sjawhar/envoy/internal/testwait"
)

const (
	expiryRandomSeedsEnv = "ENVOY_EXPIRY_RANDOM_SEEDS"
	expiryRandomSteps    = 45
	expiryRandomTopic    = "notifications.team.expiry-random"
	expiryRandomMailed   = 3
)

var expiryRandomSeeds = []uint64{4, 9, 10, 24, 32, 51, 55, 192, 239}

type randomMail struct {
	sequence uint64
	project  string
	settled  bool
	gone     bool
	told     bool
	called   bool
	doubt    bool
}

type randomHost struct {
	id        string
	topics    []string
	live      bool
	resume    uint64
	passed    uint64
	mail      []*randomMail
	notice    *lossKey
	named     []session.ExpiryKey
	heard     map[lossKey]bool
	confirmed map[lossKey]bool
	unread    bool
	front     bool
	damages   int
	notices   int
}

type randomListener struct {
	access *privateRig
	rig    *expiryRig
	misses *missedReads
	probe  *bucketWriteProbe
	clock  *clocktest.Fake
	tokens map[string]string
}

type randomSchedule struct {
	t         *testing.T
	rng       *rand.Rand
	reaper    *rand.Rand
	conn      *natsgo.Conn
	js        natsgo.JetStreamContext
	bucket    natsgo.KeyValue
	listeners []*randomListener
	hosts     []*randomHost
	quiet     *randomHost
	forbidden bool
	now       time.Time
	steps     []string
}

func (s *randomSchedule) logf(format string, args ...any) {
	s.steps = append(s.steps, fmt.Sprintf(format, args...))
}

func (s *randomSchedule) failHost(host *randomHost, format string, args ...any) {
	s.t.Helper()
	record, _, err := s.listeners[0].rig.deps.known.Read(testwait.Context(s.t), host.id)
	s.t.Fatalf("%s %s\nits record: %s (%v)", host.id, fmt.Sprintf(format, args...), mustJSON(s.t, record.Expiry), err)
}

func newRandomSchedule(t *testing.T, seed uint64) *randomSchedule {
	t.Helper()
	s := &randomSchedule{t: t, rng: rand.New(rand.NewPCG(seed, 0)), reaper: rand.New(rand.NewPCG(seed, 1)), now: time.Now().Add(walkedAge)}
	t.Cleanup(func() {
		if t.Failed() {
			t.Logf("the schedule of seed %d:\n%s", seed, strings.Join(s.steps, "\n"))
		}
	})
	url := testnats.URL(t)
	s.conn = testnats.Connect(t, url)
	js, err := s.conn.JetStream(testnats.MaxWait(t))
	if err != nil {
		t.Fatalf("open JetStream: %v", err)
	}
	s.js = js
	for range 2 {
		s.listeners = append(s.listeners, newRandomListener(t, url))
	}
	if s.bucket, err = js.KeyValue(bus.KnownSessionBucket); err != nil {
		t.Fatalf("open the known-session bucket: %v", err)
	}
	for i := range expiryRandomMailed + 1 {
		host := &randomHost{id: fmt.Sprintf("ses_expiry_random_%d", i), heard: map[lossKey]bool{}, confirmed: map[lossKey]bool{}}
		if i == 1 || i == 2 {
			host.topics = []string{expiryRandomTopic}
		}
		for _, listener := range s.listeners {
			listener.tokens[host.id] = listener.access.namedToken(host.id, "INFRA")
		}
		s.hosts, s.quiet = append(s.hosts, host), host
	}
	return s
}

func newRandomListener(t *testing.T, url string) *randomListener {
	t.Helper()
	l := &randomListener{misses: &missedReads{}, probe: &bucketWriteProbe{}, clock: clocktest.New(time.Now()), tokens: map[string]string{}}
	client := relayRigClient(t, testnats.StartPublishRewriteRelayOn(t, url, storedReads, l.misses.rewrite).URL(), bus.WithKeepInterval(backgroundReadsHeld))
	relay := newRelayRigUnownedOn(t, client, url, relayPauseFirst, relayPauseMax)
	relay.relays.clock = l.clock
	read := time.Now()
	l.access = newPrivateRigWith(t, privateRigOptions{relay: relay, now: func() time.Time { return read }})
	l.access.relays.setOwned(false)
	l.rig = unwalkedExpiryRigOn(t, l.access.relayRig)
	l.open(t)
	l.rig.send = func(t *testing.T, body string) *httptest.ResponseRecorder {
		t.Helper()
		return l.access.call(t, http.MethodPost, l.tokens[l.rig.sessionID], "/v1/interests/subscribe", body)
	}
	return l
}

func (l *randomListener) open(t *testing.T) {
	t.Helper()
	l.rig.serve(openKnownSessionsOn(t, l.rig.harness.client.Conn, time.Now, session.WithKnownSessionBucketWrap(l.probe.wrap)))
	l.rig.relays.expiry.revision, l.rig.relays.expiry.stopped, l.rig.relays.expiry.floors = 0, session.ExpiryKey{}, nil
}

func (s *randomSchedule) listener() *randomListener { return s.listeners[s.rng.IntN(len(s.listeners))] }

func (s *randomSchedule) stream() (first, last uint64) {
	s.t.Helper()
	info, err := s.js.StreamInfo(bus.Stream)
	if err != nil {
		s.t.Fatalf("read the stream: %v", err)
	}
	return info.State.FirstSeq, info.State.LastSeq
}

func (s *randomSchedule) caughtUp() {
	s.t.Helper()
	for _, listener := range s.listeners {
		listener.rig.awaitSearches(s.t)
	}
	for _, listener := range s.listeners {
		if observed, err := listener.rig.deps.known.Observe(testwait.Context(s.t), untilGiveUp(s.t)); err != nil || !observed.CaughtUp {
			s.t.Fatalf("a listener's copy did not catch up: %+v, %v", observed, err)
		}
		testwait.Eventually(s.t, "each listener to know which sessions run", func() bool {
			return !slices.ContainsFunc(s.hosts, func(host *randomHost) bool {
				_, state := listener.rig.harness.sessions.Lookup(host.id)
				return (state == session.Live) != host.live
			})
		})
	}
}

func (s *randomSchedule) permits(mail *randomMail) bool {
	return mail.project != "PRIV" || !s.forbidden
}

func (h *randomHost) deliverable() []*randomMail {
	return slices.DeleteFunc(slices.Clone(h.mail), func(mail *randomMail) bool { return mail.settled || mail.gone })
}

func (s *randomSchedule) store() {
	for range 1 + s.rng.IntN(4) {
		host := s.hosts[s.rng.IntN(expiryRandomMailed)]
		subject, project, to := contracts.LegacyAgentSubject(host.id), "", []*randomHost{host}
		switch s.rng.IntN(5) {
		case 0:
			project = "PRIV"
		case 1:
			project = "INFRA"
		case 2:
			subject = expiryRandomTopic
			to = slices.DeleteFunc(slices.Clone(s.hosts), func(host *randomHost) bool { return len(host.topics) == 0 })
		case 3:
			subject, to = contracts.LegacyAgentSubject("ses_expiry_bystander"), nil
		}
		data := marshalListenerEnvelope(s.t, listenerTestEnvelope(subject, fmt.Sprintf("expiry-random-%d", len(s.steps))))
		if project != "" {
			data = routed(s.t, issueEvent(project, "comment.created", comment(project+"-1", "a comment")), subject, "")
		}
		ack, err := s.js.Publish(subject, data)
		if err != nil {
			s.t.Fatalf("store a message on %s: %v", subject, err)
		}
		for _, host := range to {
			host.mail = append(host.mail, &randomMail{sequence: ack.Sequence, project: project, doubt: host.unread})
		}
		s.logf("store %d on %s %s", ack.Sequence, subject, project)
	}
}

func (s *randomSchedule) expire(through uint64) {
	s.caughtUp()
	if err := s.js.PurgeStream(bus.Stream, &natsgo.StreamPurgeRequest{Sequence: through + 1}); err != nil {
		s.t.Fatalf("remove the messages through %d: %v", through, err)
	}
	for _, host := range s.hosts {
		for _, mail := range host.mail {
			mail.gone = mail.gone || mail.sequence <= through
		}
	}
	first, last := s.stream()
	s.logf("expire through %d: the stream holds %d to %d", through, first, last)
}

func (s *randomSchedule) expireSome() {
	first, last := s.stream()
	if last >= first {
		s.expire(first + uint64(s.rng.IntN(int(last-first)/2+1)))
	}
}

func (s *randomSchedule) cycle(listener *randomListener, early bool) session.ExpiryWalk {
	s.now = s.now.Add(expiryWalkLease + time.Second)
	if early {
		listener.probe.set(func() {
			listener.probe.after = func(write observedBucketWrite) {
				if !isWalkPlace(write.key) && !listener.rig.searching() {
					listener.clock.Advance(expiryWalkBudget / 4)
				}
			}
		})
	}
	before := s.place()
	first, _ := s.stream()
	err := listener.rig.relays.walkExpiry(testwait.Context(s.t), s.now)
	listener.probe.set(func() { listener.probe.after = nil })
	place := listener.rig.readPlace(s.t)
	s.logf("cycle at listener %d, early end %t: known from %d, through %d (%v)", slices.Index(s.listeners, listener), early, place.KnownFrom, place.Through, err)
	if before.StreamID != "" && place.KnownFrom != before.KnownFrom && (first <= before.Through+1 || place.KnownFrom != first) {
		s.t.Fatalf("a cycle moved known-from from %d to %d, with the walk through %d and the stream's first sequence at %d, want it moved only behind mail that left before the walk read it", before.KnownFrom, place.KnownFrom, before.Through, first)
	}
	return place
}

func (s *randomSchedule) place() session.ExpiryWalk {
	s.t.Helper()
	place, _, _, err := s.listeners[0].rig.deps.known.ReadExpiryWalk(testwait.Context(s.t))
	if err != nil {
		s.t.Fatalf("read the walk's place: %v", err)
	}
	return place
}

func (s *randomSchedule) frontTells(host *randomHost, place session.ExpiryWalk) bool {
	first, _ := s.stream()
	next := max(host.resume, host.passed) + 1
	return next < first && (place.StreamID == "" || next < place.KnownFrom || first > place.Through+1)
}

func (s *randomSchedule) hears(host *randomHost, key lossKey, how string) {
	s.t.Helper()
	if host.notice != nil && *host.notice == key {
		return
	}
	if host.confirmed[key] {
		s.failHost(host, "heard a notice by %s under %+v, which it had confirmed, so it shows nothing", how, key)
	}
	if host.notice != nil && s.permitted(host) {
		s.failHost(host, "heard %+v by %s before it confirmed %+v", key, how, *host.notice)
	}
	host.named = s.listeners[0].rig.reported(s.t, host.id, key)
	if host.heard[key] {
		host.notice = &key
		return
	}
	host.heard[key] = true
	lost := 0
	for _, mail := range host.mail {
		if !mail.gone || mail.settled || !s.permits(mail) {
			continue
		}
		calls := slices.ContainsFunc(host.named, func(loss session.ExpiryKey) bool { return s.names(loss, mail) })
		if !mail.told || calls && !mail.called {
			lost++
		}
		mail.told, mail.called = true, mail.called || calls
	}
	s.logf("  %s hears %+v by %s for %d losses, front %t, damages %d", host.id, key, how, lost, host.front, host.damages)
	if lost == 0 && !host.front {
		if host.damages == 0 {
			s.failHost(host, "lost nothing that it was not told of, and heard %+v by %s", key, how)
		}
		host.damages--
	}
	host.notice, host.front = &key, false
	host.notices++
}

func (s *randomSchedule) names(loss session.ExpiryKey, mail *randomMail) bool {
	streamID := s.listeners[0].rig.streamID(s.t)
	return loss == session.ExpiryKey{StreamID: streamID, Sequence: mail.sequence} ||
		loss.StreamID == session.AfterKeyStream(streamID) && loss.Sequence <= mail.sequence
}

func (s *randomSchedule) takeBack(host *randomHost) {
	s.t.Helper()
	if host.notice == nil {
		return
	}
	named := s.listeners[0].rig.reported(s.t, host.id, *host.notice)
	if len(named) == 0 {
		return
	}
	for _, loss := range host.named {
		if slices.Contains(named, loss) {
			continue
		}
		for _, mail := range host.mail {
			if mail.gone && !mail.settled && !s.permits(mail) && s.names(loss, mail) {
				mail.told, mail.called = false, false
				s.logf("  the notice %+v no longer tells %s of the loss of %d, which it may not read", *host.notice, host.id, mail.sequence)
			}
		}
	}
	host.named = named
}

func (s *randomSchedule) register(listener *randomListener, host *randomHost, resumes, confirms bool) {
	s.t.Helper()
	back := expiryReturn{topics: host.topics, confirms: true}
	if resumes {
		back.resume = &host.resume
	}
	place := s.place()
	host.front = host.front || s.frontTells(host, place)
	if confirms && host.notice != nil {
		back.confirmed = host.notice
		for _, named := range listener.rig.reported(s.t, host.id, *host.notice) {
			if strings.HasPrefix(named.StreamID, "front:") {
				host.passed = max(host.passed, named.Sequence)
			}
		}
		host.confirmed[*host.notice], host.notice = true, nil
	}
	s.logf("register %s at listener %d with resume %t (%d), confirming %+v", host.id, slices.Index(s.listeners, listener), resumes, host.resume, back.confirmed)
	listener.rig.sessionID = host.id
	joined := len(host.confirmed) == 0 && host.notice == nil && host.resume == 0 && !host.live && len(host.mail) == 0
	answer := listener.rig.comeBack(s.t, back)
	s.takeBack(host)
	if joined {
		host.resume = answer.start - 1
	}
	host.live, host.unread = true, false
	switch {
	case answer.gap && answer.key == nil:
		s.failHost(host, "confirms its gaps, and heard one with no key: %s", answer.raw)
	case answer.gap:
		s.hears(host, *answer.key, "an answer")
	case host.notice != nil && s.permitted(host):
		s.failHost(host, "was told %+v, has not confirmed it, and the answer does not repeat it: %s", *host.notice, answer.raw)
	default:
		for _, mail := range host.mail {
			if mail.gone && !mail.settled && !mail.told && !mail.doubt && s.permits(mail) && mail.sequence >= place.KnownFrom && mail.sequence <= place.Through {
				s.failHost(host, "lost the message at %d, which the walk had passed (known from %d, through %d), and its registration tells no gap: %s", mail.sequence, place.KnownFrom, place.Through, answer.raw)
			}
		}
	}
	s.caughtUp()
}

func (s *randomSchedule) permitted(host *randomHost) bool {
	return host.damages == 0 && !slices.ContainsFunc(host.mail, func(mail *randomMail) bool { return !s.permits(mail) })
}

func (s *randomSchedule) read(listener *randomListener) {
	s.t.Helper()
	live := slices.DeleteFunc(slices.Clone(s.hosts), func(host *randomHost) bool { return !host.live })
	standIns := map[string]*sessionStandIn{}
	finishes := map[string]uint64{}
	place := s.place()
	for _, host := range live {
		host.front = host.front || s.frontTells(host, place)
		readable := slices.DeleteFunc(host.deliverable(), func(mail *randomMail) bool { return !s.permits(mail) })
		if len(readable) > 0 && s.rng.IntN(5) > 0 {
			finishes[host.id] = readable[s.rng.IntN(len(readable))].sequence
		}
		for _, withheld := range host.deliverable() {
			if s.permits(withheld) {
				continue
			}
			for _, mail := range readable {
				if mail.sequence < withheld.sequence {
					finishes[host.id] = max(finishes[host.id], mail.sequence)
				}
			}
		}
		through, finished := finishes[host.id], map[uint64]bool{}
		for _, mail := range host.mail {
			finished[mail.sequence] = mail.settled
		}
		standIns[host.id] = startSessionStandIn(s.t, listener.rig.url, host.id, func(frame relayedFrame) []string {
			if frame.seq <= through || finished[frame.seq] {
				return answerDone(frame)
			}
			return []string{bus.RelayReplyReceived}
		})
	}
	s.logf("read at listener %d, finishing %v", slices.Index(s.listeners, listener), finishes)
	listener.rig.relays.setOwned(true)
	for _, host := range live {
		waiting := host.deliverable()
		seen := map[uint64]bool{}
		unfinished, floor := 0, uint64(0)
		for _, mail := range waiting {
			for s.permits(mail) && !seen[mail.sequence] {
				frame := standIns[host.id].receive(s.t, 1)[0]
				seen[frame.seq] = true
				if frame.msg.Header.Get(bus.RelayHeaderGap) == "" {
					continue
				}
				if frame.msg.Header.Get(bus.RelayHeaderGapStreamSeq) == "" {
					s.failHost(host, "confirms its gaps, and heard one with no key by the frame of %d", frame.seq)
				}
				sequence, err := strconv.ParseUint(frame.msg.Header.Get(bus.RelayHeaderGapStreamSeq), 10, 64)
				if err != nil {
					s.t.Fatalf("the frame of %d tells %s a gap whose key is unreadable: %v", frame.seq, host.id, frame.msg.Header)
				}
				s.hears(host, lossKey{StreamID: frame.msg.Header.Get(bus.RelayHeaderGapStreamID), Sequence: sequence}, "a frame")
			}
			switch {
			case !s.permits(mail) || mail.sequence <= finishes[host.id]:
				mail.settled = true
				if unfinished == 0 {
					floor = mail.sequence
				}
			default:
				unfinished++
			}
		}
		if len(waiting) > 0 {
			awaitAckState(s.t, listener.rig.consumers, host.id, unfinished, floor)
		}
		host.resume = max(host.resume, finishes[host.id])
	}
	listener.rig.relays.setOwned(false)
	testwait.Eventually(s.t, "the listener's relays to end", func() bool {
		listener.rig.relays.runs.mu.Lock()
		defer listener.rig.relays.runs.mu.Unlock()
		return listener.rig.relays.runs.n == 0
	})
	for _, host := range live {
		standIns[host.id].close()
		s.register(listener, host, true, false)
	}
}

func (s *randomSchedule) stop(listener *randomListener, host *randomHost) {
	s.t.Helper()
	s.logf("stop %s at listener %d", host.id, slices.Index(s.listeners, listener))
	awaitSessionConsumerStored(s.t, s.conn, host.id)
	listener.rig.deregister(s.t, host.id, "")
	listener.rig.awaitNoConsumer(s.t, host.id)
	host.live = false
	s.caughtUp()
	if s.reaper.IntN(2) != 0 {
		s.logf("no reaper marks the row of %s, and its resume record is gone", host.id)
		if err := s.js.PurgeStream(bus.Stream, &natsgo.StreamPurgeRequest{Subject: bus.SessionResumeSubject(host.id)}); err != nil {
			s.t.Fatalf("remove the resume record of %s: %v", host.id, err)
		}
		return
	}
	reapFollowedSession(s.t, listener.rig.sessionConsumerRig, host.id)
	follows := len(host.topics) > 0
	row, _, err := listener.rig.harness.registry.RefreshAtLeader(testwait.Context(s.t), host.id)
	if follows && (err != nil || !row.Stopped) || !follows && !errors.Is(err, natsgo.ErrKeyNotFound) {
		s.t.Fatalf("after the reaper's pass the stopped session %s, which follows %v, has the row %+v (%v), want it marked as stopped, or gone where the session follows nothing", host.id, host.topics, row, err)
	}
	for _, other := range s.listeners {
		testwait.Eventually(s.t, "each listener to hold the row of "+host.id+" as the reaper left it", func() bool {
			row, cached := other.rig.harness.registry.Cached(host.id)
			return cached == follows && row.Stopped == follows
		})
	}
}

func (s *randomSchedule) toggleAccess() {
	s.forbidden = !s.forbidden
	s.logf("PRIV forbidden: %t", s.forbidden)
	if s.forbidden {
		s.listeners[0].access.makePrivate(s.t, "PRIV")
	} else {
		s.listeners[0].access.makePublic(s.t, "PRIV")
	}
	s.listeners[1].access.read(s.t)
}

func (s *randomSchedule) miss() {
	first, last := s.stream()
	if last < first {
		return
	}
	s.clearMisses()
	listener := s.listener()
	drawn := s.rng.IntN(int(last-first) + 1)
	missed := missedRead{sequence: first + uint64(drawn), exact: s.rng.IntN(2) == 0, asks: pastEveryMessage, times: 1}
	if !missed.exact && s.rng.IntN(2) == 0 && missed.sequence < last {
		missed.asks, missed.filter = missed.sequence+1, ">"
	}
	if !missed.exact {
		through := s.place().Through
		var ahead []uint64
		for _, host := range s.hosts {
			for _, mail := range host.deliverable() {
				if mail.sequence > through && mail.sequence < last {
					ahead = append(ahead, mail.sequence)
				}
			}
		}
		if len(ahead) > 0 {
			missed.sequence = ahead[drawn%len(ahead)]
			missed.asks, missed.filter = missed.sequence+1, ">"
			for _, other := range s.listeners {
				if other != listener {
					other.misses.add(missed)
				}
			}
		}
	}
	listener.misses.add(missed)
	s.logf("miss one read of %d at listener %d, exact %t, asking for %d", missed.sequence, slices.Index(s.listeners, listener), missed.exact, missed.asks)
}

func (s *randomSchedule) clearMisses() {
	for _, listener := range s.listeners {
		listener.misses.clear()
	}
}

func (s *randomSchedule) damage(host *randomHost) {
	s.t.Helper()
	if _, err := s.bucket.Put(host.id, []byte(`{`)); err != nil {
		s.t.Fatalf("damage the record of %s: %v", host.id, err)
	}
	host.unread = true
	host.damages++
	for _, mail := range host.mail {
		mail.doubt = mail.doubt || !mail.settled && !mail.told
	}
	s.logf("damage the record of %s", host.id)
	s.caughtUp()
}

func (s *randomSchedule) step() {
	host := s.hosts[s.rng.IntN(expiryRandomMailed)]
	switch pick := s.rng.IntN(100); {
	case pick < 30:
		s.store()
	case pick < 42:
		s.expireSome()
	case pick < 60:
		s.cycle(s.listener(), s.rng.IntN(3) == 0)
		s.caughtUp()
	case pick < 68:
		s.read(s.listener())
	case pick < 82:
		listener := s.listener()
		s.register(listener, host, s.rng.IntN(3) > 0, s.rng.IntN(3) > 0)
		s.register(listener, s.quiet, true, true)
	case pick < 88 && host.live:
		s.stop(s.listener(), host)
	case pick < 91:
		s.toggleAccess()
	case pick < 96:
		s.miss()
	case pick < 98:
		s.damage(host)
	default:
		listener := s.listener()
		s.logf("restart listener %d", slices.Index(s.listeners, listener))
		listener.open(s.t)
		s.store()
		s.expireSome()
		s.register(listener, host, true, s.rng.IntN(2) == 0)
	}
}

func (s *randomSchedule) finish() (place session.ExpiryWalk) {
	s.clearMisses()
	if s.forbidden {
		s.toggleAccess()
	}
	pass := func() {
		for range 20 {
			_, last := s.stream()
			place = s.cycle(s.listener(), false)
			s.caughtUp()
			if place.Through >= last {
				return
			}
		}
		s.t.Fatalf("the walk stands at %+v after 20 whole cycles", place)
	}
	settle := func(host *randomHost) {
		s.register(s.listener(), host, true, true)
		for rounds := 0; host.notice != nil; rounds++ {
			if rounds == 10 {
				s.t.Fatalf("%s still hears notices after it confirmed %d in a row", host.id, rounds)
			}
			s.register(s.listener(), host, true, true)
		}
	}
	pass()
	for _, host := range s.hosts {
		settle(host)
	}
	for first, last := s.stream(); first <= last; first++ {
		s.expire(first)
		for _, host := range s.hosts {
			if slices.ContainsFunc(host.mail, func(mail *randomMail) bool { return mail.sequence == first && !mail.settled }) {
				settle(host)
			}
		}
	}
	pass()
	for _, host := range s.hosts {
		settle(host)
	}
	return place
}

func TestARandomScheduleTellsEachLossOnceAndNothingElse(t *testing.T) {
	t.Parallel()
	seeds := slices.Clone(expiryRandomSeeds)
	if more := os.Getenv(expiryRandomSeedsEnv); more != "" {
		count, err := strconv.ParseUint(more, 10, 32)
		if err != nil {
			t.Fatalf("%s holds %q, want a number of further seeds", expiryRandomSeedsEnv, more)
		}
		for seed := uint64(1); count > 0; seed++ {
			if !slices.Contains(seeds, seed) {
				seeds = append(seeds, seed)
				count--
			}
		}
	}
	for _, seed := range seeds {
		t.Run(fmt.Sprintf("seed=%d", seed), func(t *testing.T) {
			t.Parallel()
			s := newRandomSchedule(t, seed)
			s.cycle(s.listeners[0], false)
			s.caughtUp()
			for _, host := range s.hosts[:expiryRandomMailed] {
				s.register(s.listener(), host, false, false)
			}
			s.register(s.listeners[0], s.quiet, false, false)
			for range expiryRandomSteps {
				s.step()
			}
			place := s.finish()
			var owed, front, silent, doubted []string
			for _, host := range s.hosts {
				told, doubt := 0, false
				for _, mail := range host.mail {
					doubt = doubt || mail.doubt
					switch {
					case mail.told:
						told++
					case mail.gone && !mail.settled && !mail.doubt && mail.sequence >= place.KnownFrom:
						s.failHost(host, "lost the message at %d unread, at or after known-from %d, and never heard of it", mail.sequence, place.KnownFrom)
					}
				}
				switch {
				case doubt || host.damages > 0:
					doubted = append(doubted, host.id)
				case told > 0:
					owed = append(owed, host.id)
				case host.notices > 0:
					front = append(front, host.id)
				default:
					silent = append(silent, host.id)
				}
				if doubt && host.notices == 0 {
					s.t.Fatalf("the record of %s was replaced unread, and it heard no notice", host.id)
				}
			}
			t.Logf("seed %d: %d log lines; told of losses %v, told by the front alone %v, told nothing %v, may be told %v", seed, len(s.steps), owed, front, silent, doubted)
		})
	}
}
