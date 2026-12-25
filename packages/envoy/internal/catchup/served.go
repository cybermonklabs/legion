package catchup

import (
	"context"
	"errors"
	"time"

	"github.com/sjawhar/envoy/internal/bus"
	"github.com/sjawhar/envoy/listenerwire"
	"github.com/sjawhar/envoy/listenerwire/native"
)

const (
	// servedEvery is how often a serving replica reads its served key again and stores its
	// marker where the key holds no marker of catch-up's (keepServed).
	servedEvery = time.Minute
	// servedRetry is how long a replica that serves nothing waits after a store of its marker
	// that was refused, or whose outcome is unknown, before it tries again (storeServed).
	servedRetry = time.Second
	// expectedLastSubjectSequence is the header a KV create or update sends, which the stream
	// keeps on the message it stores, and which no record the server stores as its own carries.
	expectedLastSubjectSequence = "Nats-Expected-Last-Subject-Sequence"
	// servedStoredLine is the line each store of the served marker logs.
	servedStoredLine = "catch-up stored its served marker"
)

// servedSubject is the subject of the served key in envoy_context_records.
var servedSubject = keyPrefix() + listenerwire.CatchupServedKey

// storeServed stores the served marker (writeServed) once the replica has read the confirmation
// record in a form it takes and its hub check passes, and tries again every servedRetry while a
// store is refused or its outcome is unknown, until one stands or ctx ends. A replica serves nothing
// meanwhile: the caller serves once it returns nil. wait has the first try wait servedRetry too, for
// a caller whose own store just failed.
func (s *Service) storeServed(ctx context.Context, wait bool) error {
	for {
		if ready, held := s.causesHold(servingRecordForm); !ready {
			select {
			case <-ctx.Done():
				return ctx.Err()
			case <-held:
			}
			wait = false
			continue
		}
		if wait {
			timer := time.NewTimer(servedRetry)
			select {
			case <-ctx.Done():
				timer.Stop()
				return ctx.Err()
			case <-timer.C:
			}
		}
		if s.servedStored(ctx) == nil {
			return nil
		}
		wait = true
	}
}

// servedStored is one try of storeServed: nil once the marker stands on the served key,
// errStoresHeld while the replica may store nothing, and otherwise why its store failed.
func (s *Service) servedStored(ctx context.Context) error {
	if err := s.holdStores(ctx); err != nil {
		return err
	}
	err := s.writeServed(ctx)
	if err != nil && ctx.Err() == nil {
		s.logger.Warn("catch-up's store of its served marker failed; it tries again", "error", err)
	}
	return err
}

// keepServed reads the served key again at each due, a timer of servedEvery, while the replica
// serves, and stores its marker the same way as at its start (writeServed), until ctx ends. A
// replica that serves nothing, or whose hub check refuses, stores nothing (mayWork).
func (s *Service) keepServed(ctx context.Context, due <-chan time.Time, stop func()) {
	for {
		select {
		case <-ctx.Done():
			stop()
			return
		case <-due:
		}
		stop()
		if s.mayWork(ctx) {
			if err := s.writeServed(ctx); err != nil && ctx.Err() == nil {
				s.logger.Warn("catch-up's store of its served marker failed; it reads the key again at the next due", "error", err)
			}
		}
		due, stop = s.hooks.servedTick(ctx, servedEvery)
	}
}

// writeServed makes the served key hold catch-up's marker, on the pinned connection that stands at
// its start, with no admission, since the key matches neither filter of the bucket's source. It
// creates the key through the guard (createIfAbsent), at 0 or at a delete or purge marker's
// revision. Over a value it reads the key at the stream's leader: catch-up's marker
// (isServedMarker), its own or another replica's, stands, and any other put, a record the server
// stored as its own among them, is written over at its revision. Each store logs the sequence it
// replaced. A refused write, one with no acknowledgement and a key that moved between the reads are
// errors, which the caller meets by reading the key again.
func (s *Service) writeServed(ctx context.Context) error {
	conn, err := s.pinned()
	if err != nil {
		return err
	}
	body, err := listenerwire.EncodeCatchupServedMarker(listenerwire.CatchupServedMarker{ServedAt: s.now().UTC()})
	if err != nil {
		return err
	}
	write := func(ctx context.Context, expected uint64) (uint64, error) {
		attempt, cancel := context.WithTimeout(ctx, s.hooks.recordAttemptWait())
		defer cancel()
		if err := s.hooks.conditional(attempt, kindServed, servedSubject, expected); err != nil {
			return 0, err
		}
		stored, err := conn.UpdateKey(attempt, native.ContextRecordsBucket, listenerwire.CatchupServedKey, body, expected)
		if err == nil {
			s.logger.Info(servedStoredLine, "sequence", stored, "replaced", expected)
		}
		return stored, err
	}
	_, err = s.createIfAbsent(ctx, conn, contextRecordsStream, servedSubject, kindServed, write)
	if found := (*bus.SubjectExistsError)(nil); !errors.As(err, &found) {
		return err
	}
	read, err := conn.ReadKeyFromLeader(ctx, native.ContextRecordsBucket, listenerwire.CatchupServedKey)
	if err != nil {
		return err
	}
	switch {
	case isServedMarker(read):
		return nil
	case read.Kind == bus.LeaderPut || read.Kind == bus.LeaderServerWritten:
		_, err = write(ctx, read.Revision)
		return err
	}
	return errors.New("the served key held a value at the guard's read and none at the leader's read after it")
}

// isServedMarker reports whether read, the served key read at its stream's leader, is catch-up's
// marker: a writer's put that holds the expectation a KV create or update stores, which a record
// the server stores as its own lacks or follows with headers of its own, and whose body decodes
// strictly as the marker.
func isServedMarker(read bus.LeaderEntry) bool {
	if read.Kind != bus.LeaderPut || read.WrittenByServer() || len(read.Header[expectedLastSubjectSequence]) == 0 {
		return false
	}
	_, err := listenerwire.DecodeCatchupServedMarker(read.Value)
	return err == nil
}
