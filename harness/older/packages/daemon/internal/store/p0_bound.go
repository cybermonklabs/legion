package store

import (
	"context"
	"errors"
	"fmt"
	"math"
	"strings"
	"time"

	"github.com/jackc/pgx/v5"
)

type P0BoundMode string

const (
	P0BoundSet       P0BoundMode = "bound"
	P0BoundUnbounded P0BoundMode = "unbounded"
	P0BoundCleared   P0BoundMode = "cleared"
)

type P0BoundChange struct {
	ID      int64
	Project string
	Mode    P0BoundMode
	Bound   int
	By      PauseActor
	Reason  string
	At      time.Time
}

func (c P0BoundChange) Stands() bool { return c.Mode == P0BoundSet || c.Mode == P0BoundUnbounded }

const P0BoundMax = math.MaxInt32

var P0BoundRange = fmt.Sprintf("a whole number from 1 to %d", P0BoundMax)

func ValidP0Bound(n int) bool { return n >= 1 && n <= P0BoundMax }

func EffectiveP0Bound(configured *int, newest P0BoundChange, found bool) *int {
	if !found || !newest.Stands() {
		return configured
	}
	if newest.Mode == P0BoundUnbounded {
		return nil
	}
	return new(newest.Bound)
}

const p0BoundColumns = `id, project, mode, coalesce(bound, 0), by_kind, by_session, reason, changed_at`

func scanP0BoundChange(row pgx.Row) (P0BoundChange, error) {
	var c P0BoundChange
	var mode, kind string
	if err := row.Scan(&c.ID, &c.Project, &mode, &c.Bound, &kind, &c.By.Session, &c.Reason, &c.At); err != nil {
		return P0BoundChange{}, err
	}
	c.Mode, c.By.Kind, c.At = P0BoundMode(mode), PauseActorKind(kind), c.At.UTC()
	return c, nil
}

func P0BoundTx(ctx context.Context, tx pgx.Tx, project string) (P0BoundChange, bool, error) {
	c, err := scanP0BoundChange(tx.QueryRow(ctx, `select `+p0BoundColumns+` from project_p0_bound_changes
		where project = $1 order by id desc limit 1`, project))
	if errors.Is(err, pgx.ErrNoRows) {
		return P0BoundChange{}, false, nil
	}
	if err != nil {
		return P0BoundChange{}, false, fmt.Errorf("read the P0 bound of %s: %w", project, err)
	}
	return c, true, nil
}

func RecordP0BoundChangeTx(ctx context.Context, tx pgx.Tx, change P0BoundChange) (P0BoundChange, error) {
	var bound *int
	switch change.Mode {
	case P0BoundSet:
		if !ValidP0Bound(change.Bound) {
			return P0BoundChange{}, fmt.Errorf("set the P0 bound of %s to %d: a bound is %s", change.Project, change.Bound, P0BoundRange)
		}
		bound = &change.Bound
	case P0BoundUnbounded, P0BoundCleared:
		if change.Bound != 0 {
			return P0BoundChange{}, fmt.Errorf("change the P0 bound of %s (%s): only a set names a number, and this one names %d",
				change.Project, change.Mode, change.Bound)
		}
	default:
		return P0BoundChange{}, fmt.Errorf("change the P0 bound of %s: %q is no change of it", change.Project, change.Mode)
	}
	if strings.TrimSpace(change.Reason) == "" {
		return P0BoundChange{}, fmt.Errorf("change the P0 bound of %s: a change says why it is made", change.Project)
	}
	if err := change.By.validate(); err != nil {
		return P0BoundChange{}, fmt.Errorf("change the P0 bound of %s: %w", change.Project, err)
	}
	if err := tx.QueryRow(ctx, `insert into project_p0_bound_changes (project, mode, bound, by_kind, by_session, reason, changed_at)
		values ($1, $2, $3, $4, $5, $6, $7) returning id`,
		change.Project, string(change.Mode), bound, string(change.By.Kind), change.By.Session, change.Reason, change.At).Scan(&change.ID); err != nil {
		return P0BoundChange{}, fmt.Errorf("change the P0 bound of %s: %w", change.Project, err)
	}
	return change, nil
}
