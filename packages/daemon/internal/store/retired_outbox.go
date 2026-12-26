package store

import (
	"context"
	_ "embed"
	"fmt"

	"github.com/jackc/pgx/v5"

	"github.com/sjawhar/legion/daemon/internal/treelock"
)

//go:embed retired_parked_answers.sql
var retiredParkedAnswersSQL string

func (s *Store) RetireObsoleteWorkAtBoot(ctx context.Context, project string) error {
	if err := treelock.ProjectRead(ctx); err != nil {
		return err
	}
	err := TransactScoped(ctx, s.pool, "retire obsolete project work", treelock.Exclusive(), func(ctx context.Context, tx pgx.Tx) error {
		if _, err := tx.Exec(ctx, `with retired as (
			delete from outbox where project = $1 and (
				kind = 'merge_forward' or
				(kind = 'controller_notice' and payload->>'kind' in (
					'tick', 'triage', 'todo', 'slot-free', 'tree-stalled', 'worker-died', 'project-paused', 'project-resumed'
				))
			)
		), cleared as (
			update pull_requests as pr set merge_forward = null
			from issues as i
			where i.key = pr.issue and i.project = $1 and pr.merge_forward is not null
		)
		update outbox set payload = payload - 'mergeForward'
		where project = $1 and kind = 'phase_ended' and jsonb_typeof(payload) = 'object' and payload ? 'mergeForward'`, project); err != nil {
			return err
		}
		if _, err := tx.Exec(ctx, retiredParkedAnswersSQL); err != nil {
			return err
		}
		if _, err := tx.Exec(ctx, `select pg_temp.retire_parked_answers($1)`, project); err != nil {
			return err
		}
		_, err := tx.Exec(ctx, `drop function pg_temp.retire_parked_answers(text), pg_temp.without_parked_catch_up(jsonb), pg_temp.without_parked_answer(text)`)
		return err
	})
	if err != nil {
		return fmt.Errorf("retire %s's obsolete work at boot: %w", project, err)
	}
	return nil
}
