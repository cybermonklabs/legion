package daemon

import (
	"context"
	"fmt"
	"log/slog"
	goruntime "runtime"
	"sync"
	"time"

	"github.com/jackc/pgx/v5"
	"github.com/sjawhar/legion/daemon/internal/claim"
	"github.com/sjawhar/legion/daemon/internal/platform/pg"
	"github.com/sjawhar/legion/daemon/internal/record"
)

type projectRecords struct {
	record.Store
	project      string
	starts       *sync.Map
	wake         func(issue string, kind record.OutboxKind)
	live         func()
	overMoved    func(issue string, left bool)
	catchUps     *catchUpPacing
	gateSteps    []record.DesignStep
	publishGates bool
	log          *slog.Logger
}

func ProjectRecords(project string) record.Store {
	return projectRecords{Store: record.NewStore(), project: project}
}

func (s projectRecords) MarkStopped(ctx context.Context, tx pgx.Tx, keys []string, by string) ([]string, error) {
	return s.MarkStoppedBy(ctx, tx, keys, by, record.StopActorUnnamed)
}

func (s projectRecords) MarkStoppedBy(ctx context.Context, tx pgx.Tx, keys []string, by, actor string) ([]string, error) {
	changed, err := s.Store.MarkStoppedBy(ctx, tx, keys, by, actor)
	if err == nil && s.starts != nil {
		for _, key := range changed {
			if start, active := s.starts.Load(key); active {
				return nil, start.(*architectStart)
			}
		}
	}
	return changed, err
}

func (s projectRecords) PutStanding(ctx context.Context, tx pgx.Tx, issue record.Issue, stands record.PhaseCopy) error {
	_, err := s.PutStandingNotingGatewayClass(ctx, tx, issue, stands)
	return err
}

func (s projectRecords) PutStandingNotingGatewayClass(ctx context.Context, tx pgx.Tx, issue record.Issue, stands record.PhaseCopy) (record.StandingWrite, error) {
	var before *record.Issue
	if s.publishGates {
		var err error
		if before, err = s.Store.Issue(ctx, tx, issue.Key); err != nil {
			return record.StandingWrite{}, err
		}
	}
	written, err := s.Store.PutStandingNotingGatewayClass(ctx, tx, issue, stands)
	if err != nil {
		return record.StandingWrite{}, err
	}
	if written.GatewayKey != "" {
		s.wakeOnCommit(ctx, record.OutboxRow{Issue: written.GatewayKey, Kind: record.OutboxKindGatewayClass})
	}
	if s.publishGates && issue.Project == s.project && issue.DispatchStatus != record.DoneStatus &&
		(before == nil || before.Tree != issue.Tree || before.DispatchStatus == record.DoneStatus) {
		if err := record.QueueGatePublication(ctx, s, tx, s.gateSteps, issue, time.Now().UTC()); err != nil {
			return record.StandingWrite{}, err
		}
	}
	if s.publishGates && before == nil && issue.Project == s.project && issue.Tree == issue.Key {
		members, err := s.Store.TreeIssues(ctx, tx, issue.Key)
		if err != nil {
			return record.StandingWrite{}, err
		}
		for _, member := range members {
			if member.Key != issue.Key && member.DispatchStatus != record.DoneStatus {
				if err := record.QueueGatePublication(ctx, s, tx, s.gateSteps, member, time.Now().UTC()); err != nil {
					return record.StandingWrite{}, err
				}
			}
		}
	}
	if written.OverMoved {
		s.overMovedOnCommit(ctx, issue.Key, record.LeftWorkflowForGood(issue.Status))
	}
	s.liveOnCommit(ctx)
	return written, nil
}

func (s projectRecords) ReleaseSlot(ctx context.Context, tx pgx.Tx, issue string) error {
	if err := s.Store.ReleaseSlot(ctx, tx, issue); err != nil {
		return err
	}
	s.liveOnCommit(ctx)
	return nil
}

func (s projectRecords) ReleaseSlotForWait(ctx context.Context, tx pgx.Tx, issue string, at time.Time) error {
	if err := s.Store.ReleaseSlotForWait(ctx, tx, issue, at); err != nil {
		return err
	}
	s.liveOnCommit(ctx)
	return nil
}

func (s projectRecords) CorrectIssueRepository(ctx context.Context, tx pgx.Tx, key, repo, defaultBranch, githubRepo string, at time.Time) (bool, error) {
	corrected, err := s.Store.CorrectIssueRepository(ctx, tx, key, repo, defaultBranch, githubRepo, at)
	if err != nil || !corrected {
		return corrected, err
	}
	s.liveOnCommit(ctx)
	return true, nil
}

func (s projectRecords) ReleaseTreeSlots(ctx context.Context, tx pgx.Tx, tree string) ([]string, error) {
	released, err := s.Store.ReleaseTreeSlots(ctx, tx, tree)
	if err != nil {
		return nil, err
	}
	s.liveOnCommit(ctx)
	return released, nil
}

func (s projectRecords) liveOnCommit(ctx context.Context) {
	if s.live == nil {
		return
	}
	if pg.CommitScoped(ctx) {
		pg.OnCommit(ctx, s.live)
		return
	}
	s.live()
}

func (s projectRecords) overMovedOnCommit(ctx context.Context, issue string, left bool) {
	if s.overMoved == nil {
		return
	}
	tell := func() { s.overMoved(issue, left) }
	if pg.CommitScoped(ctx) {
		pg.OnCommit(ctx, tell)
		return
	}
	tell()
}

func (s projectRecords) Issue(ctx context.Context, tx pgx.Tx, key string) (*record.Issue, error) {
	issue, err := s.Store.Issue(ctx, tx, key)
	if err != nil || issue == nil || !s.owns(*issue) {
		return nil, err
	}
	return issue, nil
}

func (s projectRecords) Issues(ctx context.Context, tx pgx.Tx) ([]record.Issue, error) {
	return s.Store.ProjectIssues(ctx, tx, s.project)
}

func (s projectRecords) TreeIssues(ctx context.Context, tx pgx.Tx, tree string) ([]record.Issue, error) {
	all, err := s.Store.TreeIssues(ctx, tx, tree)
	if err != nil {
		return nil, err
	}
	return s.own(all), nil
}

func (s projectRecords) QueuedRootsUnder(ctx context.Context, tx pgx.Tx, key string) ([]record.Issue, error) {
	all, err := s.Store.QueuedRootsUnder(ctx, tx, key)
	if err != nil {
		return nil, err
	}
	return s.own(all), nil
}

func (s projectRecords) own(all []record.Issue) []record.Issue {
	issues := make([]record.Issue, 0, len(all))
	for _, issue := range all {
		if s.owns(issue) {
			issues = append(issues, issue)
		}
	}
	return issues
}

func (s projectRecords) owns(issue record.Issue) bool {
	return issue.Project == s.project
}

func (s projectRecords) ownsKey(kind record.OutboxKind, key string) bool {
	if claim.KeyOfProject(s.project, key) {
		return true
	}
	s.logger().Warn("outbox: refused a row keyed by another project's issue; only that project's daemon runs its rows",
		"kind", kind, "issue", key, "project", s.project)
	return false
}

func (s projectRecords) logger() *slog.Logger {
	if s.log == nil {
		return slog.Default()
	}
	return s.log
}

func (s projectRecords) Enqueue(ctx context.Context, tx pgx.Tx, row record.OutboxRow) error {
	if !s.ownsKey(row.Kind, row.Issue) {
		return nil
	}
	if err := s.Store.Enqueue(ctx, tx, row); err != nil {
		return err
	}
	s.wakeOnCommit(ctx, row)
	return nil
}

func (s projectRecords) GiveUpGoneKeptReview(ctx context.Context, tx pgx.Tx, id int64, lastError string, now time.Time) (record.IntakeFailure, bool, error) {
	given, ok, err := s.Store.GiveUpGoneKeptReview(ctx, tx, id, lastError, now)
	if err == nil && ok && given.NoticeID != 0 {
		s.wakeOnCommit(ctx, record.OutboxRow{Kind: record.OutboxKindControllerNotice, Issue: s.project})
	}
	return given, ok, err
}

func (s projectRecords) EnqueueStart(ctx context.Context, tx pgx.Tx, row record.OutboxRow) error {
	if !s.ownsKey(row.Kind, row.Issue) {
		return nil
	}
	if err := s.Store.EnqueueStart(ctx, tx, row); err != nil {
		return err
	}
	s.wakeOnCommit(ctx, row)
	return nil
}

func (s projectRecords) NameUndeliveredHookPrompt(ctx context.Context, tx pgx.Tx, issue string, role claim.Role, paragraph string, now time.Time, window time.Duration) (time.Time, bool, error) {
	if !s.ownsKey(record.OutboxKindDispatchMessage, issue) {
		return time.Time{}, false, nil
	}
	posts, opened, err := s.Store.NameUndeliveredHookPrompt(ctx, tx, issue, role, paragraph, now, window)
	if err != nil {
		return time.Time{}, false, err
	}
	if opened {
		s.wakeOnCommit(ctx, record.OutboxRow{Kind: record.OutboxKindDispatchMessage, Issue: issue})
	}
	return posts, opened, nil
}

func (s projectRecords) EnqueueID(ctx context.Context, tx pgx.Tx, row record.OutboxRow) (int64, error) {
	if !s.ownsKey(row.Kind, row.Issue) {
		return 0, fmt.Errorf("enqueue %s for %s: %w", row.Kind, row.Issue, claim.ErrKeyOfAnotherProject)
	}
	id, err := s.Store.EnqueueID(ctx, tx, row)
	if err != nil {
		return 0, err
	}
	s.wakeOnCommit(ctx, row)
	return id, nil
}

func (s projectRecords) EnqueueUnder(ctx context.Context, tx pgx.Tx, id int64, row record.OutboxRow) (bool, error) {
	if !s.ownsKey(row.Kind, row.Issue) {
		return false, nil
	}
	queued, err := s.Store.EnqueueUnder(ctx, tx, id, row)
	if err != nil {
		return false, err
	}
	if queued {
		s.wakeOnCommit(ctx, row)
	}
	return queued, nil
}

func (s projectRecords) ExpediteOutbox(ctx context.Context, tx pgx.Tx, row record.OutboxRow, now time.Time) (bool, error) {
	if !s.ownsKey(row.Kind, row.Issue) {
		return false, nil
	}
	moved, err := s.Store.ExpediteOutbox(ctx, tx, row, now)
	if err != nil {
		return false, err
	}
	if moved {
		s.wakeOnCommit(ctx, row)
	}
	return moved, nil
}

func (s projectRecords) DropOutboxRow(ctx context.Context, tx pgx.Tx, row record.OutboxRow) (bool, error) {
	if !s.ownsKey(row.Kind, row.Issue) {
		return false, nil
	}
	dropped, err := s.Store.DropOutboxRow(ctx, tx, row)
	if err != nil {
		return false, err
	}
	if dropped {
		s.wakeOnCommit(ctx, row)
	}
	return dropped, nil
}

func (s projectRecords) EnqueueDesignGates(ctx context.Context, tx pgx.Tx, publish record.DesignGatesPublish, nextAt time.Time) error {
	if !s.ownsKey(record.OutboxKindDesignGatesPublish, publish.Issue) {
		return nil
	}
	if err := s.Store.EnqueueDesignGates(ctx, tx, publish, nextAt); err != nil {
		return err
	}
	s.wakeOnCommit(ctx, record.OutboxRow{Issue: publish.Issue, Kind: record.OutboxKindDesignGatesPublish})
	return nil
}

func (s projectRecords) EnqueueGatedSteps(ctx context.Context, tx pgx.Tx, publish record.GatedStepsPublish, nextAt time.Time) error {
	if !s.ownsKey(record.OutboxKindGatedStepsPublish, publish.Project) {
		return nil
	}
	return s.Store.EnqueueGatedSteps(ctx, tx, publish, nextAt)
}

func (s projectRecords) EnqueueProjectController(ctx context.Context, tx pgx.Tx, project string, nextAt time.Time) error {
	if !s.ownsKey(record.OutboxKindProjectControllerPublish, project) {
		return nil
	}
	if err := s.Store.EnqueueProjectController(ctx, tx, project, nextAt); err != nil {
		return err
	}
	s.wakeOnCommit(ctx, record.OutboxRow{Issue: project, Kind: record.OutboxKindProjectControllerPublish})
	return nil
}

func (s projectRecords) DropCatchUps(ctx context.Context, tx pgx.Tx, issue string) ([]int64, error) {
	if !s.ownsKey(record.OutboxKindNotice, issue) {
		return nil, nil
	}
	ids, err := s.Store.DropCatchUps(ctx, tx, issue)
	if err == nil && len(ids) != 0 && s.catchUps != nil {
		pg.OnCommit(ctx, func() { s.catchUps.drop(ids) })
	}
	return ids, err
}

func (s projectRecords) DropUnfencedCheckWakes(ctx context.Context, tx pgx.Tx, check record.ProductionCheck) error {
	if !s.ownsKey(record.OutboxKindCheckWake, check.Issue) {
		return nil
	}
	return s.Store.DropUnfencedCheckWakes(ctx, tx, check)
}

func (s projectRecords) DropStatusWrites(ctx context.Context, tx pgx.Tx, issue string) error {
	if !s.ownsKey(record.OutboxKindDispatchStatus, issue) {
		return nil
	}
	return s.Store.DropStatusWrites(ctx, tx, issue)
}

func (s projectRecords) DropStatusWritesBesideClose(ctx context.Context, tx pgx.Tx, issue string) error {
	if !s.ownsKey(record.OutboxKindDispatchStatus, issue) {
		return nil
	}
	return s.Store.DropStatusWritesBesideClose(ctx, tx, issue)
}

func (s projectRecords) DropStatusWritesOfKinds(ctx context.Context, tx pgx.Tx, issue string, kinds ...record.StatusRowKind) error {
	if !s.ownsKey(record.OutboxKindDispatchStatus, issue) {
		return nil
	}
	return s.Store.DropStatusWritesOfKinds(ctx, tx, issue, kinds...)
}

func (s projectRecords) DropWaitingLeftHandOver(ctx context.Context, tx pgx.Tx, issue, tree string, linger uint64) (bool, error) {
	if !s.ownsKey(record.OutboxKindDispatchStatus, issue) {
		return false, nil
	}
	return s.Store.DropWaitingLeftHandOver(ctx, tx, issue, tree, linger)
}

func (s projectRecords) ClearGeneration(ctx context.Context, tx pgx.Tx, issue record.Issue, forget record.KeptForget) ([]string, error) {
	if !s.ownsKey(record.OutboxKindDesignGatesPublish, issue.Key) {
		return nil, nil
	}
	return s.Store.ClearGeneration(ctx, tx, issue, forget)
}

func (s projectRecords) ClearTreeGeneration(ctx context.Context, tx pgx.Tx, tree string, generation uint64, forget record.KeptForget) ([]string, error) {
	if !s.ownsKey(record.OutboxKindDesignGatesPublish, tree) {
		return nil, nil
	}
	return s.Store.ClearTreeGeneration(ctx, tx, tree, generation, forget)
}

func (s projectRecords) PutSlot(ctx context.Context, tx pgx.Tx, slot record.Slot) error {
	if err := s.Store.PutSlot(ctx, tx, slot); err != nil {
		return err
	}
	s.wakeOnCommit(ctx, record.OutboxRow{Issue: slot.Issue, Kind: record.OutboxKindSupervise})
	return nil
}

func (s projectRecords) stateLane() record.OutboxRow {
	return record.OutboxRow{Issue: s.project, Kind: record.OutboxKindStateChange}
}

func (s projectRecords) wakeOnCommit(ctx context.Context, row record.OutboxRow) {
	if s.wake == nil {
		return
	}
	if pg.CommitScoped(ctx) {
		pg.OnCommit(ctx, func() { s.wake(row.Issue, row.Kind) })
		return
	}
	_, file, line, _ := goruntime.Caller(2)
	s.logger().Error("outbox row written outside a commit scope; its lane is woken at once",
		"kind", row.Kind, "issue", row.Issue, "file", file, "line", line)
	s.wake(row.Issue, row.Kind)
}
