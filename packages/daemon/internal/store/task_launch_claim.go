package store

import (
	"context"
	"errors"

	"github.com/jackc/pgx/v5"

	"github.com/sjawhar/legion/daemon/internal/claim"
)

// ClaimTaskLaunch is the live task launch that binds a claim's process.
type ClaimTaskLaunch struct {
	Issue     string
	Attempt   string
	Launch    uint64
	BindingID string
}

// LiveTaskLaunchOfClaim reads the task launch that binds this claim's process: not ended, at the
// claim's process generation, and with no other session recorded on it.
func LiveTaskLaunchOfClaim(ctx context.Context, pool TxPool, token claim.Token, session string, generation uint64) (ClaimTaskLaunch, bool, error) {
	type found struct {
		launch ClaimTaskLaunch
		ok     bool
	}
	read, err := ReadOnly(ctx, pool, "read the task launch of a claim", func(ctx context.Context, tx pgx.Tx) (found, error) {
		var l ClaimTaskLaunch
		var number int64
		err := tx.QueryRow(ctx, `select issue, attempt::text, launch, binding_id::text from task_agent_launches
			where claim_token = $1 and process_generation = $2 and ended_at is null and session in ('', $3)
			order by launch desc limit 1`, string(token), int64(generation), session).Scan(&l.Issue, &l.Attempt, &number, &l.BindingID)
		if errors.Is(err, pgx.ErrNoRows) {
			return found{}, nil
		}
		if err != nil {
			return found{}, err
		}
		l.Launch = uint64(number)
		return found{launch: l, ok: true}, nil
	})
	return read.launch, read.ok, err
}
