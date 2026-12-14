package catchup

import (
	"context"
	"errors"
	"fmt"
	"strconv"
	"strings"
	"time"

	"github.com/sjawhar/envoy/internal/bus"
	"github.com/sjawhar/envoy/internal/softlimit"
	"github.com/sjawhar/envoy/listenerwire"
	"github.com/sjawhar/envoy/listenerwire/native"
)

// Collection keeps envoy_context_records bounded whether or not any partition owner runs: each
// replica runs a pass at least once an hour. A pass stores again each needed key other than a head
// key once it is older than 48 hours, so a change, which stores again each key older than 24 hours
// before it commits, never relies on a key the collector can take at 72 hours. It collects a
// context's keys that nothing needs once they are older than 72 hours, in four steps whose order is
// the safety argument: the keys' revisions, then the head in force, then a collection record
// conditional on the head's revision, which refuses every commit prepared before it, then each
// delete conditional on the revision step 1 read, the head key last. A delete is a marker with
// Nats-TTL, so the marker itself leaves within the deletion age.
//
// The head key is the only key that names the context of the keys beside it, so its deletion takes
// the collector's side of the fence of fence.go: an append conditional on the bucket stream's last
// sequence, read before a read at the leader finds no key of the context holding a value.

const (
	collectionEvery      = time.Hour
	collectionRefreshAge = 48 * time.Hour
	collectionDeleteAge  = 72 * time.Hour
	collectionMarkerTTL  = "72h"
	// messageTTLHeader is a message's own time to live in a stream that allows one (nats-server
	// v2.15.1 stream.go, JSMessageTTL).
	messageTTLHeader = "Nats-TTL"
)

// collector is one replica's collection, with the ages it judges keys by.
type collector struct {
	s          *Service
	refreshAge time.Duration
	deleteAge  time.Duration
	every      time.Duration
	markerTTL  string
}

// collector is the replica's collection at the ages of R7.
func (s *Service) collector() collector {
	return collector{s: s, refreshAge: collectionRefreshAge, deleteAge: collectionDeleteAge, every: collectionEvery, markerTTL: collectionMarkerTTL}
}

// runCollection runs a collection pass at once and then once every hour until ctx ends, when it
// returns nil. A pass that fails is logged; the next starts again from the bucket's first key.
func (s *Service) runCollection(ctx context.Context) error {
	return s.collector().run(ctx)
}

// collectContext collects the context whose head the caller read as h. force says the caller found
// that the stream no longer holds the record of h's retirement, so that retirement counts as older
// than the deletion age while the head in force is still that retirement.
func (s *Service) collectContext(ctx context.Context, h head, force bool) error {
	return s.collector().context(ctx, h, force)
}

func (c collector) run(ctx context.Context) error {
	ticker := time.NewTicker(c.every)
	defer ticker.Stop()
	for {
		if err := c.pass(ctx); err != nil && ctx.Err() == nil {
			c.s.logger.Warn("catch-up's collection pass ended early; the next pass starts again from the bucket's first key", "error", err)
		}
		select {
		case <-ctx.Done():
			return nil
		case <-ticker.C:
		}
	}
}

// pass reads the bucket's stream at its leader from its first sequence through the messages stored
// more than refreshAge ago, and collects each context one of them belongs to.
func (c collector) pass(ctx context.Context) error {
	cutoff := c.s.now().Add(-c.refreshAge)
	status, err := c.s.store.StreamStatus(ctx, contextRecordsStream, "")
	if err != nil {
		return fmt.Errorf("read the sequences of %s: %w", contextRecordsStream, err)
	}
	named, err := c.headKeys(ctx)
	if err != nil {
		return err
	}
	prefix := keyPrefix()
	due := map[string]head{}
	var order []string
	unnamed := 0
	var firstErr error
	for from := status.FirstSequence; from <= status.LastSequence; {
		msg, err := c.s.store.NextBySubject(ctx, contextRecordsStream, prefix+">", from)
		if errors.Is(err, bus.ErrNoMessage) {
			break
		}
		if err != nil {
			return fmt.Errorf("read %s from %d: %w", contextRecordsStream, from, err)
		}
		if msg.Sequence > status.LastSequence || !msg.Time.Before(cutoff) {
			break
		}
		from = msg.Sequence + 1
		if markerMessage(msg) {
			continue
		}
		h, ckey, ok := headKeyOf(msg.Subject)
		if !ok {
			key := strings.TrimPrefix(msg.Subject, prefix)
			if key == native.ContextSyncKey {
				continue
			}
			ckey, _, _ = strings.Cut(key, ".")
			if h, ok = named[ckey]; !ok {
				unnamed++
				continue
			}
		}
		if _, seen := due[ckey]; !seen {
			due[ckey] = h
			order = append(order, ckey)
		}
	}
	if unnamed > 0 {
		firstErr = fmt.Errorf("%d context-record keys have no identifiable head", unnamed)
	}
	for _, ckey := range order {
		h := due[ckey]
		if err := c.context(ctx, h, false); err != nil {
			if ctx.Err() != nil || errors.Is(err, errLandingWait) {
				return err
			}
			if firstErr == nil {
				firstErr = err
			}
			c.s.logger.Warn("catch-up's collection pass passed over a context it could not collect", "session", h.sid, "context", h.cid, "error", err)
		}
	}
	return firstErr
}

// Reading subject names instead of revisions keeps a head identifiable when a concurrent update
// replaces its sole stored message between pages.
func (c collector) headKeys(ctx context.Context) (map[string]head, error) {
	filter := keyPrefix() + native.ContextHeadKeyToken + ".*.*"
	status, err := c.s.store.StreamStatus(ctx, contextRecordsStream, filter)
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

// context collects the context of h in its four steps. A collection record that another write
// came before ends the attempt with no delete, and so does a head key that a refresh found deleted.
func (c collector) context(ctx context.Context, h head, force bool) error {
	a, err := c.read(ctx, h)
	if err != nil {
		return err
	}
	if err := a.prepare(ctx, force); err != nil {
		if isCollectionConflict(err) {
			return nil
		}
		return err
	}
	if err := a.commit(ctx); err != nil {
		if isCollectionConflict(err) {
			return nil
		}
		return err
	}
	return a.remove(ctx)
}

// isCollectionConflict reports whether a collection record lost to another write of its head key.
func isCollectionConflict(err error) bool {
	return errors.Is(err, errHeadMoved)
}

// collectedKey is one key step 1 read: its key and subject, the revision and time it holds, and
// what the key is.
type collectedKey struct {
	key      string
	subject  string
	revision uint64
	at       time.Time
	kind     string
	digest   string
	part     uint64
}

// collection is one attempt on one context: what step 1 read, the head step 2 decided from, the
// keys it chose, and the head that holds its collection record. keys are the keys step 1 found
// older than refreshAge and fresh those no older; young counts every value no older than
// refreshAge, a key of no known form included, each of which keeps the head key unless the
// retirement in force has passed.
type collection struct {
	c            collector
	sid, cid     string
	now          time.Time
	deleteBefore time.Time
	callerChange string
	keys         []collectedKey
	fresh        []collectedKey
	young        int
	headKey      *collectedKey
	h            head
	chosen       []collectedKey
	dropHead     bool
	recorded     *head
}

// read is step 1: it reads at the leader each key of h's context and the head key's revision.
func (c collector) read(ctx context.Context, h head) (*collection, error) {
	ckey, err := native.ContextCkey(h.sid, h.cid)
	if err != nil {
		return nil, err
	}
	now := c.s.now()
	a := &collection{c: c, sid: h.sid, cid: h.cid, now: now, deleteBefore: now.Add(-c.deleteAge), callerChange: h.change()}
	prefix := keyPrefix()
	last, err := c.s.bucketLast(ctx)
	if err != nil {
		return nil, err
	}
	for from := uint64(1); from <= last; {
		msg, err := c.s.store.NextBySubject(ctx, contextRecordsStream, prefix+ckey+".>", from)
		if errors.Is(err, bus.ErrNoMessage) {
			break
		}
		if err != nil {
			return nil, fmt.Errorf("read the keys of %s.%s from %d: %w", h.sid, h.cid, from, err)
		}
		if msg.Sequence > last {
			break
		}
		from = msg.Sequence + 1
		if markerMessage(msg) {
			continue
		}
		k, known := contextKeyOf(h.sid, h.cid, strings.TrimPrefix(msg.Subject, prefix), msg)
		if a.now.Sub(msg.Time) <= c.refreshAge {
			a.young++
			if known {
				a.fresh = append(a.fresh, k)
			}
			continue
		}
		if known {
			a.keys = append(a.keys, k)
		}
	}
	key, err := native.ContextHeadKey(h.sid, h.cid)
	if err != nil {
		return nil, err
	}
	msg, err := c.s.store.LastBySubject(ctx, contextRecordsStream, prefix+key)
	switch {
	case errors.Is(err, bus.ErrNoMessage):
	case err != nil:
		return nil, fmt.Errorf("read the head key %s: %w", key, err)
	case !markerMessage(msg):
		a.headKey = &collectedKey{key: key, subject: msg.Subject, revision: msg.Sequence, at: msg.Time, kind: native.ContextHeadKeyToken}
	}
	return a, nil
}

// prepare is step 2: it reads the head key at the leader, waits for its landing, confirms an
// unconfirmed registration, and decides from that head which keys step 1 read are needed. A
// retirement that took effect more than deleteAge ago needs none, and every key goes, whatever
// its own age, the head key last. Otherwise it stores again each needed key still older than
// refreshAge by the fenced store (storeFenced), chooses each unneeded one older than deleteAge,
// and drops the head key only when it too is older than deleteAge and no key is left. A head key
// that a refresh finds deleted is errHeadMoved.
func (a *collection) prepare(ctx context.Context, force bool) error {
	s := a.c.s
	for {
		h, err := s.readHead(ctx, a.sid, a.cid)
		if err != nil {
			return err
		}
		landed, err := s.awaitLanding(ctx, h)
		if err != nil {
			return err
		}
		if landed.stale {
			continue
		}
		if h.registered() && !h.confirmed() {
			if _, err := s.confirm(ctx, h, landed); err != nil && !errors.Is(err, errHeadMoved) {
				return err
			}
			continue
		}
		a.h = h
		break
	}
	a.now = s.now()
	needed, headNeeded, passed, err := a.needs(ctx, force)
	if err != nil {
		return err
	}
	a.chosen = nil
	headRead := a.headKey != nil && a.headKey.revision == a.h.revision
	if passed {
		a.chosen = append(append(a.chosen, a.keys...), a.fresh...)
		a.dropHead = headRead
		return nil
	}
	for _, k := range a.keys {
		switch {
		case needed(k):
			if err := s.storeFenced(ctx, a.sid, a.cid, k.key, nil, a.c.refreshAge); err != nil {
				if errors.Is(err, errNoLiveHead) {
					return errHeadMoved
				}
				return fmt.Errorf("refresh needed context key %s: %w", k.key, err)
			}
		case k.at.Before(a.deleteBefore):
			a.chosen = append(a.chosen, k)
		}
	}
	a.dropHead = !headNeeded && headRead && a.headKey.at.Before(a.deleteBefore) && a.young == 0 && len(a.chosen) == len(a.keys)
	return nil
}

// needs is which of the context's keys the head in force needs, whether it needs its head key,
// and whether the retirement in force took effect more than deleteAge ago, which needs nothing. A
// head with no value names no key: a creation record's change was abandoned or has not committed,
// and a marker or no message holds no commit. Any other head needs its authority parts, the texts
// of its follows and of its registration's accepted set, and the texts that a commit of the last
// deleteAge touched.
func (a *collection) needs(ctx context.Context, force bool) (func(collectedKey) bool, bool, bool, error) {
	none := func(collectedKey) bool { return false }
	v := a.h.value
	if v == nil {
		return none, a.h.creation == nil, false, nil
	}
	if v.Status == listenerwire.CatchupStatusRetired {
		passed, err := a.retirementPassed(ctx, force)
		if err != nil {
			return nil, true, false, err
		}
		if passed {
			return none, false, true, nil
		}
	}
	keep := map[string]bool{}
	for _, digest := range v.Follows {
		keep[digest] = true
	}
	for _, digest := range v.Registration.Accepted {
		keep[digest] = true
	}
	for _, k := range a.keys {
		if k.kind == native.ContextTopicKeyToken && !keep[k.digest] {
			if err := a.touched(ctx, keep); err != nil {
				return nil, true, false, err
			}
			break
		}
	}
	return func(k collectedKey) bool {
		switch k.kind {
		case native.ContextTopicKeyToken:
			return keep[k.digest]
		case native.ContextAuthorityKeyToken:
			return k.part < v.Parts
		}
		return false
	}, true, false, nil
}

// retirementPassed reports whether the retirement in force took effect more than deleteAge ago: its
// first record that is no collection record was stored before then, or the stream no longer holds
// it, as the caller of a forced collection found for the same retirement.
func (a *collection) retirementPassed(ctx context.Context, force bool) (bool, error) {
	if force && a.callerChange != "" && a.h.change() == a.callerChange {
		return true, nil
	}
	_, subject, err := headSubjects(a.sid, a.cid)
	if err != nil {
		return false, err
	}
	for from := recordSearchStart(a.h); ; {
		record, found, err := a.c.s.nextRecord(ctx, subject, from)
		if err != nil {
			return false, err
		}
		if !found {
			return true, nil
		}
		from = record.seq + 1
		if record.change() == a.h.change() && record.value.Collect == nil {
			return a.now.Sub(record.at) > a.c.deleteAge, nil
		}
	}
}

// touched adds to keep each topic a commit of the last deleteAge touched, read from the head
// subject's records at the leader of ENVOY_NOTIFICATIONS. A record that repeats the change before
// it, a confirmation or a collection record took no effect as a change.
func (a *collection) touched(ctx context.Context, keep map[string]bool) error {
	_, subject, err := headSubjects(a.sid, a.cid)
	if err != nil {
		return err
	}
	previous := ""
	for from := uint64(1); ; {
		r, found, err := a.c.s.nextRecord(ctx, subject, from)
		if err != nil || !found {
			return err
		}
		from = r.seq + 1
		if r.value == nil {
			previous = ""
			continue
		}
		v := r.value
		confirmation := v.Change.Kind == listenerwire.CatchupChangeRegistration && v.Registration.Seq != nil
		commit := v.Change.ID != previous && v.Collect == nil && !confirmation
		previous = v.Change.ID
		if commit && a.now.Sub(r.at) <= a.c.deleteAge {
			for _, topic := range v.Change.Topics {
				keep[topic.T] = true
			}
		}
	}
}

// commit is step 3: it writes the collection record, conditional on the revision step 2 read, as a
// settling write. A head value keeps every member, lost included, and counts the keys about to go;
// a head with no value takes a creation record with collect. Nothing chosen writes nothing.
func (a *collection) commit(ctx context.Context) error {
	keys := uint64(len(a.chosen))
	if a.dropHead {
		keys++
	}
	if keys == 0 {
		return nil
	}
	recorded := a.h
	collect := &listenerwire.CatchupHeadCollect{Keys: keys}
	var err error
	if a.h.value != nil {
		value := *a.h.value
		value.Collect = collect
		recorded.revision, err = a.c.s.writeHead(ctx, a.h, value, softlimit.Settling, nil, 0)
		recorded.value = &value
	} else {
		creation := listenerwire.CatchupContextCreation{Create: true, Collect: collect}
		recorded.revision, err = a.c.writeCreation(ctx, a.h, creation)
		recorded.creation, recorded.marker = &creation, false
	}
	if err != nil {
		return err
	}
	a.recorded = &recorded
	return nil
}

// remove is step 4: each chosen key goes by a deletion marker conditional on the revision step 1
// read, and once every one of those deletes is resolved, the head key last, once its collection
// record has landed (removeHead). A refused delete is a key a later write has kept. Without a
// collection record of its own it deletes nothing.
func (a *collection) remove(ctx context.Context) error {
	if a.recorded == nil {
		return nil
	}
	deleted := 0
	for _, k := range a.chosen {
		gone, err := a.deleteKey(ctx, k)
		if err != nil {
			return err
		}
		if gone {
			deleted++
		}
	}
	headDeleted, err := a.removeHead(ctx)
	if err != nil {
		return err
	}
	a.c.s.logger.Info("catch-up collected a context's keys", "session", a.sid, "context", a.cid, "keys", deleted, "head", headDeleted)
	return nil
}

// deleteKey deletes k by a deletion marker conditional on the revision step 1 read, and reports
// whether the key's value is gone. A delete whose acknowledgement does not come within
// recordAttemptWait is resolved by reading the key at the leader: still at that revision, it is
// sent again; at a later one, a marker or a later write landed.
func (a *collection) deleteKey(ctx context.Context, k collectedKey) (bool, error) {
	for {
		attempt, cancel := context.WithTimeout(ctx, recordAttemptWait)
		_, err := a.c.s.store.PublishIfLastSubjectSequence(attempt, contextRecordsStream, bus.SubjectWrite{Subject: k.subject, Header: a.c.markerHeader()}, "", k.revision)
		cancel()
		switch {
		case err == nil:
			return true, nil
		case errors.Is(err, bus.ErrWrongLastSequence):
			return false, nil
		case !errors.Is(err, bus.ErrUnacknowledged):
			return false, fmt.Errorf("delete the key %s at %d: %w", k.key, k.revision, err)
		}
		msg, err := a.c.s.store.LastBySubject(ctx, contextRecordsStream, k.subject)
		switch {
		case errors.Is(err, bus.ErrNoMessage):
			return true, nil
		case err != nil:
			return false, fmt.Errorf("read back the delete of %s at %d: %w", k.key, k.revision, err)
		case msg.Sequence != k.revision:
			return markerMessage(msg), nil
		}
	}
}

// removeHead deletes the head key after its collection record has landed, as a settling write
// charged at the marker's record in ENVOY_NOTIFICATIONS, by the collector's side of the fence
// (fence.go). It reads the bucket stream's last sequence G with the context's keys, and each key's
// last message (emptyPrefix), then the head key, all at the leader, and appends the marker
// conditional on both G and the collection record's revision R only when no key holds a value and
// the head key still holds that record at R. A key that holds a value, a failed read or a moved
// head keeps the head key for a later pass. A refused append starts again from a new G and new
// reads, never from the earlier ones; an unacknowledged one is resolved by reading the head key.
func (a *collection) removeHead(ctx context.Context) (bool, error) {
	if !a.dropHead {
		return false, nil
	}
	landed, err := a.c.s.awaitLanding(ctx, *a.recorded)
	if err != nil || landed.stale {
		return false, err
	}
	key, err := native.ContextHeadKeySubject(a.sid, a.cid)
	if err != nil {
		return false, err
	}
	charge, err := a.c.markerCharge(a.sid, a.cid)
	if err != nil {
		return false, err
	}
	for {
		g, empty, err := a.emptyPrefix(ctx)
		if err != nil || !empty {
			return false, err
		}
		h, err := a.c.s.readHead(ctx, a.sid, a.cid)
		if err != nil || h.revision != a.recorded.revision {
			return false, err
		}
		write, err := a.c.s.admit(ctx, softlimit.Settling, charge)
		if err != nil {
			return false, err
		}
		attempt, cancel := context.WithTimeout(ctx, recordAttemptWait)
		_, err = a.c.s.store.PublishIfLastSubjectAndStreamSequence(attempt, contextRecordsStream, bus.SubjectWrite{Subject: key, Header: a.c.markerHeader()}, a.recorded.revision, g)
		cancel()
		settle(write, err)
		switch {
		case err == nil:
			return true, nil
		case errors.Is(err, bus.ErrWrongLastSequence):
			continue
		case !errors.Is(err, bus.ErrUnacknowledged):
			return false, fmt.Errorf("delete the head key %s at %d and the stream's last sequence %d: %w", key, a.recorded.revision, g, err)
		}
		h, err = a.c.s.readHead(ctx, a.sid, a.cid)
		if err != nil {
			return false, err
		}
		if h.revision != a.recorded.revision {
			return h.marker, nil
		}
	}
}

// emptyPrefix reads at the leader of the bucket's stream its last sequence G and every key under
// the context's <ckey>, in one answer (StreamStatus), then each key's last message, and reports G
// and whether no key holds a value: a delete or purge marker holds none, nor does a key whose
// marker has expired. One answer gives the last sequence and the keys the stream held at it, so
// the read covers every message through G, and a key stored after G moves G.
func (a *collection) emptyPrefix(ctx context.Context) (uint64, bool, error) {
	ckey, err := native.ContextCkey(a.sid, a.cid)
	if err != nil {
		return 0, false, err
	}
	status, err := a.c.s.store.StreamStatus(ctx, contextRecordsStream, keyPrefix()+ckey+".>")
	if err != nil {
		return 0, false, fmt.Errorf("read the keys of %s.%s: %w", a.sid, a.cid, err)
	}
	for subject := range status.Subjects {
		msg, err := a.c.s.store.LastBySubject(ctx, contextRecordsStream, subject)
		if errors.Is(err, bus.ErrNoMessage) {
			continue
		}
		if err != nil {
			return 0, false, fmt.Errorf("read the key %s: %w", subject, err)
		}
		if !markerMessage(msg) {
			return status.LastSequence, false, nil
		}
	}
	return status.LastSequence, true, nil
}

// writeCreation writes creation, a creation record with collect, to h's key conditional on h's
// revision, as a settling write.
func (c collector) writeCreation(ctx context.Context, h head, creation listenerwire.CatchupContextCreation) (uint64, error) {
	body, err := listenerwire.EncodeCatchup(creation)
	if err != nil {
		return 0, err
	}
	key, err := native.ContextHeadKey(h.sid, h.cid)
	if err != nil {
		return 0, err
	}
	charge, err := headCharge(h.sid, h.cid, uint64(native.JSONSequenceMax), body)
	if err != nil {
		return 0, err
	}
	write, err := c.s.admit(ctx, softlimit.Settling, charge)
	if err != nil {
		return 0, err
	}
	revision, err := c.s.store.UpdateKey(ctx, native.ContextRecordsBucket, key, body, h.revision)
	settle(write, err)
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

// markerCharge is the stored size of a head key's deletion marker in ENVOY_NOTIFICATIONS: the
// source's record with no body and, beside the source's header, the marker's own header lines,
// each counted as softlimit.StoredSize counts one.
func (c collector) markerCharge(sid, cid string) (uint64, error) {
	charge, err := headCharge(sid, cid, uint64(native.JSONSequenceMax), nil)
	if err != nil {
		return 0, err
	}
	for name, values := range c.markerHeader() {
		for _, value := range values {
			charge += uint64(len(name) + len(": ") + len(value) + len("\r\n"))
		}
	}
	return charge, nil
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

// contextKeyOf reads key, a key under the context's <ckey>, as a topic text, an authority part or a
// staged part, which the contracts' builder must give back exactly.
func contextKeyOf(sid, cid, key string, msg bus.SubjectMessage) (collectedKey, bool) {
	k := collectedKey{key: key, subject: msg.Subject, revision: msg.Sequence, at: msg.Time}
	tokens := strings.Split(key, ".")
	var built string
	var err error
	switch {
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
