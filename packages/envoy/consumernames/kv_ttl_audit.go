package consumernames

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"slices"
	"strconv"
	"strings"
	"time"

	"github.com/nats-io/nats.go"
	"github.com/nats-io/nats.go/jetstream"
)

// HoldBarrierKey is the writer hold's read barrier in a bucket the hold protects, SessionBucket
// among them: holdrecord.Barrier puts it, with the hold's id as its value and no Nats-TTL, before a
// held command's first read of the bucket. internal/bus/kvrecords names the same key
// (kvrecords.HoldBarrierKey) for the hold's own reads and restore; kvrecords imports this package,
// so this one cannot take that name, and a writerhold test holds the two equal.
const HoldBarrierKey = "hold.barrier"

// KeyKind is what a key of SessionBucket holds, by the key's name alone (KindOf).
type KeyKind string

// The kinds of SessionBucket's keys. The sentinel and the barrier are system keys, which carry no
// Nats-TTL by design; a session's and a listener durable's record carry RecordTTL.
const (
	KindSentinel KeyKind = "sentinel"
	KindBarrier  KeyKind = "barrier"
	KindSession  KeyKind = "session record"
	KindDurable  KeyKind = "durable record"
	KindOther    KeyKind = "other key"
)

// KindOf is key's kind: SentinelKey the sentinel, HoldBarrierKey the barrier, a key under the
// prefix DurableKey writes a listener durable's record, a key holding no '.' a session's record
// (CheckKey refuses a '.' in a session id), and any other dotted key KindOther, a key no writer of
// this build makes, which any client holding a JetStream API grant can have the server store its
// answer under. internal/bus/kvrecords' ForRestore draws the same lines.
func KindOf(key string) KeyKind {
	switch {
	case key == SentinelKey:
		return KindSentinel
	case key == HoldBarrierKey:
		return KindBarrier
	case strings.HasPrefix(key, durableKeyPrefix):
		return KindDurable
	case !strings.Contains(key, "."):
		return KindSession
	}
	return KindOther
}

// StoredKey is one key of SessionBucket as the last message its stream holds on it says: the key,
// its kind, that message's sequence (the key's revision), its Nats-TTL as the stream stored it (""
// for none), and its KV-Operation for a delete or purge marker ("" for a value). It carries no
// value: an audit names a record by its key and revision alone.
type StoredKey struct {
	Key      string
	Kind     KeyKind
	Revision uint64
	TTL      string
	Marker   string
}

// Untimed reports whether k is a session's or a listener durable's record whose last message the
// stream keeps for good: one with no Nats-TTL, or one whose Nats-TTL the server reads as no expiry
// (expires).
func (k StoredKey) Untimed() bool {
	return (k.Kind == KindSession || k.Kind == KindDurable) && !expires(k.TTL)
}

// expires reports whether nats-server expires a message stored with the Nats-TTL ttl, as its
// parseMessageTTL reads one (nats-server v2.15.3 server/stream.go): "never" in any case and an
// integer of 0 or less keep it for good, a duration of a second or more or a positive integer of
// seconds expires it, and an empty ttl is no TTL. The server refuses a write whose TTL it cannot
// read, so a stored message holds no other; such a value reads as no expiry here.
func expires(ttl string) bool {
	if ttl == "" || strings.EqualFold(ttl, "never") {
		return false
	}
	if d, err := time.ParseDuration(ttl); err == nil {
		return d >= time.Second
	}
	seconds, err := strconv.ParseInt(ttl, 10, 64)
	return err == nil && seconds > 0
}

// TTLAudit is AuditTTL's reading of the bucket: whether its stream exists, the last sequence the
// walk read to, the keys of each kind it read, the system keys (the sentinel and the barrier) as
// read, each session's or durable's record whose last message the stream keeps for good
// (StoredKey.Untimed), and each key of KindOther, each list in key order.
type TTLAudit struct {
	Absent  bool
	LastSeq uint64
	Counts  map[KeyKind]int
	System  []StoredKey
	Untimed []StoredKey
	Other   []StoredKey
}

// streamState is what AuditTTL reads of the bucket's stream info: its first and last sequences and
// the messages it keeps on each subject.
type streamState struct {
	Config struct {
		MaxMsgsPerSubject int64 `json:"max_msgs_per_subject"`
	} `json:"config"`
	State struct {
		FirstSeq uint64 `json:"first_seq"`
		LastSeq  uint64 `json:"last_seq"`
	} `json:"state"`
	Error *jetstream.APIError `json:"error"`
}

// nextBySubject is the STREAM.MSG.GET of the first message at or after Seq on a subject Subject
// matches.
type nextBySubject struct {
	Seq     uint64 `json:"seq"`
	Subject string `json:"next_by_subj"`
}

// AuditTTL reads every key of the bucket with STREAM.MSG.GET, each answered by the stream's
// leader, so it needs no grant but the stream's info and its stored-message get: the operator's
// released grant holds both (natsgrant.Operator), and the topology's (natsgrant.Topology) the info
// alone. It reads the stream's info, then walks the stream's messages on the bucket's keys in
// sequence order up to the last sequence that info named, each read the first message at or after
// the next sequence (next_by_subj), so a deleted sequence costs no read. The bucket keeps one
// message per key (History 1, which the info must show, or the walk could read a key's older
// message), and a message stored after the info has a sequence past the walk's end, so every key
// the walk reads it reads once, at the message that was its last when the walk reached it. Each
// session's or durable's record the walk finds untimed is then read once more, its last message
// alone (last_by_subj): one written again since keeps the newer message's revision and TTL, and one
// gone since is left out, so each such record is named as it stands after the walk. A write after
// the info is outside the audit.
//
// A bucket whose stream does not exist answers Absent and no error. A read the server refuses or
// does not answer, a value that does not decode, and a stream that keeps more than one message per
// key are its error. It reads no value: a record is named by its key and revision alone.
func (s *KVStore) AuditTTL(ctx context.Context) (TTLAudit, error) {
	audit := TTLAudit{Counts: map[KeyKind]int{}}
	info, err := s.readStreamState(ctx)
	if errors.Is(err, ErrNoStore) {
		audit.Absent = true
		return audit, nil
	}
	if err != nil {
		return TTLAudit{}, err
	}
	if info.Config.MaxMsgsPerSubject != 1 {
		return TTLAudit{}, fmt.Errorf("consumer names: %s keeps %d messages per key, and the audit reads one per key: it holds History 1 (SessionBucketConfig)",
			s.stream(), info.Config.MaxMsgsPerSubject)
	}
	audit.LastSeq = info.State.LastSeq
	prefix := s.subject("")
	keys := prefix + ">"
	for next := max(info.State.FirstSeq, 1); next <= info.State.LastSeq; {
		msg, err := s.getMessage(ctx, "the next key's message", nextBySubject{Seq: next, Subject: keys})
		if errors.Is(err, ErrNoRecord) {
			break
		}
		if err != nil {
			return TTLAudit{}, fmt.Errorf("%w (at or after sequence %d)", err, next)
		}
		if msg.Seq < next {
			return TTLAudit{}, fmt.Errorf("consumer names: %s answered sequence %d for the message at or after sequence %d", s.stream(), msg.Seq, next)
		}
		if msg.Seq > info.State.LastSeq {
			break
		}
		next = msg.Seq + 1
		key, ok := strings.CutPrefix(msg.Subject, prefix)
		if !ok || key == "" {
			return TTLAudit{}, fmt.Errorf("consumer names: %s answered subject %q, outside %s, at sequence %d", s.stream(), msg.Subject, keys, msg.Seq)
		}
		stored, err := s.storedKey(key, msg)
		if err != nil {
			return TTLAudit{}, err
		}
		audit.Counts[stored.Kind]++
		switch {
		case stored.Kind == KindSentinel || stored.Kind == KindBarrier:
			audit.System = append(audit.System, stored)
		case stored.Kind == KindOther:
			audit.Other = append(audit.Other, stored)
		case stored.Untimed():
			audit.Untimed = append(audit.Untimed, stored)
		}
	}
	confirmed := audit.Untimed[:0]
	for _, read := range audit.Untimed {
		msg, err := s.getMessage(ctx, read.Key, lastBySubject{s.subject(read.Key)})
		if errors.Is(err, ErrNoRecord) {
			continue
		}
		if err != nil {
			return TTLAudit{}, err
		}
		stored, err := s.storedKey(read.Key, msg)
		if err != nil {
			return TTLAudit{}, err
		}
		if stored.Untimed() {
			confirmed = append(confirmed, stored)
		}
	}
	audit.Untimed = confirmed
	for _, list := range [][]StoredKey{audit.System, audit.Untimed, audit.Other} {
		slices.SortFunc(list, func(a, b StoredKey) int { return strings.Compare(a.Key, b.Key) })
	}
	return audit, nil
}

// storedKey is key as msg, its last message, holds it.
func (s *KVStore) storedKey(key string, msg storedMessage) (StoredKey, error) {
	header, err := s.header(key, msg)
	if err != nil {
		return StoredKey{}, err
	}
	return StoredKey{Key: key, Kind: KindOf(key), Revision: msg.Seq, TTL: header.Get(jetstream.MsgTTLHeader), Marker: header.Get(kvOperationHeader)}, nil
}

// readStreamState reads the bucket's stream info: ErrNoStore for a stream the server says does
// not exist (10059).
func (s *KVStore) readStreamState(ctx context.Context) (streamState, error) {
	ctx, cancel := s.bound(ctx)
	defer cancel()
	reply, err := s.request.Request(ctx, &nats.Msg{Subject: "$JS.API.STREAM.INFO." + s.stream()})
	if err != nil {
		return streamState{}, fmt.Errorf("consumer names: read the info of %s: %w", s.stream(), err)
	}
	var info streamState
	if err := json.Unmarshal(reply.Data, &info); err != nil {
		return streamState{}, fmt.Errorf("consumer names: read the answer for the info of %s: %w", s.stream(), err)
	}
	switch {
	case info.Error != nil && info.Error.ErrorCode == jetstream.JSErrCodeStreamNotFound:
		return streamState{}, fmt.Errorf("%w: %s (%w)", ErrNoStore, s.stream(), info.Error)
	case info.Error != nil:
		return streamState{}, fmt.Errorf("consumer names: read the info of %s: %w", s.stream(), info.Error)
	}
	return info, nil
}

// RewriteWithTTL writes key's last message again as it is, its value and, for a delete or purge
// marker, its KV-Operation, with the Nats-TTL RecordTTL, conditional on the key's last sequence
// being revision, and answers the new revision: the held transition that gives a record an older
// build wrote with no TTL the TTL every record's write carries (StoredKey.Untimed). It writes only
// a session's or a listener durable's record, never the sentinel, the barrier or a key of
// KindOther (ErrInvalidKey), and only a last message the stream keeps for good: one that expires
// already is refused, with nothing written. A key whose last message is no longer at revision, a
// newer write, is ErrConflict, and so is a write another lands first; a key gone since is
// ErrNoRecord. Either leaves the key as that write left it.
func (s *KVStore) RewriteWithTTL(ctx context.Context, key string, revision uint64) (uint64, error) {
	if kind := KindOf(key); kind != KindSession && kind != KindDurable {
		return 0, fmt.Errorf("%w: %q is the bucket's %s, no record's key", ErrInvalidKey, key, kind)
	}
	msg, err := s.getMessage(ctx, key, lastBySubject{s.subject(key)})
	if err != nil {
		return 0, err
	}
	stored, err := s.storedKey(key, msg)
	if err != nil {
		return 0, err
	}
	switch {
	case stored.Revision != revision:
		return 0, fmt.Errorf("%w: %s in %s is at revision %d, past %d", ErrConflict, key, s.bucket, stored.Revision, revision)
	case !stored.Untimed():
		return 0, fmt.Errorf("consumer names: %s's last message in %s, at revision %d, expires already (Nats-TTL %s); nothing is written",
			key, s.bucket, revision, stored.TTL)
	}
	return s.putMarked(ctx, key, msg.Data, revision, RecordTTL, stored.Marker)
}
