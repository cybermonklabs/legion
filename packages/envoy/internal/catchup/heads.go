package catchup

import (
	"bytes"
	"cmp"
	"context"
	"errors"
	"fmt"
	"slices"
	"strings"
	"time"

	"github.com/sjawhar/envoy/internal/bus"
	"github.com/sjawhar/envoy/internal/contextstate"
	"github.com/sjawhar/envoy/listenerwire"
	"github.com/sjawhar/envoy/listenerwire/native"
)

// A context's state is the value of its head key h.<sid>.<ctx> in envoy_context_records, which only
// conditional writes change, and the head records the bucket's source stores on the context's head
// subject of ENVOY_NOTIFICATIONS. The topic texts and authority parts beside it are keys of the same
// bucket, which no source copies.

const (
	// contextRecordsStream is the stream of envoy_context_records.
	contextRecordsStream = "KV_" + native.ContextRecordsBucket
	// streamSourceHeader names, on a message a source stored, the message's origin
	// (contextstate.ReadSourceOrigin). The server refuses it on every publish that is not a
	// source's, so it is how a head record proves it came from the bucket.
	streamSourceHeader = "Nats-Stream-Source"
	// headSourceConsumerPrefix begins the name of each epoch's durable consumer of the bucket's
	// stream, through which ENVOY_NOTIFICATIONS sources the head keys: envoy_context_heads_<epoch>.
	headSourceConsumerPrefix = "envoy_context_heads_"
)

// head is what a context's head key holds, read at the leader of the bucket's stream: its last
// revision (0 for a key that holds no message) and that message's stored time, and either a delete
// or purge marker, a creation record, a head value, or nothing.
type head struct {
	sid, cid string
	revision uint64
	at       time.Time
	marker   bool
	creation *listenerwire.CatchupContextCreation
	value    *listenerwire.CatchupContextHead
	// body is the value's bytes as read, which a challenge's binding hashes.
	body         []byte
	decodedValue *listenerwire.CatchupContextHead
	// anchor is positive source progress read under this head revision and recovery epoch.
	anchor             landingAnchor
	minNotificationSeq uint64
}

// registered reports whether the head holds a registration in force: a value whose status is
// registered and that carries no lost member.
func (h head) registered() bool {
	return h.value != nil && h.value.Lost == "" && h.value.Status == listenerwire.CatchupStatusRegistered
}

// retiredHead reports whether the head in force is a retirement that carries no lost member.
func (h head) retiredHead() bool {
	return h.value != nil && h.value.Lost == "" && h.value.Status == listenerwire.CatchupStatusRetired
}

// change is the head's newest change id, "" for a key that holds no head value.
func (h head) change() string {
	if h.value == nil {
		return ""
	}
	return h.value.Change.ID
}

// confirmed reports whether the registration the head names carries its position.
func (h head) confirmed() bool {
	return h.value != nil && h.value.Registration.ContextRetirementPair != nil
}

// kept is h's value for a write that rewrites h's key: the same head, the registration's identity,
// its witness and the newest change's identity included, with each null revision written as the
// revision it names, h's own (contextstate.NameRevisions). Only a registration's commit writes a new
// descriptor.
func (h head) kept() listenerwire.CatchupContextHead {
	value := *h.value
	contextstate.NameRevisions(&value, h.revision)
	return value
}

// unregisteredRefusal is the refusal of a change of a context whose head holds no registration in
// force: unknown for a head that carries lost, whatever its status, for a creation record and for no
// value; retired for a retirement that carries no lost. The refusal names no position.
func (h head) unregisteredRefusal() error {
	if h.retiredHead() {
		return refusedWith(listenerwire.CatchupRefusalRetired)
	}
	return refusedWith(listenerwire.CatchupRefusalUnknown)
}

// headSubjects are the subject of a context's head key in the bucket's stream and its head subject
// in ENVOY_NOTIFICATIONS.
func headSubjects(sid, cid string) (key, subject string, err error) {
	if key, err = native.ContextHeadKeySubject(sid, cid); err != nil {
		return "", "", err
	}
	if subject, err = native.ContextSubject(sid, cid); err != nil {
		return "", "", err
	}
	return key, subject, nil
}

// readHead reads context cid of session sid's head key at the leader of the bucket's stream
// (readHeadKey), a miss counted for reader key.
func (s *Service) readHead(ctx context.Context, conn *bus.Client, sid, cid string) (head, error) {
	return s.readHeadAgain(ctx, conn, head{sid: sid, cid: cid})
}

func (s *Service) readHeadAgain(ctx context.Context, conn *bus.Client, known head) (head, error) {
	key, err := native.ContextHeadKeySubject(known.sid, known.cid)
	if err != nil {
		return head{}, err
	}
	return s.readHeadKey(ctx, conn, known, key, ReadMissKey, false)
}

// readHeadKey reads key, the subject of known's head key, at the leader of the bucket's stream
// (readKeyListed), a miss counted for reader: a key the leader's index does not
// list holds no head, unless listed, where the caller's own listing named it and a second miss is
// errReadMissPersisting.
func (s *Service) readHeadKey(ctx context.Context, conn *bus.Client, known head, key string, reader ReadMissReader, listed bool) (head, error) {
	h := head{sid: known.sid, cid: known.cid}
	msg, read, err := s.readKeyListed(ctx, conn, contextRecordsStream, key, reader, listed)
	if err != nil {
		return head{}, fmt.Errorf("read the head key %s: %w", key, err)
	}
	if read == keyUnlisted {
		return h, nil
	}
	h.revision, h.at = msg.Sequence, msg.Time
	if read == keyMarker {
		h.marker = true
		return h, nil
	}
	if h.value, h.creation, err = decodeHeadValueAgain(msg.Data, known); err != nil {
		return head{}, fmt.Errorf("the head key %s at %d: %w", key, msg.Sequence, err)
	}
	h.body = msg.Data
	return h, nil
}

// decodeHeadValue reads a head key's value: a head, or a creation record.
func decodeHeadValue(data []byte) (*listenerwire.CatchupContextHead, *listenerwire.CatchupContextCreation, error) {
	value, headErr := listenerwire.DecodeCatchup[listenerwire.CatchupContextHead](data)
	if headErr == nil {
		return &value, nil, nil
	}
	creation, err := listenerwire.DecodeCatchup[listenerwire.CatchupContextCreation](data)
	if err != nil {
		return nil, nil, fmt.Errorf("neither a head (%v) nor a creation record (%w)", headErr, err)
	}
	return nil, &creation, nil
}

func decodeHeadValueAgain(data []byte, known head) (*listenerwire.CatchupContextHead, *listenerwire.CatchupContextCreation, error) {
	if known.decodedValue != nil && known.value == known.decodedValue && bytes.Equal(data, known.body) {
		return known.value, nil, nil
	}
	return decodeHeadValue(data)
}

// headRecord is one message of a head subject or of the sync subject that the bucket's source
// stored: its sequence in ENVOY_NOTIFICATIONS, the key's revision it names, the hash of the source
// consumer it came through, and what the key held at that revision.
type headRecord struct {
	seq      uint64
	revision uint64
	epoch    string
	at       time.Time
	marker   bool
	creation *listenerwire.CatchupContextCreation
	value    *listenerwire.CatchupContextHead
}

// change is the change id the record's head names, "" for a creation record or a marker. A
// confirmation, a witness record, a collection record and a loss mark repeat the change before
// them, and none of them is that change's own record (contextstate.OwnRecord).
func (r headRecord) change() string {
	if r.value == nil {
		return ""
	}
	return r.value.Change.ID
}

// sourceOrigin reads a Nats-Stream-Source header as a record of the bucket's stream
// (contextstate.ReadSourceOrigin) under apiPrefix, the external API prefix of ENVOY_NOTIFICATIONS's
// source of the bucket (sourcePrefix): the revision it names and the hash of the consumer it came
// through ("" for a source of no consumer).
func sourceOrigin(header map[string][]string, apiPrefix string) (revision uint64, epoch string, ok bool) {
	origin, ok := contextstate.ReadSourceOrigin(headerValue(header, streamSourceHeader), contextRecordsStream, apiPrefix)
	return origin.Revision, origin.ConsumerHash, ok
}

// sourcePrefix is the external API prefix ENVOY_NOTIFICATIONS's source of the bucket's stream is
// configured with, as sources, the stream's sources, name it: "" for a source in the bucket's own
// account, or for none. Every source of the bucket reaches the bucket's one account, so the first
// names it.
func sourcePrefix(sources []bus.StreamSource) string {
	for _, source := range sources {
		if source.Name == contextRecordsStream {
			return source.APIPrefix
		}
	}
	return ""
}

// corruptHeadRecord is a sourced record whose body does not decode, at its sequence and source
// revision, through epoch. Classification keeps its position as evidence, where every other reader
// fails on it.
type corruptHeadRecord struct {
	seq, revision uint64
	epoch         string
	cause         error
}

func (e corruptHeadRecord) Error() string { return e.cause.Error() }
func (e corruptHeadRecord) Unwrap() error { return e.cause }

// headRecordOf reads msg, a message of a head subject, as a head record; ok is false for a message
// no source of the bucket stored, which is no record and is passed over.
func headRecordOf(msg bus.SubjectMessage, apiPrefix string) (headRecord, bool, error) {
	return headRecordOfAgain(msg, apiPrefix, head{})
}

func headRecordOfAgain(msg bus.SubjectMessage, apiPrefix string, known head) (headRecord, bool, error) {
	revision, epoch, ok := sourceOrigin(msg.Header, apiPrefix)
	if !ok {
		return headRecord{}, false, nil
	}
	r := headRecord{seq: msg.Sequence, revision: revision, epoch: epoch, at: msg.Time}
	if op := headerValue(msg.Header, kvOperationHeader); op == kvDeleted || op == kvPurged {
		r.marker = true
		return r, true, nil
	}
	var err error
	if r.value, r.creation, err = decodeHeadValueAgain(msg.Data, known); err != nil {
		return headRecord{}, false, corruptHeadRecord{seq: msg.Sequence, revision: revision, epoch: epoch, cause: fmt.Errorf("the record %d of %s: %w", msg.Sequence, msg.Subject, err)}
	}
	return r, true, nil
}

// lastRecord is the newest message of subject in ENVOY_NOTIFICATIONS, read at its leader, as a head
// record; held is false when the subject holds none, or when its newest message is none the source
// stored, which shows nothing about the key.
func (s *Service) lastRecord(ctx context.Context, conn *bus.Client, subject, apiPrefix string) (headRecord, bool, error) {
	return s.lastRecordAgain(ctx, conn, subject, apiPrefix, head{})
}

func (s *Service) lastRecordAgain(ctx context.Context, conn *bus.Client, subject, apiPrefix string, known head) (headRecord, bool, error) {
	msg, err := conn.LastBySubject(ctx, bus.Stream, subject)
	if errors.Is(err, bus.ErrNoMessage) {
		return headRecord{}, false, nil
	}
	if err != nil {
		return headRecord{}, false, fmt.Errorf("read the newest record of %s: %w", subject, err)
	}
	return headRecordOfAgain(msg, apiPrefix, known)
}

// nextRecord is the first head record of subject at or after from, read forward at the leader of
// ENVOY_NOTIFICATIONS, passing over each message no source stored.
func (s *Service) nextRecord(ctx context.Context, conn *bus.Client, subject string, from uint64, apiPrefix string) (headRecord, bool, error) {
	for {
		msg, err := s.nextStored(ctx, conn, bus.Stream, subject, from, ReadMissHead)
		if errors.Is(err, bus.ErrNoMessage) {
			return headRecord{}, false, nil
		}
		if err != nil {
			return headRecord{}, false, fmt.Errorf("read the records of %s from %d: %w", subject, from, err)
		}
		r, ok, err := headRecordOf(msg, apiPrefix)
		if err != nil || ok {
			return r, ok, err
		}
		from = msg.Sequence + 1
	}
}

// checkBackPointer reports whether next, the record a scan of a head subject read after prev, may
// follow prev: next holds no head value, as a creation record or a marker does; or it names a
// revision its write expected (namesBackPointer) and the two came through different source epochs,
// whose revisions a restore of the bucket reuses, or that revision is prev's.
func checkBackPointer(prev, next headRecord) bool {
	return next.value == nil || namesBackPointer(next) && (prev.epoch != next.epoch || next.value.ExpectedRevision == prev.revision)
}

// namesBackPointer reports whether next, a head value, names the revision its write expected. The
// loss mark a restore of the bucket writes over a key that the restored bucket does not hold expects
// 0, and names it; any other head that names 0 was written without the field, since a context's
// creation record comes before its first head.
func namesBackPointer(next headRecord) bool {
	return next.value.ExpectedRevision != 0 || next.value.Lost != ""
}

func followsRecord(prev headRecord, known bool, next headRecord) bool {
	if known {
		return checkBackPointer(prev, next)
	}
	return next.value == nil || namesBackPointer(next)
}

// readPassedOver reads subject again once, from just after prev up to next, a record whose
// back-pointer does not name prev (checkBackPointer): a leader's read can pass over a record. It
// answers each record the first read passed over, in order, where the read again returns them and
// then next, and each of them and next names the record before it, counting head/healed. A read
// again that reaches next with its back-pointer still unmet counts head/persisting and fails with
// errReadMissPersisting, also for next's absent back-pointer; one that does not reach next is made
// once more, and then fails, counting nothing. Where the scan read no record before next, which
// then names no revision (followsRecord), prev holds only the sequence before the scan's read, and
// the read again goes from there.
func (s *Service) readPassedOver(ctx context.Context, conn *bus.Client, subject, apiPrefix string, prev, next headRecord) ([]headRecord, error) {
	passed, err := s.passedOver(ctx, conn, subject, apiPrefix, prev, next)
	return passed, s.countUnmet(err)
}

// unmetBackPointer is the end of a read again that reached a record whose back-pointer it left
// unmet, with the number of records it read before that one. It is errReadMissPersisting.
type unmetBackPointer struct {
	between int
	message string
}

func (e *unmetBackPointer) Error() string { return e.message }

func (e *unmetBackPointer) Unwrap() error { return errReadMissPersisting }

// countUnmet counts err as head/persisting where it is an unmetBackPointer, and returns it.
func (s *Service) countUnmet(err error) error {
	if unmet := (*unmetBackPointer)(nil); errors.As(err, &unmet) {
		s.countReadMiss(ReadMissHead, ReadMissPersisting)
	}
	return err
}

// passedOver is readPassedOver without the count of a back-pointer that stays unmet, for a caller
// that can tell such a gap from a miss.
func (s *Service) passedOver(ctx context.Context, conn *bus.Client, subject, apiPrefix string, prev, next headRecord) ([]headRecord, error) {
	var err error
	for range 2 {
		var passed []headRecord
		var reached bool
		if passed, reached, err = s.recordsBetween(ctx, conn, subject, apiPrefix, prev, next); err != nil || !reached {
			continue
		}
		chain := slices.Concat([]headRecord{prev}, passed, []headRecord{next})
		healed := len(passed) != 0
		for i := 1; healed && i < len(chain); i++ {
			healed = checkBackPointer(chain[i-1], chain[i])
		}
		if healed {
			s.countReadMiss(ReadMissHead, ReadMissHealed)
			return passed, nil
		}
		return nil, &unmetBackPointer{between: len(passed), message: fmt.Sprintf("the head record %d of %s names the revision %d its write expected, which its read again from %d did not find: %v",
			next.seq, subject, next.value.ExpectedRevision, prev.seq+1, errReadMissPersisting)}
	}
	if err == nil {
		err = fmt.Errorf("it found no record %d", next.seq)
	}
	return nil, fmt.Errorf("read %s again from %d, up to the head record %d whose back-pointer does not name the revision %d: %w", subject, prev.seq+1, next.seq, prev.revision, err)
}

// recordsBetween reads subject forward from just after prev at the leader of ENVOY_NOTIFICATIONS,
// and answers each record it reads before next, and whether it then read next's sequence.
func (s *Service) recordsBetween(ctx context.Context, conn *bus.Client, subject, apiPrefix string, prev, next headRecord) ([]headRecord, bool, error) {
	var passed []headRecord
	for from := prev.seq + 1; ; {
		r, found, err := s.nextRecord(ctx, conn, subject, from, apiPrefix)
		if err != nil || !found || r.seq > next.seq {
			return nil, false, err
		}
		if r.seq == next.seq {
			return passed, true, nil
		}
		passed = append(passed, r)
		from = r.seq + 1
	}
}

// firstRecordOf is the first record on subject at or after from that names the change change: its
// own record, or a record that repeats it once the stream no longer holds that (ownRecordOf).
func (s *Service) firstRecordOf(ctx context.Context, conn *bus.Client, h head, subject, change string, from uint64) (headRecord, bool, error) {
	for attempt := 0; ; attempt++ {
		r, found, stale, err := s.indexedRecordOf(ctx, conn, h, subject, change, from)
		if !stale || attempt > 0 {
			return r, found, err
		}
	}
}

// ownRecordOf is change's own record on subject at or after from (contextstate.OwnRecord), the first
// record of change that is no repeat. Repeats of a commit whose own record has left can come before
// a later commit of change, which a retry made once that record had left, so the search passes them.
func (s *Service) ownRecordOf(ctx context.Context, conn *bus.Client, h head, subject, change string, from uint64) (headRecord, bool, error) {
	for {
		r, found, err := s.firstRecordOf(ctx, conn, h, subject, change, from)
		if err != nil || !found {
			return headRecord{}, false, err
		}
		if contextstate.OwnRecord(r.value, r.revision) {
			return r, true, nil
		}
		from = r.seq + 1
	}
}

// indexedRecordOf is firstRecordOf through the replica's index. stale reports a hit the stream no
// longer holds as the index named it: the index of subject is dropped, and the caller searches again.
// A hit that answers "no message" is passed over only once the stream's first sequence, read after
// the miss under the same identity, is above it; otherwise the search fails.
func (s *Service) indexedRecordOf(ctx context.Context, conn *bus.Client, h head, subject, change string, from uint64) (headRecord, bool, bool, error) {
	status, err := conn.StreamStatus(ctx, bus.Stream, "")
	if err != nil {
		return headRecord{}, false, false, fmt.Errorf("read the state of %s: %w", bus.Stream, err)
	}
	records := s.recordIndex.subject(status.ID, subject)
	records.mu.Lock()
	defer records.mu.Unlock()
	records.prepare(status.FirstSequence, status.LastSequence)
	prefix := sourcePrefix(status.Sources)
	indexErr := s.indexRecords(ctx, conn, h, subject, records, prefix)
	s.recordIndex.resize(subject, records, records.count())
	for _, seq := range records.changes[change] {
		if seq < from {
			continue
		}
		msg, err := conn.MessageAt(ctx, bus.Stream, seq)
		if errors.Is(err, bus.ErrNoMessage) {
			// "No message" proves no absence: a load error and a leader that lost its quorum give it
			// too. A stale first sequence is never above the true one, so one above seq does.
			after, err := conn.StreamStatus(ctx, bus.Stream, "")
			if err != nil {
				return headRecord{}, false, false, fmt.Errorf("read the state of %s after the record %d of %s read as none: %w", bus.Stream, seq, subject, err)
			}
			if after.ID == status.ID && after.FirstSequence > seq {
				continue
			}
			return headRecord{}, false, false, fmt.Errorf("the record %d of %s read as none, at or above the first sequence %d of %s", seq, subject, after.FirstSequence, after.ID)
		}
		if err != nil {
			return headRecord{}, false, false, fmt.Errorf("read the record %d of %s: %w", seq, subject, err)
		}
		r, ok, err := headRecordOf(msg, prefix)
		if err != nil {
			return headRecord{}, false, false, err
		}
		if !ok || msg.Subject != subject || r.change() != change {
			s.recordIndex.drop(subject, records)
			return headRecord{}, false, true, fmt.Errorf("the record %d of %s no longer holds the change %s its index named", seq, subject, change)
		}
		return r, true, false, nil
	}
	return headRecord{}, false, false, indexErr
}

// listSessionHeads lists the head keys of session sid at the leader of the bucket's stream on conn,
// under the filter $KV.envoy_context_records.h.<sid>.* of the leader's per-subject index
// (bus.Client.StreamStatus, page by page, each page from the leader alone).
//
// The listing is taken only where the stream's last sequence that it carries is at or above anchor,
// the newest revision of the bucket that the caller's decision already read or wrote: a listing
// below it is of an older state of the stream, which can lack a context written by then. Such a
// listing is read again once, and one still below fails, as does a page from a copy that is not the
// leader. An anchor of 0 takes any listing.
func (s *Service) listSessionHeads(ctx context.Context, conn *bus.Client, sid string, anchor uint64) (bus.StreamStatus, error) {
	filter := keyPrefix() + native.ContextHeadKeyToken + "." + sid + ".*"
	for read := 1; ; read++ {
		listing, err := s.hooks.headsLists(ctx, sid, func() (bus.StreamStatus, error) {
			return conn.StreamStatus(ctx, contextRecordsStream, filter)
		})
		if err != nil {
			return bus.StreamStatus{}, fmt.Errorf("list the heads of session %s: %w", sid, err)
		}
		if listing.LastSequence >= anchor {
			return listing, nil
		}
		if read == 2 {
			return bus.StreamStatus{}, fmt.Errorf("list the heads of session %s: two listings came from the stream at %d, below the revision %d the decision read", sid, listing.LastSequence, anchor)
		}
	}
}

// sessionContexts is the head of each context of session sid whose head key the bucket's stream
// holds a message on, read at the stream's leader on conn, in the order of their revisions: the
// enumeration of the session's contexts. It lists the keys at or above anchor (listSessionHeads),
// then reads each listed key by last-by-subject (readHeadKey, reader enumeration). A next-record
// read under the filter could pass over a key, and a head written again during the enumeration would
// leave its older revision behind any bound on such a read; a last-by-subject read answers the key's
// newest revision. A delete or purge marker is read as a head with no value. A listed key's read that
// answers "no message" is read again with no read of the index of its one subject, which a deposed
// leader can answer without it. A listed key whose read misses twice (errReadMissPersisting) and any
// other error fail the enumeration, and each caller answers its failure unavailable.
func (s *Service) sessionContexts(ctx context.Context, conn *bus.Client, sid string, anchor uint64) ([]head, error) {
	listing, err := s.listSessionHeads(ctx, conn, sid, anchor)
	if err != nil {
		return nil, err
	}
	s.hooks.headsListTaken(ctx, sid)
	heads := make([]head, 0, len(listing.Subjects))
	for key := range listing.Subjects {
		h, err := s.readHeadKey(ctx, conn, head{sid: sid, cid: key[strings.LastIndexByte(key, '.')+1:]}, key, ReadMissEnumeration, true)
		if err != nil {
			return nil, fmt.Errorf("read the heads of session %s: %w", sid, err)
		}
		heads = append(heads, h)
	}
	slices.SortFunc(heads, func(a, b head) int {
		return cmp.Or(cmp.Compare(a.revision, b.revision), strings.Compare(a.cid, b.cid))
	})
	return heads, nil
}

// bucketGeneration is the last sequence of the bucket's stream and the stream's identity, the
// bucket's logical generation, read together at its leader.
func (s *Service) bucketGeneration(ctx context.Context, conn *bus.Client) (last uint64, origin string, err error) {
	status, err := conn.StreamStatus(ctx, contextRecordsStream, "")
	if err != nil {
		return 0, "", fmt.Errorf("read the last sequence of %s: %w", contextRecordsStream, err)
	}
	return status.LastSequence, status.ID, nil
}

// topicDigests is the digest of each of topics, in bytewise order of the digests, each once.
func topicDigests(topics []string) ([]string, error) {
	digests := make([]string, 0, len(topics))
	for _, topic := range topics {
		digest, err := native.TopicDigest(topic)
		if err != nil {
			return nil, err
		}
		digests = append(digests, digest)
	}
	slices.Sort(digests)
	return slices.Compact(digests), nil
}

func sortedDigests(digests []string) []string {
	if slices.IsSorted(digests) {
		return digests
	}
	sorted := slices.Clone(digests)
	slices.Sort(sorted)
	return sorted
}

// touches is what a change touches of before, the digests the context followed just before it,
// leaving after, those it follows after: each digest in either whose state the change names, as
// {t, f, b}, in bytewise order of the digests. A registration names every digest of after and every
// digest of before it leaves out; a follow or an unfollow names the digests of its request.
func touches(before, after, named []string) []listenerwire.CatchupHeadTouch {
	out := make([]listenerwire.CatchupHeadTouch, 0, len(named))
	for _, digest := range named {
		out = append(out, listenerwire.CatchupHeadTouch{ContextManifestTopic: native.ContextManifestTopic{Digest: digest, Follows: slices.Contains(after, digest)}, B: slices.Contains(before, digest)})
	}
	return out
}
