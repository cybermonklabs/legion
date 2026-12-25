//go:build natslive

package catchup_test

import (
	"context"
	"encoding/json"
	"errors"
	"log/slog"
	"slices"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"github.com/nats-io/nats.go/jetstream"

	"github.com/sjawhar/envoy/internal/bus"
	"github.com/sjawhar/envoy/internal/catchup"
	"github.com/sjawhar/envoy/internal/catchup/catchuptest"
	"github.com/sjawhar/envoy/internal/id"
	"github.com/sjawhar/envoy/internal/testnats"
	"github.com/sjawhar/envoy/internal/testwait"
	"github.com/sjawhar/envoy/listenerwire"
	"github.com/sjawhar/envoy/listenerwire/native"
)

const (
	sightingWindow = 2 * time.Second
	sightingDrop   = 10 * time.Second
	transfersKV    = "KV_" + native.TransfersBucket
)

type sightingRead struct {
	sid     string
	outcome catchup.KeySightingOutcome
	at      time.Time
}

type sightingReads struct {
	mu    sync.Mutex
	items []sightingRead
	read  int
	added chan struct{}
	on    func(sightingRead)
}

func (s *sightingReads) add(read sightingRead) {
	s.mu.Lock()
	on := s.on
	s.mu.Unlock()
	if on != nil {
		on(read)
	}
	s.mu.Lock()
	s.items = append(s.items, read)
	added := s.added
	s.added = make(chan struct{})
	s.mu.Unlock()
	close(added)
}

func (s *sightingReads) onRead(f func(sightingRead)) {
	s.mu.Lock()
	defer s.mu.Unlock()
	s.on = f
}

func (s *sightingReads) next(t *testing.T, sid string, want catchup.KeySightingOutcome, within time.Duration, skipping ...catchup.KeySightingOutcome) sightingRead {
	t.Helper()
	end := time.Now().Add(within)
	for {
		s.mu.Lock()
		for s.read < len(s.items) {
			item := s.items[s.read]
			s.read++
			if item.sid != sid || item.outcome != want && containsOutcome(skipping, item.outcome) {
				continue
			}
			s.mu.Unlock()
			if item.outcome != want {
				t.Fatalf("the next confirming read of %s's missing-key sighting %s, want one that %s", sid, item.outcome, want)
			}
			return item
		}
		added := s.added
		s.mu.Unlock()
		left := time.Until(end)
		if left <= 0 {
			t.Fatalf("no confirming read of %s's missing-key sighting %s within %s", sid, want, within)
		}
		testwait.Within[struct{}](added, left)
	}
}

func containsOutcome(outcomes []catchup.KeySightingOutcome, outcome catchup.KeySightingOutcome) bool {
	return slices.Contains(outcomes, outcome)
}

func startSightings(t *testing.T, r *rig, drop time.Duration) (*gate, *sightingReads) {
	t.Helper()
	return startSightingsWith(t, r, drop, catchup.Hooks{})
}

func startSightingsWith(t *testing.T, r *rig, drop time.Duration, hooks catchup.Hooks, env ...string) (*gate, *sightingReads) {
	t.Helper()
	histories := catchuptest.NewHistories()
	logs := &logLines{}
	reads := &sightingReads{added: make(chan struct{})}
	a := r.start("a", 0, replicaConfig{histories: histories, logger: slog.New(slog.NewJSONHandler(logs, nil)), hooks: hooks, env: env, configure: func(c *catchup.Config) {
		catchup.SetKeySightingTimes(c, sightingWindow, drop)
		catchup.SetKeySightingReads(c, func(sid string, outcome catchup.KeySightingOutcome) {
			reads.add(sightingRead{sid: sid, outcome: outcome, at: time.Now()})
		})
	}})
	return &gate{t: t, r: r, a: a, histories: histories, logs: logs, sid: rigSession, keyState: native.TransferOpen}, reads
}

func transferKeySubject(t *testing.T, sid string) string {
	t.Helper()
	subject, err := native.TransferKeySubject(sid)
	if err != nil {
		t.Fatal(err)
	}
	return subject
}

func (g *gate) missing() [3]int64 {
	g.t.Helper()
	return [3]int64{
		counter(g.t, g.a.service, catchup.TransferKeyMissingSeries),
		counter(g.t, g.a.service, catchup.TransferKeyMissingHeldSeries),
		counter(g.t, g.a.service, catchup.TransferKeyLatchPlaceSeries),
	}
}

func (g *gate) missingIs(what string, want [3]int64) {
	g.t.Helper()
	if got := g.missing(); got != want {
		g.t.Errorf("%s: the missing-key counter, the gauge and the latch-place counter read %d, %d and %d, want %d, %d and %d", what, got[0], got[1], got[2], want[0], want[1], want[2])
	}
}

func (g *gate) latched(transferID string, place uint64) native.Transfer {
	g.t.Helper()
	move := transition(catchup.ProfileNative, place, moveReason(g.t, transferID))
	g.histories.Set(g.sid, catchup.ProfileReading{Head: catchuptest.HistoryHead, Baseline: catchup.Profile{Name: catchup.ProfileLegacy, Version: "1"}, Newest: move, NewestMove: move})
	g.keyState = native.TransferOpen
	open := g.key(native.TransferOpen, transferID, "")
	open.Commit.Transition.Place = place
	g.put(open)
	c, answer := g.register(0, nil)
	g.activation(c, answer, open)
	latchIs(g.t, g.r, "the activation", g.sid, &listenerwire.CatchupSlotLatch{Transfer: transferID, Place: place})
	g.keyState = native.TransferActivated
	right := g.key(native.TransferActivated, transferID, "")
	right.Commit.Transition.Place = place
	return g.put(right)
}

func (g *gate) another(transferID string) {
	g.t.Helper()
	g.r.writer.Transfer(g.key(native.TransferActivated, transferID, ""))
}

func (g *gate) deleteKey() {
	g.t.Helper()
	transfers, err := g.r.js.KeyValue(testnats.Context(g.t), native.TransfersBucket)
	if err != nil {
		g.t.Fatal(err)
	}
	key, err := native.TransferKey(g.sid)
	if err != nil {
		g.t.Fatal(err)
	}
	if err := transfers.Delete(testnats.Context(g.t), key); err != nil {
		g.t.Fatalf("delete the session's transfer key: %v", err)
	}
}

func (g *gate) pending(index int) time.Time {
	g.t.Helper()
	began := time.Now()
	_, answer := g.register(index, nil)
	if answer.Refusal == nil || answer.Refusal.Refused != string(listenerwire.CatchupRefusalTransferPending) {
		raw, _ := json.Marshal(answer)
		g.t.Fatalf("the session's registration was answered %s, want transfer_pending", raw)
	}
	return began
}

func (g *gate) counted(reads *sightingReads, since time.Time, want [3]int64, errorsBefore int, skipping ...catchup.KeySightingOutcome) sightingRead {
	g.t.Helper()
	read := reads.next(g.t, g.sid, catchup.KeySightingCounted, 3*sightingWindow, skipping...)
	if after := read.at.Sub(since); after < sightingWindow {
		g.t.Errorf("the confirming read counted the sighting %s after the read that recorded it, before the window of %s", after, sightingWindow)
	}
	g.missingIs("after the confirming read that counted the sighting", want)
	lines := g.logs.naming("ERROR", g.sid)
	if len(lines) != errorsBefore+1 {
		g.t.Errorf("the replica logged %d errors naming %s after the count, want %d\n%s", len(lines), g.sid, errorsBefore+1, g.logs)
		return read
	}
	reading, err := g.histories.ReadProfile(testnats.Context(g.t), g.sid)
	if err != nil || reading.NewestMove == nil {
		g.t.Fatalf("the session's test history holds no move: %v", err)
	}
	transferID, _ := native.ParseTransitionReason(reading.NewestMove.Reason)
	fields := map[string]any{
		"transfer_id": transferID, "place": float64(reading.NewestMove.Place),
		"key_held": false, "key_transfer_id": "", "key_state": "", "key_place": float64(0),
		"latch_held": false, "latch_transfer_id": "", "latch_place": float64(0),
	}
	if key, held := g.keyNow(); held {
		fields["key_held"], fields["key_transfer_id"], fields["key_state"] = true, key.TransferID, string(key.State)
		if key.Commit != nil {
			fields["key_place"] = float64(key.Commit.Transition.Place)
		}
	}
	if slots, _ := slotRecord(g.t, g.r, g.sid); slots.Latch != nil {
		fields["latch_held"], fields["latch_transfer_id"], fields["latch_place"] = true, slots.Latch.Transfer, float64(slots.Latch.Place)
	}
	line := lines[len(lines)-1]
	for field, value := range fields {
		if line[field] != value {
			g.t.Errorf("the count's error line holds %s=%v, want %v: %v", field, line[field], value, line)
		}
	}
	return read
}

func (g *gate) keyNow() (native.Transfer, bool) {
	g.t.Helper()
	transfers, err := g.r.js.KeyValue(testnats.Context(g.t), native.TransfersBucket)
	if err != nil {
		g.t.Fatal(err)
	}
	name, err := native.TransferKey(g.sid)
	if err != nil {
		g.t.Fatal(err)
	}
	entry, err := transfers.Get(testnats.Context(g.t), name)
	if errors.Is(err, jetstream.ErrKeyNotFound) {
		return native.Transfer{}, false
	}
	if err != nil {
		g.t.Fatalf("read the session's transfer key: %v", err)
	}
	key, err := native.DecodeTransfer(entry.Value())
	if err != nil {
		g.t.Fatalf("decode the session's transfer key: %v", err)
	}
	return key, true
}

func (g *gate) sightings() []map[string]any {
	g.t.Helper()
	var lines []map[string]any
	for _, line := range g.logs.naming("WARN", g.sid) {
		if msg, _ := line["msg"].(string); strings.HasPrefix(msg, "catch-up sighted ") {
			lines = append(lines, line)
		}
	}
	return lines
}

type staleKeyRead struct {
	subject string
	index   atomic.Bool
}

func (s *staleKeyRead) hooks() catchup.Hooks {
	return catchup.Hooks{EvidenceStatus: func(_ context.Context, subject string, status bus.StreamStatus) (bus.StreamStatus, error) {
		if subject == s.subject && s.index.CompareAndSwap(true, false) {
			listed := map[string]uint64{}
			for key, n := range status.Subjects {
				if key != subject {
					listed[key] = n
				}
			}
			status.Subjects = listed
		}
		return status, nil
	}}
}

func (s *staleKeyRead) arm(t *testing.T, a *replica) {
	t.Helper()
	s.index.Store(true)
	var once atomic.Bool
	answerPinnedReads(t, a, func(read bus.StreamRead, leader func() (bus.SubjectMessage, error)) (bus.SubjectMessage, error) {
		if read.Stream == transfersKV && read.Subject == s.subject && once.CompareAndSwap(false, true) {
			return bus.SubjectMessage{}, noMessage
		}
		return leader()
	})
}

// A stale or unlisted read does not count (R2): while T1's key is activated at T1's place and S's
// latch holds that place, the leader answers S's key read with "no message" and its filtered index
// omits S's key subject, for one read, as a deposed leader with an older state can, and S's
// registration answers transfer_pending as for a missing key. Neither the counter nor the gauge
// rises and no error line is written; once the read heals, the confirming read finds no mismatch
// and clears the sighting, and S's next registration is ordinary, as the key says.
func TestAStaleOrUnlistedKeyReadDoesNotCount(t *testing.T) {
	r := newRig(t, rigConfig{})
	stale := &staleKeyRead{subject: transferKeySubject(t, rigSession)}
	g, reads := startSightingsWith(t, r, 0, stale.hooks())
	g.latched(id.New(), 7)
	stale.arm(t, g.a)
	g.pending(0)
	g.missingIs("at the registration that read the stale key", [3]int64{})
	reads.next(t, g.sid, catchup.KeySightingCleared, 3*sightingWindow)
	g.missingIs("after the confirming read", [3]int64{})
	if n := g.logs.errorsNaming(g.sid); n != 0 {
		t.Errorf("the replica logged %d errors naming the session, want none\n%s", n, g.logs)
	}
	_, answer := g.register(0, nil)
	admitted(t, "the session's registration after the read healed", answer)
}

// A stale leader does not count (R2): S moved under T0 before T1, whose key is activated at T1's
// place 9 beside S's latch there. The leader answers S's first key read with T0's activated key, an
// older state of the key, as a deposed leader would, and every later read with T1's current
// activated key: the registration records a sighting, and its confirming read clears it, with the
// counter and the gauge at 0.
func TestAStaleLeadersKeyDoesNotCount(t *testing.T) {
	r := newRig(t, rigConfig{})
	g, reads := startSightings(t, r, 0)
	g.latched(id.New(), 9)
	older, err := native.EncodeTransfer(g.key(native.TransferActivated, id.New(), ""))
	if err != nil {
		t.Fatal(err)
	}
	subject := transferKeySubject(t, g.sid)
	var once atomic.Bool
	answerPinnedReads(t, g.a, func(read bus.StreamRead, leader func() (bus.SubjectMessage, error)) (bus.SubjectMessage, error) {
		msg, err := leader()
		if err == nil && read.Stream == transfersKV && read.Subject == subject && once.CompareAndSwap(false, true) {
			msg.Data = older
		}
		return msg, err
	})
	g.pending(0)
	g.missingIs("at the registration that read T0's key", [3]int64{})
	reads.next(t, g.sid, catchup.KeySightingCleared, 3*sightingWindow)
	g.missingIs("after the confirming read of T1's key", [3]int64{})
}

// A mismatch that clears does not count (R2): after a first sighting of S's missing key, the test
// writes the right key before the window ends, and the confirming read clears the sighting with the
// counter and the gauge at 0.
func TestAMismatchThatClearsBeforeItsWindowDoesNotCount(t *testing.T) {
	r := newRig(t, rigConfig{})
	g, reads := startSightings(t, r, 0)
	transferID := id.New()
	g.histories.Set(g.sid, moved(t, transferID))
	began := g.pending(0)
	g.put(g.key(native.TransferOpen, transferID, ""))
	if took := time.Since(began); took >= sightingWindow {
		t.Fatalf("the right key was written %s after the registration, past the window of %s", took, sightingWindow)
	}
	reads.next(t, g.sid, catchup.KeySightingCleared, 3*sightingWindow)
	g.missingIs("after the confirming read of the right key", [3]int64{})
	if n := g.logs.errorsNaming(g.sid); n != 0 {
		t.Errorf("the replica logged %d errors naming the session, want none\n%s", n, g.logs)
	}
}

// A newest move that changes before the confirming read does not count (R2): a seam orders S's
// registration so that it reads the chain while the chain names T1 as the newest move, and reads
// the key after the chain has gained T2's move at place 9 with T2's key in place, so the sighting
// records T1 with a key naming T2, which its warning line names. The confirming read takes the
// newest move from the chain as it then stands, T2, and clears the sighting, with the counter and the
// gauge at 0; once the test deletes T2's key, S's registration records a sighting of it that the
// confirming read counts, which shows the first one cleared.
func TestANewestMoveThatChangesBeforeTheConfirmingReadDoesNotCount(t *testing.T) {
	r := newRig(t, rigConfig{})
	g, reads := startSightings(t, r, 0)
	t1, t2 := id.New(), id.New()
	g.latched(t1, 7)
	move := transition(catchup.ProfileNative, 9, moveReason(t, t2))
	newer := g.key(native.TransferActivated, t2, "")
	newer.Commit.Transition.Place = move.Place
	g.r.writer.Transfer(newer)
	subject := transferKeySubject(t, g.sid)
	var gained atomic.Bool
	answerPinnedReads(t, g.a, func(read bus.StreamRead, leader func() (bus.SubjectMessage, error)) (bus.SubjectMessage, error) {
		if read.Stream == transfersKV && read.Subject == subject && gained.CompareAndSwap(false, true) {
			g.histories.Set(g.sid, catchup.ProfileReading{Head: catchuptest.HistoryHead, Baseline: catchup.Profile{Name: catchup.ProfileLegacy, Version: "1"}, Newest: move, NewestMove: move})
		}
		return leader()
	})
	g.pending(0)
	if !gained.Load() {
		t.Fatal("the registration read no transfer key, so the chain never gained T2's move between its reads")
	}
	lines := g.sightings()
	if len(lines) != 1 {
		t.Fatalf("the registration logged %d sightings naming the session, want one\n%s", len(lines), g.logs)
	}
	for field, value := range map[string]any{"transfer_id": t1, "place": float64(7), "key_held": true, "key_transfer_id": t2, "key_place": float64(9)} {
		if lines[0][field] != value {
			t.Errorf("the sighting's warning line holds %s=%v, want %v: %v", field, lines[0][field], value, lines[0])
		}
	}
	g.missingIs("at the registration", [3]int64{})
	reads.next(t, g.sid, catchup.KeySightingCleared, 3*sightingWindow)
	g.missingIs("after the first confirming read", [3]int64{})
	g.deleteKey()
	began := g.pending(0)
	g.missingIs("at the registration under no key", [3]int64{})
	g.counted(reads, began, [3]int64{1, 1, 0}, 0)
}

// A counted sighting ends, and a counted sighting's replacement keeps its place in the gauge (R2,
// R6), with the window at 2 seconds, the drop window at 5 and landing_wait at 1, in production's
// order: landing_wait below the window, the window below the drop window and request_time. S,
// moved under T1, holds no transfer key, and its missing key counts 1 and the gauge reads 1; S
// registers again past the drop window, and one window later the count and the gauge still read 1;
// the test writes S's right key, T1's open key, and S registers, and the confirming read clears the
// sighting and the gauge reads 0; the test deletes S's key, so that its delete marker stands, S
// registers, and the count reads 2 and the gauge 1. The test writes a key naming another transfer
// and S registers: once the confirming read replaces the sighting, with the gauge at 1, the test
// writes S's right key, and the replacement's confirming read clears it and the gauge reads 0. The
// test deletes S's key and S registers, and the count and the gauge rise by one; the test writes a
// key naming another transfer and S registers, the confirming read replaces the sighting with R and
// the gauge reads 1, the test writes a key naming a third transfer, a read replaces R and the gauge
// reads 1, and that replacement's count raises the counter by one with the gauge still at 1. S then
// registers no more, the test writes S's right key, and within one drop window a confirming read
// clears the sighting and the gauge reads 0.
func TestACountedSightingEndsAndItsReplacementKeepsItsPlaceInTheGauge(t *testing.T) {
	const drop, landing = 5 * time.Second, time.Second
	r := newRig(t, rigConfig{})
	g, reads := startSightingsWith(t, r, drop, catchup.Hooks{}, catchup.LandingWaitSetting+"="+landing.String())
	transferID := id.New()
	g.histories.Set(g.sid, moved(t, transferID))
	right := g.key(native.TransferOpen, transferID, "")
	began := g.pending(0)
	g.missingIs("at the registration under no key", [3]int64{})
	first := g.counted(reads, began, [3]int64{1, 1, 0}, 0)

	testwait.Span(t, time.Until(first.at.Add(drop+sightingWindow/4)), "past the drop window after the count, by which a build that drops counted sightings has dropped this one; a build that keeps it reports no event the test could wait for")
	again := g.pending(0)
	testwait.Span(t, time.Until(again.Add(sightingWindow+sightingWindow/4)), "one window after the registration, by which a build that dropped the counted sighting has counted the registration's new one; the kept sighting's registration starts no read the test could wait for")
	g.missingIs("one window after the registration past the drop window", [3]int64{1, 1, 0})

	g.r.writer.Transfer(right, transferFollowed...)
	c, answer := g.register(0, nil)
	g.activation(c, answer, right)
	reads.next(t, g.sid, catchup.KeySightingCleared, 3*sightingWindow, catchup.KeySightingKept)
	g.missingIs("after the confirming read under the right key", [3]int64{1, 0, 0})

	g.deleteKey()
	began = g.pending(0)
	g.missingIs("at the registration under the delete marker", [3]int64{1, 0, 0})
	g.counted(reads, began, [3]int64{2, 1, 0}, 1)

	g.another(id.New())
	g.pending(0)
	reads.next(t, g.sid, catchup.KeySightingReplaced, 3*sightingWindow, catchup.KeySightingKept)
	g.missingIs("after the confirming read that replaced the counted sighting", [3]int64{2, 1, 0})
	g.r.writer.Transfer(right)
	reads.next(t, g.sid, catchup.KeySightingCleared, 3*sightingWindow)
	g.missingIs("after the replacement's confirming read under the right key", [3]int64{2, 0, 0})

	g.deleteKey()
	began = g.pending(0)
	g.missingIs("at the second registration under the delete marker", [3]int64{2, 0, 0})
	g.counted(reads, began, [3]int64{3, 1, 0}, 2)

	g.another(id.New())
	g.pending(0)
	reads.next(t, g.sid, catchup.KeySightingReplaced, 3*sightingWindow, catchup.KeySightingKept)
	g.missingIs("after the confirming read that replaced the counted sighting with R", [3]int64{3, 1, 0})
	g.another(id.New())
	replaced := reads.next(t, g.sid, catchup.KeySightingReplaced, 3*sightingWindow)
	g.missingIs("after the confirming read that replaced R", [3]int64{3, 1, 0})
	g.counted(reads, replaced.at, [3]int64{4, 1, 0}, 3)

	g.r.writer.Transfer(right)
	reads.next(t, g.sid, catchup.KeySightingCleared, drop+2*sightingWindow)
	g.missingIs("after the drop window's confirming read under the right key", [3]int64{4, 0, 0})
}

// A counted sighting's replacement is never dropped (R2), with the drop window at 10 seconds: after
// S's missing key counts 1 and the gauge reads 1, the test writes a key naming another transfer and S
// registers; once the confirming read replaces the sighting, and before the replacement's
// confirming read, every read of S's key fails with an error, not "no message", for more than one
// drop window. The counter and the gauge stay at 1 through it; once the reads heal, the replacement
// counts, the counter rises by one and the gauge reads 1.
func TestACountedSightingsReplacementIsNeverDropped(t *testing.T) {
	r := newRig(t, rigConfig{})
	g, reads := startSightings(t, r, sightingDrop)
	g.latched(id.New(), 7)
	g.deleteKey()
	began := g.pending(0)
	g.counted(reads, began, [3]int64{1, 1, 0}, 0)
	subject := transferKeySubject(t, g.sid)
	var failing atomic.Bool
	fail := func(read bus.StreamRead, leader func() (bus.SubjectMessage, error)) (bus.SubjectMessage, error) {
		if failing.Load() && read.Stream == transfersKV && read.Subject == subject {
			return bus.SubjectMessage{}, errors.New("the test fails every read of the session's transfer key")
		}
		return leader()
	}
	t.Cleanup(catchup.AnswerStoreReadsForTest(g.a.service, fail))
	answerPinnedReads(t, g.a, fail)
	reads.onRead(func(read sightingRead) {
		if read.sid == g.sid && read.outcome == catchup.KeySightingReplaced {
			failing.Store(true)
		}
	})
	g.another(id.New())
	g.pending(0)
	replaced := reads.next(t, g.sid, catchup.KeySightingReplaced, 3*sightingWindow, catchup.KeySightingKept)
	testwait.Span(t, time.Until(replaced.at.Add(sightingDrop+sightingWindow)), "past the drop window of the replacement's failed reads, whose reports mark no end of the window")
	g.missingIs("through the drop window of failed reads", [3]int64{1, 1, 0})
	failing.Store(false)
	g.counted(reads, replaced.at, [3]int64{2, 1, 0}, 1, catchup.KeySightingReadFailed)
}

// Under a holding latch, a key at another place pages once (R2, R6): T1's move is the newest in the
// chain, at place 7, S's latch names T1 there and C0 is registered; the test writes T1's key
// activated at place 8 and S registers C0, which is ordinary. At the confirmed count the
// missing-key counter and envoy_catchup_transfer_key_latch_place_total each rise by one with the
// error line, and the gauge stays 0; a later registration with the same key counts nothing more,
// and two windows after it the counters and the gauge read as before. The test then deletes T1's
// key, which a registration refuses transfer_pending whatever the latch: once the confirming read
// replaces the sighting and the replacement counts, the missing-key counter has risen by one, the
// latch-place counter has not, and the gauge reads 1. The test writes T1's key back activated at
// place 8 and S's registration is ordinary again: once that replacement counts, as the holding-latch
// case, both counters rise by one and the gauge reads 0. The test then removes the latch from S's
// slot record, as a restore of envoy_context_records can, and S's registration answers
// transfer_pending, since the place check refuses the write-back: once that replacement counts, as a
// refused case, the missing-key counter rises by one, the latch-place counter does not, and the
// gauge reads 1.
func TestUnderAHoldingLatchAKeyAtAnotherPlacePagesOnce(t *testing.T) {
	r := newRig(t, rigConfig{})
	g, reads := startSightings(t, r, 0)
	transferID := id.New()
	g.latched(transferID, 7)
	elsewhere := g.key(native.TransferActivated, transferID, "")
	elsewhere.Commit.Transition.Place = 8
	g.r.writer.Transfer(elsewhere)
	began := time.Now()
	_, answer := g.register(0, nil)
	admitted(t, "C0's registration under T1's key at place 8 beside the latch at 7", answer)
	g.missingIs("at the registration under the key at place 8", [3]int64{})
	g.counted(reads, began, [3]int64{1, 0, 1}, 0)

	again := time.Now()
	_, answer = g.register(0, nil)
	admitted(t, "C0's later registration under the same key", answer)
	testwait.Span(t, time.Until(again.Add(2*sightingWindow)), "two windows after the registration, by which a build that counts the holding-latch case again has counted it; the kept sighting starts no read the test could wait for")
	g.missingIs("two windows after the later registration under the same key", [3]int64{1, 0, 1})
	if n := g.logs.errorsNaming(g.sid); n != 1 {
		t.Errorf("the replica logged %d errors naming the session after the later registration, want the count's one\n%s", n, g.logs)
	}

	g.deleteKey()
	g.pending(0)
	replaced := reads.next(t, g.sid, catchup.KeySightingReplaced, 3*sightingWindow, catchup.KeySightingKept)
	g.missingIs("after the read that replaced the holding-latch sighting with the missing key", [3]int64{1, 0, 1})
	g.counted(reads, replaced.at, [3]int64{2, 1, 1}, 1)

	g.r.writer.Transfer(elsewhere)
	_, answer = g.register(0, nil)
	admitted(t, "C0's registration under T1's key written back at place 8", answer)
	replaced = reads.next(t, g.sid, catchup.KeySightingReplaced, 3*sightingWindow, catchup.KeySightingKept)
	g.missingIs("after the read that replaced the missing key's sighting with the key at place 8", [3]int64{2, 1, 1})
	g.counted(reads, replaced.at, [3]int64{3, 0, 2}, 2)

	slots, revision := slotRecord(t, r, g.sid)
	slots.Latch = nil
	body, err := listenerwire.EncodeCatchup(slots)
	if err != nil {
		t.Fatal(err)
	}
	slotKey, err := native.ContextSlotKey(g.sid)
	if err != nil {
		t.Fatal(err)
	}
	r.writer.WriteKey(slotKey, body, revision)
	latchIs(t, r, "the latch's removal", g.sid, nil)
	g.pending(0)
	replaced = reads.next(t, g.sid, catchup.KeySightingReplaced, 3*sightingWindow, catchup.KeySightingKept)
	g.missingIs("after the read that replaced the holding-latch sighting once the latch was gone", [3]int64{3, 0, 2})
	g.counted(reads, replaced.at, [3]int64{4, 1, 2}, 3)
}

// A listed but unreadable key does not count (R2): after a first sighting made as in the stale-read
// run, while T1's key is activated at T1's place, the leader's filtered index lists S's key subject
// and both gets of S's key answer "no message", at the confirming read only: a failed read, with the
// counter and the gauge at 0. One window later the replica reads again, finds the key and clears
// the sighting.
func TestAListedButUnreadableKeyDoesNotCount(t *testing.T) {
	r := newRig(t, rigConfig{})
	stale := &staleKeyRead{subject: transferKeySubject(t, rigSession)}
	g, reads := startSightingsWith(t, r, 0, stale.hooks())
	g.latched(id.New(), 7)
	stale.arm(t, g.a)
	g.pending(0)
	var gets atomic.Int64
	t.Cleanup(catchup.AnswerStoreReadsForTest(g.a.service, func(read bus.StreamRead, leader func() (bus.SubjectMessage, error)) (bus.SubjectMessage, error) {
		if read.Stream == transfersKV && read.Subject == stale.subject && gets.Add(1) <= 2 {
			return bus.SubjectMessage{}, noMessage
		}
		return leader()
	}))
	failed := reads.next(t, g.sid, catchup.KeySightingReadFailed, 3*sightingWindow)
	if n := gets.Load(); n != 2 {
		t.Errorf("the failed confirming read made %d gets of the session's key, want the read miss's two", n)
	}
	g.missingIs("after the confirming read of the listed but unreadable key", [3]int64{})
	cleared := reads.next(t, g.sid, catchup.KeySightingCleared, 3*sightingWindow)
	if after := cleared.at.Sub(failed.at); after < sightingWindow {
		t.Errorf("the replica read again %s after the failed read, before the window of %s", after, sightingWindow)
	}
	g.missingIs("after the confirming read that found the key", [3]int64{})
}
