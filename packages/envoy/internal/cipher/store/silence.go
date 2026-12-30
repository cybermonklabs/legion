package store

import (
	"context"
	"errors"
	"fmt"
	"time"

	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgxpool"

	"github.com/sjawhar/envoy/clock"
	"github.com/sjawhar/envoy/internal/pgmigrate"
)

// EndSilentTransaction is the first statement of a transaction of several trips, before its first lock. The server
// then ends the connection, and with it the transaction's locks, once it has waited a minute for the next statement,
// or for as long as the connection's own setting says where that names a time.
const EndSilentTransaction = `select pg_catalog.set_config('idle_in_transaction_session_timeout',
	case pg_catalog.current_setting('idle_in_transaction_session_timeout') when '0' then '1min'
		else pg_catalog.current_setting('idle_in_transaction_session_timeout') end, true)`

const (
	silencePoll = 2 * time.Second
	silenceAsk  = 5 * time.Second
	// silenceLimit leaves a runner that is alive 4 seconds beyond its longest pause.
	silenceLimit = pgmigrate.LongestPause + 4*time.Second
)

var errSilentConnection = errors.New("the connection went silent: the server waited for its next statement for " + silenceLimit.String())

// session is a connection as the server knows it. After a failover its process number can belong to another one.
type session struct {
	process int32
	began   time.Time
}

// overOneConnection runs work on one connection of the pool, and says whether that connection was lost under it. A
// migration waits for the answer to a statement as long as the statement takes, so its own time says nothing. The
// server does: over a connection of its own, overOneConnection asks whether it still works for this one. That one is
// not of the pool, where a place whose connection went silent while it opened is lost for minutes. The question also
// ends the silent connection on the server, which would keep its locks.
//
// Where work gave the connection up by itself, the server can still hold its session, with its locks. overOneConnection
// then goes on asking the server to end that session until it is gone or ctx ends.
func (s *Store) overOneConnection(ctx context.Context, work func(context.Context, *pgxpool.Conn) error) (lost bool, err error) {
	opening, cancel := context.WithTimeout(ctx, silenceLimit)
	defer cancel()
	conn, err := s.Pool.Acquire(opening)
	if err != nil {
		return opening.Err() != nil && ctx.Err() == nil, err
	}
	defer releaseMigrationConn(ctx, conn)
	greeting, cancelGreeting := context.WithTimeout(ctx, silenceAsk)
	defer cancelGreeting()
	var own session
	if err := conn.QueryRow(greeting, `select pid, backend_start from pg_stat_activity where pid = pg_backend_pid()`, pgx.QueryExecModeExec).Scan(&own.process, &own.began); err != nil {
		return ctx.Err() == nil && conn.Conn().IsClosed(), fmt.Errorf("ask for the connection's process: %w", err)
	}
	working, end := context.WithCancelCause(ctx)
	asked := make(chan struct{})
	go func() {
		defer close(asked)
		if clock.Real().Sleep(working, silencePoll) == nil && s.endIdle(working, own, silenceLimit) {
			end(errSilentConnection)
		}
	}()
	err = work(working, conn)
	silent := context.Cause(working) == errSilentConnection
	end(nil)
	<-asked
	switch {
	case err == nil:
		return false, nil
	case silent:
		return true, errSilentConnection
	case ctx.Err() == nil && conn.Conn().IsClosed():
		go s.endIdle(ctx, own, 0)
		return true, err
	}
	return false, err
}

// endIdle ends session on the server once it has been idle for longer than limit, and answers true once it is gone, or
// false where ctx ends first. A session of which the server has a part of a statement and waits for the rest counts as
// idle too, although PostgreSQL shows it as active and no setting of its own ends it.
func (s *Store) endIdle(ctx context.Context, idle session, limit time.Duration) bool {
	var apart *pgx.Conn
	defer func() { closeApart(ctx, apart) }()
	for {
		asking, cancel := context.WithTimeout(ctx, silenceAsk)
		var gone bool
		var err error
		if apart == nil {
			apart, err = s.ConnectApart(asking)
		}
		if err == nil {
			err = apart.QueryRow(asking, `select case
				when a.pid is null then true
				when (a.state like 'idle%' or a.wait_event = 'ClientRead') and a.state_change < clock_timestamp() - $3::interval then pg_terminate_backend(a.pid)
				else false end
			from (select $1::int pid, $2::timestamptz backend_start) b left join pg_stat_activity a using (pid, backend_start)`, idle.process, idle.began, limit).Scan(&gone)
		}
		cancel()
		if err == nil && gone {
			return true
		}
		if err != nil {
			closeApart(ctx, apart)
			apart = nil
		}
		if clock.Real().Sleep(ctx, silencePoll) != nil {
			return false
		}
	}
}

// ConnectApart opens a connection to the database of s that is not of its pool.
func (s *Store) ConnectApart(ctx context.Context) (*pgx.Conn, error) {
	config := s.Pool.Config()
	if config.BeforeConnect != nil {
		if err := config.BeforeConnect(ctx, config.ConnConfig); err != nil {
			return nil, err
		}
	}
	return pgx.ConnectConfig(ctx, config.ConnConfig)
}

func closeApart(ctx context.Context, conn *pgx.Conn) {
	if conn != nil {
		closing, cancel := context.WithTimeout(context.WithoutCancel(ctx), time.Second)
		defer cancel()
		_ = conn.Close(closing)
	}
}

// CloseUnanswered closes the socket of a connection that pgx has given up, after a read without an
// answer. Without it pgx waits 15 seconds for the server's end of that connection, and the pool opens no
// other in its place until then. pgx still asks the server to cancel the statement, on a connection of
// its own, and the pool waits for that. The cost: a server that was only slow logs a reset connection.
func CloseUnanswered(conn *pgx.Conn) {
	if conn.IsClosed() {
		_ = conn.PgConn().Conn().Close()
	}
}
