package main

import (
	"context"
	"errors"
	"fmt"
	"log/slog"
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
	// loginDatabaseWait is how long a start waits for the login's own database. A pod that joins the
	// hub's queue before it has read the database refuses each login but the operator's, so with no
	// wait each rollout would refuse logins that the older pods still admit.
	loginDatabaseWait  = 5 * time.Second
	loginDatabasePause = 2 * time.Second
	// loginDatabaseDial bounds one connection, so an attempt that began while the database was away
	// does not outlast its return.
	loginDatabaseDial = 5 * time.Second
)

type loginDatabase struct {
	*store.Store
	schema  string
	own     bool
	metrics *natscallout.Metrics
	label   atomic.Pointer[func(kind, id string) string]
	unread  atomic.Pointer[natscallout.ReadResult]
	ready   chan struct{}
}

func openLoginDatabase(ctx context.Context, cfg config.Config, broker *store.Store, metrics *natscallout.Metrics) (*loginDatabase, error) {
	if cfg.NATS.LoginDatabaseURL == "" {
		schema, err := migratedSchema(ctx, broker)
		if err != nil {
			return nil, err
		}
		return &loginDatabase{Store: broker, schema: schema, metrics: metrics, ready: make(chan struct{})}, nil
	}
	opts, err := signInOptions(ctx, cfg.NATS.LoginDatabaseIAM)
	if err != nil {
		return nil, fmt.Errorf("the NATS login's database: %w", err)
	}
	st, schema, err := logindb.Open(ctx, config.NATSLoginDatabaseVariable, cfg.NATS.LoginDatabaseURL, loginDatabaseDial, opts...)
	if err != nil {
		return nil, fmt.Errorf("the NATS login's database: %w", err)
	}
	return &loginDatabase{Store: st, schema: schema, own: true, metrics: metrics, ready: make(chan struct{})}, nil
}

func (l *loginDatabase) close() {
	if l.own {
		l.Close()
	}
}

func (l *loginDatabase) start(ctx context.Context) error {
	if !l.own {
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
			slog.Info("the NATS login's database", "state", "ready", "schema", l.schema)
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
	if err := logindb.Migrate(ctx, l.Store); err != nil {
		return err
	}
	var key []byte
	if err := l.Pool.QueryRow(ctx, `select key from `+pgx.Identifier{l.schema, "connection_label_key"}.Sanitize()).Scan(&key); err != nil {
		if errors.Is(err, pgx.ErrNoRows) {
			unread = natscallout.NoRow
		}
		return fmt.Errorf("read the key of the connections' labels: %w", err)
	}
	label, err := natscallout.NewLabel(key)
	if err != nil {
		unread = natscallout.BadRow
		return err
	}
	l.label.Store(&label)
	l.metrics.CountRead(natscallout.ReadLabelKey, natscallout.ReadOK)
	close(l.ready)
	return nil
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
