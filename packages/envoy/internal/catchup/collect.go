package catchup

import (
	"bytes"
	"cmp"
	"context"
	"errors"
	"fmt"
	"maps"
	"slices"
	"strconv"
	"strings"
	"sync"
	"time"

	"github.com/sjawhar/envoy/internal/bus"
	"github.com/sjawhar/envoy/internal/contextstate"
	"github.com/sjawhar/envoy/listenerwire"
	"github.com/sjawhar/envoy/listenerwire/native"
)

// Collection keeps envoy_context_records bounded whether or not any partition owner runs: each
// replica runs a pass at least once an hour. A pass stores again each needed key other than a head
// key once it is older than 48 hours, so a change, which stores again each key older than 24 hours
// before it commits, never relies on a key the collector can take at 72 hours. It collects a
// context's keys that nothing needs once they are older than 72 hours, in five steps over every
// context its scan meets: the scan reads the keys and their revisions; the second step proves by
// reads that each met head has landed; one fallback sync proves the rest; the fourth step reads each
// proved context again and, when it chooses a key or finds a due head holding no collection record,
// writes one conditional on the head's revision, which refuses every commit prepared before it, then
// deletes each chosen key conditional on the revision it read again; the fifth waits for the highest
// collection record written or kept and deletes each due head. A creation head no older than 72
// hours keeps every key of its context until it is due. A pass waits at most twice, at the third and
// the fifth step, and a context that fails is left to the next pass rather than ending the pass. A
// delete is a marker with Nats-TTL, so the marker itself leaves within the deletion age.
//
// A retired head is due once its retirement took effect more than 72 hours ago, by the server time
// of ENVOY_NOTIFICATIONS, and one decision dates it (decideRetirement, retirement_decision.go) from
// the first of these that applies. The retirement's own record on the head subject dates it, never a
// record that repeats it. A record of a later change shows that a restore of the bucket rolled the
// head back, or that the head moved. Where that record is gone, the commit has landed if the
// source's progress covers a head written in the bucket's current stream, or if the record of the
// restore that replaced the commit's stream shows it, by a completed sync or by landed_through. Then
// the bucket's source dates it: records leave by age, oldest first, so a first record later than the
// commit shows that the commit's own left by age, while an earlier one held beside a later one shows
// that a store fault removed it, which RetirementRecordFaultsSeries counts and the later one dates.
// While the head is younger than the stream's age, an empty head subject proves nothing: the decision
// counts the fault where the source had stored the record, and the head waits (recordsEnded).
// A commit that nothing shows landed is dated from that restore's started_at, from the newest
// visible chain_cut where the restore is not visible, and is due at once where a trim dropped it,
// since a trim drops only restores that began more than 74 hours before it. After a restore of
// ENVOY_NOTIFICATIONS every head waits until the restore's first sourced record has left by age. The
// decision reads both streams' identities and the head's revision before and after its other reads,
// writes no time, and leaves the head waiting where a fact is missing: late, never early.
//
// Each step's writes on one context go on the replica's pinned connection, which the step takes for
// that context as one attempt, after it reads the bucket's identity again on it: a restore between
// the scan and the step, or a connection that ends during it, leaves the context to the next pass,
// so no write prepared before a restore lands at a revision the restore reused.
//
// The head key is the only key that names the context of the keys beside it, so it is deleted last,
// conditional on the collection record's revision alone, after a read at the leader finds no key of
// the context holding a value; a store of a key under the head expects the head's subject (fence.go).
// A retired context's slot entry leaves before its head. A key whose head holds no value goes only
// once R1's guard reads confirm that the head its headers name is absent, conditional on the key's
// own revision, and the collector writes nothing on that head. A slot record's latch goes only after
// two reads of the same transfer state an hour apart on one replica, so no pass waits that hour.

const (
	collectionEvery       = time.Hour
	collectionRefreshAge  = 48 * time.Hour
	collectionDeleteAge   = 72 * time.Hour
	collectionMarkerTTL   = "72h"
	collectionAttemptWait = 120 * time.Second
	// messageTTLHeader is a message's own time to live in a stream that allows one (nats-server
	// v2.15.1 stream.go, JSMessageTTL).
	messageTTLHeader = "Nats-TTL"
)

// CollectionPassesUnfinishedSeries counts the collection passes still running at their hour mark,
// each once, however many hours it then runs.
const CollectionPassesUnfinishedSeries = "envoy_catchup_collection_passes_unfinished_total"

// errGenerationChanged is a step on one context that read a bucket identity other than the one its
// pass's scan read: a restore came between, and the pass leaves the context to the next pass.
var errGenerationChanged = errors.New("the bucket's identity differs from the one the pass's scan read")

// collector is one replica's collection, with the ages it judges keys by: refreshAge and deleteAge,
// every between the starts of two passes, passHour the hour a pass runs within, skipWindow the
// fallback sync's skip window, to which S is added (fallbackSync), and the markers' Nats-TTL.
type collector struct {
	s                *Service
	refreshAge       time.Duration
	deleteAge        time.Duration
	every            time.Duration
	passHour         time.Duration
	skipWindow       time.Duration
	markerTTL        string
	collectorDeletes func(context.Context, string)
	slotWriting      func(context.Context, string)
	monotonic        func() time.Time
}

// CollectionAges are the ages a test's collection judges keys by, each zero for R7's: SkipWindow
// takes the place of the fallback sync's skip window of an hour, to which S is added, PassHour of
// the hour a pass runs within, and Every of the time between the starts of two passes.
type CollectionAges struct {
	Refresh, Delete, Every, SkipWindow, PassHour time.Duration
	MarkerTTL                                    string
}

func (a CollectionAges) over(c collector) collector {
	if a.Refresh > 0 {
		c.refreshAge = a.Refresh
	}
	if a.Delete > 0 {
		c.deleteAge = a.Delete
	}
	if a.Every > 0 {
		c.every = a.Every
	}
	if a.MarkerTTL != "" {
		c.markerTTL = a.MarkerTTL
	}
	if a.SkipWindow > 0 {
		c.skipWindow = a.SkipWindow
	}
	if a.PassHour > 0 {
		c.passHour = a.PassHour
	}
	return c
}

// collector is the replica's collection at the ages of R7, a pass every passEvery.
func (s *Service) collector() collector {
	return s.hooks.collectionAges.over(collector{
		s: s, refreshAge: collectionRefreshAge, deleteAge: collectionDeleteAge, every: s.passEvery,
		passHour: collectionEvery, skipWindow: fallbackSkipWindow, markerTTL: collectionMarkerTTL,
	})
}

// runCollection runs collection passes until ctx ends, when it returns nil (run). A pass that fails
// is logged; the next starts again from the bucket's first key.
func (s *Service) runCollection(ctx context.Context) error {
	return s.collector().run(ctx)
}

// run starts a pass at once, and each next one every after the start of the pass before, by the
// service's clock, or at once when that pass ran past its hour mark (markedPass). A pass falling
// due while the replica serves nothing or its hub check refuses (mayWork) does not start, and the
// next is due every after it.
func (c collector) run(ctx context.Context) error {
	for {
		start := c.s.now()
		var late bool
		var err error
		if c.s.mayWork(ctx) {
			late, err = c.markedPass(ctx)
		} else {
			c.s.logger.Info(passSkippedLine)
		}
		if err != nil && ctx.Err() == nil {
			c.s.logger.Warn("catch-up's collection pass ended early; the next pass starts again from the bucket's first key", "error", err)
		}
		if ctx.Err() != nil {
			return nil
		}
		if wait := c.every - c.s.now().Sub(start); !late && wait > 0 {
			next, stop := c.s.hooks.timer(ctx, wait)
			select {
			case <-ctx.Done():
				stop()
				return nil
			case <-next:
			}
			stop()
		}
	}
}

// markedPass runs one pass with its hour mark, a timer of passHour, and reports whether the mark
// fired while the pass still ran: then the pass is counted once in CollectionPassesUnfinishedSeries
// and goes on to its end. A pass that ends first stops the mark.
func (c collector) markedPass(ctx context.Context) (bool, error) {
	mark, stop := c.s.hooks.timer(ctx, c.passHour)
	defer stop()
	done := make(chan error, 1)
	go func() { done <- c.pass(ctx) }()
	select {
	case err := <-done:
		return false, err
	case <-mark:
		c.s.unfinishedPasses.Inc()
		return true, <-done
	}
}

// pass runs one collection pass over the whole bucket. Only a failed scan ends it; each context a
// step leaves is logged, and the next pass meets it again. After the steps it deletes the orphan
// index keys the scan met (collectOrphans), logging each it leaves with why, and keeps for the next
// pass the bucket identity it read and each context it met and did not finish. A key that names no
// head fails the pass once its steps have run, but an orphan index key whose value names no head of
// its key is counted, logged and kept, and fails no pass.
func (c collector) pass(ctx context.Context) error {
	c.s.hooks.passEnters(ctx)
	defer c.s.hooks.passExits(ctx)
	p, err := c.scan(ctx)
	if err != nil {
		return err
	}
	_ = p.steps(ctx)
	if err := p.collectOrphans(ctx); err != nil {
		c.s.logger.Warn("catch-up's collection pass leaves orphan index keys to the next pass", "error", err)
	}
	for _, sid := range slices.Sorted(maps.Keys(p.sessions)) {
		conn, err := p.attempt()
		if err != nil {
			continue
		}
		bucket, err := conn.StreamStatus(ctx, contextRecordsStream, "")
		if err == nil && bucket.ID == p.identity {
			if err := p.deleteSessionKeys(ctx, conn, sid); err != nil {
				c.s.logger.Warn("catch-up's collection pass kept a session's keys", "session", sid, "error", err)
			}
		}
	}
	c.s.collections.keep(p.identity, p.unfinished())
	if err := p.forgetFaults(ctx); err != nil {
		c.s.logger.Warn("catch-up's collection pass keeps the store faults it counted", "error", err)
	}
	if p.unnamedIndex > 0 {
		c.s.logger.Warn("catch-up's collection pass kept index keys whose value names no head of their key", "keys", p.unnamedIndex)
	}
	if p.unnamed > 0 {
		return fmt.Errorf("%d context-record keys have no identifiable head", p.unnamed)
	}
	return nil
}

// passMemory is the bucket identity the replica's last collection pass read, and each context, by
// its ckey, that a pass under that identity met and did not finish. The first pass of a replica,
// and each pass that reads another identity, meets every head the bucket's index lists; a later pass
// under the same identity meets each context kept here again, until a pass finishes it, so a context
// whose keys are all younger than refreshAge is still met after a restore that a stalled source or a
// failed read left it in.
type passMemory struct {
	mu       sync.Mutex
	identity string
	left     map[string]head
	latches  map[string]latchSighting
	// faults is each retirement whose store fault this replica counted, by its context, so a pass that
	// meets it again while its head stays counts it no more, whichever way the decision sees it then:
	// the earlier record that shows it leaves by age, and the empty head subject shows it still. A pass
	// forgets one whose head is gone or holds another commit (forgetFaults).
	faults map[contextKey]commitPosition
}

type contextKey struct{ sid, cid string }

// firstFault records that the retirement committed at commit lost its record, and reports whether this
// replica had not counted it.
func (m *passMemory) firstFault(sid, cid string, commit commitPosition) bool {
	m.mu.Lock()
	defer m.mu.Unlock()
	key := contextKey{sid: sid, cid: cid}
	if m.faults[key] == commit {
		return false
	}
	if m.faults == nil {
		m.faults = map[contextKey]commitPosition{}
	}
	m.faults[key] = commit
	return true
}

func (m *passMemory) counted() map[contextKey]commitPosition {
	m.mu.Lock()
	defer m.mu.Unlock()
	return maps.Clone(m.faults)
}

func (m *passMemory) forget(key contextKey) {
	m.mu.Lock()
	defer m.mu.Unlock()
	delete(m.faults, key)
}

// forgetFaults drops each counted fault whose head is gone or holds another commit, so the replica
// keeps no more of them than there are retired heads that lost their record. A collection record
// repeats the commit and keeps it.
func (p *collectionPass) forgetFaults(ctx context.Context) error {
	s := p.c.s
	for key, commit := range s.collections.counted() {
		h, err := s.readHead(ctx, p.scanConn, key.sid, key.cid)
		if err != nil {
			return fmt.Errorf("read the head of a retirement whose fault it counted: %w", err)
		}
		if h.value == nil || commitOf(h.value.Change.Identity, h.revision) != commit {
			s.collections.forget(key)
		}
	}
	return nil
}

type latchSighting struct {
	revision           uint64
	identity, transfer string
	at                 time.Time
}

// recall is the contexts a pass that read identity meets beside those its scan meets, and every
// false where the last pass read another identity, or there was none.
func (m *passMemory) recall(identity string) (map[string]head, bool) {
	m.mu.Lock()
	defer m.mu.Unlock()
	if identity == "" || m.identity != identity {
		return nil, true
	}
	return m.left, false
}

func (m *passMemory) keep(identity string, left map[string]head) {
	m.mu.Lock()
	defer m.mu.Unlock()
	m.identity, m.left = identity, left
}

// collectionState is how far a pass has taken one context it met.
type collectionState uint8

const (
	// collectionMet is a context the scan met whose head no step has proved yet.
	collectionMet collectionState = iota
	// collectionProved is a context whose head the second or the third step proved.
	collectionProved
	// collectionRecorded is a context whose due head holds the pass's collection record, which the
	// fifth step deletes.
	collectionRecorded
	// collectionDone is a context the pass has finished with.
	collectionDone
	// collectionLeft is a context a step left to the next pass.
	collectionLeft
)

// collectedKey is one key the scan read: its key and subject, the revision and time it holds, and
// what the key is, an index key's kind being its first token. data is the value of an orphan index
// key, which names the head the key belonged to.
type collectedKey struct {
	key      string
	subject  string
	revision uint64
	at       time.Time
	kind     string
	digest   string
	part     uint64
	data     []byte
}

// collection is one context a pass met: its ckey, the time the scan read its keys at, the keys it
// found older than refreshAge, young the count of those it found holding a value no older than that,
// each of which keeps the head key, the digests whose follower index keys the pass knows (the
// context's texts', its follows', its commits' of the last deleteAge and those the scan met), the
// topic of each text the scan found holding the topic its digest names, by digest, the head the
// steps decide from, the bucket source's API prefix the second step's reads of ENVOY_NOTIFICATIONS
// found, under which the fourth step reads the head subject's records, and the head that holds the
// pass's collection record.
type collection struct {
	sid, cid string
	ckey     string
	scanned  time.Time
	keys     []collectedKey
	young    int
	digests  map[string]bool
	topics   map[string]string
	h        head
	prefix   string
	recorded *head
	state    collectionState
}

// collectionPass is one collection pass: the client its scan and its waits read on, the connection
// each step takes for one context, the identities of the bucket and of ENVOY_NOTIFICATIONS the scan
// read, the contexts it met in the order it met them, by ckey those it did not take through the steps
// but the next pass meets again, the digests of the follower index keys the scan met under each ckey,
// the index keys it met whose ckey names no head, the keys it met that name no head, the orphan index
// keys whose value names no head of their key, and whether one of its waits timed out, after which it
// waits no more.
type collectionPass struct {
	c             collector
	scanConn      *bus.Client
	attempt       func() (*bus.Client, error)
	identity      string
	notifications string
	contexts      []*collection
	meetAgain     map[string]head
	indexed       map[string][]string
	orphans       []collectedKey
	sessions      map[string]bool
	unnamed       int
	unnamedIndex  int
	timedOut      bool
}

// unfinished is each context the pass met and did not finish, by its ckey: those a step left or did
// not prove, and those of meetAgain, whose keys the scan could not read or whose orphan index key
// found its head holding a value.
func (p *collectionPass) unfinished() map[string]head {
	left := map[string]head{}
	maps.Copy(left, p.meetAgain)
	for _, a := range p.contexts {
		if a.state != collectionDone {
			left[a.ckey] = head{sid: a.sid, cid: a.cid}
		}
	}
	return left
}

// steps runs the second to the fifth step, and answers why each left context was left.
func (p *collectionPass) steps(ctx context.Context) error {
	return errors.Join(p.prove(ctx), p.fallback(ctx), p.collect(ctx), p.deleteHeads(ctx))
}

// leave leaves a to the next pass, logs why, and answers it.
func (p *collectionPass) leave(a *collection, step string, err error) error {
	a.state = collectionLeft
	p.c.s.logger.Warn("catch-up's collection pass leaves a context to the next pass", "session", a.sid, "context", a.cid, "step", step, "error", err)
	return fmt.Errorf("%s of %s.%s: %w", step, a.sid, a.cid, err)
}

// scan is step 1 of a pass over the whole bucket, on the replica's reconnecting client: it reads the
// bucket's stream at its leader from its first sequence through the messages stored more than
// refreshAge ago, then on to its last sequence with the head-key filter alone, and meets each context
// a key of the first read belongs to and each head of the second that holds a creation record or a
// retirement carrying collect, so the next pass meets a context whose keys a pass deleted before its
// head. An index key belongs to the context its ckey names, the last token of a follower index key
// and the second of a pattern index key; one whose ckey names no head is an orphan, which the pass
// deletes after its steps once it is older than deleteAge (collectOrphans). A pass that reads a
// bucket identity its replica's last pass did not read meets every head the bucket's index lists,
// and a later pass under that identity meets again each context an earlier one did not finish
// (passMemory). A session whose read-fence key or slot record the first read finds, while neither
// read finds a value on any of its head keys, has its own keys deleted after the steps
// (deleteSessionKeys), so a session that an earlier pass left, and one whose contexts never
// committed, is met again once either key is older than refreshAge. A miss ends
// either scan, also a key that the leader holds and cannot read, which leaves the keys after it to a
// later pass; each delete has its own guarded or revision-checked basis. It reads each met context's
// keys (read), and creates the generation key of the bucket's current generation (generationKey).
func (c collector) scan(ctx context.Context) (*collectionPass, error) {
	s := c.s
	p := &collectionPass{c: c, scanConn: s.store, attempt: s.pinned, meetAgain: map[string]head{}, indexed: map[string][]string{}, sessions: map[string]bool{}}
	if err := p.generationKey(ctx); err != nil && ctx.Err() == nil {
		s.logger.Warn("catch-up's collection pass did not create the generation key; the next pass reads it again", "error", err)
	}
	cutoff := s.now().Add(-c.refreshAge)
	status, err := p.scanConn.StreamStatus(ctx, contextRecordsStream, "")
	if err != nil {
		return nil, fmt.Errorf("read the sequences of %s: %w", contextRecordsStream, err)
	}
	p.identity = status.ID
	if err := p.readNotifications(ctx); err != nil {
		return nil, err
	}
	s.collections.mu.Lock()
	for sid := range s.collections.latches {
		p.sessions[sid] = true
	}
	s.collections.mu.Unlock()
	named, err := c.headKeys(ctx, p.scanConn)
	if err != nil {
		return nil, err
	}
	prefix := keyPrefix()
	met := map[string]bool{}
	var order []head
	meet := func(h head, ckey string) {
		if !met[ckey] {
			met[ckey] = true
			order = append(order, h)
		}
	}
	keyed, headed := map[string]bool{}, map[string]bool{}
	from := status.FirstSequence
	for from <= status.LastSequence {
		msg, err := s.nextStored(ctx, p.scanConn, contextRecordsStream, prefix+">", from, ReadMissKey)
		if errors.Is(err, bus.ErrNoMessage) {
			from = status.LastSequence + 1
			break
		}
		if errors.Is(err, bus.ErrUnreadableSubject) {
			break
		}
		if err != nil {
			return nil, fmt.Errorf("read %s from %d: %w", contextRecordsStream, from, err)
		}
		if msg.Sequence > status.LastSequence || !msg.Time.Before(cutoff) {
			break
		}
		from = msg.Sequence + 1
		if markerMessage(msg) {
			continue
		}
		key := strings.TrimPrefix(msg.Subject, prefix)
		if token, suffix, ok := strings.Cut(key, "."); ok && native.IsLowerHex(token, 64) && (suffix == "hold" || suffix == "budget") {
			continue
		}
		if _, generation := listenerwire.ParseCatchupGenerationKey(key); generation || key == native.ContextSyncKey || key == listenerwire.CatchupServedKey {
			continue
		}
		// A rate slot key (R3) is no context's key and lives for the bucket's life.
		if _, slot := parseRateSlotKey(key); slot {
			continue
		}
		if token, sid, _ := strings.Cut(key, "."); token == native.ContextReadFenceKeyToken || token == native.ContextSlotKeyToken {
			keyed[sid] = true
			continue
		}
		h, ckey, ok := headKeyOf(msg.Subject)
		if ok {
			headed[h.sid] = true
		} else {
			indexed, digest, pattern, index := listenerwire.ParseCatchupIndexKey(key)
			if ckey, _, _ = strings.Cut(key, "."); index {
				ckey = indexed
			}
			if h, ok = named[ckey]; !ok {
				if !index || s.now().Sub(msg.Time) > c.deleteAge {
					p.orphans = append(p.orphans, collectedKey{key: key, subject: msg.Subject, revision: msg.Sequence, at: msg.Time, kind: indexKind(pattern), digest: digest, data: msg.Data})
					if !index {
						p.orphans[len(p.orphans)-1].kind = ""
					}
				}
				continue
			}
			if index && !pattern {
				p.indexed[ckey] = append(p.indexed[ckey], digest)
			}
		}
		meet(h, ckey)
	}
	heads := prefix + native.ContextHeadKeyToken + ".*.*"
	for from <= status.LastSequence {
		msg, err := s.nextStored(ctx, p.scanConn, contextRecordsStream, heads, from, ReadMissKey)
		if errors.Is(err, bus.ErrNoMessage) || errors.Is(err, bus.ErrUnreadableSubject) {
			break
		}
		if err != nil {
			return nil, fmt.Errorf("read the heads of %s from %d: %w", contextRecordsStream, from, err)
		}
		if msg.Sequence > status.LastSequence {
			break
		}
		from = msg.Sequence + 1
		h, ckey, ok := headKeyOf(msg.Subject)
		if !ok || markerMessage(msg) {
			continue
		}
		headed[h.sid] = true
		if value, creation, err := decodeHeadValue(msg.Data); err == nil && collected(value, creation) {
			meet(h, ckey)
		}
	}
	for sid := range keyed {
		if !headed[sid] {
			p.sessions[sid] = true
		}
	}
	if left, every := s.collections.recall(p.identity); every {
		for _, ckey := range slices.Sorted(maps.Keys(named)) {
			meet(named[ckey], ckey)
		}
	} else {
		for _, ckey := range slices.Sorted(maps.Keys(left)) {
			meet(left[ckey], ckey)
		}
	}
	for _, h := range order {
		a, err := p.read(ctx, h.sid, h.cid, status.LastSequence)
		if err != nil {
			if ctx.Err() != nil {
				return nil, ctx.Err()
			}
			s.logger.Warn("catch-up's collection pass could not read a context's keys; the next pass meets it again", "session", h.sid, "context", h.cid, "error", err)
			if ckey, err := native.ContextCkey(h.sid, h.cid); err == nil {
				p.meetAgain[ckey] = h
			}
			continue
		}
		p.contexts = append(p.contexts, a)
	}
	return p, nil
}

// collected reports whether a head value is one a scan meets past its cutoff: a creation record or
// a retirement that carries a collection's collect.
func collected(value *listenerwire.CatchupContextHead, creation *listenerwire.CatchupContextCreation) bool {
	if creation != nil {
		return creation.Collect != nil
	}
	return value != nil && value.Status == listenerwire.CatchupStatusRetired && value.Collect != nil
}

// scanContext is step 1 of a pass of the context cid of session sid alone, which creates no
// generation key: the bucket's identity and the context's keys, read on scanConn. Each later step
// takes its connection from attempt.
func (c collector) scanContext(ctx context.Context, scanConn *bus.Client, attempt func() (*bus.Client, error), sid, cid string) (*collectionPass, error) {
	p := &collectionPass{c: c, scanConn: scanConn, attempt: attempt}
	status, err := scanConn.StreamStatus(ctx, contextRecordsStream, "")
	if err != nil {
		return nil, fmt.Errorf("read the identity of %s: %w", contextRecordsStream, err)
	}
	p.identity = status.ID
	if err := p.readNotifications(ctx); err != nil {
		return nil, err
	}
	a, err := p.read(ctx, sid, cid, status.LastSequence)
	if err != nil {
		return nil, err
	}
	p.contexts = []*collection{a}
	return p, nil
}

func (p *collectionPass) readNotifications(ctx context.Context) error {
	notifications, err := p.scanConn.StreamStatus(ctx, bus.Stream, "")
	if err != nil {
		return fmt.Errorf("read the identity of %s: %w", bus.Stream, err)
	}
	p.notifications = notifications.ID
	return nil
}

// Reading subject names instead of revisions keeps a head identifiable when a concurrent update
// replaces its sole stored message between pages.
func (c collector) headKeys(ctx context.Context, conn *bus.Client) (map[string]head, error) {
	filter := keyPrefix() + native.ContextHeadKeyToken + ".*.*"
	status, err := c.s.hooks.headsLists(ctx, "", func() (bus.StreamStatus, error) {
		return conn.StreamStatus(ctx, contextRecordsStream, filter)
	})
	if err != nil {
		return nil, fmt.Errorf("enumerate context head keys: %w", err)
	}
	named := make(map[string]head, len(status.Subjects))
	for subject := range status.Subjects {
		if h, ckey, ok := headKeyOf(subject); ok {
			named[ckey] = h
		}
	}
	return named, nil
}

// read reads at the leader on the scan's client the keys of the context cid of session sid, through
// last, the bucket's last sequence that the scan's read of the bucket's state gave: each key under
// its <ckey> (readListed), each of its pattern index keys, by one listing of w.<ckey>.>
// (readPatterns), and the follower index key of each digest that one of its texts or a follower index
// key the scan met under its ckey names, each by its own subject (readKey), never by a listing of
// f.*.<ckey>. It keeps the keys older than refreshAge, with their revisions and stored times, and
// counts the rest, among them an index key the leader's index lists whose two reads answer "no
// message", since it may hold a value. A miss holds back work until the next pass; each delete rests
// on its key's revision, not the scan.
func (p *collectionPass) read(ctx context.Context, sid, cid string, last uint64) (*collection, error) {
	ckey, err := native.ContextCkey(sid, cid)
	if err != nil {
		return nil, err
	}
	now := p.c.s.now()
	a := &collection{sid: sid, cid: cid, ckey: ckey, scanned: now, digests: map[string]bool{}, topics: map[string]string{}}
	if err := p.readListed(ctx, a, last, now); err != nil {
		return nil, err
	}
	if err := p.readPatterns(ctx, a, last, now); err != nil {
		return nil, err
	}
	for _, digest := range p.indexed[ckey] {
		a.digests[digest] = true
	}
	for _, digest := range slices.Sorted(maps.Keys(a.digests)) {
		key, err := listenerwire.CatchupFollowerIndexKey(digest, ckey)
		if err != nil {
			return nil, err
		}
		msg, read, err := p.c.s.readKey(ctx, p.scanConn, contextRecordsStream, keyPrefix()+key, ReadMissKey)
		switch {
		case errors.Is(err, errReadMissPersisting):
			a.young++
		case err != nil:
			return nil, fmt.Errorf("read the key %s: %w", key, err)
		case read != keyFound:
		case now.Sub(msg.Time) <= p.c.refreshAge:
			a.young++
		default:
			a.keys = append(a.keys, collectedKey{key: key, subject: msg.Subject, revision: msg.Sequence, at: msg.Time, kind: listenerwire.CatchupFollowerIndexKeyToken, digest: digest})
		}
	}
	return a, nil
}

// readListed reads at the leader on the scan's client each key of a under its <ckey>.>, through the
// bucket's last sequence last, as read keeps and counts them, and adds the digest of each text it
// finds to a's known digests, and the topic of each text that holds the topic its digest names to
// a's topics.
func (p *collectionPass) readListed(ctx context.Context, a *collection, last uint64, now time.Time) error {
	prefix := keyPrefix()
	filter := prefix + a.ckey + ".>"
	for from := uint64(1); from <= last; {
		msg, err := p.c.s.nextStored(ctx, p.scanConn, contextRecordsStream, filter, from, ReadMissKey)
		if errors.Is(err, bus.ErrNoMessage) {
			return nil
		}
		if err != nil {
			return fmt.Errorf("read the keys of %s.%s from %d: %w", a.sid, a.cid, from, err)
		}
		if msg.Sequence > last {
			return nil
		}
		from = msg.Sequence + 1
		if markerMessage(msg) || contextMaintenanceSubject(msg.Subject, a.ckey) {
			continue
		}
		k, ok := contextKeyOf(a.sid, a.cid, strings.TrimPrefix(msg.Subject, prefix), msg)
		if ok && k.kind == native.ContextTopicKeyToken {
			a.digests[k.digest] = true
			if topic, held := textTopic(msg.Data, k.digest); held {
				a.topics[k.digest] = topic
			}
		}
		if now.Sub(msg.Time) <= p.c.refreshAge {
			a.young++
			continue
		}
		if ok {
			a.keys = append(a.keys, k)
		}
	}
	return nil
}

// readPatterns reads at the leader on the scan's client a's pattern index keys: one listing of
// w.<ckey>.> (StreamStatus), whose subjects the leader's index names, so a context with none costs
// that listing alone, then each listed key by its own subject (readKey), kept or counted as read
// keeps and counts a's other keys. A listed key whose two reads answer "no message", and one stored
// after last, count as young, since each may hold a value; a marker, and a key the index no longer
// lists, hold none.
func (p *collectionPass) readPatterns(ctx context.Context, a *collection, last uint64, now time.Time) error {
	filter := keyPrefix() + listenerwire.CatchupPatternIndexKeyToken + "." + a.ckey + ".>"
	status, err := p.scanConn.StreamStatus(ctx, contextRecordsStream, filter)
	if err != nil {
		return fmt.Errorf("read the keys of %s.%s under %s: %w", a.sid, a.cid, filter, err)
	}
	for _, subject := range slices.Sorted(maps.Keys(status.Subjects)) {
		msg, read, err := p.c.s.readKey(ctx, p.scanConn, contextRecordsStream, subject, ReadMissKey)
		switch {
		case errors.Is(err, errReadMissPersisting):
			a.young++
		case err != nil:
			return fmt.Errorf("read the key %s: %w", subject, err)
		case read != keyFound:
		case msg.Sequence > last || now.Sub(msg.Time) <= p.c.refreshAge:
			a.young++
		default:
			if k, ok := contextKeyOf(a.sid, a.cid, strings.TrimPrefix(subject, keyPrefix()), msg); ok {
				a.keys = append(a.keys, k)
			}
		}
	}
	return nil
}

// generationKey creates, on the pinned connection, the key of the bucket's current generation when
// it holds no value: an empty body through the guard (createIfAbsent), at 0 or at a delete marker's
// revision. The key matches neither filter of the bucket's source. A key that holds a value is left
// as it is. A key whose record the leader cannot read, or whose create ends unknown, is an error the
// pass logs before it goes on, and the next pass reads the key again. Nothing writes it again or
// deletes it.
func (p *collectionPass) generationKey(ctx context.Context) error {
	s := p.c.s
	conn, err := s.pinned()
	if err != nil {
		return err
	}
	status, err := conn.StreamStatus(ctx, contextRecordsStream, "")
	if err != nil {
		return fmt.Errorf("read the identity of %s: %w", contextRecordsStream, err)
	}
	key, err := listenerwire.CatchupGenerationKey(status.ID)
	if err != nil {
		return err
	}
	subject := keyPrefix() + key
	_, err = s.createIfAbsent(ctx, conn, contextRecordsStream, subject, kindGeneration, func(ctx context.Context, expected uint64) (uint64, error) {
		s.hooks.bucketWrites(ctx, subject)
		attempt, cancel := context.WithTimeout(ctx, s.hooks.recordAttemptWait())
		defer cancel()
		if err := s.hooks.conditional(attempt, kindGeneration, subject, expected); err != nil {
			return 0, err
		}
		return conn.UpdateKey(attempt, native.ContextRecordsBucket, key, nil, expected)
	})
	if err != nil && !errors.Is(err, bus.ErrSubjectExists) {
		return fmt.Errorf("create the generation key %s: %w", key, err)
	}
	return nil
}

// prove is step 2: for each met context, one attempt reads the head key and proves its landing by
// reads alone (resolutionEvidence: the head subject's newest record of an epoch that counts, or the
// last sourced revision at or above the head's), and writes, on a proved head that its class
// confirms, the confirmation or the witness record (settle), then proves the rewritten head by the
// same reads. It writes neither on a head that carries lost or on a retirement. A head it cannot
// prove stays met for the third step; a failed read, a registered head the resolver leaves
// unresolved, or a bucket identity other than the scan's, leaves the context to the next pass.
func (p *collectionPass) prove(ctx context.Context) error {
	var left []error
	for _, a := range p.contexts {
		if a.state != collectionMet {
			continue
		}
		if err := p.proveOne(ctx, a); err != nil {
			left = append(left, p.leave(a, "proving its landing", err))
		}
	}
	return errors.Join(left...)
}

func (p *collectionPass) proveOne(ctx context.Context, a *collection) error {
	s := p.c.s
	conn, err := p.attempt()
	if err != nil {
		return err
	}
	_, subject, err := headSubjects(a.sid, a.cid)
	if err != nil {
		return err
	}
	for {
		h, err := s.readHead(ctx, conn, a.sid, a.cid)
		if errors.Is(err, errReadMissPersisting) {
			_, err = p.confirmOrphanHead(ctx, conn, a.sid, a.cid)
			if err != nil {
				return err
			}
			return errReadMissPersisting
		}
		if err != nil {
			return err
		}
		if h.value == nil && h.creation == nil {
			bucket, err := conn.StreamStatus(ctx, contextRecordsStream, "")
			if err != nil {
				return err
			}
			if bucket.ID != p.identity {
				return errGenerationChanged
			}
			a.h, a.state = h, collectionProved
			return nil
		}
		var reg *listenerwire.CatchupHeadRegistration
		if h.registered() {
			reg = &h.value.Registration
		}
		read := s.resolutionEvidence(ctx, conn, h, reg, subject, "", func(ev contextstate.Evidence, records contextstate.Records) {
			if h.registered() {
				Classify(ClassInput{Creation: h.creation, Evidence: ev, Records: records})
			}
		})
		if read.failure != nil {
			return read.failure
		}
		if read.ev.Generation != p.identity {
			return errGenerationChanged
		}
		if read.ev.Again.HeadRevision != h.revision || read.ev.Again.Generation != read.ev.Generation || read.ev.Again.Notifications != read.ev.History.Identity {
			return errHeadMoved
		}
		a.h, a.prefix = h, read.prefix
		if !read.ev.Landed {
			return nil
		}
		if !h.registered() {
			a.state = collectionProved
			return nil
		}
		class := Classify(ClassInput{Creation: h.creation, Evidence: read.ev, Records: read.records})
		if class.Kind == ClassUnavailable {
			return fmt.Errorf("resolve the head's registration: %s", class.Resolution.Cause)
		}
		if class.Kind != ClassRegistered || !class.Confirms() {
			a.state = collectionProved
			return nil
		}
		if err := s.settle(ctx, conn, classification{head: h, class: class}); err != nil && !errors.Is(err, errHeadMoved) {
			return err
		}
	}
}

// fallback is step 3: each context the second step left unproved that holds a key the scan found
// older than deleteAge, or whose head is due, joins the pass's one fallback sync (fallbackSync) on an
// attempt of its own, and so does each retired head, proved or not, whose decision needs a record of
// the source that it does not find; once that sync has landed, the second step's reads prove each
// joined head written before it. A young retired head whose subject the stream's index lists nothing
// of (errYoungHeadUnlisted) joins on the same grounds, and the fourth step leaves it. A sync that does
// not land within landing_wait leaves them to the next pass, and the pass waits no more.
func (p *collectionPass) fallback(ctx context.Context) error {
	var unproved, retired []*collection
	for _, a := range p.contexts {
		switch {
		case a.state == collectionMet:
			unproved = append(unproved, a)
		case a.state == collectionProved && a.h.value != nil && a.h.value.Status == listenerwire.CatchupStatusRetired:
			retired = append(retired, a)
		}
	}
	if len(unproved)+len(retired) == 0 {
		return nil
	}
	leaveAll := func(contexts []*collection, err error) error {
		left := make([]error, 0, len(contexts))
		for _, a := range contexts {
			left = append(left, p.leave(a, "the fallback sync", err))
		}
		return errors.Join(left...)
	}
	conn, err := p.attempt()
	if err != nil {
		return leaveAll(unproved, err)
	}
	bucket, err := conn.StreamStatus(ctx, contextRecordsStream, "")
	if err == nil && bucket.ID != p.identity {
		err = errGenerationChanged
	}
	if err != nil {
		return leaveAll(append(unproved, retired...), fmt.Errorf("read the identity of %s: %w", contextRecordsStream, err))
	}
	now := p.c.s.now()
	var left []error
	var joined []*collection
	var restored restoredSync
	for _, a := range append(unproved, retired...) {
		if a.h.value == nil && a.h.creation == nil {
			continue
		}
		join := a.h.creation != nil && p.creationDue(a, now) || a.state == collectionMet && a.h.creation == nil && p.holdsOldKey(a)
		if a.h.value != nil && a.h.value.Status == listenerwire.CatchupStatusRetired {
			dated, err := p.dateRetirement(ctx, conn, a, bucket)
			join = dated.fallback || dated.due && a.state == collectionMet || join && (err == nil || errors.Is(err, errYoungHeadUnlisted))
			if err != nil && !join {
				left = append(left, p.leave(a, "dating its retirement", err))
				continue
			}
			if dated.sync.epoch != 0 {
				restored = dated.sync
			}
		}
		if join {
			a.state = collectionMet
			joined = append(joined, a)
		}
	}
	if len(joined) == 0 {
		return errors.Join(left...)
	}
	landed, err := p.c.s.fallbackSync(ctx, conn, p.c.skipWindow, restored)
	if err == nil && !landed {
		p.timedOut = true
		err = fmt.Errorf("%w: the fallback sync did not land", errLandingWait)
	}
	if err != nil {
		return errors.Join(append(left, leaveAll(joined, err))...)
	}
	for _, a := range joined {
		if err := p.proveOne(ctx, a); err != nil {
			left = append(left, p.leave(a, "proving its landing after the fallback sync", err))
		}
	}
	return errors.Join(left...)
}

// holdsOldKey reports whether the scan found a key of a older than deleteAge.
func (p *collectionPass) holdsOldKey(a *collection) bool {
	for _, k := range a.keys {
		if a.scanned.Sub(k.at) > p.c.deleteAge {
			return true
		}
	}
	return false
}

func (p *collectionPass) creationDue(a *collection, now time.Time) bool {
	return a.h.creation.Collect != nil || now.Sub(a.h.at) > p.c.deleteAge
}

// collect is step 4: for each proved context, one attempt reads again both streams' identities, the
// head key, and the revision and stored time of each key the scan found older than deleteAge, and
// decides from those reads alone. A head newer than the one proved is proved by its own record or by
// the last sourced revision, else the context is left. Each needed key the scan found older than
// refreshAge is stored again (storeKeyAgain) only while the head holds the revision decided from and
// the key holds its own value, and the index keys of each topic the head needs them for are stored where
// they hold no value, another value or one older than refreshAge (storeIndexKeys); each unneeded
// key whose revision is the scan's and whose stored time read again is older than deleteAge is
// chosen, an index key among them. It writes the collection record, conditional on the head's
// revision, as a settling write, and deletes the chosen keys, each conditional on the revision it
// read again, before the fifth step deletes the head. A refused record or store, an identity of
// either stream other than the scan's or a connection that ends leaves the context.
func (p *collectionPass) collect(ctx context.Context) error {
	var wg sync.WaitGroup
	left := make(chan error, len(p.contexts))
	for _, a := range p.contexts {
		if a.state != collectionProved {
			continue
		}
		conn, err := p.attempt()
		if err != nil {
			left <- p.leave(a, "collecting its keys", err)
			continue
		}
		err = p.collectOn(ctx, conn, a)
		var refused *collectionRecordError
		if errors.As(err, &refused) {
			wg.Go(func() {
				if err := p.heldCollection(ctx, a, conn); err != nil {
					left <- p.leave(a, "collecting its held keys", err)
				}
			})
		} else if err != nil {
			left <- p.leave(a, "collecting its keys", err)
		}
	}
	wg.Wait()
	close(left)
	var errs []error
	for err := range left {
		errs = append(errs, err)
	}
	return errors.Join(errs...)
}

func (p *collectionPass) collectOn(ctx context.Context, conn *bus.Client, a *collection) error {
	s := p.c.s
	recordCtx, cancelRecord := context.WithTimeout(ctx, cmp.Or(s.hooks.attemptLimit, collectionAttemptWait))
	defer cancelRecord()
	bucket, err := conn.StreamStatus(ctx, contextRecordsStream, "")
	if err != nil {
		return fmt.Errorf("read the identity of %s: %w", contextRecordsStream, err)
	}
	if bucket.ID != p.identity {
		return errGenerationChanged
	}
	notifications, err := conn.StreamStatus(ctx, bus.Stream, "")
	if err != nil {
		return fmt.Errorf("read the identity of %s: %w", bus.Stream, err)
	}
	if notifications.ID != p.notifications {
		return errNotificationsChanged
	}
	for {
		h, err := s.readHead(ctx, conn, a.sid, a.cid)
		if err != nil {
			return err
		}
		if h.revision != a.h.revision && (h.value != nil || h.creation != nil) {
			landed, err := p.landedByReads(ctx, conn, h, bucket)
			if err != nil {
				return err
			}
			if !landed {
				return errHeldHeadUnproved
			}
		}
		a.h = h
		now := s.now()
		due := h.creation != nil && p.creationDue(a, now)
		if h.creation != nil && !due {
			a.state = collectionDone
			return nil
		}
		needed, indexed, storeAgain, headNeeded, err := p.needs(ctx, conn, a, bucket, now)
		if err != nil {
			return err
		}
		if h.value != nil {
			due = !headNeeded
		}
		if storeAgain {
			for _, digest := range indexed {
				if err := p.storeIndexKeys(ctx, conn, a, digest, h); err != nil {
					return fmt.Errorf("store the index keys of the topic %s: %w", digest, err)
				}
			}
		}
		var parts [][]byte
		if storeAgain && slices.ContainsFunc(a.keys, func(k collectedKey) bool { return k.kind == native.ContextAuthorityKeyToken && needed(k) }) {
			if parts, err = p.authorityParts(ctx, conn, a, h.value.Parts); err != nil {
				return err
			}
		}
		var chosen []collectedKey
		kept := 0
		for _, k := range a.keys {
			if needed(k) {
				kept++
				if storeAgain && !indexKey(k) {
					if err := p.storeKeyAgain(ctx, conn, a, k, h, parts); err != nil {
						return fmt.Errorf("store again the needed key %s: %w", k.key, err)
					}
				}
				continue
			}
			if a.scanned.Sub(k.at) <= p.c.deleteAge {
				kept++
				continue
			}
			again, held, err := p.keyAgain(ctx, conn, k)
			switch {
			case err != nil:
				return err
			case !held:
			case again.revision != k.revision || now.Sub(again.at) <= p.c.deleteAge:
				kept++
			default:
				chosen = append(chosen, again)
			}
		}
		if h.value == nil && h.creation == nil {
			live := false
			for _, k := range chosen {
				named, held, err := p.orphanHead(ctx, conn, k)
				if err != nil {
					return err
				}
				if !held {
					continue
				}
				absent, err := p.confirmOrphanHead(ctx, conn, named.sid, named.cid)
				if err != nil {
					return err
				}
				if !absent {
					live = true
					break
				}
				gone, err := p.deleteKey(ctx, conn, k)
				if err != nil {
					return err
				}
				if !gone {
					a.state = collectionLeft
					return nil
				}
			}
			if live {
				continue
			}
			a.state = collectionDone
			return nil
		}
		dropHead := due && !headNeeded && a.young == 0 && kept == 0
		keys := uint64(len(chosen))
		if dropHead {
			keys++
		}
		recorded := h
		hasRecord := h.value != nil && h.value.Collect != nil || h.creation != nil && h.creation.Collect != nil
		if len(chosen) > 0 || due && !hasRecord {
			recorded, err = p.record(recordCtx, conn, h, keys)
			cancelRecord()
			if err != nil {
				if errors.Is(err, errHeadMoved) || errors.Is(err, bus.ErrWrongLastSequence) || errors.Is(err, bus.ErrSubjectInFlight) || errors.Is(err, bus.ErrBucketFull) {
					return &collectionRecordError{err}
				}
				return err
			}
		}
		for _, k := range chosen {
			gone, err := p.deleteKey(ctx, conn, k)
			if err != nil {
				return err
			}
			if !gone {
				a.state = collectionLeft
				return nil
			}
		}
		if due {
			a.recorded = &recorded
		}
		a.state = collectionDone
		if dropHead {
			a.state = collectionRecorded
		}
		return nil
	}
}

// storeKeyAgain stores again k, a key of a that its head h needs, while the head key, read at the
// leader, still holds h's revision, the one the step decided from: the bytes a read of the key at
// the leader finds, conditional on the revision that read finds, on the key's own subject
// (bus.Client.PublishIfLastSubjectSequence), with contextHeadHeader naming the head key's subject
// and no expectation of the head, since a key under <ckey> names its head only in its stored
// headers. A key that holds no value, or one no older than refreshAge, is left. The bytes go out only
// where they are the key's own value, as step 2 checks them (keyValueHolds), parts being the
// context's authority parts that hash to it where k is one (authorityParts). Bytes that are not, a
// head at another revision, and a store refused or unacknowledged, end the attempt on the context,
// and the next pass starts it again at the first step.
func (p *collectionPass) storeKeyAgain(ctx context.Context, conn *bus.Client, a *collection, k collectedKey, h head, parts [][]byte) error {
	s := p.c.s
	headKey, err := native.ContextHeadKeySubject(a.sid, a.cid)
	if err != nil {
		return err
	}
	now, err := s.readHead(ctx, conn, a.sid, a.cid)
	if err != nil {
		return err
	}
	if now.revision != h.revision {
		return fmt.Errorf("the head at %d, after the %d the step decided from: %w", now.revision, h.revision, errHeadMoved)
	}
	msg, held, err := s.keyValue(ctx, conn, contextRecordsStream, k.subject)
	if err != nil {
		return fmt.Errorf("read the key %s again: %w", k.key, err)
	}
	if !held || s.now().Sub(msg.Time) <= p.c.refreshAge {
		return nil
	}
	if !keyValueHolds(k, msg.Data, parts) {
		return fmt.Errorf("the key %s at %d holds %d bytes that are not its own value, which no store again sends", k.key, msg.Sequence, len(msg.Data))
	}
	unlock, err := heldWrite(ctx)
	if err != nil {
		return err
	}
	defer unlock()
	s.hooks.bucketWrites(ctx, k.subject)
	attempt, cancel := context.WithTimeout(ctx, s.hooks.recordAttemptWait())
	defer cancel()
	write := bus.SubjectWrite{Subject: k.subject, Header: map[string][]string{contextHeadHeader: {headKey}}, Data: msg.Data}
	if err := s.hooks.conditional(attempt, kindCollectStoreAgain, k.subject, msg.Sequence); err != nil {
		return err
	}
	if _, err := conn.PublishIfLastSubjectSequence(attempt, contextRecordsStream, write, "", msg.Sequence); err != nil {
		return err
	}
	s.hooks.bucketStored(ctx, k.subject)
	return nil
}

func keyValueHolds(k collectedKey, data []byte, parts [][]byte) bool {
	switch k.kind {
	case native.ContextTopicKeyToken:
		return textHolds(data, k.digest)
	case native.ContextAuthorityKeyToken:
		return k.part < uint64(len(parts)) && bytes.Equal(data, parts[k.part])
	}
	return false
}

func (p *collectionPass) authorityParts(ctx context.Context, conn *bus.Client, a *collection, n uint64) ([][]byte, error) {
	subjects := make([]string, n)
	for i := range subjects {
		var err error
		if subjects[i], err = native.ContextAuthorityKeySubject(a.sid, a.cid, uint64(i)); err != nil {
			return nil, err
		}
	}
	read, err := p.c.s.readContextKeys(ctx, conn, subjects)
	if err != nil {
		return nil, err
	}
	parts := make([][]byte, len(read))
	for i, part := range read {
		if !part.held {
			return nil, fmt.Errorf("the authority part %d of %s.%s holds no value", i, a.sid, a.cid)
		}
		parts[i] = part.msg.Data
	}
	if _, _, _, err := listenerwire.DecodeCatchupAuthorityParts(a.sid, a.cid, parts); err != nil {
		return nil, fmt.Errorf("the authority parts of %s.%s: %w", a.sid, a.cid, err)
	}
	return parts, nil
}

// storeIndexKeys stores the index keys of the topic whose digest is digest, which a's head h needs
// them for: its follower index key and, where the context's text of the topic holds a * token, its
// pattern index key, each built from the head key's sid and ctx, a pattern value with the text's
// topic too, never copied from what the key holds. The topic is the one the first step's listing
// found the text holding, which a text's digest fixes, else the one a read of the text at the
// leader (readKey) finds. A key that holds the built value and is no older than refreshAge is left;
// one that holds another value is stored at once, however young; an older one is stored again; and
// one that holds no value is stored only once R1's two reads (readKey) find its subject unlisted or
// holding a marker. A read of the text or of a key whose two reads both answer "no message", as any
// failed read, ends the attempt on the context, which the next pass meets again. Each store is one
// put fenced on h's revision (storeIndexKey), so a head moved since the step's read stores nothing,
// and it or a refused put ends the attempt on the context. A text that holds no value builds no
// pattern index key.
func (p *collectionPass) storeIndexKeys(ctx context.Context, conn *bus.Client, a *collection, digest string, h head) error {
	s := p.c.s
	followerKey, err := listenerwire.CatchupFollowerIndexKey(digest, a.ckey)
	if err != nil {
		return err
	}
	follower, err := listenerwire.EncodeCatchupFollowerIndex(a.sid, a.cid)
	if err != nil {
		return err
	}
	keys := []topicKey{{subject: keyPrefix() + followerKey, value: follower}}
	topic, held := a.topics[digest]
	if !held {
		textKey, err := native.ContextTopicKey(a.sid, a.cid, digest)
		if err != nil {
			return err
		}
		text, read, err := s.readKey(ctx, conn, contextRecordsStream, keyPrefix()+textKey, ReadMissKey)
		if err != nil {
			return fmt.Errorf("read the text %s: %w", textKey, err)
		}
		if read == keyFound {
			topic, held = textTopic(text.Data, digest)
		}
	}
	if held {
		built, err := topicKeys(a.sid, a.cid, topic)
		if err != nil {
			return err
		}
		keys = built[1:]
	}
	for _, k := range keys {
		msg, read, err := s.readKey(ctx, conn, contextRecordsStream, k.subject, ReadMissKey)
		if err != nil {
			return fmt.Errorf("read the index key %s: %w", k.subject, err)
		}
		if read == keyFound && bytes.Equal(msg.Data, k.value) && s.now().Sub(msg.Time) <= p.c.refreshAge {
			continue
		}
		if err := p.storeIndexKey(ctx, conn, a, strings.TrimPrefix(k.subject, keyPrefix()), k.value, h); err != nil {
			return err
		}
	}
	return nil
}

func (p *collectionPass) storeIndexKey(ctx context.Context, conn *bus.Client, a *collection, key string, value []byte, h head) error {
	s := p.c.s
	headKey, err := native.ContextHeadKeySubject(a.sid, a.cid)
	if err != nil {
		return err
	}
	if _, err := s.fencedHead(ctx, conn, a.sid, a.cid, "the index key "+key, h.revision); err != nil {
		return err
	}
	unlock, err := heldWrite(ctx)
	if err != nil {
		return err
	}
	defer unlock()
	subject := keyPrefix() + key
	s.hooks.bucketWrites(ctx, subject)
	if err := s.beforeBucketSend(ctx, subject, false); err != nil {
		return err
	}
	attempt, cancel := context.WithTimeout(ctx, s.hooks.recordAttemptWait())
	defer cancel()
	if err := s.hooks.conditional(attempt, kindCollectStoreAgain, subject, h.revision); err != nil {
		return fmt.Errorf("store the index key %s: %w", key, err)
	}
	if _, err := conn.PutKeyIfSubjectAt(attempt, native.ContextRecordsBucket, key, value, headKey, h.revision); err != nil {
		return fmt.Errorf("store the index key %s: %w", key, err)
	}
	s.hooks.bucketStored(ctx, subject)
	return nil
}

// landedByReads reports whether h, a head the fourth step read after the one proved, has landed, by
// the second step's reads alone, under both streams' recovery state read before and after them.
func (p *collectionPass) landedByReads(ctx context.Context, conn *bus.Client, h head, bucket bus.StreamStatus) (bool, error) {
	_, subject, err := headSubjects(h.sid, h.cid)
	if err != nil {
		return false, err
	}
	notifications, err := conn.StreamStatus(ctx, bus.Stream, "")
	if err != nil {
		return false, fmt.Errorf("read the state of %s: %w", bus.Stream, err)
	}
	epoch, err := headEpochOf(bucket, notifications)
	if err != nil {
		return false, err
	}
	landed, _, err := p.c.s.headLanded(ctx, conn, h, subject, epoch)
	if err != nil || !landed {
		return false, err
	}
	if _, err := p.c.s.unchangedEpoch(ctx, ctx, conn, epoch, landing{}); err != nil {
		return false, err
	}
	return true, nil
}

// keyAgain reads k's key again at the leader (readKey): its revision and stored time now, and held
// false when it holds no value any more, or the leader's index no longer lists it, which leaves it
// undeleted.
func (p *collectionPass) keyAgain(ctx context.Context, conn *bus.Client, k collectedKey) (collectedKey, bool, error) {
	msg, read, err := p.c.s.readKey(ctx, conn, contextRecordsStream, k.subject, ReadMissKey)
	switch {
	case err != nil:
		return collectedKey{}, false, fmt.Errorf("read the key %s again: %w", k.key, err)
	case read != keyFound:
		return collectedKey{}, false, nil
	}
	k.revision, k.at = msg.Sequence, msg.Time
	return k, true, nil
}

// needs is which of the context's keys the head in force needs, the digests of the topics whose
// index keys it stores (storeIndexKeys), whether the step stores a needed key again, and whether the
// head needs its head key. A head with no value names no key: a creation record's change was
// abandoned or has not committed, and a marker or no message holds no commit. A retirement that the
// retirement decision finds due needs nothing, and any other keeps what it needs but stores none of it
// again, so a retired context's keys age from the retirement on. Any other head needs its authority parts,
// the texts of its follows and of its registration's accepted set, the index keys of its follows,
// never of its accepted set, and the texts and index keys of the topics that a commit of the last
// deleteAge touched, which are read only where a text or an index key the scan found is not needed
// otherwise. Of those commits' topics it stores the index keys only of each that a commit shows the
// context following, before the commit or after it: a topic that every such commit shows it neither
// followed nor follows, as an unfollow of a topic never followed names, keeps the keys the scan
// found and has none stored. The digests of the head's follows and of those commits' topics join
// a's known digests.
func (p *collectionPass) needs(ctx context.Context, conn *bus.Client, a *collection, bucket bus.StreamStatus, now time.Time) (needed func(collectedKey) bool, indexed []string, storeAgain, headNeeded bool, err error) {
	none := func(collectedKey) bool { return false }
	v := a.h.value
	if v == nil {
		return none, nil, false, a.h.creation == nil, nil
	}
	followed := map[string]bool{}
	for _, digest := range v.Follows {
		followed[digest] = true
		a.digests[digest] = true
	}
	storeAgain = true
	if v.Status == listenerwire.CatchupStatusRetired {
		dated, err := p.dateRetirement(ctx, conn, a, bucket)
		if err != nil {
			return nil, nil, false, true, err
		}
		if dated.due {
			return none, nil, false, false, nil
		}
		storeAgain = false
	}
	accepted := map[string]bool{}
	for _, digest := range v.Registration.Accepted {
		accepted[digest] = true
	}
	touched := map[string]bool{}
	for _, k := range a.keys {
		if (k.kind == native.ContextTopicKeyToken && !followed[k.digest] && !accepted[k.digest]) || (indexKey(k) && !followed[k.digest]) {
			if err := p.touched(ctx, conn, a, now, touched); err != nil {
				return nil, nil, false, true, err
			}
			break
		}
	}
	for digest := range touched {
		a.digests[digest] = true
	}
	indexNeeded := func(digest string) bool {
		_, touch := touched[digest]
		return followed[digest] || touch
	}
	for digest := range followed {
		indexed = append(indexed, digest)
	}
	for digest, followedThen := range touched {
		if followedThen && !followed[digest] {
			indexed = append(indexed, digest)
		}
	}
	slices.Sort(indexed)
	return func(k collectedKey) bool {
		switch {
		case k.kind == native.ContextTopicKeyToken:
			return indexNeeded(k.digest) || accepted[k.digest]
		case indexKey(k):
			return indexNeeded(k.digest)
		case k.kind == native.ContextAuthorityKeyToken:
			return k.part < v.Parts
		}
		return false
	}, indexed, storeAgain, true, nil
}

// indexKey reports whether k is a follower or a pattern index key.
func indexKey(k collectedKey) bool {
	return k.kind == listenerwire.CatchupFollowerIndexKeyToken || k.kind == listenerwire.CatchupPatternIndexKeyToken
}

// indexKind is the kind of an index key, a pattern index key's where pattern.
func indexKind(pattern bool) string {
	if pattern {
		return listenerwire.CatchupPatternIndexKeyToken
	}
	return listenerwire.CatchupFollowerIndexKeyToken
}

// recordsEnded proves that subject, the head subject of h, holds no message from from through through,
// for a search whose read from from answered "no message", which a load error and a leader that lost
// its quorum answer too. Only reads made after that miss prove it: the subject's newest message below
// from; a newest message above through that a read from from meets first too; or, where the newest
// message reads as none, one answer of the leader's index of that one subject. That answer lists
// nothing, reaches through by its last sequence, which the server reads before the index, and does not
// contradict h. An index that lists nothing while the stream still holds the record of the
// registration that h names has lost the subject (registrationLeft); so has one that lists nothing
// under a head key written less than the stream's age ago, whose record is still held or has not
// landed yet, and which names no sequence until its registration is confirmed. A stale answer can only
// fail the proof. The stream's identity, read last, must still be identity, since a restore between
// gives its sequences to another stream.
func (s *Service) recordsEnded(ctx context.Context, conn *bus.Client, h head, identity string, through uint64, subject string, from uint64) error {
	last, err := conn.LastBySubject(ctx, bus.Stream, subject)
	empty, filter := errors.Is(err, bus.ErrNoMessage), ""
	switch {
	case empty:
		filter = subject
	case err != nil:
		return fmt.Errorf("read the newest message of %s after it read as none from %d: %w", subject, from, err)
	case last.Sequence >= from && last.Sequence <= through:
		return fmt.Errorf("%s read as none from %d below its newest message %d: %w", subject, from, last.Sequence, errReadMissPersisting)
	case last.Sequence > through:
		next, err := s.nextStored(ctx, conn, bus.Stream, subject, from, ReadMissHead)
		if err != nil {
			return fmt.Errorf("read %s from %d again: %w", subject, from, err)
		}
		if next.Sequence <= through {
			return fmt.Errorf("%s read as none from %d below its message %d: %w", subject, from, next.Sequence, errReadMissPersisting)
		}
	}
	after, err := conn.StreamStatus(ctx, bus.Stream, filter)
	if err == nil && empty && s.hooks.evidenceStatus != nil {
		after, err = s.hooks.evidenceStatus(ctx, subject, after)
	}
	if err != nil {
		return fmt.Errorf("read the state of %s after %s read as none from %d: %w", bus.Stream, subject, from, err)
	}
	if after.ID != identity {
		return fmt.Errorf("%s read as none from %d under %s, after its search began under %s: %w", subject, from, after.ID, identity, errGenerationChanged)
	}
	if !empty {
		return nil
	}
	if _, listed := after.Subjects[subject]; listed || after.LastSequence < through {
		return fmt.Errorf("%s read as none from %d, and the subject index at %d does not show it empty through %d: %w", subject, from, after.LastSequence, through, errReadMissPersisting)
	}
	if age := s.hooks.serverTimeOf(after.ServerTime).Sub(h.at); age < after.MaxAge {
		return fmt.Errorf("%s read as none from %d, and the subject index lists none of it, %s after its head key's last write, under the %s that %s keeps a record: %w", subject, from, age, after.MaxAge, bus.Stream, errYoungHeadUnlisted)
	}
	if err := h.registrationLeft(after); err != nil {
		return fmt.Errorf("%s read as none from %d, and the subject index lists none of it: %w", subject, from, err)
	}
	return nil
}

// registrationLeft is nil where the record of h's registration, as its confirmation or its witness
// names it, has left notifications, and else an errReadMissPersisting: records leave
// ENVOY_NOTIFICATIONS by age alone, oldest first, so it holds each one from its first sequence on. A
// sequence that a restore of the stream cut names no record of the stream as it is now, but the
// record lands again after that restore, so it has left only once the first message stored after the
// restore has.
func (h head) registrationLeft(notifications bus.StreamStatus) error {
	if h.value == nil {
		return nil
	}
	chain, err := listenerwire.DecodeRecoveryChain(bus.Stream, notifications.ID, notifications.Metadata)
	if err != nil {
		return err
	}
	var named []native.ContextRetirementPair
	if pair := h.value.Registration.ContextRetirementPair; pair != nil {
		named = append(named, *pair)
	}
	if witness := h.value.Registration.Witness; witness != nil {
		named = append(named, witness.ContextRetirementPair)
	}
	for _, pair := range named {
		mapped, reached := contextstate.MapPair(chain, resolutionHistory(chain), pair.Stream, pair.Seq)
		switch {
		case !reached:
		case mapped == pair.Seq && mapped >= notifications.FirstSequence:
			return fmt.Errorf("%s from %d still holds its registration's record at %d: %w", bus.Stream, notifications.FirstSequence, mapped, errReadMissPersisting)
		case mapped < pair.Seq && mapped+1 >= notifications.FirstSequence:
			return fmt.Errorf("%s from %d still holds the messages stored after the restore through %d that cut its registration's record at %d: %w", bus.Stream, notifications.FirstSequence, mapped, pair.Seq, errReadMissPersisting)
		}
	}
	return nil
}

// retirementSearchStart is where the search for the record of a retirement under the registration
// reg begins on its head subject: reg's pair mapped through chain to its identity now
// (contextstate.MapPair), or sequence 1 when the chain reaches no identity whose registration_stream
// is reg's, or reg names no pair.
func retirementSearchStart(chain listenerwire.RecoveryChain, reg listenerwire.CatchupHeadRegistration) uint64 {
	if reg.ContextRetirementPair == nil {
		return 1
	}
	if mapped, reached := contextstate.MapPair(chain, resolutionHistory(chain), reg.Stream, reg.Seq); reached {
		return max(mapped, 1)
	}
	return 1
}

// touched adds to keep each topic a commit of the last deleteAge touched, true where one of them
// shows the context following it before the commit or after it, read from the head subject's
// records at the leader of ENVOY_NOTIFICATIONS up to its last record, read first: a read that
// answers "no message" below that record fails, since "no message" proves no record absent.
// Every commit writes the head key, so a head key whose own last message is older than deleteAge
// holds no commit of that age, and needs no read. A record took effect as a commit by contextstate's
// reducer: the first record of a change identity other than the one in force, which is a
// confirmation or a witness record where a restore dropped the change's own record, and never a
// loss mark or a collection record.
func (p *collectionPass) touched(ctx context.Context, conn *bus.Client, a *collection, now time.Time, keep map[string]bool) error {
	if now.Sub(a.h.at) > p.c.deleteAge {
		return nil
	}
	_, subject, err := headSubjects(a.sid, a.cid)
	if err != nil {
		return err
	}
	last, err := conn.LastBySubject(ctx, bus.Stream, subject)
	if err != nil {
		return fmt.Errorf("read the last record of %s: %w", subject, err)
	}
	var reducer contextstate.Reducer
	for from := uint64(1); from <= last.Sequence; {
		msg, err := p.c.s.nextStored(ctx, conn, bus.Stream, subject, from, ReadMissHead)
		if err != nil {
			return fmt.Errorf("read the records of %s from %d, below its last record at %d: %w", subject, from, last.Sequence, err)
		}
		from = msg.Sequence + 1
		r, ok, err := headRecordOf(msg, a.prefix)
		if err != nil {
			return err
		}
		if !ok {
			continue
		}
		took := reducer.Apply(listenerwire.CatchupResolutionRecord{Seq: r.seq, Revision: r.revision, Head: r.value})
		if took && now.Sub(r.at) <= p.c.deleteAge {
			for _, topic := range r.value.Change.Topics {
				keep[topic.Digest] = keep[topic.Digest] || topic.Follows || topic.B
			}
		}
	}
	return nil
}

// record writes the collection record of keys keys over h, conditional on h's revision, as a settling
// write, and answers the head that holds it. A head value keeps every member, lost included; a head
// with no value takes a creation record with collect. A write that came first is errHeadMoved.
func (p *collectionPass) record(ctx context.Context, conn *bus.Client, h head, keys uint64) (head, error) {
	subject, err := native.ContextHeadKeySubject(h.sid, h.cid)
	if err != nil {
		return head{}, err
	}
	if p.c.s.hooks.collectionRecordWriting != nil {
		if err := p.c.s.hooks.collectionRecordWriting(ctx, subject); err != nil {
			return head{}, err
		}
	}
	recorded := h
	collect := &listenerwire.CatchupHeadCollect{Keys: keys}
	// Each try takes the hold's write lock alone, so the hold's renewal can go out between the
	// tries of a record that the full bucket refuses.
	try := func(write func(context.Context) error) error {
		return p.c.s.untilRoom(ctx, func(ctx context.Context) error {
			unlock, err := heldWrite(ctx)
			if err != nil {
				return err
			}
			defer unlock()
			return write(ctx)
		})
	}
	if h.value != nil {
		value := h.kept()
		value.Collect = collect
		err = try(func(ctx context.Context) error {
			var err error
			recorded.revision, err = p.c.s.writeHead(ctx, conn, h, value, writeCollection)
			return err
		})
		recorded.value = &value
	} else if h.creation != nil {
		creation := *h.creation
		creation.Collect = collect
		err = try(func(ctx context.Context) error {
			var err error
			recorded.revision, err = p.c.writeCreation(ctx, conn, h, creation)
			return err
		})
		recorded.creation, recorded.marker = &creation, false
	} else {
		return head{}, fmt.Errorf("an absent head cannot hold a collection record")
	}
	return recorded, err
}

// deleteKey deletes k by a deletion marker conditional on k's revision, and reports whether the
// key's value is gone. A delete whose acknowledgement does not come within recordAttemptWait is
// resolved by reading the key at the leader (readKey): still at that revision, it is sent again; at
// a later one, a marker or a later write landed; a key the leader's index no longer lists is gone.
// A full bucket's refusal is returned, not waited out: the key stays stored, so the next pass
// chooses it again.
func (p *collectionPass) deleteKey(ctx context.Context, conn *bus.Client, k collectedKey) (bool, error) {
	if p.c.collectorDeletes != nil {
		p.c.collectorDeletes(ctx, k.subject)
	}
	for {
		p.c.s.hooks.bucketWrites(ctx, k.subject)
		unlock, err := heldWrite(ctx)
		if err != nil {
			return false, err
		}
		err = p.c.s.beforeBucketSend(ctx, k.subject, false)
		if err == nil {
			attempt, cancel := context.WithTimeout(ctx, p.c.s.hooks.recordAttemptWait())
			if err = p.c.s.hooks.conditional(attempt, kindCollectDelete, k.subject, k.revision); err == nil {
				_, err = conn.PublishIfLastSubjectSequence(attempt, contextRecordsStream, bus.SubjectWrite{Subject: k.subject, Header: p.c.markerHeader()}, "", k.revision)
			}
			cancel()
		}
		unlock()
		switch {
		case err == nil:
			return true, nil
		case errors.Is(err, bus.ErrWrongLastSequence):
			return false, nil
		case !errors.Is(err, bus.ErrUnacknowledged):
			return false, fmt.Errorf("delete the key %s at %d: %w", k.key, k.revision, err)
		}
		msg, read, err := p.c.s.readKey(ctx, conn, contextRecordsStream, k.subject, ReadMissKey)
		switch {
		case err != nil:
			return false, fmt.Errorf("read back the delete of %s at %d: %w", k.key, k.revision, err)
		case read == keyUnlisted:
			return true, nil
		case msg.Sequence != k.revision:
			return read == keyMarker, nil
		}
	}
}

// collectOrphans deletes each orphan index key the scan met, one whose ckey names no head and whose
// revision is more than deleteAge old, on an attempt of its own after the pass's steps. The head
// subject is the one the key's value names; a value that does not decode, or names a context whose
// ckey is not the key's, names no head of the key's: the key is counted in unnamedIndex, logged and
// kept. The head's absence is confirmed by R1's guard reads (confirmOrphanHead); only then is the key
// deleted conditional on the revision the scan read (deleteKey), so a store of the key since, a
// registration's among them, refuses the delete. A head that holds a value deletes nothing, and the
// next pass meets its context. A head subject the leader cannot read deletes nothing and leaves the
// key to the next pass.
func (p *collectionPass) collectOrphans(ctx context.Context) error {
	if len(p.orphans) == 0 {
		return nil
	}
	conn, err := p.attempt()
	if err != nil {
		return err
	}
	bucket, err := conn.StreamStatus(ctx, contextRecordsStream, "")
	if err != nil {
		return fmt.Errorf("read the identity of %s: %w", contextRecordsStream, err)
	}
	if bucket.ID != p.identity {
		return errGenerationChanged
	}
	var left []error
	for _, k := range p.orphans {
		named, held, err := p.orphanHead(ctx, conn, k)
		if err != nil {
			left = append(left, fmt.Errorf("read the orphan index key %s: %w", k.key, err))
			continue
		}
		if !held {
			continue
		}
		sid, cid := named.sid, named.cid
		absent, err := p.confirmOrphanHead(ctx, conn, sid, cid)
		if err != nil {
			left = append(left, fmt.Errorf("confirm the head of the orphan index key %s: %w", k.key, err))
			continue
		}
		if !absent {
			if ckey, err := native.ContextCkey(sid, cid); err == nil {
				p.meetAgain[ckey] = head{sid: sid, cid: cid}
			}
			continue
		}
		if _, err := p.deleteKey(ctx, conn, k); err != nil {
			left = append(left, err)
		}
	}
	return errors.Join(left...)
}

func (p *collectionPass) orphanHead(ctx context.Context, conn *bus.Client, k collectedKey) (head, bool, error) {
	msg, read, err := p.c.s.readKey(ctx, conn, contextRecordsStream, k.subject, ReadMissKey)
	if err != nil || read != keyFound {
		return head{}, false, err
	}
	if msg.Sequence != k.revision || p.c.s.now().Sub(msg.Time) <= p.c.deleteAge {
		return head{}, false, nil
	}
	if indexKey(k) {
		var sid, cid string
		if k.kind == listenerwire.CatchupPatternIndexKeyToken {
			sid, cid, _, err = listenerwire.DecodeCatchupPatternIndex(k.key, msg.Data)
		} else {
			sid, cid, err = listenerwire.DecodeCatchupFollowerIndex(k.key, msg.Data)
		}
		if err != nil {
			p.unnamedIndex++
			p.c.s.logger.Warn("catch-up's collection pass leaves an index key whose value names no head of its key", "key", k.key, "error", err)
			return head{}, false, nil
		}
		return head{sid: sid, cid: cid}, true, nil
	}
	subject := headerValue(msg.Header, contextHeadHeader)
	if subject == "" {
		subject = headerValue(msg.Header, "Nats-Expected-Last-Subject-Sequence-Subject")
	}
	named, ckey, ok := headKeyOf(subject)
	keyCkey, _, _ := strings.Cut(k.key, ".")
	if !ok || ckey != keyCkey {
		p.unnamed++
		p.c.s.logger.Warn("catch-up's collection pass leaves a key whose headers name no head of its ckey", "subject", k.subject, "head", subject, "reason", "missing head header or mismatched ckey")
		return head{}, false, nil
	}
	return named, true, nil
}

// confirmOrphanHead reports whether the head key of the context cid of session sid holds no value,
// by R1's guard reads of its subject at the leader (bus.ReadSubject): true for a subject the leader's
// index does not list or whose last message is a delete or purge marker, false for a value. A
// listed subject whose last message the leader cannot read is ReadSubject's
// *bus.UnreadableSubjectError, which it counts on envoy_unreadable_subject_total.
func (p *collectionPass) confirmOrphanHead(ctx context.Context, conn *bus.Client, sid, cid string) (bool, error) {
	subject, err := native.ContextHeadKeySubject(sid, cid)
	if err != nil {
		return false, err
	}
	read, err := bus.ReadSubject(ctx, p.c.s.guardAPI(conn), contextRecordsStream, subject, bus.CatchupWriter)
	if err != nil {
		return false, err
	}
	return !read.Listed || read.Marker, nil
}

// deleteHeads is step 5, once in each pass: while a due head holds the pass's collection record, it
// waits once until the last sourced revision reaches the pass's last collection record, at most
// landing_wait, or only reads it after a wait of the pass timed out. Each due head whose record is
// at or below that revision then goes (removeHead); one above it keeps its collect, and the next
// scan meets it.
func (p *collectionPass) deleteHeads(ctx context.Context) error {
	var due []*collection
	var last uint64
	for _, a := range p.contexts {
		if a.recorded != nil {
			last = max(last, a.recorded.revision)
		}
		if a.state == collectionRecorded {
			due = append(due, a)
		}
	}
	if last == 0 {
		return nil
	}
	sourced, err := p.sourcedThrough(ctx, last)
	var left []error
	for _, a := range due {
		switch {
		case err != nil:
			left = append(left, p.leave(a, "deleting its head", err))
		case a.recorded.revision > sourced:
			p.c.s.logger.Info("catch-up keeps a head whose collection record has not landed; the next pass meets it", "session", a.sid, "context", a.cid, "revision", a.recorded.revision, "sourced", sourced)
			left = append(left, fmt.Errorf("deleting the head of %s.%s: %w: its collection record at %d is above the last sourced revision %d", a.sid, a.cid, errLandingWait, a.recorded.revision, sourced))
		default:
			if err := p.removeHead(ctx, a); err != nil {
				left = append(left, p.leave(a, "deleting its head", err))
			}
		}
	}
	return errors.Join(left...)
}

// sourcedThrough is the last sourced revision, read on the scan's client, and read again until it
// reaches revision, at most landing_wait: the fifth step's one wait, which a pass whose earlier wait
// timed out does not make.
func (p *collectionPass) sourcedThrough(ctx context.Context, revision uint64) (uint64, error) {
	s := p.c.s
	epoch, err := s.currentHeadEpoch(ctx, p.scanConn)
	if err != nil {
		return 0, err
	}
	read := func(ctx context.Context) (uint64, error) {
		sourced, anchor, err := epoch.lastSourced(ctx, p.scanConn)
		if err != nil {
			return 0, err
		}
		if anchor.seq == 0 {
			return 0, nil
		}
		if _, err := s.unchangedEpoch(ctx, ctx, p.scanConn, epoch, landing{}); err != nil {
			return 0, err
		}
		return sourced, nil
	}
	sourced, err := read(ctx)
	if err != nil || sourced >= revision || p.timedOut {
		return sourced, err
	}
	landed, err := s.awaitLanded(ctx, func(wait context.Context) (bool, error) {
		var err error
		sourced, err = read(wait)
		return sourced >= revision, err
	})
	if !landed {
		p.timedOut = true
	}
	return sourced, err
}

// removeHead deletes a's head key on an attempt of its own. It reads the
// bucket's identity, then every key of the context and each key's last message (emptyPrefix), then
// the head key, all at the leader, and writes the marker conditional on the collection record's
// revision R alone, only when no key holds a value and the head key still holds that record at R. A
// write of any other key between those reads and the marker refuses nothing. A key that holds a
// value or a moved head keeps the head key for a later pass, and so does a refused removal of the
// context's slot entry. A refused marker starts again from new reads, never from the earlier ones;
// an unacknowledged one is resolved by reading the head key. Once the head key holds a marker, the
// session's read-fence key and slot record go where no other head of the session holds a value
// (deleteSessionKeys). A full bucket's refusal of the entry's removal or of the marker is returned,
// not waited out: the head keeps its collection record, so the next pass deletes it.
func (p *collectionPass) removeHead(ctx context.Context, a *collection) error {
	s := p.c.s
	a.state = collectionDone
	conn, err := p.attempt()
	if err != nil {
		return err
	}
	bucket, err := conn.StreamStatus(ctx, contextRecordsStream, "")
	if err != nil {
		return fmt.Errorf("read the identity of %s: %w", contextRecordsStream, err)
	}
	if bucket.ID != p.identity {
		return errGenerationChanged
	}
	key, err := native.ContextHeadKeySubject(a.sid, a.cid)
	if err != nil {
		return err
	}
	for {
		empty, err := p.emptyPrefix(ctx, conn, a)
		if err != nil || !empty {
			return err
		}
		h, err := s.readHead(ctx, conn, a.sid, a.cid)
		if err != nil || h.revision != a.recorded.revision {
			return err
		}
		if h.value != nil && h.value.Status == listenerwire.CatchupStatusRetired {
			gone, err := p.removeSlotEntry(ctx, conn, a)
			if err != nil {
				return err
			}
			if !gone {
				a.state = collectionLeft
				return nil
			}
		}
		if p.c.collectorDeletes != nil {
			p.c.collectorDeletes(ctx, key)
		}
		s.hooks.bucketWrites(ctx, key)
		err = s.beforeBucketSend(ctx, key, false)
		if err == nil {
			attempt, cancel := context.WithTimeout(ctx, s.hooks.recordAttemptWait())
			if err = s.hooks.conditional(attempt, kindHeadDelete, key, a.recorded.revision); err == nil {
				_, err = conn.PublishIfLastSubjectSequence(attempt, contextRecordsStream, bus.SubjectWrite{Subject: key, Header: p.c.markerHeader()}, "", a.recorded.revision)
			}
			cancel()
		}
		switch {
		case err == nil:
			s.logger.Info("catch-up collected a context's head key", "session", a.sid, "context", a.cid)
			return p.deleteSessionKeys(ctx, conn, a.sid)
		case errors.Is(err, bus.ErrWrongLastSequence):
			continue
		case !errors.Is(err, bus.ErrUnacknowledged):
			return fmt.Errorf("delete the head key %s at %d: %w", key, a.recorded.revision, err)
		}
		h, err = s.readHead(ctx, conn, a.sid, a.cid)
		switch {
		case err != nil:
			return err
		case h.marker:
			return p.deleteSessionKeys(ctx, conn, a.sid)
		case h.revision != a.recorded.revision:
			return nil
		}
	}
}

// deleteSessionKeys deletes session sid's read-fence key (native.ContextReadFenceKey) and slot
// record (native.ContextSlotKey) once the session holds no head: it reads each of the two keys,
// then lists the session's head keys at the leader, at or above the newer of the two revisions
// (listSessionHeads), and reads each one's last message, and only while none holds a value or a
// creation record does it write each key, conditional on the revision it read before that listing
// (deleteKey). A registration commits its head in the slot record's batch, so one that commits after
// those reads refuses the slot record's write, and one that committed before them stands in a
// listing at or above the slot record's revision. A context that the slot record lists is gone only
// where that listing leaves it out or its marker is above the slot record's revision: an older
// marker can be of before the registration that took the slot, answered by a deposed leader. A
// record that lists a context whose marker is older, and a listed head key whose read answers "no
// message", which proves no absence, keep both keys.
func (p *collectionPass) deleteSessionKeys(ctx context.Context, conn *bus.Client, sid string) error {
	fence, err := native.ContextReadFenceKey(sid)
	if err != nil {
		return err
	}
	slot, err := native.ContextSlotKey(sid)
	if err != nil {
		return err
	}
	type sessionKey struct {
		key string
		msg bus.SubjectMessage
	}
	var found []sessionKey
	var newest uint64
	for _, key := range []string{fence, slot} {
		msg, read, err := p.c.s.readKey(ctx, conn, contextRecordsStream, keyPrefix()+key, ReadMissKey)
		if err != nil {
			return err
		}
		if read == keyFound {
			found = append(found, sessionKey{key: key, msg: msg})
			newest = max(newest, msg.Sequence)
		}
	}
	heads, err := p.c.s.listSessionHeads(ctx, conn, sid, newest)
	if err != nil {
		return err
	}
	markers := make(map[string]uint64, len(heads.Subjects))
	for subject := range heads.Subjects {
		msg, err := conn.LastBySubject(ctx, contextRecordsStream, subject)
		if errors.Is(err, bus.ErrNoMessage) {
			return nil
		}
		if err != nil {
			return fmt.Errorf("read the head key %s: %w", subject, err)
		}
		if !markerMessage(msg) {
			return nil
		}
		markers[subject[strings.LastIndexByte(subject, '.')+1:]] = msg.Sequence
	}
	var slots listenerwire.CatchupSlotRecord
	if at := slices.IndexFunc(found, func(k sessionKey) bool { return k.key == slot }); at >= 0 {
		if slots, err = listenerwire.DecodeCatchup[listenerwire.CatchupSlotRecord](found[at].msg.Data); err != nil {
			return err
		}
		for _, entry := range slots.Slots {
			if marker, marked := markers[entry.Context]; marked && marker <= found[at].msg.Sequence {
				return nil
			}
		}
	}
	for _, k := range found {
		if k.key == slot {
			if len(slots.Slots) != 0 {
				slots.Slots = []listenerwire.CatchupSlot{}
				body, err := listenerwire.EncodeCatchup(slots)
				if err != nil {
					return err
				}
				attempt, cancel := context.WithTimeout(ctx, p.c.s.hooks.recordAttemptWait())
				if err = p.c.s.hooks.conditional(attempt, kindSlotWrite, keyPrefix()+slot, k.msg.Sequence); err == nil {
					_, err = conn.UpdateKey(attempt, native.ContextRecordsBucket, slot, body, k.msg.Sequence)
				}
				cancel()
				if errors.Is(err, bus.ErrWrongLastSequence) {
					return nil
				}
				if err != nil {
					return err
				}
				return p.deleteSessionKeys(ctx, conn, sid)
			}
			if slots.Latch != nil {
				ready, err := p.latchExpired(ctx, conn, sid, slots.Latch.Transfer)
				if err != nil || !ready {
					return err
				}
			}
		}
		gone, err := p.deleteKey(ctx, conn, collectedKey{key: k.key, subject: keyPrefix() + k.key, revision: k.msg.Sequence})
		if err != nil {
			return err
		}
		if !gone {
			return nil
		}
		if k.key == slot {
			p.c.s.collections.mu.Lock()
			delete(p.c.s.collections.latches, sid)
			p.c.s.collections.mu.Unlock()
		}
	}
	return nil
}

// removeSlotEntry removes a's entry from its session's slot record, conditional on the revision it
// read, and reports whether the record lists a no more: false where the stream refused the removal.
// An unacknowledged removal is resolved by reading the record again.
func (p *collectionPass) removeSlotEntry(ctx context.Context, conn *bus.Client, a *collection) (bool, error) {
	s := p.c.s
	key, err := native.ContextSlotKey(a.sid)
	if err != nil {
		return false, err
	}
	for {
		if err := ctx.Err(); err != nil {
			return false, err
		}
		slots, revision, err := s.readSlots(ctx, conn, a.sid)
		if err != nil {
			return false, err
		}
		h, err := s.readHead(ctx, conn, a.sid, a.cid)
		if err != nil {
			return false, err
		}
		if h.revision != a.recorded.revision {
			return false, errHeadMoved
		}
		index := slices.IndexFunc(slots.Slots, func(slot listenerwire.CatchupSlot) bool { return slot.Context == a.cid })
		if index < 0 {
			return true, nil
		}
		entry := slots.Slots[index]
		if h.value == nil || h.value.Status != listenerwire.CatchupStatusRetired ||
			h.value.Registration.ID != entry.Change && registrationRevision(h) <= revision {
			return false, errHeadMoved
		}
		if _, err := s.storeReadFence(ctx, conn, h); err != nil {
			return false, err
		}
		slots.Slots = slices.Delete(slots.Slots, index, index+1)
		body, err := listenerwire.EncodeCatchup(slots)
		if err != nil {
			return false, err
		}
		if p.c.slotWriting != nil {
			p.c.slotWriting(ctx, keyPrefix()+key)
		}
		attempt, cancel := context.WithTimeout(ctx, s.hooks.recordAttemptWait())
		if err = s.hooks.conditional(attempt, kindSlotWrite, keyPrefix()+key, revision); err == nil {
			_, err = conn.UpdateKey(attempt, native.ContextRecordsBucket, key, body, revision)
		}
		cancel()
		switch {
		case err == nil:
			return true, nil
		case errors.Is(err, bus.ErrWrongLastSequence):
			return false, nil
		case !errors.Is(err, bus.ErrUnacknowledged):
			return false, err
		}
	}
}

func (p *collectionPass) latchExpired(ctx context.Context, conn *bus.Client, sid, transfer string) (bool, error) {
	before, err := conn.StreamStatus(ctx, transfersStream, "")
	if err != nil {
		return false, err
	}
	subject, err := native.TransferKeySubject(sid)
	if err != nil {
		return false, err
	}
	msg, read, err := p.c.s.readKey(ctx, conn, transfersStream, subject, ReadMissKey)
	if err != nil {
		return false, err
	}
	after, err := conn.StreamStatus(ctx, transfersStream, "")
	if err != nil {
		return false, err
	}
	now := time.Now()
	if p.c.monotonic != nil {
		now = p.c.monotonic()
	}
	m := &p.c.s.collections
	m.mu.Lock()
	defer m.mu.Unlock()
	if m.latches == nil {
		m.latches = map[string]latchSighting{}
	}
	if before.ID == "" || after.ID != before.ID || read != keyMarker || headerValue(msg.Header, kvOperationHeader) != kvDeleted {
		m.latches[sid] = latchSighting{}
		return false, nil
	}
	prior := m.latches[sid]
	if prior.revision == msg.Sequence && prior.identity == before.ID && prior.transfer == transfer {
		return now.Sub(prior.at) >= collectionEvery, nil
	}
	m.latches[sid] = latchSighting{revision: msg.Sequence, identity: before.ID, transfer: transfer, at: now}
	return false, nil
}

// emptyPrefix reads at the leader of the bucket's stream every key under the context's <ckey> and
// every pattern index key under w.<ckey> (StreamStatus), then each key's last message (readKey), and
// each known follower index key of the context by its own subject (readKey), and reports whether no
// key holds a value: a delete or purge marker holds none. A listed key whose read answers "no
// message" is read again while the index lists it, and counts as holding a value once the index no
// longer lists it, since that proves no absence; one whose marker expired after the listing keeps
// the head until a pass that no longer lists it. A known follower index key that the index does not
// list holds no value.
func (p *collectionPass) emptyPrefix(ctx context.Context, conn *bus.Client, a *collection) (bool, error) {
	ckey, err := native.ContextCkey(a.sid, a.cid)
	if err != nil {
		return false, err
	}
	for _, filter := range []string{keyPrefix() + ckey + ".>", keyPrefix() + listenerwire.CatchupPatternIndexKeyToken + "." + ckey + ".>"} {
		status, err := conn.StreamStatus(ctx, contextRecordsStream, filter)
		if err != nil {
			return false, fmt.Errorf("read the keys of %s.%s under %s: %w", a.sid, a.cid, filter, err)
		}
		for subject := range status.Subjects {
			if contextMaintenanceSubject(subject, ckey) {
				continue
			}
			_, read, err := p.c.s.readKey(ctx, conn, contextRecordsStream, subject, ReadMissKey)
			if err != nil {
				return false, fmt.Errorf("read the key %s: %w", subject, err)
			}
			if read != keyMarker {
				return false, nil
			}
		}
	}
	for _, digest := range slices.Sorted(maps.Keys(a.digests)) {
		key, err := listenerwire.CatchupFollowerIndexKey(digest, ckey)
		if err != nil {
			return false, err
		}
		_, read, err := p.c.s.readKey(ctx, conn, contextRecordsStream, keyPrefix()+key, ReadMissKey)
		if err != nil {
			return false, fmt.Errorf("read the key %s: %w", key, err)
		}
		if read == keyFound {
			return false, nil
		}
	}
	return true, nil
}

// writeCreation writes creation, a creation record with collect, to h's key on conn, conditional on
// h's revision, as a settling write.
func (c collector) writeCreation(ctx context.Context, conn *bus.Client, h head, creation listenerwire.CatchupContextCreation) (uint64, error) {
	body, err := listenerwire.EncodeCatchup(creation)
	if err != nil {
		return 0, err
	}
	key, err := native.ContextHeadKey(h.sid, h.cid)
	if err != nil {
		return 0, err
	}
	c.s.hooks.bucketWrites(ctx, keyPrefix()+key)
	if err := c.s.beforeBucketSend(ctx, keyPrefix()+key, false); err != nil {
		return 0, err
	}
	attempt, cancel := context.WithTimeout(ctx, c.s.hooks.recordAttemptWait())
	defer cancel()
	var revision uint64
	if err = c.s.hooks.conditional(attempt, kindHeadCollection, keyPrefix()+key, h.revision); err == nil {
		revision, err = conn.UpdateKey(attempt, native.ContextRecordsBucket, key, body, h.revision)
	}
	if errors.Is(err, bus.ErrWrongLastSequence) {
		return 0, errHeadMoved
	}
	if err != nil {
		return 0, fmt.Errorf("write the collection record of %s at %d: %w", key, h.revision, err)
	}
	return revision, nil
}

// markerHeader is a deletion marker's headers: the key-value delete and its time to live.
func (c collector) markerHeader() map[string][]string {
	return map[string][]string{kvOperationHeader: {kvDeleted}, messageTTLHeader: {c.markerTTL}}
}

// keyPrefix is the subject prefix of every key of envoy_context_records.
func keyPrefix() string {
	return "$KV." + native.ContextRecordsBucket + "."
}

// markerMessage reports whether msg is a delete or purge marker.
func markerMessage(msg bus.SubjectMessage) bool {
	op := headerValue(msg.Header, kvOperationHeader)
	return op == kvDeleted || op == kvPurged
}

// headKeyOf reads subject as a head key's subject: the context it names and that context's <ckey>.
func headKeyOf(subject string) (head, string, bool) {
	rest, ok := strings.CutPrefix(subject, keyPrefix()+native.ContextHeadKeyToken+".")
	if !ok {
		return head{}, "", false
	}
	sid, cid, ok := strings.Cut(rest, ".")
	if !ok || strings.Contains(cid, ".") {
		return head{}, "", false
	}
	ckey, err := native.ContextCkey(sid, cid)
	if err != nil {
		return head{}, "", false
	}
	return head{sid: sid, cid: cid}, ckey, true
}

// contextKeyOf reads key, a key under the context's <ckey> or one of its pattern index keys, as a
// topic text, an authority part, a staged part or a pattern index key, which the contracts' builder
// must give back exactly.
func contextKeyOf(sid, cid, key string, msg bus.SubjectMessage) (collectedKey, bool) {
	k := collectedKey{key: key, subject: msg.Subject, revision: msg.Sequence, at: msg.Time}
	tokens := strings.Split(key, ".")
	var built string
	var err error
	switch {
	case len(tokens) == 3 && tokens[0] == listenerwire.CatchupPatternIndexKeyToken:
		k.kind, k.digest = listenerwire.CatchupPatternIndexKeyToken, tokens[2]
		var ckey string
		if ckey, err = native.ContextCkey(sid, cid); err == nil {
			built, err = listenerwire.CatchupPatternIndexKey(ckey, k.digest)
		}
	case len(tokens) == 3 && tokens[1] == native.ContextTopicKeyToken:
		k.kind, k.digest = native.ContextTopicKeyToken, tokens[2]
		built, err = native.ContextTopicKey(sid, cid, k.digest)
	case len(tokens) == 3 && tokens[1] == native.ContextAuthorityKeyToken:
		k.kind = native.ContextAuthorityKeyToken
		if k.part, err = strconv.ParseUint(tokens[2], 10, 64); err == nil {
			built, err = native.ContextAuthorityKey(sid, cid, k.part)
		}
	case len(tokens) == 4 && tokens[1] == native.ContextStagedKeyToken:
		k.kind = native.ContextStagedKeyToken
		var part uint64
		if part, err = strconv.ParseUint(tokens[3], 10, 64); err == nil {
			built, err = native.ContextStagedKey(sid, cid, tokens[2], part)
		}
	default:
		return collectedKey{}, false
	}
	return k, err == nil && built == key
}
