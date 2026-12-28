package main

import (
	"context"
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

// loginDatabase is the database of internal/cipher/logindb as this process uses it: the one that
// BROKER_NATS_LOGIN_DATABASE_URL names, or else the broker's own.
type loginDatabase struct {
	*store.Store
	schema string
	own    bool
	label  atomic.Pointer[func(kind, id string) string]
	ready  chan struct{}
}

func openLoginDatabase(ctx context.Context, cfg config.Config, broker *store.Store) (*loginDatabase, error) {
	if cfg.NATS.LoginDatabaseURL == "" {
		schema, err := migratedSchema(ctx, broker)
		if err != nil {
			return nil, err
		}
		return &loginDatabase{Store: broker, schema: schema, ready: make(chan struct{})}, nil
	}
	opts, err := signInOptions(ctx, cfg.NATS.LoginDatabaseIAM)
	if err != nil {
		return nil, fmt.Errorf("the NATS login's database: %w", err)
	}
	st, schema, err := logindb.Open(ctx, config.NATSLoginDatabaseVariable, cfg.NATS.LoginDatabaseURL, loginDatabaseDial, opts...)
	if err != nil {
		return nil, fmt.Errorf("the NATS login's database: %w", err)
	}
	return &loginDatabase{Store: st, schema: schema, own: true, ready: make(chan struct{})}, nil
}

func (l *loginDatabase) close() {
	if l.own {
		l.Close()
	}
}

// start makes the login's tables and reads the key of the labels. In the broker's own database a
// failure ends the start, as the broker's own migrations do. A database of the login's own may be
// away: then start answers after loginDatabaseWait, and the attempts go on. Only one that records
// other migrations than this release has ends the start, since no wait mends that and the pods of
// the older release go on.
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
	if err := logindb.Migrate(ctx, l.Store); err != nil {
		return err
	}
	var key []byte
	if err := l.Pool.QueryRow(ctx, `select key from `+pgx.Identifier{l.schema, "connection_label_key"}.Sanitize()).Scan(&key); err != nil {
		return fmt.Errorf("read the key of the connections' labels: %w", err)
	}
	label, err := natscallout.NewLabel(key)
	if err != nil {
		return err
	}
	l.label.Store(&label)
	close(l.ready)
	return nil
}

// connectionLabel is natscallout.Deps.Label.
func (l *loginDatabase) connectionLabel() (func(kind, id string) string, bool) {
	label := l.label.Load()
	if label == nil {
		return nil, false
	}
	return *label, true
}
