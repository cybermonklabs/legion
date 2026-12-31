package daemon

import (
	"context"
	"errors"
	"fmt"
	"log/slog"
	"time"

	"github.com/jackc/pgx/v5"

	"github.com/sjawhar/legion/daemon/internal/claim"
	"github.com/sjawhar/legion/daemon/internal/config"
	"github.com/sjawhar/legion/daemon/internal/intake"
	"github.com/sjawhar/legion/daemon/internal/pause"
	"github.com/sjawhar/legion/daemon/internal/platform/pg"
	"github.com/sjawhar/legion/daemon/internal/record"
	"github.com/sjawhar/legion/daemon/internal/store"
	"github.com/sjawhar/legion/daemon/internal/supervise"
)

type projectPause struct {
	service    *pause.Service
	store      *store.Store
	project    string
	now        func() time.Time
	log        *slog.Logger
	workflow   *workflowRuntime
	supervisor *supervisor
}

func newProjectPause(cfg config.Config, st *store.Store, w *workflowRuntime, clock supervise.Clock, log *slog.Logger, flag *pauseFlag) (*projectPause, error) {
	p := &projectPause{store: st, project: cfg.Project, now: clock.Now, log: log, workflow: w}
	var err error
	if p.service, err = pause.New(pause.Options{Store: st, Records: record.NewStore(), Project: cfg.Project,
		Effects: p, Log: log, Now: clock.Now}); err != nil {
		return nil, err
	}
	if flag != nil {
		flag.service = p.service
	}
	return p, nil
}

type pauseFlag struct {
	service *pause.Service
}

func (f *pauseFlag) paused() bool {
	if f.service == nil {
		return false
	}
	_, paused := f.service.Paused()
	return paused
}

func (p *projectPause) Paused(ctx context.Context, held store.Pause, asked []store.PauseStopClaim) {
	if len(asked) == 0 {
		return
	}
	named := make(map[claim.Token]bool, len(asked))
	lanes := map[string]bool{}
	for _, stop := range asked {
		named[stop.Claim], lanes[pause.StopKey(held, stop.Issue)] = true, true
	}
	var missed []store.PauseStopClaim
	for _, m := range p.supervisor.supervised() {
		c := m.Published()
		if named[c.Token] || !pausable(c, held) {
			continue
		}
		missed = append(missed, pauseStopClaimOf(c))
	}
	if len(missed) > 0 {
		if err := store.Transact(ctx, p.store.Pool(), func(ctx context.Context, tx pgx.Tx) error {
			caught, err := p.store.AskPauseStops(ctx, held.ID, missed, p.now().UTC(), pause.StopRow)
			if err != nil || len(caught) == 0 {
				return err
			}
			pg.OnCommit(ctx, func() {
				p.log.Info("pause: the catch-up asked the stop of live roles the pause's transaction did not name",
					"pause", held.ID, "claims", stopTokens(caught))
				for _, stop := range caught {
					p.workflow.wakeOutbox(pause.StopKey(held, stop.Issue), record.OutboxKindSupervise)
				}
			})
			return nil
		}); err != nil {
			p.log.Error("pause: could not ask the stop of the live roles the pause's transaction did not name; the gate holds their launches, and the next boot asks them",
				"pause", held.ID, "claims", stopTokens(missed), "error", err)
		}
	}
	for key := range lanes {
		p.workflow.wakeOutbox(key, record.OutboxKindSupervise)
	}
}

func (p *projectPause) Resumed(ctx context.Context, ended store.Pause, owed []store.PauseLaunch) {
	for _, m := range p.supervisor.supervised() {
		token := m.Published().Token
		p.supervisor.post(token, supervise.ResumePause{Claim: token, Pause: ended.ID})
	}
	p.launchOwedWithNoStartRow(ended, owed)
	p.applyResumePass(ctx, ended, fmt.Sprintf("project-resumed:%s:%d", p.project, ended.ID))
	if r := p.workflow.outboxWake.Load(); r != nil {
		r.wakeUnfinished(ctx)
	}
	if p.workflow.taskIssues != nil {
		p.workflow.taskIssues.requestRoster()
	}
}

func (p *projectPause) launchOwedWithNoStartRow(ended store.Pause, owed []store.PauseLaunch) {
	for _, launch := range owed {
		if launch.Recorded {
			continue
		}
		p.supervisor.post(launch.Claim, supervise.RequestSpawn{
			Claim: launch.Claim, Unfinished: true, UnfinishedGeneration: new(launch.ClaimGeneration),
		})
		p.log.Info("pause: the resume asks the launch its pause owes a worker whose issue has no record a start row could carry",
			"pause", ended.ID, "claim", string(launch.Claim), "issue", launch.Issue)
	}
}

func (p *projectPause) pauseStands(ctx context.Context, pauseID int64) error {
	held, err := p.store.PauseByID(ctx, pauseID)
	if err != nil {
		return err
	}
	if held.Ended() {
		return fmt.Errorf("pause %d: %w", pauseID, supervise.ErrPauseEnded)
	}
	return nil
}

func (p *projectPause) launchOwed(ctx context.Context, c supervise.Claim, pauseID int64, write func(context.Context) error) error {
	return store.TransactKept(ctx, p.store.Pool(), "write a claim and the launch a pause owes it", func(ctx context.Context, tx pgx.Tx) error {
		held, err := store.LockPauseTx(ctx, tx, pauseID)
		if err != nil {
			return err
		}
		stop := pauseStopClaimOf(c)
		added, err := store.OwePauseLaunchTx(ctx, tx, held, stop, p.now().UTC())
		if err != nil {
			return err
		}
		if held.Ended() && !added {
			return store.ReplayPauseStopWrite(ctx, stop, write)
		}
		if err := write(ctx); err != nil || !held.Ended() {
			return err
		}
		late, err := store.QueueLatePauseLaunchTx(ctx, tx, held, c.Token, pause.OwedStartRow, p.now().UTC())
		if err != nil || late == nil {
			return err
		}
		pg.OnCommit(ctx, func() {
			if late.Recorded {
				p.workflow.wakeOutbox(late.Issue, record.OutboxKindSupervise)
			} else {
				p.launchOwedWithNoStartRow(held, []store.PauseLaunch{*late})
			}
		})
		return nil
	})
}

func (p *projectPause) applyResumePass(ctx context.Context, ended store.Pause, eventID string) {
	w := p.workflow
	if _, err := intake.ApplyFact(ctx, w.pool, "pause", eventID, intake.ProjectResumed{Pause: ended.ID}, w.handlers...); err != nil {
		p.log.Error("pause: the resume's fact failed; the next admission pass promotes the line",
			"pause", ended.ID, "error", err)
	}
}

func (p *projectPause) askBootStops(ctx context.Context, open store.Pause, claimCall func(context.Context, string) (context.Context, context.CancelFunc)) error {
	at := p.now().UTC()
	expediting, endExpediting := claimCall(ctx, expeditePauseStopsCall)
	defer endExpediting()
	return store.Transact(expediting, p.store.Pool(), func(ctx context.Context, tx pgx.Tx) error {
		again, err := p.store.ExpeditePauseStops(ctx, open.ID, at)
		if err != nil || again == 0 {
			return err
		}
		pg.OnCommit(ctx, func() {
			p.log.Info("pause: the boot asks again, at once, the stops the project's pause still waits on", "pause", open.ID, "stops", again)
		})
		return nil
	})
}

func pausable(c supervise.Claim, held store.Pause) bool {
	return !c.Gone() && !c.ProjectReleased() && (held.HoldsController() || !claim.IsController(c.Role, c.Issue, c.Tree))
}

func stopTokens(stops []store.PauseStopClaim) []string {
	tokens := make([]string, len(stops))
	for i, stop := range stops {
		tokens[i] = string(stop.Claim)
	}
	return tokens
}

func pauseStopClaimOf(c supervise.Claim) store.PauseStopClaim {
	return store.PauseStopClaim{Claim: c.Token, Tree: c.Tree, Issue: c.Issue, Role: c.Role, Generation: c.Generation}
}

func (r *outbox) pauseStop(ctx context.Context, row record.OutboxRow, payload record.SuperviseRequest) error {
	if r.trees == nil {
		return errors.New("pause stop executor has no store")
	}
	issue := payload.ClaimIssue(row.Issue)
	held, err := r.trees.PauseByID(ctx, payload.Pause)
	if err != nil {
		return err
	}
	if held.Ended() {
		r.pauseStopEnded(row, issue, payload.Role, held.ID)
		return nil
	}
	token := claim.ControllerToken(r.project)
	if payload.Role != claim.RoleController {
		if token, err = payload.ClaimOf(r.project, issue); err != nil {
			return fmt.Errorf("derive claim for outbox row %d: %w", row.ID, err)
		}
	}
	return r.endPauseStop(ctx, row, issue, held, token, store.PauseStopCancelled, "project pause holds new work while running roles continue")
}

func (r *outbox) pauseStopEnded(row record.OutboxRow, issue string, role claim.Role, pause int64) {
	r.log.Info("outbox pause stop finished without acting: its pause has ended", "row", row.ID, "issue", issue,
		"role", role, "pause", pause)
}

func (r *outbox) endPauseStop(ctx context.Context, row record.OutboxRow, issue string, held store.Pause, token claim.Token, end store.PauseStopEnd, why string) error {
	return store.Transact(ctx, r.trees.Pool(), func(ctx context.Context, tx pgx.Tx) error {
		ended, err := r.trees.EndPauseStop(ctx, held.ID, token, end, r.now().UTC())
		if err != nil || !ended {
			return err
		}
		pg.OnCommit(ctx, func() {
			r.log.Info("outbox pause stop ended its stop row", "row", row.ID, "issue", issue, "claim", string(token),
				"pause", held.ID, "end", string(end), "why", why)
		})
		return nil
	})
}
