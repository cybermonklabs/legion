package catchup

import (
	"context"
	"errors"
	"fmt"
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

// storeServed stores the served marker (writeServed) once the hub check passes, and tries again
// every servedRetry while a store is refused or its outcome is unknown, until one stands or ctx
// ends. A replica serves nothing meanwhile: the caller serves once it returns nil. wait has the
// first try wait servedRetry too, for a caller whose own try just failed.
func (s *Service) storeServed(ctx context.Context, wait bool) error {
	for {
		if wait {
			timer := time.NewTimer(servedRetry)
			select {
			case <-ctx.Done():
				timer.Stop()
				return ctx.Err()
			case <-timer.C:
			}
		}
		wait = true
		if s.servedStored(ctx) {
			return nil
		}
	}
}

// servedStored is one try of storeServed: whether the hub check passes and the marker then stands
// on the served key.
func (s *Service) servedStored(ctx context.Context) bool {
	if !s.checkHub(ctx) {
		return false
	}
	if err := s.writeServed(ctx); err != nil {
		if ctx.Err() == nil {
			s.logger.Warn("catch-up's store of its served marker failed; it tries again", "error", err)
		}
		return false
	}
	return true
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
		attempt, cancel := context.WithTimeout(ctx, recordAttemptWait)
		defer cancel()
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
	kv, err := bus.OpenKeyValue(ctx, conn.Connection(), conn.JS(), native.ContextRecordsBucket)
	if err != nil {
		return fmt.Errorf("open %s to read the served key: %w", native.ContextRecordsBucket, err)
	}
	read, err := kv.ReadFromLeader(ctx, listenerwire.CatchupServedKey)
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
	if read.Kind != bus.LeaderPut || read.WrittenByServer() || len(read.Header.Values(expectedLastSubjectSequence)) == 0 {
		return false
	}
	_, err := listenerwire.DecodeCatchupServedMarker(read.Value)
	return err == nil
}
