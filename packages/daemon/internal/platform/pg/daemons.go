package pg

import (
	"context"
	"fmt"
	"strings"

	"github.com/jackc/pgx/v5"
)

// A DaemonHolder is a session that holds a lock a daemon holds while it runs or writes, or a session
// named as a daemon's hold.
type DaemonHolder struct {
	// Project is the project whose lock the session holds, or that its name names; "" for the
	// claim index build's lock.
	Project string
	// Lock names the lock: "daemon", "leader gate", "claim index build" or "hold session".
	Lock string
	// PID is the session's server process; 0 where no server process holds the lock, as for a
	// prepared transaction.
	PID         int32
	Application string
}

func (h DaemonHolder) String() string {
	what := "the claim index build's lock"
	switch {
	case h.Lock == "hold session":
		what = fmt.Sprintf("the name of project %s's daemon hold", h.Project)
	case h.Project != "":
		what = fmt.Sprintf("project %s's %s lock", h.Project, h.Lock)
	}
	if h.PID == 0 {
		return fmt.Sprintf("a session the runner cannot see holds %s: no server process holds it, so a prepared transaction does (pg_prepared_xacts lists each)", what)
	}
	return fmt.Sprintf("the session %q (server pid %d) holds %s", h.Application, h.PID, what)
}

// daemonLock is one advisory lock a daemon holds, as pg_locks shows it.
type daemonLock struct {
	project, lock  string
	classid, objid uint32
	objsubid       int32
	// key and pair are the arguments of the lock's functions: one bigint, or two integers.
	key  int64
	pair [2]int32
}

// claimIndexBuildKey is the key of tryClaimIndexBuild.
const claimIndexBuildKey int64 = 4849322681856246872

// daemonLocks lists the locks of each project's daemon and leader gate, and the claim index build's.
func daemonLocks(ctx context.Context, q pgx.Tx, projects []string) ([]daemonLock, error) {
	var locks []daemonLock
	for _, project := range projects {
		var key int64
		var leader int32
		if err := q.QueryRow(ctx, `select `+daemonKey+`, `+leaderHash, project).Scan(&key, &leader); err != nil {
			return nil, fmt.Errorf("compute the locks of project %s: %w", project, err)
		}
		locks = append(locks,
			daemonLock{project: project, lock: "daemon", classid: uint32(uint64(key) >> 32), objid: uint32(key), objsubid: 1, key: key},
			daemonLock{project: project, lock: "leader gate", classid: uint32(NamespaceLeader), objid: uint32(leader), objsubid: 2, pair: [2]int32{NamespaceLeader, leader}})
	}
	claims := claimIndexBuildKey
	return append(locks, daemonLock{lock: "claim index build", classid: uint32(uint64(claims) >> 32), objid: uint32(claims), objsubid: 1, key: claims}), nil
}

type grantedLock struct {
	classid, objid uint32
	objsubid       int32
}

type lockGrant struct {
	pid         int32
	application string
}

// grants reads the granted advisory locks of the database: those of other sessions, or this
// session's exclusive ones.
func grants(ctx context.Context, q pgx.Tx, own bool) (map[grantedLock][]lockGrant, error) {
	whose := `l.pid is distinct from pg_backend_pid()`
	if own {
		whose = `l.pid = pg_backend_pid() and l.mode = 'ExclusiveLock'`
	}
	rows, err := q.Query(ctx, `select l.classid::bigint, l.objid::bigint, l.objsubid::int, coalesce(l.pid, 0), coalesce(a.application_name, '')
		from pg_locks l left join pg_stat_activity a on a.pid = l.pid
		where l.locktype = 'advisory' and l.granted and l.database = (select oid from pg_database where datname = current_database())
		  and `+whose+`
		order by 4`)
	if err != nil {
		return nil, fmt.Errorf("read the advisory locks of the database: %w", err)
	}
	found := map[grantedLock][]lockGrant{}
	var classid, objid int64
	var objsubid, pid int32
	var application string
	_, err = pgx.ForEachRow(rows, []any{&classid, &objid, &objsubid, &pid, &application}, func() error {
		lock := grantedLock{uint32(classid), uint32(objid), objsubid}
		found[lock] = append(found[lock], lockGrant{pid, application})
		return nil
	})
	if err != nil {
		return nil, fmt.Errorf("read the advisory locks of the database: %w", err)
	}
	return found, nil
}

// holdSessions reads each other session of the database named as a daemon's hold, as
// store/project_lock.go names it: "legion <project> boot <boot> pid <pid> host <host>".
func holdSessions(ctx context.Context, q pgx.Tx) ([]DaemonHolder, error) {
	rows, err := q.Query(ctx, `select pid, application_name from pg_stat_activity
		where datname = current_database() and pid <> pg_backend_pid() and application_name like 'legion % boot %'
		order by pid`)
	if err != nil {
		return nil, fmt.Errorf("read the sessions of the database: %w", err)
	}
	var holders []DaemonHolder
	var pid int32
	var application string
	_, err = pgx.ForEachRow(rows, []any{&pid, &application}, func() error {
		project, _, _ := strings.Cut(strings.TrimPrefix(application, "legion "), " boot ")
		holders = append(holders, DaemonHolder{Project: project, Lock: "hold session", PID: pid, Application: application})
		return nil
	})
	if err != nil {
		return nil, fmt.Errorf("read the sessions of the database: %w", err)
	}
	return holders, nil
}

// DaemonHolders returns, taking no lock, each other session named as a daemon's hold and each
// session that holds the lock of a project's daemon, a project's leader gate in either mode or the
// claim index build's lock: the daemons a run would refuse.
func (t *MigrationTx) DaemonHolders(ctx context.Context, projects []string) ([]DaemonHolder, error) {
	holders, err := holdSessions(ctx, t.tx)
	if err != nil {
		return nil, err
	}
	locks, err := daemonLocks(ctx, t.tx, projects)
	if err != nil {
		return nil, err
	}
	granted, err := grants(ctx, t.tx, false)
	if err != nil {
		return nil, err
	}
	for _, lock := range locks {
		for _, grant := range granted[grantedLock{lock.classid, lock.objid, lock.objsubid}] {
			holders = append(holders, DaemonHolder{Project: lock.project, Lock: lock.lock, PID: grant.pid, Application: grant.application})
		}
	}
	return holders, nil
}

// HoldDaemonsOff takes for the transaction, without waiting, the lock of each project's daemon, each
// project's leader gate exclusively and the claim index build's lock, which keeps a daemon from
// starting or writing until the transaction ends. It returns each other session named as a daemon's
// hold, and the holder of each lock it could not take.
func (t *MigrationTx) HoldDaemonsOff(ctx context.Context, projects []string) ([]DaemonHolder, error) {
	holders, err := holdSessions(ctx, t.tx)
	if err != nil {
		return nil, err
	}
	locks, err := daemonLocks(ctx, t.tx, projects)
	if err != nil {
		return nil, err
	}
	var refused []daemonLock
	for _, lock := range locks {
		var took bool
		if lock.objsubid == 2 {
			err = t.tx.QueryRow(ctx, `select pg_try_advisory_xact_lock($1::int4, $2::int4)`, lock.pair[0], lock.pair[1]).Scan(&took)
		} else {
			err = t.tx.QueryRow(ctx, `select pg_try_advisory_xact_lock($1::bigint)`, lock.key).Scan(&took)
		}
		if err != nil {
			return nil, fmt.Errorf("take the %s lock of %q: %w", lock.lock, lock.project, err)
		}
		if !took {
			refused = append(refused, lock)
		}
	}
	if len(refused) == 0 {
		return holders, nil
	}
	granted, err := grants(ctx, t.tx, false)
	if err != nil {
		return nil, err
	}
	for _, lock := range refused {
		found := granted[grantedLock{lock.classid, lock.objid, lock.objsubid}]
		if len(found) == 0 {
			found = []lockGrant{{}}
		}
		for _, grant := range found {
			holders = append(holders, DaemonHolder{Project: lock.project, Lock: lock.lock, PID: grant.pid, Application: grant.application})
		}
	}
	return holders, nil
}

// DaemonLocksNotHeld names each lock HoldDaemonsOff takes for projects that this session does not
// hold exclusively, such as "project LEGION's daemon lock".
func (t *MigrationTx) DaemonLocksNotHeld(ctx context.Context, projects []string) ([]string, error) {
	locks, err := daemonLocks(ctx, t.tx, projects)
	if err != nil {
		return nil, err
	}
	own, err := grants(ctx, t.tx, true)
	if err != nil {
		return nil, err
	}
	var missing []string
	for _, lock := range locks {
		if len(own[grantedLock{lock.classid, lock.objid, lock.objsubid}]) > 0 {
			continue
		}
		if lock.project == "" {
			missing = append(missing, "the claim index build's lock")
		} else {
			missing = append(missing, fmt.Sprintf("project %s's %s lock", lock.project, lock.lock))
		}
	}
	return missing, nil
}
