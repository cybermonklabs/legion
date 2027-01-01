package stores

import (
	"context"
	"errors"
	"slices"
	"strings"
	"sync"

	"github.com/sjawhar/envoy/internal/bus"
)

var sessionKinds = []string{"session", "replaced", "list", "look"}

type absence struct {
	store      string
	last       uint64
	connection reconnects
}

type absences struct {
	mu    sync.Mutex
	known map[string]absence
}

func (a *absences) of(key, store string, connection reconnects) (last uint64, proven bool) {
	a.mu.Lock()
	defer a.mu.Unlock()
	known, proven := a.known[key]
	return known.last, proven && known.store == store && known.connection == connection
}

func (a *absences) note(session string, index bus.SubjectIndex, connection reconnects) {
	a.mu.Lock()
	defer a.mu.Unlock()
	if a.known == nil {
		a.known = make(map[string]absence)
	}
	for _, kind := range sessionKinds {
		key := kind + "." + session
		if index.Lacks(recordsSubject + key) {
			a.known[key] = absence{store: index.Info.ID, last: index.Info.State.LastSeq, connection: connection}
		} else {
			delete(a.known, key)
		}
	}
}

func (a *absences) forget(key string) {
	a.mu.Lock()
	defer a.mu.Unlock()
	delete(a.known, key)
}

func (s *Store) asksOncePerSession(key string) (session string, once bool) {
	kind, session, _ := strings.Cut(key, ".")
	lastsForAPass := s.kind == Duties || s.kind == Backlog || s.kind == Readiness
	return session, !lastsForAPass && slices.Contains(sessionKinds, kind)
}

func (s *Store) lastRecord(ctx context.Context, api bus.JetStreamAPI, key, store string) (got readFacts[bus.StreamValue], asked *bus.SubjectIndex, err error) {
	subject := recordsSubject + key
	if session, once := s.asksOncePerSession(key); once {
		got.value, err = bus.FindLastValue(ctx, api, recordsStream, subject)
		if !errors.Is(err, bus.ErrNoMessage) {
			got.last = got.value.Seq
			return got, nil, err
		}
		if last, proven := s.absences.of(key, store, s.connection()); proven {
			return readFacts[bus.StreamValue]{last: last}, nil, nil
		}
		index, err := bus.ReadSubjectIndex(ctx, api, recordsStream, recordsSubject+"*."+session)
		if err != nil || index.Lacks(subject) {
			return readFacts[bus.StreamValue]{}, &index, err
		}
		asked = &index
	}
	got.value, err = bus.LastValue(ctx, api, recordsStream, subject, "catchup")
	got.last = got.value.Seq
	return got, asked, err
}
