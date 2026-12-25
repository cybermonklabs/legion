package main

import (
	"cmp"
	"context"
	"crypto/rand"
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
	"github.com/jackc/pgx/v5/pgxpool"

	"github.com/sjawhar/envoy/internal/testpg/testdb"
	"github.com/sjawhar/envoy/pgdsn"
)

const requiredMajor = 18

// server is the PostgreSQL server a test's databases are made on, each named under one prefix of
// this invocation's own.
type server struct {
	mu      sync.Mutex
	seq     atomic.Int64
	url     *url.URL
	admin   *pgxpool.Pool
	prefix  string
	version string
	created []string
}

func openServer(ctx context.Context, rawURL string) (*server, error) {
	parsed, err := url.Parse(rawURL)
	if err != nil || parsed.Host == "" {
		return nil, errors.New("DISPATCH_TEST_DATABASE_URL does not parse as a postgres:// URL of a server")
	}
	config, err := pgxpool.ParseConfig(rawURL)
	if err != nil {
		return nil, pgdsn.ConnectError("DISPATCH_TEST_DATABASE_URL", rawURL, err)
	}
	config.MaxConns = 4
	admin, err := pgxpool.NewWithConfig(ctx, config)
	if err != nil {
		return nil, pgdsn.ConnectError("DISPATCH_TEST_DATABASE_URL", rawURL, err)
	}
	s := &server{url: parsed, admin: admin}
	var number int
	if err := admin.QueryRow(ctx, "select current_setting('server_version_num')::int, current_setting('server_version')").Scan(&number, &s.version); err != nil {
		admin.Close()
		return nil, pgdsn.ConnectError("DISPATCH_TEST_DATABASE_URL", rawURL, err)
	}
	if number/10000 != requiredMajor {
		admin.Close()
		return nil, fmt.Errorf("the server at %s runs PostgreSQL %s, not %d, the major of Dispatch's other database tests", parsed.Host, s.version, requiredMajor)
	}
	s.prefix = "dispatch_migration_locks_" + strings.ToLower(rand.Text()[:12])
	return s, nil
}

func (s *server) nextName(kind string) string {
	return fmt.Sprintf("%s_%s%d", s.prefix, kind, s.seq.Add(1))
}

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

// create copies template, or makes an empty database where it names none, with JIT off:
// compiling a query takes time that a wait's verdict would count.
func (s *server) create(ctx context.Context, name, template string) error {
	statement := "create database " + pgx.Identifier{name}.Sanitize() + " template " +
		pgx.Identifier{cmp.Or(template, "template0")}.Sanitize() + " strategy file_copy"
	if err := s.retryInUse(ctx, statement); err != nil {
		return fmt.Errorf("create the database %s: %w", name, err)
	}
	s.mu.Lock()
	s.created = append(s.created, name)
	s.mu.Unlock()
	if _, err := s.admin.Exec(ctx, testdb.WithoutJIT(name)); err != nil {
		return fmt.Errorf("turn JIT off in %s: %w", name, err)
	}
	return nil
}

func (s *server) drop(ctx context.Context, name string) error {
	if err := s.retryInUse(ctx, "drop database if exists "+pgx.Identifier{name}.Sanitize()+" with (force)"); err != nil {
		return fmt.Errorf("drop %s: %w", name, err)
	}
	s.mu.Lock()
	s.created = slices.DeleteFunc(s.created, func(n string) bool { return n == name })
	s.mu.Unlock()
	return nil
}

// retryInUse sends statement again while PostgreSQL still sees a session on the database it names or
// copies: a session that this program closed can stay in pg_stat_activity for a moment.
func (s *server) retryInUse(ctx context.Context, statement string) error {
	for attempt := 1; ; attempt++ {
		_, err := s.admin.Exec(ctx, statement)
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

func (s *server) close() error {
	ctx, cancel := context.WithTimeout(context.Background(), 2*time.Minute)
	defer cancel()
	defer s.admin.Close()
	s.mu.Lock()
	created := slices.Clone(s.created)
	s.mu.Unlock()
	var errs []error
	for _, name := range created {
		errs = append(errs, s.drop(ctx, name))
	}
	return errors.Join(errs...)
}

func (s *server) connect(ctx context.Context, database string, set ...string) (*pgx.Conn, error) {
	rawURL := s.databaseURL(database, set...)
	conn, err := pgx.Connect(ctx, rawURL)
	if err != nil {
		return nil, pgdsn.ConnectError("DISPATCH_TEST_DATABASE_URL", rawURL, err)
	}
	return conn, nil
}
