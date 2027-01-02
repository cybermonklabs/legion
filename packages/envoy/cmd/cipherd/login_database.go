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

	"github.com/sjawhar/envoy/internal/cipher/config"
	"github.com/sjawhar/envoy/internal/cipher/logindb"
	"github.com/sjawhar/envoy/internal/cipher/natscallout"
	"github.com/sjawhar/envoy/internal/cipher/store"
	"github.com/sjawhar/envoy/internal/cipher/store/signin"
	"github.com/sjawhar/envoy/internal/pgmigrate"
)

const (
	loginDatabaseWait      = 5 * time.Second
	loginDatabasePause     = 2 * time.Second
	loginDatabaseDial      = 5 * time.Second
	loginDatabaseRead      = 5 * time.Second
	loginDatabaseMigration = 2 * pgmigrate.MigrationStatementTimeout
)

type loginDatabase struct {
	*logindb.Database
	metrics *natscallout.Metrics
	label   atomic.Pointer[func(kind, id string) string]
	unread  atomic.Pointer[natscallout.ReadResult]
	ready   chan struct{}
	due     sync.Once
	id      atomic.Pointer[string]
}

func openLoginDatabase(ctx context.Context, cfg config.Config, broker *store.Store, metrics *natscallout.Metrics) (*loginDatabase, error) {
	if cfg.NATS.LoginDatabaseURL == "" {
		schema, err := migratedSchema(ctx, broker)
		if err != nil {
			return nil, err
		}
		return &loginDatabase{Database: logindb.In(broker, schema), metrics: metrics, ready: make(chan struct{})}, nil
	}
	opts, err := signin.Options(ctx, cfg.NATS.LoginDatabaseIAM)
	if err != nil {
		return nil, fmt.Errorf("the NATS login's database: %w", err)
	}
	database, err := logindb.Open(ctx, config.NATSLoginDatabaseVariable, cfg.NATS.LoginDatabaseURL, loginDatabaseDial, opts...)
	if err != nil {
		return nil, fmt.Errorf("the NATS login's database: %w", err)
	}
	return &loginDatabase{Database: database, metrics: metrics, ready: make(chan struct{})}, nil
}

func (l *loginDatabase) start(ctx context.Context) error {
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

func (l *loginDatabase) keepPreparing(ctx context.Context, refused chan<- error) {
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
		case refusal:
			select {
			case refused <- err:
			default:
			}
		}
		if !failing || refusal && !refusing {
			slog.Error("the NATS login's database cannot be read: the hub admits the operator alone until it can", "error", err)
			failing, refusing = true, refusal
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
	return nil
}

func (l *loginDatabase) migrateWhereDue(ctx context.Context) error {
	checking, cancel := context.WithTimeout(ctx, loginDatabaseRead)
	due, err := l.MigrationDue(checking)
	cancel()
	if err != nil || !due {
		return err
	}
	l.due.Do(func() {
		slog.Info("the NATS login's database", "state", "migrating", "schema", l.Schema, "limit", loginDatabaseMigration.String())
	})
	migrating, cancel := context.WithTimeout(ctx, loginDatabaseMigration)
	defer cancel()
	return l.Migrate(migrating)
}

// learnID reads the database's id until it has it. Nothing waits for it, and a login is judged without it.
func (l *loginDatabase) learnID(ctx context.Context) {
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
			slog.Info("the NATS login's database", "id", id)
			return
		}
		if !failing && ctx.Err() == nil {
			slog.Warn("the id of the NATS login's database cannot be read: the login that runs outside this broker is not told it until it can", "error", err)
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

func (l *loginDatabase) readID() string {
	if id := l.id.Load(); id != nil {
		return *id
	}
	return ""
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
