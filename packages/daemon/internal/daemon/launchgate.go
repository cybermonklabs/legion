package daemon

import (
	"context"
	"fmt"

	"github.com/jackc/pgx/v5"

	"github.com/sjawhar/legion/daemon/internal/claim"
	"github.com/sjawhar/legion/daemon/internal/dispatch"
	"github.com/sjawhar/legion/daemon/internal/intake"
	"github.com/sjawhar/legion/daemon/internal/phase"
	"github.com/sjawhar/legion/daemon/internal/record"
	"github.com/sjawhar/legion/daemon/internal/store"
	"github.com/sjawhar/legion/daemon/internal/supervise"
)

func gateLaunch(store supervise.Store, release *projectRelease, check func(context.Context, supervise.Claim) error) supervise.Store {
	return launchGatedStore{Store: store, release: release, check: check}
}

type launchGatedStore struct {
	supervise.Store
	release *projectRelease
	check   func(context.Context, supervise.Claim) error
}

func (s launchGatedStore) CheckLaunch(ctx context.Context, c supervise.Claim) error {
	if s.release.held() {
		return fmt.Errorf("launch %s: %w", c.Token, errProjectReleased)
	}
	if s.check != nil {
		if err := s.check(ctx, c); err != nil {
			return err
		}
	}
	return s.Store.CheckLaunch(ctx, c)
}

func (s launchGatedStore) AdmitClaim(ctx context.Context, c supervise.Claim) (supervise.Claim, error) {
	if s.release.held() {
		return supervise.Claim{}, fmt.Errorf("admit %s: %w", c.Token, errProjectReleased)
	}
	return s.Store.AdmitClaim(ctx, c)
}

func (w *workflowRuntime) checkArchitectProcessStart(ctx context.Context, c supervise.Claim) error {
	if c.Role != claim.RoleArchitect {
		return nil
	}
	issue, err := store.ReadOnly(ctx, w.pool, "read the issue before starting its architect", func(ctx context.Context, tx pgx.Tx) (*record.Issue, error) {
		return w.records.Issue(ctx, tx, c.Issue)
	})
	if err != nil {
		return fmt.Errorf("read the architect's issue %s: %w: %w", c.Issue, supervise.ErrLaunchWaits, err)
	}
	if issue == nil {
		return nil
	}
	if issue.StoppedBy != "" {
		return fmt.Errorf("the architect of %s is stopped by %s: %w", c.Issue, issue.StoppedBy, supervise.ErrLaunchWaits)
	}
	if issue.Readmitted() == nil && issue.Phase == phase.Admitted && c.ServingGeneration == 0 {
		stopped, native, err := firstArchitectAdmissionStopped(ctx, w.taskIssues.client, *issue)
		if err != nil {
			return fmt.Errorf("start the architect of %s: %w: %w", c.Issue, supervise.ErrLaunchWaits, err)
		}
		if stopped {
			return fmt.Errorf("Dispatch no longer allows the architect of %s to start: %w", c.Issue, supervise.ErrLaunchWaits)
		}
		allowed, err := store.ReadOnly(ctx, w.pool, "read the architect's current local admission",
			func(ctx context.Context, tx pgx.Tx) (bool, error) {
				var allowed bool
				err := tx.QueryRow(ctx, `select stopped_by = '' and (
					not $2 or exists (select 1 from slots where issue = issues.key) or
					(released_for_wait_at is not null and not exists (select 1 from task_issue_custody where issue = issues.key))
				) from issues where key = $1`, issue.Key, native).Scan(&allowed)
				return allowed, err
			})
		if err != nil {
			return fmt.Errorf("read the architect's admission of %s before launch: %w: %w", c.Issue, supervise.ErrLaunchWaits, err)
		}
		if !allowed {
			return fmt.Errorf("the architect of %s no longer holds its admission: %w", c.Issue, supervise.ErrLaunchWaits)
		}
		return nil
	}
	if !claim.IsTreeArchitect(c.Role, c.Issue, c.Tree) || issue.ClosedOnChecksAt == nil || c.ServingGeneration == issue.Generation {
		return nil
	}
	readmission := issue.Readmitted()
	if readmission == nil {
		return nil
	}
	if issue.Parent != nil || !claim.IsTreeRoot(issue.Key, issue.Tree) {
		return fmt.Errorf("readmission no longer holds for root %s: %w", c.Issue, supervise.ErrLaunchWaits)
	}
	reader, ok := w.taskIssues.client.(interface {
		OpenLegionRoot(context.Context, string, string) (dispatch.IssueSummary, bool, error)
	})
	if !ok {
		return fmt.Errorf("the Dispatch client cannot confirm the open root %s: %w", c.Issue, supervise.ErrLaunchWaits)
	}
	root, found, err := reader.OpenLegionRoot(ctx, w.dispatchProject, c.Issue)
	if err != nil {
		return fmt.Errorf("confirm the open Legion root %s: %w: %w", c.Issue, supervise.ErrLaunchWaits, err)
	}
	if !found || root.LastSeq < readmission.Seq || !root.HandedOver || (root.Status != "todo" && root.Status != "in_progress") {
		return fmt.Errorf("readmission no longer holds for root %s at revision %d: %w", c.Issue, readmission.Seq, supervise.ErrLaunchWaits)
	}
	superseded, err := intake.TaskRootStartSuperseded(ctx, w.dispatch.EventsPage, c.Issue, readmission.Seq, root.LastSeq)
	if err != nil {
		return fmt.Errorf("read root %s after readmission %d: %w: %w", c.Issue, readmission.Seq, supervise.ErrLaunchWaits, err)
	}
	if superseded {
		return fmt.Errorf("readmission was superseded for root %s at revision %d: %w", c.Issue, readmission.Seq, supervise.ErrLaunchWaits)
	}
	return nil
}
