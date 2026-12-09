package store

import (
	"context"
	"errors"
	"fmt"
	"time"

	"github.com/jackc/pgx/v5"
)

// LegacyP0BoundLive is the historical value left by a stored set of the retired P0 bound.
// It is served only to older readers and never controls admission.
type LegacyP0BoundLive struct {
	Bound  *int
	By     PauseActor
	Reason string
	At     time.Time
}

// LegacyP0BoundLiveTx reads the newest stored change of project's retired P0 bound through tx.
// project is the Dispatch key. A set to a number or to none stands; a clear, an unknown mode,
// or a project with no stored change answers found false. Nothing writes this history here.
func LegacyP0BoundLiveTx(ctx context.Context, tx pgx.Tx, project string) (LegacyP0BoundLive, bool, error) {
	var live LegacyP0BoundLive
	var mode, kind, session string
	err := tx.QueryRow(ctx, `select mode, bound, by_kind, by_session, reason, changed_at from project_p0_bound_changes
		where project = $1 order by id desc limit 1`, project).Scan(&mode, &live.Bound, &kind, &session, &live.Reason, &live.At)
	if errors.Is(err, pgx.ErrNoRows) {
		return LegacyP0BoundLive{}, false, nil
	}
	if err != nil {
		return LegacyP0BoundLive{}, false, fmt.Errorf("read the newest stored change of the retired P0 bound of %s: %w", project, err)
	}
	if mode != "bound" && mode != "unbounded" {
		return LegacyP0BoundLive{}, false, nil
	}
	live.By = PauseActor{Kind: PauseActorKind(kind), Session: session}
	live.At = live.At.UTC()
	return live, true, nil
}
