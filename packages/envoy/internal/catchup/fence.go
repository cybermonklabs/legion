package catchup

import (
	"bytes"
	"context"
	"errors"
	"fmt"
	"slices"
	"strings"
	"time"

	"github.com/sjawhar/envoy/internal/bus"
	"github.com/sjawhar/envoy/listenerwire"
	"github.com/sjawhar/envoy/listenerwire/native"
)

// A topic text, an authority part and a staged part name their context only by the <ckey> digest in
// their key, so only the context's head key lets the collector find them, and the collector's last
// write of a context deletes that head key. A store of a text or a part that its key holds expects
// the head key's subject at the head revision its step read (bus.Client.PutKeyIfSubjectAt): it
// commits only while that head is unchanged, so a collection record or a delete of the head refuses
// it, and a write of any other key, another context's head among them, refuses nothing. The
// collector deletes the head only while it holds the collection record, after it reads every key of
// the context at the leader and finds none holding a value (collect.go). A staged part's first store
// expects its own key to hold nothing, through the guard, after a read that finds the head live, and
// names its head in a header, since no expectation of the head carries that name with it. A topic's
// follower and pattern index keys go in one atomic batch with its text, under the same expectation
// of the head (storeTopic), and carry no header naming the head.

// contextHeadHeader carries, on a staged part's store, the subject of the head key its context
// lives under, which the collector reads before it deletes a staged part as headless.
const contextHeadHeader = "Envoy-Context-Head"

// errNoLiveHead is a store of a context's key refused because the context's head key holds no value:
// it stored nothing, and a registration stores its creation record again before it stores the key.
var errNoLiveHead = errors.New("the context's head key holds no value")

// noLiveHeadError is errNoLiveHead for h, the head the refused store read, so that a reader that
// answers the refusal fences that head first (answerNoLiveHead).
type noLiveHeadError struct{ h head }

func (e *noLiveHeadError) Error() string        { return errNoLiveHead.Error() }
func (e *noLiveHeadError) Is(target error) bool { return target == errNoLiveHead }

// answerNoLiveHead is err, a store's refusal that a reader answers, once the read fence over the
// head the store read is acknowledged where err is a noLiveHeadError; the fence's own error where it
// is not, errHeadMoved for a newer head, after which the reader reads the head again.
func (s *Service) answerNoLiveHead(ctx context.Context, conn *bus.Client, err error) error {
	var none *noLiveHeadError
	if !errors.As(err, &none) {
		return err
	}
	if fenced := s.readFence(ctx, conn, none.h, unknownCause(ctx)); fenced != nil {
		return fenced
	}
	return err
}

// storeFenced stores key, a topic text, authority part or staged part of context cid of session sid,
// under the context's head at headRevision, the revision the caller's step read, or where that is 0
// the revision its own first read finds. It reads the head key at the leader, which must hold a
// value or a creation record, else it stores nothing and is a noLiveHeadError beside the refusal of
// a context with no head, and must hold that revision, else it stores nothing and is errHeadMoved.
// It then reads the key: one that holds no value takes value, and nothing where value is nil; one
// that holds a value no older than age is left as it is, and an older one is stored again with its
// own bytes, so its age starts again and its revision moves, which refuses a delete the collector
// chose before it. A staged part that holds no value is written through the guard
// (createIfAbsent), at 0 or at its delete marker's revision, with contextHeadHeader naming the head
// key's subject; every other store is one put that expects the head key's subject at that revision.
// Each write waits recordAttemptWait for its acknowledgement. A refused write, one another write on
// the head subject refused while in flight, a value the guard finds and an unacknowledged write each
// start again from the head's read, so a write is sent again while the head is unchanged, until ctx
// ends, and a first read that finds the key young where the write landed ends there.
func (s *Service) storeFenced(ctx context.Context, conn *bus.Client, sid, cid, key string, value []byte, age time.Duration, headRevision uint64) error {
	subject := keyPrefix() + key
	headKey, err := native.ContextHeadKeySubject(sid, cid)
	if err != nil {
		return err
	}
	staged := strings.Split(key, ".")[1] == native.ContextStagedKeyToken
	for {
		h, err := s.readHead(ctx, conn, sid, cid)
		if err != nil {
			return err
		}
		if h.revision == 0 || h.marker {
			return fmt.Errorf("store the key %s: %w: %w", key, &noLiveHeadError{h: h}, h.unregisteredRefusal())
		}
		if headRevision == 0 {
			headRevision = h.revision
		}
		if h.revision != headRevision {
			return fmt.Errorf("store the key %s under the head at %d, now at %d: %w", key, headRevision, h.revision, errHeadMoved)
		}
		msg, read, err := s.readKey(ctx, conn, contextRecordsStream, subject, ReadMissKey)
		data, empty := msg.Data, false
		switch {
		case err != nil:
			return fmt.Errorf("read the key %s: %w", key, err)
		case read != keyFound:
			data, empty = value, true
		case s.now().Sub(msg.Time) <= age:
			return nil
		}
		if empty && value == nil {
			return nil
		}
		s.hooks.bucketWrites(ctx, subject)
		if staged && empty {
			_, err = s.createIfAbsent(ctx, conn, contextRecordsStream, subject, kindStagedPart, func(ctx context.Context, expected uint64) (uint64, error) {
				attempt, cancel := context.WithTimeout(ctx, recordAttemptWait)
				defer cancel()
				write := bus.SubjectWrite{Subject: subject, Header: map[string][]string{contextHeadHeader: {headKey}}, Data: data}
				return conn.PublishIfLastSubjectSequence(attempt, contextRecordsStream, write, "", expected)
			})
		} else {
			attempt, cancel := context.WithTimeout(ctx, recordAttemptWait)
			_, err = conn.PutKeyIfSubjectAt(attempt, native.ContextRecordsBucket, key, data, headKey, headRevision)
			cancel()
		}
		switch {
		case errors.Is(err, bus.ErrWrongLastSequence), errors.Is(err, bus.ErrSubjectInFlight), errors.Is(err, bus.ErrSubjectExists), errors.Is(err, bus.ErrUnacknowledged):
			continue
		case err != nil:
			return fmt.Errorf("store the key %s: %w", key, err)
		}
		s.hooks.bucketStored(ctx, subject)
		return nil
	}
}

// topicKey is one key of a topic's batch (storeTopic): its subject, and the value it takes where it
// holds none. A text that holds a value is stored again with its own bytes, an index key always
// with value.
type topicKey struct {
	subject string
	value   []byte
	text    bool
}

// storeTopic stores the text of topic of context cid of session sid, its follower index key and,
// for a topic that holds a * token, its pattern index key, in one atomic batch
// (bus.Client.PublishBatch) under the context's head at headRevision, or where that is 0 the
// revision its own first read finds. Every message of the batch expects the head key's subject at
// that revision, so a write of the head refuses the batch whole and no index key lands apart from
// its text. The head is read as storeFenced reads it, then each key at the leader. The batch carries
// each key that holds no value and each key older than textRestoreAge, the text with its own bytes
// where it holds them; each index value is built from sid and cid, a pattern value with topic too,
// and a stored index value other than that one is replaced whatever its age. A key that holds a
// young value stays out, and a batch that would carry nothing is not sent. A refused batch, one
// refused while another write that expects the head subject is in flight, one whose commit drew no
// answer within recordAttemptWait and one whose attempt's bound ended before its commit, which
// stored nothing, each start again from the head's read, until ctx ends. A batch the full bucket
// refused stored nothing and is refused unavailable (fullBucket).
func (s *Service) storeTopic(ctx context.Context, conn *bus.Client, sid, cid, topic string, headRevision uint64) error {
	keys, err := topicKeys(sid, cid, topic)
	if err != nil {
		return err
	}
	headKey, err := native.ContextHeadKeySubject(sid, cid)
	if err != nil {
		return err
	}
	for {
		h, err := s.readHead(ctx, conn, sid, cid)
		if err != nil {
			return err
		}
		if h.revision == 0 || h.marker {
			return fmt.Errorf("store the text of %s: %w: %w", topic, &noLiveHeadError{h: h}, h.unregisteredRefusal())
		}
		if headRevision == 0 {
			headRevision = h.revision
		}
		if h.revision != headRevision {
			return fmt.Errorf("store the text of %s under the head at %d, now at %d: %w", topic, headRevision, h.revision, errHeadMoved)
		}
		var batch []bus.BatchMessage
		for _, k := range keys {
			msg, read, err := s.readKey(ctx, conn, contextRecordsStream, k.subject, ReadMissKey)
			if err != nil {
				return fmt.Errorf("read the key %s: %w", k.subject, err)
			}
			data := k.value
			if read == keyFound {
				if s.now().Sub(msg.Time) <= textRestoreAge && (k.text || bytes.Equal(msg.Data, k.value)) {
					continue
				}
				if k.text {
					data = msg.Data
				}
			}
			batch = append(batch, bus.BatchMessage{Subject: k.subject, Data: data, ExpectedSubjectSeq: headRevision, ExpectedSubject: headKey})
		}
		if len(batch) == 0 {
			return nil
		}
		for _, msg := range batch {
			s.hooks.bucketWrites(ctx, msg.Subject)
		}
		attempt, cancel := context.WithTimeout(ctx, recordAttemptWait)
		_, err = conn.PublishBatch(attempt, contextRecordsStream, batch)
		cancel()
		switch {
		case errors.Is(err, bus.ErrBatchConflict), errors.Is(err, bus.ErrBatchBusy), errors.Is(err, bus.ErrUnacknowledged),
			ctx.Err() == nil && errors.Is(err, context.DeadlineExceeded):
			continue
		case err != nil:
			return s.fullBucket(fmt.Errorf("store the text of %s with its index keys: %w", topic, err))
		}
		for _, msg := range batch {
			s.hooks.bucketStored(ctx, msg.Subject)
		}
		return nil
	}
}

// topicKeys are the keys of topic's batch in context cid of session sid, in the order the batch
// stores them: the text, the follower index key, and the pattern index key of a topic that holds a
// * token.
func topicKeys(sid, cid, topic string) ([]topicKey, error) {
	text, err := listenerwire.EncodeCatchupTopicText(topic)
	if err != nil {
		return nil, err
	}
	digest, err := native.TopicDigest(topic)
	if err != nil {
		return nil, err
	}
	ckey, err := native.ContextCkey(sid, cid)
	if err != nil {
		return nil, err
	}
	textKey, err := native.ContextTopicKey(sid, cid, digest)
	if err != nil {
		return nil, err
	}
	followerKey, err := listenerwire.CatchupFollowerIndexKey(digest, ckey)
	if err != nil {
		return nil, err
	}
	follower, err := listenerwire.EncodeCatchupFollowerIndex(sid, cid)
	if err != nil {
		return nil, err
	}
	keys := []topicKey{{subject: keyPrefix() + textKey, value: text, text: true}, {subject: keyPrefix() + followerKey, value: follower}}
	if !slices.Contains(strings.Split(topic, "."), "*") {
		return keys, nil
	}
	patternKey, err := listenerwire.CatchupPatternIndexKey(ckey, digest)
	if err != nil {
		return nil, err
	}
	pattern, err := listenerwire.EncodeCatchupPatternIndex(sid, cid, topic)
	if err != nil {
		return nil, err
	}
	return append(keys, topicKey{subject: keyPrefix() + patternKey, value: pattern}), nil
}

// ensureChangeKey runs store, a part request's store of a key of context cid of session sid under
// the head its first read finds (ensureKey, storeTopic): a registration whose head key a collector
// deleted stores its creation record again (prepareRegistrationHead) and then the key, and any other
// change is refused as a context with no head key is, once the read fence over the head it read is
// acknowledged (answerNoLiveHead); a fence a newer head refused starts again from the head's read.
func (s *Service) ensureChangeKey(ctx context.Context, conn *bus.Client, sid, cid string, registration bool, store func() error) error {
	for {
		err := store()
		if !errors.Is(err, errNoLiveHead) {
			return err
		}
		if !registration {
			if err = s.answerNoLiveHead(ctx, conn, err); errors.Is(err, errHeadMoved) {
				continue
			}
			return err
		}
		if err := s.prepareRegistrationHead(ctx, sid, cid); err != nil {
			return err
		}
	}
}
