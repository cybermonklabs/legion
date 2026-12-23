package record

import (
	"context"
	"errors"
	"fmt"
	"strings"
	"time"

	"github.com/jackc/pgx/v5"
	"github.com/sjawhar/legion/daemon/internal/treelock"
)

type BranchRefusal struct {
	Issue      string
	Generation uint64
	Row        int64
	Write      BranchWrite
	Kind       string
	Reason     string
	RefusedAt  time.Time
}

type BranchWrite string

const (
	BranchWriteCreate BranchWrite = "create"
	BranchWriteMove   BranchWrite = "move"
)

const branchRefusalColumns = `branch_refusals.issue, branch_refusals.generation, branch_refusals.row_id, branch_refusals.branch_write,
	branch_refusals.kind, branch_refusals.reason, branch_refusals.refused_at`

func (s *Postgres) RefuseBranch(ctx context.Context, tx pgx.Tx, refusal BranchRefusal) (bool, error) {
	switch {
	case refusal.Issue == "":
		return false, errors.New("record a refused branch: it names the issue whose branch it is")
	case refusal.Generation == 0 || refusal.Generation > maxInt64:
		return false, fmt.Errorf("record a refused branch of %s: generation %d is no generation a row serves", refusal.Issue, refusal.Generation)
	case refusal.Write != BranchWriteCreate && refusal.Write != BranchWriteMove:
		return false, fmt.Errorf("record a refused branch of %s: write %q is neither %s nor %s", refusal.Issue, refusal.Write, BranchWriteCreate, BranchWriteMove)
	case strings.TrimSpace(refusal.Kind) == "" || refusal.RefusedAt.IsZero():
		return false, fmt.Errorf("record a refused branch of %s: it names the refusal's kind and when it came", refusal.Issue)
	}
	tag, err := tx.Exec(ctx, `insert into branch_refusals (issue, generation, row_id, branch_write, kind, reason, refused_at)
		values ($1, $2, $3, $4, $5, $6, $7)
		on conflict (issue, generation) do nothing`,
		refusal.Issue, int64(refusal.Generation), refusal.Row, refusal.Write, refusal.Kind, refusal.Reason, refusal.RefusedAt.UTC())
	if err != nil {
		return false, fmt.Errorf("record a refused branch of %s: %w", refusal.Issue, err)
	}
	return tag.RowsAffected() == 1, nil
}

func (s *Postgres) ClearBranchRefusals(ctx context.Context, tx pgx.Tx, issue string) error {
	if _, err := tx.Exec(ctx, `delete from branch_refusals where issue = $1`, issue); err != nil {
		return fmt.Errorf("clear the refused branches of %s: %w", issue, err)
	}
	return nil
}

func (s *Postgres) BranchRefusals(ctx context.Context, tx pgx.Tx, project string) ([]BranchRefusal, error) {
	if err := treelock.ProjectRead(ctx); err != nil {
		return nil, err
	}
	rows, err := tx.Query(ctx, `select `+branchRefusalColumns+` from branch_refusals
		join issues on issues.key = branch_refusals.issue and issues.generation = branch_refusals.generation
		where issues.project = $1
		order by branch_refusals.issue`, project)
	if err != nil {
		return nil, fmt.Errorf("list the refused branches of %s: %w", project, err)
	}
	refusals, err := pgx.CollectRows(rows, func(row pgx.CollectableRow) (BranchRefusal, error) { return scanBranchRefusal(row) })
	if err != nil {
		return nil, fmt.Errorf("list the refused branches of %s: %w", project, err)
	}
	return refusals, nil
}

func scanBranchRefusal(row scanner) (BranchRefusal, error) {
	var refusal BranchRefusal
	var generation int64
	if err := row.Scan(&refusal.Issue, &generation, &refusal.Row, &refusal.Write, &refusal.Kind, &refusal.Reason, &refusal.RefusedAt); err != nil {
		return BranchRefusal{}, err
	}
	refusal.Generation, refusal.RefusedAt = uint64(generation), refusal.RefusedAt.UTC()
	return refusal, nil
}
