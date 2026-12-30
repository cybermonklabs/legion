package store

import (
	"context"
	"errors"
	"fmt"
	"time"

	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgxpool"
)

// EndSilentTransaction is the first statement of a transaction of several trips, before its first lock. The server
// then ends the connection, and with it the transaction's locks, once it has waited a minute for the next statement,
// or for as long as the connection's own setting says where that names a time.
const EndSilentTransaction = `select pg_catalog.set_config('idle_in_transaction_session_timeout',
	case pg_catalog.current_setting('idle_in_transaction_session_timeout') when '0' then '1min'
		else pg_catalog.current_setting('idle_in_transaction_session_timeout') end, true)`

const (
	silencePoll  = 2 * time.Second
	silenceAsk   = 5 * time.Second
	silenceLimit = 20 * time.Second
)

var errSilentConnection = errors.New("the connection went silent: the server waited for its next statement for " + silenceLimit.String())

// overOneConnection runs work on one connection of the pool, and says whether that connection was lost under it. A
// migration waits for the answer to a statement as long as the statement takes, so its own time says nothing. The
// server does: over another connection, overOneConnection asks whether it still works for this one. No runner leaves
// its connection idle for silenceLimit, since the longest pause between two tries of a lock is 10 seconds and the
// diagnosis of the lock's holder before it takes 6 at most. The question also ends the silent connection on the
// server, which would keep its locks.
func (s *Store) overOneConnection(ctx context.Context, work func(context.Context, *pgxpool.Conn) error) (lost bool, err error) {
	opening, cancel := context.WithTimeout(ctx, silenceLimit)
	defer cancel()
	conn, err := s.Pool.Acquire(opening)
	if err != nil {
		return opening.Err() != nil && ctx.Err() == nil, err
	}
	defer releaseMigrationConn(ctx, conn)
	var backend uint32
	if err := conn.QueryRow(opening, `select pg_backend_pid()`, pgx.QueryExecModeExec).Scan(&backend); err != nil {
		return ctx.Err() == nil && conn.Conn().IsClosed(), fmt.Errorf("ask for the connection's process: %w", err)
	}
	working, end := context.WithCancelCause(ctx)
	asked := make(chan struct{})
	go func() {
		defer close(asked)
		s.awaitSilence(working, backend, func() { end(errSilentConnection) })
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
	}
	return ctx.Err() == nil && conn.Conn().IsClosed(), err
}

func (s *Store) awaitSilence(ctx context.Context, backend uint32, silent func()) {
	poll := time.NewTicker(silencePoll)
	defer poll.Stop()
	for {
		select {
		case <-ctx.Done():
			return
		case <-poll.C:
		}
		asking, cancel := context.WithTimeout(ctx, silenceAsk)
		var over bool
		err := s.Pool.QueryRow(asking, `select case
				when a.pid is null then true
				when a.state like 'idle%' and a.state_change < clock_timestamp() - $2::interval then pg_terminate_backend(a.pid)
				else false end
			from (select $1::int pid) b left join pg_stat_activity a using (pid)`, int32(backend), silenceLimit).Scan(&over)
		cancel()
		if err == nil && over {
			silent()
			return
		}
	}
}
