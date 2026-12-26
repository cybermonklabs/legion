package main

import (
	"cmp"
	"context"
	"crypto/rand"
	"errors"
	"fmt"
	"maps"
	"net/url"
	"os"
	"slices"
	"strings"
	"sync"
	"sync/atomic"
	"time"

	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgconn"
	"github.com/jackc/pgx/v5/pgxpool"

	"github.com/sjawhar/envoy/internal/testpg/testdb"
	"github.com/sjawhar/envoy/pgdsn"
)

const (
	serverURLName      = "the checker's server URL"
	maxRunningBuilders = 8
)

var runningBuilders = make(proofSlots, maxRunningBuilders)

type server struct {
	mu      sync.Mutex
	seq     atomic.Int64
	url     *url.URL
	admin   adminLogin
	prefix  string
	version string
	created []string

	cluster *nativeCluster
	owner   *server
	runs    map[*server]bool
	shared  bool

	life    sync.RWMutex
	pool    *pgxpool.Pool
	resting *clusterSnapshot
	kept    []*clusterSnapshot
	dropped []string
}

func (p *nativePostgres) server(from *clusterSnapshot) (*server, error) {
	prefix := "dispatch_migration_locks_" + strings.ToLower(rand.Text()[:12])
	cluster, err := p.allocate(prefix)
	if err != nil {
		return nil, err
	}
	s := &server{url: cluster.adminURL(), prefix: prefix, cluster: cluster, runs: map[*server]bool{}, resting: from}
	s.admin.server = s
	return s, nil
}

func (s *server) fork(from *clusterSnapshot) (*server, error) {
	forked, err := s.cluster.postgres.server(from)
	if err != nil {
		return nil, err
	}
	forked.url = s.loginOn(forked.cluster)
	return forked, nil
}

func (s *server) newRun() (*server, error) {
	cluster, err := s.cluster.postgres.allocate(s.nextName("c"))
	if err != nil {
		return nil, err
	}
	run := &server{url: s.loginOn(cluster), prefix: s.prefix, cluster: cluster, owner: s}
	run.admin.server = run
	s.mu.Lock()
	s.runs[run] = true
	s.mu.Unlock()
	return run, nil
}

func (s *server) loginOn(cluster *nativeCluster) *url.URL {
	login := *s.url
	login.Host = cluster.address()
	return &login
}

func (s *server) hold(ctx context.Context) (release func(), err error) {
	if s.cluster == nil {
		return func() {}, nil
	}
	for {
		s.life.RLock()
		if s.pool != nil {
			return s.life.RUnlock, nil
		}
		s.life.RUnlock()
		if err := s.resume(ctx); err != nil {
			return nil, err
		}
	}
}

func (s *server) resume(ctx context.Context) error {
	s.life.Lock()
	defer s.life.Unlock()
	switch {
	case s.pool != nil:
		return nil
	case s.shared:
		return fmt.Errorf("the shared cluster %s takes no session; a checker works in a copy of its own", s.cluster.name)
	case s.resting == nil:
		return fmt.Errorf("the cluster %s is stopped and has no clean copy to start from", s.cluster.name)
	}
	if err := runningBuilders.acquire(ctx); err != nil {
		return fmt.Errorf("wait to start the cluster %s: %w", s.cluster.name, err)
	}
	err := s.cluster.fill(ctx, s.resting)
	if err == nil {
		err = s.start(ctx)
	}
	if err != nil {
		err = errors.Join(err, s.cluster.discard())
		<-runningBuilders
		return err
	}
	s.resting = nil
	for _, name := range s.dropped {
		err = errors.Join(err, s.dropNow(ctx, name))
	}
	s.dropped = nil
	return err
}

func (s *server) begin(ctx context.Context) error {
	s.life.Lock()
	defer s.life.Unlock()
	return s.start(ctx)
}

func (s *server) start(ctx context.Context) error {
	version, err := s.cluster.start(ctx)
	if err != nil {
		return err
	}
	rawURL := s.cluster.adminURL().String()
	config, err := pgxpool.ParseConfig(rawURL)
	if err != nil {
		return pgdsn.ConnectError(serverURLName, rawURL, err)
	}
	config.MaxConns = 4
	config.ConnConfig.RuntimeParams["search_path"] = "pg_catalog"
	pool, err := pgxpool.NewWithConfig(ctx, config)
	if err != nil {
		return pgdsn.ConnectError(serverURLName, rawURL, err)
	}
	s.pool, s.version = pool, version
	return nil
}

func (s *server) freeze(ctx context.Context) (*clusterSnapshot, error) {
	s.life.Lock()
	defer s.life.Unlock()
	if s.resting != nil {
		return s.resting, nil
	}
	if s.pool == nil {
		return nil, fmt.Errorf("the cluster %s is stopped and left no clean copy", s.cluster.name)
	}
	if err := ctx.Err(); err != nil {
		return nil, err
	}
	s.pool.Close()
	s.pool = nil
	snapshot, err := s.cluster.freeze()
	<-runningBuilders
	if err != nil {
		return nil, err
	}
	s.resting, s.kept = snapshot, append(s.kept, snapshot)
	return snapshot, nil
}

func (s *server) close() error {
	s.life.Lock()
	defer s.life.Unlock()
	running := s.pool != nil
	if running {
		s.pool.Close()
		s.pool = nil
	}
	errs := []error{s.cluster.close()}
	if s.owner != nil {
		s.owner.mu.Lock()
		delete(s.owner.runs, s)
		s.owner.mu.Unlock()
	} else if running {
		<-runningBuilders
	}
	for _, snapshot := range s.kept {
		errs = append(errs, os.RemoveAll(snapshot.path))
	}
	s.resting, s.kept = nil, nil
	return errors.Join(errs...)
}

type adminLogin struct {
	server *server
}

func (a adminLogin) Exec(ctx context.Context, sql string, args ...any) (pgconn.CommandTag, error) {
	release, err := a.server.hold(ctx)
	if err != nil {
		return pgconn.CommandTag{}, err
	}
	defer release()
	return a.server.pool.Exec(ctx, sql, args...)
}

func (a adminLogin) QueryRow(ctx context.Context, sql string, args ...any) pgx.Row {
	return adminRow{ctx: ctx, server: a.server, sql: sql, args: args}
}

type adminRow struct {
	ctx    context.Context
	server *server
	sql    string
	args   []any
}

func (r adminRow) Scan(dest ...any) error {
	if len(dest) == 1 && strings.HasPrefix(r.sql, "select count(*) from pg_stat_activity ") {
		if sessions, ok := dest[0].(*int); ok {
			return r.server.countSessions(r.ctx, sessions, r.sql, r.args...)
		}
	}
	release, err := r.server.hold(r.ctx)
	if err != nil {
		return err
	}
	defer release()
	return r.server.pool.QueryRow(r.ctx, r.sql, r.args...).Scan(dest...)
}

func (s *server) countSessions(ctx context.Context, sessions *int, sql string, args ...any) error {
	s.mu.Lock()
	instances := append(slices.Collect(maps.Keys(s.runs)), s)
	s.mu.Unlock()
	total := 0
	for _, instance := range instances {
		count, err := instance.sessionsIfRunning(ctx, sql, args...)
		if err != nil {
			return fmt.Errorf("count the sessions of %s: %w", instance.cluster.name, err)
		}
		total += count
	}
	*sessions = total
	return nil
}

func (s *server) sessionsIfRunning(ctx context.Context, sql string, args ...any) (count int, err error) {
	s.life.RLock()
	defer s.life.RUnlock()
	if s.pool == nil {
		return 0, nil
	}
	err = s.pool.QueryRow(ctx, sql, args...).Scan(&count)
	return count, err
}

func (s *server) nextName(kind string) string {
	if s.owner != nil {
		return s.owner.nextName(kind)
	}
	return fmt.Sprintf("%s_%s%d", s.prefix, kind, s.seq.Add(1))
}

func (s *server) databaseURL(database string, set ...string) string {
	return testdb.DatabaseURL(*s.url, database, set...)
}

func (s *server) create(ctx context.Context, name, template string) error {
	release, err := s.hold(ctx)
	if err != nil {
		return err
	}
	defer release()
	statement := "create database " + pgx.Identifier{name}.Sanitize() + " template " +
		pgx.Identifier{cmp.Or(template, "template0")}.Sanitize() + " strategy file_copy"
	if err := s.retryInUse(ctx, statement); err != nil {
		return fmt.Errorf("create the database %s: %w", name, err)
	}
	s.mu.Lock()
	s.created = append(s.created, name)
	s.mu.Unlock()
	if template != "" {
		settings, err := s.databaseSettings(ctx, template)
		if err != nil {
			return err
		}
		if err := s.applyDatabaseSettings(ctx, name, settings); err != nil {
			return err
		}
	}
	if _, err := s.pool.Exec(ctx, testdb.WithoutJIT(name)); err != nil {
		return fmt.Errorf("turn JIT off in %s: %w", name, err)
	}
	return nil
}

func (s *server) drop(ctx context.Context, name string) error {
	s.life.RLock()
	defer s.life.RUnlock()
	if s.pool != nil {
		if err := s.dropNow(ctx, name); err != nil {
			return err
		}
	}
	s.mu.Lock()
	defer s.mu.Unlock()
	if s.pool == nil {
		s.dropped = append(s.dropped, name)
	}
	s.created = slices.DeleteFunc(s.created, func(n string) bool { return n == name })
	return nil
}

func (s *server) dropNow(ctx context.Context, name string) error {
	if err := s.retryInUse(ctx, "drop database if exists "+pgx.Identifier{name}.Sanitize()+" with (force)"); err != nil {
		return fmt.Errorf("drop %s: %w", name, err)
	}
	return nil
}

func (s *server) retryInUse(ctx context.Context, statement string) error {
	for attempt := 1; ; attempt++ {
		_, err := s.pool.Exec(ctx, statement)
		var pgErr *pgconn.PgError
		if err == nil || attempt == 40 || !errors.As(err, &pgErr) || pgErr.Code != "55006" {
			return err
		}
		select {
		case <-ctx.Done():
			return err
		case <-time.After(50 * time.Millisecond):
		}
	}
}

func (s *server) connect(ctx context.Context, database string, set ...string) (*pgx.Conn, error) {
	release, err := s.hold(ctx)
	if err != nil {
		return nil, err
	}
	defer release()
	return s.dial(ctx, database, set...)
}

func (s *server) dial(ctx context.Context, database string, set ...string) (*pgx.Conn, error) {
	rawURL := s.databaseURL(database, set...)
	conn, err := pgx.Connect(ctx, rawURL)
	if err != nil {
		return nil, pgdsn.ConnectError(serverURLName, rawURL, err)
	}
	return conn, nil
}

func (s *server) trustedConnect(ctx context.Context, database string, set ...string) (*pgx.Conn, error) {
	conn, err := s.connect(ctx, database, append(set, "search_path=pg_catalog%2Cpg_temp")...)
	if err != nil {
		return nil, err
	}
	if _, err := conn.Exec(ctx, "select pg_catalog.set_config('search_path', 'pg_catalog, pg_temp', false)"); err != nil {
		conn.Close(context.WithoutCancel(ctx))
		return nil, fmt.Errorf("pin the observer's search_path: %w", err)
	}
	return conn, nil
}

type databaseSetting struct {
	role, name, value string
}

func (s *server) databaseSettings(ctx context.Context, database string) ([]databaseSetting, error) {
	rows, err := s.pool.Query(ctx, `select coalesce(r.rolname::pg_catalog.text,''), setting
		from pg_catalog.pg_db_role_setting d
		left join pg_catalog.pg_roles r on r.oid operator(pg_catalog.=) d.setrole
		cross join lateral pg_catalog.unnest(d.setconfig) setting
		where d.setdatabase operator(pg_catalog.=) (select oid from pg_catalog.pg_database where datname operator(pg_catalog.=) $1::pg_catalog.name)
		order by d.setrole, setting`, database)
	if err != nil {
		return nil, fmt.Errorf("read database defaults of %s: %w", database, err)
	}
	return pgx.CollectRows(rows, func(row pgx.CollectableRow) (databaseSetting, error) {
		var setting databaseSetting
		var config string
		if err := row.Scan(&setting.role, &config); err != nil {
			return setting, err
		}
		var ok bool
		setting.name, setting.value, ok = strings.Cut(config, "=")
		if !ok {
			return setting, fmt.Errorf("database default has no value for %s", config)
		}
		return setting, nil
	})
}

func (s *server) applyDatabaseSettings(ctx context.Context, database string, settings []databaseSetting) error {
	if len(settings) == 0 {
		return nil
	}
	var commands strings.Builder
	for _, setting := range settings {
		value, err := settingValue(setting.name, setting.value)
		if err != nil {
			return err
		}
		if setting.role == "" {
			commands.WriteString("alter database " + pgx.Identifier{database}.Sanitize())
		} else {
			commands.WriteString("alter role " + pgx.Identifier{setting.role}.Sanitize() + " in database " + pgx.Identifier{database}.Sanitize())
		}
		commands.WriteString(" set " + pgx.Identifier(strings.Split(setting.name, ".")).Sanitize() + " = " + value + ";\n")
	}
	if _, err := s.pool.Exec(ctx, commands.String()); err != nil {
		return fmt.Errorf("apply database defaults to %s: %w", database, err)
	}
	return nil
}

func settingLiteral(value string) string {
	return "E'" + strings.NewReplacer("\\", "\\\\", "'", "''").Replace(value) + "'"
}

func settingValue(name, value string) (string, error) {
	switch strings.ToLower(name) {
	case "search_path", "temp_tablespaces", "session_preload_libraries", "shared_preload_libraries", "local_preload_libraries", "oauth_validator_libraries", "output_plugin_libraries", "unix_socket_directories":
		parts, err := settingList(value)
		if err != nil {
			return "", fmt.Errorf("read the %s default: %w", name, err)
		}
		if len(parts) == 0 {
			return settingLiteral(""), nil
		}
		for i := range parts {
			parts[i] = settingLiteral(parts[i])
		}
		return strings.Join(parts, ", "), nil
	default:
		return settingLiteral(value), nil
	}
}

func settingList(value string) ([]string, error) {
	var parts []string
	remaining := strings.TrimSpace(value)
	for remaining != "" {
		var part strings.Builder
		if remaining[0] == '"' {
			remaining = remaining[1:]
			closed := false
			for len(remaining) > 0 {
				c := remaining[0]
				remaining = remaining[1:]
				if c == '"' {
					if strings.HasPrefix(remaining, "\"") {
						part.WriteByte('"')
						remaining = remaining[1:]
						continue
					}
					closed = true
					break
				}
				part.WriteByte(c)
			}
			if !closed {
				return nil, errors.New("unterminated quoted setting element")
			}
		} else {
			end := strings.IndexAny(remaining, ", \t\r\n")
			if end < 0 {
				end = len(remaining)
			}
			part.WriteString(remaining[:end])
			remaining = remaining[end:]
		}
		if part.Len() == 0 {
			return nil, errors.New("empty setting element")
		}
		parts = append(parts, part.String())
		remaining = strings.TrimSpace(remaining)
		if remaining == "" {
			break
		}
		if remaining[0] != ',' || strings.TrimSpace(remaining[1:]) == "" {
			return nil, errors.New("invalid setting list separator")
		}
		remaining = strings.TrimSpace(remaining[1:])
	}
	return parts, nil
}
