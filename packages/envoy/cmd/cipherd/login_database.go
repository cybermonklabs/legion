package main

import (
	"context"
	"errors"
	"fmt"
	"log/slog"
	"sync"
	"sync/atomic"
	"time"

	"github.com/jackc/pgx/v5"

	"github.com/sjawhar/envoy/clock"
	"github.com/sjawhar/envoy/internal/cipher/config"
	"github.com/sjawhar/envoy/internal/cipher/logindb"
	"github.com/sjawhar/envoy/internal/cipher/natscallout"
	"github.com/sjawhar/envoy/internal/cipher/store"
	"github.com/sjawhar/envoy/internal/pgmigrate"
)

const (
	loginDatabasePause = 2 * time.Second
	loginDatabaseDial  = 5 * time.Second
	loginDatabaseRead  = 5 * time.Second
)

type loginDatabase struct {
	*logindb.Database
	metrics *natscallout.Metrics
	label   atomic.Pointer[func(kind, id string) string]
	unread  atomic.Pointer[natscallout.ReadResult]
	ready   chan struct{}
	// goesOn is closed once the tables are ready, or once this copy need not let another one serve until they are.
	goesOn chan struct{}
	goOn   func()
	away   atomic.Bool
	told   sync.Once
}

func newLoginDatabase(database *logindb.Database, metrics *natscallout.Metrics) *loginDatabase {
	goesOn := make(chan struct{})
	return &loginDatabase{Database: database, metrics: metrics, ready: make(chan struct{}),
		goesOn: goesOn, goOn: sync.OnceFunc(func() { close(goesOn) })}
}

func openLoginDatabase(ctx context.Context, cfg config.Config, broker *store.Store, metrics *natscallout.Metrics) (*loginDatabase, error) {
	if cfg.NATS.LoginDatabaseURL == "" {
		schema, err := migratedSchema(ctx, broker)
		if err != nil {
			return nil, err
		}
		return newLoginDatabase(logindb.In(broker, schema), metrics), nil
	}
	opts, err := signInOptions(ctx, cfg.NATS.LoginDatabaseIAM)
	if err != nil {
		return nil, fmt.Errorf("the NATS login's database: %w", err)
	}
	database, err := logindb.Open(ctx, config.NATSLoginDatabaseVariable, cfg.NATS.LoginDatabaseURL, loginDatabaseDial, opts...)
	if err != nil {
		return nil, fmt.Errorf("the NATS login's database: %w", err)
	}
	return newLoginDatabase(database, metrics), nil
}

// start waits for the tables where they stand in the auth service's own database, without which it does nothing. Where
// they have a database of their own the start goes on beside them, and turn says whether this copy serves already.
func (l *loginDatabase) start(ctx context.Context, anotherServes func(context.Context) (bool, error)) error {
	if !l.Apart() {
		return l.prepareOverSilence(ctx)
	}
	go l.keepPreparing(ctx)
	go l.awaitTurn(ctx, anotherServes)
	return nil
}

func (l *loginDatabase) prepareOverSilence(ctx context.Context) error {
	for {
		err := l.prepare(ctx)
		if !errors.Is(err, context.DeadlineExceeded) || ctx.Err() != nil {
			return err
		}
		slog.Warn("the NATS login's database gave no answer; the start asks again over a new connection", "error", err)
	}
}

// keepPreparing ends the process where the database refuses this release, except where the copy went on because the
// database was away: by the time that it answers, such a copy has let the operator in and given out tokens for a while.
func (l *loginDatabase) keepPreparing(ctx context.Context) {
	failing, refusing := false, false
	for {
		err := l.prepare(ctx)
		refusal := pgmigrate.IsRefusal(err)
		switch {
		case ctx.Err() != nil:
			return
		case err == nil:
			slog.Info("the NATS login's database", "state", "ready", "schema", l.Schema)
			return
		case refusal && !l.away.Load():
			fatal(err)
		}
		if !failing || refusal && !refusing {
			slog.Error("the NATS login's database is not ready: until it is, this copy waits while another one serves, and else goes on: at the hub it lets the operator alone in, and its tokens name no mail path", "error", err)
			failing, refusing = true, refusal
		}
		if clock.Real().Sleep(ctx, loginDatabasePause) != nil {
			return
		}
	}
}

func (l *loginDatabase) prepare(ctx context.Context) error {
	unread := natscallout.NoAnswer
	defer func() { l.unread.Store(&unread) }()
	if err := l.migrateWhereDue(ctx); err != nil {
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
	l.goOn()
	return nil
}

func (l *loginDatabase) migrateWhereDue(ctx context.Context) error {
	checking, cancel := context.WithTimeout(ctx, loginDatabaseRead)
	due, err := l.MigrationDue(checking)
	cancel()
	if err != nil || !due {
		return err
	}
	l.told.Do(func() { slog.Info("the NATS login's database", "state", "migrating", "schema", l.Schema) })
	return l.Migrate(ctx)
}

func (l *loginDatabase) awaitTurn(ctx context.Context, anotherServes func(context.Context) (bool, error)) {
	waiting, stop := context.WithCancel(ctx)
	defer stop()
	go func() {
		defer stop()
		select {
		case <-l.goesOn:
		case <-waiting.Done():
		}
	}()
	if logindb.AwaitTurn(waiting, anotherServes) != nil {
		return
	}
	l.goOn()
	asking, cancel := context.WithTimeout(ctx, loginDatabaseRead)
	defer cancel()
	l.away.Store(l.Answers(asking) != nil)
}

var errTablesDue = errors.New("the tables of the NATS login are not yet as this release needs them, or cannot be read, and another copy may serve in the place of this one until they can")

// turn fails until this copy goes on.
func (l *loginDatabase) turn() error {
	select {
	case <-l.goesOn:
		return nil
	default:
		return errTablesDue
	}
}

func (l *loginDatabase) connectionLabel() (func(kind, id string) string, natscallout.ReadResult) {
	if label := l.label.Load(); label != nil {
		return *label, ""
	}
	if unread := l.unread.Load(); unread != nil {
		return nil, *unread
	}
	return nil, natscallout.NoAnswer
}
