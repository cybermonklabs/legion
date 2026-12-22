package daemon

import (
	"context"
	"fmt"
	"log/slog"
	goruntime "runtime"
	"time"

	"github.com/jackc/pgx/v5"
	"github.com/sjawhar/legion/daemon/internal/claim"
	"github.com/sjawhar/legion/daemon/internal/intake"
	"github.com/sjawhar/legion/daemon/internal/platform/pg"
	"github.com/sjawhar/legion/daemon/internal/record"
	"github.com/sjawhar/legion/daemon/internal/store"
)

// projectRecords scopes the shared daemon database to the daemon's configured project without
// widening record.Store's fixed transaction interface; the workflow, its admission and its
// blockers mirror, the outbox, the API's routes, the project's pause and the state route read the
// store through it.
//
// Its rule is that a record of another project is no record of this daemon's (owns). The issues
// table holds the records of every project on the database, each under its project
// (record.Issue.Project, the Dispatch key, which is project's spelling too), and a record is read
// by key alone (record.Postgres.Issue), or by tree alone (TreeIssues), so a claim of another
// project's issue, which the operator's spawn makes under this daemon's own token, would find the
// record that project's daemon keeps of the issue. A row built from that record would be keyed by
// an issue whose rows the other project's daemon runs, against its own claims, and this daemon's
// outbox never does (record's DueRows reads the rows of its own project's keys); and a drop or a
// write it led to would change that daemon's rows. So each read here that returns issue records
// and names no project answers this project's alone: Issue answers no record, and no error, for
// a record of another project, and TreeIssues, Issues and QueuedRootsUnder leave such records
// out. Every read that starts from them is within this filtered set, and so is every path of a
// claim through the workflow: a claim of another project's issue reads no record at all, as a
// claim of an issue nobody records reads none. The reads that name a project (LiveIssues,
// IssuesOf, AncestorsOf, SlottedIssues, UnfilledIssues, UnnamedIssues) are scoped by their own
// SQL to the project their caller names, which every caller names as this one.
//
// Slots are not filtered here: a slot's index is unique across every project's slots, so
// admission chooses the next one over all of them and counts only its own against its cap
// (record.OwnSlots). The outbox's claim is scoped in its SQL instead, because the lease it takes
// is itself the damage.
//
// Its writes take the same rule from the other side: no row is written into the outbox keyed by
// another project's issue (ownsKey, claim.KeyOfProject). Every write of record.Store that inserts,
// upserts, expedites or deletes outbox rows by a key — Enqueue, EnqueueID, EnqueueStart,
// NameUndeliveredHookPrompt, CollectProviderError, ExpediteOutbox, EnqueueDesignGates,
// EnqueueGatedSteps, EnqueueProjectController, DropCatchUps, DropUnfencedCheckWakes,
// DropStatusWrites and DropSetBacksOver — refuses a key of another project. EnqueueID refuses it
// with claim.ErrKeyOfAnotherProject. ClearGeneration and
// ClearTreeGeneration refuse one too: they write no outbox row, since their caller queues the
// publication of the gates they empty (workflow's Engine.ClearGeneration, through
// EnqueueDesignGates). The facts they delete belong to that project's daemon, as do the rows
// DropOutboxRows deletes by id, which only its caller's own write or read hands it. The state
// rows that internal/record and internal/store queue inside their own writes (package
// stateevent's comment names them) are not among those writes: each is keyed by the bare
// Dispatch project key of what its write names. The boot row, with the design-gate changes of the
// boot's reset, goes in through Enqueue (workflowRuntime.queueStateBoot), and their key is the
// project's own. The rest act on a row by its
// id under a lease this daemon holds of a row its own scope gave it (ClaimRow, RenewOutboxLease,
// FinishOutbox, FinishLeasedOutbox, RetryOutbox), and need no rule here.
//
// It is also where the outbox learns of its rows: every write that makes a row due — Enqueue,
// NameUndeliveredHookPrompt and CollectProviderError where each opens a row, and ExpediteOutbox —
// wakes the row's lane (outbox.wake) once the transaction has committed, through the transaction's
// commit hooks (pg.OnCommit), so no lane runs a row it cannot yet read, and no lane polls for one.
// A state row the store queues itself — the write of an issue, a slot, a design gate or the
// admission block that moved what the state lane carries (record.Postgres.PublishState lists
// them) — wakes the project's state lane the same way, through the call the store
// makes once it has queued the row (publishRecordStates). wake is nil where there is no workflow
// to wake, or where the writer wakes its own lanes once it commits: the API-only daemon, the state
// route's reads and the project's pause. A standing change wakes the gateway-class lane
// on commit only when it queued a gateway-class row.
//
// And it is where the refresher learns that the live records may have changed: each write that can
// add a record to the live set or take one out of it — PutStanding, which writes an issue's status
// and its phase copy; and ReleaseSlot, ReleaseSlotForWait and
// ReleaseTreeSlots, which take slots away, the tree's close and its root's re-admission among
// them — and each correction that moves a record onto another repository
// (CorrectIssueRepository, where it wrote the row), which changes the
// repository a live record names, asks for one read of the live records once its transaction
// commits (live, the workflow's wakeLive, which holds one request at most), so the repository
// caches and legion state follow the records without a timer. live is nil where no refresher
// runs.
//
// With publishGates, PutStanding also queues the issue's design-gate publication with its tree's
// evaluated gate (record.QueueGatePublication) when the record is new, moves to another tree or
// comes back from done, and a new root's publication for each unfinished member already recorded
// under it: the merge bot reads that verdict, and only a change of the rows or of the tree moves
// it. gateSteps is the deployment's gated steps that verdict is evaluated over.
//
// And it is where the supervisor learns that the over mark of an issue's claims moved: a
// PutStanding that moves the issue's status into or out of the statuses that take it out of the
// workflow for good (record.StandingWrite.OverMoved), whose own statement moves the mark, tells
// overMoved the issue and whether it left once its transaction commits (the workflow's
// overMoved, supervisor.overMoved). overMoved is nil where no supervisor runs.
type projectRecords struct {
	record.Store
	project      string
	wake         func(issue string, kind record.OutboxKind)
	live         func()
	overMoved    func(issue string, left bool)
	catchUps     *catchUpPacing
	gateSteps    []record.DesignStep
	publishGates bool
	// log says when a row was written outside a commit scope, and when a write of a row keyed by
	// another project's issue was refused; nil is the default logger.
	log *slog.Logger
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
// wakes the lane of the gateway_class row the write queued, where it queued one, tells the
// supervisor of a move of the over mark of the issue's claims, where the write moved it, and asks
// for a read of the live records. PutStanding writes through it, so a caller of either method runs
// all three.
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

// liveOnCommit asks for a read of the live records once the transaction that wrote one commits
// (pg.OnCommit), and at once for a write outside a commit scope, whose read then finds the
// write or a later one does.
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

// overMovedOnCommit tells overMoved issue, and whether it left the workflow for good, once the
// transaction whose write moved the over mark of its claims commits (pg.OnCommit), so the
// supervisor reads each mark as the store holds it; and at once for a write outside a commit
// scope. A transaction that rolls back tells nothing, since it moved nothing.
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

// own is every issue of all that the daemon's project owns (owns), in all's order.
func (s projectRecords) own(all []record.Issue) []record.Issue {
	issues := make([]record.Issue, 0, len(all))
	for _, issue := range all {
		if s.owns(issue) {
			issues = append(issues, issue)
		}
	}
	return issues
}

// owns is whether issue is a record of the daemon's project, the rule every read of issue records
// here applies (projectRecords).
func (s projectRecords) owns(issue record.Issue) bool {
	return issue.Project == s.project
}

// ownsKey is whether an outbox row of kind keyed key is the daemon's to write (claim.KeyOfProject),
// the rule every write of a row by key here applies (projectRecords). A write it refuses writes
// nothing and, but for EnqueueID, returns no error: the transaction the caller is in goes on, since
// a row the daemon would never run must not fail the caller's own work. The reads answer no record
// of another project's issue (Issue), so no row built from a record is keyed by one; and the rows
// supervision builds from a claim's issue with no record read, for its update rounds and its stall
// backstop, skip another project's issue before they reach here (workflowRuntime.enqueueOutbox),
// since a claim of one is the operator's ordinary spawn. So a refusal here happens only by a
// defect of the writer, and each is logged at Warn with the kind, the key and the project, so
// nothing is dropped in silence.
func (s projectRecords) ownsKey(kind record.OutboxKind, key string) bool {
	if claim.KeyOfProject(s.project, key) {
		return true
	}
	s.logger().Warn("outbox: refused a row keyed by another project's issue; only that project's daemon runs its rows",
		"kind", kind, "issue", key, "project", s.project)
	return false
}

// logger is log, or the default logger where it is nil.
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

// CollectProviderError refuses a key of another project and wakes the controller-notice lane of
// the notice it opens, as Enqueue does. A claim it names in a notice already open writes no new
// row, and that row's lane already waits for it.
func (s projectRecords) CollectProviderError(ctx context.Context, tx pgx.Tx, project, issue string, first record.ControllerNotice, now time.Time, window time.Duration) (bool, error) {
	if !s.ownsKey(record.OutboxKindControllerNotice, issue) {
		return false, nil
	}
	opened, err := s.Store.CollectProviderError(ctx, tx, project, issue, first, now, window)
	if err != nil {
		return false, err
	}
	if opened {
		s.wakeOnCommit(ctx, record.OutboxRow{Kind: record.OutboxKindControllerNotice, Issue: issue})
	}
	return opened, nil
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

// stateLane names the project's state lane to wakeOnCommit: every state row of the project
// carries the bare project key in its issue column, so that key and any state kind name the lane
// (publishRecordStates).
func (s projectRecords) stateLane() record.OutboxRow {
	return record.OutboxRow{Issue: s.project, Kind: record.OutboxKindStateChange}
}

// wakeOnCommit wakes the row's lane once the transaction that wrote it commits. A write made
// outside a commit scope (store.Transact) has no commit to wait for: its lane is woken at
// once, and the write is logged with its caller, since a lane woken before the row is visible
// finds nothing and the row then waits for the sweep — every transaction that writes a row is
// meant to be scoped, and one that is not is a bug to fix where the log names.
func (s projectRecords) wakeOnCommit(ctx context.Context, row record.OutboxRow) {
	if s.wake == nil {
		return
	}
	if pg.CommitScoped(ctx) {
		pg.OnCommit(ctx, func() { s.wake(row.Issue, row.Kind) })
		return
	}
	// Caller 2 is the caller of the method that wrote the row (Enqueue, ExpediteOutbox and the
	// rest), past this helper and the method; for a state row the record store queued, it is the
	// store's own line that called back once it had queued the row (publishRecordStates).
	_, file, line, _ := goruntime.Caller(2)
	s.logger().Error("outbox row written outside a commit scope; its lane is woken at once",
		"kind", row.Kind, "issue", row.Issue, "file", file, "line", line)
	s.wake(row.Issue, row.Kind)
}

// serializedTx runs write in one Transact under the lock every fact applies under
// (intake.SerializeFacts), so no fact applies with a copy of a record read before write wrote it
// or read it: the backfill's writes (fillRepositories, nameRepositories), the rename pass's
// (renamePass.write) and the refresher's read of the live records (refreshLive). write runs on the
// transaction's context, where its commit hooks register (pg.OnCommit). A lock not taken is the
// error what names, wrapping the lock's own.
func serializedTx(ctx context.Context, pool *store.Pool, what string, write func(ctx context.Context, tx pgx.Tx) error) error {
	return store.Transact(pg.InClass(ctx, pg.ClassFacts), pool, func(ctx context.Context, tx pgx.Tx) error {
		if err := intake.SerializeFacts(ctx, tx); err != nil {
			return fmt.Errorf("%s: %w", what, err)
		}
		return write(ctx, tx)
	})
}
