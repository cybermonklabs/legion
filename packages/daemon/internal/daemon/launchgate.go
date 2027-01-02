package daemon

import (
	"context"
	"errors"
	"fmt"
	"net/http"
	"slices"
	"sync"

	"github.com/jackc/pgx/v5"

	"github.com/sjawhar/legion/daemon/internal/claim"
	"github.com/sjawhar/legion/daemon/internal/dispatch"
	"github.com/sjawhar/legion/daemon/internal/intake"
	"github.com/sjawhar/legion/daemon/internal/phase"
	"github.com/sjawhar/legion/daemon/internal/record"
	"github.com/sjawhar/legion/daemon/internal/runtime"
	"github.com/sjawhar/legion/daemon/internal/store"
	"github.com/sjawhar/legion/daemon/internal/supervise"
	"github.com/sjawhar/legion/daemon/internal/wait"
)

func gateLaunch(store supervise.Store, release *projectRelease, check func(context.Context, supervise.Claim) error) launchGatedStore {
	return launchGatedStore{Store: store, release: release, check: check}
}

type launchGatedStore struct {
	supervise.Store
	release     *projectRelease
	check       func(context.Context, supervise.Claim) error
	podTries    func(context.Context, supervise.Claim) error
	codexIssues *codexIssuePolicy
}

func (s launchGatedStore) CheckLaunch(ctx context.Context, c supervise.Claim) error {
	if s.release.held() {
		return fmt.Errorf("launch %s: %w", c.Token, errProjectReleased)
	}
	if _, err := s.codexIssues.checkClaim(ctx, c); err != nil {
		return err
	}
	for _, check := range []func(context.Context, supervise.Claim) error{s.check, s.podTries} {
		if check == nil {
			continue
		}
		if err := check(ctx, c); err != nil {
			return err
		}
	}
	return s.Store.CheckLaunch(ctx, c)
}

func (s launchGatedStore) AdmitClaim(ctx context.Context, c supervise.Claim) (supervise.Claim, error) {
	if s.release.held() {
		return supervise.Claim{}, fmt.Errorf("admit %s: %w", c.Token, errProjectReleased)
	}
	if _, err := s.codexIssues.checkClaim(ctx, c); err != nil {
		return supervise.Claim{}, refuseScopedCodexAdmission("admit the claim", err)
	}
	return s.Store.AdmitClaim(ctx, c)
}

func acceptanceArchitectInWorkflow(ctx context.Context, client dispatch.Client, issue record.Issue) (bool, error) {
	current, err := client.IssueRow(ctx, issue.Key)
	var refusal *dispatch.Error
	switch {
	case errors.As(err, &refusal) && refusal.Status == http.StatusNotFound && refusal.Code == dispatch.IssueNotFound:
		return false, nil
	case err != nil:
		return false, fmt.Errorf("read Dispatch before resuming the architect of %s: %w", issue.Key, err)
	case current.Key != issue.Key || current.Project != issue.Project:
		return false, fmt.Errorf("Dispatch returned issue %q in %q while checking the architect of %s in %s",
			current.Key, current.Project, issue.Key, issue.Project)
	case current.Status == "" || current.LastSeq < issue.LastDispatchSeq:
		return false, wait.Routine(wait.Errorf("the architect of %s waits for its current Dispatch status", issue.Key))
	default:
		return current.HandedOver && !record.OutOfWorkflow(current.Status), nil
	}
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
	if record.HeldAcceptanceArchitect(*issue, c.Role) {
		active, err := acceptanceArchitectInWorkflow(ctx, w.dispatch, *issue)
		if err != nil {
			return fmt.Errorf("resume the architect of %s: %w: %w", c.Issue, supervise.ErrLaunchWaits, err)
		}
		if !active {
			return fmt.Errorf("Dispatch shows %s outside the workflow: %w", c.Issue, supervise.ErrLaunchWaits)
		}
	}
	if issue.Readmitted() == nil && issue.Phase == phase.Admitted && c.ServingGeneration == 0 {
		var client dispatch.TaskIssueClient
		if w.taskIssues != nil {
			client = w.taskIssues.client
		}
		stopped, native, revision, err := firstArchitectAdmissionStopped(ctx, client, *issue, w.clockNow())
		if err != nil {
			return fmt.Errorf("start the architect of %s: %w: %w", c.Issue, supervise.ErrLaunchWaits, err)
		}
		if stopped {
			return fmt.Errorf("Dispatch no longer allows the architect of %s to start: %w", c.Issue, supervise.ErrLaunchWaits)
		}
		var parents intake.AncestryRead
		if client != nil {
			row, err := w.readPlacementIssue(ctx, *issue)
			if err != nil {
				return fmt.Errorf("read parentage before starting the architect of %s: %w: %w", issue.Key, supervise.ErrLaunchWaits, err)
			}
			if native && row.LastSeq != revision {
				return fmt.Errorf("the architect of %s waits for a matching Dispatch eligibility and parentage revision (workflow %d, parentage %d): %w",
					issue.Key, revision, row.LastSeq, supervise.ErrLaunchWaits)
			}
			if !native && (!row.HandedOver || row.Status == "" || record.OutOfWorkflow(row.Status)) {
				return fmt.Errorf("Dispatch no longer allows the architect of %s to start: %w", issue.Key, supervise.ErrLaunchWaits)
			}
			parents = w.readAncestry(ctx, make(ancestry), issue.Key, issue.Project, intake.ParentKey(row.Parent), row.LastSeq)
		}
		w.admissionWaits.Store(issue.Key, c.Token)
		allowed, err := store.ReadOnly(ctx, w.pool, "read the architect's current local admission",
			func(ctx context.Context, tx pgx.Tx) (bool, error) {
				if client != nil {
					current, err := w.records.Issue(ctx, tx, c.Issue)
					if err != nil || current == nil || current.StoppedBy != "" ||
						current.Tree != issue.Tree || current.Generation != issue.Generation || c.Tree != "" && current.Tree != c.Tree {
						return false, err
					}
					stands, err := w.placementParentsCurrent(ctx, tx, *current, parents)
					if err != nil || !stands {
						return false, err
					}
				}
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
		w.admissionWaits.CompareAndDelete(issue.Key, c.Token)
		return nil
	}
	if !claim.IsTreeArchitect(c.Role, c.Issue, c.Tree) {
		return nil
	}
	readmission := issue.Readmitted()
	if issue.ClosedOnChecksAt == nil || c.ServingGeneration == issue.Generation || readmission == nil {
		return w.checkRootArchitectStart(ctx, *issue)
	}
	if !claim.IsTreeRoot(issue.Key, issue.Tree) {
		return fmt.Errorf("readmission no longer holds for root %s: %w", c.Issue, supervise.ErrLaunchWaits)
	}
	root, err := w.dispatch.IssueRow(ctx, c.Issue)
	if dispatch.Missing(err) {
		return fmt.Errorf("readmission no longer holds for root %s: Dispatch has no such issue: %w", c.Issue, supervise.ErrLaunchWaits)
	}
	if err != nil {
		return fmt.Errorf("confirm the open Legion root %s: %w: %w", c.Issue, supervise.ErrLaunchWaits, err)
	}
	if root.Key != c.Issue || root.Project != w.dispatchProject || root.LastSeq < readmission.Seq ||
		!root.HandedOver || (root.Status != "todo" && root.Status != "in_progress") {
		return fmt.Errorf("readmission no longer holds for root %s at revision %d: %w", c.Issue, readmission.Seq, supervise.ErrLaunchWaits)
	}
	linked := issue.Parent != nil || root.Parent != nil
	var snapshot dispatch.WorkflowSnapshot
	if w.taskIssues != nil && w.taskIssues.client != nil {
		snapshot, err = w.taskIssues.client.WorkflowSnapshot(ctx, c.Issue)
		if linked && err != nil {
			return fmt.Errorf("confirm the open Legion root %s: %w: %w", c.Issue, supervise.ErrLaunchWaits, err)
		}
		snapshot = workflowReadmissionForIssue(snapshot, issue)
		if fact := intake.TaskReadmissionFact(snapshot); err == nil && fact != nil && fact.Todo != nil &&
			fact.Todo.Seq == readmission.Seq && snapshot.Issue == c.Issue && snapshot.Project == root.Project &&
			snapshot.Revision == root.LastSeq && snapshot.Open && snapshot.Labeled && snapshot.Status == root.Status {
			return nil
		}
	}
	if linked && (snapshot.Issue != c.Issue || snapshot.Parent != nil || snapshot.Revision != root.LastSeq) {
		return fmt.Errorf("readmission no longer holds for root %s at revision %d: %w", c.Issue, readmission.Seq, supervise.ErrLaunchWaits)
	}
	superseded, err := intake.TaskRootStartSuperseded(ctx, w.dispatch.EventsPage, c.Issue, readmission.Seq, root.LastSeq)
	if err == nil && !superseded && linked {
		superseded, err = w.stoppedFromAbove(ctx, c.Issue, readmission.Seq, root.LastSeq)
	}
	if err != nil {
		return fmt.Errorf("read root %s after readmission %d: %w: %w", c.Issue, readmission.Seq, supervise.ErrLaunchWaits, err)
	}
	if superseded {
		return fmt.Errorf("readmission was superseded for root %s at revision %d: %w", c.Issue, readmission.Seq, supervise.ErrLaunchWaits)
	}
	return nil
}

func (w *workflowRuntime) checkRootArchitectStart(ctx context.Context, issue record.Issue) error {
	if w.taskIssues == nil || w.taskIssues.client == nil {
		return nil
	}
	if !claim.IsTreeRoot(issue.Key, issue.Tree) {
		return fmt.Errorf("the architect of %s is no longer its own root architect: %w", issue.Key, supervise.ErrLaunchWaits)
	}
	snapshot, err := w.taskIssues.client.WorkflowSnapshot(ctx, issue.Key)
	olderWire := dispatch.NoRouteAtV2(err)
	if err != nil && !olderWire {
		return fmt.Errorf("read Dispatch eligibility before starting the architect of %s: %w: %w", issue.Key, supervise.ErrLaunchWaits, err)
	}
	row, err := w.readPlacementIssue(ctx, issue)
	if err != nil {
		return fmt.Errorf("read Dispatch placement before starting the architect of %s: %w: %w", issue.Key, supervise.ErrLaunchWaits, err)
	}
	if !olderWire && (snapshot.Issue != row.Key || snapshot.Project != row.Project || snapshot.Revision != row.LastSeq ||
		snapshot.Status != row.Status || snapshot.Labeled != row.HandedOver ||
		intake.ParentKey(row.Parent) != intake.ParentKey(issue.Parent)) {
		return fmt.Errorf("the architect of %s waits for matching Dispatch eligibility and placement: %w", issue.Key, supervise.ErrLaunchWaits)
	}
	if row.HandedOver && row.Status != "" && !record.OutOfWorkflow(row.Status) &&
		(olderWire || snapshot.Open && (snapshot.Lifecycle == nil || snapshot.Lifecycle.Holding == nil)) {
		return nil
	}
	if record.AcceptedStatus(row.Status) {
		holds, err := w.retroWakeHolds(ctx, issue.Key)
		if err != nil {
			return fmt.Errorf("check the retro wake of the architect of %s: %w: %w", issue.Key, supervise.ErrLaunchWaits, err)
		}
		if holds {
			return nil
		}
	}
	return fmt.Errorf("Dispatch no longer allows the architect of %s to start: %w", issue.Key, supervise.ErrLaunchWaits)
}

func (w *workflowRuntime) stoppedFromAbove(ctx context.Context, root string, after, through int64) (bool, error) {
	missed, _, err := intake.ReadTaskMissedStops(ctx, w.dispatch.EventsPage, root, after, through, intake.IssueHint{})
	return slices.ContainsFunc(missed, func(event intake.TaskMissedEvent) bool { return event.Notice != nil }), err
}

func (w *workflowRuntime) wakeAdmittedArchitect(issue string) {
	token, waits := w.admissionWaits.Load(issue)
	if !waits {
		return
	}
	go func() {
		held, err := store.ReadOnly(w.life, w.pool, "read whether the issue of a waiting architect launch holds its slot",
			func(ctx context.Context, tx pgx.Tx) (bool, error) {
				var held bool
				err := tx.QueryRow(ctx, `select exists (select 1 from slots where issue = $1)`, issue).Scan(&held)
				return held, err
			})
		if err != nil {
			if w.life.Err() == nil {
				w.log.Warn("the read of whether a waiting architect launch holds its slot failed; the launch keeps its relaunch timer",
					"issue", issue, "error", err)
			}
			return
		}
		if !held || !w.admissionWaits.CompareAndDelete(issue, token) {
			return
		}
		if m, ok := w.outbox.supervisor.Machine(token.(claim.Token)); ok {
			m.RetryWaitingLaunch()
		}
	}()
}

type architectStart struct {
	issue      string
	starts     *sync.Map
	revoke     func(context.Context) (bool, error)
	done       chan struct{}
	unresolved func(context.Context) error
	settling   sync.Mutex
}

func (s *architectStart) Error() string {
	return fmt.Sprintf("the architect of %s is starting", s.issue)
}

func (s *architectStart) finish(unresolved func(context.Context) error) {
	s.unresolved = unresolved
	close(s.done)
	if unresolved == nil {
		s.starts.CompareAndDelete(s.issue, s)
	}
}

func (s *architectStart) SettleProcessStart(ctx context.Context) error {
	s.settling.Lock()
	defer s.settling.Unlock()
	if current, _ := s.starts.Load(s.issue); current != s {
		return nil
	}
	select {
	case <-s.done:
	default:
		if s.revoke != nil {
			stopped, err := s.revoke(ctx)
			if err != nil {
				return err
			}
			if stopped {
				s.starts.CompareAndDelete(s.issue, s)
				return nil
			}
		}
		select {
		case <-s.done:
		case <-ctx.Done():
			return ctx.Err()
		}
	}
	if s.unresolved != nil {
		if err := s.unresolved(ctx); err != nil {
			return err
		}
	}
	s.starts.CompareAndDelete(s.issue, s)
	return nil
}

func (w *workflowRuntime) orderArchitectStart(ctx context.Context, issue string, revoke func(context.Context) (bool, error)) (runtime.FinishProcessStart, error) {
	start := &architectStart{issue: issue, starts: &w.architectStarts, revoke: revoke, done: make(chan struct{})}
	if prior, loaded := w.architectStarts.LoadOrStore(issue, start); loaded {
		previous := prior.(*architectStart)
		select {
		case <-previous.done:
			if err := previous.SettleProcessStart(ctx); err != nil {
				return nil, errors.Join(supervise.ErrLaunchWaits, err)
			}
		default:
			return nil, fmt.Errorf("%s: %w", previous, supervise.ErrLaunchWaits)
		}
		if _, loaded := w.architectStarts.LoadOrStore(issue, start); loaded {
			return nil, supervise.ErrLaunchWaits
		}
	}
	err := store.Transact(ctx, w.pool, func(ctx context.Context, tx pgx.Tx) error {
		var by string
		err := tx.QueryRow(ctx, `select stopped_by from issues where key = $1 for share`, issue).Scan(&by)
		if errors.Is(err, pgx.ErrNoRows) {
			return nil
		}
		if err != nil {
			return fmt.Errorf("check the stop of %s before starting its architect: %w", issue, err)
		}
		if by != "" {
			return fmt.Errorf("the architect of %s is stopped by %s", issue, by)
		}
		return nil
	})
	if err != nil {
		start.finish(nil)
		return nil, errors.Join(supervise.ErrLaunchWaits, err)
	}
	return start.finish, nil
}
