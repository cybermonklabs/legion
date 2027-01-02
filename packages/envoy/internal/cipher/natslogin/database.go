// Package natslogin is what a program needs at its start to decide who signs in to the NATS hub: the login's
// database, its pools and stores, and the login at the hub's servers.
package natslogin

import (
	"context"
	"errors"
	"fmt"
	"log/slog"
	"strings"
	"sync"
	"sync/atomic"
	"time"

	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgxpool"

	"github.com/sjawhar/envoy/internal/cipher/config"
	"github.com/sjawhar/envoy/internal/cipher/logindb"
	"github.com/sjawhar/envoy/internal/cipher/natscallout"
	"github.com/sjawhar/envoy/internal/cipher/store"
	"github.com/sjawhar/envoy/internal/cipher/store/signin"
	"github.com/sjawhar/envoy/internal/pgmigrate"
	"github.com/sjawhar/envoy/pgdsn"
)

const (
	loginDatabaseWait      = 5 * time.Second
	loginDatabasePause     = 2 * time.Second
	loginDatabaseDial      = 5 * time.Second
	loginDatabaseRead      = 5 * time.Second
	loginDatabaseMigration = 2 * pgmigrate.MigrationStatementTimeout
)

// Database is the login's database as a start reads it: its tables made, its statements prepared, its label's key read.
type Database struct {
	*logindb.Database
	metrics *natscallout.Metrics
	log     *slog.Logger
	waits   bool
	newer   sync.Once
	label   atomic.Pointer[func(kind, id string) string]
	unread  atomic.Pointer[natscallout.ReadResult]
	ready   chan struct{}
	due     sync.Once
	id      atomic.Pointer[string]
}

var errNoDatabase = errors.New(config.NATSLoginDatabaseVariable + " is not set, and this program has no other database for the tables of the NATS login")

// OpenDatabase opens the database that cfg names for the login's tables, or takes broker's where it names none. It asks
// the login's own database nothing yet: Start does.
func OpenDatabase(ctx context.Context, cfg config.NATSCallout, broker *store.Store, metrics *natscallout.Metrics) (*Database, error) {
	if cfg.LoginDatabaseURL == "" && broker == nil {
		return nil, errNoDatabase
	}
	return openDatabase(ctx, cfg, broker, metrics)
}

func readOnly(pool *pgxpool.Config) {
	pgdsn.SetRuntimeParam(pool.ConnConfig.RuntimeParams, "default_transaction_read_only", "on")
}

func openDatabase(ctx context.Context, cfg config.NATSCallout, broker *store.Store, metrics *natscallout.Metrics, pools ...store.Option) (*Database, error) {
	if cfg.LoginDatabaseURL == "" {
		schema, err := MigratedSchema(ctx, broker)
		if err != nil {
			return nil, err
		}
		return &Database{Database: logindb.In(broker.DB, schema), metrics: metrics, log: slog.Default(), ready: make(chan struct{})}, nil
	}
	opts, err := signin.Options(ctx, cfg.LoginDatabaseIAM)
	if err != nil {
		return nil, fmt.Errorf("the NATS login's database: %w", err)
	}
	database, err := logindb.Open(ctx, config.NATSLoginDatabaseVariable, cfg.LoginDatabaseURL, loginDatabaseDial, append(opts, pools...)...)
	if err != nil {
		return nil, fmt.Errorf("the NATS login's database: %w", err)
	}
	return &Database{Database: database, metrics: metrics, log: slog.Default(), ready: make(chan struct{})}, nil
}

// Start makes the login's tables where they are missing and reads what a sign-in needs. The broker's own database has to
// answer. A database of the login's own gets five seconds, and is then asked on until ctx ends; only its refusal is an
// error. Nothing waits for the database's id, and a login is judged without it. A program outside the broker makes no
// table: it asks on until the broker has made them, also where the database refuses this release's list.
func (l *Database) Start(ctx context.Context) error {
	go l.learnID(ctx)
	if !l.Apart() {
		return l.prepare(ctx)
	}
	refused := make(chan error, 1)
	go l.keepPreparing(ctx, refused)
	wait := time.NewTimer(loginDatabaseWait)
	defer wait.Stop()
	select {
	case err := <-refused:
		return err
	case <-l.ready:
	case <-wait.C:
	case <-ctx.Done():
	}
	return nil
}

func (l *Database) keepPreparing(ctx context.Context, refused chan<- error) {
	said, refusing := "", false
	for {
		err := l.prepare(ctx)
		refusal := pgmigrate.IsRefusal(err)
		switch {
		case ctx.Err() != nil:
			return
		case err == nil:
			l.log.Info("the NATS login's database", "state", "ready", "schema", l.Schema)
			return
		case refusal && !l.waits:
			select {
			case refused <- err:
			default:
			}
		}
		if why := l.unready(err); why != said || refusal && !refusing {
			l.log.Error(why, "error", err)
			said, refusing = why, refusal
		}
		pause := time.NewTimer(loginDatabasePause)
		select {
		case <-ctx.Done():
			pause.Stop()
			return
		case <-pause.C:
		}
	}
}

var errTablesMissing = errors.New("the login's tables are not all made")

func (l *Database) unready(err error) string {
	switch {
	case !l.waits:
		return "the NATS login's database cannot be read: the hub admits the operator alone until it can"
	case errors.Is(err, errTablesMissing):
		return "the NATS login's database lacks tables: this program decides no sign-in until the broker has made them"
	}
	return "the NATS login's database cannot be read: this program decides no sign-in until it can"
}

func (l *Database) prepare(ctx context.Context) error {
	unread := natscallout.NoAnswer
	defer func() { l.unread.Store(&unread) }()
	tables := l.migrateWhereDue
	if l.waits {
		tables = l.tablesMade
	}
	if err := tables(ctx); err != nil {
		return err
	}
	reading, cancel := context.WithTimeout(ctx, loginDatabaseRead)
	defer cancel()
	key, err := l.LabelKey(reading)
	if err != nil {
		if errors.Is(err, pgx.ErrNoRows) {
			unread = natscallout.NoRow
		}
		return err
	}
	label, err := natscallout.NewLabel(key)
	if err != nil {
		unread = natscallout.BadRow
		return err
	}
	l.PreparePools(ctx)
	l.label.Store(&label)
	l.metrics.CountRead(natscallout.ReadLabelKey, natscallout.ReadOK)
	close(l.ready)
	return nil
}

func (l *Database) migrateWhereDue(ctx context.Context) error {
	checking, cancel := context.WithTimeout(ctx, loginDatabaseRead)
	due, err := l.MigrationDue(checking)
	cancel()
	if err != nil || !due {
		return err
	}
	l.due.Do(func() {
		l.log.Info("the NATS login's database", "state", "migrating", "schema", l.Schema, "limit", loginDatabaseMigration.String())
	})
	migrating, cancel := context.WithTimeout(ctx, loginDatabaseMigration)
	defer cancel()
	return l.Migrate(migrating)
}

// tablesMade is an error while the database lacks a change of this release, or records another build's file for one. A
// change that only a later release has stops nobody, so that an older release can come back.
func (l *Database) tablesMade(ctx context.Context) error {
	checking, cancel := context.WithTimeout(ctx, loginDatabaseRead)
	defer cancel()
	check, err := l.CheckVersions(checking)
	switch {
	case err != nil:
		return err
	case len(check.Refusals) > 0:
		return errors.Join(check.Refusals...)
	case len(check.Pending)+len(check.Missing) > 0:
		lacks := check.Pending
		for _, version := range check.Missing {
			lacks = append(lacks, fmt.Sprintf("version %d", version))
		}
		return fmt.Errorf("%w: %s lacks %s", errTablesMissing, check.Table, strings.Join(lacks, ", "))
	case len(check.NoFile) > 0:
		l.newer.Do(func() {
			l.log.Warn("the NATS login's database is newer than this release, which has no file for some of its changes", "table", check.Table, "changes", check.NoFile)
		})
	}
	return nil
}

func (l *Database) learnID(ctx context.Context) {
	select {
	case <-ctx.Done():
		return
	case <-l.ready:
	}
	for failing := false; ; failing = true {
		reading, cancel := context.WithTimeout(ctx, loginDatabaseRead)
		id, err := l.ID(reading)
		cancel()
		if err == nil {
			l.id.Store(&id)
			l.log.Info("the NATS login's database", "id", id)
			return
		}
		if !failing && ctx.Err() == nil {
			unknown := "the login that runs outside this broker is not told it until it can"
			if l.waits {
				unknown = "this program does not know until then whether it has the broker's database"
			}
			l.log.Warn("the id of the NATS login's database cannot be read: "+unknown, "error", err)
		}
		pause := time.NewTimer(loginDatabasePause)
		select {
		case <-ctx.Done():
			pause.Stop()
			return
		case <-pause.C:
		}
	}
}

// KnownID is the database's id, and empty until it is read.
func (l *Database) KnownID() string {
	if id := l.id.Load(); id != nil {
		return *id
	}
	return ""
}

// Ready is closed once Start has read what a sign-in needs.
func (l *Database) Ready() <-chan struct{} { return l.ready }

// Label makes the label of a connection, or is nil with why its key could not be read.
func (l *Database) Label() (func(kind, id string) string, natscallout.ReadResult) {
	if label := l.label.Load(); label != nil {
		return *label, ""
	}
	if unread := l.unread.Load(); unread != nil {
		return nil, *unread
	}
	return nil, natscallout.NoAnswer
}

// MigratedSchema is the schema that holds the tables of the broker's own database.
func MigratedSchema(ctx context.Context, st *store.Store) (string, error) {
	var schema string
	if err := st.Pool.QueryRow(ctx, `select current_schema()`).Scan(&schema); err != nil {
		return "", fmt.Errorf("read the schema the broker's tables are in: %w", err)
	}
	if schema == "" {
		return "", fmt.Errorf("the database's search path names no schema the broker's tables are in")
	}
	return schema, nil
}
