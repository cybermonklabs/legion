package sessionlog

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"log/slog"
	"time"

	"github.com/google/uuid"
	"github.com/jackc/pgx/v5"

	"github.com/sjawhar/legion/daemon/internal/platform/pg"
)

const (
	// listenApplication begins the application_name of a Wake or Follow connection, which ends
	// with the name of the component that listens ("wake" for Wake), by which an operator, or a
	// test that cuts one component's connection, finds it in pg_stat_activity.
	listenApplication = "legion-harness listen"
	listenBuffer      = 256
	redialFirst       = 100 * time.Millisecond
	redialMax         = 5 * time.Second
	sweepFloor        = 10 * time.Millisecond
	noSweep           = time.Duration(1<<63 - 1)
	// sweepPage is how many session ids one read of a sweep takes.
	sweepPage = 512
)

// Wake dials a connection of its own that LISTENs on Channel, and returns once it listens, so no
// commit after Wake returns goes unseen. The channel closes when ctx ends.
//
// A lease that expires sends no notification, so after each dial, and again whenever the next live
// lease of a session with unfinished work runs out (at most a lease's length apart), Wake sweeps
// for every session with unfinished work and no live lease. The sweep's time is a deadline, which
// notifications in between do not move.
func (l *PG) Wake(ctx context.Context) (<-chan Notice, error) {
	out := make(chan Notice, listenBuffer)
	err := l.listenLoop(ctx, "wake", func(n Notice) bool { return n.Wait != nil || send(ctx, out, n) }, l.sweeper(ctx, out), func() { close(out) })
	if err != nil {
		return nil, err
	}
	return out, nil
}

// Follow dials a connection of its own that LISTENs on Channel and yields every commit's Notice.
func (l *PG) Follow(ctx context.Context, subscriber string) (<-chan Notice, error) {
	out := make(chan Notice, listenBuffer)
	err := l.listenLoop(ctx, subscriber, func(n Notice) bool {
		return n.Wait != nil && subscriber != "gateway" || send(ctx, out, n)
	},
		func() (time.Duration, error) { return noSweep, nil }, func() { close(out) })
	if err != nil {
		return nil, err
	}
	return out, nil
}

// listenLoop dials the first LISTEN connection, named for subscriber, then serves it on a
// goroutine until ctx ends: each notification goes to yield, sweep runs after each dial and
// whenever the wait it answered ends, and a redial yields a Notice whose Session is uuid.Nil. done
// runs when the loop ends.
func (l *PG) listenLoop(ctx context.Context, subscriber string, yield func(Notice) bool, sweep func() (time.Duration, error), done func()) error {
	config := l.pool.Config().ConnConfig.Copy()
	config.RuntimeParams["application_name"] = listenApplication + " " + subscriber
	conn, err := l.listen(ctx, config)
	if err != nil {
		return err
	}
	go func() {
		defer done()
		log := l.pool.Logger()
		wait := redialFirst
		for {
			if conn == nil {
				conn, err = l.listen(ctx, config)
				if err != nil {
					if ctx.Err() != nil {
						return
					}
					log.Warn("sessionlog: could not dial the LISTEN connection; dialling again", "wait", wait, "error", err)
					if !sleep(ctx, wait) {
						return
					}
					wait = min(2*wait, redialMax)
					continue
				}
				wait = redialFirst
				if !yield(Notice{}) {
					closeConn(conn)
					return
				}
			}
			err := l.serve(ctx, conn, yield, sweep)
			closeConn(conn)
			conn = nil
			if ctx.Err() != nil {
				return
			}
			log.Info("sessionlog: the LISTEN connection dropped; dialling again", "error", err)
		}
	}()
	return nil
}

func (l *PG) serve(ctx context.Context, conn *pg.Conn, yield func(Notice) bool, sweep func() (time.Duration, error)) error {
	next, err := sweep()
	if err != nil {
		return err
	}
	due := time.Now().Add(next)
	if next == noSweep {
		due = time.Time{}
	}
	for {
		waiting, cancel := ctx, context.CancelFunc(func() {})
		if !due.IsZero() {
			waiting, cancel = context.WithDeadline(ctx, due)
		}
		n, err := conn.WaitForNotification(waiting)
		cancel()
		switch {
		case err == nil:
			var note Notice
			if err := json.Unmarshal([]byte(n.Payload), &note); err != nil {
				l.pool.Logger().Warn("sessionlog: a notification on the harness channel is not one the log sends",
					"payload", n.Payload, "error", err)
				continue
			}
			if !yield(note) {
				return ctx.Err()
			}
		case ctx.Err() != nil:
			return ctx.Err()
		case errors.Is(waiting.Err(), context.DeadlineExceeded) && !conn.IsClosed():
			if next, err = sweep(); err != nil {
				return err
			}
			due = time.Now().Add(next)
		default:
			return err
		}
	}
}

const rewindClosePrefix = "parent-rewound:"

func RewindCloseDeliveryID(parent uuid.UUID, request int64) string {
	return fmt.Sprintf("%s%s:%d", rewindClosePrefix, parent, request)
}

// A committed rewind can leave its parent idle before it requests the children's closes.
// Keep that parent eligible for acquisition until each close is durable or the child ends.
// Keep the ordinary unfinished scan separate so it can still use its partial indexes.
func sweepEligible(prefix, revision, faults, crashes string) string {
	build := eligibleBuild(revision, faults, crashes, true)
	return `select id, lease_expires_at from sessions where unfinished and ` + build + `
	union all
	select sessions.id, sessions.lease_expires_at
	from checkpoint_index cp join sessions on sessions.id = cp.session_id
	where cp.rewind_request_seq is not null and cardinality(cp.closed_children) > 0 and not sessions.unfinished
	and ` + build + `
	and not exists (select 1 from checkpoint_index newer where newer.session_id = cp.session_id
		and newer.rewind_request_seq > cp.rewind_request_seq)
	and exists (select 1 from sessions child
		where child.id = any(cp.closed_children) and child.state <> 'ended'
		and not exists (select 1 from events e
			where e.session_id = child.id and e.kind = 'close_requested'
			and e.delivery_id = ` + prefix + `::text || sessions.id::text || ':' || cp.rewind_request_seq::text))`
}

// sweeper is Wake's sweep: it yields every session with unfinished work and no live lease, a page
// of sweepPage ids at a time, so the sweep holds one page however many sessions wait, and answers
// how long until the next live lease of a session with unfinished work runs out, by the
// database's clock, within [sweepFloor, lease].
func (l *PG) sweeper(ctx context.Context, out chan<- Notice) func() (time.Duration, error) {
	page := l.sweepPage
	if page <= 0 {
		page = sweepPage
	}
	sweepPageSQL := `select id from (` + sweepEligible("$6", "$3", "$4", "$5") + `) eligible
		where (lease_expires_at is null or lease_expires_at <= clock_timestamp()) and id > $1
		order by id limit $2`
	sweepNextSQL := `select extract(epoch from min(lease_expires_at) - clock_timestamp())::float8
		from (` + sweepEligible("$4", "$1", "$2", "$3") + `) eligible where lease_expires_at > clock_timestamp()`
	ids := make([]uuid.UUID, 0, page)
	return func() (time.Duration, error) {
		expire, cancel := context.WithTimeout(ctx, time.Second)
		reapErr := l.reapExecutors(expire)
		cancel()
		if reapErr != nil && ctx.Err() == nil {
			l.pool.Logger().Warn("sessionlog: could not remove expired executor registrations", "error", reapErr)
		}
		for after := uuid.Nil; ; {
			err := l.pool.Read(ctx, pg.ReadCommitted, func(ctx context.Context, tx pg.Tx) error {
				ids = ids[:0]
				rows, err := tx.Query(ctx, pg.Read(sweepPageSQL, after, page, l.revision, sessionFaultLimit, sessionCrashLimit, rewindClosePrefix))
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
				return rows.Err()
			})
			if err != nil {
				return 0, err
			}
			for _, id := range ids {
				if !send(ctx, out, Notice{Session: id}) {
					return 0, ctx.Err()
				}
			}
			if len(ids) < page {
				break
			}
			after = ids[len(ids)-1]
		}
		var next *float64
		err := l.pool.Read(ctx, pg.ReadCommitted, func(ctx context.Context, tx pg.Tx) error {
			return tx.QueryRow(ctx, pg.Read(sweepNextSQL, l.revision, sessionFaultLimit, sessionCrashLimit, rewindClosePrefix)).Scan(&next)
		})
		if err != nil {
			return 0, err
		}
		wait := l.lease
		if next != nil {
			wait = min(max(time.Duration(*next*float64(time.Second)), sweepFloor), l.lease)
		}
		return wait, nil
	}
}

func (l *PG) listen(ctx context.Context, config *pgx.ConnConfig) (*pg.Conn, error) {
	conn, err := pg.Dial(ctx, config, pg.ClassSessions, l.pool.Counts())
	if err != nil {
		return nil, err
	}
	if err := conn.Listen(ctx, Channel); err != nil {
		closeConn(conn)
		return nil, err
	}
	return conn, nil
}

func closeConn(conn *pg.Conn) {
	ctx, cancel := context.WithTimeout(context.Background(), time.Second)
	defer cancel()
	if err := conn.Close(ctx); err != nil {
		slog.Debug("sessionlog: close the LISTEN connection", "error", err)
	}
}

func send[T any](ctx context.Context, out chan<- T, v T) bool {
	select {
	case out <- v:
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
