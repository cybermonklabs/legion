// The hold a rebuild of a session consumer's filter takes when the session's interest row is
// missing, and the set of sessions this listener holds so, which a re-check each minute empties.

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
	"github.com/sjawhar/envoy/internal/clock"
	"github.com/sjawhar/envoy/internal/metrics"
	"github.com/sjawhar/envoy/internal/session"
	"github.com/sjawhar/envoy/internal/store"
)

const (
	// interestRowHeldMetric counts each rebuild held for a missing row, by writer and cause
	// (sessionDelivery.interestRowHeld), and interestRowsHeldMetric is how many sessions this
	// listener holds now (interestRowsHeld.count).
	interestRowHeldMetric  = "envoy_listener_interest_row_held_total"
	interestRowsHeldMetric = "envoy_listener_interest_rows_held"

	// interestRowHeldLine is the ERROR a held rebuild logs, and the re-check logs again each
	// minute for each session it still holds. The AWS listener's interest-row-held alarm matches
	// it by this text (packages/envoy/infra/aws/rendering, ListenerLogSignals), so it never
	// changes on its own.
	interestRowHeldLine = "listener held a session consumer filter: the session's interest row is missing"

	// interestRowRecheckInterval is how often the re-check reads each held session again
	// (recheckHeldRows): the alarm on interestRowHeldLine counts lines over five minutes, so a
	// session held longer than that keeps it raised.
	interestRowRecheckInterval = time.Minute

	// rowAbsent and rowUndecodable are the causes a hold names: no row at all, or one this build
	// cannot decode.
	rowAbsent      = "absent"
	rowUndecodable = "undecodable"
)

// undecodableRowHolds is whether a row this build cannot decode holds a rebuild of the session
// consumer's filter as an absent row does (holdForMissingRow). A filter built from it keeps the
// agent subject alone, as one built from an absent row does, and the session's next registration
// replaces it (store.Registry.UpsertPlanned) as it writes an absent one.
const undecodableRowHolds = true

var (
	// errInterestRowMissing is storedTopics' answer for a row it can read no topics from, which
	// errInterestRowAbsent and errInterestRowUndecodable name.
	errInterestRowMissing     = errors.New("the session's interest row is missing")
	errInterestRowAbsent      = fmt.Errorf("%w: the bucket holds no row for the session", errInterestRowMissing)
	errInterestRowUndecodable = fmt.Errorf("%w: the bucket holds a row for the session that this build cannot decode", errInterestRowMissing)
	// errInterestRowHeld is a rebuild holdForMissingRow held, and errInterestRowSessionGone one
	// it found the session of gone: neither sends a consumer call or starts a pull.
	errInterestRowHeld        = errors.New("the rebuild of the session consumer's filter is held: the session's interest row is missing and the session is not gone")
	errInterestRowSessionGone = errors.New("the session is gone and its interest row is missing, so its consumer's filter is not rebuilt")
)

// repairWriter is the writer a repair of a session's consumer names in a hold, after the act it
// follows (repairAfterRegistration, repairAfterDelete).
func repairWriter(after string) string { return "repair after " + after }

// interestRowHeldWriters and interestRowHeldCauses are the label values of interestRowHeldMetric,
// each pair declared at 0 at start, so a rise over the first hold of each is seen.
var (
	interestRowHeldWriters = []string{filterAfterRestart, filterAfterUnsubscribe, filterAfterUnansweredRegistration,
		filterAfterTakeover, repairWriter(repairAfterRegistration), repairWriter(repairAfterDelete), repairWriter(repairAfterCreate)}
	interestRowHeldCauses = []string{rowAbsent, rowUndecodable}
)

// serveInterestRowHeld registers on met the count of delivery's held rebuilds
// (interestRowHeldMetric), each writer and cause declared at 0, and the gauge of the sessions
// delivery holds now (interestRowsHeldMetric), and has delivery count on that counter.
func serveInterestRowHeld(met *metrics.Registry, delivery *sessionDelivery) {
	delivery.interestRowHeld = met.NewCounter(interestRowHeldMetric, "Rebuilds of a session consumer's filter held because the session's interest row was missing (cause: absent, or undecodable) while the session was not gone, each logged at ERROR, by the writer that held it (writer); a held relay restart counts again at each retry. envoy_listener_interest_rows_held is the sessions held now")
	for _, writer := range interestRowHeldWriters {
		for _, cause := range interestRowHeldCauses {
			delivery.interestRowHeld.Declare([2]string{"writer", writer}, [2]string{"cause", cause})
		}
	}
	met.NewGaugeFunc(interestRowsHeldMetric, "Sessions this listener holds a rebuild of the consumer filter for because each one's interest row is missing while the session is not gone (envoy_listener_interest_row_held_total); a re-check each minute from the buckets' leaders drops a session once its row is stored or it is gone", delivery.rowsHeld.count)
}

// holdForMissingRow judges a rebuild of sessionID's consumer filter whose read of the interest row
// found it missing (errInterestRowMissing); writer names the rebuild, for the line and the count.
// A removal that empties a session's row stores the row with no topics, and only the reaper deletes
// the row of a session that is gone, so a row missing while the session is not gone is a row the
// bucket lost - an expiry, a restore, a record nats-server reads as absent - and a filter built
// from it would keep the agent subject alone and move the consumer past every message of the
// topics the session follows.
//
// It reads the session as the reapers read it (liveSessionEntry with notGone, the leader of the
// session bucket answering where the cache holds no record that is not gone), then the row again
// from the interest bucket's leader, so a copy behind either leader decides nothing: a
// registration stores its row before its record (registerPass), so a row still missing after a
// session that is not gone is a row lost. It answers errInterestRowSessionGone for a gone session,
// and the row's topics and revision where the leader holds a row after all. Otherwise it holds:
// it logs interestRowHeldLine at ERROR, counts the hold, puts the session in the set the re-check
// reads (recheckHeldRows), and answers errInterestRowHeld, on which the caller sends no consumer
// call and starts no pull, so the filter the consumer has stands until the session's next
// registration writes the row and the filter of it. A read that did not answer is its error.
func (m *sessionDelivery) holdForMissingRow(ctx context.Context, registry *store.Registry, sessions *session.SessionRegistry, sessionID, writer string) ([]string, uint64, error) {
	if gone, err := m.sessionGone(ctx, sessions, sessionID); err != nil {
		return nil, 0, fmt.Errorf("read the record of %s, whose interest row is missing: %w", sessionID, err)
	} else if gone {
		return nil, 0, errInterestRowSessionGone
	}
	topics, revision, cause, err := missingRowFromLeader(ctx, registry, sessionID)
	if err != nil || cause == "" {
		return topics, revision, err
	}
	m.logger.Error(interestRowHeldLine, slog.String("session_id", sessionID), slog.String("writer", writer), slog.String("cause", cause))
	m.interestRowHeld.Inc([2]string{"writer", writer}, [2]string{"cause", cause})
	m.rowsHeld.add(sessionID, heldRow{writer: writer, cause: cause})
	return nil, 0, errInterestRowHeld
}

// sessionGone reports whether sessionID is gone (session.Gone), read as the reapers read it
// (sessionMayBeLive): the cache's record where it holds one that is not gone, and else the session
// bucket's leader, whose miss is what says gone.
func (m *sessionDelivery) sessionGone(ctx context.Context, sessions *session.SessionRegistry, sessionID string) (bool, error) {
	_, _, err := liveSessionEntry(ctx, m.clk(), sessions, sessionID, roleHolderReadBound(), notGone, sessions.RefreshFromLeader)
	if errors.Is(err, nats.ErrKeyNotFound) {
		return true, nil
	}
	return false, err
}

// missingRowFromLeader reads sessionID's interest row from the bucket's leader: its topics and
// revision where the leader holds a row a rebuild can be built from, and otherwise the cause a hold
// names (rowAbsent, or rowUndecodable while undecodableRowHolds). A row this build cannot decode
// while undecodableRowHolds is off is no topics at its revision, as storedTopics answers it.
func missingRowFromLeader(ctx context.Context, registry *store.Registry, sessionID string) ([]string, uint64, string, error) {
	row, revision, err := registry.RefreshAtLeader(ctx, sessionID)
	switch {
	case err == nil:
		return row.Topics, revision, "", nil
	case errors.Is(err, nats.ErrKeyNotFound):
		return nil, 0, rowAbsent, nil
	case errors.Is(err, store.ErrMalformedInterest) && undecodableRowHolds:
		return nil, 0, rowUndecodable, nil
	case errors.Is(err, store.ErrMalformedInterest):
		return nil, revision, "", nil
	}
	return nil, 0, "", err
}

// heldRow is what a held session's hold named: the writer that held it first and the cause.
type heldRow struct{ writer, cause string }

// interestRowsHeld is the sessions this listener holds a rebuild of the consumer filter for
// (holdForMissingRow), which envoy_listener_interest_rows_held counts. A session leaves it only
// at the re-check (recheckHeldRows), once its row is stored or the session is gone; a later hold
// of a session already held keeps the first hold's writer and cause.
type interestRowsHeld struct {
	mu   sync.Mutex
	rows map[string]heldRow
}

func (h *interestRowsHeld) add(sessionID string, row heldRow) {
	h.mu.Lock()
	defer h.mu.Unlock()
	if h.rows == nil {
		h.rows = map[string]heldRow{}
	}
	if _, held := h.rows[sessionID]; !held {
		h.rows[sessionID] = row
	}
}

func (h *interestRowsHeld) drop(sessionID string) {
	h.mu.Lock()
	defer h.mu.Unlock()
	delete(h.rows, sessionID)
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

// recheckHeldRows is the minute's re-check of the sessions this listener holds
// (interestRowsHeld): each one is read again, the session as holdForMissingRow reads it and the
// row from the interest bucket's leader, and leaves the set once its row is stored - a
// registration wrote it - or the session is gone. Each session still held, one whose read did not
// answer among them, logs interestRowHeldLine at ERROR again, so the alarm on that line stays
// raised while any session is held; the count of holds does not rise, since no rebuild was held.
// Each read waits no longer than roleHolderReadBound on the delivery's clock.
func (m *sessionDelivery) recheckHeldRows(ctx context.Context, registry *store.Registry, sessions *session.SessionRegistry) {
	for sessionID, row := range m.rowsHeld.snapshot() {
		if ctx.Err() != nil {
			return
		}
		if m.rowStillMissing(ctx, registry, sessions, sessionID) {
			m.logger.Error(interestRowHeldLine, slog.String("session_id", sessionID), slog.String("writer", row.writer), slog.String("cause", row.cause))
			continue
		}
		m.rowsHeld.drop(sessionID)
	}
}

// rowStillMissing reports whether a held session stays held: false once the session is gone or
// its row is stored, and true while it is missing or a read did not answer.
func (m *sessionDelivery) rowStillMissing(ctx context.Context, registry *store.Registry, sessions *session.SessionRegistry, sessionID string) bool {
	if gone, err := m.sessionGone(ctx, sessions, sessionID); err != nil || gone {
		return err != nil
	}
	readCtx, cancel := clock.WithShownTimeout(m.clk(), ctx, roleHolderReadBound())
	defer cancel()
	_, _, cause, err := missingRowFromLeader(readCtx, registry, sessionID)
	return err != nil || cause != ""
}
