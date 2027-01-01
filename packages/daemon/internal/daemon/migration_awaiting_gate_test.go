package daemon

import (
	"context"
	"testing"
	"time"

	"github.com/jackc/pgx/v5"

	"github.com/cybermonklabs/legion/packages/daemon/internal/phase"
	"github.com/cybermonklabs/legion/packages/daemon/internal/record"
	"github.com/cybermonklabs/legion/packages/daemon/internal/record/recordtest"
	"github.com/cybermonklabs/legion/packages/daemon/internal/store"
)

func TestTheMigrationLeavesTheGateOfARootWaitingOnItsFirstApprovalUnopened(t *testing.T) {
	t.Parallel()
	ctx := context.Background()
	st := preReleaseStore(t)
	pool := st.Pool()
	predecessor := preReleaseGateRecords{}
	waiting := bootProject + "-1"
	if err := store.Transact(ctx, pool, func(ctx context.Context, tx pgx.Tx) error {
		root := bootIssue(waiting, waiting, "in_progress", phase.AwaitingPerson)
		root.OwnState = record.IssueAdmitted
		root.Awaiting = &record.Awaiting{GateVersion: 1, Artifact: "spec",
			Since: record.EventMark{Seq: 3, At: time.Now().UTC()}}
		if err := predecessor.PutStanding(ctx, tx, root, record.PhaseCopy{Phase: root.Phase}); err != nil {
			return err
		}
		if _, err := tx.Exec(ctx, `insert into design_gates (issue, artifact_id, latest_version, approved_version)
			values ($1, 'spec', 1, null)`, waiting); err != nil {
			return err
		}
		return putPreReleaseSlot(ctx, tx, record.Slot{Issue: waiting, Index: 0, AdmittedAt: time.Now().UTC()})
	}); err != nil {
		t.Fatalf("seed the pre-release records: %v", err)
	}

	if _, err := st.Migrate(ctx); err != nil {
		t.Fatalf("migrate the pre-release store onto the release: %v", err)
	}

	var everOpened bool
	if err := pool.QueryRow(ctx, `select ever_opened from design_gates where issue = $1`, waiting).Scan(&everOpened); err != nil {
		t.Fatalf("read the gate of %s: %v", waiting, err)
	}
	if everOpened {
		t.Fatalf("the migration marked the gate of %s as having opened, though no version of its spec was ever approved: the root's own row is no member of the tree below it", waiting)
	}
}

func TestTheMigrationReadsAMemberInAPhaseAsAGateThatOpened(t *testing.T) {
	t.Parallel()
	ctx := context.Background()
	st := preReleaseStore(t)
	pool := st.Pool()
	predecessor := preReleaseGateRecords{}
	root, child := bootProject+"-3", bootProject+"-4"
	if err := store.Transact(ctx, pool, func(ctx context.Context, tx pgx.Tx) error {
		if err := recordtest.WriteIssue(ctx, tx, predecessor, bootIssue(root, root, "in_progress", phase.Admitted)); err != nil {
			return err
		}
		if err := seedLegacyBootIssue(ctx, tx, predecessor, bootIssue(child, root, "in_progress", phase.Implementing)); err != nil {
			return err
		}
		_, err := tx.Exec(ctx, `insert into design_gates (issue, artifact_id, latest_version, approved_version)
			values ($1, 'spec', 2, null)`, root)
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
	if !everOpened {
		t.Fatalf("the migration left the gate of %s unopened, though %s below it is implementing: only the gate's opening starts a member's phase", root, child)
	}
}
