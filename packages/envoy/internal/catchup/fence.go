package catchup

import (
	"context"
	"errors"
	"fmt"
	"strings"
	"time"

	"github.com/sjawhar/envoy/internal/bus"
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
// names its head in a header, since no expectation of the head carries that name with it.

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

// ensureChangeKey is ensureKey for a part request of context cid of session sid, under the head its
// first read finds: a registration whose head key a collector deleted stores its creation record
// again (prepareRegistrationHead) and then the key, and any other change is refused as a context
// with no head key is, once the read fence over the head it read is acknowledged
// (answerNoLiveHead); a fence a newer head refused starts again from the head's read.
func (s *Service) ensureChangeKey(ctx context.Context, conn *bus.Client, sid, cid string, registration bool, key string, value []byte) error {
	for {
		err := s.ensureKey(ctx, conn, sid, cid, key, value, 0)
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
