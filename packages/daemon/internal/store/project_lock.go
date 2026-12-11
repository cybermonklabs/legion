package store

import (
	"cmp"
	"context"
	"errors"
	"fmt"
	"log/slog"
	"os"
	"slices"
	"strconv"
	"strings"
	"sync"
	"time"

	"github.com/jackc/pgx/v5"
)

// The hold a daemon takes on its project in its store: a PostgreSQL session advisory lock on the
// project's key, on a connection of the hold's own that it keeps until its daemon's run ends, so a
// second live daemon of the project on the same database is refused.
//
// The key is hashtextextended('legion.daemon:' || project, 0), in the one-key space of the daemon's
// advisory locks (pause_pod_holds.go lists them). The prefix and the seed are fixed and every later
// release keeps them: a daemon is refused by another release's daemon only while both take the
// same key.

// ErrProjectHeld is a take refused because another session holds the project's key: a live
// daemon of the project, or of a project whose key collides with it (ProjectHeldError).
var ErrProjectHeld = errors.New("the project is held by another live daemon on this database")

// ErrProjectLost is a check that found the project's key held by another session than the hold's
// own, its earlier session's aside (ProjectLostError).
var ErrProjectLost = errors.New("the project's hold was taken by another session on this database")

// holderReads is how many tries in all a take makes of the key while each finds it held by a
// session that has ended by the time the take reads it.
const holderReads = 3

// keyFilter is the condition, on a row of pg_locks, that the row is the advisory lock of the key
// $1 on this database, granted. A one-key advisory lock shows its key split in two, the high 32
// bits in classid and the low 32 in objid, as unsigned oids, with objsubid 1. Both halves of the
// key are masked to 32 bits before the compare: the high half of a negative key, as the shift
// gives it, is negative, so an unmasked compare matches no row, and one that casts it to an oid
// fails with OID out of range.
const keyFilter = `locktype = 'advisory' and granted and objsubid = 1
	and database = (select oid from pg_database where datname = current_database())
	and classid::bigint = ($1::bigint >> 32) & 4294967295
	and objid::bigint = $1::bigint & 4294967295`

// ProjectLockOptions are what TakeProject gives a hold.
type ProjectLockOptions struct {
	// IdleBound is the idle_session_timeout every session of the hold carries on PostgreSQL 14
	// and later: the server ends a session that sends nothing for that long, so a silent holder (a
	// lost host, a frozen process) lets its project go.
	IdleBound time.Duration
	// Log is where the take writes its warning about a server with no idle bound; slog.Default()
	// where it is nil.
	Log *slog.Logger
	// pid and host are the holder's process id and host name, which its session's name gives:
	// os.Getpid() and os.Hostname() where they are zero. A test sets them to name a holder it reads
	// back.
	pid  int
	host string
	// serverVersion reads the server's version off a session, serverVersionOf where it is nil. A
	// test replaces it to stand for an older server.
	serverVersion func(*pgx.Conn) string
}

// ProjectLock is a daemon's hold on its project. Its session is a connection of its own, made from
// the pool's parsed configuration and never from the raw DSN, which can carry pgxpool's own keys
// (pool_max_conns) that only pgxpool.ParseConfig takes out. No pool connection can carry the lock:
// a migration's connection runs DISCARD ALL, which ends a session's advisory locks
// (releaseMigrationConn), and the daemon's stop resets the pool. The server ends the lock with its
// session, so a daemon that ends, in any way, lets its project go.
//
// The session's application_name names the holder, `legion <project> boot <id> pid <pid> host
// <host>`, with `boot -` until the daemon names its boot (NameBoot), so a refused take can name the
// live daemon (ProjectHeldError). The host is last because the server keeps 63 bytes of the name
// and cuts the end.
//
// Every statement on the session runs in a read-only TransactWith on the *pgx.Conn: a session
// advisory lock outlives the transaction it was taken in, and PostgreSQL takes it, frees it and
// sets the session's name and idle bound in a read-only transaction. Its methods are safe for
// concurrent use: mu guards the session.
//
// The hold tells its own sessions from another daemon's by each session's server pid and
// backend_start, which it reads right after each dial, before any take runs on that session
// (dial), and keeps until a read of pg_stat_activity shows that session ended (own). A check whose
// take is refused by a holder whose pid and backend_start the hold recorded waits for the server to
// end that session; any other holder is another daemon's (Check). A pid alone does not tell them
// apart: the server gives a pid again to a later session, and a take whose answer is lost leaves a
// session whose pid the hold never read.
type ProjectLock struct {
	project       string
	pid           int
	host          string
	idleBound     time.Duration
	serverVersion func(*pgx.Conn) string
	pool          *Pool
	observer      LockObserver
	acquired      time.Time

	mu sync.Mutex
	// config is the configuration every dial of the hold copies: the pool's. A test points it at
	// another address.
	config *pgx.ConnConfig
	// conn is the session that holds the key. It is nil once a check lost the session and has not
	// taken the key again, and after Release.
	conn *pgx.Conn
	// key is the project's key, as the server hashed it at the take.
	key int64
	// serverPID is the backend pid of the last session that took the key, which ServerPID, a
	// check's outcome and the logs give. It decides nothing: a check tells the hold's own sessions
	// by own.
	serverPID int32
	// own is the server pid and backend_start of each session the hold dialled that no read of
	// pg_stat_activity has yet shown ended: each dial records its session's before any take runs on
	// it, and drops those pg_stat_activity no longer shows (dial). A check whose take is refused by
	// one of them waits for the server to end it rather than reading it as another daemon's
	// (Check).
	own []sessionID
	// boot is the daemon_boot row the session's name gives, 0 until NameBoot.
	boot     int64
	released bool
}

// TakeProject takes project's hold: it dials a session of its own from the pool's parsed
// configuration, named for the holder, records the session's server pid and backend_start (dial),
// takes the project's key on it and keeps the session's backend pid. On a server of PostgreSQL 14
// or later the session carries options.IdleBound as its idle_session_timeout; on an older server,
// or one whose version it cannot read, it sets none and logs one warning that names the version as
// the server gave it. A key another session holds is refused with a *ProjectHeldError
// (ErrProjectHeld) naming that session, and the dialled session is closed. Every other failure, the
// dial's included, is returned as it is.
func (s *Store) TakeProject(ctx context.Context, project string, options ProjectLockOptions) (*ProjectLock, error) {
	if project == "" {
		return nil, errors.New("store: take a project's hold: no project named")
	}
	hold := &ProjectLock{
		project:       project,
		pid:           cmp.Or(options.pid, os.Getpid()),
		host:          options.host,
		idleBound:     options.IdleBound,
		serverVersion: options.serverVersion,
		config:        s.Pool().Config().ConnConfig.Copy(),
		pool:          s.Pool(),
	}
	if hold.host == "" {
		host, err := os.Hostname()
		if err != nil {
			return nil, fmt.Errorf("store: read the host name project %s's hold names: %w", project, err)
		}
		hold.host = host
	}
	if hold.serverVersion == nil {
		hold.serverVersion = serverVersionOf
	}
	taken, err := hold.take(ctx)
	if err != nil {
		return nil, err
	}
	hold.conn, hold.key, hold.serverPID = taken.conn, taken.key, taken.serverPID
	if !taken.idleBound {
		log := cmp.Or(options.Log, slog.Default())
		log.Warn("store: the server sets no idle bound on the project's hold, so a silent holder keeps the hold until TCP ends its session",
			"project", project, "serverVersion", taken.version)
	}
	return hold, nil
}

// ServerPID is the backend pid of the last session that took the hold's key.
func (h *ProjectLock) ServerPID() int32 {
	h.mu.Lock()
	defer h.mu.Unlock()
	return h.serverPID
}

// PID is the holder's process id, which its session's name gives.
func (h *ProjectLock) PID() int { return h.pid }

// Host is the holder's host name, which its session's name gives.
func (h *ProjectLock) Host() string { return h.host }

// NameBoot names the daemon_boot row boot in the session's application_name, so a take this hold
// refuses names it. The hold keeps it, so a session a later check takes again is named for it too.
// A hold with no session, which a check lost, names it at its next take.
func (h *ProjectLock) NameBoot(ctx context.Context, boot int64) error {
	h.mu.Lock()
	defer h.mu.Unlock()
	h.boot = boot
	if h.conn == nil {
		return nil
	}
	name := h.name()
	_, err := ReadOnly(ctx, h.conn, "name project "+h.project+"'s hold for its boot", func(ctx context.Context, tx pgx.Tx) (struct{}, error) {
		if _, err := tx.Exec(ctx, `select set_config('application_name', $1, false)`, name); err != nil {
			return struct{}{}, fmt.Errorf("name project %s's hold %q: %w", h.project, name, err)
		}
		return struct{}{}, nil
	})
	return err
}

// ProjectCheckState is what a check of a hold found (ProjectLock.Check). Its zero value names
// none: a check that answers an error answers it.
type ProjectCheckState int

const (
	// ProjectCheckHeld is a session that answered, and holds the key.
	ProjectCheckHeld ProjectCheckState = iota + 1
	// ProjectCheckTakenAgain is a key the check took again on a new session, after the hold had
	// lost its own.
	ProjectCheckTakenAgain
	// ProjectCheckOwnEarlierSession is a key held by a session the hold dialled before, one whose
	// server pid and backend_start it recorded, which the server has yet to end; the next check
	// tries again. The server ends that session at the latest at its idle bound, or at
	// idle_in_transaction_session_timeout where it waits inside a transaction.
	ProjectCheckOwnEarlierSession
	// ProjectCheckNotTaken is a hold with no session that holds the key, whose dial or take failed
	// or did not answer within the check's bound; the next check tries again.
	ProjectCheckNotTaken
)

// ProjectCheckOutcome is what one check of a hold found.
type ProjectCheckOutcome struct {
	State ProjectCheckState
	// ServerPID is the backend pid of the session that holds the key: the hold's own for
	// ProjectCheckHeld, its new session's for ProjectCheckTakenAgain, the earlier session's for
	// ProjectCheckOwnEarlierSession, and 0 otherwise.
	ServerPID int32
	// Loss is why this check read the hold's session as lost: no answer within the check's bound,
	// or an answer that it no longer holds the key. It is nil for ProjectCheckHeld, and for a
	// check that began with no session, an earlier check having lost it.
	Loss error
	// NotTaken is the failure of the dial or the take, for ProjectCheckNotTaken.
	NotTaken error
}

// Check asks the hold's session, under ctx, which the caller bounds, whether pg_locks shows the
// key granted to that session. A session that gives no answer within the bound, or answers that it
// does not hold the key, is lost: the check closes it, dials a new one and takes the key again
// (ProjectCheckTakenAgain). A take refused by a session the hold dialled before, one whose server
// pid and backend_start it recorded (own), is waited for (ProjectCheckOwnEarlierSession), and a
// dial or a take that fails is left to the next check (ProjectCheckNotTaken); a check that begins
// with no session goes straight to the dial. A take refused by any other session, one with a pid
// the hold recorded and another backend_start included, is answered as a *ProjectLostError
// (ErrProjectLost) naming that session, with an outcome whose State is zero and whose Loss says why
// the check read its session as lost. A pid alone does not tell the two apart: the server gives a
// pid again to a later session, and a take whose answer is lost leaves a session whose pid the hold
// never read. A check after Release answers an error and does nothing.
func (h *ProjectLock) Check(ctx context.Context) (ProjectCheckOutcome, error) {
	h.mu.Lock()
	defer h.mu.Unlock()
	if h.released {
		return ProjectCheckOutcome{}, fmt.Errorf("store: project %s's hold was released", h.project)
	}
	var loss error
	if h.conn != nil {
		held, err := ReadOnly(ctx, h.conn, "check project "+h.project+"'s hold", h.holdsKey)
		if err == nil && held {
			return ProjectCheckOutcome{State: ProjectCheckHeld, ServerPID: h.serverPID}, nil
		}
		if err != nil {
			loss = fmt.Errorf("project %s's hold session, server session %d, gave no answer: %w", h.project, h.serverPID, err)
		} else {
			loss = fmt.Errorf("project %s's hold session, server session %d, no longer holds the project's key", h.project, h.serverPID)
		}
		_ = h.conn.Close(ctx)
		h.endHold()
		h.conn = nil
	}
	taken, err := h.take(ctx)
	if err == nil {
		h.conn, h.key, h.serverPID = taken.conn, taken.key, taken.serverPID
		return ProjectCheckOutcome{State: ProjectCheckTakenAgain, ServerPID: taken.serverPID, Loss: loss}, nil
	}
	var refused *ProjectHeldError
	switch {
	case !errors.As(err, &refused):
		return ProjectCheckOutcome{State: ProjectCheckNotTaken, Loss: loss, NotTaken: err}, nil
	case h.owns(sessionID{pid: refused.Holder.ServerPID, start: refused.Holder.ServerStarted}):
		return ProjectCheckOutcome{State: ProjectCheckOwnEarlierSession, ServerPID: refused.Holder.ServerPID, Loss: loss}, nil
	default:
		return ProjectCheckOutcome{Loss: loss}, &ProjectLostError{Project: h.project, Holder: refused.Holder}
	}
}

// holdsKey reads whether pg_locks shows the hold's key granted to tx's own session.
func (h *ProjectLock) holdsKey(ctx context.Context, tx pgx.Tx) (bool, error) {
	var held bool
	if err := tx.QueryRow(ctx, `select exists (select 1 from pg_locks where pid = pg_backend_pid() and `+keyFilter+`)`,
		h.key).Scan(&held); err != nil {
		return false, fmt.Errorf("read whether the session holds project %s's key: %w", h.project, err)
	}
	return held, nil
}

// owns reports whether session is one the hold dialled and recorded (own).
func (h *ProjectLock) owns(session sessionID) bool {
	return slices.ContainsFunc(h.own, session.is)
}

// Release lets the project go: it runs pg_advisory_unlock on the hold's session, which frees the
// key before it answers, and then closes the session. A close alone returns once Terminate is
// sent, before the server's session has ended, so a take made right after it could still be
// refused. A session that does not answer within ctx is only closed, and the server frees the key
// as that session ends. The session is closed whatever the unlock answers; the error says the
// unlock failed, or that the session no longer held the key. A hold with no session, and a hold
// already released, have nothing to let go.
func (h *ProjectLock) Release(ctx context.Context) error {
	h.mu.Lock()
	defer h.mu.Unlock()
	if h.released {
		return nil
	}
	h.released = true
	defer h.endHold()
	conn := h.conn
	h.conn = nil
	if conn == nil || conn.IsClosed() {
		return nil
	}
	unlocked, err := ReadOnly(ctx, conn, "release project "+h.project+"'s hold", func(ctx context.Context, tx pgx.Tx) (bool, error) {
		var unlocked bool
		if err := tx.QueryRow(ctx, `select pg_advisory_unlock($1::bigint)`, h.key).Scan(&unlocked); err != nil {
			return false, fmt.Errorf("unlock project %s's key: %w", h.project, err)
		}
		return unlocked, nil
	})
	_ = conn.Close(ctx)
	switch {
	case err != nil:
		return fmt.Errorf("store: unlock project %s's key on server session %d, which the release then closed: %w", h.project, h.serverPID, err)
	case !unlocked:
		return fmt.Errorf("store: project %s's hold session, server session %d, no longer held the project's key at its release", h.project, h.serverPID)
	}
	return nil
}

// name is the hold's application_name: the project, the boot or `-`, the holder's pid and host,
// with the host last because the server cuts the name at 63 bytes.
func (h *ProjectLock) name() string {
	boot := "-"
	if h.boot != 0 {
		boot = strconv.FormatInt(h.boot, 10)
	}
	return fmt.Sprintf("legion %s boot %s pid %d host %s", h.project, boot, h.pid, h.host)
}

// heldSession is a session a take holds the project's key on: its key, its backend pid, the
// server's version, and whether the session carries the idle bound.
type heldSession struct {
	conn      *pgx.Conn
	key       int64
	serverPID int32
	version   string
	idleBound bool
}

// sessionID names one server session: its backend pid and its backend_start, as pg_stat_activity
// shows them. The server gives a pid again to a later session, so a pid alone names no one session.
type sessionID struct {
	pid   int32
	start time.Time
}

// is reports whether id and other name the same session: the same pid, and backend_starts that are
// the same moment.
func (id sessionID) is(other sessionID) bool {
	return id.pid == other.pid && id.start.Equal(other.start)
}

// take dials a session for the hold under ctx (dial), which records the session's server pid and
// backend_start before any take runs on it, and takes the project's key on it, with the idle bound
// on a server that has one (idleBoundSupported). A key another session holds is answered as a
// *ProjectHeldError naming that session. A key whose holder has ended by the time the take reads
// it is tried again, up to holderReads tries in all, each in a transaction of its own, since a
// transaction reads pg_stat_activity once. Every session that did not take the key is closed.
func (h *ProjectLock) take(ctx context.Context) (heldSession, error) {
	conn, err := h.dial(ctx)
	if err != nil {
		return heldSession{}, err
	}
	taken := heldSession{conn: conn, version: h.serverVersion(conn)}
	idle := ""
	if idleBoundSupported(taken.version) {
		// Milliseconds with no unit, the unit this setting counts in, as Open writes its idle bound.
		idle = strconv.FormatInt(h.idleBound.Milliseconds(), 10)
		taken.idleBound = true
	}
	for range holderReads {
		took, err := ReadOnly(ctx, conn, "take project "+h.project+"'s hold", func(ctx context.Context, tx pgx.Tx) (takeRead, error) {
			return h.takeKey(ctx, tx, idle)
		})
		switch {
		case err != nil:
			_ = conn.Close(ctx)
			h.endHold()
			return heldSession{}, err
		case took.took:
			taken.key, taken.serverPID = took.key, took.serverPID
			return taken, nil
		case took.holder != nil:
			_ = conn.Close(ctx)
			return heldSession{}, &ProjectHeldError{Project: h.project, Holder: *took.holder}
		}
	}
	_ = conn.Close(ctx)
	return heldSession{}, fmt.Errorf("store: project %s's key was held at each of %d takes, and its holder had ended by each read of it", h.project, holderReads)
}

// dial dials a session for the hold under ctx, named for the holder (name), and records its server
// pid and backend_start in own before any take runs on it, so a check tells that session as the
// hold's own even where the answer to a take on it is lost (readSessions). A read that fails
// closes the session, and the dial fails with its error.
func (h *ProjectLock) dial(ctx context.Context) (*pgx.Conn, error) {
	config := h.config.Copy()
	config.RuntimeParams["application_name"] = h.name()
	conn, err := pgx.ConnectConfig(ctx, config)
	if err != nil {
		return nil, fmt.Errorf("store: dial a session for project %s's hold: %w", h.project, err)
	}
	own, err := ReadOnly(ctx, conn, "read the server session of project "+h.project+"'s hold", h.readSessions)
	if err != nil {
		_ = conn.Close(ctx)
		return nil, err
	}
	h.own = own
	return conn, nil
}

// readSessions reads, in tx on a session the hold has just dialled, the hold's sessions as they
// now stand: each recorded one that pg_stat_activity still shows with the same pid and
// backend_start, then tx's own session. Every other recorded session has ended, so own keeps only
// sessions still alive. A session of another role shows no backend_start, and is none of the
// hold's, whose sessions all run as the pool's role.
func (h *ProjectLock) readSessions(ctx context.Context, tx pgx.Tx) ([]sessionID, error) {
	var dialled sessionID
	if err := tx.QueryRow(ctx, `select pid, backend_start from pg_stat_activity where pid = pg_backend_pid()`).
		Scan(&dialled.pid, &dialled.start); err != nil {
		return nil, fmt.Errorf("read the server pid and backend_start of project %s's hold session: %w", h.project, err)
	}
	pids := make([]int32, len(h.own))
	for i, id := range h.own {
		pids[i] = id.pid
	}
	rows, err := tx.Query(ctx, `select pid, backend_start from pg_stat_activity
		where pid = any($1::int4[]) and backend_start is not null`, pids)
	if err != nil {
		return nil, fmt.Errorf("read which sessions of project %s's hold are still alive: %w", h.project, err)
	}
	alive, err := pgx.CollectRows(rows, func(row pgx.CollectableRow) (sessionID, error) {
		var id sessionID
		err := row.Scan(&id.pid, &id.start)
		return id, err
	})
	if err != nil {
		return nil, fmt.Errorf("read which sessions of project %s's hold are still alive: %w", h.project, err)
	}
	own := make([]sessionID, 0, len(h.own)+1)
	for _, id := range h.own {
		if slices.ContainsFunc(alive, id.is) {
			own = append(own, id)
		}
	}
	return append(own, dialled), nil
}

// takeRead is what one try of a take read: the key, whether the session took it, its backend
// pid, and the holder where another session holds the key, nil where that session had ended by
// the read.
type takeRead struct {
	key       int64
	took      bool
	serverPID int32
	holder    *ProjectHolder
}

// takeKey tries the project's key in tx. A session that takes it sets idle as its
// idle_session_timeout for the rest of the session, where idle is not empty; one that does not
// reads the key's holder.
func (h *ProjectLock) takeKey(ctx context.Context, tx pgx.Tx, idle string) (takeRead, error) {
	var read takeRead
	var observer LockObserver
	if h.pool != nil {
		observer = h.pool.lockObserver()
	}
	if err := tx.QueryRow(ctx, `select key, pg_try_advisory_lock(key), pg_backend_pid()
		from hashtextextended('legion.daemon:' || $1::text, 0) as key`, h.project).Scan(&read.key, &read.took, &read.serverPID); err != nil {
		return takeRead{}, fmt.Errorf("take project %s's key: %w", h.project, err)
	}
	if observer != nil {
		acquired := time.Now()
		observer.LockWaited("project", read.key, false, 0, read.took)
		if read.took {
			h.observer, h.acquired = observer, acquired
		}
	}
	if read.took {
		if idle != "" {
			if _, err := tx.Exec(ctx, `select set_config('idle_session_timeout', $1, false)`, idle); err != nil {
				return takeRead{}, fmt.Errorf("set the idle bound of project %s's hold: %w", h.project, err)
			}
		}
		return read, nil
	}
	holder, err := readHolder(ctx, tx, read.key)
	if err != nil {
		return takeRead{}, fmt.Errorf("read the holder of project %s's key: %w", h.project, err)
	}
	read.holder = holder
	return read, nil
}

func (h *ProjectLock) endHold() {
	if h.observer != nil {
		h.observer.LockHeld("project", time.Since(h.acquired))
		h.observer = nil
	}
}

// readHolder reads the session that holds key on this database from pg_locks and
// pg_stat_activity: its backend pid, application_name and backend_start, nil where no session
// holds it. Where its name gives a boot and the daemon_boot table exists, it reads that row's
// started_at, and no other row.
func readHolder(ctx context.Context, tx pgx.Tx, key int64) (*ProjectHolder, error) {
	var holder ProjectHolder
	var name *string
	var started *time.Time
	err := tx.QueryRow(ctx, `select a.pid, a.application_name, a.backend_start
		from pg_locks join pg_stat_activity a on a.pid = pg_locks.pid
		where `+keyFilter+` limit 1`, key).Scan(&holder.ServerPID, &name, &started)
	if errors.Is(err, pgx.ErrNoRows) {
		return nil, nil
	}
	if err != nil {
		return nil, err
	}
	if name != nil {
		holder.ApplicationName = *name
	}
	if started != nil {
		holder.ServerStarted = *started
	}
	holder.Project, holder.Boot, holder.PID, holder.Host = parseHoldName(holder.ApplicationName)
	if holder.Boot == 0 {
		return &holder, nil
	}
	var table bool
	if err := tx.QueryRow(ctx, `select to_regclass('daemon_boot') is not null`).Scan(&table); err != nil {
		return nil, fmt.Errorf("read whether daemon_boot exists: %w", err)
	}
	if !table {
		return &holder, nil
	}
	err = tx.QueryRow(ctx, `select started_at from daemon_boot where id = $1`, holder.Boot).Scan(&holder.BootStarted)
	if err != nil && !errors.Is(err, pgx.ErrNoRows) {
		return nil, fmt.Errorf("read daemon_boot row %d: %w", holder.Boot, err)
	}
	return &holder, nil
}

// parseHoldName reads the project, the boot, the pid and the host out of a hold's
// application_name (ProjectLock.name). Each is read only where the name holds the word after it,
// so a field the server's cut at 63 bytes ended inside is not read as a whole one; the host, which
// is last, may be cut. A name of another form gives none: "", 0, 0, "".
func parseHoldName(name string) (project string, boot int64, pid int, host string) {
	rest, ok := strings.CutPrefix(name, "legion ")
	if !ok {
		return "", 0, 0, ""
	}
	project, rest, ok = strings.Cut(rest, " boot ")
	if !ok || project == "" || strings.Contains(project, " ") {
		return "", 0, 0, ""
	}
	bootText, rest, ok := strings.Cut(rest, " pid ")
	if !ok {
		return project, 0, 0, ""
	}
	if bootText != "-" {
		boot, _ = strconv.ParseInt(bootText, 10, 64)
	}
	pidText, host, ok := strings.Cut(rest, " host ")
	if !ok {
		return project, boot, 0, ""
	}
	pid, _ = strconv.Atoi(pidText)
	return project, boot, pid, host
}

// serverVersionOf is the server's version as it reported it at the session's start, its
// server_version parameter, such as "18.7 (Debian 18.7-1.pgdg13+5)".
func serverVersionOf(conn *pgx.Conn) string {
	return conn.PgConn().ParameterStatus("server_version")
}

// idleBoundSupported reports whether a server of version has idle_session_timeout, which
// PostgreSQL 14 added: the version's leading major number is 14 or more. A version with no leading
// number ("devel") is one it cannot read, and has none.
func idleBoundSupported(version string) bool {
	version = strings.TrimSpace(version)
	digits := len(version) - len(strings.TrimLeft(version, "0123456789"))
	major, err := strconv.Atoi(version[:digits])
	return err == nil && major >= 14
}

// ProjectHolder is the session that holds a project's key, as pg_locks and pg_stat_activity show
// it on this database, with what its application_name gives where the name has the hold's form
// (ProjectLock.name).
type ProjectHolder struct {
	// ApplicationName is the session's application_name as the server keeps it, cut at 63 bytes.
	ApplicationName string
	// Project is the project the name gives, "" for a name of another form.
	Project string
	// Boot is the daemon_boot row the name gives, 0 where it gives none (`boot -`).
	Boot int64
	// BootStarted is that row's started_at, zero where no row was read.
	BootStarted time.Time
	// PID and Host are the holder's process id and host name as the name gives them, 0 and "" where
	// it gives none. The host may be cut short.
	PID  int
	Host string
	// ServerPID is the session's backend pid, and ServerStarted its backend_start, zero where the
	// server shows none.
	ServerPID     int32
	ServerStarted time.Time
}

// describe is the holder as a refusal names it: the boot its session's name gives and that boot's
// start, or that its session names no boot; its pid and host; its server session and that
// session's start. A session that names no boot is not a daemon that recorded none: the daemon
// names its boot on its hold after it records it (NameBoot), and a failed name leaves `boot -`.
func (h ProjectHolder) describe() string {
	boot := "a holder whose session names no boot"
	if h.Boot != 0 {
		boot = fmt.Sprintf("daemon_boot row %d", h.Boot)
		if !h.BootStarted.IsZero() {
			boot += fmt.Sprintf(" (started %s)", stamp(h.BootStarted))
		}
	}
	host := h.Host
	if host == "" {
		host = "unknown"
	}
	return fmt.Sprintf("%s, pid %s, host %s, server session %d since %s", boot, h.pidText(), host, h.ServerPID, stamp(h.ServerStarted))
}

// pidText is the holder's pid as a refusal and a loss print it, "unknown" where its name gives
// none.
func (h ProjectHolder) pidText() string {
	if h.PID == 0 {
		return "unknown"
	}
	return strconv.Itoa(h.PID)
}

// stamp is a moment as a refusal prints it, UTC to the second, or "an unknown time" for none.
func stamp(at time.Time) string {
	if at.IsZero() {
		return "an unknown time"
	}
	return at.UTC().Format(time.RFC3339)
}

// ProjectHeldError is a take of Project refused because Holder holds its key. Its text names the
// holder, and says the two projects' keys collide where the holder's name gives another project.
type ProjectHeldError struct {
	Project string
	Holder  ProjectHolder
}

func (e *ProjectHeldError) Error() string {
	if e.Holder.Project != "" && e.Holder.Project != e.Project {
		return fmt.Sprintf("the hold keys of projects %s and %s collide on this database: %s", e.Project, e.Holder.Project, e.Holder.describe())
	}
	return fmt.Sprintf("project %s is held by another live daemon on this database: %s", e.Project, e.Holder.describe())
}

// Is makes the error ErrProjectHeld to errors.Is.
func (e *ProjectHeldError) Is(target error) bool { return target == ErrProjectHeld }

// ProjectLostError is a check of Project's hold that found its key held by Holder, another
// session than the hold's own. Its text holds the holder's application_name.
type ProjectLostError struct {
	Project string
	Holder  ProjectHolder
}

func (e *ProjectLostError) Error() string {
	return fmt.Sprintf("project %s's hold was taken by another session on this database: application_name %q, pid %s, server session %d since %s",
		e.Project, e.Holder.ApplicationName, e.Holder.pidText(), e.Holder.ServerPID, stamp(e.Holder.ServerStarted))
}

// Is makes the error ErrProjectLost to errors.Is.
func (e *ProjectLostError) Is(target error) bool { return target == ErrProjectLost }
