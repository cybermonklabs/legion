package treelifecycle

import (
	"context"
	"errors"
	"fmt"
	"math"
	"time"

	"github.com/jackc/pgx/v5"

	"github.com/cybermonklabs/legion/packages/daemon/internal/treelock"
	"github.com/cybermonklabs/legion/packages/daemon/internal/wait"
)

type Authority string

const (
	AuthorityWorkflow Authority = "workflow"
	AuthorityOperator Authority = "operator"
)

type Lifecycle struct {
	Project, Tree      string
	Epoch              uint64
	Authority          Authority
	CleanupStarted     bool
	CleanupConfirmedAt time.Time
	Created            bool
}

var (
	ErrCleanupReserved = wait.New("tree cleanup is reserved")
	ErrLifecycleAbsent = errors.New("tree lifecycle is absent")
	ErrLifecycleClosed = errors.New("tree cleanup is confirmed")
	ErrEpochStale      = errors.New("tree lifecycle epoch is stale")
	ErrAuthorityHeld   = errors.New("tree lifecycle is open under another authority")
)

type staleEpochError struct {
	tree           string
	epoch, current uint64
}

func (e staleEpochError) Error() string {
	return fmt.Sprintf("check work of tree %s: bound epoch %d is stale; current is %d", e.tree, e.epoch, e.current)
}

func (staleEpochError) Unwrap() error { return ErrEpochStale }

func scan(row pgx.Row) (Lifecycle, error) {
	var lifecycle Lifecycle
	var epoch int64
	var authority string
	var confirmed *time.Time
	if err := row.Scan(&lifecycle.Project, &lifecycle.Tree, &epoch, &authority, &lifecycle.CleanupStarted, &confirmed); err != nil {
		return Lifecycle{}, err
	}
	if confirmed != nil {
		lifecycle.CleanupConfirmedAt = *confirmed
	}
	if epoch <= 0 {
		return Lifecycle{}, fmt.Errorf("tree lifecycle %s/%s has invalid epoch %d", lifecycle.Project, lifecycle.Tree, epoch)
	}
	lifecycle.Epoch, lifecycle.Authority = uint64(epoch), Authority(authority)
	return lifecycle, nil
}

func read(ctx context.Context, tx pgx.Tx, project, tree string) (Lifecycle, error) {
	return scan(tx.QueryRow(ctx, `select project, tree, epoch, authority, cleanup_started,
		cleanup_confirmed_at from tree_lifecycles where project = $1 and tree = $2 for update`, project, tree))
}

func Read(ctx context.Context, tx pgx.Tx, project, tree string) (Lifecycle, bool, error) {
	lifecycle, err := scan(tx.QueryRow(ctx, `select project, tree, epoch, authority, cleanup_started,
		cleanup_confirmed_at from tree_lifecycles where project = $1 and tree = $2`, project, tree))
	if errors.Is(err, pgx.ErrNoRows) {
		return Lifecycle{}, false, nil
	}
	if err != nil {
		return Lifecycle{}, false, fmt.Errorf("read tree lifecycle %s: %w", tree, err)
	}
	return lifecycle, true, nil
}

func ReadMany(ctx context.Context, tx pgx.Tx, project string, trees []string) (map[string]Lifecycle, error) {
	lifecycles := make(map[string]Lifecycle, len(trees))
	if len(trees) == 0 {
		return lifecycles, nil
	}
	rows, err := tx.Query(ctx, `select project, tree, epoch, authority, cleanup_started,
		cleanup_confirmed_at from tree_lifecycles where project = $1 and tree = any($2) order by tree`, project, trees)
	if err != nil {
		return nil, fmt.Errorf("read the tree lifecycles of %d trees: %w", len(trees), err)
	}
	defer rows.Close()
	for rows.Next() {
		lifecycle, err := scan(rows)
		if err != nil {
			return nil, fmt.Errorf("read the tree lifecycles of %d trees: %w", len(trees), err)
		}
		lifecycles[lifecycle.Tree] = lifecycle
	}
	if err := rows.Err(); err != nil {
		return nil, fmt.Errorf("read the tree lifecycles of %d trees: %w", len(trees), err)
	}
	return lifecycles, nil
}

func (l Lifecycle) HeldByOperator() bool {
	return l.Authority == AuthorityOperator && l.CleanupConfirmedAt.IsZero()
}

func (l Lifecycle) OpenUnderWorkflow() bool {
	return l.Authority == AuthorityWorkflow && !l.CleanupStarted
}

func Open(ctx context.Context, tx pgx.Tx, project, tree string, authority Authority) (Lifecycle, error) {
	if authority != AuthorityWorkflow && authority != AuthorityOperator {
		return Lifecycle{}, fmt.Errorf("open tree lifecycle %s: invalid authority %q", tree, authority)
	}
	if err := treelock.RequireTrees(ctx, tx, tree); err != nil {
		return Lifecycle{}, fmt.Errorf("open tree lifecycle %s: %w", tree, err)
	}
	lifecycle, err := read(ctx, tx, project, tree)
	if errors.Is(err, pgx.ErrNoRows) {
		_, err := tx.Exec(ctx, `insert into tree_lifecycles (project, tree, epoch, authority) values ($1, $2, 1, $3)`, project, tree, string(authority))
		if err != nil {
			return Lifecycle{}, fmt.Errorf("create tree lifecycle %s: %w", tree, err)
		}
		return Lifecycle{Project: project, Tree: tree, Epoch: 1, Authority: authority, Created: true}, nil
	}
	if err != nil {
		return Lifecycle{}, fmt.Errorf("read tree lifecycle %s: %w", tree, err)
	}
	if lifecycle.CleanupStarted && lifecycle.CleanupConfirmedAt.IsZero() {
		return Lifecycle{}, fmt.Errorf("open tree lifecycle %s: %w", tree, ErrCleanupReserved)
	}
	if lifecycle.CleanupStarted {
		if lifecycle.Epoch == math.MaxInt64 {
			return Lifecycle{}, fmt.Errorf("open tree lifecycle %s: epoch overflows", tree)
		}
		lifecycle.Epoch++
		lifecycle.Authority, lifecycle.CleanupStarted, lifecycle.CleanupConfirmedAt = authority, false, time.Time{}
		_, err = tx.Exec(ctx, `update tree_lifecycles set epoch = $3, authority = $4, cleanup_started = false,
			cleanup_confirmed_at = null, updated_at = now() where project = $1 and tree = $2`, project, tree, int64(lifecycle.Epoch), string(authority))
		if err != nil {
			return Lifecycle{}, fmt.Errorf("open next tree lifecycle %s: %w", tree, err)
		}
		return lifecycle, nil
	}
	if lifecycle.Authority != authority {
		return Lifecycle{}, fmt.Errorf("open tree lifecycle %s as %s: %w: current authority is %s", tree, authority, ErrAuthorityHeld, lifecycle.Authority)
	}
	return lifecycle, nil
}

func BindWork(ctx context.Context, tx pgx.Tx, project, tree string) (uint64, error) {
	if err := treelock.RequireTrees(ctx, tx, tree); err != nil {
		return 0, fmt.Errorf("bind work of tree %s: %w", tree, err)
	}
	lifecycle, err := read(ctx, tx, project, tree)
	if errors.Is(err, pgx.ErrNoRows) {
		return 0, fmt.Errorf("bind work of tree %s: %w", tree, ErrLifecycleAbsent)
	}
	if err != nil {
		return 0, fmt.Errorf("bind work of tree %s: %w", tree, err)
	}
	if lifecycle.CleanupStarted {
		if lifecycle.CleanupConfirmedAt.IsZero() {
			return 0, fmt.Errorf("bind work of tree %s: %w", tree, ErrCleanupReserved)
		}
		return 0, fmt.Errorf("bind work of tree %s: %w", tree, ErrLifecycleClosed)
	}
	return lifecycle.Epoch, nil
}

func CheckWork(ctx context.Context, tx pgx.Tx, project, tree string, epoch uint64) error {
	if epoch == 0 {
		return fmt.Errorf("check work of tree %s: unbound lifecycle epoch", tree)
	}
	bound, err := BindWork(ctx, tx, project, tree)
	if err != nil {
		return err
	}
	if bound != epoch {
		return staleEpochError{tree: tree, epoch: epoch, current: bound}
	}
	return nil
}

func ReserveCleanup(ctx context.Context, tx pgx.Tx, project, tree string, authority Authority) (Lifecycle, error) {
	if err := treelock.RequireTrees(ctx, tx, tree); err != nil {
		return Lifecycle{}, fmt.Errorf("reserve tree cleanup %s: %w", tree, err)
	}
	lifecycle, err := read(ctx, tx, project, tree)
	if errors.Is(err, pgx.ErrNoRows) {
		return Lifecycle{}, fmt.Errorf("reserve tree cleanup %s: %w", tree, ErrLifecycleAbsent)
	}
	if err != nil {
		return Lifecycle{}, fmt.Errorf("reserve tree cleanup %s: %w", tree, err)
	}
	if lifecycle.Authority != authority {
		return Lifecycle{}, fmt.Errorf("reserve tree cleanup %s as %s: current authority is %s", tree, authority, lifecycle.Authority)
	}
	if lifecycle.CleanupStarted {
		if lifecycle.CleanupConfirmedAt.IsZero() {
			return lifecycle, nil
		}
		return Lifecycle{}, fmt.Errorf("reserve tree cleanup %s: %w", tree, ErrLifecycleClosed)
	}
	_, err = tx.Exec(ctx, `update tree_lifecycles set cleanup_started = true, updated_at = now() where project = $1 and tree = $2`, project, tree)
	if err != nil {
		return Lifecycle{}, fmt.Errorf("reserve tree cleanup %s: %w", tree, err)
	}
	lifecycle.CleanupStarted = true
	return lifecycle, nil
}

func CheckReservation(ctx context.Context, tx pgx.Tx, project, tree string, epoch uint64) error {
	if epoch == 0 {
		return fmt.Errorf("check cleanup reservation of tree %s: unbound lifecycle epoch", tree)
	}
	if err := treelock.RequireTrees(ctx, tx, tree); err != nil {
		return fmt.Errorf("check cleanup reservation of tree %s: %w", tree, err)
	}
	lifecycle, err := read(ctx, tx, project, tree)
	if err != nil {
		return fmt.Errorf("check cleanup reservation of tree %s: %w", tree, err)
	}
	switch {
	case lifecycle.Epoch > epoch, lifecycle.Epoch == epoch && !lifecycle.CleanupConfirmedAt.IsZero():
		return fmt.Errorf("check cleanup reservation of tree %s at epoch %d: %w", tree, epoch, ErrLifecycleClosed)
	case lifecycle.Epoch != epoch || !lifecycle.CleanupStarted:
		return fmt.Errorf("check cleanup reservation of tree %s: reservation is not current", tree)
	}
	return nil
}

func ConfirmCleanup(ctx context.Context, tx pgx.Tx, project, tree string, epoch uint64) error {
	if err := treelock.RequireTrees(ctx, tx, tree); err != nil {
		return fmt.Errorf("confirm tree cleanup %s: %w", tree, err)
	}
	tag, err := tx.Exec(ctx, `update tree_lifecycles set cleanup_confirmed_at = now(), updated_at = now()
		where project = $1 and tree = $2 and epoch = $3 and cleanup_started = true and cleanup_confirmed_at is null`, project, tree, int64(epoch))
	if err != nil {
		return fmt.Errorf("confirm tree cleanup %s: %w", tree, err)
	}
	if tag.RowsAffected() == 0 {
		return fmt.Errorf("confirm tree cleanup %s: reservation is not current", tree)
	}
	return nil
}
