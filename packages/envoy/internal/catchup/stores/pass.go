package stores

import (
	"context"
	"strings"
	"sync"
	"time"

	"github.com/nats-io/nats.go"

	"github.com/sjawhar/envoy/internal/bus"
)

const passWait = 5 * time.Second

// Pass reads the records of many sessions between two questions for the state of their stream, where a Store asks for it
// after each record. So a takeover of thousands of sessions doesn't wait in line for those answers. What a Pass gives
// counts only once End has given no error.
type Pass struct {
	s          *Store
	connection reconnects
	before     bus.StreamInfo
	names      bus.StreamInfo
	replaced   map[string]bool

	mu      sync.Mutex
	last    uint64
	indexes []bus.StreamInfo
}

// Begin asks the leader which sessions have a record of replaced names, so that a Pass reads none that is missing. It
// takes no state from before the highest one that the process has seen of the same store: after a broken link a former
// leader still answers for up to 20 seconds, and where the state and the names both come from there, End finds nothing
// wrong with them. A store that gives lower numbers for 30 seconds has lost its end, and counts. No names at all look
// like the answer to a question for the state alone, so they count only when the leader gives none twice.
func (s *Store) Begin(ctx context.Context) (*Pass, error) {
	p := &Pass{s: s, connection: s.connection(), replaced: make(map[string]bool)}
	highest := s.highestInfo(recordsStream)
	var err error
	if p.before, err = s.recordsInfo(ctx); err != nil {
		return nil, err
	}
	if highest.ID != "" {
		if err := sameStore(highest, p.before); err != nil {
			return nil, err
		}
	}
	prefix := recordsSubject + "replaced."
	for asked := 0; asked < 2 && len(p.replaced) == 0; asked++ {
		subjects, names, err := bus.ListSubjectsInfo(ctx, s.api, recordsStream, prefix+"*")
		if err != nil {
			return nil, err
		}
		for _, subject := range subjects {
			p.replaced[strings.TrimPrefix(subject, prefix)] = true
		}
		p.names = names
	}
	return p, nil
}

// passRequests are the questions of a Pass. One for a message goes over the inbox that all questions of the connection
// share, and costs one message each way. A Store's question has an inbox of its own, and two more turns to the server
// prove that it stood and that the question went out. A Pass needs neither, since a read can be asked again, and End
// judges the connection.
type passRequests struct{ store *Store }

func (r passRequests) RequestWithContext(ctx context.Context, subject string, body []byte) (*nats.Msg, error) {
	s := r.store
	if strings.Contains(subject, infoRequest) {
		return s.RequestWithContext(ctx, subject, body)
	}
	conn, err := s.conns.toStreamOf(subject)
	if err != nil {
		return nil, err
	}
	return inPlace(ctx, s.places, s.kind, func() (*nats.Msg, error) {
		return s.asks.Request(ctx, "STREAM.MSG.GET", func(ctx context.Context) (*nats.Msg, error) {
			ctx, cancel := context.WithTimeout(ctx, passWait)
			defer cancel()
			return askInfo(ctx, func(question context.Context) (*nats.Msg, error) {
				return conn.RequestWithContext(question, subject, body)
			})
		})
	})
}

func (p *Pass) read(ctx context.Context, key string) (Record, error) {
	if err := checkRecordSize(key, nil); err != nil {
		return Record{}, err
	}
	api := p.s.passAPI
	api.Indexed = func(index bus.StreamInfo) {
		p.mu.Lock()
		defer p.mu.Unlock()
		p.indexes = append(p.indexes, index)
	}
	got, _, err := p.s.lastRecord(ctx, api, key, p.before.ID, false)
	if err != nil {
		return Record{}, err
	}
	p.mu.Lock()
	defer p.mu.Unlock()
	p.last = max(p.last, got.last)
	return Record{Key: key, StoreID: p.before.ID, Recovery: RecoveryOf(p.before), Value: got.value, connection: p.connection}, nil
}

// ReadListCopy is the Store's.
func (p *Pass) ReadListCopy(ctx context.Context, session string) (Record, ListCopy, error) {
	return listCopyIn(session, func(key string) (Record, error) { return p.read(ctx, key) })
}

// ReadReplaced is the Store's.
func (p *Pass) ReadReplaced(ctx context.Context, session string) (Record, Replaced, error) {
	return replacedIn(session, func(key string) (Record, error) {
		if !p.replaced[session] {
			return Record{Key: key, StoreID: p.before.ID, Recovery: RecoveryOf(p.before), connection: p.connection}, nil
		}
		return p.read(ctx, key)
	})
}

// End proves that every answer since Begin came from one store, which still holds all that it gave, on the same connections.
func (p *Pass) End(ctx context.Context) error {
	after, err := p.s.recordsInfo(ctx)
	if err != nil {
		return err
	}
	p.mu.Lock()
	defer p.mu.Unlock()
	for _, index := range append(p.indexes, p.names) {
		if err := indexBetween(p.before, index, after); err != nil {
			return err
		}
	}
	if p.last > after.State.LastSeq {
		return bus.ErrStreamWentBack
	}
	return p.s.sameConnection(p.connection)
}
