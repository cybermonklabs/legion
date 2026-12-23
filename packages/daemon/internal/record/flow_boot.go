package record

import (
	"context"
	"fmt"
	"strings"
	"time"

	"github.com/jackc/pgx/v5"

	"github.com/sjawhar/legion/daemon/internal/phase"
	"github.com/sjawhar/legion/daemon/internal/treelock"
)

func (s *Postgres) InitFlowBoot(ctx context.Context, tx pgx.Tx, project string, at time.Time) error {
	if err := treelock.ProjectRead(ctx); err != nil {
		return err
	}
	if project == "" {
		return nil
	}
	tag, err := tx.Exec(ctx, `insert into flow_boots (project, first_boot_at) values ($1, $2) on conflict do nothing`, project, at)
	if err != nil {
		return fmt.Errorf("record the first flow boot of %s: %w", project, err)
	}
	if tag.RowsAffected() == 0 {
		return nil
	}
	// Boot seeds private flow metadata without changing the admission block.
	if err := s.seedFlowLegacy(ctx, tx, project); err != nil {
		return err
	}
	// A completed root can still keep its members running during linger. An ended member keeps
	// proof it ran, not an invented admission time, so the next start gets its own run identity.
	_, err = tx.Exec(ctx, `with stood as (
		select i.project, i.key, case
			when i.status = any($3::text[]) or i.phase=$4 then true
			when i.key=i.tree then false
			when root.key is null then null
			else not ((root.status <> all($3::text[]) and root.phase<>$4)
				or (root.status='done' and coalesce(root.linger_until > $2, false)))
		end as ended
		from issues i left join issues root on root.key=i.tree and root.project=i.project
		where i.project=$1
		  and (i.released_for_wait_at is not null or i.phase not in ('', $4, $5)
		    or exists (select 1 from slots where issue=i.key)
		    or exists (select 1 from run_retros where issue=i.key and generation=i.generation))
		  and not exists (select 1 from flow_runs where project=i.project and issue=i.key and ended_at is null)
	), running as (
		insert into flow_unseeded (project, issue) select project, key from stood where not ended
	)
	insert into flow_pre_record_ended (project, issue, ended_at)
	select project, key, $2 from stood where ended on conflict do nothing`,
		project, at, OutOfWorkflowStatuses, phase.Done, phase.Admitted)
	if err != nil {
		return fmt.Errorf("record the pre-record flow runs of %s: %w", project, err)
	}
	return nil
}

func (s *Postgres) seedFlowLegacy(ctx context.Context, tx pgx.Tx, project string) error {
	// A tombstone is written even when a pull request never merged.
	if _, err := tx.Exec(ctx, `insert into flow_merge_observations (project, repo, number, issue, first_recorded_at)
		select $1, lower(repo), number, issue, '-infinity' from (
			select p.repo, p.number, p.issue from pull_requests p join issues i on i.key=p.issue where i.project=$1 and p.state='merged'
			union all
			select coalesce(nullif(merge_repo,''), nullif(github_repo,''), repo), merge_number, key from issues
			where project=$1 and merge_number is not null
		) old where repo <> '' on conflict do nothing`, project); err != nil {
		return fmt.Errorf("remember the merge observations of %s before the flow record: %w", project, err)
	}
	type candidate struct {
		key, repo, snapshotRepo string
		number                  int
		missingRow              bool
	}
	rows, err := tx.Query(ctx, `select i.key, i.repo, coalesce(nullif(i.merge_repo,''), nullif(i.github_repo,''), i.repo),
		coalesce(i.merge_number, 0), i.merge_number is not null and not exists (
			select 1 from pull_requests p where p.number=i.merge_number
			and lower(p.repo)=lower(coalesce(nullif(i.merge_repo,''), nullif(i.github_repo,''), i.repo)))
		from issues i where i.project=$1 and i.repo<>'' and (i.merge_number is not null
		or exists (select 1 from pull_requests p where p.issue=i.key and p.state='merged'))`, project)
	if err != nil {
		return fmt.Errorf("find possible legacy deliveries of %s: %w", project, err)
	}
	candidates, err := pgx.CollectRows(rows, func(row pgx.CollectableRow) (candidate, error) {
		var c candidate
		err := row.Scan(&c.key, &c.repo, &c.snapshotRepo, &c.number, &c.missingRow)
		return c, err
	})
	if err != nil {
		return fmt.Errorf("read possible legacy deliveries of %s: %w", project, err)
	}
	for _, c := range candidates {
		own, err := s.MergePullRequestRow(ctx, tx, c.key)
		if err != nil {
			return err
		}
		var possible [2]flowPullKey
		keys := possible[:0]
		if IssueMerged(own) {
			keys = append(keys, flowPullKey{own.Repo, own.Number})
		}
		if c.missingRow {
			keys = append(keys, flowPullKey{c.snapshotRepo, c.number})
		} else if own == nil && c.number != 0 {
			sets, err := s.PullRequestSetsOf(ctx, tx, []string{c.key})
			if err != nil {
				return err
			}
			for _, pr := range sets[c.key] {
				if pr.Number == c.number && strings.EqualFold(pr.Repo, c.snapshotRepo) && pr.Linked && pr.Task == "" && IssueMerged(&pr) {
					keys = append(keys, flowPullKey{pr.Repo, pr.Number})
					break
				}
			}
		}
		for _, key := range keys {
			tag, err := tx.Exec(ctx, `insert into flow_legacy_repos (project, repo) select $1, $3
				where exists (select 1 from flow_merge_observations where project=$1 and repo=lower($4) and number=$5
					and first_recorded_at = '-infinity')
				and not exists (select 1 from flow_runs where project=$1 and issue=$2 and delivered_at is not null
					and lower(delivery_pr_repo)=lower($4) and delivery_pr_number=$5) on conflict do nothing`, project, c.key, c.repo, key.repo, key.number)
			if err != nil {
				return fmt.Errorf("remember the possible legacy delivery of %s: %w", c.key, err)
			}
			if tag.RowsAffected() != 0 {
				break
			}
		}
	}
	return nil
}

func (s *Postgres) forgetUnseededFlowRun(ctx context.Context, tx pgx.Tx, issue Issue, tree bool, at time.Time) error {
	query := `delete from flow_unseeded where project=$1 and issue=$2 returning project, issue`
	key := issue.Key
	if tree {
		query = `delete from flow_unseeded u using issues i where u.project=$1 and i.project=u.project and i.key=u.issue and i.tree=$2 returning u.project, u.issue`
		key = issue.Tree
	}
	tag, err := tx.Exec(ctx, `with ended as (`+query+`)
		insert into flow_pre_record_ended (project, issue, ended_at) select project, issue, $3 from ended on conflict do nothing`, issue.Project, key, at)
	if err != nil {
		return fmt.Errorf("remove unseeded flow runs on the leave of %s: %w", issue.Key, err)
	}
	if tag.RowsAffected() != 0 {
		noteRecordWrite(ctx)
	}
	return nil
}

type flowPullKey struct {
	repo   string
	number int
}
