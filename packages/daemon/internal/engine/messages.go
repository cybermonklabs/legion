package engine

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"sync"
	"time"
	"unicode/utf8"

	"github.com/sjawhar/legion/daemon/internal/platform/pg"
)

const (
	// PumpBatch is how many due messages one pump round reads and delivers at most.
	PumpBatch = 64
	// MaxMessageHandlers bounds the handler registry independently of a pump batch.
	MaxMessageHandlers = 64
	// PayloadMax is the largest message payload, in bytes of JSON.
	PayloadMax = 64 << 10
	// PumpPoll is the longest the pump waits for a wake before it reads again.
	PumpPoll = 30 * time.Second
	// PumpRetryFirst is the minimum delay after a failed pump round.
	PumpRetryFirst = time.Second
	// PumpRetryMax is the longest a failed delivery waits before its next attempt.
	PumpRetryMax = 5 * time.Minute
)

var (
	// ErrNoProject is Send's refusal on an engine with no project, and Pump's.
	ErrNoProject = errors.New("engine: the engine has no project, so it sends and pumps no message")
	// ErrPayloadTooLarge is Send's refusal of a payload longer than PayloadMax.
	ErrPayloadTooLarge = errors.New("engine: a message payload is longer than PayloadMax")
)

// MessageKind names what a message asks of the key it is sent to.
type MessageKind string

// MessageHandler handles one kind of message, in a task on the key the message was sent to.
type MessageHandler struct {
	Kind   MessageKind
	Owner  Owner
	Handle func(ctx context.Context, tx pg.Tx, to Key, payload []byte) error
}

// Send queues, in the task's transaction tx, a message of kind to the key to: it is delivered once
// that transaction commits, in a task on to, once, also when the daemon stops between the commit
// and the delivery.
func Send(ctx context.Context, tx pg.Tx, to Key, kind MessageKind, payload []byte) error {
	return send(ctx, tx, to, kind, payload, time.Time{})
}

// SendAt is Send of a message delivered no earlier than due: a timer that survives the daemon's
// stop.
func SendAt(ctx context.Context, tx pg.Tx, to Key, kind MessageKind, payload []byte, due time.Time) error {
	if due.IsZero() {
		return fmt.Errorf("engine: a timer needs a due time")
	}
	return send(ctx, tx, to, kind, payload, due)
}

func send(ctx context.Context, tx pg.Tx, to Key, kind MessageKind, payload []byte, due time.Time) error {
	s := scopeOf(ctx)
	if s == nil {
		return fmt.Errorf("%w: a message is sent only from a task", ErrNoTask)
	}
	project := s.project()
	if project == "" {
		return ErrNoProject
	}
	switch {
	case !to.valid():
		return fmt.Errorf("engine: a message to %q, which is no key", to.String())
	case kind == "":
		return fmt.Errorf("engine: a message to %s names no kind", to)
	case len(payload) > PayloadMax:
		return fmt.Errorf("%w: %d bytes of %s to %s, the bound is %d", ErrPayloadTooLarge, len(payload), kind, to, PayloadMax)
	case !utf8.Valid(payload):
		return fmt.Errorf("engine: the payload of %s to %s is not valid UTF-8", kind, to)
	case !json.Valid(payload):
		return fmt.Errorf("engine: the payload of %s to %s is not JSON", kind, to)
	}
	statement := sendStatement(project, to, kind, payload)
	if !due.IsZero() {
		statement = sendAtStatement(project, to, kind, payload, due)
	}
	if _, err := tx.Exec(ctx, statement); err != nil {
		return err
	}
	pg.OnCommit(ctx, s.engine.wakePump)
	return nil
}

// wakePump tells the pump that a message committed.
func (e *Engine) wakePump() {
	if e.dropWakes.Load() {
		return
	}
	select {
	case e.wake <- struct{}{}:
	default:
	}
}

// message is one due row the pump delivers.
type message struct {
	id      int64
	key     string
	kind    string
	payload []byte
}

// Pump delivers the project's due messages until ctx ends, then returns nil. Each round reads at
// most PumpBatch due messages in due order and delivers each in a task on its key, one delivery
// per key at a time and a key's messages in order; the task's opening statements consume the
// message, so a message is delivered once whichever engine delivers it. A failed delivery waits
// its backoff and is logged. The pump reads again at once after a full round, else at a wake, the
// next due time, or PumpPoll, whichever comes first. At its start it logs each kind of the
// project's messages that no handler takes; those it never reads.
func (e *Engine) Pump(ctx context.Context) error {
	if e.project == "" {
		return ErrNoProject
	}
	if e.pool == nil {
		return fmt.Errorf("engine: the pump has no pool to read its messages from")
	}
	e.logUnknownKinds(ctx)
	for {
		delivered, err := e.pumpRound(ctx)
		if ctx.Err() != nil {
			return nil
		}
		if err != nil {
			e.log.Warn("engine: the pump round failed", "project", e.project, "error", err)
			// Wakes cannot bypass this delay: the due row may still be present when its
			// backoff write failed.
			timer := time.NewTimer(PumpRetryFirst)
			select {
			case <-ctx.Done():
				timer.Stop()
				return nil
			case <-timer.C:
			}
			continue
		}
		if delivered == PumpBatch {
			continue
		}
		wait := PumpPoll
		if next, ok := e.nextDue(ctx); ok {
			wait = min(wait, max(time.Until(next), 0))
		}
		timer := time.NewTimer(wait)
		select {
		case <-ctx.Done():
			timer.Stop()
			return nil
		case <-e.wake:
		case <-timer.C:
		}
		timer.Stop()
	}
}

// pumpRound reads the due messages once and delivers them, and returns how many it read.
func (e *Engine) pumpRound(ctx context.Context) (int, error) {
	if len(e.kinds) == 0 {
		return 0, nil
	}
	var due []message
	err := e.pool.Read(pg.InClass(ctx, pg.ClassFacts), pg.ReadCommitted, func(ctx context.Context, tx pg.Tx) error {
		rows, err := tx.Query(ctx, dueStatement(e.project, e.kinds))
		if err != nil {
			return err
		}
		defer rows.Close()
		for rows.Next() {
			var m message
			if err := rows.Scan(&m.id, &m.key, &m.kind, &m.payload); err != nil {
				return err
			}
			due = append(due, m)
		}
		return rows.Err()
	})
	if err != nil {
		return 0, err
	}
	var order []string
	byKey := make(map[string][]message, len(due))
	for _, m := range due {
		if _, ok := byKey[m.key]; !ok {
			order = append(order, m.key)
		}
		byKey[m.key] = append(byKey[m.key], m)
	}
	var wg sync.WaitGroup
	failed := make(chan int64, len(order))
	for _, key := range order {
		wg.Add(1)
		go func(messages []message) {
			defer wg.Done()
			worker := pg.ForConcurrentWorker(ctx)
			for _, m := range messages {
				if err := e.deliver(worker, m); err != nil {
					if worker.Err() == nil {
						failed <- m.id
					}
					return
				}
			}
		}(byKey[key])
	}
	wg.Wait()
	close(failed)
	ids := make([]int64, 0, len(failed))
	for id := range failed {
		ids = append(ids, id)
	}
	if len(ids) != 0 {
		if err := e.pool.Write(pg.InClass(ctx, pg.ClassFacts), func(ctx context.Context, tx pg.Tx) error {
			_, err := tx.Exec(ctx, backoffStatement(ids, e.project))
			return err
		}); err != nil {
			return len(due), fmt.Errorf("write message backoff: %w", err)
		}
	}
	return len(due), nil
}

// deliver runs m's handler in a task on m's key that consumes m. A failed delivery waits its
// backoff.
func (e *Engine) deliver(ctx context.Context, m message) error {
	key, err := ParseKey(m.key)
	if err == nil {
		handler := e.handlers[MessageKind(m.kind)]
		_, err = e.Submit(ctx, Task{
			Name: "message " + m.kind, Keys: []Key{key}, Root: RootOf(key), message: m.id,
			Open: Write(e.pool, func(ctx context.Context, tx pg.Tx, _ Turn) (Outcome, error) {
				return Outcome{}, handler.Handle(ctx, tx, key, m.payload)
			}),
		})
	}
	if err == nil || ctx.Err() != nil {
		return err
	}
	e.log.Warn("engine: a message's delivery failed; it waits its backoff", "project", e.project,
		"key", m.key, "kind", m.kind, "id", m.id, "error", err)
	return err
}

// nextDue is when the project's next message falls due.
func (e *Engine) nextDue(ctx context.Context) (time.Time, bool) {
	if len(e.kinds) == 0 {
		return time.Time{}, false
	}
	var next *time.Time
	err := e.pool.Read(pg.InClass(ctx, pg.ClassFacts), pg.ReadCommitted, func(ctx context.Context, tx pg.Tx) error {
		return tx.QueryRow(ctx, nextDueStatement(e.project, e.kinds)).Scan(&next)
	})
	if err != nil || next == nil {
		return time.Time{}, false
	}
	return *next, true
}

// logUnknownKinds logs once each kind of the project's messages no handler takes.
func (e *Engine) logUnknownKinds(ctx context.Context) {
	err := e.pool.Read(pg.InClass(ctx, pg.ClassFacts), pg.ReadCommitted, func(ctx context.Context, tx pg.Tx) error {
		rows, err := tx.Query(ctx, unknownKindsStatement(e.project, e.kinds))
		if err != nil {
			return err
		}
		defer rows.Close()
		for rows.Next() {
			var kind string
			var count int64
			if err := rows.Scan(&kind, &count); err != nil {
				return err
			}
			e.log.Warn("engine: messages of a kind no handler takes wait unread", "project", e.project, "kind", kind, "messages", count)
		}
		return rows.Err()
	})
	if err != nil {
		e.log.Warn("engine: the pump could not read the kinds of its messages", "project", e.project, "error", err)
	}
}
