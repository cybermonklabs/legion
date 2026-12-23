package workflow

import (
	"context"
	"time"

	"github.com/jackc/pgx/v5"

	"github.com/sjawhar/legion/daemon/internal/claim"
	"github.com/sjawhar/legion/daemon/internal/phase"
	"github.com/sjawhar/legion/daemon/internal/record"
	"github.com/sjawhar/legion/daemon/internal/supervise"
)

func ArchitectAtWork(ctx context.Context, tx pgx.Tx, store record.Store, root record.Issue, entry record.PhaseEntry,
	run record.RoleRun,
) (bool, error) {
	if !claim.IsTreeRoot(root.Key, root.Tree) {
		return false, nil
	}
	if root.Phase == phase.Admitted {
		return true, nil
	}
	if !root.CarriesRun() {
		return false, nil
	}
	if resumeOwed(root, entry, run) {
		return true, nil
	}
	handed, err := ArchitectCarried(ctx, tx, store, root)
	return handed != nil, err
}

func resumeOwed(root record.Issue, entry record.PhaseEntry, run record.RoleRun) bool {
	if !entry.Resumed || root.AwaitingPerson() {
		return false
	}
	return GivenEntry(run, claim.RoleArchitect) < entry.Entry
}

func ArchitectCarried(ctx context.Context, tx pgx.Tx, store record.Store, root record.Issue) (*record.HandedOverRoot, error) {
	handed, err := store.HandedOverRoot(ctx, tx, root.Key)
	if err != nil || handed == nil || handed.Generation != root.TreeRun() {
		return nil, err
	}
	return handed, nil
}

func ArchitectStartPending(root record.Issue, entry int64, run record.RoleRun) (string, bool) {
	if run.Claim == nil {
		if queuedStart(run) {
			return "has a start still queued", true
		}
		return "", false
	}
	if p := run.Claim.Pending; p != nil && p.Role == "" && p.SupersededBy(root.TreeRun(), entry) {
		held := *run.Claim
		held.Pending = nil
		run.Claim = &held
	}
	return owed(run)
}

type ArchitectRelaunch int

const (
	RelaunchNone ArchitectRelaunch = iota
	RelaunchFailing
	RelaunchNext
	// RelaunchOverdue still fences a second start, but no longer suppresses the stall.
	RelaunchOverdue
)

func ArchitectRelaunchOf(run record.RoleRun, root record.Issue, floor, now time.Time) ArchitectRelaunch {
	stop := actingStop(run, root)
	lastStart := lastStartRow(run)
	relaunch := RelaunchNone
	for _, queued := range run.Queued {
		if !startActs(queued, stop, "") || queued.Request.Tree != root.Tree || queued.Request.Generation != root.TreeRun() {
			continue
		}
		launch := queued.Request.RecheckFailedLaunch
		if launch != nil {
			if run.Claim == nil || run.Claim.State != supervise.StateFailed || run.Claim.Launch != *launch {
				continue
			}
		}
		if queued.Running {
			return RelaunchNext
		}
		failed := queued.ID <= lastStart
		if launch != nil {
			failed = !queued.AwaitsPod
		}
		if queued.Attempts > 0 && failed {
			relaunch = RelaunchFailing
			continue
		}
		if min(queued.Age, now.Sub(floor)) <= StrandedReleaseWake {
			return RelaunchNext
		}
		if relaunch == RelaunchNone {
			relaunch = RelaunchOverdue
		}
	}
	return relaunch
}

func (e *Engine) SendArchitectStart(ctx context.Context, tx pgx.Tx, root record.Issue, row record.PhaseRow) error {
	if row.EntryAwaiting != nil {
		return e.enqueue(ctx, tx, root.Key, record.SuperviseRequest{
			Op: "start", Tree: root.Tree, Role: claim.RoleArchitect, Generation: root.GenerationOf("start", claim.RoleArchitect), Awaiting: row.EntryAwaiting, Entry: row.Entry,
		})
	}
	task, kept, err := e.architectStartWork(ctx, tx, root)
	if err != nil {
		return err
	}
	return e.enqueueArchitectStart(ctx, tx, root, task, kept, row.Entry, false)
}

func (e *Engine) StartArchitect(ctx context.Context, tx pgx.Tx, root record.Issue) error {
	return e.startArchitect(ctx, tx, root, false)
}

func (e *Engine) StartPromotedArchitect(ctx context.Context, tx pgx.Tx, root record.Issue) error {
	return e.startArchitect(ctx, tx, root, true)
}

func (e *Engine) startArchitect(ctx context.Context, tx pgx.Tx, root record.Issue, promoted bool) error {
	if record.OnNextChange(root) {
		stands, err := e.architectWorkStands(ctx, tx, root)
		if err != nil {
			return err
		}
		if stands {
			return e.enqueueArchitectStart(ctx, tx, root, "", nil, 0, promoted)
		}
	}
	task, kept, err := e.architectStartWork(ctx, tx, root)
	if err != nil {
		return err
	}
	var entry int64
	if task != "" {
		if entry, err = e.EnterArchitect(ctx, tx, root, task, nil); err != nil {
			return err
		}
	}
	return e.enqueueArchitectStart(ctx, tx, root, task, kept, entry, promoted)
}

func (e *Engine) architectWorkStands(ctx context.Context, tx pgx.Tx, root record.Issue) (bool, error) {
	rows, err := e.store.Phases(ctx, tx, root.Key)
	if err != nil {
		return false, err
	}
	row := record.ArchitectRow(rows)
	if row.Entry == 0 {
		return false, nil
	}
	project, err := claim.ProjectToken(root.Project)
	if err != nil {
		return false, err
	}
	token, err := claim.NewToken(project, root.Key, claim.RoleArchitect)
	if err != nil {
		return false, err
	}
	run, err := e.store.RoleRun(ctx, tx, token, root, claim.RoleArchitect)
	if err != nil {
		return false, err
	}
	return GivenEntry(run, claim.RoleArchitect) < row.Entry, nil
}

func (e *Engine) architectStartWork(ctx context.Context, tx pgx.Tx, root record.Issue) (string, *record.KeptDecisions, error) {
	decided, kept, err := e.ParkedDecisionTask(ctx, tx, root)
	if err != nil {
		return "", nil, err
	}
	start, err := ArchitectStartOf(ctx, tx, e.store, e.cfg.RepositoryRenames, e.cfg.Steps, root)
	if err != nil {
		return "", nil, err
	}
	start.Decided = decided
	return ArchitectStartTask(start), kept, nil
}

func (e *Engine) enqueueArchitectStart(ctx context.Context, tx pgx.Tx, root record.Issue, task string,
	kept *record.KeptDecisions, entry int64, promoted bool,
) error {
	var readmission *record.Readmission
	if promoted {
		readmission = root.Readmitted()
	}
	return e.EnqueueNaming(ctx, tx, root.Key, root.Tree, record.SuperviseRequest{Op: "start", Tree: root.Tree,
		Role: claim.RoleArchitect, Generation: root.GenerationOf("start", claim.RoleArchitect), Task: task, Entry: entry, Kept: kept,
		Readmission: readmission}, kept, e.now())
}
