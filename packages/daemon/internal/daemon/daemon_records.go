package daemon

import (
	"context"
	"fmt"
	"log/slog"
	goruntime "runtime"
	"time"

	"github.com/jackc/pgx/v5"
	"github.com/sjawhar/legion/daemon/internal/claim"
	"github.com/sjawhar/legion/daemon/internal/platform/pg"
	"github.com/sjawhar/legion/daemon/internal/record"
)

type projectRecords struct {
	record.Store
	project      string
	wake         func(issue string, kind record.OutboxKind)
	live         func()
	overMoved    func(issue string, left bool)
	catchUps     *catchUpPacing
	gateSteps    []record.DesignStep
	publishGates bool
	log          *slog.Logger
}

// ProjectRecords is the record read through project's scope (projectRecords), with no lane to wake
// and no refresher: an issue of another project reads as no issue. A reader outside the daemon that
// must judge as the daemon does reads through it: the census's base judge (CensusRead.Engine), so a
// branch of another project's issue is no issue's branch there either.
func ProjectRecords(project string) record.Store {
	return projectRecords{Store: record.NewStore(), project: project}
}

func (s projectRecords) PutStanding(ctx context.Context, tx pgx.Tx, issue record.Issue, stands record.PhaseCopy) error {
	_, err := s.PutStandingNotingGatewayClass(ctx, tx, issue, stands)
	return err
}

// PutStandingNotingGatewayClass writes issue through the records it wraps and, once tx commits,
// wakes the lane of the gateway_class row the write queued, where it queued one, and asks for a
// read of the live records. PutStanding writes through it, so a caller of either method runs both.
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

// CorrectIssueRepository asks for the read only where it moved the record: the read is what takes
// the repository the issue left out of the cache set and the live set once no other live record
// names it. The follow after a boot moves records with this write alone, so without this the
// repository left would stay cached, and read again by the refresher, until some other write
// asked.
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

// Issue is the record of key where it is a record of the daemon's project, and nil otherwise.
func (s projectRecords) Issue(ctx context.Context, tx pgx.Tx, key string) (*record.Issue, error) {
	issue, err := s.Store.Issue(ctx, tx, key)
	if err != nil || issue == nil || !s.owns(*issue) {
		return nil, err
	}
	return issue, nil
}

func (s projectRecords) Issues(ctx context.Context, tx pgx.Tx) ([]record.Issue, error) {
	all, err := s.Store.Issues(ctx, tx)
	if err != nil {
		return nil, err
	}
	return s.own(all), nil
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

// GiveUpGoneKeptReview gives up a kept review GitHub reports gone (record.Store's) and, where a
// notice counted the give-up, wakes the project's controller-notice lane once the recording
// commits, as a consumer's give-up wakes it (intake's wakeOnGiveUps, ConsumerSpec.WakeOutbox,
// which is the same wake): the notice is a row the recording wrote, and without the wake it would
// wait for the lane's sweep, every outboxLease.
func (s projectRecords) GiveUpGoneKeptReview(ctx context.Context, tx pgx.Tx, id int64, lastError string, now time.Time) (record.IntakeFailure, bool, error) {
	given, ok, err := s.Store.GiveUpGoneKeptReview(ctx, tx, id, lastError, now)
	if err == nil && ok && given.NoticeID != 0 {
		s.wakeOnCommit(ctx, record.OutboxRow{Kind: record.OutboxKindControllerNotice, Issue: s.project})
	}
	return given, ok, err
}

// EnqueueStart wakes the row's lane as Enqueue does: a phase worker's start is written through
// this statement since the start became a row of its own (workflow.StartOrOwe,
// record.Store.EnqueueStart), so without the wake here the worker whose phase has just been
// handed its work would wait for the lane's next sweep, up to one outbox lease after its
// transition committed.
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

// NameUndeliveredHookPrompt refuses a key of another project and wakes the lane of the message row
// it opens as Enqueue does. A prompt it names in a message already open writes no new row, and that
// row's lane already waits for it.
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

// EnqueueID wakes the row's lane as Enqueue does: a start or catch-up naming kept decisions is
// written with its id (workflow.EnqueueNaming), so the row it claims them for waits for no sweep.
//
// Unlike the other writes, it refuses a row keyed by another project's issue with an error
// (claim.ErrKeyOfAnotherProject), as the store's insertOutboxRow does: every caller names the row
// by the id it answers — the decisions a start claims (ClaimKeptDecisions), the claims a re-held
// catch-up takes over (MoveKeptClaims), the start a pause's stop released — and an id of no row
// would name nothing, so the caller's transaction rolls back instead.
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

// DropOutboxRow wakes the deleted row's lane as ExpediteOutbox does for a row made due. A lane
// waiting on a held row's future timer must observe the empty queue and stop its timer.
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

// EnqueueDesignGates wakes the issue's board lane as Enqueue does. The enqueue writes its row
// with a statement of its own rather than through Enqueue (record.Postgres.EnqueueDesignGates),
// so this is the one place that can tell the lane a gate change left a publication due.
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

// EnqueueGatedSteps's row is keyed by the bare project key, not by an issue
// (record.Postgres.EnqueueGatedSteps), so that key is the one the rule reads.
func (s projectRecords) EnqueueGatedSteps(ctx context.Context, tx pgx.Tx, publish record.GatedStepsPublish, nextAt time.Time) error {
	if !s.ownsKey(record.OutboxKindGatedStepsPublish, publish.Project) {
		return nil
	}
	return s.Store.EnqueueGatedSteps(ctx, tx, publish, nextAt)
}

// EnqueueProjectController queues a publication by its bare project key
// and wakes the board lane on commit.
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

func (s projectRecords) DropSetBacksOver(ctx context.Context, tx pgx.Tx, issue, status string) error {
	if !s.ownsKey(record.OutboxKindDispatchStatus, issue) {
		return nil
	}
	return s.Store.DropSetBacksOver(ctx, tx, issue, status)
}

// ClearGeneration deletes the facts of the issue's generation and answers the issues whose gates
// it emptied, whose publication its caller queues (record.Postgres.clearGates), so a clear of
// another project's issue is refused whole, emptying nothing and answering no issue: the facts it
// would delete are that project's daemon's.
func (s projectRecords) ClearGeneration(ctx context.Context, tx pgx.Tx, issue record.Issue, forget record.KeptForget) ([]string, error) {
	if !s.ownsKey(record.OutboxKindDesignGatesPublish, issue.Key) {
		return nil, nil
	}
	return s.Store.ClearGeneration(ctx, tx, issue, forget)
}

// ClearTreeGeneration is ClearGeneration for every issue of tree, each of which is of tree's
// project: a record takes its root's project when the workflow writes it.
func (s projectRecords) ClearTreeGeneration(ctx context.Context, tx pgx.Tx, tree string, generation uint64, forget record.KeptForget) ([]string, error) {
	if !s.ownsKey(record.OutboxKindDesignGatesPublish, tree) {
		return nil, nil
	}
	return s.Store.ClearTreeGeneration(ctx, tx, tree, generation, forget)
}

// PutSlot grants the slot and then wakes the issue's lifecycle lane once the transaction
// commits. A grant writes a slots row and no outbox row, so nothing would otherwise tell the
// lane that anything changed — and the thing the grant releases is an outbox row: the worker
// start the transition left unclaimable until the issue held a slot
// (record.SuperviseRequest.NeedsSlot). Without this wake that task would sit until the lane's
// next sweep, up to one outbox lease behind the grant. The wake belongs here rather than in
// record.Store for the same reason every other wake does: the store is the daemon's
// transactional record and knows nothing of the lanes that run beside it.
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
