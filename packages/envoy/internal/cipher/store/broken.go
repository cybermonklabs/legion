package store

import (
	"context"
	"sync/atomic"
	"time"

	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgconn"
	"github.com/jackc/pgx/v5/pgconn/ctxwatch"
	"github.com/jackc/pgx/v5/pgxpool"
)

const (
	// idleCheck is the idle time after which pgxpool by itself checks a connection.
	idleCheck = time.Second
	// checkLimit is how long a check waits for its answer. pgxpool by itself sets no limit.
	checkLimit = 2 * time.Second
)

// checkAfterABreak has each pool of config, and each copy of it (besidePool), check a connection before a request gets
// it, where another one broke since its last use. What ended that one can have ended them all, and a connection shows
// its end only when it is used. pgxpool replaces one that fails its check.
func checkAfterABreak(config *pgxpool.Config) {
	var broke atomic.Pointer[time.Time]
	config.BeforeClose = func(conn *pgx.Conn) {
		// One that the pool itself closes is still open here.
		if conn.IsClosed() && conn.PgConn().CustomData()[callerEnded] != nil {
			now := time.Now()
			broke.Store(&now)
		}
	}
	config.ShouldPing = func(_ context.Context, conn pgxpool.ShouldPingParams) bool {
		last := broke.Load()
		return conn.IdleDuration > idleCheck || last != nil && conn.IdleDuration > time.Since(*last)
	}
	config.PingTimeout = checkLimit
	watch := config.ConnConfig.BuildContextWatcherHandler
	config.ConnConfig.BuildContextWatcherHandler = func(conn *pgconn.PgConn) ctxwatch.Handler {
		return callerWatch{watch(conn), conn}
	}
}

const callerEnded = "broker.caller-ended"

// callerWatch marks a connection whose caller left before the answer. pgx closes it, and that says nothing of the others.
type callerWatch struct {
	ctxwatch.Handler
	conn *pgconn.PgConn
}

func (w callerWatch) HandleCancel(ctx context.Context) {
	w.conn.CustomData()[callerEnded] = true
	w.Handler.HandleCancel(ctx)
}
