package sessionlog

import (
	"context"
	"database/sql/driver"
	"fmt"
	"log/slog"

	"github.com/google/uuid"

	"github.com/sjawhar/legion/daemon/internal/agentsession/event"
	"github.com/sjawhar/legion/daemon/internal/platform/pg"
)

// bearerParameter binds a token without exposing it to formatters or structured logs.
type bearerParameter struct{ token string }

func (bearerParameter) GoString() string               { return "[REDACTED]" }
func (b bearerParameter) Value() (driver.Value, error) { return b.token, nil }
func (bearerParameter) String() string                 { return "[REDACTED]" }
func (bearerParameter) LogValue() slog.Value           { return slog.StringValue("[REDACTED]") }

func redactBearerErrors(ctx context.Context, tx pg.Tx) error {
	_, err := tx.Exec(ctx, pg.Write(`set local log_parameter_max_length_on_error = 0`))
	return err
}

// AppendEvidence accepts a process report only from the executor's current registration. Its
// credential check holds that registration's row lock until the event transaction completes.
func (l *PG) AppendEvidence(ctx context.Context, sid uuid.UUID, reporter ExecutorCredential, ev event.Event) (int64, error) {
	if reporter.ExecutorID == "" || reporter.Incarnation == uuid.Nil || reporter.Token == "" {
		return 0, ErrFenced
	}
	if err := admit(evidenceDoor, ev); err != nil {
		return 0, err
	}
	body, err := event.ValidBody(ev.Body)
	if err != nil {
		return 0, fmt.Errorf("%w: invalid evidence body: %w", ErrWriter, err)
	}
	inc, err := event.Decode[event.Incarnation](body)
	if err != nil || inc.ExecutorID != reporter.ExecutorID || inc.Incarnation == uuid.Nil {
		return 0, ErrFenced
	}
	var seq int64
	err = l.pool.Write(ctx, func(ctx context.Context, tx pg.Tx) error {
		if err := redactBearerErrors(ctx, tx); err != nil {
			return err
		}
		if err := tx.QueryRow(ctx, pg.Write(`select public.agentsession_append_evidence($1, $2, $3, $4, $5, $6)`,
			sid, reporter.ExecutorID, reporter.Incarnation, bearerParameter{token: reporter.Token}, string(ev.Kind), string(body))).Scan(&seq); err != nil {
			return err
		}
		return settleEvidence(ctx, tx, sid, inc.ExecutorID, inc.Incarnation)
	})
	if err != nil {
		return 0, fmt.Errorf("sessionlog: append evidence to %s: %w", sid, appendCallError(err))
	}
	return seq, nil
}
