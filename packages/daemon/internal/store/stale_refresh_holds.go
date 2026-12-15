package store

import (
	"context"
	"errors"
	"fmt"
	"math"
	"time"

	"github.com/jackc/pgx/v5"

	"github.com/sjawhar/legion/daemon/internal/claim"
)

// StaleRefreshHold is the wait of one launch of a claim whose automatic stale-plugin refresh the
// replacement hold defers (supervise.ReplacementHold), as stale_refresh_holds keeps it: the claim,
// the launch's generation, when the daemon first saw that launch's refresh deferred (HeldSince),
// and when it queued that launch's refresh-held telling (ToldAt), the zero time while it has not.
// Both times are the daemon's clock, never the database's, so they compare with a task's queue
// time and with the limit the daemon reads on that clock; each reads back in UTC, to the
// microsecond the column keeps.
type StaleRefreshHold struct {
	Token      claim.Token
	Generation uint64
	HeldSince  time.Time
	ToldAt     time.Time
}

// StartStaleRefreshHold keeps at, through tx, as the start of the hold of token's launch
// generation, unless a start of that launch is kept already, and answers the hold as it stands:
// the start never moves once written. The insert and the read are two statements, so under the
// read committed isolation of Transact a start that waited on another transaction's insert of the
// same launch reads the start that transaction committed, where one statement's snapshot, taken
// before that commit, would find no row.
func StartStaleRefreshHold(ctx context.Context, tx pgx.Tx, token claim.Token, generation uint64, at time.Time) (StaleRefreshHold, error) {
	launch, err := staleRefreshLaunch(token, generation)
	if err != nil {
		return StaleRefreshHold{}, err
	}
	if _, err := tx.Exec(ctx, `insert into stale_refresh_holds (claim_token, generation, held_since) values ($1, $2, $3)
		on conflict (claim_token, generation) do nothing`, string(token), launch, at); err != nil {
		return StaleRefreshHold{}, fmt.Errorf("start the stale refresh hold of %s at generation %d: %w", token, generation, err)
	}
	hold, err := readStaleRefreshHold(ctx, tx, token, launch)
	if err != nil {
		return StaleRefreshHold{}, fmt.Errorf("read the stale refresh hold of %s at generation %d after its start: %w", token, generation, err)
	}
	return hold, nil
}

// StaleRefreshHoldOf is, through tx, the hold of token's launch generation, and whether one is
// kept: a launch whose refresh was never held answers the zero hold and false.
func StaleRefreshHoldOf(ctx context.Context, tx pgx.Tx, token claim.Token, generation uint64) (StaleRefreshHold, bool, error) {
	launch, err := staleRefreshLaunch(token, generation)
	if err != nil {
		return StaleRefreshHold{}, false, err
	}
	hold, err := readStaleRefreshHold(ctx, tx, token, launch)
	if errors.Is(err, pgx.ErrNoRows) {
		return StaleRefreshHold{}, false, nil
	}
	if err != nil {
		return StaleRefreshHold{}, false, fmt.Errorf("read the stale refresh hold of %s at generation %d: %w", token, generation, err)
	}
	return hold, true, nil
}

// MarkStaleRefreshHoldTold keeps at, through tx, as the moment the hold of token's launch
// generation was told, in the transaction that queues the telling. It refuses a launch no hold is
// kept for, so that the telling rolls back with it rather than standing with no mark that stops
// the next sweep from telling it again.
func MarkStaleRefreshHoldTold(ctx context.Context, tx pgx.Tx, token claim.Token, generation uint64, at time.Time) error {
	launch, err := staleRefreshLaunch(token, generation)
	if err != nil {
		return err
	}
	tag, err := tx.Exec(ctx, `update stale_refresh_holds set told_at = $3 where claim_token = $1 and generation = $2`,
		string(token), launch, at)
	if err != nil {
		return fmt.Errorf("mark the stale refresh hold of %s at generation %d told: %w", token, generation, err)
	}
	if tag.RowsAffected() != 1 {
		return fmt.Errorf("mark the stale refresh hold of %s at generation %d told: no hold of that launch is kept", token, generation)
	}
	return nil
}

// staleRefreshLaunch is generation as the bigint column holds it. No claim row holds a generation
// above it (putClaim refuses one), so a generation past it is no launch and is refused rather than
// wrapped to a negative key.
func staleRefreshLaunch(token claim.Token, generation uint64) (int64, error) {
	if generation > math.MaxInt64 {
		return 0, fmt.Errorf("the stale refresh hold of %s: its generation %d does not fit a bigint", token, generation)
	}
	return int64(generation), nil
}

// readStaleRefreshHold reads the hold of token's launch, answering pgx.ErrNoRows where none is kept.
func readStaleRefreshHold(ctx context.Context, tx pgx.Tx, token claim.Token, launch int64) (StaleRefreshHold, error) {
	var told *time.Time
	hold := StaleRefreshHold{Token: token, Generation: uint64(launch)}
	if err := tx.QueryRow(ctx, `select held_since, told_at from stale_refresh_holds where claim_token = $1 and generation = $2`,
		string(token), launch).Scan(&hold.HeldSince, &told); err != nil {
		return StaleRefreshHold{}, err
	}
	hold.HeldSince = hold.HeldSince.UTC()
	if told != nil {
		hold.ToldAt = told.UTC()
	}
	return hold, nil
}
