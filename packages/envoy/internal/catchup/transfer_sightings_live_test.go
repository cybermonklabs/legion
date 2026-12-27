//go:build natslive

package catchup_test

import (
	"context"
	"encoding/json"
	"errors"
	"log/slog"
	"maps"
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
	return startSightingsWith(t, r, drop, replicaConfig{})
}

func startSightingsWith(t *testing.T, r *rig, drop time.Duration, config replicaConfig) (*gate, *sightingReads) {
	t.Helper()
	histories := catchuptest.NewHistories()
	logs := &logLines{}
	reads := &sightingReads{added: make(chan struct{})}
	configure := config.configure
	config.histories, config.logger = histories, slog.New(slog.NewJSONHandler(logs, nil))
	config.configure = func(c *catchup.Config) {
		catchup.SetKeySightingTimes(c, sightingWindow, drop)
		catchup.SetKeySightingReads(c, func(sid string, outcome catchup.KeySightingOutcome) {
			at := time.Now()
			t.Logf("SIGHTING %v %d", outcome, at.UnixMicro())
			reads.add(sightingRead{sid: sid, outcome: outcome, at: at})
		})
		if configure != nil {
			configure(c)
		}
	}
	a := r.start("a", 0, config)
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
	open := g.put(g.key(native.TransferOpen, transferID, ""))
	c, answer := g.register(0, nil)
	g.activation(c, answer, open)
	latchIs(g.t, g.r, "the activation", g.sid, &listenerwire.CatchupSlotLatch{Transfer: transferID, Place: place})
	g.keyState = native.TransferActivated
	return g.put(g.key(native.TransferActivated, transferID, ""))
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

func (g *gate) writeKey(key native.Transfer) {
	g.t.Helper()
	value, err := native.EncodeTransfer(key)
	if err != nil {
		g.t.Fatal(err)
	}
	transfers, err := g.r.js.KeyValue(testnats.Context(g.t), native.TransfersBucket)
	if err != nil {
		g.t.Fatal(err)
	}
	name, err := native.TransferKey(g.sid)
	if err != nil {
		g.t.Fatal(err)
	}
	if _, err := transfers.Put(testnats.Context(g.t), name, value); err != nil {
		g.t.Fatalf("write the session's transfer key: %v", err)
	}
}

func (g *gate) removeLatch() {
	g.t.Helper()
	slots, revision := slotRecord(g.t, g.r, g.sid)
	slots.Latch = nil
	body, err := listenerwire.EncodeCatchup(slots)
	if err != nil {
		g.t.Fatal(err)
	}
	slotKey, err := native.ContextSlotKey(g.sid)
	if err != nil {
		g.t.Fatal(err)
	}
	g.r.writer.WriteKey(slotKey, body, revision)
	latchIs(g.t, g.r, "the latch's removal", g.sid, nil)
}

func (g *gate) holdConfirmingReads() (release func()) {
	g.t.Helper()
	subject := transferKeySubject(g.t, g.sid)
	confirm := make(chan struct{})
	var once sync.Once
	release = func() { once.Do(func() { close(confirm) }) }
	g.t.Cleanup(catchup.AnswerStoreReadsForTest(g.a.service, func(read bus.StreamRead, leader func() (bus.SubjectMessage, error)) (bus.SubjectMessage, error) {
		if read.Stream == transfersKV && read.Subject == subject {
			<-confirm
		}
		return leader()
	}))
	g.t.Cleanup(release)
	return release
}

func (g *gate) notificationsInfos() int {
	g.t.Helper()
	n := 0
	for _, subject := range g.a.subjects(g.t) {
		if subject == "$JS.API.STREAM.INFO."+bus.Stream {
			n++
		}
	}
	return n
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
		"key_held": false, "key_transfer_id": "", "key_session": "", "key_state": "", "key_place": float64(0),
		"latch_held": false, "latch_transfer_id": "", "latch_place": float64(0),
	}
	if key, held := g.keyNow(); held {
		fields["key_held"], fields["key_transfer_id"], fields["key_session"], fields["key_state"] = true, key.TransferID, key.SessionID, string(key.State)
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
	g, reads := startSightingsWith(t, r, 0, replicaConfig{hooks: stale.hooks()})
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
// writes the right key, T1's open key at T1's place, before the window ends, and the confirming read
// clears the sighting with the counter and the gauge at 0. That read is one chain read and two key
// reads: an open key at its move's place can activate whatever its source stream, so the read takes
// no stream information of ENVOY_NOTIFICATIONS for it.
func TestAMismatchThatClearsBeforeItsWindowDoesNotCount(t *testing.T) {
	r := newRig(t, rigConfig{})
	g, reads := startSightingsWith(t, r, 0, replicaConfig{configure: func(c *catchup.Config) {
		catchup.SetPeerSampleEvery(c, time.Hour)
	}})
	transferID := id.New()
	g.histories.Set(g.sid, moved(t, transferID))
	began := g.pending(0)
	infos := g.notificationsInfos()
	g.put(g.key(native.TransferOpen, transferID, ""))
	if took := time.Since(began); took >= sightingWindow {
		t.Fatalf("the right key was written %s after the registration, past the window of %s", took, sightingWindow)
	}
	reads.next(t, g.sid, catchup.KeySightingCleared, 3*sightingWindow)
	g.missingIs("after the confirming read of the right key", [3]int64{})
	if n := g.logs.errorsNaming(g.sid); n != 0 {
		t.Errorf("the replica logged %d errors naming the session, want none\n%s", n, g.logs)
	}
	if n := g.notificationsInfos() - infos; n != 0 {
		t.Errorf("the confirming read of an open key at its move's place read the stream information of %s %d times, want none", bus.Stream, n)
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
	next := func(want catchup.KeySightingOutcome) sightingRead {
		t.Helper()
		within := 3 * sightingWindow
		end := time.Now().Add(within)
		for {
			reads.mu.Lock()
			for reads.read < len(reads.items) {
				item := reads.items[reads.read]
				reads.read++
				if item.sid != g.sid {
					continue
				}
				reads.mu.Unlock()
				if item.outcome != want {
					t.Errorf("the next confirming read of %s's missing-key sighting %s, want one that %s", g.sid, item.outcome, want)
				}
				return item
			}
			added := reads.added
			reads.mu.Unlock()
			left := time.Until(end)
			if left <= 0 {
				t.Fatalf("no confirming read of %s's missing-key sighting %s within %s", g.sid, want, within)
			}
			testwait.Within[struct{}](added, left)
		}
	}
	firstRead := next(catchup.KeySightingCleared)
	g.missingIs("after the first confirming read", [3]int64{})
	g.deleteKey()
	began := g.pending(0)
	registrationReturned := time.Now()
	metricTarget := registrationReturned.Add(3 * sightingWindow)
	g.missingIs("at the registration under no key", [3]int64{})
	read := next(catchup.KeySightingCounted)
	if after := read.at.Sub(began); after < sightingWindow {
		t.Errorf("the confirming read counted the sighting %s after the read that recorded it, before the window of %s", after, sightingWindow)
	}
	if time.Now().After(metricTarget) {
		t.Errorf("confirming-read event handling passed the fixed metric target %s", metricTarget.Format(time.RFC3339Nano))
	}
	if left := time.Until(metricTarget); left > 0 {
		testwait.Span(t, left, "the fixed post-registration metric observation")
	}
	metricAt := time.Now()
	got := g.missing()
	t.Logf("sighting terminal metric read began=%s registration_returned=%s target=%s read_at=%s elapsed=%s first_outcome=%s first_outcome_at=%s second_outcome=%s second_outcome_at=%s counter=%d gauge=%d latch_place=%d", began.Format(time.RFC3339Nano), registrationReturned.Format(time.RFC3339Nano), metricTarget.Format(time.RFC3339Nano), metricAt.Format(time.RFC3339Nano), metricAt.Sub(began), firstRead.outcome, firstRead.at.Format(time.RFC3339Nano), read.outcome, read.at.Format(time.RFC3339Nano), got[0], got[1], got[2])
	if got != [3]int64{1, 1, 0} {
		t.Errorf("after the confirming read that counted the sighting: the missing-key counter, the gauge and the latch-place counter read %d, %d and %d, want 1, 1 and 0", got[0], got[1], got[2])
	}
	lines = g.logs.naming("ERROR", g.sid)
	if len(lines) != 1 {
		t.Errorf("the replica logged %d errors naming %s after the count, want %d\n%s", len(lines), g.sid, 1, g.logs)
		return
	}
	reading, err := g.histories.ReadProfile(testnats.Context(t), g.sid)
	if err != nil || reading.NewestMove == nil {
		t.Fatalf("the session's test history holds no move: %v", err)
	}
	transferID, _ := native.ParseTransitionReason(reading.NewestMove.Reason)
	fields := map[string]any{
		"transfer_id": transferID, "place": float64(reading.NewestMove.Place),
		"key_held": false, "key_transfer_id": "", "key_session": "", "key_state": "", "key_place": float64(0),
		"latch_held": false, "latch_transfer_id": "", "latch_place": float64(0),
	}
	if key, held := g.keyNow(); held {
		fields["key_held"], fields["key_transfer_id"], fields["key_session"], fields["key_state"] = true, key.TransferID, key.SessionID, string(key.State)
		if key.Commit != nil {
			fields["key_place"] = float64(key.Commit.Transition.Place)
		}
	}
	if slots, _ := slotRecord(t, g.r, g.sid); slots.Latch != nil {
		fields["latch_held"], fields["latch_transfer_id"], fields["latch_place"] = true, slots.Latch.Transfer, float64(slots.Latch.Place)
	}
	line := lines[len(lines)-1]
	for field, value := range fields {
		if line[field] != value {
			t.Errorf("the count's error line holds %s=%v, want %v: %v", field, line[field], value, line)
		}
	}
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
	g, reads := startSightingsWith(t, r, drop, replicaConfig{env: []string{catchup.LandingWaitSetting + "=" + landing.String()}})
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
	release := g.holdConfirmingReads()
	began := time.Now()
	_, answer := g.register(0, nil)
	admitted(t, "C0's registration under T1's key at place 8 beside the latch at 7", answer)
	g.missingIs("at the registration under the key at place 8", [3]int64{})
	release()
	g.counted(reads, began, [3]int64{1, 0, 1}, 0, catchup.KeySightingReadFailed)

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

	release = g.holdConfirmingReads()
	g.r.writer.Transfer(elsewhere)
	_, answer = g.register(0, nil)
	admitted(t, "C0's registration under T1's key written back at place 8", answer)
	release()
	replaced = reads.next(t, g.sid, catchup.KeySightingReplaced, 3*sightingWindow, catchup.KeySightingKept, catchup.KeySightingReadFailed)
	g.missingIs("after the read that replaced the missing key's sighting with the key at place 8", [3]int64{2, 1, 1})
	g.counted(reads, replaced.at, [3]int64{3, 0, 2}, 2)

	g.removeLatch()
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
	g, reads := startSightingsWith(t, r, 0, replicaConfig{hooks: stale.hooks()})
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

// A key that names another session is a refused case (R2, R6): T1's move is the newest in the
// chain, at place 7, S's latch names T1 there and C0 is registered, and T1's key activated at place 8
// counts as the holding-latch case, with the gauge at 0. The test writes at S's key subject the same
// key naming another session, which S's registration refuses transfer_pending whatever the latch:
// the confirming read replaces the sighting, and its count raises the missing-key counter and not
// the latch-place counter, with the gauge at 1 and an error line that names the other session. Once
// the test writes S's own key back, S's registration is ordinary again, and when that replacement
// counts, as the holding-latch case, both counters rise by one and the gauge reads 0.
func TestAKeyNamingAnotherSessionIsARefusedCase(t *testing.T) {
	const otherSession = "ses_sighting_other"
	r := newRig(t, rigConfig{})
	g, reads := startSightings(t, r, 0)
	transferID := id.New()
	g.latched(transferID, 7)
	elsewhere := g.key(native.TransferActivated, transferID, "")
	elsewhere.Commit.Transition.Place = 8
	g.writeKey(elsewhere)
	release := g.holdConfirmingReads()
	began := time.Now()
	_, answer := g.register(0, nil)
	admitted(t, "C0's registration under T1's key at place 8 beside the latch at 7", answer)
	g.missingIs("at the registration under the key at place 8", [3]int64{})
	release()
	g.counted(reads, began, [3]int64{1, 0, 1}, 0, catchup.KeySightingReadFailed)

	foreign := elsewhere
	foreign.SessionID = otherSession
	g.writeKey(foreign)
	g.pending(0)
	replaced := reads.next(t, g.sid, catchup.KeySightingReplaced, 3*sightingWindow, catchup.KeySightingKept)
	g.missingIs("after the read that replaced the holding-latch sighting with the key naming another session", [3]int64{1, 0, 1})
	g.counted(reads, replaced.at, [3]int64{2, 1, 1}, 1)

	release = g.holdConfirmingReads()
	g.writeKey(elsewhere)
	_, answer = g.register(0, nil)
	admitted(t, "C0's registration under S's own key at place 8 again", answer)
	release()
	replaced = reads.next(t, g.sid, catchup.KeySightingReplaced, 3*sightingWindow, catchup.KeySightingKept, catchup.KeySightingReadFailed)
	g.missingIs("after the read that replaced the sighting of the key naming another session", [3]int64{2, 1, 1})
	g.counted(reads, replaced.at, [3]int64{3, 0, 2}, 2)
}

// A registration while a confirming read is under way keeps its own confirming read (R2), with the
// drop window at 10 seconds: S's holding-latch sighting counts, and the drop window's read of it is
// held at its read of S's key, after its read of S's latch. The test removes the latch from S's
// slot record, as a restore of envoy_context_records can, and S's registration is refused
// transfer_pending, since the place check refuses the write-back. Released, the held read finds the
// sighting as it was, under the latch it read, and keeps it; the read that the registration asked
// for comes one window after the registration, long before the next drop window, and replaces the
// sighting, whose count as a refused case raises the missing-key counter and the gauge.
func TestARegistrationDuringAConfirmingReadKeepsItsOwnRead(t *testing.T) {
	r := newRig(t, rigConfig{})
	g, reads := startSightings(t, r, sightingDrop)
	transferID := id.New()
	g.latched(transferID, 7)
	elsewhere := g.key(native.TransferActivated, transferID, "")
	elsewhere.Commit.Transition.Place = 8
	g.writeKey(elsewhere)
	release := g.holdConfirmingReads()
	began := time.Now()
	_, answer := g.register(0, nil)
	admitted(t, "C0's registration under T1's key at place 8 beside the latch at 7", answer)
	g.missingIs("at the registration under the key at place 8", [3]int64{})
	release()
	g.counted(reads, began, [3]int64{1, 0, 1}, 0, catchup.KeySightingReadFailed)

	subject := transferKeySubject(t, g.sid)
	held, resume := make(chan struct{}), make(chan struct{})
	var armed atomic.Bool
	armed.Store(true)
	var once sync.Once
	resumed := func() { once.Do(func() { close(resume) }) }
	t.Cleanup(catchup.AnswerStoreReadsForTest(g.a.service, func(read bus.StreamRead, leader func() (bus.SubjectMessage, error)) (bus.SubjectMessage, error) {
		if read.Stream == transfersKV && read.Subject == subject && armed.CompareAndSwap(true, false) {
			close(held)
			<-resume
		}
		return leader()
	}))
	t.Cleanup(resumed)
	testwait.Receive(t, "the drop window's confirming read held at its read of S's key", held)
	g.removeLatch()
	g.pending(0)
	resumed()
	reads.next(t, g.sid, catchup.KeySightingKept, 3*sightingWindow)
	replaced := reads.next(t, g.sid, catchup.KeySightingReplaced, 2*sightingWindow)
	g.missingIs("after the read that the registration asked for replaced the sighting", [3]int64{1, 0, 1})
	g.counted(reads, replaced.at, [3]int64{2, 1, 1}, 1)
}

// sightedAsAGoodAnswerIsHeld is a registration's mismatch found while a confirming read's good answer
// is under way (R2), with the drop window at 10 seconds. S's holding-latch sighting counts, T1's key
// activated at place 8 under S's latch at 7, the test writes the key back at place 7, and the drop
// window's read of it is held after the leader answered. mismatched then writes a key that mismatches
// and has S register, and answers when the registration began. Released, the held read clears the
// sighting, with the counters and the gauge as they stood; one window after the registration a
// confirming read counts its mismatch, with the counters and the gauge at want, though S registers no
// more.
func sightedAsAGoodAnswerIsHeld(t *testing.T, mismatched func(g *gate, elsewhere native.Transfer) time.Time, want [3]int64) {
	r := newRig(t, rigConfig{})
	g, reads := startSightings(t, r, sightingDrop)
	right := g.latched(id.New(), 7)
	elsewhere := g.key(native.TransferActivated, right.TransferID, "")
	elsewhere.Commit.Transition.Place = 8
	g.writeKey(elsewhere)
	began := time.Now()
	_, answer := g.register(0, nil)
	admitted(t, "C0's registration under T1's key at place 8 beside the latch at 7", answer)
	g.counted(reads, began, [3]int64{1, 0, 1}, 0)

	g.writeKey(right)
	subject := transferKeySubject(t, g.sid)
	held, resume := make(chan struct{}), make(chan struct{})
	var armed atomic.Bool
	armed.Store(true)
	var once sync.Once
	resumed := func() { once.Do(func() { close(resume) }) }
	t.Cleanup(catchup.AnswerStoreReadsForTest(g.a.service, func(read bus.StreamRead, leader func() (bus.SubjectMessage, error)) (bus.SubjectMessage, error) {
		msg, err := leader()
		if read.Stream == transfersKV && read.Subject == subject && armed.CompareAndSwap(true, false) {
			close(held)
			<-resume
		}
		return msg, err
	}))
	t.Cleanup(resumed)
	testwait.Receive(t, "the drop window's confirming read held once the leader answered S's good key", held)
	began = mismatched(g, elsewhere)
	resumed()
	reads.next(t, g.sid, catchup.KeySightingCleared, 3*sightingWindow)
	g.missingIs("after the held good answer cleared the sighting", [3]int64{1, 0, 1})
	g.counted(reads, began, want, 1)
	if n := len(g.sightings()); n != 2 {
		t.Errorf("the replica logged %d sightings naming the session, want the first and the registration's\n%s", n, g.logs)
	}
}

// Another mismatch found while a good answer is under way counts (R2): the registration finds the key
// naming another session, a refused case, so the missing-key counter and the gauge rise.
func TestAnotherMismatchFoundAsAGoodAnswerIsHeldCounts(t *testing.T) {
	sightedAsAGoodAnswerIsHeld(t, func(g *gate, elsewhere native.Transfer) time.Time {
		elsewhere.SessionID = "ses_sighting_other"
		g.writeKey(elsewhere)
		return g.pending(0)
	}, [3]int64{2, 1, 1})
}

// The cleared mismatch found again while the good answer is under way is a new sighting (R2): the
// registration finds the key at place 8 once more and is ordinary under the latch, and both counters
// rise as at the first count.
func TestTheSameMismatchFoundAsAGoodAnswerIsHeldCountsAgain(t *testing.T) {
	sightedAsAGoodAnswerIsHeld(t, func(g *gate, elsewhere native.Transfer) time.Time {
		g.writeKey(elsewhere)
		began := time.Now()
		_, answer := g.register(0, nil)
		admitted(g.t, "C0's registration under T1's key at place 8 again", answer)
		return began
	}, [3]int64{2, 0, 2})
}

// A confirming read answered past the drop window counts nothing (R2), with the window at 2
// seconds and the drop window at 3: S's missing key records a sighting, and its confirming read,
// begun one window after it, has its read of S's key answered only past the drop window. The
// replica drops the sighting, with the counter and the gauge at 0 and no error line.
func TestAConfirmingReadAnsweredPastTheDropWindowCountsNothing(t *testing.T) {
	const drop = 3 * time.Second
	r := newRig(t, rigConfig{})
	g, reads := startSightings(t, r, drop)
	g.histories.Set(g.sid, moved(t, id.New()))
	subject := transferKeySubject(t, g.sid)
	held, resume := make(chan time.Time, 1), make(chan struct{})
	var armed atomic.Bool
	armed.Store(true)
	var once sync.Once
	resumed := func() { once.Do(func() { close(resume) }) }
	t.Cleanup(catchup.AnswerStoreReadsForTest(g.a.service, func(read bus.StreamRead, leader func() (bus.SubjectMessage, error)) (bus.SubjectMessage, error) {
		if read.Stream == transfersKV && read.Subject == subject && armed.CompareAndSwap(true, false) {
			held <- time.Now()
			<-resume
		}
		return leader()
	}))
	t.Cleanup(resumed)
	g.pending(0)
	began := testwait.Receive(t, "the confirming read held at its read of S's key", held)
	testwait.Span(t, time.Until(began.Add(drop-sightingWindow+sightingWindow/4)), "past the drop window, which ends at most one drop window less one window after the held read began; the held read reports nothing the test could wait for")
	resumed()
	reads.next(t, g.sid, catchup.KeySightingDropped, sightingWindow)
	g.missingIs("after the confirming read answered past the drop window", [3]int64{})
	if n := g.logs.errorsNaming(g.sid); n != 0 {
		t.Errorf("the replica logged %d errors naming the session, want none\n%s", n, g.logs)
	}
}

// A registration that reads another newest move asks a confirming read though its key read fails
// (R2): S, moved under T1 with no transfer key, counts its missing key, and the gauge reads 1. The
// chain then gains T2's move, and S's registration reads T2 as its newest move, fails its read of
// S's transfer key and answers unavailable. One window later a confirming read finds T2 the newest
// move and clears the sighting, long before the drop window's read, and the gauge reads 0.
func TestARegistrationThatReadsAnotherMoveAsksAConfirmingReadThoughItsKeyReadFails(t *testing.T) {
	r := newRig(t, rigConfig{})
	g, reads := startSightings(t, r, 0)
	g.histories.Set(g.sid, moved(t, id.New()))
	began := g.pending(0)
	g.counted(reads, began, [3]int64{1, 1, 0}, 0)
	move := transition(catchup.ProfileNative, 9, moveReason(t, id.New()))
	g.histories.Set(g.sid, catchup.ProfileReading{Head: catchuptest.HistoryHead, Baseline: catchup.Profile{Name: catchup.ProfileLegacy, Version: "1"}, Newest: move, NewestMove: move})
	subject := transferKeySubject(t, g.sid)
	answerPinnedReads(t, g.a, func(read bus.StreamRead, leader func() (bus.SubjectMessage, error)) (bus.SubjectMessage, error) {
		if read.Stream == transfersKV && read.Subject == subject {
			return bus.SubjectMessage{}, errors.New("the test fails the registration's read of the session's transfer key")
		}
		return leader()
	})
	_, answer := g.register(0, nil)
	if answer.Refusal == nil || answer.Refusal.Refused != string(listenerwire.CatchupRefusalUnavailable) {
		raw, _ := json.Marshal(answer)
		t.Fatalf("the registration whose key read fails was answered %s, want unavailable", raw)
	}
	reads.next(t, g.sid, catchup.KeySightingCleared, 2*sightingWindow)
	g.missingIs("after the confirming read that found T2's move", [3]int64{1, 0, 0})
}

// A registration of a session back on legacy asks a confirming read of a newer move (R2): S and R,
// each moved with no transfer key, count their missing keys, and the gauge reads 2. Each chain then
// gains another move to native and a move back to legacy. S registers and R stores a part of a
// registration, each refused transfer_pending since its session is on legacy, and one window later
// each session's confirming read finds the newer move and clears its sighting, long before the drop
// window's read, and the gauge reads 0.
func TestARegistrationOnLegacyThatReadsAnotherMoveAsksAConfirmingRead(t *testing.T) {
	const otherSession = "ses_sighting_legacy"
	r := newRig(t, rigConfig{sessions: []string{otherSession}})
	g, reads := startSightings(t, r, 0)
	other := &gate{t: t, r: r, a: g.a, histories: g.histories, logs: g.logs, sid: otherSession, keyState: native.TransferOpen}
	for _, session := range []*gate{g, other} {
		session.histories.Set(session.sid, moved(t, id.New()))
		session.pending(0)
	}
	testwait.Until(t, "both sessions' missing keys counted", func() ([3]int64, bool) {
		got := g.missing()
		return got, got == [3]int64{2, 2, 0}
	})
	for _, session := range []*gate{g, other} {
		chain := moveChain{t: t, histories: session.histories, sid: session.sid}
		chain.toNative(id.New(), 9)
		chain.toLegacy(10)
	}
	g.pending(0)
	part := native.ContextPartRequest{Change: newChangeID(), Items: []native.ContextPartItem{{Kind: native.ContextPartStagedAuthorityPart, Bytes: []byte("part")}}}
	partRefused(t, r.contextOf(1, otherSession, 0), listenerwire.CatchupVerbRegister, part, native.ContextRefusalTransferPending)
	reads.next(t, g.sid, catchup.KeySightingCleared, 2*sightingWindow, catchup.KeySightingCounted)
	reads.next(t, otherSession, catchup.KeySightingCleared, 2*sightingWindow)
	g.missingIs("after the confirming reads that found the newer moves", [3]int64{2, 0, 0})
}

// Open-key confirmations share a failed read of ENVOY_NOTIFICATIONS' identity too (R2, R6): S and R
// each hold an open key at place 8 and no latch, as in the next test, and each registers once. The
// stream then names no identity, so the window's one read of its stream information fails, and both
// confirming reads fail by it, with no second request and nothing counted. Once the stream names its
// identity again, both sightings count a window later.
func TestOpenKeyConfirmationsOfAWindowShareOneFailedSourceRead(t *testing.T) {
	const otherSession = "ses_sighting_open"
	r := newRig(t, rigConfig{sessions: []string{otherSession}})
	g, reads := startSightingsWith(t, r, 0, replicaConfig{configure: func(c *catchup.Config) {
		catchup.SetPeerSampleEvery(c, time.Hour)
	}})
	other := &gate{t: t, r: r, a: g.a, histories: g.histories, logs: g.logs, sid: otherSession, keyState: native.TransferOpen}
	release := g.holdConfirmingReads()
	infos := g.notificationsInfos()
	for _, session := range []*gate{g, other} {
		transferID := id.New()
		session.histories.Set(session.sid, moved(t, transferID))
		elsewhere := session.key(native.TransferOpen, transferID, "")
		elsewhere.Commit.Transition.Place = 8
		session.put(elsewhere)
	}
	g.pending(0)
	other.pending(0)
	config := r.streamInfo(bus.Stream).Config
	identity := config.Metadata[bus.StreamIDMetadataKey]
	name := func(identity string) {
		t.Helper()
		config.Metadata = maps.Clone(config.Metadata)
		delete(config.Metadata, bus.StreamIDMetadataKey)
		if identity != "" {
			config.Metadata[bus.StreamIDMetadataKey] = identity
		}
		if _, err := r.js.UpdateStream(testnats.Context(t), config); err != nil {
			t.Fatal(err)
		}
	}
	name("")
	release()
	reads.next(t, g.sid, catchup.KeySightingReadFailed, 3*sightingWindow)
	reads.next(t, otherSession, catchup.KeySightingReadFailed, sightingWindow)
	if n := g.notificationsInfos() - infos; n != 1 {
		t.Errorf("the failed confirming reads of two open keys in one window read the stream information of %s %d times, want once", bus.Stream, n)
	}
	g.missingIs("after the failed confirming reads", [3]int64{})
	name(identity)
	testwait.Until(t, "both open keys' sightings counted once the stream names its identity", func() ([3]int64, bool) {
		got := g.missing()
		return got, got == [3]int64{2, 2, 0}
	})
}

// Open-key confirmations share one read of ENVOY_NOTIFICATIONS' identity a window (R2, R6): S and R,
// each moved under its own transfer at place 7, hold an open key at place 8 and no latch, a key
// that would activate at another place, and each registers once, refused transfer_pending. Both
// confirming reads come within one window, need the source stream's identity to tell that the key
// would activate, and count, with the gauge at 2; between the registrations and the counts the
// storage connection asks for the stream information of ENVOY_NOTIFICATIONS once.
func TestOpenKeyConfirmationsOfAWindowShareOneSourceRead(t *testing.T) {
	const otherSession = "ses_sighting_open"
	r := newRig(t, rigConfig{sessions: []string{otherSession}})
	g, _ := startSightingsWith(t, r, 0, replicaConfig{configure: func(c *catchup.Config) {
		catchup.SetPeerSampleEvery(c, time.Hour)
	}})
	other := &gate{t: t, r: r, a: g.a, histories: g.histories, logs: g.logs, sid: otherSession, keyState: native.TransferOpen}
	infos := g.notificationsInfos()
	for _, session := range []*gate{g, other} {
		transferID := id.New()
		session.histories.Set(session.sid, moved(t, transferID))
		elsewhere := session.key(native.TransferOpen, transferID, "")
		elsewhere.Commit.Transition.Place = 8
		session.put(elsewhere)
		session.pending(0)
	}
	testwait.Until(t, "both open keys' sightings counted", func() ([3]int64, bool) {
		got := g.missing()
		return got, got == [3]int64{2, 2, 0}
	})
	if n := g.notificationsInfos() - infos; n != 1 {
		t.Errorf("the confirming reads of two open keys in one window read the stream information of %s %d times, want once", bus.Stream, n)
	}
}
