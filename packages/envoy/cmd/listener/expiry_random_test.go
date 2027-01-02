//go:build testhooks

package main

import (
	"encoding/json"
	"fmt"
	"math/rand/v2"
	"net/http"
	"net/http/httptest"
	"os"
	"slices"
	"strconv"
	"strings"
	"sync"
	"testing"
	"time"

	natsgo "github.com/nats-io/nats.go"

	"github.com/sjawhar/envoy/clock/clocktest"
	"github.com/sjawhar/envoy/internal/bus"
	"github.com/sjawhar/envoy/internal/contracts"
	"github.com/sjawhar/envoy/internal/session"
	"github.com/sjawhar/envoy/internal/store"
	"github.com/sjawhar/envoy/internal/testnats"
	"github.com/sjawhar/envoy/internal/testwait"
)

const (
	expiryRandomSeedsEnv = "ENVOY_EXPIRY_RANDOM_SEEDS"
	expiryRandomSteps    = 45
	expiryRandomTopic    = "notifications.team.expiry-random"
	expiryRandomMailed   = 3
)

var expiryRandomSeeds = []uint64{9, 10, 24, 51, 55, 104}

type randomMail struct {
	sequence uint64
	project  string
	settled  bool
	withheld bool
	late     bool
	gone     bool
	told     bool
	called   bool
	namedBy  lossKey
	doubt    bool
	owed     bool
	missed   bool
	storedAt time.Time
	silentAt time.Time
}

type randomHost struct {
	id        string
	topics    []string
	live      bool
	resume    uint64
	passed    uint64
	mail      []*randomMail
	notice    *lossKey
	heard     map[lossKey]bool
	confirmed map[lossKey]bool
	unread    bool
	front     bool
	damages   int
	framed    bool
	vague     map[session.ExpiryKey]randomVague
	notices   int
	told      bool
	unmarked  bool
	old       bool
	possible  time.Time
	again     bool
}

// randomTime is the schedule's own time. It runs ahead of the server's by leaps, and a server's time stands in it where
// the schedule stood when the server wrote it, so each message is as old for the listeners as it is for the schedule.
type randomTime struct {
	mu    sync.Mutex
	leaps []randomLeap
}

type randomLeap struct {
	from  time.Time
	ahead time.Duration
}

func (c *randomTime) at(written time.Time) time.Time {
	c.mu.Lock()
	defer c.mu.Unlock()
	var ahead time.Duration
	for _, leap := range c.leaps {
		if written.Before(leap.from) {
			break
		}
		ahead = leap.ahead
	}
	return written.Add(ahead)
}

func (c *randomTime) now() time.Time { return c.at(time.Now().Round(0)) }

func (c *randomTime) pass(d time.Duration) {
	c.mu.Lock()
	defer c.mu.Unlock()
	if len(c.leaps) > 0 {
		d += c.leaps[len(c.leaps)-1].ahead
	}
	c.leaps = append(c.leaps, randomLeap{from: time.Now().Round(0), ahead: d})
}

// randomVague is a possible loss that a session was told of, under the notice key. It is cut where the session lost its
// access to that mail before it confirmed the notice.
type randomVague struct {
	key lossKey
	cut bool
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
	conn      *natsgo.Conn
	js        natsgo.JetStreamContext
	bucket    natsgo.KeyValue
	listeners []*randomListener
	hosts     []*randomHost
	quiet     *randomHost
	forbidden bool
	time      *randomTime
	maxAge    time.Duration
	steps     []string

	mu       sync.Mutex
	owed     map[string][]randomOwed
	answered map[string]map[uint64]time.Time
}

// randomOwed is what one stored write of a session's record owes that the write before it did not.
type randomOwed struct {
	at    time.Time
	newly []uint64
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
	s := &randomSchedule{t: t, rng: rand.New(rand.NewPCG(seed, 0)), time: &randomTime{}, owed: map[string][]randomOwed{}, answered: map[string]map[uint64]time.Time{}}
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
		s.listeners = append(s.listeners, newRandomListener(t, url, s.time.at))
	}
	info, err := js.StreamInfo(bus.Stream)
	if err != nil {
		t.Fatalf("read the stream's max_age: %v", err)
	}
	s.maxAge = info.Config.MaxAge
	if s.bucket, err = js.KeyValue(bus.KnownSessionBucket); err != nil {
		t.Fatalf("open the known-session bucket: %v", err)
	}
	s.followRecords()
	for i := range expiryRandomMailed + 1 {
		host := &randomHost{id: fmt.Sprintf("ses_expiry_random_%d", i), heard: map[lossKey]bool{}, confirmed: map[lossKey]bool{}, vague: map[session.ExpiryKey]randomVague{}}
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

func (s *randomSchedule) followRecords() {
	s.t.Helper()
	writes, err := s.bucket.WatchAll()
	if err != nil {
		s.t.Fatalf("follow the known-session bucket: %v", err)
	}
	s.t.Cleanup(func() { _ = writes.Stop() })
	go func() {
		before := map[string][]uint64{}
		for write := range writes.Updates() {
			if write == nil {
				continue
			}
			var record session.KnownSession
			var owed []uint64
			if json.Unmarshal(write.Value(), &record) == nil && record.Expiry != nil {
				owed = expirySequences(record.Expiry.Owed)
			}
			newly := slices.DeleteFunc(slices.Clone(owed), func(sequence uint64) bool { return slices.Contains(before[write.Key()], sequence) })
			before[write.Key()] = owed
			if len(newly) > 0 {
				s.mu.Lock()
				s.owed[write.Key()] = append(s.owed[write.Key()], randomOwed{at: write.Created(), newly: newly})
				s.mu.Unlock()
			}
		}
	}()
}

const unsavedAnswerLine = "session relay could not record a settled message; if it expires, the session can be told that messages may be missing"

// notKept reports whether the listener did not keep that host's message at sequence is settled: it gave the write up, or
// a judgement's write owes the message again although it was stored after the answer.
func (s *randomSchedule) notKept(host *randomHost, sequence uint64) bool {
	for _, listener := range s.listeners {
		if len(linesIn(listener.rig.harness.logs.String(), unsavedAnswerLine, map[string]any{"session_id": host.id, "stream_seq": float64(sequence)})) > 0 {
			return true
		}
	}
	s.mu.Lock()
	defer s.mu.Unlock()
	answered, known := s.answered[host.id][sequence]
	return known && slices.ContainsFunc(s.owed[host.id], func(write randomOwed) bool {
		return write.at.After(answered) && slices.Contains(write.newly, sequence)
	})
}

func newRandomListener(t *testing.T, url string, at func(time.Time) time.Time) *randomListener {
	t.Helper()
	l := &randomListener{misses: &missedReads{}, clock: clocktest.New(time.Now()), tokens: map[string]string{}}
	if !strings.Contains(t.Name(), "clock=still") && !strings.Contains(t.Name(), "clock=20_ms_at_each_look_in_awaitRead") {
		l.letWritesTryAgain(t)
	}
	server := testnats.StartPublishRewriteRelayOn(t, url, storedReads, l.misses.rewrite)
	server.ShiftTimes(at)
	client := relayRigClient(t, server.URL(), bus.WithKeepInterval(backgroundReadsHeld))
	relay := newRelayRigUnownedOn(t, client, server.URL(), relayPauseFirst, relayPauseMax)
	relay.url = url
	relay.relays.clock = l.clock
	read := time.Now()
	l.access = newPrivateRigWith(t, privateRigOptions{relay: relay, now: func() time.Time { return read }})
	l.access.relays.clearOwned(nil)
	l.rig = unwalkedExpiryRigOn(t, l.access.relayRig)
	l.open(t)
	l.rig.send = func(t *testing.T, body string) *httptest.ResponseRecorder {
		t.Helper()
		return l.access.call(t, http.MethodPost, l.tokens[l.rig.sessionID], "/v1/interests/subscribe", body)
	}
	return l
}

func (l *randomListener) letWritesTryAgain(t *testing.T) {
	ended, stopped := make(chan struct{}), make(chan struct{})
	t.Cleanup(func() {
		close(ended)
		<-stopped
	})
	go func() {
		defer close(stopped)
		looks := time.NewTicker(expiryWriteWait)
		defer looks.Stop()
		for {
			select {
			case <-ended:
				return
			case <-looks.C:
				l.clock.AdvanceWhen(func(now time.Time, armed []time.Time) (time.Time, bool) {
					if len(armed) == 0 || armed[0].After(now.Add(expiryWriteWaitMax)) {
						return now, false
					}
					return armed[0], true
				})
			}
		}
	}()
}

func (l *randomListener) open(t *testing.T) {
	t.Helper()
	l.probe = &bucketWriteProbe{}
	l.rig.serve(openKnownSessionsOn(t, l.rig.harness.client.Conn, time.Now, session.WithKnownSessionBucketWrap(l.probe.wrap)))
	l.rig.relays.expiry.revision, l.rig.relays.expiry.stopped, l.rig.relays.expiry.floors = 0, session.ExpiryKey{}, nil
	l.rig.relays.expiry.marks.Store(nil)
	l.rig.elsewhere = activeElsewhere(l.rig.relays)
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
	return slices.DeleteFunc(slices.Clone(h.mail), func(mail *randomMail) bool { return mail.settled || mail.gone || mail.missed })
}

func (s *randomSchedule) store() {
	for range 1 + s.rng.IntN(4) {
		s.time.pass(time.Duration(s.rng.IntN(150)) * time.Minute)
		s.leave()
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
			data = dispatchComment(s.t, project, "a comment", subject, "")
		}
		ack, err := s.js.Publish(subject, data)
		if err != nil {
			s.t.Fatalf("store a message on %s: %v", subject, err)
		}
		for _, host := range to {
			host.mail = append(host.mail, &randomMail{sequence: ack.Sequence, project: project, doubt: host.unread, storedAt: s.time.now()})
		}
		s.logf("store %d on %s %s", ack.Sequence, subject, project)
	}
}

// leave takes the mail over the stream's max_age out of it, oldest first and one by one, as its age does.
func (s *randomSchedule) leave() {
	s.t.Helper()
	from := uint64(0)
	for {
		info, err := s.js.StreamInfo(bus.Stream)
		if err != nil {
			s.t.Fatalf("read the stream: %v", err)
		}
		first := info.State.FirstSeq
		if info.State.Msgs == 0 || s.time.now().Sub(s.time.at(info.State.FirstTime)) < s.maxAge {
			if from > 0 {
				s.gone(first)
				s.logf("mail left from %d on: the stream holds %d to %d", from, first, info.State.LastSeq)
			}
			break
		}
		if from == 0 {
			from = first
			s.noteOwed()
		}
		if err := s.js.DeleteMsg(bus.Stream, first); err != nil {
			s.t.Fatalf("remove the message at %d, which is over the stream's max_age: %v", first, err)
		}
	}
	for _, host := range s.hosts {
		host.old = host.old || s.waitsOld(host)
	}
}

func (s *randomSchedule) noteOwed() {
	s.caughtUp()
	streamID := s.listeners[0].rig.streamID(s.t)
	for _, host := range s.hosts {
		record, _, err := s.listeners[0].rig.deps.known.Read(testwait.Context(s.t), host.id)
		for _, mail := range host.mail {
			mail.owed = mail.owed || err == nil && record.Expiry.Owes(session.ExpiryKey{StreamID: streamID, Sequence: mail.sequence})
		}
	}
}

func (s *randomSchedule) gone(first uint64) {
	for _, host := range s.hosts {
		for _, mail := range host.mail {
			mail.gone = mail.gone || mail.sequence < first
		}
	}
}

// waitsOld reports whether host has unread mail that a listener takes for old, as a session has that catches up.
func (s *randomSchedule) waitsOld(host *randomHost) bool {
	old := expiryOld(s.time.now(), s.maxAge)
	return slices.ContainsFunc(host.mail, func(mail *randomMail) bool { return !mail.settled && !mail.storedAt.After(old) })
}

// pass lets time go by. A listener walks every few hours of it, and now and then a turn is left out.
func (s *randomSchedule) pass(hours int) {
	for hours > 0 {
		turn := min(hours, 1+s.rng.IntN(8))
		hours -= turn
		s.time.pass(time.Duration(turn) * time.Hour)
		s.logf("%d hours pass", turn)
		s.leave()
		if s.rng.IntN(5) > 0 {
			s.cycle(s.listener(), s.rng.IntN(3) == 0)
			s.caughtUp()
		}
	}
}

func (s *randomSchedule) cycle(listener *randomListener, early bool) session.ExpiryWalk {
	s.time.pass(expiryWalkLease + time.Second)
	if early {
		listener.probe.set(func() {
			listener.probe.after = func(write observedBucketWrite) {
				if !isWalkPlace(write.key) {
					listener.clock.Advance(expiryWalkBudget / 4)
				}
			}
		})
	}
	before := s.place()
	first, _ := s.stream()
	s.wind(listener)
	err := listener.rig.walkAt(testwait.Context(s.t), listener.clock.Now())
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

// wind sets listener's clock to the schedule's time.
func (s *randomSchedule) wind(listener *randomListener) {
	if now := s.time.now(); now.After(listener.clock.Now()) {
		listener.clock.Set(now)
	}
}

// repeats is a notice that host has not confirmed and is given again. It leaves out each of its losses that the session
// may not read now, since its confirmation would end such a loss untold if the first answer never came. Once the session
// may read that mail again, a later notice tells the same loss once more, and no other.
func (s *randomSchedule) repeats(host *randomHost) {
	for _, mail := range host.mail {
		if host.notice != nil && mail.namedBy == *host.notice && !s.permits(mail) {
			mail.called = false
		}
	}
	for loss, told := range host.vague {
		if host.notice != nil && told.key == *host.notice && s.forbidden {
			host.vague[loss] = randomVague{key: told.key, cut: true}
		}
	}
}

// tellsAgain notes the possible losses among vague, and reports whether each was cut from an earlier notice. A session
// hears of one a second time only then. Once its notice is confirmed, a later loss can take the same number.
func (s *randomSchedule) tellsAgain(host *randomHost, key lossKey, vague []session.ExpiryKey) bool {
	s.t.Helper()
	again := true
	for _, loss := range vague {
		told, before := host.vague[loss]
		if before && !told.cut && !host.confirmed[told.key] {
			s.failHost(host, "heard of the possible loss %+v by %+v, which it has not confirmed, and again by %+v with its access unchanged", loss, told.key, key)
		}
		again = again && told.cut
		host.vague[loss] = randomVague{key: key}
	}
	return again
}

// mayHear holds a notice of a possible loss that was none to what a session may be told: only one that had old mail to
// catch up on, once an hour while it does, and once more when it has.
func (s *randomSchedule) mayHear(host *randomHost, key lossKey) {
	s.t.Helper()
	now := s.time.now()
	switch {
	case !host.old:
		s.failHost(host, "lost nothing and had no old mail to catch up on, and heard of a possible loss by %+v", key)
	case now.Sub(host.possible) >= session.ExpiryLossPatience:
		host.possible, host.again = now, false
	case host.again:
		s.failHost(host, "lost nothing and heard of a possible loss for the third time within %s, by %+v", now.Sub(host.possible), key)
	default:
		host.again = true
	}
	host.old = s.waitsOld(host) || s.quietSession(host)
}

// quietSession reports whether the last message that host answered was over 48 hours old then. On one server the listener takes
// such a session for one that catches up until it answers a new message: a consumer with one copy reports its last
// delivery, and not how far it has looked.
func (s *randomSchedule) quietSession(host *randomHost) bool {
	for _, mail := range slices.Backward(host.mail) {
		if mail.settled || mail.gone {
			return mail.settled && mail.late
		}
	}
	return false
}

func (s *randomSchedule) hears(host *randomHost, key lossKey, how string) {
	s.t.Helper()
	if host.notice != nil && *host.notice == key {
		return
	}
	if host.confirmed[key] {
		s.failHost(host, "heard a notice by %s under %+v, which it had confirmed, so it shows nothing", how, key)
	}
	// The front's gap grows, under a key of its own each time, when more mail leaves that no listener has read.
	front := strings.HasPrefix(key.StreamID, "front:")
	if host.notice != nil && s.permitted(host) && !(front && host.front) {
		s.failHost(host, "heard %+v by %s before it confirmed %+v", key, how, *host.notice)
	}
	if host.heard[key] {
		host.notice = &key
		return
	}
	host.heard[key] = true
	named := s.listeners[0].rig.reported(s.t, host.id, key)
	streamID := s.listeners[0].rig.streamID(s.t)
	lost, settled := 0, 0
	for _, mail := range host.mail {
		if mail.settled && slices.Contains(named, session.ExpiryKey{StreamID: streamID, Sequence: mail.sequence}) {
			settled++
			if !testwait.Holds(answerSoon, testwait.Poll, func() bool { return s.notKept(host, mail.sequence) }) {
				s.failHost(host, "settled the message at %d, which the listener kept, and heard by %+v that it is lost", mail.sequence, key)
			}
			s.logf("  %s hears of the message at %d, whose answer was not kept", host.id, mail.sequence)
		}
		if !mail.gone || mail.settled || !s.permits(mail) {
			continue
		}
		calls := slices.ContainsFunc(named, func(loss session.ExpiryKey) bool {
			return loss == session.ExpiryKey{StreamID: streamID, Sequence: mail.sequence} ||
				loss.StreamID == session.AfterKeyStream(streamID) && loss.Sequence <= mail.sequence
		})
		if !mail.told || calls && !mail.called {
			lost++
		}
		mail.told, mail.called = true, mail.called || calls
		if calls {
			mail.namedBy = key
		}
	}
	vague := slices.DeleteFunc(slices.Clone(named), func(loss session.ExpiryKey) bool {
		return loss.StreamID != session.AfterKeyStream(streamID)
	})
	possible := len(host.mail) > 0 && len(vague) > 0
	again := s.tellsAgain(host, key, vague)
	s.logf("  %s hears %+v by %s for %d losses, front %t, possible %t, damages %d", host.id, key, how, lost, host.front, possible, host.damages)
	switch {
	case lost > 0 || host.front:
	case possible && again:
	case !possible && settled > 0:
	case possible:
		s.mayHear(host, key)
	case front && host.unread && !host.framed && how == "a frame":
		// A damaged record is told two times at most: with the next frame, as the front's gap, and by the registration that
		// replaces the record.
		host.framed = true
	default:
		if host.damages == 0 || how != "an answer" {
			s.failHost(host, "lost nothing that it was not told of, and heard %+v by %s", key, how)
		}
		host.damages--
	}
	host.notice, host.front, host.told = &key, false, true
	host.notices++
}

func (s *randomSchedule) register(listener *randomListener, host *randomHost, resumes, confirms bool) {
	s.t.Helper()
	back := expiryReturn{topics: host.topics, confirms: true}
	if resumes {
		back.resume = &host.resume
	}
	s.wind(listener)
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
	if joined {
		host.resume = answer.start - 1
	}
	for _, mail := range host.deliverable() {
		if mail.sequence >= answer.start {
			continue
		}
		if !host.unmarked || back.resume != nil && *back.resume > 0 {
			s.failHost(host, "comes back, and its consumer begins at %d, past its unread message at %d: %s", answer.start, mail.sequence, answer.raw)
		}
		mail.missed, mail.doubt = true, true
	}
	for _, mail := range host.mail {
		// A consumer made at the session's own resume point hands out once more what the listener withheld after that point.
		if !host.live && mail.withheld && !mail.gone && mail.sequence >= answer.start {
			mail.settled = false
		}
	}
	host.live, host.unread, host.unmarked, host.framed = true, false, false, false
	s.repeats(host)
	switch {
	case answer.gap && answer.key == nil:
		s.failHost(host, "confirms its gaps, and heard one with no key: %s", answer.raw)
	case answer.gap:
		s.hears(host, *answer.key, "an answer")
	case host.notice != nil && s.permitted(host):
		s.failHost(host, "was told %+v, has not confirmed it, and the answer does not repeat it: %s", *host.notice, answer.raw)
	default:
		for _, mail := range host.mail {
			if host.told || !mail.gone || mail.settled || mail.told || mail.doubt || mail.withheld || !s.permits(mail) || mail.sequence < place.KnownFrom || mail.sequence > place.Through {
				continue
			}
			if mail.owed || !mail.silentAt.IsZero() && s.time.now().Sub(mail.silentAt) > session.ExpiryLossPatience {
				s.failHost(host, "lost the message at %d, which the walk had passed (known from %d, through %d; recorded as owed %t; first left out %s ago), and its registration tells no gap: %s", mail.sequence, place.KnownFrom, place.Through, mail.owed, s.time.now().Sub(mail.silentAt), answer.raw)
			}
			if mail.silentAt.IsZero() {
				mail.silentAt = s.time.now()
			}
		}
	}
	s.caughtUp()
}

func (s *randomSchedule) losesTries(listener *randomListener) {
	var mu sync.Mutex
	lost := map[string]int{}
	listener.probe.set(func() {
		listener.probe.beforeSend = func(kind, key string) error {
			mu.Lock()
			defer mu.Unlock()
			if kind != "Update" || isWalkPlace(key) || lost[key] == 3 {
				return nil
			}
			lost[key]++
			if lost[key] == 3 {
				s.t.Logf("the record of %s lost its tries to another write", key)
			}
			return &natsgo.APIError{Code: 400, ErrorCode: natsgo.JSErrCodeStreamWrongLastSequence, Description: "wrong last sequence"}
		}
	})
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
		through, answered := finishes[host.id], map[uint64]time.Time{}
		s.mu.Lock()
		if s.answered[host.id] == nil {
			s.answered[host.id] = answered
		}
		answered = s.answered[host.id]
		for _, mail := range host.deliverable() {
			if !s.permits(mail) {
				answered[mail.sequence] = time.Now()
			}
		}
		s.mu.Unlock()
		standIns[host.id] = startSessionStandIn(s.t, listener.rig.url, host.id, func(frame relayedFrame) []string {
			if frame.seq <= through {
				s.mu.Lock()
				defer s.mu.Unlock()
				answered[frame.seq] = time.Now()
				return answerDone(frame)
			}
			return []string{bus.RelayReplyReceived}
		})
	}
	s.wind(listener)
	s.logf("read at listener %d, finishing %v", slices.Index(s.listeners, listener), finishes)
	s.losesTries(listener)
	began := time.Now()
	listener.rig.relays.setOwned(endlessTerm())
	for _, host := range live {
		s.repeats(host)
		notices := host.notices
		waiting := host.deliverable()
		seen := map[uint64]bool{}
		unfinished := 0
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
				mail.settled, mail.withheld = true, mail.withheld || !s.permits(mail)
				mail.late = s.time.now().Sub(mail.storedAt) >= s.maxAge*2/3
			default:
				unfinished++
			}
		}
		if len(waiting) > 0 {
			s.awaitRead(listener, host, waiting[len(waiting)-1].sequence, unfinished)
			s.requireHeld(listener, host, began, finishes[host.id])
			s.judge(listener, host)
		}
		host.resume = max(host.resume, finishes[host.id])
		host.told = host.told && (finishes[host.id] == 0 || host.notices > notices)
	}
	listener.rig.relays.clearOwned(nil)
	testwait.Eventually(s.t, "the listener's relays to end", func() bool {
		listener.rig.relays.runs.mu.Lock()
		defer listener.rig.relays.runs.mu.Unlock()
		return listener.rig.relays.runs.n == 0
	})
	listener.probe.set(func() { listener.probe.beforeSend = nil })
	for _, host := range live {
		standIns[host.id].close()
		s.register(listener, host, true, false)
	}
}

// judge is what the next cycle of the listener that runs host does with host's record. The listener that leads the walk
// runs none of the hosts, so its cycles leave each record as the session's answers left it.
func (s *randomSchedule) judge(listener *randomListener, host *randomHost) {
	s.t.Helper()
	relays := listener.rig.relays
	if record, _ := listener.rig.deps.known.Get(host.id); !record.Expiry.Unsettled() {
		return
	}
	look, err := relays.lookAtOneExpiry(testwait.Context(s.t), host.id)
	if err == nil {
		err = relays.reconcileExpiry(testwait.Context(s.t), host.id, relays.expiryReadOf(host.id, look))
	}
	s.logf("  listener %d judges the record of %s by its consumer (%v)", slices.Index(s.listeners, listener), host.id, err)
}

// awaitRead waits until host's consumer has handed out the mail through last and waits for unfinished answers only. The
// acknowledgement floor cannot tell this: the server leaves it where a purge put it until nothing is pending, if the
// purge removed a message that had been delivered again.
func (s *randomSchedule) awaitRead(listener *randomListener, host *randomHost, last uint64, unfinished int) {
	s.t.Helper()
	testwait.Until(s.t, fmt.Sprintf("the consumer of %s to hand out its mail through %d and wait for %d answers", host.id, last, unfinished), func() (string, bool) {
		if strings.Contains(s.t.Name(), "clock=20_ms_at_each_look_in_awaitRead") {
			listener.clock.Advance(20 * time.Millisecond)
		}
		info, err := listener.rig.consumers.Info(testwait.Context(s.t), host.id)
		if err != nil {
			s.t.Fatalf("read the consumer of %s: %v", host.id, err)
		}
		return fmt.Sprintf("handed out through %d, %d answers missing", info.Delivered.Stream, info.NumAckPending),
			info.Delivered.Stream >= last && info.NumAckPending == unfinished
	})
}

// requireHeld fails a read since began that waited for an acknowledgement, unless the listener held the first answer after
// a notice because its write failed. It holds one answer of a session at most, and acknowledges that one when the server
// hands the message out again.
func (s *randomSchedule) requireHeld(listener *randomListener, host *randomHost, began time.Time, finished uint64) {
	s.t.Helper()
	waited := time.Since(began)
	if waited < bus.SessionConsumerAckWait/2 {
		return
	}
	held := slices.DeleteFunc(linesIn(listener.rig.harness.logs.String(), heldAnswerLine, map[string]any{"session_id": host.id}), func(line map[string]any) bool {
		at, err := time.Parse(time.RFC3339Nano, fmt.Sprint(line["time"]))
		return err != nil || at.Before(began)
	})
	if len(held) != 1 || held[0]["stream_seq"].(float64) > float64(finished) {
		s.failHost(host, "waited %s for its answers through %d to be acknowledged, and the listener held %v, want one held answer", waited, finished, held)
	}
	s.logf("  %s waited %s for the held answer to %v", host.id, waited, held[0]["stream_seq"])
}

func (s *randomSchedule) stop(listener *randomListener, host *randomHost) {
	s.t.Helper()
	s.logf("stop %s at listener %d", host.id, slices.Index(s.listeners, listener))
	awaitSessionConsumerStored(s.t, s.conn, host.id)
	listener.rig.deregister(s.t, host.id, "")
	listener.rig.awaitNoConsumer(s.t, host.id)
	host.live, host.told, host.unmarked = false, false, s.rng.IntN(5) == 0
	s.caughtUp()
	s.cleanUp()
}

// cleanUp marks each session that is gone as stopped, as a listener does within minutes, but for those that come back
// before it. Such a session whose saved place has left the stream begins at the first message on its own subject: the
// posts before that never reach it.
func (s *randomSchedule) cleanUp() {
	s.t.Helper()
	comesBackFirst := func(sessionID string) (bool, error) {
		return slices.ContainsFunc(s.hosts, func(host *randomHost) bool { return host.id == sessionID && (host.live || host.unmarked) }), nil
	}
	registry := s.listeners[0].rig.harness.registry
	testwait.Eventually(s.t, "each listener to know which sessions are marked as stopped", func() bool {
		if _, err := registry.Reap(testwait.Context(s.t), comesBackFirst, interestLastWrite(registry), -store.InterestRefreshAge-time.Hour); err != nil {
			s.t.Fatalf("mark the sessions that are gone as stopped: %v", err)
		}
		return !slices.ContainsFunc(s.hosts, func(host *randomHost) bool {
			return !host.live && !host.unmarked && slices.ContainsFunc(s.listeners, func(listener *randomListener) bool {
				row, held := listener.rig.harness.registry.Cached(host.id)
				return held && !row.Stopped
			})
		})
	})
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
	if last == 0 || last < first {
		return
	}
	s.clearMisses()
	listener := s.listener()
	drawn := s.rng.IntN(int(last-first) + 1)
	missed := missedRead{sequence: first + uint64(drawn), exact: true, asks: pastEveryMessage, times: 1}
	listener.misses.add(missed)
	s.logf("miss one read of %d at listener %d", missed.sequence, slices.Index(s.listeners, listener))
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
	case pick < 52:
		s.pass(1 + s.rng.IntN(20))
	case pick < 56:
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
		s.time.pass(session.ExpiryLossPatience)
		s.leave()
		s.store()
		s.register(listener, host, true, s.rng.IntN(2) == 0)
	}
}

// finish lets all mail grow old and leave, with a whole walk before any does, and has each session take what it is told.
func (s *randomSchedule) finish() (place session.ExpiryWalk) {
	s.clearMisses()
	if s.forbidden {
		s.toggleAccess()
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
	unread := func(host *randomHost) int { return len(host.deliverable()) }
	place = s.cycle(s.listener(), false)
	s.caughtUp()
	for _, host := range s.hosts {
		settle(host)
	}
	for turns := 0; slices.ContainsFunc(s.hosts, func(host *randomHost) bool { return unread(host) > 0 }); turns++ {
		if turns == 20 {
			s.t.Fatal("after 80 hours with no new mail the stream still holds mail of a session")
		}
		before := map[string]int{}
		for _, host := range s.hosts {
			before[host.id] = unread(host)
		}
		s.time.pass(4 * time.Hour)
		s.logf("4 hours pass")
		s.leave()
		place = s.cycle(s.listener(), false)
		s.caughtUp()
		for _, host := range s.hosts {
			if unread(host) < before[host.id] {
				settle(host)
			}
		}
	}
	s.time.pass(session.ExpiryLossPatience + time.Minute)
	place = s.cycle(s.listener(), false)
	s.caughtUp()
	for _, host := range s.hosts {
		settle(host)
		s.stop(s.listener(), host)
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
	type course struct {
		seed  uint64
		clock string
	}
	courses := []course{{60208, "still"}, {9, "still"}}
	for _, seed := range append(seeds, 60208) {
		courses = append(courses, course{seed, "20 ms at each look in awaitRead"}, course{seed, "repaired"})
	}
	for _, course := range courses {
		seed := course.seed
		t.Run(fmt.Sprintf("seed=%d,clock=%s", seed, course.clock), func(t *testing.T) {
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
					case mail.gone && !mail.settled && !mail.doubt && !mail.withheld && mail.sequence >= place.KnownFrom:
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
