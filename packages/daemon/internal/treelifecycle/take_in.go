package treelifecycle

import (
	"context"
	"errors"
	"fmt"

	"github.com/jackc/pgx/v5"
	"github.com/sjawhar/legion/daemon/internal/wait"
)

var ErrTakingIn = fmt.Errorf("%w: take-in is pending", wait.ErrWaiting)

func TakingIn(ctx context.Context, tx pgx.Tx, issues []string) (tree string, err error) {
	if len(issues) == 0 {
		return "", nil
	}
	err = tx.QueryRow(ctx, `select tree from take_ins where state = 'pending' and issues && $1::text[] limit 1`, issues).Scan(&tree)
	if errors.Is(err, pgx.ErrNoRows) {
		return "", nil
	}
	return tree, err
}

func CheckTakeIn(ctx context.Context, tx pgx.Tx, issue, claimedTree string) error {
	var state, tree string
	err := tx.QueryRow(ctx, `select t.state, t.tree from take_ins t
		where t.issues @> array[$1::text] and t.state in ('pending','taken')
		  and (t.state = 'pending' or (t.tree <> $2 and exists (
		    select 1 from issues i where i.key = $1 and i.tree = t.tree and i.generation::text = t.moved->>$1
		  )))
		order by (t.state = 'pending') desc limit 1`, issue, claimedTree).Scan(&state, &tree)
	if errors.Is(err, pgx.ErrNoRows) {
		return nil
	}
	if err != nil {
		return err
	}
	if state == "pending" {
		return fmt.Errorf("%s is joining the tree of %s: %w", issue, tree, ErrTakingIn)
	}
	return wait.Errorf("%s has joined the tree of %s; its start in %s is superseded", issue, tree, claimedTree)
}

// A promotion that never launched has no runtime resources to clean up. Confirm its lifecycle
// without running a cleanup, so a delayed close cannot reserve deletion of the child's pod.
func SupersedeUnstarted(ctx context.Context, tx pgx.Tx, project, tree string) error {
	_, err := tx.Exec(ctx, `update tree_lifecycles set cleanup_started = true, cleanup_confirmed_at = now(), updated_at = now()
		where project = $1 and tree = $2 and authority = $3 and not cleanup_started`, project, tree, AuthorityWorkflow)
	return err
}
