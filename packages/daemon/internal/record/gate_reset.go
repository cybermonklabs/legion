package record

import (
	"context"
	"errors"
	"fmt"
	"time"

	"github.com/cybermonklabs/legion/packages/daemon/internal/treelock"
	"github.com/jackc/pgx/v5"
)

type GateReset struct {
	EarlierBoot int64
	Rows, Seeds int
	Moved       []GatesMoved
}

type GatesMoved struct {
	Issue   string
	Changes []StateFieldChange
}

const projectIssues = `issue in (select key from issues where project = $1)`

func ResetGatesAfterEarlierRelease(ctx context.Context, tx pgx.Tx, store Store, project string, steps []DesignStep,
	now time.Time) (GateReset, error) {
	if err := treelock.ProjectRead(ctx); err != nil {
		return GateReset{}, err
	}
	var reset GateReset
	var marked bool
	err := tx.QueryRow(ctx, `select id, exists (select 1 from design_gate_verdict_boots where boot = daemon_boot.id)
		from daemon_boot where project = $1 order by id desc limit 1`, project).Scan(&reset.EarlierBoot, &marked)
	switch {
	case errors.Is(err, pgx.ErrNoRows):
		return GateReset{}, nil
	case err != nil:
		return GateReset{}, fmt.Errorf("read the newest boot of %s: %w", project, err)
	case marked:
		return GateReset{}, nil
	}
	before, err := gatesWhere(ctx, tx, projectIssues, project, "of project "+project)
	if err != nil {
		return GateReset{}, err
	}
	if _, err := tx.Exec(ctx, `update design_gates set carried = false where carried and `+projectIssues, project); err != nil {
		return GateReset{}, fmt.Errorf("clear the carried copies of %s: %w", project, err)
	}
	if _, err := tx.Exec(ctx, carriedCopies, project); err != nil {
		return GateReset{}, fmt.Errorf("mark the carried copies of %s: %w", project, err)
	}
	cleared, err := tx.Exec(ctx, `update design_gates set latest_digest_version = null, approval_current = null, latest_digest = null,
		latest_digest_seq = null, latest_digest_at = null, approved_digest = null, told_open = null, basis_root_version = null
		where `+projectIssues+` and (latest_digest_version is not null or approval_current is not null or latest_digest is not null
		or latest_digest_seq is not null or latest_digest_at is not null or approved_digest is not null or told_open is not null
		or basis_root_version is not null)`, project)
	if err != nil {
		return GateReset{}, fmt.Errorf("put the design gates of %s in version mode: %w", project, err)
	}
	reset.Rows = int(cleared.RowsAffected())
	gates, err := gatesWhere(ctx, tx, projectIssues, project, "of project "+project)
	if err != nil {
		return GateReset{}, err
	}
	reset.Moved = gatesMoved(before, gates)
	keys := make([]string, 0, len(gates))
	for _, gate := range gates {
		keys = append(keys, gate.Issue)
	}
	issues, err := ReadIssuesAndTreeRoots(ctx, tx, store, project, keys)
	if err != nil {
		return GateReset{}, err
	}
	if reset.Seeds, err = EnqueueGateSeeds(ctx, tx, store, steps, gates, issues, now); err != nil {
		return GateReset{}, err
	}
	return reset, nil
}

func gatesMoved(before, after []DesignGate) []GatesMoved {
	type key struct {
		issue string
		step  DesignStep
	}
	was := make(map[key]*DesignGate, len(before))
	for i := range before {
		was[key{before[i].Issue, before[i].Step}] = &before[i]
	}
	var moved []GatesMoved
	for i := range after {
		changes := gateChange(after[i].Step, was[key{after[i].Issue, after[i].Step}], &after[i])
		if len(changes) == 0 {
			continue
		}
		if last := len(moved) - 1; last >= 0 && moved[last].Issue == after[i].Issue {
			moved[last].Changes = append(moved[last].Changes, changes...)
			continue
		}
		moved = append(moved, GatesMoved{Issue: after[i].Issue, Changes: changes})
	}
	return moved
}

const carriedCopies = `update design_gates set carried = true
	from handed_over_roots, issues
	where handed_over_roots.issue = design_gates.issue
	  and issues.key = design_gates.issue
	  and issues.project = $1
	  and handed_over_roots.generation = issues.generation
	  and handed_over_roots.gate_carried
	  and exists (select 1 from design_gates other
	              where other.artifact_id = design_gates.artifact_id and other.issue <> design_gates.issue)`
