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
// put that expects the head key's subject at that revision, so the first put under its step's
// revision is sent with no read of the head, which a head that moved refuses. Each write waits
// recordAttemptWait from its send for its acknowledgement, under an attempt that ctx's end does not
// end (sendChargedStore): at ctx's end the store returns at once and the write's answer decides its
// charge. A refused write, one another write on the head subject refused while in flight, a value
// the guard finds and an unacknowledged write each start again from the head's read, so a write is
// sent again while the head is unchanged, until ctx ends, and a read that finds the key holding a
// value, where the write landed, ends there.
func (s *Service) storeFenced(ctx context.Context, conn *bus.Client, sid, cid, key string, value []byte, headRevision uint64) error {
	ctx, cancelWrite := headWriteContext(ctx)
	defer cancelWrite()
	subject := keyPrefix() + key
	headKey, err := native.ContextHeadKeySubject(sid, cid)
	if err != nil {
		return err
	}
	staged := strings.Split(key, ".")[1] == native.ContextStagedKeyToken
	for read := headRevision == 0 || staged; ; read = true {
		if err := headWriteError(ctx); err != nil {
			return err
		}
		if read {
			if headRevision, err = s.fencedHead(ctx, conn, sid, cid, "the key "+key, headRevision); err != nil {
				return err
			}
		}
		_, held, err := s.keyValue(ctx, conn, contextRecordsStream, subject)
		if err != nil {
			return fmt.Errorf("read the key %s: %w", key, err)
		}
		if held {
			return nil
		}
		if err := s.chargeContextStores(ctx, conn, sid, cid, []contextStoreUnit{{keys: []topicKey{{subject: subject, value: value}}, part: strings.Split(key, ".")[1] != native.ContextTopicKeyToken}}); err != nil {
			return err
		}
		if err := s.checkChargedStore(ctx, subject); err != nil {
			return err
		}
		if !staged {
			err = s.hooks.conditional(ctx, fencedKind(key), subject, headRevision)
		}
		if staged {
			_, err = s.createIfAbsent(ctx, conn, contextRecordsStream, subject, kindStagedPart, func(ctx context.Context, expected uint64) (uint64, error) {
				s.hooks.bucketWrites(ctx, subject)
				if err := s.beforeBucketSend(ctx, subject, false); err != nil {
					return 0, err
				}
				if err := s.hooks.conditional(ctx, kindStagedPart, subject, expected); err != nil {
					return 0, err
				}
				write := bus.SubjectWrite{Subject: subject, Header: map[string][]string{contextHeadHeader: {headKey}}, Data: value}
				return 0, s.sendChargedStore(ctx, []string{subject}, func(attempt context.Context, dispatched func()) error {
					_, err := conn.PublishIfLastSubjectSequenceSent(attempt, contextRecordsStream, write, "", expected, dispatched)
					return err
				})
			})
		} else if err == nil {
			s.hooks.bucketWrites(ctx, subject)
			if err = s.beforeBucketSend(ctx, subject, false); err == nil {
				err = s.sendChargedStore(ctx, []string{subject}, func(attempt context.Context, dispatched func()) error {
					_, err := conn.PublishIfLastSubjectSequenceSent(attempt, contextRecordsStream, bus.SubjectWrite{Subject: subject, Data: value}, headKey, headRevision, dispatched)
					return err
				})
			}
		}
		if errors.Is(err, bus.ErrUnacknowledged) {
			s.contextStoreUnanswered(ctx, []string{subject})
		}
		switch {
		case errors.Is(err, bus.ErrWrongLastSequence), errors.Is(err, bus.ErrSubjectInFlight), errors.Is(err, bus.ErrSubjectExists), errors.Is(err, bus.ErrUnacknowledged):
			continue
		case err != nil:
			return fmt.Errorf("store the key %s: %w", key, err)
		}
		s.hooks.bucketStored(ctx, subject)
		s.contextStoreAcknowledged(ctx, subject)
		return nil
	}
}

// storeAgain is step 2's store again of key, a topic text or authority part of context cid of
// session sid that the step read at the leader holding data, more than textRestoreAge old: one put
// that expects the head key's subject at headRevision, the revision the step read (fencedHead), so
// its age starts again and its revision moves, which refuses a delete a collector chose before it.
// Every send carries data, whatever the key holds by then, so a key a collector deleted after the
// step's read is put back from the value the step read. A refused send, one another write on the
// head subject refused while in flight and an unacknowledged send are sent again while the head is
// unchanged, until ctx ends.
func (s *Service) storeAgain(ctx context.Context, conn *bus.Client, sid, cid, key string, data []byte, headRevision uint64) error {
	ctx, cancelWrite := headWriteContext(ctx)
	defer cancelWrite()
	subject := keyPrefix() + key
	headKey, err := native.ContextHeadKeySubject(sid, cid)
	if err != nil {
		return err
	}
	for {
		if _, err := s.fencedHead(ctx, conn, sid, cid, "again the key "+key, headRevision); err != nil {
			return err
		}
		unlock, err := heldWrite(ctx)
		if err != nil {
			return err
		}
		s.hooks.bucketWrites(ctx, subject)
		if err = s.beforeBucketSend(ctx, subject, false); err == nil {
			attempt, cancel := context.WithTimeout(ctx, s.hooks.recordAttemptWait())
			if err = s.hooks.conditional(attempt, fencedKind(key), subject, headRevision); err == nil {
				_, err = conn.PutKeyIfSubjectAt(attempt, native.ContextRecordsBucket, key, data, headKey, headRevision)
			}
			cancel()
		}
		unlock()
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
	_, held := textTopic(data, digest)
	return held
}

// textTopic is the topic data, a stored topic text, holds where its digest is digest, the one its
// key names.
func textTopic(data []byte, digest string) (string, bool) {
	topic, err := listenerwire.DecodeCatchupTopicText(data)
	if err != nil {
		return "", false
	}
	named, err := native.TopicDigest(topic)
	return topic, err == nil && named == digest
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
// for a topic that holds a * token, its pattern index key (keys, topicKeys), in one atomic batch
// (bus.Client.PublishBatch) under the context's head at headRevision, the revision the caller read.
// Every message of the batch expects the head key's subject at that revision, so a write of the
// head refuses the batch whole and no index key lands apart from its text. Which keys the batch
// carries is topicBatch's: its first send carries first, what the caller's reads of the keys decided
// (topicBatches), or where first is nil what its own reads decide, and reads no head, which a head
// that moved refuses; step 1 reads the keys again before each later send, and step 2 (again) sends
// what its first reads decided on every send. A batch that would carry nothing is not sent. The
// keys a batch stores that held no value are charged before it is sent: every key of step 1's
// batch, and each index key of step 2's, which a step 2 that finds the text stored stores where it
// is missing, while step 2's store again of a key that holds a value is free. A batch that carries
// a charged key is sent under an attempt that ctx's end does not end (sendChargedStore): at ctx's
// end the store returns at once and the batch's answer decides its charge. A refused batch, one
// refused while another write that expects the head subject is in flight, one whose commit drew no
// answer within recordAttemptWait and one whose attempt's bound ended before its commit, which
// stored nothing, each start again from the head's read (fencedHead), which ends the store with
// errHeadMoved where the head moved, until ctx ends. A batch the full bucket refused stored nothing
// and is refused unavailable (fullBucket).
func (s *Service) storeTopic(ctx context.Context, conn *bus.Client, sid, cid, topic string, keys []topicKey, headRevision uint64, again bool, first *topicDecision) error {
	ctx, cancelWrite := headWriteContext(ctx)
	defer cancelWrite()
	headKey, err := native.ContextHeadKeySubject(sid, cid)
	if err != nil {
		return err
	}
	var batch []bus.BatchMessage
	for retry := false; ; retry = true {
		if err := headWriteError(ctx); err != nil {
			return err
		}
		if retry {
			if _, err := s.fencedHead(ctx, conn, sid, cid, "the text of "+topic, headRevision); err != nil {
				return err
			}
		}
		if first == nil || retry && !again {
			decided, err := s.topicBatches(ctx, conn, [][]topicKey{keys}, again)
			if err != nil {
				return err
			}
			first = &decided[0]
		}
		if first.err != nil {
			return first.err
		}
		batch = first.batch
		for n := range batch {
			batch[n].ExpectedSubject, batch[n].ExpectedSubjectSeq = headKey, headRevision
		}
		if len(batch) == 0 {
			return nil
		}
		var charged []string
		if !again {
			if err := s.chargeContextStores(ctx, conn, sid, cid, []contextStoreUnit{{keys: keys}}); err != nil {
				return err
			}
			for _, msg := range batch {
				charged = append(charged, msg.Subject)
			}
		} else if len(first.missing) > 0 {
			if err := s.chargeContextStores(ctx, conn, sid, cid, []contextStoreUnit{{keys: first.missing}}); err != nil {
				return err
			}
			for _, key := range first.missing {
				charged = append(charged, key.subject)
			}
		}
		for _, subject := range charged {
			if err := s.checkChargedStore(ctx, subject); err != nil {
				return err
			}
		}
		for _, msg := range batch {
			s.hooks.bucketWrites(ctx, msg.Subject)
		}
		if refused := s.fencedBatchRefused(ctx, batch, keys[0].subject, headRevision); refused != nil {
			if errors.Is(refused, bus.ErrBatchConflict) || errors.Is(refused, bus.ErrBatchBusy) {
				continue
			}
			return s.fullBucket(fmt.Errorf("store the text of %s with its index keys: %w", topic, refused))
		}
		if err := s.beforeBucketSend(ctx, batch[0].Subject, true); err != nil {
			if errors.Is(err, bus.ErrBatchBusy) || errors.Is(err, bus.ErrSubjectInFlight) {
				continue
			}
			return err
		}
		if len(charged) == 0 {
			attempt, cancel := context.WithTimeout(ctx, s.hooks.recordAttemptWait())
			_, err = conn.PublishBatch(attempt, contextRecordsStream, batch)
			cancel()
		} else {
			err = s.sendChargedStore(ctx, charged, func(attempt context.Context, _ func()) error {
				_, err := conn.PublishBatchSentWithin(attempt, ctx, contextRecordsStream, batch)
				return err
			})
			if errors.Is(err, bus.ErrUnacknowledged) {
				s.contextStoreUnanswered(ctx, charged)
			}
		}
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
		for _, subject := range charged {
			s.contextStoreAcknowledged(ctx, subject)
		}
		return nil
	}
}

// topicDecision is what a topic's batch carries (topicBatch), or the refusal that decided it, and
// for step 2 each index key of the batch that holds no value, which storeTopic charges.
type topicDecision struct {
	batch   []bus.BatchMessage
	missing []topicKey
	err     error
}

// topicBatches is topicBatch for each of topics, the keys of a topic's batch each (topicKeys), from
// reads of the keys at the leader, at most keyReadsInFlight in flight (readContextKeys): each text
// first, then the index keys of each topic whose text does not decide its batch alone, a text that
// holds no value for step 1 and one that holds a value for step 2 (again).
func (s *Service) topicBatches(ctx context.Context, conn *bus.Client, topics [][]topicKey, again bool) ([]topicDecision, error) {
	subjects := make([]string, len(topics))
	for n, keys := range topics {
		subjects[n] = keys[0].subject
	}
	texts, err := s.readContextKeys(ctx, conn, subjects)
	if err != nil {
		return nil, err
	}
	subjects = subjects[:0]
	for n, keys := range topics {
		if texts[n].held == again {
			for _, k := range keys[1:] {
				subjects = append(subjects, k.subject)
			}
		}
	}
	indexes, err := s.readContextKeys(ctx, conn, subjects)
	if err != nil {
		return nil, err
	}
	decided := make([]topicDecision, len(topics))
	for n, keys := range topics {
		read := []keyHeld{texts[n]}
		if texts[n].held == again {
			read, indexes = append(read, indexes[:len(keys)-1]...), indexes[len(keys)-1:]
		}
		decided[n].batch, decided[n].missing, decided[n].err = s.topicBatch(keys, read, again)
	}
	return decided, nil
}

// topicBatch is what a batch of keys, a topic's (topicKeys), carries from read, what the leader held
// in each key in order, which need not hold the index keys after a text that decides the batch. For
// step 1 it carries each key that holds no value, with the value it takes, and nothing where the
// text holds a value, whatever its age. For step 2 (again) it carries the text where it is older
// than textRestoreAge, with the bytes read, and each index key that holds no value, one that holds
// a value other than the one built from sid and cid, a pattern value with topic too, and one older
// than textRestoreAge, with the built value, never the value read, and answers too each index key
// of the batch that holds no value; a text that holds no value, or bytes that are not its topic's,
// is text_missing, so no commit rests on a text that is not there.
func (s *Service) topicBatch(keys []topicKey, read []keyHeld, again bool) ([]bus.BatchMessage, []topicKey, error) {
	var batch []bus.BatchMessage
	var missing []topicKey
	for n, k := range keys {
		msg, held := read[n].msg, read[n].held
		if !again && k.text && held {
			return nil, nil, nil
		}
		data := k.value
		switch {
		case !again && held:
			continue
		case !again:
		case k.text && (!held || !textHolds(msg.Data, k.digest)):
			return nil, nil, contextRule(native.ContextRefusalTextMissing)
		case k.text && s.now().Sub(msg.Time) <= s.hooks.textRestoreAge():
			continue
		case k.text:
			data = msg.Data
		case !held:
			missing = append(missing, k)
		case bytes.Equal(msg.Data, k.value) && s.now().Sub(msg.Time) <= s.hooks.textRestoreAge():
			continue
		}
		batch = append(batch, bus.BatchMessage{Subject: k.subject, Data: data})
	}
	return batch, missing, nil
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
// the head a read of it finds (ensureKey, storePartTopic): a registration whose head key a collector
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
