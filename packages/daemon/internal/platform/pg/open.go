package pg

import (
	"context"
	"log/slog"
	"strconv"
	"time"

	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgconn"
	"github.com/jackc/pgx/v5/pgxpool"
)

type options struct {
	tracer  pgx.QueryTracer
	log     *slog.Logger
	gate    Gate
	notices func(*pgconn.Notice)
}

type Option func(*options)

func WithTracer(tracer pgx.QueryTracer) Option {
	return func(o *options) { o.tracer = tracer }
}

func WithLog(log *slog.Logger) Option {
	return func(o *options) { o.log = log }
}

// WithNotices hands each notice the server sends on a connection of the pool to fn, which may run
// on the goroutine of any connection.
func WithNotices(fn func(*pgconn.Notice)) Option {
	return func(o *options) { o.notices = fn }
}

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
	if o.notices != nil {
		notices := o.notices
		config.ConnConfig.OnNotice = func(_ *pgconn.PgConn, notice *pgconn.Notice) { notices(notice) }
	}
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

const (
	idleBoundParam = "idle_in_transaction_session_timeout"
	idleBound      = 30 * time.Second
)
