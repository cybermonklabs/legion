package main

import (
	"context"
	"errors"
	"fmt"
	"strings"
	"time"

	"github.com/jackc/pgx/v5"

	"github.com/sjawhar/legion/daemon/internal/claim"
	"github.com/sjawhar/legion/daemon/internal/platform/pg"
	"github.com/sjawhar/legion/daemon/internal/record"
	"github.com/sjawhar/legion/daemon/internal/store"
	"github.com/sjawhar/legion/daemon/internal/treelock"
)

func isBoot(cause string) bool { return strings.HasPrefix(cause, bootCause) }

func (c *check) boot(ctx context.Context) (word, error) {
	if !c.migrated {
		return c.notRun()
	}
	c.report.note("boot calls run: HasLegacySandboxClaims before the migration, then Migrate, TakeEpoch, RetireObsoleteWorkAtBoot, EndProjectReleasesAtBoot, " +
		"RecordWorkflowBoot with ResetGatesAfterEarlierRelease for every design step and TakeOverKeptApprovals, and InitFlowBoot. Then, as the daemon's first pass over its queue does, " +
		"SettleRetiredControllerNotice for each queued notice that the new daemon no longer sends, and the notice is deleted")
	c.report.note("boot calls not run, because they need Dispatch, GitHub, a runtime or the deployment's settings: the state_boot row and the claims' states that are published with it " +
		"(a waiting state row then gets the run of that boot), backfillRepositories and the publications of openWorkflow, " +
		"reconcileTaskAdmissionAtBoot, the end of an interrupted Dispatch recovery, the import of each task workflow, the catch-ups, recoverReports, replayLaunches, replayTerminal, recoverLateCounts, " +
		"reconcileDesignNewsAtBoot, the restore of agents and of the runs of their programs, and the fact DaemonBooted")
	return c.bootOn(ctx, "boot", migrated, booted)
}

func (c *check) bootAgain(ctx context.Context) (word, error) {
	if !c.migrated || !c.copies.made[booted] {
		return c.notRun()
	}
	if err := c.copies.drop(ctx, migrated); err != nil {
		return "", err
	}
	summary, err := c.bootOn(ctx, "boot again", booted, rebooted)
	if err != nil {
		return "", err
	}
	return summary, c.copies.drop(ctx, rebooted)
}

func (c *check) bootOn(ctx context.Context, stage word, from, to string) (word, error) {
	if err := c.copies.create(ctx, to, from); err != nil {
		return "", err
	}
	for _, project := range c.projects {
		if err := c.bootProject(pg.Track(ctx, pg.ClassBoot), to, project); err != nil {
			var refused bootCallError
			if serverFault(err) || !errors.As(err, &refused) {
				return "", err
			}
			c.report.find(nil, "the new daemon of %s does not boot on this store: %s refuses it with %s", project, refused.call, c.report.names.cause(refused.err))
			return "the boot stopped", nil
		}
	}
	return c.compare(ctx, stage, from, to, false, isBoot)
}

type bootCallError struct {
	call word
	err  error
}

func (e bootCallError) Error() string { return string(e.call) + ": " + e.err.Error() }
func (e bootCallError) Unwrap() error { return e.err }

func (c *check) bootProject(ctx context.Context, role string, key word) error {
	project := string(key)
	token, err := claim.ProjectToken(project)
	if err != nil {
		return bootCallError{"claim.ProjectToken", err}
	}
	st, release, err := c.open(ctx, role, key)
	if err != nil {
		return bootCallError{"TakeProject", err}
	}
	defer release()
	applied, err := st.PG().Migrate(ctx, c.build)
	if err == nil && applied != 0 {
		err = fmt.Errorf("%d migrations applied", applied)
	}
	if err != nil {
		return bootCallError{"Migrate", err}
	}
	records := record.NewStore()
	now := time.Now().UTC()
	for _, call := range []struct {
		name word
		run  func() error
	}{
		{"TakeEpoch", func() error { _, err := st.PG().TakeEpoch(ctx); return err }},
		{"RetireObsoleteWorkAtBoot", func() error { return st.RetireObsoleteWorkAtBoot(ctx, project, now) }},
		{"EndProjectReleasesAtBoot", func() error { _, err := st.EndProjectReleasesAtBoot(ctx, token, now); return err }},
		{"RecordWorkflowBoot", func() error {
			_, err := st.RecordWorkflowBoot(ctx, project, now, func(ctx context.Context, tx pgx.Tx) error {
				if _, err := record.ResetGatesAfterEarlierRelease(ctx, tx, records, project, record.DesignSteps(), now); err != nil {
					return err
				}
				if _, err := record.TakeOverKeptApprovals(ctx, tx, project); err != nil {
					return err
				}
				_, err := st.SchemaVersionTx(ctx, tx)
				return err
			})
			return err
		}},
		{"InitFlowBoot", func() error {
			return store.TransactScoped(ctx, st.Pool(), "record the project's first flow boot", treelock.Exclusive(), func(ctx context.Context, tx pgx.Tx) error {
				return records.InitFlowBoot(ctx, tx, project, now)
			})
		}},
		{"SettleRetiredControllerNotice", func() error { return store.Transact(ctx, st.Pool(), settleRetiredNotices) }},
	} {
		if err := call.run(); err != nil {
			return bootCallError{call.name, err}
		}
	}
	return nil
}

func settleRetiredNotices(ctx context.Context, tx pgx.Tx) error {
	rows, err := tx.Query(ctx, "select id, kind, issue, payload from outbox order by id")
	if err != nil {
		return err
	}
	queued, err := pgx.CollectRows(rows, func(stored pgx.CollectableRow) (record.OutboxRow, error) {
		var row record.OutboxRow
		return row, stored.Scan(&row.ID, &row.Kind, &row.Issue, &row.Payload)
	})
	if err != nil {
		return err
	}
	for _, row := range queued {
		if _, retired := record.RetiredNoticeOf(row); !retired {
			continue
		}
		if err := record.SettleRetiredControllerNotice(ctx, tx, row); err != nil {
			return err
		}
		if _, err := tx.Exec(ctx, "delete from outbox where id = $1", row.ID); err != nil {
			return err
		}
	}
	return nil
}
