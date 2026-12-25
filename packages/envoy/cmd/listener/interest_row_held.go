package main

import (
	"context"
	"errors"
	"fmt"
	"log/slog"
	"maps"
	"sync"
	"time"

	"github.com/nats-io/nats.go"
	"github.com/sjawhar/envoy/clock"
	"github.com/sjawhar/envoy/internal/metrics"
	"github.com/sjawhar/envoy/internal/session"
	"github.com/sjawhar/envoy/internal/store"
)

const (
	interestRowHeldMetric  = "envoy_listener_interest_row_held_total"
	interestRowsHeldMetric = "envoy_listener_interest_rows_held"

	interestRowHeldLine = "listener held a session consumer filter: the session's interest row is missing"

	interestRowRecheckInterval = time.Minute

	rowAbsent      = "absent"
	rowUndecodable = "undecodable"
)

var (
	errInterestRowMissing     = errors.New("the session's interest row is missing")
	errInterestRowAbsent      = fmt.Errorf("%w: the bucket holds no row for the session", errInterestRowMissing)
	errInterestRowUndecodable = fmt.Errorf("%w: the bucket holds a row for the session that this build cannot decode", errInterestRowMissing)
)

type interestRowHeldError struct {
	cause, delivery string
}

func (e *interestRowHeldError) Error() string { return e.Unwrap().Error() }

func (e *interestRowHeldError) Unwrap() error {
	if e.cause == rowUndecodable {
		return errInterestRowUndecodable
	}
	return errInterestRowAbsent
}

type rebuildRead int

const (
	rebuildUnread rebuildRead = iota
	rebuildStored
	rebuildHeld
	rebuildSessionGone
)

func repairWriter(after string) string { return "repair after " + after }

var (
	interestRowHeldWriters = []string{filterAfterRestart, filterAfterUnsubscribe, filterAfterUnansweredRegistration,
		filterAfterTakeover, repairWriter(repairAfterRegistration), repairWriter(repairAfterDelete), repairWriter(repairAfterCreate)}
	interestRowHeldCauses = []string{rowAbsent, rowUndecodable}
)

func serveInterestRowHeld(met *metrics.Registry, delivery *sessionDelivery) {
	delivery.interestRowHeld = newInterestRowHeldCounter(met)
	serveInterestRowsHeld(met, delivery)
}

func newInterestRowHeldCounter(met *metrics.Registry) *metrics.Counter {
	counter := met.NewCounter(interestRowHeldMetric, "Rebuilds of a session consumer's filter held because the session's interest row was missing (cause: absent, or undecodable) while the session was not gone, each logged at ERROR, by the writer that held it (writer); a held relay restart counts again at each retry. envoy_listener_interest_rows_held is the sessions held now")
	for _, writer := range interestRowHeldWriters {
		for _, cause := range interestRowHeldCauses {
			counter.Declare([2]string{"writer", writer}, [2]string{"cause", cause})
		}
	}
	return counter
}

func serveInterestRowsHeld(met *metrics.Registry, delivery *sessionDelivery) {
	met.NewGaugeFunc(interestRowsHeldMetric, "Sessions this listener holds a rebuild of the consumer filter for because each one's interest row is missing while the session is not gone (envoy_listener_interest_row_held_total); a session leaves once a read from the buckets' leaders shows its hold ended: the re-check each minute, once its row is stored or it is gone, or a relay restart of the session, once its read of the row from the interest bucket's leader finds the row stored", delivery.rowsHeld.count)
}

func (m *sessionDelivery) readRebuildRow(ctx context.Context, registry *store.Registry, sessions *session.SessionRegistry, sessionID, writer string, restart bool) ([]string, uint64, rebuildRead, error) {
	if restart {
		if generation, held := m.rowsHeld.held(sessionID); held {
			topics, revision, read, err := m.holdForMissingRow(ctx, registry, sessions, sessionID, writer)
			if read == rebuildStored {
				m.rowsHeld.drop(sessionID, generation)
			}
			return topics, revision, read, err
		}
	}
	topics, revision, err := storedTopics(ctx, registry, sessionID)
	switch {
	case errors.Is(err, errInterestRowMissing):
		return m.holdForMissingRow(ctx, registry, sessions, sessionID, writer)
	case err != nil:
		return nil, 0, rebuildUnread, err
	}
	return topics, revision, rebuildStored, nil
}

type rebuildReader func(ctx context.Context) ([]string, uint64, rebuildRead, error)

func (m *sessionDelivery) bucketRow(registry *store.Registry, sessions *session.SessionRegistry, sessionID, writer string) rebuildReader {
	return func(ctx context.Context) ([]string, uint64, rebuildRead, error) {
		return m.readRebuildRow(ctx, registry, sessions, sessionID, writer, false)
	}
}

func (m *sessionDelivery) leaderRow(registry *store.Registry, sessions *session.SessionRegistry, sessionID, writer string) rebuildReader {
	return func(ctx context.Context) ([]string, uint64, rebuildRead, error) {
		return m.holdForMissingRow(ctx, registry, sessions, sessionID, writer)
	}
}

func (m *sessionDelivery) strictRow(registry *store.Registry, sessions *session.SessionRegistry, sessionID, writer string) rebuildReader {
	judge := m.strictJudge(registry, sessions, sessionID, writer)
	return func(ctx context.Context) ([]string, uint64, rebuildRead, error) {
		topics, revision, err := storedTopics(ctx, registry, sessionID)
		switch {
		case errors.Is(err, errInterestRowMissing):
			return judge(ctx)
		case err != nil:
			return nil, 0, rebuildUnread, err
		}
		return topics, revision, rebuildStored, nil
	}
}

func (m *sessionDelivery) strictJudge(registry *store.Registry, sessions *session.SessionRegistry, sessionID, writer string) rebuildReader {
	return func(ctx context.Context) ([]string, uint64, rebuildRead, error) {
		topics, revision, read, cause, delivery, err := m.judgeMissingRow(ctx, registry, sessions, sessionID)
		if read != rebuildHeld {
			return topics, revision, read, err
		}
		if delivery == session.DeliveryConsumer {
			m.recordInterestRowHold(sessionID, writer, cause)
		}
		return nil, 0, rebuildHeld, nil
	}
}

// holdForMissingRow judges a rebuild of sessionID's consumer filter whose read of the interest row
// found it missing (errInterestRowMissing), a relay restart of a session this listener holds
// (readRebuildRow), or a read of the relay restart's settle (leaderRow); writer names the rebuild,
// for the line and the count.
// A removal that empties a session's row stores the row with no topics, and only the reaper deletes
// the row of a session that is gone, save a row this build cannot decode, which a removal of every
// topic deletes. So a row missing while the session is not gone is a row the bucket lost - an
// expiry, a restore, a record nats-server reads as absent - or one this build could not decode,
// which held a rebuild already, and a filter built from it would keep the agent subject alone and
// move the consumer past every message of the topics the session follows.
//
// It judges the row as judgeMissingRow does. It answers rebuildSessionGone for a gone session,
// and rebuildStored with the row's topics and revision where the leader holds a row. Otherwise it
// holds: it logs interestRowHeldLine at ERROR, counts the hold, puts the session in the set the
// re-check reads (recheckHeldRows) under a new generation of its hold (interestRowsHeld.add), and
// answers rebuildHeld, on which the caller sends no consumer call and starts no pull, so the
// filter the consumer has stands until the session's next registration writes the row and the
// filter of it. A copy of the interest bucket that missed the loss still holds the row, and the
// unchanged path decides from that copy (registerUnchanged), so the hold sends the next
// registration to the full path as an unconfirmed filter write does (filterUnconfirmed): wherever
// the listener that answers the session runs, its next registration writes the row again. A read
// that did not answer is rebuildUnread beside its error.
func (m *sessionDelivery) holdForMissingRow(ctx context.Context, registry *store.Registry, sessions *session.SessionRegistry, sessionID, writer string) ([]string, uint64, rebuildRead, error) {
	topics, revision, read, cause, _, err := m.judgeMissingRow(ctx, registry, sessions, sessionID)
	if read != rebuildHeld {
		return topics, revision, read, err
	}
	m.recordInterestRowHold(sessionID, writer, cause)
	return nil, 0, rebuildHeld, nil
}

func (m *sessionDelivery) recordInterestRowHold(sessionID, writer, cause string) {
	m.logger.Error(interestRowHeldLine, slog.String("session_id", sessionID), slog.String("writer", writer), slog.String("cause", cause))
	m.interestRowHeld.Inc([2]string{"writer", writer}, [2]string{"cause", cause})
	m.rowsHeld.add(sessionID, writer, cause)
	m.filterUnconfirmed(sessionID)
}

func (m *sessionDelivery) judgeMissingRow(ctx context.Context, registry *store.Registry, sessions *session.SessionRegistry, sessionID string) ([]string, uint64, rebuildRead, string, string, error) {
	delivery, gone, err := m.sessionGone(ctx, sessions, sessionID)
	if err != nil {
		return nil, 0, rebuildUnread, "", "", fmt.Errorf("read the record of %s, whose interest row is missing: %w", sessionID, err)
	} else if gone {
		return nil, 0, rebuildSessionGone, "", "", nil
	}
	topics, revision, cause, err := missingRowFromLeader(ctx, registry, sessionID)
	switch {
	case err != nil:
		return nil, 0, rebuildUnread, "", delivery, err
	case cause == "":
		return topics, revision, rebuildStored, "", delivery, nil
	}
	return nil, 0, rebuildHeld, cause, delivery, nil
}

func (m *sessionDelivery) sessionGone(ctx context.Context, sessions *session.SessionRegistry, sessionID string) (string, bool, error) {
	entry, _, err := liveSessionEntry(ctx, m.clk(), sessions, sessionID, roleHolderReadBound(), notGone, sessions.RefreshFromLeader)
	if errors.Is(err, nats.ErrKeyNotFound) {
		return "", true, nil
	}
	return entry.Delivery, false, err
}

func missingRowFromLeader(ctx context.Context, registry *store.Registry, sessionID string) ([]string, uint64, string, error) {
	row, revision, err := registry.RefreshAtLeader(ctx, sessionID)
	switch {
	case err == nil:
		return row.Topics, revision, "", nil
	case errors.Is(err, nats.ErrKeyNotFound):
		return nil, 0, rowAbsent, nil
	case errors.Is(err, store.ErrMalformedInterest):
		return nil, 0, rowUndecodable, nil
	}
	return nil, 0, "", err
}

type heldRow struct {
	writer, cause string
	generation    uint64
}

type interestRowsHeld struct {
	mu    sync.Mutex
	rows  map[string]heldRow
	holds uint64
}

func (h *interestRowsHeld) add(sessionID, writer, cause string) {
	h.mu.Lock()
	defer h.mu.Unlock()
	if h.rows == nil {
		h.rows = map[string]heldRow{}
	}
	row, held := h.rows[sessionID]
	if !held {
		row = heldRow{writer: writer, cause: cause}
	}
	h.holds++
	row.generation = h.holds
	h.rows[sessionID] = row
}

func (h *interestRowsHeld) held(sessionID string) (uint64, bool) {
	h.mu.Lock()
	defer h.mu.Unlock()
	row, held := h.rows[sessionID]
	return row.generation, held
}

func (h *interestRowsHeld) drop(sessionID string, generation uint64) {
	h.mu.Lock()
	defer h.mu.Unlock()
	if row, held := h.rows[sessionID]; held && row.generation == generation {
		delete(h.rows, sessionID)
	}
}

func (h *interestRowsHeld) count() int64 {
	h.mu.Lock()
	defer h.mu.Unlock()
	return int64(len(h.rows))
}

func (h *interestRowsHeld) snapshot() map[string]heldRow {
	h.mu.Lock()
	defer h.mu.Unlock()
	return maps.Clone(h.rows)
}

func (m *sessionDelivery) recheckHeldRows(ctx context.Context, registry *store.Registry, sessions *session.SessionRegistry) {
	for sessionID, row := range m.rowsHeld.snapshot() {
		if ctx.Err() != nil {
			return
		}
		if m.rowStillMissing(ctx, registry, sessions, sessionID) {
			m.logger.Error(interestRowHeldLine, slog.String("session_id", sessionID), slog.String("writer", row.writer), slog.String("cause", row.cause))
			continue
		}
		m.rowsHeld.drop(sessionID, row.generation)
	}
}

func (m *sessionDelivery) rowStillMissing(ctx context.Context, registry *store.Registry, sessions *session.SessionRegistry, sessionID string) bool {
	if _, gone, err := m.sessionGone(ctx, sessions, sessionID); err != nil || gone {
		return err != nil
	}
	readCtx, cancel := clock.WithShownTimeout(m.clk(), ctx, roleHolderReadBound())
	defer cancel()
	_, _, cause, err := missingRowFromLeader(readCtx, registry, sessionID)
	return err != nil || cause != ""
}
