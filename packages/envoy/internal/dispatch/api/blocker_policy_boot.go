package api

import (
	"context"
	"fmt"
	"strings"
	"time"

	"github.com/jackc/pgx/v5"
	"github.com/sjawhar/envoy/internal/dispatch/store"
)

func ReconcileBlockerPolicyAtBoot(ctx context.Context, pool *store.Pool, projects []string) error {
	ctx, cancel := context.WithTimeout(ctx, 30*time.Second)
	defer cancel()

	tx, err := pool.BeginTx(ctx, pgx.TxOptions{IsoLevel: pgx.ReadCommitted})
	if err != nil {
		return err
	}
	defer tx.Rollback(ctx)
	if err := store.LockIssueDependencies(ctx, tx); err != nil {
		return err
	}

	var unknown, changed []string
	if err := tx.QueryRow(ctx, `
		with wanted as (select distinct unnest($1::text[]) as project_key)
		select array(select w.project_key from wanted w
			where not exists (select from projects p where p.key=w.project_key) order by w.project_key),
			array(select project_key from wanted w full join project_engine_delivery_admission a using (project_key)
				where w.project_key is null or a.project_key is null)
	`, projects).Scan(&unknown, &changed); err != nil {
		return fmt.Errorf("read the blocker policy: %w", err)
	}
	if len(unknown) > 0 {
		return fmt.Errorf("DISPATCH_BLOCKER_MERGE_ENDS_WAIT_PROJECTS names %s, which no project has", strings.Join(unknown, ", "))
	}
	if len(changed) == 0 {
		return nil
	}

	// Event writers can hold these cursors before their deferred eligibility writes run.
	if _, err := tx.Exec(ctx, `
		insert into project_event_seq (project,last)
		select project,0 from unnest($1::text[]) as changed(project) order by project
		on conflict (project) do update set last=project_event_seq.last
	`, changed); err != nil {
		return fmt.Errorf("lock the affected engine cursors: %w", err)
	}
	if _, err := tx.Exec(ctx, `
		with wanted as (select distinct unnest($2::text[]) as project_key), removed as (
			delete from project_engine_delivery_admission a where a.project_key=any($1)
			and not exists (select from wanted w where w.project_key=a.project_key)
		)
		insert into project_engine_delivery_admission (project_key)
		select project_key from wanted where project_key=any($1)
	`, changed, projects); err != nil {
		return fmt.Errorf("store the blocker policy: %w", err)
	}
	if _, err := tx.Exec(ctx, `
		select project_engine_eligibility(array(
			select i.key from issues i where i.project_key=any($1)
			and exists (select from issue_links l where l.issue_key=i.key and l.kind='blocked_by')
		))
	`, changed); err != nil {
		return fmt.Errorf("recompute blocker eligibility: %w", err)
	}
	return tx.Commit(ctx)
}
