package delivery

import (
	"context"
	"fmt"
	"time"

	"github.com/sjawhar/envoy/internal/dispatch/api/core"
	"github.com/sjawhar/envoy/internal/dispatch/duty"
	"github.com/sjawhar/envoy/internal/dispatch/store"
)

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

func ciPassesWithin(ctx context.Context, pool *store.Pool, liveWindow time.Duration, from, to *time.Time) ([]core.PassRecord, error) {
	held, err := duty.LeaseHeld(ctx, pool, core.CiReconcileLease)
	if err != nil {
		return nil, err
	}
	passes := []core.PassRecord{}
	err = store.AsOwnerIn(ctx, pool, store.OwnerReadsCIReconcilePasses, func(q store.Queryer) error {
		rows, err := q.Query(ctx, ciPassesWithinStatement, liveWindow.Seconds(), from, to, core.CiPassWindow.Seconds())
		if err != nil {
			return fmt.Errorf("read the CI reconcile passes: %w", err)
		}
		defer rows.Close()
		for rows.Next() {
			var newest bool
			pass, live, err := core.ScanCIPass(rows, &newest)
			if err != nil {
				return err
			}
			pass.State = core.CiPassStateOf(pass, live && held && newest)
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
