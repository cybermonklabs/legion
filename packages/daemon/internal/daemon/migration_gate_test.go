package daemon

import (
	"context"
	"fmt"
	"testing"
	"time"

	"github.com/jackc/pgx/v5"

	"github.com/cybermonklabs/legion/packages/daemon/internal/intake"
	"github.com/cybermonklabs/legion/packages/daemon/internal/phase"
	"github.com/cybermonklabs/legion/packages/daemon/internal/record"
	"github.com/cybermonklabs/legion/packages/daemon/internal/record/recordtest"
	"github.com/cybermonklabs/legion/packages/daemon/internal/store"
)

func TestTheMigrationLeavesAGateThatNeverOpenedUnopened(t *testing.T) {
	t.Parallel()
	ctx := context.Background()
	st := preReleaseStore(t)
	pool := st.Pool()
	predecessor := preReleaseGateRecords{}
	root, parked := bootProject+"-1", bootProject+"-2"
	if err := store.Transact(ctx, pool, func(ctx context.Context, tx pgx.Tx) error {
		if err := recordtest.WriteIssue(ctx, tx, predecessor, bootIssue(root, root, "in_progress", phase.Admitted)); err != nil {
			return err
		}
		if err := seedLegacyBootIssue(ctx, tx, predecessor, bootIssue(parked, root, "backlog", phase.Done)); err != nil {
			return err
		}
		if _, err := tx.Exec(ctx, `insert into design_gates (issue, artifact_id, latest_version, approved_version)
			values ($1, 'spec', 1, null)`, root); err != nil {
			return err
		}
		_, err := tx.Exec(ctx, `insert into slots (issue, index, admitted_at) values ($1, 0, $2)`, root, time.Now().UTC())
		return err
	}); err != nil {
		t.Fatalf("seed the pre-release records: %v", err)
	}

	if _, err := st.Migrate(ctx); err != nil {
		t.Fatalf("migrate the pre-release store onto the release: %v", err)
	}

	var everOpened bool
	if err := pool.QueryRow(ctx, `select ever_opened from design_gates where issue = $1`, root).Scan(&everOpened); err != nil {
		t.Fatalf("read the gate of %s: %v", root, err)
	}
	if everOpened {
		t.Fatalf("the migration marked the gate of %s as having opened, though no version of its spec was ever approved: a parked child is recorded at phase done whatever the gate did", root)
	}

	handlers := bootHandlers(t, record.NewStore(), 2)
	if _, err := intake.ApplyFact(ctx, pool, "daemon", "boot-1", intake.DaemonBooted{Boot: 1}, handlers...); err != nil {
		t.Fatalf("apply the first boot on the release: %v", err)
	}
	if holders := slotHolders(t, pool); len(holders) != 1 || holders[0] != root {
		t.Fatalf("the slots after the first boot = %v, want the root whose architect is writing the spec to keep its own", holders)
	}
}

type preReleaseGateRecords struct {
	record.Store
}

func (preReleaseGateRecords) PutStanding(ctx context.Context, tx pgx.Tx, issue record.Issue, standing record.PhaseCopy) error {
	var gateVersion *int
	var artifact *string
	var sinceSeq *int64
	var since *time.Time
	if wait := issue.Awaiting; wait != nil {
		gateVersion, artifact = &wait.GateVersion, &wait.Artifact
		sinceSeq, since = &wait.Since.Seq, &wait.Since.At
	}
	_, err := tx.Exec(ctx, `insert into issues (key, tree, project, title, parent, phase, generation, tree_generation,
		status, rank, handed_over, last_dispatch_seq, dispatch_status, repo, default_branch, github_repo, issue_state,
		awaiting_gate_version, awaiting_artifact, awaiting_since_seq, awaiting_since)
		values ($1, $2, $3, $4, $5, $6, $7, $7, $8, $9, $10, $11, $12, $13, $14, $15, $16,
			$17, $18, $19, $20)`,
		issue.Key, issue.Tree, issue.Project, issue.Title, issue.Parent, string(standing.Phase), int64(issue.Generation),
		issue.Status, issue.Rank, issue.HandedOver, issue.LastDispatchSeq, issue.DispatchStatus, issue.Repo, issue.DefaultBranch,
		issue.GitHubRepo, string(issue.OwnState), gateVersion, artifact, sinceSeq, since)
	if err != nil {
		return fmt.Errorf("seed the predecessor issue %s: %w", issue.Key, err)
	}
	return nil
}

func putPreReleaseSlot(ctx context.Context, tx pgx.Tx, slot record.Slot) error {
	_, err := tx.Exec(ctx, `insert into slots (issue, index, admitted_at) values ($1, $2, $3)`,
		slot.Issue, slot.Index, slot.AdmittedAt)
	return err
}
