package catchup

import (
	"context"
	"errors"
	"fmt"
	"time"

	"github.com/sjawhar/envoy/internal/bus"
	"github.com/sjawhar/envoy/listenerwire/native"
)

// A topic text, an authority part and a staged part name their context only by the <ckey> digest in
// their key, so only the context's head key lets the collector find them, and the collector's last
// write of a context deletes that head key. Each side of that race is one append conditional on the
// bucket stream's last sequence G, read before the side's reads at the leader. A store of such a key
// (storeFenced) reads, after its G, that the head key holds a value; the collector's head deletion
// reads, after its G, that the context holds no live key (collect.go). Whichever append comes second
// is refused: a key stored first shows in the collector's read or moves its G, and a head deleted
// first moves the writer's G, whose next read finds no head and stores nothing. A one-sided fence
// leaves an orphan either way: a writer that read the head before its deletion and appends after
// it, or a key appended after the collector's read.

// errNoLiveHead is a store of a context's key refused because the context's head key holds no value:
// it stored nothing, and a registration stores its creation record again before it stores the key.
var errNoLiveHead = errors.New("the context's head key holds no value")

// storeFenced stores key, a topic text, authority part or staged part of context cid of session sid,
// by one append conditional on the bucket stream's last sequence G and on the key's own last
// revision: 0 for a key that holds no message, a delete marker's revision where one stands. An
// empty key takes value, and nothing where value is nil; a key that holds a value no older than age
// is left as it is, and an older one is stored again with its own bytes, so its age starts again.
// A key that needs no store needs no fence, so the key is read once before G, and most stores of a
// change end there. Between G and the append it only reads, at the leader: the head key, which must
// hold a value, a head or a creation record, else it stores nothing and is errNoLiveHead beside the
// refusal of a context with no head, and which must still hold headRevision where that is not 0,
// else it stores nothing and is errHeadMoved, so a retirement that lands after the collector proved
// the head is not refreshed under; then the key again. Each append waits recordAttemptWait for
// its acknowledgement; a refused or unacknowledged one starts again, and its first read finds the
// key young where the append landed.
func (s *Service) storeFenced(ctx context.Context, conn *bus.Client, sid, cid, key string, value []byte, age time.Duration, headRevision uint64) error {
	subject := keyPrefix() + key
	decide := func() (revision uint64, data []byte, store bool, err error) {
		msg, err := conn.LastBySubject(ctx, contextRecordsStream, subject)
		switch {
		case errors.Is(err, bus.ErrNoMessage):
			return 0, value, value != nil, nil
		case err != nil:
			return 0, nil, false, fmt.Errorf("read the key %s: %w", key, err)
		case markerMessage(msg):
			return msg.Sequence, value, value != nil, nil
		case s.now().Sub(msg.Time) <= age:
			return 0, nil, false, nil
		}
		return msg.Sequence, msg.Data, true, nil
	}
	for {
		if _, _, store, err := decide(); err != nil || !store {
			return err
		}
		g, err := s.bucketLast(ctx, conn)
		if err != nil {
			return err
		}
		h, err := s.readHead(ctx, conn, sid, cid)
		if err != nil {
			return err
		}
		if h.revision == 0 || h.marker {
			return fmt.Errorf("store the key %s: %w: %w", key, errNoLiveHead, h.unregisteredRefusal())
		}
		if headRevision != 0 && h.revision != headRevision {
			return fmt.Errorf("store the key %s under the head at %d, now at %d: %w", key, headRevision, h.revision, errHeadMoved)
		}
		revision, data, store, err := decide()
		if err != nil || !store {
			return err
		}
		s.hooks.bucketWrites(ctx, subject)
		attempt, cancel := context.WithTimeout(ctx, recordAttemptWait)
		if revision == 0 {
			_, err = conn.CreateKeyAtStreamSequence(attempt, native.ContextRecordsBucket, key, data, g)
		} else {
			_, err = conn.UpdateKeyAtStreamSequence(attempt, native.ContextRecordsBucket, key, data, revision, g)
		}
		cancel()
		switch {
		case errors.Is(err, bus.ErrWrongLastSequence), errors.Is(err, bus.ErrUnacknowledged):
			continue
		case err != nil:
			return fmt.Errorf("store the key %s: %w", key, err)
		}
		s.hooks.bucketStored(ctx, subject)
		return nil
	}
}

// ensureChangeKey is ensureKey for a change of context cid of session sid: a registration whose head
// key a collector deleted stores its creation record again (prepareRegistrationHead) and then the
// key, and any other change is refused as a context with no head key is.
func (s *Service) ensureChangeKey(ctx context.Context, conn *bus.Client, sid, cid string, registration bool, key string, value []byte) error {
	for {
		err := s.ensureKey(ctx, conn, sid, cid, key, value)
		if !registration || !errors.Is(err, errNoLiveHead) {
			return err
		}
		if err := s.prepareRegistrationHead(ctx, sid, cid); err != nil {
			return err
		}
	}
}
