package stores

import (
	"context"
	"errors"
	"slices"
	"strings"
	"sync"

	"github.com/cybermonklabs/legion/packages/envoy/bus"
)

var sessionKinds = []string{"session", "replaced", "list", "look"}

type absence struct {
	mayStand   bool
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
	known, asked := a.known[key]
	return known.last, asked && !known.mayStand && known.store == store && known.connection == connection
}

func (a *absences) note(session string, index bus.SubjectIndex, connection reconnects) {
	a.mu.Lock()
	defer a.mu.Unlock()
	for _, kind := range sessionKinds {
		key := kind + "." + session
		if !a.known[key].mayStand {
			a.put(key, absence{mayStand: !index.Lacks(recordsSubject + key), store: index.Info.ID, last: index.Info.State.LastSeq, connection: connection})
		}
	}
}

func (a *absences) disprove(key string) {
	a.mu.Lock()
	defer a.mu.Unlock()
	a.put(key, absence{mayStand: true})
}

func (a *absences) put(key string, known absence) {
	if a.known == nil {
		a.known = make(map[string]absence)
	}
	a.known[key] = known
}

func (s *Store) asksOncePerSession(key string) (session string, once bool) {
	kind, session, _ := strings.Cut(key, ".")
	return session, s.kind != Duties && slices.Contains(sessionKinds, kind)
}

func (s *Store) lastRecord(ctx context.Context, api bus.JetStreamAPI, key, store string, again bool) (got readFacts[bus.StreamValue], asked *bus.SubjectIndex, err error) {
	subject := recordsSubject + key
	if session, once := s.asksOncePerSession(key); once {
		got.value, err = bus.FindLastValue(ctx, api, recordsStream, subject)
		if !errors.Is(err, bus.ErrNoMessage) {
			if err == nil {
				s.absences.disprove(key)
			}
			got.last = got.value.Seq
			return got, nil, err
		}
		if last, proven := s.absences.of(key, store, s.connection()); proven && !again {
			return readFacts[bus.StreamValue]{last: last}, nil, nil
		}
		index, err := bus.ReadSubjectIndex(ctx, api, recordsStream, recordsSubject+"*."+session)
		if err != nil || index.Lacks(subject) {
			return readFacts[bus.StreamValue]{}, &index, err
		}
		s.absences.disprove(key)
		asked = &index
	}
	got.value, err = bus.LastValue(ctx, api, recordsStream, subject, "catchup")
	got.last = got.value.Seq
	return got, asked, err
}
