package store

import (
	"context"
	"fmt"
	"time"

	"github.com/cybermonklabs/legion/packages/daemon/internal/platform/pg"
	"github.com/jackc/pgx/v5"
)

// StartKeptPod records the pod and its volume in `issue_pod_disks`. The record also marks a pod
// whose volume an earlier pod of the issue mounted, and the daemon decides nothing by that mark.
func (s *Store) StartKeptPod(ctx context.Context, project, issue, podUID string, keptSince time.Time) error {
	switch {
	case project == "":
		return fmt.Errorf("the record of a pod of the kept volume of %s needs the project whose pod asks", issue)
	case podUID == "":
		return fmt.Errorf("the record of a pod of the kept volume of %s needs the pod that mounts it", issue)
	case keptSince.IsZero():
		return fmt.Errorf("the record of a pod of the kept volume of %s needs when the Sandbox of the pod %s was created", issue, podUID)
	}
	err := pg.UntilCommitted(ctx, pg.RetryDaemonStore, s.pool, func(ctx context.Context, _ int) error {
		return Transact(ctx, s.pool, func(ctx context.Context, tx pgx.Tx) error {
			_, err := tx.Exec(ctx, `insert into issue_pod_disks (issue, pod_uid, kept_since, holds_earlier_work)
				select $1, $2, $3, exists (select 1 from issue_pod_disks where issue = $1 and pod_uid <> $2 and kept_since = $3)
				where `+projectRecordsIssue+`
				on conflict (issue, pod_uid) do nothing`,
				issue, podUID, keptSince, project)
			return err
		})
	})
	if err != nil {
		return fmt.Errorf("record the pod %s of %s with its kept volume: %w", podUID, issue, err)
	}
	return nil
}

const projectRecordsIssue = `exists (select 1 from issues i where i.key = $1 and lower(i.project) = $4)`

func (s *Store) PodHoldsEarlierWork(ctx context.Context, issue, podUID string) (bool, error) {
	var holds bool
	err := TransactWith(ctx, s.pool, pgx.TxOptions{AccessMode: pgx.ReadOnly}, func(ctx context.Context, tx pgx.Tx) error {
		return tx.QueryRow(ctx, `select exists (select 1 from issue_pod_disks
			where issue = $1 and pod_uid = $2 and holds_earlier_work)`, issue, podUID).Scan(&holds)
	})
	if err != nil {
		return false, fmt.Errorf("read whether the disk of the pod %s of %s holds work from before the pod: %w", podUID, issue, err)
	}
	return holds, nil
}

func (s *Store) DeleteIssuePodDisks(ctx context.Context, issue string) error {
	err := Transact(ctx, s.pool, func(ctx context.Context, tx pgx.Tx) error {
		_, err := tx.Exec(ctx, `delete from issue_pod_disks where issue = $1`, issue)
		return err
	})
	if err != nil {
		return fmt.Errorf("delete the record of the disks of the pods of %s: %w", issue, err)
	}
	return nil
}
