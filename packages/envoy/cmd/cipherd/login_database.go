package main

import (
	"context"
	"crypto/rand"
	"errors"
	"fmt"
	"log/slog"
	"sync"
	"sync/atomic"
	"time"

	"github.com/jackc/pgx/v5"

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
	loginServeEvery    = 3 * time.Second

	// loginDatabaseAway is the unanswered questions, each on a connection of its own, after which the
	// database counts as away. A single one can be a connection that went silent.
	loginDatabaseAway = 2
)

type loginDatabase struct {
	*logindb.Database
	process string
	metrics *natscallout.Metrics
	label   atomic.Pointer[func(kind, id string) string]
	unread  atomic.Pointer[natscallout.ReadResult]
	ready   chan struct{}
	joins   chan struct{}
	join    func()
	waits   chan struct{}
	wait    func()
	due     bool
	told    sync.Once
}

func newLoginDatabase(database *logindb.Database, metrics *natscallout.Metrics) *loginDatabase {
	joins, waits := make(chan struct{}), make(chan struct{})
	return &loginDatabase{Database: database, process: rand.Text(), metrics: metrics, ready: make(chan struct{}),
		joins: joins, join: sync.OnceFunc(func() { close(joins) }), waits: waits, wait: sync.OnceFunc(func() { close(waits) })}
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

// start answers a refusal of the database. One that comes after another answer has let the start go on ends the
// process.
func (l *loginDatabase) start(ctx context.Context) error {
	if !l.Apart() {
		return l.prepareOverSilence(ctx)
	}
	refused := make(chan error, 1)
	go l.keepPreparing(ctx, refused)
	select {
	case err := <-refused:
		return err
	case <-l.joins:
	case <-l.waits:
	case <-ctx.Done():
	}
	go func() {
		select {
		case err := <-refused:
			fatal(err)
		case <-l.ready:
		case <-ctx.Done():
		}
	}()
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

// keepPreparing sends a refusal to refused, except where the copy joined the hub because the database was away: by
// the time that it answers, such a copy has let the operator in and given out tokens for a while.
func (l *loginDatabase) keepPreparing(ctx context.Context, refused chan<- error) {
	failing, refusing, away, unanswered := false, false, false, 0
	for {
		err := l.prepare(ctx)
		refusal := pgmigrate.IsRefusal(err)
		switch {
		case ctx.Err() != nil:
			return
		case err == nil:
			slog.Info("the NATS login's database", "state", "ready", "schema", l.Schema)
			return
		case refusal && !away:
			select {
			case refused <- err:
			default:
			}
		}
		if !failing || refusal && !refusing {
			slog.Error("the NATS login's database is not ready: this copy lets the operator alone in at the hub, or stays out of the hub while another copy serves, until it is", "error", err)
			failing, refusing = true, refusal
		}
		if unanswered++; unanswered >= loginDatabaseAway && !l.due {
			away = true
			l.join()
		}
		if !paused(ctx, loginDatabasePause) {
			return
		}
	}
}

func paused(ctx context.Context, pause time.Duration) bool {
	timer := time.NewTimer(pause)
	defer timer.Stop()
	select {
	case <-ctx.Done():
		return false
	case <-timer.C:
		return true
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
	l.join()
	return nil
}

func (l *loginDatabase) migrateWhereDue(ctx context.Context) error {
	checking, cancel := context.WithTimeout(ctx, loginDatabaseRead)
	due, askable, err := l.MigrationDue(checking)
	cancel()
	if err != nil {
		return err
	}
	if l.due = due; !due {
		return nil
	}
	l.told.Do(func() { slog.Info("the NATS login's database", "state", "migrating", "schema", l.Schema) })
	migrating, stop := context.WithCancel(ctx)
	defer stop()
	switch {
	case !l.Apart():
	case askable:
		go l.joinWhereNoneServes(migrating)
	default:
		l.wait()
	}
	if err := l.Migrate(migrating); err != nil {
		return err
	}
	l.due = false
	return nil
}

func (l *loginDatabase) joinWhereNoneServes(ctx context.Context) {
	for {
		asking, cancel := context.WithTimeout(ctx, loginDatabaseRead)
		serves, err := l.AnotherServes(asking, l.process)
		cancel()
		if err == nil && !serves {
			l.join()
			return
		}
		l.wait()
		if !paused(ctx, loginDatabasePause) {
			return
		}
	}
}

func (l *loginDatabase) keepServing(ctx context.Context, answers func() bool) {
	select {
	case <-ctx.Done():
		return
	case <-l.ready:
	}
	failing := false
	for {
		if answers() {
			writing, cancel := context.WithTimeout(ctx, loginServeEvery)
			err := l.Serve(writing, l.process)
			cancel()
			if err != nil && !failing && ctx.Err() == nil {
				slog.Warn("the NATS login's database: a new copy cannot see that this one serves", "error", err)
			}
			failing = err != nil
		}
		if !paused(ctx, loginServeEvery) {
			return
		}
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
