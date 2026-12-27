package pg

import (
	"context"
	"fmt"
)

const (
	tryLeader    = `select pg_try_advisory_xact_lock(` + leaderNamespace + `, ` + leaderKeyOf + `)`
	tryDaemonKey = `select pg_try_advisory_xact_lock(` + daemonKeyOf + `)`
)

const projectKeysHeld = `select
		exists (select 1 from pg_catalog.pg_locks l where l.locktype = 'advisory' and l.granted and l.pid <> pg_backend_pid()
			and l.database = (select oid from pg_catalog.pg_database where datname = current_database()) and l.objsubid = 1
			and ((l.classid::bigint << 32) | l.objid::bigint) = ` + daemonKeyOf + `),
		exists (select 1 from pg_catalog.pg_locks l where l.locktype = 'advisory' and l.granted and l.pid <> pg_backend_pid()
			and l.database = (select oid from pg_catalog.pg_database where datname = current_database()) and l.objsubid = 2
			and l.classid = ` + leaderNamespace + ` and l.objid = (` + leaderKeyOf + `::bigint & 4294967295)::oid)`

const projectKeysOf = `select ` + daemonKeyOf + `, ` + leaderNamespace + `::bigint, ` + leaderKeyOf + `::bigint & 4294967295`

const fenceEpochs = `with fenced as (update leader set ` + epochMove + ` where project <> all($1::text[]) returning project, epoch)
	select coalesce(array_agg(project order by project collate "C"), '{}'), coalesce(array_agg(epoch order by project collate "C"), '{}')
	from fenced`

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

// TryDaemonKey takes project's daemon hold key, the key a daemon of project holds on its session
// while it serves (TryLockDaemon), on q's transaction when no other session holds it, and reports
// whether it took it. The try never waits, and the transaction's end lets the key go.
func TryDaemonKey(ctx context.Context, q Querier, project string) (bool, error) {
	var took bool
	if err := q.QueryRow(ctx, tryDaemonKey, project).Scan(&took); err != nil {
		return false, fmt.Errorf("try the daemon hold key of %s: %w", project, err)
	}
	return took, nil
}

// ProjectKeysHeld reports whether a session of this database other than q's holds project's daemon
// hold key, and whether one holds project's leader key, shared or exclusive. It reads pg_locks and
// takes neither key.
func ProjectKeysHeld(ctx context.Context, q Querier, project string) (hold, writer bool, err error) {
	if err = q.QueryRow(ctx, projectKeysHeld, project).Scan(&hold, &writer); err != nil {
		return false, false, fmt.Errorf("read who holds the keys of %s: %w", project, err)
	}
	return hold, writer, nil
}

// ProjectKeys are a project's daemon hold key and leader key as a granted row of pg_locks shows
// them. Hold is classid<<32 | objid of the hold's row, whose objsubid is 1; WriterClass and Writer
// are classid and objid of the leader key's row, whose objsubid is 2.
type ProjectKeys struct {
	Hold                int64
	WriterClass, Writer int64
}

// ProjectKeysOf computes project's daemon hold key and leader key on q. It takes neither key.
func ProjectKeysOf(ctx context.Context, q Querier, project string) (ProjectKeys, error) {
	var keys ProjectKeys
	if err := q.QueryRow(ctx, projectKeysOf, project).Scan(&keys.Hold, &keys.WriterClass, &keys.Writer); err != nil {
		return ProjectKeys{}, fmt.Errorf("compute the keys of %s: %w", project, err)
	}
	return keys, nil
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

// FenceEpochsTx moves the leader epoch of each project on tx one past its stored epoch and clears
// its boot, as TakeEpochTx does for one project, but leaves each project that except names. Each
// pool of a moved project is then deposed at its next write. It admits its writes first, as
// AdmitLeaderWrites does. It takes no leader key: the caller holds what keeps the moved projects'
// gated writes out, such as the leader table's lock. It returns each moved project with its new
// epoch and the epoch it moved from, ordered by project.
func FenceEpochsTx(ctx context.Context, tx Querier, except ...string) ([]Epoch, error) {
	if err := AdmitLeaderWrites(ctx, tx); err != nil {
		return nil, err
	}
	var projects []string
	var epochs []int64
	if err := tx.QueryRow(ctx, fenceEpochs, append([]string{}, except...)).Scan(&projects, &epochs); err != nil {
		return nil, fmt.Errorf("fence the leader epochs: %w", err)
	}
	fenced := make([]Epoch, len(projects))
	for i, project := range projects {
		fenced[i] = Epoch{Project: project, Epoch: epochs[i], Previous: epochs[i] - 1}
	}
	return fenced, nil
}
