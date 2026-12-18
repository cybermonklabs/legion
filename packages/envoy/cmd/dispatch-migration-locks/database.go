package main

import (
	"context"
	"crypto/rand"
	"encoding/hex"
	"errors"
	"fmt"
	"net/url"
	"slices"
	"strings"
	"sync"
	"sync/atomic"
	"time"

	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgconn"

	"github.com/sjawhar/envoy/pgdsn"
)

// requiredMajor is the major version of PostgreSQL the check runs on: the major of Dispatch's
// other CI jobs and of production's Cloud SQL.
const requiredMajor = 18

// server is the PostgreSQL server a check builds its databases on, through one administrative
// connection to the database --database-url names. Every database it creates carries prefix,
// which is this invocation's own, and it drops only those.
type server struct {
	mu      sync.Mutex
	seq     atomic.Int64
	url     *url.URL
	admin   *pgx.Conn
	prefix  string
	version string
	created []string
}

// openServer connects to the server rawURL names and checks its major version. A failure never
// prints the URL, which can carry a password.
func openServer(ctx context.Context, rawURL string) (*server, error) {
	parsed, err := url.Parse(rawURL)
	if err != nil || parsed.Host == "" {
		return nil, errors.New("--database-url does not parse as a postgres:// URL of a server")
	}
	admin, err := pgx.Connect(ctx, rawURL)
	if err != nil {
		return nil, pgdsn.ConnectError("--database-url", rawURL, err)
	}
	var number int
	var version string
	if err := admin.QueryRow(ctx, "select current_setting('server_version_num')::int, current_setting('server_version')").Scan(&number, &version); err != nil {
		admin.Close(ctx)
		return nil, fmt.Errorf("read the server's version at %s: %w", parsed.Host, err)
	}
	if number/10000 != requiredMajor {
		admin.Close(ctx)
		return nil, fmt.Errorf("the server at %s runs PostgreSQL %s; the check builds the base's schema on PostgreSQL %d, the major of Dispatch's other CI jobs", parsed.Host, version, requiredMajor)
	}
	var suffix [6]byte
	if _, err := rand.Read(suffix[:]); err != nil {
		admin.Close(ctx)
		return nil, fmt.Errorf("name this invocation's databases: %w", err)
	}
	return &server{url: parsed, admin: admin, prefix: "dispatch_migration_locks_" + hex.EncodeToString(suffix[:]), version: version}, nil
}

// name is the name of one of this invocation's databases.
func (s *server) name(part string) string { return s.prefix + "_" + part }

// nextName names a database or apply child uniquely across every checker sharing this server.
func (s *server) nextName(kind string) string {
	return fmt.Sprintf("%s_%s%d", s.prefix, kind, s.seq.Add(1))
}

// databaseURL is the server's URL naming database, with each key=value of set added in place of
// any pair of its key (application_name for a child's sessions).
func (s *server) databaseURL(database string, set ...string) string {
	u := *s.url
	u.Path, u.RawPath = "/"+database, ""
	replaced := []string{"dbname", "database"}
	for _, pair := range set {
		key, _, _ := strings.Cut(pair, "=")
		replaced = append(replaced, key)
	}
	var kept []string
	for _, pair := range strings.Split(u.RawQuery, "&") {
		key, _, _ := strings.Cut(pair, "=")
		if name, err := url.QueryUnescape(key); pair == "" || err == nil && slices.Contains(replaced, name) {
			continue
		}
		kept = append(kept, pair)
	}
	for _, pair := range set {
		key, value, _ := strings.Cut(pair, "=")
		kept = append(kept, url.QueryEscape(key)+"="+url.QueryEscape(value))
	}
	u.RawQuery = strings.Join(kept, "&")
	return u.String()
}

// create makes database name of this invocation as a copy of template's files, or of template0's,
// the empty database, where template is "", and runs it without JIT, as production's database
// does (WithoutJIT). A copy of the files writes no write-ahead log for its pages
// (docs/testing.md, "A database a Go test creates").
func (s *server) create(ctx context.Context, name, template string) error {
	from := pgx.Identifier{"template0"}.Sanitize()
	if template != "" {
		from = pgx.Identifier{template}.Sanitize()
	}
	query := "create database " + pgx.Identifier{name}.Sanitize() + " template " + from + " strategy file_copy"
	var last error
	for range 20 {
		s.mu.Lock()
		_, err := s.admin.Exec(ctx, query)
		if err == nil {
			s.created = append(s.created, name)
			_, err = s.admin.Exec(ctx, WithoutJIT(name))
			s.mu.Unlock()
			if err != nil {
				return fmt.Errorf("turn JIT off in %s: %w", name, err)
			}
			return nil
		}
		s.mu.Unlock()
		var pgErr *pgconn.PgError
		if !errors.As(err, &pgErr) || pgErr.Code != "55006" {
			return fmt.Errorf("create the database %s: %w", name, err)
		}
		last = err
		select {
		case <-ctx.Done():
			return fmt.Errorf("create the database %s: %w (last refusal: %v)", name, ctx.Err(), last)
		case <-time.After(50 * time.Millisecond):
		}
	}
	return fmt.Errorf("create the database %s: template still in use after 20 attempts: %w", name, last)
}

// WithoutJIT is the statement that turns JIT off for every session of database name, as Cloud
// SQL, which does not support LLVM JIT, runs production's (testdb.WithoutJIT says why). A copy does
// not take its template's setting, so each database the check makes takes it when it is made.
func WithoutJIT(name string) string {
	return "alter database " + pgx.Identifier{name}.Sanitize() + " set jit = off"
}

// drop ends the client sessions of database name, which must be this invocation's, and drops it,
// trying again while a late session keeps it in use.
func (s *server) drop(ctx context.Context, name string) error {
	if !strings.HasPrefix(name, s.prefix+"_") {
		return fmt.Errorf("refuse to drop %s, which is not one of this invocation's databases", name)
	}
	var last error
	for range 20 {
		s.mu.Lock()
		if _, err := s.admin.Exec(ctx, "select pg_terminate_backend(pid) from pg_stat_activity where datname = $1 and backend_type = 'client backend' and pid <> pg_backend_pid()", name); err != nil {
			s.mu.Unlock()
			return fmt.Errorf("end the sessions of %s: %w", name, err)
		}
		_, err := s.admin.Exec(ctx, "drop database if exists "+pgx.Identifier{name}.Sanitize())
		if err == nil {
			s.created = slices.DeleteFunc(s.created, func(n string) bool { return n == name })
			s.mu.Unlock()
			return nil
		}
		s.mu.Unlock()
		var pgErr *pgconn.PgError
		if !errors.As(err, &pgErr) || pgErr.Code != "55006" {
			return fmt.Errorf("drop %s: %w", name, err)
		}
		last = err
		select {
		case <-ctx.Done():
			return fmt.Errorf("drop %s: %w (last refusal: %v)", name, ctx.Err(), last)
		case <-time.After(250 * time.Millisecond):
		}
	}
	return fmt.Errorf("drop %s: still in use after 20 attempts: %w", name, last)
}

// close drops every database this invocation made and still holds, then closes the connection.
// It runs on a context of its own, so a cancelled check still drops what it made.
func (s *server) close() error {
	ctx, cancel := context.WithTimeout(context.Background(), 2*time.Minute)
	defer cancel()
	var errs []error
	s.mu.Lock()
	created := slices.Clone(s.created)
	s.mu.Unlock()
	for _, name := range slices.Backward(created) {
		if err := s.drop(ctx, name); err != nil {
			errs = append(errs, err)
		}
	}
	s.mu.Lock()
	errs = append(errs, s.admin.Close(ctx))
	s.mu.Unlock()
	return errors.Join(errs...)
}

// connect opens one connection to database of this invocation.
func (s *server) connect(ctx context.Context, database string, set ...string) (*pgx.Conn, error) {
	rawURL := s.databaseURL(database, set...)
	conn, err := pgx.Connect(ctx, rawURL)
	if err != nil {
		return nil, pgdsn.ConnectError("--database-url", rawURL, err)
	}
	return conn, nil
}
