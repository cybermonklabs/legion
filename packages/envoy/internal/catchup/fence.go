package catchup

import (
	"bytes"
	"context"
	"errors"
	"fmt"
	"slices"
	"strings"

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
// of the head (storeTopic), and carry no header naming the head. Step 1 of a change stores only a
// key that holds no value; step 2 stores again, from the bytes it read and under the head it read,
// each key its change relies on that is older than textRestoreAge (storeAgain), so a collector's
// delete chosen from an older read is refused, or the key put back over it.

// contextHeadHeader carries, on a staged part's store and on the collector's store again of a text
// or a part, the subject of the head key its context lives under, which the collector reads before
// it deletes a key as headless.
const contextHeadHeader = "Envoy-Context-Head"

// The headers by which checkHeaderBlock knows a write that names the head key's subject in an
// expectation and a message of an atomic batch, as nats-server reads them.
const (
	expectedSubjectHeader = "Nats-Expected-Last-Subject-Sequence-Subject"
	batchIDHeader         = "Nats-Batch-Id"
)

// errHeaderBound is a write of envoy_context_records refused before it was sent, because its
// header block is above its declared bound (checkHeaderBlock).
var errHeaderBound = errors.New("the write's header block is above its declared bound")

// headerBounds are the most bytes the header block of a write of envoy_context_records may take as
// sent, the bus's expectation headers counted (R7): base on every write, line more on one that
// names the head key's subject in Nats-Expected-Last-Subject-Sequence-Subject or in
// Envoy-Context-Head, and batch more on a message of an atomic batch.
type headerBounds struct{ base, line, batch int }

var r7HeaderBounds = headerBounds{base: 256, line: 2048, batch: 256}

// headerBlockBytes is the bytes header takes as a stream stores it: NATS/1.0 and CRLF, a line
// "<name>: <value>" and CRLF for each value, and a CRLF.
func headerBlockBytes(header map[string][]string) int {
	size := len("NATS/1.0\r\n") + len("\r\n")
	for name, values := range header {
		for _, value := range values {
			size += len(name) + len(": ") + len(value) + len("\r\n")
		}
	}
	return size
}

// checkHeaderBlock refuses a write of envoy_context_records on subject whose header block, as the
// bus sends it with its expectation headers, is above its bound (headerBounds), so no stored value
// passes the stored size it is declared at: an errHeaderBound beside the unavailable refusal, which
// every caller answers as a refused write, and nothing is sent.
func (s *Service) checkHeaderBlock(subject string, header map[string][]string) error {
	bounds := s.headerBounds.Load()
	if bounds == nil {
		bounds = &r7HeaderBounds
	}
	bound := bounds.base
	if len(header[expectedSubjectHeader]) > 0 || len(header[contextHeadHeader]) > 0 {
		bound += bounds.line
	}
	if len(header[batchIDHeader]) > 0 {
		bound += bounds.batch
	}
	if block := headerBlockBytes(header); block > bound {
		return fmt.Errorf("%w: %s carries %d bytes of headers, past %d: %w", errHeaderBound, subject, block, bound, refusedWith(listenerwire.CatchupRefusalUnavailable))
	}
	return nil
}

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

// fencedHead is headRevision, the revision a store of what in context cid of session sid is fenced
// on, once a read of the head key at the leader finds it holding a value or a creation record at
// that revision, or at any revision where headRevision is 0, which the read then gives. A head key
// that holds neither is a noLiveHeadError beside the refusal of a context with no head, and one at
// another revision is errHeadMoved: either way the store sends nothing.
func (s *Service) fencedHead(ctx context.Context, conn *bus.Client, sid, cid, what string, headRevision uint64) (uint64, error) {
	h, err := s.readHead(ctx, conn, sid, cid)
	if err != nil {
		return 0, err
	}
	if h.revision == 0 || h.marker {
		return 0, fmt.Errorf("store %s: %w: %w", what, &noLiveHeadError{h: h}, h.unregisteredRefusal())
	}
	if headRevision != 0 && h.revision != headRevision {
		return 0, fmt.Errorf("store %s under the head at %d, now at %d: %w", what, headRevision, h.revision, errHeadMoved)
	}
	return h.revision, nil
}

// storeFenced is step 1's store of key, a topic text, authority part or staged part of context cid
// of session sid, under the context's head at headRevision, the revision the caller's step read, or
// where that is 0 the revision its own first read finds (fencedHead). It then reads the key at the
// leader: one that holds no value takes value, and one that holds a value is left as it is, whatever
// its age. A staged part is written through the guard (createIfAbsent), at 0 or at its delete
// marker's revision, with contextHeadHeader naming the head key's subject; every other store is one
// put that expects the head key's subject at that revision. Each write waits recordAttemptWait for
// its acknowledgement. A refused write, one another write on the head subject refused while in
// flight, a value the guard finds and an unacknowledged write each start again from the head's
// read, so a write is sent again while the head is unchanged, until ctx ends, and a read that finds
// the key holding a value, where the write landed, ends there.
func (s *Service) storeFenced(ctx context.Context, conn *bus.Client, sid, cid, key string, value []byte, headRevision uint64) error {
	subject := keyPrefix() + key
	headKey, err := native.ContextHeadKeySubject(sid, cid)
	if err != nil {
		return err
	}
	staged := strings.Split(key, ".")[1] == native.ContextStagedKeyToken
	for {
		if headRevision, err = s.fencedHead(ctx, conn, sid, cid, "the key "+key, headRevision); err != nil {
			return err
		}
		_, held, err := s.keyValue(ctx, conn, contextRecordsStream, subject)
		if err != nil {
			return fmt.Errorf("read the key %s: %w", key, err)
		}
		if held {
			return nil
		}
		s.hooks.bucketWrites(ctx, subject)
		if staged {
			_, err = s.createIfAbsent(ctx, conn, contextRecordsStream, subject, kindStagedPart, func(ctx context.Context, expected uint64) (uint64, error) {
				attempt, cancel := context.WithTimeout(ctx, recordAttemptWait)
				defer cancel()
				write := bus.SubjectWrite{Subject: subject, Header: map[string][]string{contextHeadHeader: {headKey}}, Data: value}
				return conn.PublishIfLastSubjectSequence(attempt, contextRecordsStream, write, "", expected)
			})
		} else {
			attempt, cancel := context.WithTimeout(ctx, recordAttemptWait)
			_, err = conn.PutKeyIfSubjectAt(attempt, native.ContextRecordsBucket, key, value, headKey, headRevision)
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

// storeAgain is step 2's store again of key, a topic text or authority part of context cid of
// session sid that the step read at the leader holding data, more than textRestoreAge old, and the
// collector's store of an index key the head needs with the value built for it (storeIndexKeys):
// one put that expects the head key's subject at headRevision, the revision the step read
// (fencedHead), so its age starts again and its revision moves, which refuses a delete a collector
// chose before it. Every send carries data, whatever the key holds by then, so a key a collector
// deleted after the step's read is put back from the value the step read. A refused send, one
// another write on the head subject refused while in flight and an unacknowledged send are sent
// again while the head is unchanged, until ctx ends.
func (s *Service) storeAgain(ctx context.Context, conn *bus.Client, sid, cid, key string, data []byte, headRevision uint64) error {
	subject := keyPrefix() + key
	headKey, err := native.ContextHeadKeySubject(sid, cid)
	if err != nil {
		return err
	}
	for {
		if _, err := s.fencedHead(ctx, conn, sid, cid, "again the key "+key, headRevision); err != nil {
			return err
		}
		s.hooks.bucketWrites(ctx, subject)
		attempt, cancel := context.WithTimeout(ctx, recordAttemptWait)
		_, err = conn.PutKeyIfSubjectAt(attempt, native.ContextRecordsBucket, key, data, headKey, headRevision)
		cancel()
		switch {
		case errors.Is(err, bus.ErrWrongLastSequence), errors.Is(err, bus.ErrSubjectInFlight), errors.Is(err, bus.ErrUnacknowledged):
			continue
		case err != nil:
			return fmt.Errorf("store again the key %s: %w", key, err)
		}
		s.hooks.bucketStored(ctx, subject)
		return nil
	}
}

// textHolds reports whether data, a stored topic text, decodes to a topic whose digest is digest,
// the one its key names.
func textHolds(data []byte, digest string) bool {
	topic, err := listenerwire.DecodeCatchupTopicText(data)
	if err != nil {
		return false
	}
	named, err := native.TopicDigest(topic)
	return err == nil && named == digest
}

// topicKey is one key of a topic's batch (storeTopic): its subject, the value it takes where it
// holds none, and for the text the digest its key names.
type topicKey struct {
	subject string
	value   []byte
	text    bool
	digest  string
}

// storeTopic stores the text of topic of context cid of session sid, its follower index key and,
// for a topic that holds a * token, its pattern index key, in one atomic batch
// (bus.Client.PublishBatch) under the context's head at headRevision, or where that is 0 the
// revision its own first read finds (fencedHead). Every message of the batch expects the head key's
// subject at that revision, so a write of the head refuses the batch whole and no index key lands
// apart from its text. Which keys the batch carries is topicBatch's: step 1 reads the keys again
// before each send, and step 2 (again) sends what its first reads decided on every send. A batch
// that would carry nothing is not sent. A refused batch, one refused while another write that
// expects the head subject is in flight, one whose commit drew no answer within recordAttemptWait
// and one whose attempt's bound ended before its commit, which stored nothing, each start again
// from the head's read, until ctx ends. A batch the full bucket refused stored nothing and is
// refused unavailable (fullBucket).
func (s *Service) storeTopic(ctx context.Context, conn *bus.Client, sid, cid, topic string, headRevision uint64, again bool) error {
	keys, err := topicKeys(sid, cid, topic)
	if err != nil {
		return err
	}
	headKey, err := native.ContextHeadKeySubject(sid, cid)
	if err != nil {
		return err
	}
	var batch []bus.BatchMessage
	for decided := false; ; {
		if headRevision, err = s.fencedHead(ctx, conn, sid, cid, "the text of "+topic, headRevision); err != nil {
			return err
		}
		if !decided {
			if batch, err = s.topicBatch(ctx, conn, keys, headKey, headRevision, again); err != nil {
				return err
			}
			decided = again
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

// topicBatch is what a batch of keys, a topic's (topicKeys), carries fenced on the head key's
// subject headKey at headRevision, from reads of each key at the leader. For step 1 it carries each
// key that holds no value, with the value it takes, and leaves every key that holds one, whatever
// its age. For step 2 (again) it carries the text where it is older than textRestoreAge, with the
// bytes read, and each index key that holds no value, one that holds a value other than the one
// built from sid and cid, a pattern value with topic too, and one older than textRestoreAge, with
// the built value, never the value read; a text that holds no value, or bytes that are not its
// topic's, is text_missing, so no commit rests on a text that is not there.
func (s *Service) topicBatch(ctx context.Context, conn *bus.Client, keys []topicKey, headKey string, headRevision uint64, again bool) ([]bus.BatchMessage, error) {
	var batch []bus.BatchMessage
	for _, k := range keys {
		msg, held, err := s.keyValue(ctx, conn, contextRecordsStream, k.subject)
		if err != nil {
			return nil, fmt.Errorf("read the key %s: %w", k.subject, err)
		}
		data := k.value
		switch {
		case !again && held:
			continue
		case !again:
		case k.text && (!held || !textHolds(msg.Data, k.digest)):
			return nil, contextRule(native.ContextRefusalTextMissing)
		case k.text && s.now().Sub(msg.Time) <= textRestoreAge:
			continue
		case k.text:
			data = msg.Data
		case held && bytes.Equal(msg.Data, k.value) && s.now().Sub(msg.Time) <= textRestoreAge:
			continue
		}
		batch = append(batch, bus.BatchMessage{Subject: k.subject, Data: data, ExpectedSubjectSeq: headRevision, ExpectedSubject: headKey})
	}
	return batch, nil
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
	keys := []topicKey{{subject: keyPrefix() + textKey, value: text, text: true, digest: digest}, {subject: keyPrefix() + followerKey, value: follower}}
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
