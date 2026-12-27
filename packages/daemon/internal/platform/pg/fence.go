package pg

import (
	"context"
	"fmt"
)

const tryLeader = `select pg_try_advisory_xact_lock(1208002, hashtext($1::text))`

// TryLeaderKey takes project's leader key exclusively on q's transaction when no other session
// holds it, shared or exclusive, and reports whether it took it. A session that holds the key is a
// boot taking an epoch or an open gated write of project; the try never waits for either.
func TryLeaderKey(ctx context.Context, q Querier, project string) (bool, error) {
	var took bool
	if err := q.QueryRow(ctx, tryLeader, project).Scan(&took); err != nil {
		return false, fmt.Errorf("try the leader key of %s: %w", project, err)
	}
	return took, nil
}

// AdmitLeaderWrites makes the leader_admission trigger admit the writes of leader that q's
// transaction makes after it. It takes the migration lock and sets the admission contract, the two
// facts the trigger reads from the writing transaction; a write of leader without both is refused.
func AdmitLeaderWrites(ctx context.Context, q Querier) error {
	if _, err := q.Exec(ctx, takeMigrate); err != nil {
		return fmt.Errorf("take the migration lock for a write of leader: %w", err)
	}
	if _, err := q.Exec(ctx, admitEpochTake, LeaderAdmissionContract); err != nil {
		return fmt.Errorf("set the leader admission for a write of leader: %w", err)
	}
	return nil
}
