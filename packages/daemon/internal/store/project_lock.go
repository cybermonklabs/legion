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

	"github.com/cybermonklabs/legion/packages/daemon/internal/platform/pg"
	"github.com/jackc/pgx/v5"
)

var ErrProjectHeld = errors.New("the project is held by another live daemon on this database")

var ErrProjectLost = errors.New("the project's hold was taken by another session on this database")

const holderReads = 3

const keyFilter = `locktype = 'advisory' and granted and objsubid = 1
	and database = (select oid from pg_database where datname = current_database())
	and classid::bigint = ($1::bigint >> 32) & 4294967295
	and objid::bigint = $1::bigint & 4294967295`

type ProjectLockOptions struct {
	IdleBound     time.Duration
	Log           *slog.Logger
	pid           int
	host          string
	serverVersion func(*pg.Conn) string
}

type ProjectLock struct {
	project       string
	pid           int
	host          string
	idleBound     time.Duration
	serverVersion func(*pg.Conn) string

	mu        sync.Mutex
	config    *pgx.ConnConfig
	counts    *pg.Counts
	conn      *pg.Conn
	key       int64
	serverPID int32
	own       []sessionID
	boot      int64
	released  bool
}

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
		counts:        s.pool.pg.Counts(),
	}
	if hold.host == "" {
		host, err := os.Hostname()
		if err != nil {
			return nil, fmt.Errorf("store: read the host name project %s's hold names: %w", project, err)
		}
		hold.host = host
	}
	if hold.serverVersion == nil {
		hold.serverVersion = (*pg.Conn).ServerVersion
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

func (h *ProjectLock) ServerPID() int32 {
	h.mu.Lock()
	defer h.mu.Unlock()
	return h.serverPID
}

func (h *ProjectLock) PID() int { return h.pid }

func (h *ProjectLock) Host() string { return h.host }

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

type ProjectCheckState int

const (
	ProjectCheckHeld ProjectCheckState = iota + 1
	ProjectCheckTakenAgain
	ProjectCheckOwnEarlierSession
	ProjectCheckNotTaken
)

type ProjectCheckOutcome struct {
	State     ProjectCheckState
	ServerPID int32
	Loss      error
	NotTaken  error
}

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

func (h *ProjectLock) holdsKey(ctx context.Context, tx pgx.Tx) (bool, error) {
	var held bool
	if err := tx.QueryRow(ctx, `select exists (select 1 from pg_locks where pid = pg_backend_pid() and `+keyFilter+`)`,
		h.key).Scan(&held); err != nil {
		return false, fmt.Errorf("read whether the session holds project %s's key: %w", h.project, err)
	}
	return held, nil
}

func (h *ProjectLock) owns(session sessionID) bool {
	return slices.ContainsFunc(h.own, session.is)
}

func (h *ProjectLock) Release(ctx context.Context) error {
	h.mu.Lock()
	defer h.mu.Unlock()
	if h.released {
		return nil
	}
	h.released = true
	conn := h.conn
	h.conn = nil
	if conn == nil || conn.IsClosed() {
		return nil
	}
	unlocked, err := ReadOnly(ctx, conn, "release project "+h.project+"'s hold", func(ctx context.Context, tx pgx.Tx) (bool, error) {
		unlocked, err := pg.Unlock(ctx, tx, pg.KeyDaemon, h.project)
		if err != nil {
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

func (h *ProjectLock) name() string {
	boot := "-"
	if h.boot != 0 {
		boot = strconv.FormatInt(h.boot, 10)
	}
	return fmt.Sprintf("legion %s boot %s pid %d host %s", h.project, boot, h.pid, h.host)
}

type heldSession struct {
	conn      *pg.Conn
	key       int64
	serverPID int32
	version   string
	idleBound bool
}

type sessionID struct {
	pid   int32
	start time.Time
}

func (id sessionID) is(other sessionID) bool {
	return id.pid == other.pid && id.start.Equal(other.start)
}

func (h *ProjectLock) take(ctx context.Context) (heldSession, error) {
	conn, err := h.dial(ctx)
	if err != nil {
		return heldSession{}, err
	}
	taken := heldSession{conn: conn, version: h.serverVersion(conn)}
	idle := ""
	if idleBoundSupported(taken.version) {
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

func (h *ProjectLock) dial(ctx context.Context) (*pg.Conn, error) {
	config := h.config.Copy()
	config.RuntimeParams["application_name"] = h.name()
	conn, err := pg.Dial(ctx, config, pg.ClassHold, h.counts)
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

type takeRead struct {
	key       int64
	took      bool
	serverPID int32
	holder    *ProjectHolder
}

func (h *ProjectLock) takeKey(ctx context.Context, tx pgx.Tx, idle string) (takeRead, error) {
	key, took, serverPID, err := pg.TryLockDaemon(ctx, tx, h.project)
	if err != nil {
		return takeRead{}, fmt.Errorf("take project %s's key: %w", h.project, err)
	}
	read := takeRead{key: key, took: took, serverPID: serverPID}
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

func idleBoundSupported(version string) bool {
	version = strings.TrimSpace(version)
	digits := len(version) - len(strings.TrimLeft(version, "0123456789"))
	major, err := strconv.Atoi(version[:digits])
	return err == nil && major >= 14
}

type ProjectHolder struct {
	ApplicationName string
	Project         string
	Boot            int64
	BootStarted     time.Time
	PID             int
	Host            string
	ServerPID       int32
	ServerStarted   time.Time
}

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

func (h ProjectHolder) pidText() string {
	if h.PID == 0 {
		return "unknown"
	}
	return strconv.Itoa(h.PID)
}

func stamp(at time.Time) string {
	if at.IsZero() {
		return "an unknown time"
	}
	return at.UTC().Format(time.RFC3339)
}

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

func (e *ProjectHeldError) Is(target error) bool { return target == ErrProjectHeld }

type ProjectLostError struct {
	Project string
	Holder  ProjectHolder
}

func (e *ProjectLostError) Error() string {
	return fmt.Sprintf("project %s's hold was taken by another session on this database: application_name %q, pid %s, server session %d since %s",
		e.Project, e.Holder.ApplicationName, e.Holder.pidText(), e.Holder.ServerPID, stamp(e.Holder.ServerStarted))
}

func (e *ProjectLostError) Is(target error) bool { return target == ErrProjectLost }
