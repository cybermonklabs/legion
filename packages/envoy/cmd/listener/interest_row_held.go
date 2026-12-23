// The hold a rebuild of a session consumer's filter takes when the session's interest row is
// missing, and the set of sessions this listener holds so, which a session leaves once a read from
// the leaders shows its hold ended: the minute's re-check, or a relay restart's read of its row
// from the interest bucket's leader.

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

var (
	// errInterestRowMissing is storedTopics' answer for a row it can read no topics from, which
	// errInterestRowAbsent and errInterestRowUndecodable name.
	errInterestRowMissing     = errors.New("the session's interest row is missing")
	errInterestRowAbsent      = fmt.Errorf("%w: the bucket holds no row for the session", errInterestRowMissing)
	errInterestRowUndecodable = fmt.Errorf("%w: the bucket holds a row for the session that this build cannot decode", errInterestRowMissing)
)

// interestRowHeldError keeps the record writer's ordered judgement available to a refusal:
// a later cache probe could disagree about delivery, and judging again could disagree about
// the row. Generic record writers inspect only the missing-row error it wraps.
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

// rebuildRead is what a rebuild of a session consumer's filter found when it read the session's
// interest row (readRebuildRow).
type rebuildRead int

const (
	// rebuildUnread is a read that did not answer: the error beside it says why.
	rebuildUnread rebuildRead = iota
	// rebuildStored is a stored row, whose topics the rebuild builds its filter from.
	rebuildStored
	// rebuildHeld is a row missing while the session is not gone (holdForMissingRow): the rebuild
	// sends no consumer call and starts no pull, so the filter the consumer has stands.
	rebuildHeld
	// rebuildSessionGone is a row missing for a gone session: the rebuild sends no consumer call
	// either, and holds nothing.
	rebuildSessionGone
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
	met.NewGaugeFunc(interestRowsHeldMetric, "Sessions this listener holds a rebuild of the consumer filter for because each one's interest row is missing while the session is not gone (envoy_listener_interest_row_held_total); a session leaves once a read from the buckets' leaders shows its hold ended: the re-check each minute, once its row is stored or it is gone, or a relay restart of the session, once its read of the row from the interest bucket's leader finds the row stored", delivery.rowsHeld.count)
}

// readRebuildRow reads sessionID's interest row for a rebuild of its consumer's filter, which
// writer names, and answers what it found (rebuildRead): rebuildStored with the row's topics and
// revision, rebuildHeld or rebuildSessionGone, or rebuildUnread beside the error of a read that did
// not answer, which each caller logs as its own. The row is read from the bucket and never from the
// cache (storedTopics), and a row found missing is judged from the leaders (holdForMissingRow).
//
// restart says the rebuild is the relay's restart, the one rebuild that pulls. Its read of a
// session this listener holds (interestRowsHeld) skips that first read: a copy one write behind
// the interest bucket's leader can still answer the row the leader lost, and a restart that built
// its filter from that copy would pull and end the hold while the row is missing. So it reads the
// row from the leaders alone (holdForMissingRow), holds again where the leader has no row, and
// drops the session where it has one, unless a hold came after the read began
// (interestRowsHeld.drop).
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

// rebuildReader reads one session's interest row for a rebuild of its consumer's filter and
// answers what it found, as readRebuildRow does. bucketRow, leaderRow and, for a strict write,
// strictRow and strictJudge build those a fenced filter write reads its rows with
// (storedFilterStep, fenceFilterWrite).
type rebuildReader func(ctx context.Context) ([]string, uint64, rebuildRead, error)

// bucketRow reads sessionID's row by a direct get, judging a row found missing from the leaders
// (readRebuildRow): the reads of every writer that starts no pull.
func (m *sessionDelivery) bucketRow(registry *store.Registry, sessions *session.SessionRegistry, sessionID, writer string) rebuildReader {
	return func(ctx context.Context) ([]string, uint64, rebuildRead, error) {
		return m.readRebuildRow(ctx, registry, sessions, sessionID, writer, false)
	}
}

// leaderRow reads sessionID's row from the leaders alone (holdForMissingRow): the reads of the
// relay restart's settle, which a pull follows, so that a copy one write behind cannot answer it a
// row the leader lost (sessionRelays.settleFilter).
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

// strictJudge judges a strict filter write's missing row once. A held row stays terminal, but its
// consumer hold effects come from the entry that established the judgement, which may no longer be
// on consumer delivery when the strict write's earlier cache probe was.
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

// judgeMissingRow judges sessionID's interest row from the leaders and changes nothing: it reads
// the session as the reapers read it (liveSessionEntry with notGone, the leader of the session
// bucket answering where the cache holds no record that is not gone), then the row from the
// interest bucket's leader, so a copy behind either leader decides nothing: a registration stores
// its row before its record (registerPass), so a row still missing after a session that is not
// gone is a row lost. It answers rebuildSessionGone for a gone session, rebuildStored with the
// row's topics and revision where the leader holds a row, and rebuildHeld with the cause a hold
// names (missingRowFromLeader) where the row is missing while the session is not gone; a read that
// did not answer is rebuildUnread beside its error. The delivery belongs to the entry that
// established the session was not gone, so a caller choosing consumer hold consequences does
// not decide from a cache probe made before the leader refreshed that entry.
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

// sessionGone reports whether sessionID is gone (session.Gone), read as the reapers read it
// (sessionMayBeLive): the cache's record where it holds one that is not gone, and else the session
// bucket's leader, whose miss is what says gone. Its delivery comes from that same record, so
// choosing hold consequences needs no second read that could disagree about the session.
func (m *sessionDelivery) sessionGone(ctx context.Context, sessions *session.SessionRegistry, sessionID string) (string, bool, error) {
	entry, _, err := liveSessionEntry(ctx, m.clk(), sessions, sessionID, roleHolderReadBound(), notGone, sessions.RefreshFromLeader)
	if errors.Is(err, nats.ErrKeyNotFound) {
		return "", true, nil
	}
	return entry.Delivery, false, err
}

// missingRowFromLeader reads sessionID's interest row from the bucket's leader: its topics and
// revision where the leader holds a row a rebuild can be built from, and otherwise the cause a hold
// names: rowAbsent, or rowUndecodable for a row this build cannot decode, whose topics nothing
// routes, so a filter built from it would keep the agent subject alone, as one built from an
// absent row would.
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

// heldRow is what a held session's hold named: the writer that held it first and the cause, and the
// generation of the hold that held it last (interestRowsHeld.add).
type heldRow struct {
	writer, cause string
	generation    uint64
}

// interestRowsHeld is the sessions this listener holds a rebuild of the consumer filter for
// (holdForMissingRow), which envoy_listener_interest_rows_held counts. A session leaves it only once
// a read from the leaders shows its hold ended: the minute's re-check (recheckHeldRows), once its
// row is stored or the session is gone, and a relay restart of the session (readRebuildRow), once
// its row is stored. Each hold takes a new generation, a hold of a session already held included,
// which keeps the first hold's writer and cause. A drop names the generation its read began under,
// so a hold that came after that read began, which the read could not see, keeps the session held.
type interestRowsHeld struct {
	mu   sync.Mutex
	rows map[string]heldRow
	// holds is the generation the latest hold took.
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

// held answers the generation of sessionID's hold, and whether this listener holds the session.
func (h *interestRowsHeld) held(sessionID string) (uint64, bool) {
	h.mu.Lock()
	defer h.mu.Unlock()
	row, held := h.rows[sessionID]
	return row.generation, held
}

// drop removes sessionID while generation is still its hold's.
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

// recheckHeldRows is the minute's re-check of the sessions this listener holds
// (interestRowsHeld): each one is read again, the session as holdForMissingRow reads it and the
// row from the interest bucket's leader, and leaves the set once its row is stored - a
// registration wrote it - or the session is gone, unless a hold came after the set was read here
// (interestRowsHeld.drop). Each session still held, one whose read did not answer among them, logs
// interestRowHeldLine at ERROR again, so the alarm on that line stays raised while any session is
// held; the count of holds does not rise, since no rebuild was held. Each read waits no longer than
// roleHolderReadBound on the delivery's clock.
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

// rowStillMissing reports whether a held session stays held: false once the session is gone or
// its row is stored, and true while it is missing or a read did not answer.
func (m *sessionDelivery) rowStillMissing(ctx context.Context, registry *store.Registry, sessions *session.SessionRegistry, sessionID string) bool {
	if _, gone, err := m.sessionGone(ctx, sessions, sessionID); err != nil || gone {
		return err != nil
	}
	readCtx, cancel := clock.WithShownTimeout(m.clk(), ctx, roleHolderReadBound())
	defer cancel()
	_, _, cause, err := missingRowFromLeader(readCtx, registry, sessionID)
	return err != nil || cause != ""
}
