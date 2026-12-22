package pg

import (
	"context"
	"log/slog"
	"strconv"
	"time"

	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgxpool"
)

type options struct {
	tracer       pgx.QueryTracer
	log          *slog.Logger
	gate         Gate
	lockObserver LockObserver
}

// Option configures a pool.
type Option func(*options)

// WithTracer installs tracer on connections opened by Open.
func WithTracer(tracer pgx.QueryTracer) Option {
	return func(o *options) { o.tracer = tracer }
}

// WithLog selects the pool's diagnostic logger.
func WithLog(log *slog.Logger) Option {
	return func(o *options) { o.log = log }
}

// Open builds a pool and waits for the server to answer.
func Open(ctx context.Context, dsn string, opts ...Option) (*Pool, error) {
	var o options
	for _, opt := range opts {
		opt(&o)
	}
	config, err := PoolConfig(dsn)
	if err != nil {
		return nil, err
	}
	config.ConnConfig.Tracer = o.tracer
	if _, named := config.ConnConfig.RuntimeParams[idleBoundParam]; !named {
		config.ConnConfig.RuntimeParams[idleBoundParam] = strconv.FormatInt(idleBound.Milliseconds(), 10)
	}
	raw, err := pgxpool.NewWithConfig(ctx, config)
	if err != nil {
		return nil, err
	}
	pool := wrap(raw, o)
	if err := pool.Ping(ctx); err != nil {
		pool.Close()
		return nil, err
	}
	return pool, nil
}

// The idle bound returns connections abandoned inside transactions to the pool.
// It does not limit a statement that is still running.
const (
	idleBoundParam = "idle_in_transaction_session_timeout"
	idleBound      = 30 * time.Second
)
