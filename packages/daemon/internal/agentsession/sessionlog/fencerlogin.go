package sessionlog

import (
	"context"
	"encoding/hex"
	"fmt"
	"log/slog"
	"net/url"
	"time"

	"github.com/google/uuid"

	"github.com/sjawhar/legion/daemon/internal/platform/pg"
)

// TestingTB is the part of testing.TB this package's helpers need, so a production build carries
// no test framework.
type TestingTB interface {
	Helper()
	Cleanup(func())
	Fatalf(format string, args ...any)
}

// OpenFencerForTest opens a second log on a fresh login that holds agentsession_fencer and
// nothing else, so a test exercises the fence grants rather than the owner's rights.
func OpenFencerForTest(tb TestingTB, ctx context.Context, admin *PG, dsn string) *PG {
	tb.Helper()
	return OpenLoginForTest(tb, ctx, admin, dsn, "agentsession_fencer")
}

// OpenLoginForTest opens a second log on a fresh login that holds one role and nothing else, so
// a test sees the grants that role carries rather than the owner's. admin must be a log opened
// on a role that may create a login.
func OpenLoginForTest(tb TestingTB, ctx context.Context, admin *PG, dsn, role string) *PG {
	tb.Helper()
	name := "agentsession_test_" + hex.EncodeToString(uuid.New().NodeID())
	password := hex.EncodeToString(uuid.New().NodeID())
	if err := admin.pool.Write(ctx, func(ctx context.Context, tx pg.Tx) error {
		_, err := tx.Exec(ctx, pg.Write(fmt.Sprintf(
			`create role %s login password '%s' in role %s`, name, password, role)))
		return err
	}); err != nil {
		tb.Fatalf("create the %s login: %v", role, err)
	}
	tb.Cleanup(func() {
		drop, cancel := context.WithTimeout(context.Background(), 10*time.Second)
		defer cancel()
		_ = admin.pool.Write(drop, func(ctx context.Context, tx pg.Tx) error {
			_, err := tx.Exec(ctx, pg.Write("drop role "+name))
			return err
		})
	})
	u, err := url.Parse(dsn)
	if err != nil {
		tb.Fatalf("parse the database address: %v", err)
	}
	u.User = url.UserPassword(name, password)
	login, err := Open(ctx, u.String(), Config{Lease: time.Minute, Log: slog.New(slog.DiscardHandler)})
	if err != nil {
		tb.Fatalf("open the %s login: %v", role, err)
	}
	tb.Cleanup(login.Close)
	return login
}

// LaunchTicketsForTest answers each launch ticket of a call, in reservation order, as its state,
// followed by "/" and the reason for a closed one, so a test outside this package can check which
// of the call's rights stay open.
func (l *PG) LaunchTicketsForTest(tb TestingTB, ctx context.Context, sid uuid.UUID, call string) []string {
	tb.Helper()
	var tickets []string
	if err := l.pool.Read(ctx, pg.ReadCommitted, func(ctx context.Context, tx pg.Tx) error {
		tickets = nil
		rows, err := tx.Query(ctx, pg.Read(`select state || coalesce('/' || closed_reason, '')
			from public.launch_tickets where session_id = $1 and launch_kind = 'call' and call_id = $2
			order by seq, attempt_id`, sid, call))
		if err != nil {
			return err
		}
		defer rows.Close()
		for rows.Next() {
			var ticket string
			if err := rows.Scan(&ticket); err != nil {
				return err
			}
			tickets = append(tickets, ticket)
		}
		return rows.Err()
	}); err != nil {
		tb.Fatalf("read the launch tickets of call %s: %v", call, err)
	}
	return tickets
}

// LaunchTicketRow is one launch ticket of a call as a test outside this package reads it.
type LaunchTicketRow struct {
	AttemptID   uuid.UUID
	Incarnation uuid.UUID
	Generation  int64
	State       string
	Reason      string
	Detail      string
}

// LaunchTicketRowsForTest answers each launch ticket of a call, in reservation order, with the
// attempt, incarnation and generation it was taken for and how it closed, so a test outside this
// package can check which launch a close answered for.
func (l *PG) LaunchTicketRowsForTest(tb TestingTB, ctx context.Context, sid uuid.UUID, call string) []LaunchTicketRow {
	tb.Helper()
	var out []LaunchTicketRow
	if err := l.pool.Read(ctx, pg.ReadCommitted, func(ctx context.Context, tx pg.Tx) error {
		out = nil
		rows, err := tx.Query(ctx, pg.Read(`select attempt_id, incarnation, generation, state,
				coalesce(closed_reason, ''), coalesce(closed_detail, '')
			from public.launch_tickets where session_id = $1 and launch_kind = 'call' and call_id = $2
			order by seq, attempt_id`, sid, call))
		if err != nil {
			return err
		}
		defer rows.Close()
		for rows.Next() {
			var row LaunchTicketRow
			if err := rows.Scan(&row.AttemptID, &row.Incarnation, &row.Generation, &row.State, &row.Reason, &row.Detail); err != nil {
				return err
			}
			out = append(out, row)
		}
		return rows.Err()
	}); err != nil {
		tb.Fatalf("read the launch tickets of call %s: %v", call, err)
	}
	return out
}
