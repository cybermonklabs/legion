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

	"github.com/sjawhar/envoy/internal/contracts"
	"github.com/sjawhar/envoy/internal/id"
)

const (
	passWait      = 10 * time.Second
	shortestPause = 30 * time.Second
	longestPause  = 5 * time.Minute
)

// Wakes keeps the wakes the broker owes its sessions (the table session_wakes) and sends them. Each
// wake stands in the table before its first send, with the random ids and the path that every send
// of it takes, so a wake sent again after a failure or a restart is the same message on the same
// path.
//
// OnLane says which path a wake recorded from now on takes: the broker's own lane, or the
// listener's send route. Lane and Listener send the wakes of each path, and either can be nil: a
// broker whose setting names no lane keeps its Lane for the wakes first published there. With
// OnLane false and no Listener, Record records nothing.
type Wakes struct {
	Pool     *pgxpool.Pool
	OnLane   bool
	Lane     *Lane
	Listener *Envoy
	Log      *slog.Logger
}

type owedWake struct {
	Nonce, EventID, DedupeKey string
	SessionID, RequestID      string
	State                     string
	Lane                      bool
	RecordedAt                time.Time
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

const recordWake = `insert into session_wakes (nonce, event_id, dedupe_key, session_id, request_id, state, lane, recorded_at, send_after)
	values ($1, $2, $3, $4, $5, $6, $7, $8, $8)`

// Recording reports whether Record writes a wake: the broker publishes wakes on its own lane, or
// sends them through a listener. A broker with neither records none and owes none.
func (w *Wakes) Recording() bool {
	return w.OnLane || w.Listener != nil
}

// Record writes in tx, the transaction that ends requestID as state, the wake owed to sessionID.
func (w *Wakes) Record(ctx context.Context, tx pgx.Tx, sessionID, requestID, state string, now time.Time) error {
	if !w.Recording() {
		return nil
	}
	if _, err := tx.Exec(ctx, recordWake, id.New(), id.New(), "publish."+id.New(), sessionID, requestID, state, w.OnLane, now); err != nil {
		return fmt.Errorf("record the wake of request %s: %w", requestID, err)
	}
	return nil
}

// SendOwed sends each wake that is due at now, and deletes each that was stored or refused. The
// listener refuses a wake by any 4xx but 401 and 403, which judge the broker's token, and 429. A wake
// that failed any other way stays and is due again after a pause that grows with its age. The
// answer is the count of those and the first one's failure. A wake as old as the stream's duplicate
// window is deleted unsent, since the stream could store its repeat a second time.
func (w *Wakes) SendOwed(ctx context.Context, now time.Time) error {
	ctx, cancel := context.WithTimeout(ctx, passWait)
	defer cancel()
	if err := w.giveUp(ctx, now); err != nil {
		return err
	}
	failures := 0
	var first error
	for {
		owed, err := w.claim(ctx, now)
		if errors.Is(err, pgx.ErrNoRows) {
			break
		}
		if err != nil {
			return errors.Join(first, err)
		}
		if err := w.send(ctx, owed); err != nil {
			var refused refusedError
			if !errors.As(err, &refused) {
				failures++
				if first == nil {
					first = fmt.Errorf("session %s, request %s: %w", owed.SessionID, owed.RequestID, err)
				}
				continue
			}
			w.logger().Warn("broker: a wake was refused, so its session is not woken", "session", owed.SessionID,
				"request", owed.RequestID, "state", owed.State, "error", err)
		}
		if _, err := w.Pool.Exec(ctx, `delete from session_wakes where nonce = $1`, owed.Nonce); err != nil {
			return errors.Join(first, fmt.Errorf("end the wake of request %s: %w", owed.RequestID, err))
		}
	}
	if first != nil {
		return fmt.Errorf("%d wakes were not sent and are sent again, the first: %w", failures, first)
	}
	return nil
}

const claimWake = `update session_wakes set send_after = $1::timestamptz + least(greatest($1::timestamptz - recorded_at, $2::interval), $3::interval)
	where nonce = (select nonce from session_wakes where send_after <= $1 order by send_after, nonce limit 1 for update skip locked)
	returning nonce, event_id, dedupe_key, session_id, request_id::text, state, lane, recorded_at`

func (w *Wakes) claim(ctx context.Context, now time.Time) (owedWake, error) {
	rows, err := w.Pool.Query(ctx, claimWake, now, shortestPause, longestPause)
	if err != nil {
		return owedWake{}, fmt.Errorf("claim an owed wake: %w", err)
	}
	owed, err := pgx.CollectExactlyOneRow(rows, pgx.RowToStructByPos[owedWake])
	if err != nil {
		return owedWake{}, fmt.Errorf("claim an owed wake: %w", err)
	}
	return owed, nil
}

func (w *Wakes) giveUp(ctx context.Context, now time.Time) error {
	rows, err := w.Pool.Query(ctx, `delete from session_wakes where recorded_at <= $1
		returning nonce, event_id, dedupe_key, session_id, request_id::text, state, lane, recorded_at`, now.Add(-contracts.DeliveryDuplicateWindow))
	if err != nil {
		return fmt.Errorf("end the wakes past their repeats: %w", err)
	}
	ended, err := pgx.CollectRows(rows, pgx.RowToStructByPos[owedWake])
	if err != nil {
		return fmt.Errorf("end the wakes past their repeats: %w", err)
	}
	for _, owed := range ended {
		w.logger().Warn("broker: gave up on a wake of which no send was confirmed, so its session may not be woken", "session", owed.SessionID,
			"request", owed.RequestID, "state", owed.State, "recorded_at", owed.RecordedAt)
	}
	return nil
}

func (w *Wakes) send(ctx context.Context, owed owedWake) error {
	if owed.Lane {
		if w.Lane == nil {
			return errors.New("it goes on the broker's wake lane, and this broker holds no connection for that lane")
		}
		return w.Lane.send(ctx, owed)
	}
	if w.Listener == nil {
		return errors.New("it goes through the listener, and this broker names none")
	}
	eventID, err := w.Listener.send(ctx, owed)
	if err != nil {
		return err
	}
	w.logger().Info("broker: a wake went out on its session's agent subject, through the listener",
		"event_id", eventID, "session", owed.SessionID, "request", owed.RequestID)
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
