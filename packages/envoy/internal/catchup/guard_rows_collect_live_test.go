//go:build natslive

package catchup_test

import (
	"context"
	"errors"
	"fmt"
	"slices"
	"strconv"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/nats-io/nats.go/jetstream"

	"github.com/sjawhar/envoy/internal/bus"
	"github.com/sjawhar/envoy/internal/catchup"
	"github.com/sjawhar/envoy/internal/catchup/catchuptest"
	"github.com/sjawhar/envoy/internal/id"
	"github.com/sjawhar/envoy/internal/testnats"
	"github.com/sjawhar/envoy/listenerwire"
	"github.com/sjawhar/envoy/listenerwire/native"
)

func init() {
	refusalRows = append(refusalRows,
		collectionRecordRow(), creationCollectionRecordRow(), collectorHeadDeleteRow(), collectorKeyDeleteRow(),
		partStoredAgainRow(), indexKeyStoredAgainRow(), holdRenewalRow(), holdDeleteRow(),
		fallbackSyncAboveRow(), holdFirstRow(), generationKeyRow(), fallbackSyncRow())
}

// The held attempt's times of the hold rows that wait for a renewal or a second read: a renewal
// each second under a 3-second TTL, T_a of 4 seconds, a second read a second after a context is
// set aside, and 8 seconds for both.
const (
	rowsHoldTTL       = 3 * time.Second
	rowsHoldRenewal   = time.Second
	rowsHoldAttempt   = 4 * time.Second
	rowsHoldReadAgain = time.Second
	rowsHoldBound     = 8 * time.Second
	// rowsLandingWait is the fallback rows' landing_wait, so a wait for a sync whose record left
	// runs out within the row's time.
	rowsLandingWait = 1500 * time.Millisecond
)

// otherPassHold is another pass's hold of a context.
var otherPassHold = listenerwire.CatchupContextHold{Replica: "3333333333333333", Attempt: "4444444444444444"}

// collectorRun is what one run's replica hooks and its row's prepare share: the replica's clock,
// how many of each head subject's collection records the hook refuses and how many it was asked to
// write, a function told of each such try, each context a pass set aside, and whether each wait of
// a fallback sync ran out.
type collectorRun struct {
	clock  *collectionClock
	mu     sync.Mutex
	refuse map[string]int
	tries  map[string]int
	tried  func(ctx context.Context, subject string, try int)
	aside  []contextSetAside
	waits  []bool
}

type contextSetAside struct {
	cid string
	at  time.Time
}

// collectorRow gives row a replica on a collectorRun of its own in each run, configured by
// configure, and prepare, which readies the run on it.
func collectorRow(row refusalRow, configure func(*catchup.Config), prepare func(t *testing.T, r *rig, run *collectorRun, start func() *replica) refusalCase) refusalRow {
	var current *collectorRun
	row.replica = func(c *replicaConfig) {
		run := current
		c.now = run.clock.now
		c.configure = configure
		c.hooks.CollectionRecordWriting = run.recordWriting
		c.hooks.ContextSetAside = run.setAside
		c.hooks.CollectorWait = run.collectorWait
	}
	row.prepare = func(t *testing.T, r *rig, start func() *replica) refusalCase {
		current = &collectorRun{clock: &collectionClock{}, refuse: map[string]int{}, tries: map[string]int{}}
		return prepare(t, r, current, start)
	}
	return row
}

// refuseRecords makes the hook refuse the next n collection records on the head subject, every one
// for -1, with the error of a write still in flight on that subject.
func (run *collectorRun) refuseRecords(subject string, n int) {
	run.mu.Lock()
	defer run.mu.Unlock()
	run.refuse[subject], run.tries[subject] = n, 0
}

func (run *collectorRun) setTried(tried func(ctx context.Context, subject string, try int)) {
	run.mu.Lock()
	defer run.mu.Unlock()
	run.tried = tried
}

func (run *collectorRun) recordWriting(ctx context.Context, subject string) error {
	run.mu.Lock()
	run.tries[subject]++
	try, refuse, tried := run.tries[subject], run.refuse[subject], run.tried
	run.mu.Unlock()
	if tried != nil {
		tried(ctx, subject, try)
	}
	if refuse < 0 || try <= refuse {
		return bus.ErrSubjectInFlight
	}
	return nil
}

func (run *collectorRun) setAside(_ context.Context, _, cid string) {
	run.mu.Lock()
	defer run.mu.Unlock()
	run.aside = append(run.aside, contextSetAside{cid: cid, at: time.Now()})
}

func (run *collectorRun) collectorWait(_ context.Context, step int, _ time.Duration) func(bool) {
	return func(timedOut bool) {
		if step != 3 {
			return
		}
		run.mu.Lock()
		defer run.mu.Unlock()
		run.waits = append(run.waits, timedOut)
	}
}

// setAsides is when a pass set aside the context cid, in order.
func (run *collectorRun) setAsides(cid string) []time.Time {
	run.mu.Lock()
	defer run.mu.Unlock()
	var at []time.Time
	for _, aside := range run.aside {
		if aside.cid == cid {
			at = append(at, aside.at)
		}
	}
	return at
}

// syncWaits is whether each wait of a fallback sync ran out, in order.
func (run *collectorRun) syncWaits() []bool {
	run.mu.Lock()
	defer run.mu.Unlock()
	return slices.Clone(run.waits)
}

// laterSends is each write of refused's kind on refused's subject that the replica told the seam
// of after the seam refused refused.
func laterSends(seam *refusalSeam, refused conditionalCall) []conditionalCall {
	seam.mu.Lock()
	defer seam.mu.Unlock()
	var later []conditionalCall
	for _, call := range seam.calls {
		if call.kind == refused.kind && call.subject == refused.subject && call.at > refused.at {
			later = append(later, call)
		}
	}
	return later
}

// changedTo is the sequence another writer's write left on the refused subject.
func changedTo(seam *refusalSeam) uint64 {
	seam.mu.Lock()
	defer seam.mu.Unlock()
	return seam.changed
}

// expectedOf is the last sequence of its subject, or of the subject its write named, that msg's
// write expected.
func expectedOf(msg bus.SubjectMessage) string {
	return headerValueOf(msg.Header, jetstream.ExpectedLastSubjSeqHeader)
}

// writtenBy stores data under header on subject of envoy_context_records conditional on the
// subject's last sequence expected, as another writer's write, and answers its sequence.
func writtenBy(ctx context.Context, r *rig, subject string, data []byte, header map[string][]string, expected uint64) (uint64, error) {
	return (&bus.Client{Conn: r.operator}).PublishIfLastSubjectSequence(ctx, catchuptest.ContextRecordsStream, bus.SubjectWrite{Subject: subject, Header: header, Data: data}, "", expected)
}

// storedAgainBy stores again the bytes and headers of a key's last message, conditional on the
// sequence a refused write expected, as another writer's store of that key.
func storedAgainBy(r *rig) func(ctx context.Context, subject string, expected uint64) (uint64, error) {
	return func(ctx context.Context, subject string, expected uint64) (uint64, error) {
		msg, err := (&bus.Client{Conn: r.operator}).LastBySubject(ctx, catchuptest.ContextRecordsStream, subject)
		if err != nil {
			return 0, err
		}
		if msg.Sequence != expected {
			return 0, fmt.Errorf("%s is at %d, not at the %d the refused write expects", subject, msg.Sequence, expected)
		}
		header := map[string][]string{}
		for name, values := range msg.Header {
			if !strings.HasPrefix(name, "Nats-") {
				header[name] = values
			}
		}
		return writtenBy(ctx, r, subject, msg.Data, header, expected)
	}
}

// collectedBy writes over a creation record, conditional on the sequence a refused write expected,
// that record carrying collect, as another collector's collection record.
func collectedBy(r *rig) func(ctx context.Context, subject string, expected uint64) (uint64, error) {
	return func(ctx context.Context, subject string, expected uint64) (uint64, error) {
		msg, err := (&bus.Client{Conn: r.operator}).LastBySubject(ctx, catchuptest.ContextRecordsStream, subject)
		if err != nil {
			return 0, err
		}
		if msg.Sequence != expected {
			return 0, fmt.Errorf("%s is at %d, not at the %d the refused write expects", subject, msg.Sequence, expected)
		}
		creation, err := listenerwire.DecodeCatchup[listenerwire.CatchupContextCreation](msg.Data)
		if err != nil {
			return 0, err
		}
		creation.Collect = &listenerwire.CatchupHeadCollect{Keys: 1}
		data, err := listenerwire.EncodeCatchup(creation)
		if err != nil {
			return 0, err
		}
		return writtenBy(ctx, r, subject, data, nil, expected)
	}
}

// heldBy stores value on a context's hold key, with the hold's 30-second Nats-TTL, conditional on
// the sequence a refused write expected, as a pass's hold.
func heldBy(r *rig, value listenerwire.CatchupContextHold) func(ctx context.Context, subject string, expected uint64) (uint64, error) {
	return func(ctx context.Context, subject string, expected uint64) (uint64, error) {
		data, err := listenerwire.EncodeCatchup(value)
		if err != nil {
			return 0, err
		}
		return writtenBy(ctx, r, subject, data, map[string][]string{"Nats-TTL": {catchup.ContextHoldTTL.String()}}, expected)
	}
}

// syncedBy stores a sync under a nonce of its own on h.sync, conditional on the sequence a refused
// write expected, as another pass's sync.
func syncedBy(r *rig) func(ctx context.Context, subject string, expected uint64) (uint64, error) {
	return func(ctx context.Context, subject string, expected uint64) (uint64, error) {
		data, err := listenerwire.EncodeCatchup(listenerwire.CatchupContextSync{Nonce: id.New()})
		if err != nil {
			return 0, err
		}
		return writtenBy(ctx, r, subject, data, nil, expected)
	}
}

// generationCreatedBy creates the generation key, an empty body at 0, as a pass of another replica
// or the replica's own earlier create whose answer was lost does.
func generationCreatedBy(r *rig) func(ctx context.Context, subject string, expected uint64) (uint64, error) {
	return func(ctx context.Context, subject string, expected uint64) (uint64, error) {
		return writtenBy(ctx, r, subject, nil, nil, expected)
	}
}

// orphanedContext registers the context of index index of rigSession and stores under it the text
// of topic, which no commit names, so a pass past the text's 72 hours deletes it under a collection
// record on the registered head; it answers the context and the text's key.
func orphanedContext(t *testing.T, r *rig, index int, topic string) (*contextClient, string) {
	t.Helper()
	c := r.contextOf(1, rigSession, index)
	c.registered()
	return c, orphanText(t, r, c.ctx, topic)
}

// decodedHold is the hold msg holds.
func decodedHold(t *testing.T, msg bus.SubjectMessage) listenerwire.CatchupContextHold {
	t.Helper()
	value, err := listenerwire.DecodeCatchup[listenerwire.CatchupContextHold](msg.Data)
	if err != nil {
		t.Fatalf("the hold %q at %d: %v", msg.Data, msg.Sequence, err)
	}
	return value
}

// requireSentAgainAt fails t unless the replica wrote refused's kind on its subject again after the
// refusal, conditional on expected.
func requireSentAgainAt(t *testing.T, seam *refusalSeam, refused conditionalCall, expected uint64) {
	t.Helper()
	later := laterSends(seam, refused)
	if !slices.ContainsFunc(later, func(call conditionalCall) bool { return call.expected == expected }) {
		t.Errorf("after the refused %s of %s at %d the replica wrote %+v, want it written again at %d", refused.kind, refused.subject, refused.expected, later, expected)
	}
}

// requireNotSentAgain fails t if the replica wrote refused's kind on its subject after the refusal.
func requireNotSentAgain(t *testing.T, seam *refusalSeam, refused conditionalCall, what string) {
	t.Helper()
	if later := laterSends(seam, refused); len(later) != 0 {
		t.Errorf("after the refused %s of %s at %d the replica wrote it again %+v, want %s", refused.kind, refused.subject, refused.expected, later, what)
	}
}

func collectionRecordRow() refusalRow {
	return collectorRow(refusalRow{kind: "head-collection", family: familyStore}, nil, func(t *testing.T, r *rig, run *collectorRun, start func() *replica) refusalCase {
		a := start()
		c, text := orphanedContext(t, r, 0, "notifications.test.refusal.collection")
		run.clock.advance(73 * time.Hour)
		return refusalCase{
			change: lostMark(r, ""),
			act:    func(t *testing.T) { collectionPass(t, passCollector(a)) },
			check: func(t *testing.T, shape refusalRun, refused conditionalCall, seam *refusalSeam) {
				expected := refused.expected
				if shape.changed {
					expected = changedTo(seam)
				}
				requireSentAgainAt(t, seam, refused, expected)
				h := r.writer.Head(c.sid, c.ctx)
				if h.Value == nil || h.Value.Collect == nil || h.Revision <= expected || (h.Value.Lost != "") != shape.changed {
					t.Fatalf("after the refused collection record at %d the head is %+v, want a collection record above %d, carrying lost only where another write marked the head lost", refused.expected, h, expected)
				}
				if marker := collectionDeleted(t, r, text, "72h"); marker.Sequence <= h.Revision {
					t.Errorf("the unneeded text was deleted at %d, before the collection record landed at %d", marker.Sequence, h.Revision)
				}
				holdsCounted(t, a.service, "landed")
			},
		}
	})
}

func creationCollectionRecordRow() refusalRow {
	return collectorRow(refusalRow{kind: "head-collection", name: "head-collection-creation", family: familyStore}, nil, func(t *testing.T, r *rig, run *collectorRun, start func() *replica) refusalCase {
		a := start()
		cid, text := abandonedCreation(t, r, 0)
		r.writer.Landed(rigSession, cid, r.writer.Head(rigSession, cid).Revision)
		run.clock.advance(73 * time.Hour)
		return refusalCase{
			change: collectedBy(r),
			act:    func(t *testing.T) { collectionPass(t, passCollector(a)) },
			check: func(t *testing.T, shape refusalRun, refused conditionalCall, seam *refusalSeam) {
				expected := refused.expected
				if shape.changed {
					expected = changedTo(seam)
				}
				requireSentAgainAt(t, seam, refused, expected)
				collectionDeleted(t, r, text, "72h")
				headMarked(t, r, cid)
				holdsCounted(t, a.service, "landed")
			},
		}
	})
}

func collectorHeadDeleteRow() refusalRow {
	return collectorRow(refusalRow{kind: "head-delete", family: familyStore}, nil, func(t *testing.T, r *rig, run *collectorRun, start func() *replica) refusalCase {
		a := start()
		c := r.contextOf(1, rigSession, 0)
		c.registered()
		c.retired()
		run.clock.advance(73 * time.Hour)
		key, err := native.ContextHeadKey(c.sid, c.ctx)
		if err != nil {
			t.Fatal(err)
		}
		return refusalCase{
			change: lostMark(r, ""),
			act:    func(t *testing.T) { collectionPass(t, passCollector(a)) },
			check: func(t *testing.T, shape refusalRun, refused conditionalCall, seam *refusalSeam) {
				if !shape.changed {
					requireSentAgainAt(t, seam, refused, refused.expected)
					if marker := collectionDeleted(t, r, key, "72h"); expectedOf(marker) != strconv.FormatUint(refused.expected, 10) {
						t.Errorf("the head's marker expected %q, want the collection record's revision %d", expectedOf(marker), refused.expected)
					}
					return
				}
				changed := changedTo(seam)
				if h := r.writer.Head(c.sid, c.ctx); h.Marker || h.Revision != changed || h.Value == nil || h.Value.Lost != listenerwire.CatchupLostKept {
					t.Fatalf("after the refused delete of the head at %d the head is %+v, want the lost head another write left at %d", refused.expected, h, changed)
				}
				requireNotSentAgain(t, seam, refused, "none over the moved head")
				collectionPass(t, passCollector(a))
				if marker := collectionDeleted(t, r, key, "72h"); expectedOf(marker) != strconv.FormatUint(changed, 10) {
					t.Errorf("the next pass's marker of the head expected %q, want the revision %d it read", expectedOf(marker), changed)
				}
			},
		}
	})
}

func collectorKeyDeleteRow() refusalRow {
	return collectorRow(refusalRow{kind: "collect-delete", family: familyStore}, nil, func(t *testing.T, r *rig, run *collectorRun, start func() *replica) refusalCase {
		a := start()
		_, text := orphanedContext(t, r, 0, "notifications.test.refusal.delete")
		original := collectionPresent(t, r, text).Sequence
		run.clock.advance(73 * time.Hour)
		return refusalCase{
			change: storedAgainBy(r),
			act:    func(t *testing.T) { collectionPass(t, passCollector(a)) },
			check: func(t *testing.T, shape refusalRun, refused conditionalCall, seam *refusalSeam) {
				if refused.subject != keyPrefixOf(text) {
					t.Fatalf("the seam refused the delete of %s, want the unneeded text %s", refused.subject, text)
				}
				before := original
				if shape.changed {
					before = changedTo(seam)
				}
				if msg := collectionPresent(t, r, text); msg.Sequence != before {
					t.Fatalf("after the refused delete the text is at %d, want it left at %d to the next pass", msg.Sequence, before)
				}
				requireNotSentAgain(t, seam, refused, "the key left to the next pass")
				collectionPass(t, passCollector(a))
				if marker := collectionDeleted(t, r, text, "72h"); expectedOf(marker) != strconv.FormatUint(before, 10) {
					t.Errorf("the next pass's delete of the text expected %q, want the revision %d it read", expectedOf(marker), before)
				}
			},
		}
	})
}

// keyPrefixOf is key's subject in envoy_context_records.
func keyPrefixOf(key string) string {
	return "$KV." + native.ContextRecordsBucket + "." + key
}

func partStoredAgainRow() refusalRow {
	return collectorRow(refusalRow{kind: "collect-store-again", family: familyStore}, nil, func(t *testing.T, r *rig, run *collectorRun, start func() *replica) refusalCase {
		a := start()
		c := r.contextOf(1, rigSession, 0)
		c.registered()
		part, err := native.ContextAuthorityKey(c.sid, c.ctx, 0)
		if err != nil {
			t.Fatal(err)
		}
		original := collectionPresent(t, r, part)
		run.clock.advance(49 * time.Hour)
		return refusalCase{
			change: storedAgainBy(r),
			act:    func(t *testing.T) { collectionPass(t, passCollector(a)) },
			check: func(t *testing.T, shape refusalRun, refused conditionalCall, seam *refusalSeam) {
				if refused.subject != keyPrefixOf(part) {
					t.Fatalf("the seam refused the store again of %s, want the authority part %s", refused.subject, part)
				}
				before := original.Sequence
				if shape.changed {
					before = changedTo(seam)
				}
				if msg := collectionPresent(t, r, part); msg.Sequence != before {
					t.Fatalf("after the refused store again the part is at %d, want it left at %d to the next pass", msg.Sequence, before)
				}
				requireNotSentAgain(t, seam, refused, "the key left to the next pass")
				collectionPass(t, passCollector(a))
				msg := collectionPresent(t, r, part)
				if msg.Sequence <= before || expectedOf(msg) != strconv.FormatUint(before, 10) || string(msg.Data) != string(original.Data) {
					t.Fatalf("after the next pass the part is %+v, want its own bytes stored again on the revision %d that pass read", msg, before)
				}
			},
		}
	})
}

func indexKeyStoredAgainRow() refusalRow {
	return collectorRow(refusalRow{kind: "collect-store-again", name: "collect-store-again-index", family: familySubjectKey}, nil, func(t *testing.T, r *rig, run *collectorRun, start func() *replica) refusalCase {
		a := start()
		const topic = "notifications.test.refusal.index"
		c := r.contextOf(1, rigSession, 0)
		c.registered(topic)
		follower, _ := indexKeysOf(t, c, topic, false)
		text := collectionTopic(t, c.ctx, topic)
		followerBefore, textBefore := collectionPresent(t, r, follower).Sequence, collectionPresent(t, r, text).Sequence
		run.clock.advance(49 * time.Hour)
		return refusalCase{
			change: lostMark(r, catchuptest.HeadKey(t, c.sid, c.ctx)),
			act:    func(t *testing.T) { collectionPass(t, passCollector(a)) },
			check: func(t *testing.T, shape refusalRun, refused conditionalCall, seam *refusalSeam) {
				if refused.subject != keyPrefixOf(follower) {
					t.Fatalf("the seam refused the store again of %s, want the follower index key %s", refused.subject, follower)
				}
				if msg := collectionPresent(t, r, follower); msg.Sequence != followerBefore {
					t.Fatalf("after the refused store again the index key is at %d, want it left at %d to the next pass", msg.Sequence, followerBefore)
				}
				if msg := collectionPresent(t, r, text); msg.Sequence != textBefore {
					t.Errorf("after the refused store of the index key the text was stored again at %d, want the attempt on the context ended", msg.Sequence)
				}
				requireNotSentAgain(t, seam, refused, "the key left to the next pass")
				expected := refused.expected
				if shape.changed {
					expected = changedTo(seam)
				}
				collectionPass(t, passCollector(a))
				if msg := collectionPresent(t, r, follower); msg.Sequence <= followerBefore || expectedOf(msg) != strconv.FormatUint(expected, 10) {
					t.Fatalf("after the next pass the index key is %+v, want it stored again on the head at %d", msg, expected)
				}
			},
		}
	})
}

func shortHolds(c *catchup.Config) {
	catchup.SetHoldTimes(c, rowsHoldTTL, rowsHoldRenewal)
	catchup.SetCollectionAttemptTimes(c, rowsHoldAttempt, rowsHoldReadAgain, rowsHoldBound)
}

func holdRenewalRow() refusalRow {
	return collectorRow(refusalRow{kind: "hold-renewal", family: familyStore}, shortHolds, func(t *testing.T, r *rig, run *collectorRun, start func() *replica) refusalCase {
		a := start()
		c, _ := orphanedContext(t, r, 0, "notifications.test.refusal.renewal")
		run.clock.advance(73 * time.Hour)
		pass := collectionAttempt(t, passCollector(a), c.ctx)
		head := catchuptest.HeadKey(t, c.sid, c.ctx)
		var err error
		var ended time.Time
		return refusalCase{
			change: heldBy(r, otherPassHold),
			act: func(t *testing.T) {
				run.refuseRecords(head, -1)
				err = pass.Collect(testnats.Context(t))
				ended = time.Now()
			},
			check: func(t *testing.T, shape refusalRun, refused conditionalCall, seam *refusalSeam) {
				if !errors.Is(err, bus.ErrWrongLastSequence) {
					t.Fatalf("the held attempt ended with %v, want its renewal's refusal", err)
				}
				if took := ended.Sub(refused.sent); took > time.Second {
					t.Errorf("the held attempt ended %s after its refused renewal, want at once, short of T_a", took)
				}
				holdsCounted(t, a.service, "hold_lost")
				if !shape.changed {
					collectionDeleted(t, r, holdKey(t, c), rowsHoldTTL.String())
					return
				}
				if got := collectionPresent(t, r, holdKey(t, c)); got.Sequence != changedTo(seam) || decodedHold(t, got) != otherPassHold {
					t.Fatalf("after the refused renewal the hold key holds %s at %d, want the other pass's hold at %d", got.Data, got.Sequence, changedTo(seam))
				}
			},
		}
	})
}

func holdDeleteRow() refusalRow {
	return collectorRow(refusalRow{kind: "hold-delete", family: familyStore}, nil, func(t *testing.T, r *rig, run *collectorRun, start func() *replica) refusalCase {
		a := start()
		c, text := orphanedContext(t, r, 0, "notifications.test.refusal.hold.delete")
		run.clock.advance(73 * time.Hour)
		pass := collectionAttempt(t, passCollector(a), c.ctx)
		head := catchuptest.HeadKey(t, c.sid, c.ctx)
		var err error
		return refusalCase{
			change: heldBy(r, otherPassHold),
			act: func(t *testing.T) {
				run.refuseRecords(head, 1)
				err = pass.Collect(testnats.Context(t))
			},
			check: func(t *testing.T, shape refusalRun, refused conditionalCall, seam *refusalSeam) {
				if err != nil {
					t.Fatalf("the held attempt ended with %v, want its collection landed", err)
				}
				collectionDeleted(t, r, text, "72h")
				holdsCounted(t, a.service, "landed")
				requireNotSentAgain(t, seam, refused, "the hold left to its TTL")
				got := collectionPresent(t, r, holdKey(t, c))
				value := decodedHold(t, got)
				if shape.changed {
					if got.Sequence != changedTo(seam) || value != otherPassHold {
						t.Fatalf("after the refused delete the hold key holds %s at %d, want the other pass's hold at %d", got.Data, got.Sequence, changedTo(seam))
					}
					return
				}
				if got.Sequence != refused.expected || value == otherPassHold || value.Attempt == "" {
					t.Fatalf("after the refused delete the hold key holds %s at %d, want the pass's own hold at %d until its TTL", got.Data, got.Sequence, refused.expected)
				}
			},
		}
	})
}

func shortLandings(c *catchup.Config) {
	c.Settings.LandingWait = rowsLandingWait
}

// unprovedCreation writes a due creation head of the context of index 1 of rigSession, lands it and
// moves the run's clock past its 72 hours, with h.sync holding nothing: once the head subjects'
// records leave ENVOY_NOTIFICATIONS (dropContextRecords), as their age does, only a fallback sync
// proves the head. It answers the context.
func unprovedCreation(t *testing.T, r *rig, run *collectorRun) string {
	t.Helper()
	cid, _ := abandonedCreation(t, r, 1)
	r.writer.Landed(rigSession, cid, r.writer.Head(rigSession, cid).Revision)
	run.clock.advance(73 * time.Hour)
	purgeSubject(t, r, catchuptest.ContextRecordsStream, native.ContextSyncKeySubject)
	return cid
}

func fallbackSyncAboveRow() refusalRow {
	return collectorRow(refusalRow{kind: "fallback-sync-above", family: familyStore}, shortLandings, func(t *testing.T, r *rig, run *collectorRun, start func() *replica) refusalCase {
		a := start()
		cid := unprovedCreation(t, r, run)
		synced := r.writer.WriteKey(native.ContextSyncKey, encode(t, listenerwire.CatchupContextSync{Nonce: id.New()}), 0)
		awaitSyncLanded(t, r)
		var err error
		return refusalCase{
			change: syncedBy(r),
			act: func(t *testing.T) {
				dropContextRecords(t, r)
				err = passCollector(a).Pass(testnats.Context(t))
			},
			check: func(t *testing.T, shape refusalRun, refused conditionalCall, seam *refusalSeam) {
				if err != nil {
					t.Fatalf("the pass ended with %v", err)
				}
				if refused.expected != synced {
					t.Fatalf("the seam refused the fallback sync at %d, want the sync at %d", refused.expected, synced)
				}
				msg := collectionPresent(t, r, native.ContextSyncKey)
				waits := run.syncWaits()
				if shape.changed {
					if msg.Sequence != changedTo(seam) {
						t.Fatalf("after the refused fallback sync h.sync is at %d, want the other sync at %d and no second sync", msg.Sequence, changedTo(seam))
					}
					if !slices.Equal(waits, []bool{false}) {
						t.Errorf("the pass's fallback waits ran out %v, want one wait that the other sync's record ended", waits)
					}
					headMarked(t, r, cid)
					return
				}
				if msg.Sequence != synced {
					t.Fatalf("after the refused fallback sync h.sync is at %d, want it left at %d", msg.Sequence, synced)
				}
				if !slices.Equal(waits, []bool{true}) {
					t.Errorf("the pass's fallback waits ran out %v, want its one wait for the sync at %d, whose record left, to run out", waits, synced)
				}
				if h := r.writer.Head(rigSession, cid); h.Creation == nil || h.Creation.Collect != nil {
					t.Fatalf("after a fallback wait that ran out the head is %+v, want it left unproved to the next pass", h)
				}
				collectionPass(t, passCollector(a))
				if msg := collectionPresent(t, r, native.ContextSyncKey); msg.Sequence <= synced || expectedOf(msg) != strconv.FormatUint(synced, 10) {
					t.Fatalf("after the next pass h.sync is %+v, want a sync put on the revision %d", msg, synced)
				}
				headMarked(t, r, cid)
			},
		}
	})
}

func holdFirstRow() refusalRow {
	return collectorRow(refusalRow{kind: "hold-first", family: familyStore}, shortHolds, func(t *testing.T, r *rig, run *collectorRun, start func() *replica) refusalCase {
		a := start()
		c, text := orphanedContext(t, r, 0, "notifications.test.refusal.hold.first")
		helper, _ := orphanedContext(t, r, 1, "notifications.test.refusal.hold.helper")
		run.clock.advance(73 * time.Hour)
		own := ownEarlierHold(t, r, run, a, helper)
		pass := collectionAttempt(t, passCollector(a), c.ctx)
		head := catchuptest.HeadKey(t, c.sid, c.ctx)
		var err error
		var ended time.Time
		return refusalCase{
			change: heldBy(r, otherPassHold),
			own:    heldBy(r, own),
			act: func(t *testing.T) {
				run.refuseRecords(head, 1)
				err = pass.Collect(testnats.Context(t))
				ended = time.Now()
			},
			check: func(t *testing.T, shape refusalRun, refused conditionalCall, seam *refusalSeam) {
				asides := run.setAsides(c.ctx)
				if len(asides) != 1 {
					t.Fatalf("the pass set the context aside at %v, want once, after its refused first put", asides)
				}
				readAgain := asides[0].Add(rowsHoldReadAgain)
				if ended.Before(readAgain) {
					t.Errorf("the attempt ended %s after the context was set aside, before its read %s later", ended.Sub(asides[0]), rowsHoldReadAgain)
				}
				for _, later := range laterSends(seam, refused) {
					if later.sent.Before(readAgain) {
						t.Errorf("the pass put the hold again %s after setting the context aside, before its read %s later", later.sent.Sub(asides[0]), rowsHoldReadAgain)
					}
				}
				msg, held := collectionKey(t, r, holdKey(t, c))
				switch {
				case shape.changed || shape.own:
					want := otherPassHold
					if shape.own {
						want = own
					}
					if err == nil {
						t.Errorf("the pass collected the context while a hold stood")
					}
					if !held || msg.Sequence != changedTo(seam) || decodedHold(t, msg) != want {
						t.Fatalf("after the refused first put the hold key holds %+v (held %t), want the hold found at %d", msg, held, changedTo(seam))
					}
					collectionPresent(t, r, text)
				case shape.unready:
					if err == nil {
						t.Errorf("the pass collected the context while its hold key could not be read")
					}
					if held {
						t.Fatalf("the pass stored %+v on an unreadable hold key", msg)
					}
					collectionPresent(t, r, text)
				default:
					if err != nil {
						t.Fatalf("the pass's read %s after setting the context aside found no hold, and it ended with %v, want the context collected under its hold", rowsHoldReadAgain, err)
					}
					collectionDeleted(t, r, text, "72h")
				}
			},
		}
	})
}

// ownEarlierHold runs a held attempt of a on helper, whose first collection record the hook refuses,
// and answers the hold that attempt put under another attempt's nonce: an earlier hold of a's own.
func ownEarlierHold(t *testing.T, r *rig, run *collectorRun, a *replica, helper *contextClient) listenerwire.CatchupContextHold {
	t.Helper()
	head, hold := catchuptest.HeadKey(t, helper.sid, helper.ctx), keyPrefixOf(holdKey(t, helper))
	var own listenerwire.CatchupContextHold
	var ownErr error
	run.setTried(func(ctx context.Context, subject string, try int) {
		if subject != head || try != 2 {
			return
		}
		msg, err := (&bus.Client{Conn: r.operator}).LastBySubject(ctx, catchuptest.ContextRecordsStream, hold)
		if err != nil {
			ownErr = err
			return
		}
		own, ownErr = listenerwire.DecodeCatchup[listenerwire.CatchupContextHold](msg.Data)
	})
	run.refuseRecords(head, 1)
	pass := collectionAttempt(t, passCollector(a), helper.ctx)
	if err := pass.Collect(testnats.Context(t)); err != nil {
		t.Fatalf("the helper's held attempt: %v", err)
	}
	run.setTried(nil)
	if ownErr != nil || own.Replica == "" {
		t.Fatalf("the helper's hold read %+v, %v; want the replica's hold", own, ownErr)
	}
	own.Attempt = "0123456789abcdef"
	return own
}

func generationKeyRow() refusalRow {
	return collectorRow(refusalRow{kind: "generation", family: familyStore}, nil, func(t *testing.T, r *rig, run *collectorRun, start func() *replica) refusalCase {
		a := start()
		due := dueContext(t, r, run.clock)
		key, err := listenerwire.CatchupGenerationKey(r.writer.ContextRecordsIdentity())
		if err != nil {
			t.Fatal(err)
		}
		var passErr error
		return refusalCase{
			change: generationCreatedBy(r),
			own:    generationCreatedBy(r),
			act:    func(t *testing.T) { passErr = passCollector(a).Pass(testnats.Context(t)) },
			check: func(t *testing.T, shape refusalRun, refused conditionalCall, seam *refusalSeam) {
				if passErr != nil {
					t.Fatalf("the pass ended with %v, want it to go on after the refused generation key", passErr)
				}
				if refused.subject != keyPrefixOf(key) {
					t.Fatalf("the seam refused %s, want the generation key %s", refused.subject, key)
				}
				collectionDeleted(t, r, due, "72h")
				if shape.changed || shape.own {
					collectionPass(t, passCollector(a))
					if msg := collectionPresent(t, r, key); msg.Sequence != changedTo(seam) {
						t.Fatalf("the generation key is at %d, want the key found at %d never written again", msg.Sequence, changedTo(seam))
					}
					requireNotSentAgain(t, seam, refused, "the key found taken as stored")
					return
				}
				if msg, held := collectionKey(t, r, key); held {
					t.Fatalf("the refused pass stored %+v on the generation key, want nothing", msg)
				}
				if shape.unready {
					if counted, _ := unreadableSeries(t, a.service, catchuptest.ContextRecordsStream); counted != 1 {
						t.Errorf("envoy_unreadable_subject_total{stream=%q,writer=\"catchup\"} = %d, want the re-read's one", catchuptest.ContextRecordsStream, counted)
					}
					seam.guard.release()
				}
				collectionPass(t, passCollector(a))
				if msg := collectionPresent(t, r, key); expectedOf(msg) != "0" {
					t.Fatalf("the next pass's generation key expected %q, want it created at 0", expectedOf(msg))
				}
			},
		}
	})
}

func fallbackSyncRow() refusalRow {
	return collectorRow(refusalRow{kind: "fallback-sync", family: familyStore}, shortLandings, func(t *testing.T, r *rig, run *collectorRun, start func() *replica) refusalCase {
		a := start()
		proved, provedText := abandonedCreation(t, r, 2)
		r.writer.Landed(rigSession, proved, r.writer.Head(rigSession, proved).Revision)
		cid := unprovedCreation(t, r, run)
		var err error
		return refusalCase{
			change: syncedBy(r),
			own:    syncedBy(r),
			act: func(t *testing.T) {
				dropRecordsOf(t, r, contextSubjectOf(t, cid), native.ContextSyncSubject)
				err = passCollector(a).Pass(testnats.Context(t))
			},
			check: func(t *testing.T, shape refusalRun, refused conditionalCall, seam *refusalSeam) {
				if err != nil {
					t.Fatalf("the pass ended with %v, want it to go on after the refused fallback sync", err)
				}
				collectionDeleted(t, r, provedText, "72h")
				marker := headMarked(t, r, proved)
				if shape.changed || shape.own {
					if msg := collectionPresent(t, r, native.ContextSyncKey); msg.Sequence != changedTo(seam) {
						t.Fatalf("h.sync is at %d, want the sync found at %d and no second sync", msg.Sequence, changedTo(seam))
					}
					headMarked(t, r, cid)
					return
				}
				if msg, held := collectionKey(t, r, native.ContextSyncKey); held {
					t.Fatalf("the refused pass stored %+v on h.sync, want nothing from it, a later pass storing the sync", msg)
				}
				if h := r.writer.Head(rigSession, cid); h.Marker {
					t.Fatalf("the refused pass collected the head with no sync to prove it: %+v", h)
				}
				if shape.unready {
					seam.guard.release()
				}
				r.writer.Landed(rigSession, proved, marker.Sequence)
				dropContextRecords(t, r)
				collectionPass(t, passCollector(a))
				if msg := collectionPresent(t, r, native.ContextSyncKey); expectedOf(msg) != "0" {
					t.Fatalf("the next pass's sync expected %q, want it put at 0", expectedOf(msg))
				}
				headMarked(t, r, cid)
			},
		}
	})
}

// contextSubjectOf is the head subject of the context cid of rigSession in ENVOY_NOTIFICATIONS.
func contextSubjectOf(t *testing.T, cid string) string {
	t.Helper()
	subject, err := native.ContextSubject(rigSession, cid)
	if err != nil {
		t.Fatal(err)
	}
	return subject
}

// dropRecordsOf deletes from ENVOY_NOTIFICATIONS every record of each of subjects, as their age
// does.
func dropRecordsOf(t *testing.T, r *rig, subjects ...string) {
	t.Helper()
	stream, err := r.js.Stream(testnats.Context(t), bus.Stream)
	if err != nil {
		t.Fatal(err)
	}
	client := &bus.Client{Conn: r.operator}
	for _, subject := range subjects {
		for from := uint64(1); ; {
			msg, err := client.NextBySubject(testnats.Context(t), bus.Stream, subject, from)
			if errors.Is(err, bus.ErrNoMessage) {
				break
			}
			if err != nil {
				t.Fatal(err)
			}
			if err := stream.DeleteMsg(testnats.Context(t), msg.Sequence); err != nil {
				t.Fatal(err)
			}
			from = msg.Sequence + 1
		}
	}
}

// A collection record, a settling write of the head key conditional on its revision, refused with
// 10164, 10071 above 0 or 10071 at 0 takes the context's hold and is sent again on the unchanged
// head, and with the head changed by another write before the refusal the step runs again on the
// new head: either way the record lands within the held attempt, the unneeded key goes after it, and
// the attempt counts landed. So does the collection record of an abandoned creation, whose head
// then goes.
func TestEveryConditionalWriteTakesEachRefusalShapeOnACollectionRecord(t *testing.T) {
	runRefusalRows(t, "head-collection", "head-collection-creation")
}

// The collector's delete of a head key, refused with 10164, 10071 above 0 or 10071 at 0, starts
// again from new reads: over the head unchanged it sends the marker again at the collection record's
// revision, and over a head another write changed it deletes nothing, and the next pass deletes the
// head at the revision it reads.
func TestEveryConditionalWriteTakesEachRefusalShapeOnTheCollectorsHeadDelete(t *testing.T) {
	runRefusalRows(t, "head-delete")
}

// The collector's delete of an unneeded key, refused with 10164, 10071 above 0 or 10071 at 0, leaves
// the key to the next pass, unchanged or as another writer stored it, and that pass deletes it at
// the revision it reads.
func TestEveryConditionalWriteTakesEachRefusalShapeOnTheCollectorsKeyDelete(t *testing.T) {
	runRefusalRows(t, "collect-delete")
}

// The collector's store again of a needed key, an authority part on its own revision or a follower
// index key fenced on the head's, refused with 10164, 10071 above 0 or 10071 at 0, ends the attempt
// on the context, storing nothing more of it, and the next pass stores the key again on the
// revision it reads, unchanged or as another write left it.
func TestEveryConditionalWriteTakesEachRefusalShapeOnTheCollectorsStoreAgain(t *testing.T) {
	runRefusalRows(t, "collect-store-again", "collect-store-again-index")
}

// A held attempt's renewal of its hold, refused with 10164, 10071 above 0 or 10071 at 0, ends the
// attempt at once, counted hold_lost; its delete then removes the hold where it still stands and
// leaves another pass's hold that replaced it.
func TestEveryConditionalWriteTakesEachRefusalShapeOnAHoldRenewal(t *testing.T) {
	runRefusalRows(t, "hold-renewal")
}

// A landed held attempt's delete of its hold, refused with 10164, 10071 above 0 or 10071 at 0, is not
// sent again: the pass's own hold stands until its TTL, and another pass's hold that replaced it
// stands.
func TestEveryConditionalWriteTakesEachRefusalShapeOnAHoldDelete(t *testing.T) {
	runRefusalRows(t, "hold-delete")
}

// A fallback sync conditional on the h.sync revision it read, refused with 10164, 10071 above 0 or
// 10071 at 0, puts no second sync: it reads h.sync again and waits for the revision found, another
// pass's sync, which proves the due head in the pass, or the one it read, whose record left, so the
// wait runs out and the next pass's sync proves the head.
func TestEveryConditionalWriteTakesEachRefusalShapeOnAFallbackSyncAboveZero(t *testing.T) {
	runRefusalRows(t, "fallback-sync-above")
}

// A collection pass's first put of a context's hold, refused with 10164 or 10071 above 0 over
// another pass's hold, the replica's own earlier hold, an unreadable record or nothing, or with
// 10071 at 0, sets the context aside and puts nothing until it reads the hold again after the read
// interval: a hold found then leaves the context to a later pass, an unreadable key stores nothing,
// and a key holding nothing takes the hold and collects the context.
func TestEveryConditionalWriteTakesEachRefusalShapeOnAHoldsFirstPut(t *testing.T) {
	runRefusalRows(t, "hold-first")
}

// The generation key's create, refused with 10164 or 10071 above 0 over another writer's key, the
// replica's own earlier create, an unreadable record or nothing, or with 10071 at 0, stores nothing
// in its pass, which goes on and collects a due context: a key found is taken as stored and never
// written again, and otherwise the next pass creates it at 0.
func TestEveryConditionalWriteTakesEachRefusalShapeOnTheGenerationKey(t *testing.T) {
	runRefusalRows(t, "generation")
}

// The fallback sync's put at 0, refused with 10164 or 10071 above 0 over another pass's sync, the
// replica's own earlier sync, an unreadable record or nothing, or with 10071 at 0, puts no sync of
// its own in its pass, which goes on and collects a context its reads prove: a sync found is waited
// for, which proves the due head in the pass, and otherwise the next pass puts the sync at 0 and
// collects the head (case 40).
func TestEveryConditionalWriteTakesEachRefusalShapeOnTheFallbackSync(t *testing.T) {
	runRefusalRows(t, "fallback-sync")
}
