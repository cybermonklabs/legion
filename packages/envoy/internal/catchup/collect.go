package catchup

import (
	"bytes"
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
// proved context again, writes a collection record conditional on the head's revision, which
// refuses every commit prepared before it, and deletes each chosen key conditional on the revision
// it read again; the fifth deletes each due head once its collection record has landed. A pass
// waits at most twice, at the third and the fifth step, and a context that fails is left to the next
// pass rather than ending the pass. A delete is a marker with Nats-TTL, so the marker itself leaves
// within the deletion age.
//
// Each step's writes on one context go on the replica's pinned connection, which the step takes for
// that context as one attempt, after it reads the bucket's identity again on it: a restore between
// the scan and the step, or a connection that ends during it, leaves the context to the next pass,
// so no write prepared before a restore lands at a revision the restore reused.
//
// The head key is the only key that names the context of the keys beside it, so it is deleted last,
// conditional on the collection record's revision alone, after a read at the leader finds no key of
// the context holding a value; a store of a key under the head expects the head's subject (fence.go).

const (
	collectionEvery      = time.Hour
	collectionRefreshAge = 48 * time.Hour
	collectionDeleteAge  = 72 * time.Hour
	collectionMarkerTTL  = "72h"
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
	s          *Service
	refreshAge time.Duration
	deleteAge  time.Duration
	every      time.Duration
	passHour   time.Duration
	skipWindow time.Duration
	markerTTL  string
}

// collector is the replica's collection at the ages of R7, a pass every passEvery.
func (s *Service) collector() collector {
	return collector{
		s: s, refreshAge: collectionRefreshAge, deleteAge: collectionDeleteAge, every: s.passEvery,
		passHour: collectionEvery, skipWindow: fallbackSkipWindow, markerTTL: collectionMarkerTTL,
	}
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
// index keys the scan met (collectOrphans), and keeps for the next pass the bucket identity it read
// and each context it met and did not finish. A key that names no head fails the pass once its steps
// have run, but an orphan index key whose value names no head of its key is counted, logged and
// kept, and fails no pass.
func (c collector) pass(ctx context.Context) error {
	c.s.hooks.passEnters(ctx)
	defer c.s.hooks.passExits(ctx)
	p, err := c.scan(ctx)
	if err != nil {
		return err
	}
	_ = p.steps(ctx)
	_ = p.collectOrphans(ctx)
	c.s.collections.keep(p.identity, p.unfinished())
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
// head the steps decide from, the bucket source's API prefix the second step's reads of
// ENVOY_NOTIFICATIONS found, under which the fourth step reads the head subject's records, and the
// head that holds the pass's collection record.
type collection struct {
	sid, cid string
	ckey     string
	scanned  time.Time
	keys     []collectedKey
	young    int
	digests  map[string]bool
	h        head
	prefix   string
	recorded *head
	state    collectionState
}

// collectionPass is one collection pass: the client its scan and its waits read on, the connection
// each step takes for one context, the bucket's identity the scan read, the contexts it met in the
// order it met them, by ckey those it did not take through the steps but the next pass meets again,
// the digests of the follower index keys the scan met under each ckey, the index keys it met whose
// ckey names no head, the keys it met that name no head, the orphan index keys whose value names no
// head of their key, and whether one of its waits timed out, after which it waits no more.
type collectionPass struct {
	c            collector
	scanConn     *bus.Client
	attempt      func() (*bus.Client, error)
	identity     string
	contexts     []*collection
	meetAgain    map[string]head
	indexed      map[string][]string
	orphans      []collectedKey
	unnamed      int
	unnamedIndex int
	timedOut     bool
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
// (passMemory). A read that answers "no message" ends either read only where scanEnded proves no
// message after it; otherwise the scan fails. h.sync and each generation key belong to no context.
// It reads each met context's keys (read), and creates the generation key of the bucket's current
// generation (generationKey).
func (c collector) scan(ctx context.Context) (*collectionPass, error) {
	s := c.s
	p := &collectionPass{c: c, scanConn: s.store, attempt: s.pinned, meetAgain: map[string]head{}, indexed: map[string][]string{}}
	if err := p.generationKey(ctx); err != nil && ctx.Err() == nil {
		s.logger.Warn("catch-up's collection pass did not create the generation key; the next pass reads it again", "error", err)
	}
	cutoff := s.now().Add(-c.refreshAge)
	status, err := p.scanConn.StreamStatus(ctx, contextRecordsStream, "")
	if err != nil {
		return nil, fmt.Errorf("read the sequences of %s: %w", contextRecordsStream, err)
	}
	p.identity = status.ID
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
	from := status.FirstSequence
	for from <= status.LastSequence {
		msg, err := p.scanConn.NextBySubject(ctx, contextRecordsStream, prefix+">", from)
		if errors.Is(err, bus.ErrNoMessage) {
			if err := scanEnded(ctx, p.scanConn, contextRecordsStream, prefix+">", from, status.LastSequence); err != nil {
				return nil, err
			}
			from = status.LastSequence + 1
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
		if _, generation := listenerwire.ParseCatchupGenerationKey(key); generation || key == native.ContextSyncKey || key == listenerwire.CatchupServedKey {
			continue
		}
		// A rate slot key (R3) is no context's key and lives for the bucket's life.
		if _, slot := parseRateSlotKey(key); slot {
			continue
		}
		// A session's read-fence key and slot record name no head; deleteSessionKeys removes them
		// with the session's last head.
		if token, _, _ := strings.Cut(key, "."); token == native.ContextReadFenceKeyToken || token == native.ContextSlotKeyToken {
			continue
		}
		h, ckey, ok := headKeyOf(msg.Subject)
		if !ok {
			indexed, digest, pattern, index := listenerwire.ParseCatchupIndexKey(key)
			if ckey, _, _ = strings.Cut(key, "."); index {
				ckey = indexed
			}
			if h, ok = named[ckey]; !ok {
				switch {
				case !index:
					p.unnamed++
				case s.now().Sub(msg.Time) > c.deleteAge:
					p.orphans = append(p.orphans, collectedKey{key: key, subject: msg.Subject, revision: msg.Sequence, at: msg.Time, kind: indexKind(pattern), digest: digest, data: msg.Data})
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
		msg, err := p.scanConn.NextBySubject(ctx, contextRecordsStream, heads, from)
		if errors.Is(err, bus.ErrNoMessage) {
			if err := scanEnded(ctx, p.scanConn, contextRecordsStream, heads, from, status.LastSequence); err != nil {
				return nil, err
			}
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
		if value, creation, err := decodeHeadValue(msg.Data); err == nil && collected(value, creation) {
			meet(h, ckey)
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
		a, err := p.read(ctx, h.sid, h.cid)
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
	a, err := p.read(ctx, sid, cid)
	if err != nil {
		return nil, err
	}
	p.contexts = []*collection{a}
	return p, nil
}

// Reading subject names instead of revisions keeps a head identifiable when a concurrent update
// replaces its sole stored message between pages.
func (c collector) headKeys(ctx context.Context, conn *bus.Client) (map[string]head, error) {
	filter := keyPrefix() + native.ContextHeadKeyToken + ".*.*"
	status, err := conn.StreamStatus(ctx, contextRecordsStream, filter)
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

// read reads at the leader on the scan's client the keys of the context cid of session sid: each key
// under its <ckey> and each of its pattern index keys, by the listing of w.<ckey>.>, and the follower
// index key of each digest that one of its texts or a follower index key the scan met under its ckey
// names, each by its own subject (readKey), never by a listing of f.*.<ckey>. It keeps the keys older
// than refreshAge, with their revisions and stored times, and counts the rest, among them a follower
// index key the leader's index lists whose two reads answer "no message", since it may hold a value.
// A listing's read that answers "no message" ends the keys only where scanEnded proves no key after
// it; otherwise the read fails.
func (p *collectionPass) read(ctx context.Context, sid, cid string) (*collection, error) {
	ckey, err := native.ContextCkey(sid, cid)
	if err != nil {
		return nil, err
	}
	now := p.c.s.now()
	a := &collection{sid: sid, cid: cid, ckey: ckey, scanned: now, digests: map[string]bool{}}
	last, err := p.c.s.bucketLast(ctx, p.scanConn)
	if err != nil {
		return nil, err
	}
	for _, filter := range []string{ckey + ".>", listenerwire.CatchupPatternIndexKeyToken + "." + ckey + ".>"} {
		if err := p.readListed(ctx, a, filter, last, now); err != nil {
			return nil, err
		}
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

// readListed reads at the leader on the scan's client each key of a under filter, its <ckey>.> or
// w.<ckey>.>, through the bucket's last sequence last, as read keeps and counts them, and adds the
// digest of each text it finds to a's known digests.
func (p *collectionPass) readListed(ctx context.Context, a *collection, filter string, last uint64, now time.Time) error {
	prefix := keyPrefix()
	for from := uint64(1); from <= last; {
		msg, err := p.scanConn.NextBySubject(ctx, contextRecordsStream, prefix+filter, from)
		if errors.Is(err, bus.ErrNoMessage) {
			if err := scanEnded(ctx, p.scanConn, contextRecordsStream, prefix+filter, from, last); err != nil {
				return fmt.Errorf("read the keys of %s.%s: %w", a.sid, a.cid, err)
			}
			return nil
		}
		if err != nil {
			return fmt.Errorf("read the keys of %s.%s from %d: %w", a.sid, a.cid, from, err)
		}
		if msg.Sequence > last {
			return nil
		}
		from = msg.Sequence + 1
		if markerMessage(msg) {
			continue
		}
		k, ok := contextKeyOf(a.sid, a.cid, strings.TrimPrefix(msg.Subject, prefix), msg)
		if ok && k.kind == native.ContextTopicKeyToken {
			a.digests[k.digest] = true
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
		attempt, cancel := context.WithTimeout(ctx, recordAttemptWait)
		defer cancel()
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
// prove stays met for the third step; a failed read, or a bucket identity other than the scan's,
// leaves the context to the next pass.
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
		if err != nil {
			return err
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
// attempt of its own; once that sync has landed, the second step's reads prove each joined head
// written before it. A sync that does not land within landing_wait leaves them to the next pass, and
// the pass waits no more.
func (p *collectionPass) fallback(ctx context.Context) error {
	var unproved []*collection
	for _, a := range p.contexts {
		if a.state == collectionMet {
			unproved = append(unproved, a)
		}
	}
	if len(unproved) == 0 {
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
	now := p.c.s.now()
	var joined []*collection
	for _, a := range unproved {
		join := p.holdsOldKey(a)
		if !join {
			due, err := p.headDue(ctx, conn, a, now)
			if err != nil {
				return leaveAll(unproved, err)
			}
			join = due
		}
		if join {
			joined = append(joined, a)
		}
	}
	if len(joined) == 0 {
		return nil
	}
	landed, err := p.c.s.fallbackSync(ctx, conn, p.c.skipWindow)
	if err != nil {
		return leaveAll(joined, err)
	}
	if !landed {
		p.timedOut = true
		return leaveAll(joined, fmt.Errorf("%w: the fallback sync did not land", errLandingWait))
	}
	var left []error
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

// headDue reports whether a's head may go, decided from the head in force: a creation record once
// its revision is older than deleteAge or once it carries collect, and a retirement once it took
// effect more than deleteAge ago (retirementPassed).
func (p *collectionPass) headDue(ctx context.Context, conn *bus.Client, a *collection, now time.Time) (bool, error) {
	switch {
	case a.h.creation != nil:
		return a.h.creation.Collect != nil || now.Sub(a.h.at) > p.c.deleteAge, nil
	case a.h.value != nil && a.h.value.Status == listenerwire.CatchupStatusRetired:
		return p.retirementPassed(ctx, conn, a, now)
	}
	return false, nil
}

// collect is step 4: for each proved context, one attempt reads again the bucket's identity, the head
// key, and the revision and stored time of each key the scan found older than deleteAge, and decides
// from those reads alone. A head newer than the one proved is proved by its own record or by the last
// sourced revision, else the context is left. Each needed key the scan found older than refreshAge
// is stored again (storeKeyAgain) only while the head holds the revision decided from, and the index
// keys of each topic the head needs them for are stored where they hold no value, another value or
// one older than refreshAge (storeIndexKeys); each unneeded key whose revision is the scan's and
// whose stored time read again is older than deleteAge is chosen, an index key among them. It writes
// the collection record, conditional on the head's revision, as a settling write, and deletes the
// chosen keys, each conditional on the revision it read again, before the fifth step deletes the
// head. A refused record, a bucket identity other than the scan's or a connection that ends leaves
// the context.
func (p *collectionPass) collect(ctx context.Context) error {
	var left []error
	for _, a := range p.contexts {
		if a.state != collectionProved {
			continue
		}
		if err := p.collectOne(ctx, a); err != nil {
			left = append(left, p.leave(a, "collecting its keys", err))
		}
	}
	return errors.Join(left...)
}

func (p *collectionPass) collectOne(ctx context.Context, a *collection) error {
	s := p.c.s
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
	h, err := s.readHead(ctx, conn, a.sid, a.cid)
	if err != nil {
		return err
	}
	if h.revision != a.h.revision {
		landed, err := p.landedByReads(ctx, conn, h, bucket)
		if err != nil {
			return err
		}
		if !landed {
			return fmt.Errorf("the head read again at %d, after the proved %d, has not landed", h.revision, a.h.revision)
		}
	}
	a.h = h
	now := s.now()
	needed, indexed, storeAgain, headNeeded, err := p.needs(ctx, conn, a, now)
	if err != nil {
		return err
	}
	if storeAgain {
		for _, digest := range indexed {
			if err := p.storeIndexKeys(ctx, conn, a, digest, h); err != nil {
				return fmt.Errorf("store the index keys of the topic %s: %w", digest, err)
			}
		}
	}
	var chosen []collectedKey
	kept := 0
	for _, k := range a.keys {
		if needed(k) {
			kept++
			if !storeAgain || indexKey(k) {
				continue
			}
			if err := p.storeKeyAgain(ctx, conn, a, k, h); err != nil {
				return fmt.Errorf("store again the needed key %s: %w", k.key, err)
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
	dropHead := !headNeeded && a.young == 0 && kept == 0 && (h.creation != nil && (h.creation.Collect != nil || now.Sub(h.at) > p.c.deleteAge) || h.value != nil)
	keys := uint64(len(chosen))
	if dropHead {
		keys++
	}
	if keys == 0 {
		a.state = collectionDone
		return nil
	}
	recorded, err := p.record(ctx, conn, h, keys)
	if err != nil {
		return err
	}
	deleted := 0
	for _, k := range chosen {
		gone, err := p.deleteKey(ctx, conn, k)
		if err != nil {
			return err
		}
		if gone {
			deleted++
		}
	}
	s.logger.Info("catch-up collected a context's keys", "session", a.sid, "context", a.cid, "keys", deleted)
	a.state = collectionDone
	if dropHead {
		a.recorded, a.state = &recorded, collectionRecorded
	}
	return nil
}

// storeKeyAgain stores again k, a key of a that its head h needs, while the head key, read at the
// leader, still holds h's revision, the one the step decided from: the bytes a read of the key at
// the leader finds, conditional on the revision that read finds, on the key's own subject
// (bus.Client.PublishIfLastSubjectSequence), with contextHeadHeader naming the head key's subject
// and no expectation of the head, since a key under <ckey> names its head only in its stored
// headers. A key that holds no value, or one no older than refreshAge, is left. A head at another
// revision, and a store refused or unacknowledged, end the attempt on the context, and the next
// pass starts it again at the first step.
func (p *collectionPass) storeKeyAgain(ctx context.Context, conn *bus.Client, a *collection, k collectedKey, h head) error {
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
	s.hooks.bucketWrites(ctx, k.subject)
	attempt, cancel := context.WithTimeout(ctx, recordAttemptWait)
	defer cancel()
	write := bus.SubjectWrite{Subject: k.subject, Header: map[string][]string{contextHeadHeader: {headKey}}, Data: msg.Data}
	if _, err := conn.PublishIfLastSubjectSequence(attempt, contextRecordsStream, write, "", msg.Sequence); err != nil {
		return err
	}
	s.hooks.bucketStored(ctx, k.subject)
	return nil
}

// storeIndexKeys stores the index keys of the topic whose digest is digest, which a's head h needs
// them for: its follower index key and, where the context's text of the topic holds a * token, its
// pattern index key, each built from the head key's sid and ctx, a pattern value with the text's
// topic too, never copied from what the key holds. A key that holds the built value and is no older
// than refreshAge is left; one that holds another value is stored at once, however young; an older
// one is stored again; and one that holds no value is stored only once R1's two reads (readKey) find
// its subject unlisted or holding a marker, a listed key whose reads both answer "no message" being
// left to a later pass. Each store is one put fenced on h's revision (storeAgain), so a head moved
// since the step's read stores nothing and ends the attempt on the context. A text that holds no
// value builds no pattern index key.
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
	textKey, err := native.ContextTopicKey(a.sid, a.cid, digest)
	if err != nil {
		return err
	}
	text, read, err := s.readKey(ctx, conn, contextRecordsStream, keyPrefix()+textKey, ReadMissKey)
	switch {
	case errors.Is(err, errReadMissPersisting):
	case err != nil:
		return fmt.Errorf("read the text %s: %w", textKey, err)
	case read == keyFound && textHolds(text.Data, digest):
		topic, err := listenerwire.DecodeCatchupTopicText(text.Data)
		if err != nil {
			return err
		}
		built, err := topicKeys(a.sid, a.cid, topic)
		if err != nil {
			return err
		}
		keys = built[1:]
	}
	for _, k := range keys {
		msg, read, err := s.readKey(ctx, conn, contextRecordsStream, k.subject, ReadMissKey)
		switch {
		case errors.Is(err, errReadMissPersisting):
			continue
		case err != nil:
			return fmt.Errorf("read the index key %s: %w", k.subject, err)
		case read == keyFound && bytes.Equal(msg.Data, k.value) && s.now().Sub(msg.Time) <= p.c.refreshAge:
			continue
		}
		if err := s.storeAgain(ctx, conn, a.sid, a.cid, strings.TrimPrefix(k.subject, keyPrefix()), k.value, h.revision); err != nil {
			return err
		}
	}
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
// index keys it needs, whether the step stores a needed key again, and whether the head needs its
// head key. A head with no value names no key: a creation record's change was abandoned or has not
// committed, and a marker or no message holds no commit. A retirement older than deleteAge needs
// nothing, and a younger one keeps what it needs but stores none of it again, so a retired context's
// keys age from the retirement on. Any other head needs its authority parts, the texts of its
// follows and of its registration's accepted set, the index keys of its follows, never of its
// accepted set, and the texts and index keys of the topics that a commit of the last deleteAge
// touched, which are read only where a text or an index key the scan found is not needed otherwise.
// The digests of the head's follows and of those commits' topics join a's known digests.
func (p *collectionPass) needs(ctx context.Context, conn *bus.Client, a *collection, now time.Time) (needed func(collectedKey) bool, indexed []string, storeAgain, headNeeded bool, err error) {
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
		passed, err := p.retirementPassed(ctx, conn, a, now)
		if err != nil {
			return nil, nil, false, true, err
		}
		if passed {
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
	indexNeeded := func(digest string) bool { return followed[digest] || touched[digest] }
	for digest := range followed {
		indexed = append(indexed, digest)
	}
	for digest := range touched {
		if !followed[digest] {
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

// retirementDating is what a pass dates the retirement in force by: the stored time of its record on
// the head subject, zero where the pass found none; whether the pass proved that record gone, by a
// later record of the head subject at or above the retirement's revision; the stored time of the
// head key's own last message in the bucket; ENVOY_NOTIFICATIONS's first sequence; and
// restored_through of its latest restore, 0 when it has no recovery record.
type retirementDating struct {
	record          time.Time
	gone            bool
	headWritten     time.Time
	firstSeq        uint64
	restoredThrough uint64
}

// passed reports whether the retirement took effect more than deleteAge before now: by its record
// where the pass found it; else when the head key's own last message is older than deleteAge; or,
// once the record is proved gone, when the stream's first sequence is above restored_through + 1, so
// the latest restore's first sourced record has left by age. Otherwise the head waits.
func (d retirementDating) passed(now time.Time, deleteAge time.Duration) bool {
	switch {
	case !d.record.IsZero():
		return now.Sub(d.record) > deleteAge
	case now.Sub(d.headWritten) > deleteAge:
		return true
	}
	return d.gone && d.firstSeq > d.restoredThrough+1
}

// retirementPassed reports whether the retirement in force took effect more than deleteAge ago
// (retirementDating). A read that answers "no message" ends its search only where recordsEnded
// proves no record after it; otherwise neither reading dates the retirement, and the head waits for
// a later pass. It searches the head subject for the retirement's record from the
// registration's pair mapped through ENVOY_NOTIFICATIONS's recovery chain, as the resolver's fourth
// row maps it, or from sequence 1 when the chain does not reach the pair's registration_stream. A
// collection record repeats the retirement and dates nothing; it, or any record at or above the
// retirement's revision met first, proves the retirement's own record gone.
func (p *collectionPass) retirementPassed(ctx context.Context, conn *bus.Client, a *collection, now time.Time) (bool, error) {
	notifications, err := conn.StreamStatus(ctx, bus.Stream, "")
	if err != nil {
		return false, fmt.Errorf("read the state of %s: %w", bus.Stream, err)
	}
	chain, err := listenerwire.DecodeRecoveryChain(bus.Stream, notifications.ID, notifications.Metadata)
	if err != nil {
		return false, fmt.Errorf("read the recovery records of %s: %w", bus.Stream, err)
	}
	d := retirementDating{headWritten: a.h.at, firstSeq: notifications.FirstSequence}
	if restore, ok := chain.Restore(); ok {
		d.restoredThrough = restore.RestoredThrough
	}
	_, subject, err := headSubjects(a.sid, a.cid)
	if err != nil {
		return false, err
	}
	retired := contextstate.Revision(a.h.value.Change.Identity, a.h.revision)
	for from := retirementSearchStart(chain, a.h.value.Registration); ; {
		record, found, err := p.c.s.nextRecord(ctx, conn, subject, from, sourcePrefix(notifications.Sources))
		if err != nil {
			return false, err
		}
		if !found {
			if err := recordsEnded(ctx, conn, notifications, subject, from); err != nil {
				return false, err
			}
			break
		}
		from = record.seq + 1
		if record.change() == a.h.change() && record.value.Collect == nil {
			d.record = record.at
			break
		}
		if record.revision >= retired {
			// The retirement's own record, at its revision, comes before every record above it.
			d.gone = true
			break
		}
	}
	return d.passed(now, p.c.deleteAge), nil
}

// recordsEnded proves that subject holds no message from from through the last sequence of
// notifications, ENVOY_NOTIFICATIONS's state read before the search, for a search whose read from
// from answered "no message", which a load error and a leader that lost its quorum answer too
// (scanEnded). The stream's identity, read after that proof, must still be notifications's, since a
// restore between gives its sequences to another stream. Any other answer proves nothing.
func recordsEnded(ctx context.Context, conn *bus.Client, notifications bus.StreamStatus, subject string, from uint64) error {
	if err := scanEnded(ctx, conn, bus.Stream, subject, from, notifications.LastSequence); err != nil {
		return fmt.Errorf("the search for the retirement's record: %w", err)
	}
	after, err := conn.StreamStatus(ctx, bus.Stream, "")
	if err != nil {
		return fmt.Errorf("read the state of %s after %s read as none from %d: %w", bus.Stream, subject, from, err)
	}
	if after.ID != notifications.ID {
		return fmt.Errorf("%s read as none from %d under %s, after its search began under %s", subject, from, after.ID, notifications.ID)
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

// touched adds to keep each topic a commit of the last deleteAge touched, read from the head
// subject's records at the leader of ENVOY_NOTIFICATIONS up to its last record, read first: a read
// that answers "no message" below that record fails, since "no message" proves no record absent.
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
		msg, err := conn.NextBySubject(ctx, bus.Stream, subject, from)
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
				keep[topic.Digest] = true
			}
		}
	}
	return nil
}

// record writes the collection record of keys keys over h, conditional on h's revision, as a settling
// write, and answers the head that holds it. A head value keeps every member, lost included; a head
// with no value takes a creation record with collect. A write that came first is errHeadMoved.
func (p *collectionPass) record(ctx context.Context, conn *bus.Client, h head, keys uint64) (head, error) {
	recorded := h
	collect := &listenerwire.CatchupHeadCollect{Keys: keys}
	var err error
	if h.value != nil {
		value := h.kept()
		value.Collect = collect
		recorded.revision, err = p.c.s.writeHead(ctx, conn, h, value, writeSettling)
		recorded.value = &value
	} else {
		creation := listenerwire.CatchupContextCreation{Create: true, Collect: collect}
		recorded.revision, err = p.c.writeCreation(ctx, conn, h, creation)
		recorded.creation, recorded.marker = &creation, false
	}
	return recorded, err
}

// deleteKey deletes k by a deletion marker conditional on k's revision, and reports whether the
// key's value is gone. A delete whose acknowledgement does not come within recordAttemptWait is
// resolved by reading the key at the leader (readKey): still at that revision, it is sent again; at
// a later one, a marker or a later write landed; a key the leader's index no longer lists is gone.
func (p *collectionPass) deleteKey(ctx context.Context, conn *bus.Client, k collectedKey) (bool, error) {
	for {
		attempt, cancel := context.WithTimeout(ctx, recordAttemptWait)
		_, err := conn.PublishIfLastSubjectSequence(attempt, contextRecordsStream, bus.SubjectWrite{Subject: k.subject, Header: p.c.markerHeader()}, "", k.revision)
		cancel()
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
		var sid, cid string
		if k.kind == listenerwire.CatchupPatternIndexKeyToken {
			sid, cid, _, err = listenerwire.DecodeCatchupPatternIndex(k.key, k.data)
		} else {
			sid, cid, err = listenerwire.DecodeCatchupFollowerIndex(k.key, k.data)
		}
		if err != nil {
			p.unnamedIndex++
			p.c.s.logger.Warn("catch-up's collection pass leaves an index key whose value names no head of its key", "key", k.key, "error", err)
			continue
		}
		absent, err := p.confirmOrphanHead(ctx, conn, sid, cid)
		if err != nil {
			p.c.s.logger.Warn("catch-up's collection pass leaves an orphan index key to the next pass", "key", k.key, "error", err)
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
		if a.state == collectionRecorded {
			due = append(due, a)
			last = max(last, a.recorded.revision)
		}
	}
	if len(due) == 0 {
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

// removeHead deletes a's head key on an attempt of its own, as a settling write. It reads the
// bucket's identity, then every key of the context and each key's last message (emptyPrefix), then
// the head key, all at the leader, and writes the marker conditional on the collection record's
// revision R alone, only when no key holds a value and the head key still holds that record at R. A
// write of any other key between those reads and the marker refuses nothing. A key that holds a
// value or a moved head keeps the head key for a later pass. A refused marker starts again from new
// reads, never from the earlier ones; an unacknowledged one is resolved by reading the head key.
// Once the head key holds a marker, the session's read-fence key and slot record go where no other
// head of the session holds a value (deleteSessionKeys).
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
		attempt, cancel := context.WithTimeout(ctx, recordAttemptWait)
		_, err = conn.PublishIfLastSubjectSequence(attempt, contextRecordsStream, bus.SubjectWrite{Subject: key, Header: p.c.markerHeader()}, "", a.recorded.revision)
		cancel()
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
// record (native.ContextSlotKey) once the session holds no head: it lists the session's head keys
// at the leader and reads each one's last message, and only while none holds a value or a creation
// record does it read each of the two keys and delete it, conditional on its revision (deleteKey).
// A listed head key whose read answers "no message" keeps both, since the read proves no absence.
func (p *collectionPass) deleteSessionKeys(ctx context.Context, conn *bus.Client, sid string) error {
	fence, err := native.ContextReadFenceKey(sid)
	if err != nil {
		return err
	}
	slot, err := native.ContextSlotKey(sid)
	if err != nil {
		return err
	}
	heads, err := conn.StreamStatus(ctx, contextRecordsStream, keyPrefix()+native.ContextHeadKeyToken+"."+sid+".*")
	if err != nil {
		return fmt.Errorf("read the head keys of %s: %w", sid, err)
	}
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
	}
	for _, key := range []string{fence, slot} {
		subject := keyPrefix() + key
		msg, err := conn.LastBySubject(ctx, contextRecordsStream, subject)
		switch {
		case errors.Is(err, bus.ErrNoMessage):
			continue
		case err != nil:
			return fmt.Errorf("read the key %s: %w", key, err)
		case markerMessage(msg):
			continue
		}
		if _, err := p.deleteKey(ctx, conn, collectedKey{key: key, subject: subject, revision: msg.Sequence}); err != nil {
			return err
		}
	}
	return nil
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
	attempt, cancel := context.WithTimeout(ctx, recordAttemptWait)
	defer cancel()
	revision, err := conn.UpdateKey(attempt, native.ContextRecordsBucket, key, body, h.revision)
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
