package delivery

import (
	"context"
	"fmt"
	"time"

	"github.com/jackc/pgx/v5"

	"github.com/sjawhar/envoy/internal/dispatch/duty"
	"github.com/sjawhar/envoy/internal/dispatch/store"
)

const recentCIPassesStatement = `
	select p.id, p.instance::text, p.started_at, p.ended_at, p.outcome,
	       coalesce(p.rest_requests, 0), coalesce(p.records, 0), coalesce(p.heads, 0), coalesce(p.heads_known, 0),
	       coalesce(s.heartbeat_at > now() - make_interval(secs => $1), false)
	from ci_reconcile_passes p
	left join server_processes s on s.instance = p.instance
	where p.started_at > now() - make_interval(secs => $2)
	order by p.started_at desc, p.id desc`

func recentCIPasses(ctx context.Context, pool *store.Pool, liveWindow time.Duration) ([]PassRecord, error) {
	held, err := duty.LeaseHeld(ctx, pool, CiReconcileLease)
	if err != nil {
		return nil, err
	}
	newest := true
	return readCIPasses(ctx, pool, func(rows pgx.Rows) (PassRecord, error) {
		pass, live, err := ScanCIPass(rows)
		pass.State = CiPassStateOf(pass, live && held && newest)
		newest = false
		return pass, err
	}, recentCIPassesStatement, liveWindow.Seconds(), CiPassWindow.Seconds())
}

const ciPassesWithinStatement = `
	select p.id, p.instance::text, p.started_at, p.ended_at, p.outcome,
	       coalesce(p.rest_requests, 0), coalesce(p.records, 0), coalesce(p.heads, 0), coalesce(p.heads_known, 0),
	       coalesce(s.heartbeat_at > now() - make_interval(secs => $1), false),
	       p.id = (select n.id from ci_reconcile_passes n order by n.started_at desc, n.id desc limit 1)
	from ci_reconcile_passes p
	left join server_processes s on s.instance = p.instance
	where p.started_at >= coalesce($2::timestamptz, now() - make_interval(secs => $4))
	  and ($3::timestamptz is null or p.started_at < $3)
	order by p.started_at desc, p.id desc`

func ciPassesWithin(ctx context.Context, pool *store.Pool, liveWindow time.Duration, from, to *time.Time) ([]PassRecord, error) {
	held, err := duty.LeaseHeld(ctx, pool, CiReconcileLease)
	if err != nil {
		return nil, err
	}
	return readCIPasses(ctx, pool, func(rows pgx.Rows) (PassRecord, error) {
		var newest bool
		pass, live, err := ScanCIPass(rows, &newest)
		pass.State = CiPassStateOf(pass, live && held && newest)
		return pass, err
	}, ciPassesWithinStatement, liveWindow.Seconds(), from, to, CiPassWindow.Seconds())
}

func readCIPasses(ctx context.Context, pool *store.Pool, scan func(pgx.Rows) (PassRecord, error), statement string, arguments ...any) ([]PassRecord, error) {
	passes := []PassRecord{}
	err := store.AsOwnerIn(ctx, pool, store.OwnerReadsCIReconcilePasses, func(q store.Queryer) error {
		rows, err := q.Query(ctx, statement, arguments...)
		if err != nil {
			return fmt.Errorf("read the CI reconcile passes: %w", err)
		}
		defer rows.Close()
		for rows.Next() {
			pass, err := scan(rows)
			if err != nil {
				return err
			}
			passes = append(passes, pass)
		}
		if err := rows.Err(); err != nil {
			return fmt.Errorf("read the CI reconcile passes: %w", err)
		}
		return nil
	})
	if err != nil {
		return nil, err
	}
	return passes, nil
}

const (
	CiPassWindow     = 24 * time.Hour
	CiReconcileLease = "ci-reconcile"
)

type ciPassState string

const (
	ciPassRunning   ciPassState = "running"
	ciPassAbandoned ciPassState = "ended_without_completing"
)

type PassRecord struct {
	ID        int64       `json:"id"`
	Instance  string      `json:"instance"`
	StartedAt time.Time   `json:"started_at"`
	EndedAt   *time.Time  `json:"ended_at"`
	State     ciPassState `json:"state"`
	Counts    *passCounts `json:"counts"`
}

type passCounts struct {
	RESTRequests int `json:"rest_requests"`
	Records      int `json:"records"`
	Heads        int `json:"heads"`
	HeadsKnown   int `json:"heads_known"`
}

func CiPassStateOf(pass PassRecord, running bool) ciPassState {
	switch {
	case pass.EndedAt != nil:
		return pass.State
	case running:
		return ciPassRunning
	default:
		return ciPassAbandoned
	}
}

func ScanCIPass(row pgx.Row, more ...any) (pass PassRecord, live bool, err error) {
	var outcome *string
	var counts passCounts
	columns := append([]any{&pass.ID, &pass.Instance, &pass.StartedAt, &pass.EndedAt, &outcome,
		&counts.RESTRequests, &counts.Records, &counts.Heads, &counts.HeadsKnown, &live}, more...)
	if err := row.Scan(columns...); err != nil {
		return PassRecord{}, false, fmt.Errorf("read the CI reconcile passes: %w", err)
	}
	if outcome != nil {
		pass.State = ciPassState(*outcome)
		pass.Counts = &counts
	}
	return pass, live, nil
}
