package wake

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"log/slog"
	"time"

	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgxpool"

	"github.com/sjawhar/envoy/internal/bus"
	"github.com/sjawhar/envoy/internal/contracts"
	"github.com/sjawhar/envoy/internal/id"
	"github.com/sjawhar/envoy/listenerwire/native"
)

const (
	passWait      = 10 * time.Second
	shortestPause = 30 * time.Second
	longestPause  = 5 * time.Minute
	repeatsFor    = contracts.DeliveryDuplicateWindow - time.Minute
)

// Wakes keeps the wakes the broker owes its sessions (the table session_wakes) and sends them on the
// broker's own lane. Each wake stands in the table before its first send, with the random ids that
// every send of it takes, so a wake sent again after a failure or a restart is the same message.
//
// With OnLane false, Record records nothing. Lane is nil in a broker with no login for the lane, which
// leaves each stored wake to a broker that has one. A broker can have Lane with OnLane false: it sends
// the wakes that it still owes and records no new one.
//
// A row whose column lane is false was recorded for a path that this broker does not have. It is never
// sent, since its session could then get the wake twice, and it goes when its repeats are over.
type Wakes struct {
	Pool   *pgxpool.Pool
	OnLane bool
	Lane   *Lane
	Log    *slog.Logger

	unsent error
}

const owedColumns = `nonce, event_id, dedupe_key, session_id, request_id::text as request_id, state, recorded_at`

type owedWake struct {
	Nonce, EventID, DedupeKey string
	SessionID, RequestID      string
	State                     string
	RecordedAt                time.Time
}

type secretRequestPayload struct {
	Type      string `json:"type"`
	RequestID string `json:"request_id"`
	State     string `json:"state"`
}

func (o owedWake) message() (contracts.Message, error) {
	payload, err := json.Marshal(secretRequestPayload{Type: "secret-request", RequestID: o.RequestID, State: o.State})
	if err != nil {
		return contracts.Message{}, fmt.Errorf("encode the payload: %w", err)
	}
	text := string(payload)
	return contracts.Message{Source: "envoy", Text: "secret request " + o.State, Payload: &text}, nil
}

type refusedError struct{ error }

func (e refusedError) Unwrap() error { return e.error }

// ErrSessionRefused is Record's answer for a session that the lane does not take as a target
// (laneTakes).
var ErrSessionRefused = errors.New("the path of the broker's receipt refuses the session as a target")

// laneTakes reports whether the lane takes session as a target: a session that a service may send to
// (contracts.ServiceSendTarget), by a name that the lane's subject can hold (native.BrokerWakeSubject).
func laneTakes(session string) bool {
	if !contracts.ServiceSendTarget(session) {
		return false
	}
	_, err := native.BrokerWakeSubject(session)
	return err == nil
}

const recordWake = `insert into session_wakes (nonce, event_id, dedupe_key, session_id, request_id, state, lane, recorded_at, send_after)
	values ($1, $2, $3, $4, $5, $6, true, $7, $7)`

// Recording reports whether Record writes a wake. A broker that does not publish on its lane records
// none and owes none.
func (w *Wakes) Recording() bool {
	return w.OnLane
}

// Record writes in tx, the transaction that ends requestID as state, the wake owed to sessionID. A
// session that the lane does not take as a target (laneTakes) is ErrSessionRefused, and Record writes
// nothing for it.
func (w *Wakes) Record(ctx context.Context, tx pgx.Tx, sessionID, requestID, state string, now time.Time) error {
	if !w.Recording() {
		return nil
	}
	if !laneTakes(sessionID) {
		return fmt.Errorf("%w: %q, the session of request %s", ErrSessionRefused, sessionID, requestID)
	}
	if _, err := tx.Exec(ctx, recordWake, id.New(), id.New(), bus.PublishDedupePrefix+id.New(), sessionID, requestID, state, now); err != nil {
		return fmt.Errorf("record the wake of request %s: %w", requestID, err)
	}
	return nil
}

// SendOwed sends each wake of the lane that is due at now, and deletes each that was stored or whose
// session the lane's subject cannot hold. A wake that failed any other way stays and is due again after
// a pause that grows with its age. The answer is the count of those and the first one's failure. A call
// that sent nothing answers the failure of the last send it knows of, since only a stored wake shows
// that wakes go out again. Each wake, also one that is not the lane's, is deleted unsent one minute
// before the stream's duplicate window is over for it, since the stream could store a later repeat a
// second time. Calls run one at a time.
func (w *Wakes) SendOwed(ctx context.Context, now time.Time) error {
	ctx, cancel := context.WithTimeout(ctx, passWait)
	defer cancel()
	if err := w.giveUp(ctx, now); err != nil {
		return err
	}
	if w.Lane == nil {
		return nil
	}
	failed := 0
	var first error
	for {
		owed, err := w.claim(ctx, now)
		if errors.Is(err, pgx.ErrNoRows) {
			break
		}
		if err != nil {
			return errors.Join(first, err)
		}
		var refused refusedError
		switch err := w.Lane.send(ctx, owed); {
		case err == nil:
			if failed == 0 {
				w.unsent = nil
			}
		case errors.As(err, &refused):
			w.logger().Warn("broker: a wake was refused, so its session is not woken", "session", owed.SessionID,
				"request", owed.RequestID, "state", owed.State, "error", err)
		default:
			failed++
			if first == nil {
				first = fmt.Errorf("session %s, request %s: %w", owed.SessionID, owed.RequestID, err)
				w.unsent = first
			}
			continue
		}
		if _, err := w.Pool.Exec(ctx, `delete from session_wakes where nonce = $1`, owed.Nonce); err != nil {
			return errors.Join(first, fmt.Errorf("end the wake of request %s: %w", owed.RequestID, err))
		}
	}
	if failed > 0 {
		return fmt.Errorf("%d wakes were not sent and are sent again, the first: %w", failed, first)
	}
	return w.unsent
}

const claimWake = `update session_wakes set send_after = $1::timestamptz + least(greatest($1::timestamptz - recorded_at, $2::interval), $3::interval)
	where nonce = (select nonce from session_wakes where send_after <= $1 and lane
		order by send_after, nonce limit 1 for update skip locked)
	returning ` + owedColumns

func (w *Wakes) claim(ctx context.Context, now time.Time) (owedWake, error) {
	rows, err := w.Pool.Query(ctx, claimWake, now, shortestPause, longestPause)
	if err != nil {
		return owedWake{}, fmt.Errorf("claim an owed wake: %w", err)
	}
	owed, err := pgx.CollectExactlyOneRow(rows, pgx.RowToStructByName[owedWake])
	if err != nil {
		return owedWake{}, fmt.Errorf("claim an owed wake: %w", err)
	}
	return owed, nil
}

func (w *Wakes) giveUp(ctx context.Context, now time.Time) error {
	rows, err := w.Pool.Query(ctx, `delete from session_wakes where recorded_at <= $1 returning `+owedColumns, now.Add(-repeatsFor))
	if err != nil {
		return fmt.Errorf("end the wakes past their repeats: %w", err)
	}
	ended, err := pgx.CollectRows(rows, pgx.RowToStructByName[owedWake])
	if err != nil {
		return fmt.Errorf("end the wakes past their repeats: %w", err)
	}
	for _, owed := range ended {
		w.logger().Warn("broker: gave up on a wake of which no send was confirmed, so its session may not be woken", "session", owed.SessionID,
			"request", owed.RequestID, "state", owed.State, "recorded_at", owed.RecordedAt)
	}
	return nil
}

func (w *Wakes) logger() *slog.Logger {
	if w.Log == nil {
		return slog.Default()
	}
	return w.Log
}

// Close closes the lane's connection.
func (w *Wakes) Close() {
	if w.Lane != nil {
		w.Lane.conn.Close()
	}
}
