package sessionlog

import (
	"context"
	"encoding/json"
	"errors"
	"log/slog"
	"time"

	"github.com/google/uuid"
	"github.com/jackc/pgx/v5"

	"github.com/sjawhar/legion/daemon/internal/platform/pg"
)

const (
	// wakeApplication is the application_name of Wake's connection, by which an operator, or a test
	// that cuts it, finds it in pg_stat_activity.
	wakeApplication = "legion harness wake"
	// wakeBuffer is how many session ids Wake holds for a reader that is busy.
	wakeBuffer = 256
	// redialFirst and redialMax bound the wait between two dials of a connection that dropped:
	// each failed dial doubles it.
	redialFirst = 100 * time.Millisecond
	redialMax   = 5 * time.Second
	// sweepFloor is the shortest wait before a sweep, so a lease that is just about to expire does
	// not make Wake read the table in a loop.
	sweepFloor = 10 * time.Millisecond
)

// Wake dials a connection of its own that LISTENs on Channel, and returns once it listens, so no
// commit after Wake returns goes unseen. The channel closes when ctx ends.
//
// A lease that expires sends no notification, so after each dial, and again whenever the next live
// lease of a session with unfinished work runs out (at most a lease's length apart), Wake sweeps
// for every session with unfinished work and no live lease.
func (l *PG) Wake(ctx context.Context) (<-chan uuid.UUID, error) {
	config := l.pool.Config().ConnConfig.Copy()
	config.RuntimeParams["application_name"] = wakeApplication
	conn, err := listen(ctx, config)
	if err != nil {
		return nil, err
	}
	out := make(chan uuid.UUID, wakeBuffer)
	go l.wake(ctx, config, conn, out)
	return out, nil
}

func (l *PG) wake(ctx context.Context, config *pgx.ConnConfig, conn *pgx.Conn, out chan<- uuid.UUID) {
	defer close(out)
	log := l.pool.Logger()
	wait := redialFirst
	for {
		if conn == nil {
			var err error
			conn, err = listen(ctx, config)
			if err != nil {
				if ctx.Err() != nil {
					return
				}
				log.Warn("sessionlog: Wake could not dial its LISTEN connection; it dials again", "wait", wait, "error", err)
				if !sleep(ctx, wait) {
					return
				}
				wait = min(2*wait, redialMax)
				continue
			}
			wait = redialFirst
			if !send(ctx, out, uuid.Nil) {
				closeConn(conn)
				return
			}
		}
		err := l.serve(ctx, conn, out)
		closeConn(conn)
		conn = nil
		if ctx.Err() != nil {
			return
		}
		log.Warn("sessionlog: Wake's LISTEN connection dropped; it dials again", "error", err)
	}
}

// serve sweeps, then yields each notification conn receives, sweeping again whenever the wait
// for the next lease to expire ends, until conn fails or ctx ends.
func (l *PG) serve(ctx context.Context, conn *pgx.Conn, out chan<- uuid.UUID) error {
	next, err := l.sweep(ctx, out)
	if err != nil {
		return err
	}
	for {
		waiting, cancel := context.WithTimeout(ctx, next)
		n, err := conn.WaitForNotification(waiting)
		cancel()
		switch {
		case err == nil:
			var note Notification
			if err := json.Unmarshal([]byte(n.Payload), &note); err != nil {
				l.pool.Logger().Warn("sessionlog: a notification on the harness channel is not one the log sends",
					"payload", n.Payload, "error", err)
				continue
			}
			if !send(ctx, out, note.Session) {
				return ctx.Err()
			}
		case ctx.Err() != nil:
			return ctx.Err()
		case errors.Is(waiting.Err(), context.DeadlineExceeded) && !conn.IsClosed():
			if next, err = l.sweep(ctx, out); err != nil {
				return err
			}
		default:
			return err
		}
	}
}

// sweep yields every session with unfinished work and no live lease, and answers how long until
// the next live lease of a session with unfinished work runs out, by the database's clock, within
// [sweepFloor, lease].
func (l *PG) sweep(ctx context.Context, out chan<- uuid.UUID) (time.Duration, error) {
	var (
		ids  []uuid.UUID
		next *float64
	)
	err := l.pool.Read(ctx, pg.ReadCommitted, func(ctx context.Context, tx pg.Tx) error {
		ids = ids[:0]
		rows, err := tx.Query(ctx, pg.Read(`select id from sessions
			where unfinished and (lease_expires_at is null or lease_expires_at <= clock_timestamp())`))
		if err != nil {
			return err
		}
		defer rows.Close()
		for rows.Next() {
			var id uuid.UUID
			if err := rows.Scan(&id); err != nil {
				return err
			}
			ids = append(ids, id)
		}
		if err := rows.Err(); err != nil {
			return err
		}
		return tx.QueryRow(ctx, pg.Read(`select extract(epoch from min(lease_expires_at) - clock_timestamp())::float8
			from sessions where unfinished and lease_expires_at > clock_timestamp()`)).Scan(&next)
	})
	if err != nil {
		return 0, err
	}
	for _, id := range ids {
		if !send(ctx, out, id) {
			return 0, ctx.Err()
		}
	}
	wait := l.lease
	if next != nil {
		wait = min(max(time.Duration(*next*float64(time.Second)), sweepFloor), l.lease)
	}
	return wait, nil
}

// listen opens a connection and LISTENs on Channel. It is the harness's one connection outside the
// pool, because a pooled connection goes back to others between transactions and a LISTEN must
// stay on its session.
func listen(ctx context.Context, config *pgx.ConnConfig) (*pgx.Conn, error) {
	conn, err := pgx.ConnectConfig(ctx, config)
	if err != nil {
		return nil, err
	}
	if _, err := conn.Exec(ctx, "listen "+Channel); err != nil {
		closeConn(conn)
		return nil, err
	}
	return conn, nil
}

func closeConn(conn *pgx.Conn) {
	ctx, cancel := context.WithTimeout(context.Background(), time.Second)
	defer cancel()
	if err := conn.Close(ctx); err != nil {
		slog.Debug("sessionlog: close Wake's connection", "error", err)
	}
}

func send(ctx context.Context, out chan<- uuid.UUID, id uuid.UUID) bool {
	select {
	case out <- id:
		return true
	case <-ctx.Done():
		return false
	}
}

func sleep(ctx context.Context, d time.Duration) bool {
	t := time.NewTimer(d)
	defer t.Stop()
	select {
	case <-t.C:
		return true
	case <-ctx.Done():
		return false
	}
}
