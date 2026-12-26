package daemon

import (
	"context"
	"errors"
	"fmt"
	"slices"
	"strings"
	"time"

	"github.com/jackc/pgx/v5"

	"github.com/sjawhar/legion/daemon/internal/claim"
	"github.com/sjawhar/legion/daemon/internal/platform/pg"
	"github.com/sjawhar/legion/daemon/internal/record"
	"github.com/sjawhar/legion/daemon/internal/store"
	"github.com/sjawhar/legion/daemon/internal/store/storetext"
	"github.com/sjawhar/legion/daemon/internal/supervise"
	"github.com/sjawhar/legion/daemon/internal/workflow"
)

func refreshHoldEventID(token claim.Token, generation uint64, since time.Time) string {
	return fmt.Sprintf("refresh-hold:%s:%d:%d", token, generation, since.UnixNano())
}

func refreshHoldTaskEventID(token claim.Token, generation uint64, since time.Time, delivery string) string {
	return fmt.Sprintf("refresh-hold:%s:%d:%d:%s", token, generation, since.UnixNano(), delivery)
}

func (s *supervision) refreshHeld(ctx context.Context, c supervise.Claim, held supervise.RefreshHeld) {
	s.refreshHeldAt(ctx, c, held, s.plan.clock.Now())
}

func (s *supervision) refreshHeldAt(ctx context.Context, c supervise.Claim, held supervise.RefreshHeld, now time.Time) {
	if held.Hold == supervise.HoldNone {
		return
	}
	queue := s.plan.enqueueDecided
	if queue == nil {
		s.logHeldRefresh(ctx, c, held, now)
		return
	}
	key, elsewhere := c.Issue, !claim.KeyOfProject(s.cfg.Project, c.Issue)
	if elsewhere {
		key = s.cfg.Project
	}
	var told store.StaleRefreshHold
	queued, err := queue(ctx, key, func(ctx context.Context, tx pgx.Tx, records record.Store) (record.OutboxPayload, error) {
		owed, err := s.heldRefreshOwed(ctx, tx, records, c, held, now, func(ctx context.Context, tx pgx.Tx) ([]string, error) {
			if elsewhere {
				return heldOperatorActs(c.Token, claim.IsTreeArchitect(c.Role, c.Issue, c.Tree)), nil
			}
			personKeeps, err := s.plan.leaveKeeps(ctx, tx, c.Token, false)
			if err != nil {
				return nil, fmt.Errorf("read whether a person's move of %s to backlog keeps %s: %w", c.Issue, c.Token, err)
			}
			controllerKeeps, err := s.plan.leaveKeeps(ctx, tx, c.Token, true)
			if err != nil {
				return nil, fmt.Errorf("read whether the controller's move of %s to backlog keeps %s: %w", c.Issue, c.Token, err)
			}
			return heldRefreshActions(c, personKeeps, controllerKeeps), nil
		})
		if err != nil || owed == nil {
			return nil, err
		}
		named, err := c.Token.NamedForRole(s.plan.project, c.Issue, c.Role)
		if err != nil {
			return nil, err
		}
		if fresh, err := owed.mark(ctx, tx, records, now); err != nil || !fresh {
			return nil, err
		}
		since := owed.hold.HeldSince
		var payload record.OutboxPayload = record.ControllerNotice{Kind: record.RefreshHeldAlertNotice, Role: c.Role, Claim: named,
			HeldIssue: c.Issue, HeldSince: &since, Reason: owed.telling.reason()}
		if !elsewhere {
			notice := record.Notice{Kind: record.RefreshHeldNotice, Role: c.Role, Claim: named, HeldSince: &since, Reason: owed.telling.reason()}
			if task := owed.telling.task; task != nil {
				notice.Phase = task.Phase
			} else if c.Pending != nil {
				notice.Phase = c.Pending.Phase
			}
			payload = notice
		}
		told = owed.hold
		return payload, nil
	})
	if err != nil {
		if !errors.Is(ctx.Err(), context.Canceled) {
			s.log.Warn(heldRefreshWarnLine, "claim", c.Token, "generation", held.Generation, "hold", held.Hold, "error", err)
		}
		return
	}
	if !queued {
		return
	}
	line := "supervise: a held stale-plugin refresh has passed its limit; its owner is told"
	if elsewhere {
		line = "supervise: a held stale-plugin refresh on another project's issue has passed its limit; the alert route is told"
	}
	s.log.Info(line, "claim", c.Token, "issue", c.Issue, "generation", held.Generation, "hold", held.Hold, "heldSince", told.HeldSince,
		"limit", s.cfg.WorkerBackground)
}

type heldOwed struct {
	hold    store.StaleRefreshHold
	eventID string
	covers  []string
	telling heldTelling
}

func (s *supervision) heldRefreshOwed(ctx context.Context, tx pgx.Tx, records record.Store, c supervise.Claim, held supervise.RefreshHeld,
	now time.Time, acts func(context.Context, pgx.Tx) ([]string, error)) (*heldOwed, error) {
	hold, err := store.StartStaleRefreshHold(ctx, tx, c.Token, held.Generation, now)
	if err != nil {
		return nil, err
	}
	limit := s.cfg.WorkerBackground
	eventID, covers, task := heldRefreshDue(c, hold, limit, now)
	if eventID == "" {
		return nil, nil
	}
	if !hold.ToldAt.IsZero() {
		named, err := records.Processed(ctx, tx, terminalSource, eventID)
		if err != nil || named {
			return nil, err
		}
	}
	actions, err := acts(ctx, tx)
	if err != nil {
		return nil, err
	}
	report, reported, readErr := launchReport(ctx, tx, c.Token, held.Generation)
	return &heldOwed{hold: hold, eventID: eventID, covers: covers, telling: heldTelling{role: c.Role, issue: c.Issue, since: hold.HeldSince,
		limit: limit, hold: held.Hold, holdErr: held.ReadErr, report: report, reported: reported, reportErr: readErr, task: task,
		actions: actions}}, nil
}

func (o *heldOwed) mark(ctx context.Context, tx pgx.Tx, records record.Store, now time.Time) (bool, error) {
	fresh, err := records.MarkProcessed(ctx, tx, terminalSource, o.eventID)
	if err != nil || !fresh {
		return false, err
	}
	for _, covered := range o.covers {
		if _, err := records.MarkProcessed(ctx, tx, terminalSource, covered); err != nil {
			return false, fmt.Errorf("mark %s covered by %s: %w", covered, o.eventID, err)
		}
	}
	if o.hold.ToldAt.IsZero() {
		if err := store.MarkStaleRefreshHoldTold(ctx, tx, o.hold.Token, o.hold.Generation, now); err != nil {
			return false, err
		}
	}
	return true, nil
}

const heldRefreshOperatorLine = "supervise: a held stale-plugin refresh has passed its limit; the daemon has no workflow, so this line is the telling to the operator"

func (s *supervision) logHeldRefresh(ctx context.Context, c supervise.Claim, held supervise.RefreshHeld, now time.Time) {
	if s.supervisor == nil || s.supervisor.store == nil {
		return
	}
	records := record.NewStore()
	if err := store.Transact(ctx, s.supervisor.store.Pool(), func(ctx context.Context, tx pgx.Tx) error {
		owed, err := s.heldRefreshOwed(ctx, tx, records, c, held, now, func(context.Context, pgx.Tx) ([]string, error) {
			return heldOperatorActs(c.Token, claim.IsTreeArchitect(c.Role, c.Issue, c.Tree)), nil
		})
		if err != nil || owed == nil {
			return err
		}
		if fresh, err := owed.mark(ctx, tx, records, now); err != nil || !fresh {
			return err
		}
		fields := []any{"claim", c.Token, "issue", c.Issue, "role", c.Role, "generation", held.Generation, "hold", held.Hold,
			"heldSince", owed.hold.HeldSince, "limit", owed.telling.limit}
		if task := owed.telling.task; task != nil {
			fields = append(fields, "task", task.ID, "phase", task.Phase)
		}
		fields = append(fields, "telling", owed.telling.reason())
		pg.OnCommit(ctx, func() { s.log.Warn(heldRefreshOperatorLine, fields...) })
		return nil
	}); err != nil && !errors.Is(ctx.Err(), context.Canceled) {
		s.log.Warn(heldRefreshWarnLine, "claim", c.Token, "generation", held.Generation, "hold", held.Hold, "error", err)
	}
}

const heldRefreshWarnLine = "supervise: the telling of a held stale-plugin refresh could not be written; nothing was told, and the next decision or sweep tries again"

func (s *supervision) tellHeldRefreshes(ctx context.Context, claims []supervise.Claim) {
	if s.plan.enqueueDecided == nil && (s.supervisor == nil || s.supervisor.store == nil) {
		return
	}
	for _, row := range claims {
		if ctx.Err() != nil {
			return
		}
		m, supervised := s.supervisor.Machine(row.Token)
		if !supervised {
			continue
		}
		now := s.plan.clock.Now()
		view := m.View()
		if view.RefreshHold == supervise.HoldNone {
			continue
		}
		c := view.Claim
		if !s.laneTakes(c) {
			continue
		}
		s.refreshHeldAt(ctx, c, supervise.RefreshHeld{Hold: view.RefreshHold, Generation: view.RefreshHoldGeneration}, now)
	}
}

func heldRefreshDue(c supervise.Claim, hold store.StaleRefreshHold, limit time.Duration, now time.Time) (string, []string, *supervise.Delivery) {
	task := waitingTask(c)
	if hold.ToldAt.IsZero() {
		if !workflow.PastBound(hold.HeldSince, limit, now) {
			return "", nil, nil
		}
		var covers []string
		if task != nil {
			covers = []string{refreshHoldTaskEventID(c.Token, hold.Generation, hold.HeldSince, task.ID)}
		}
		return refreshHoldEventID(c.Token, hold.Generation, hold.HeldSince), covers, task
	}
	if task == nil || !workflow.PastBound(task.QueuedAt, limit, now) {
		return "", nil, nil
	}
	return refreshHoldTaskEventID(c.Token, hold.Generation, hold.HeldSince, task.ID), nil, task
}

func waitingTask(c supervise.Claim) *supervise.Delivery {
	if c.Pending == nil || !c.Pending.ConfirmedAt.IsZero() {
		return nil
	}
	return c.Pending
}

func launchReport(ctx context.Context, tx pgx.Tx, token claim.Token, generation uint64) (supervise.ActivityReport, bool, error) {
	read, err := tx.Begin(ctx)
	if err != nil {
		return supervise.ActivityReport{}, false, err
	}
	report, held, err := store.ClaimActivityTx(ctx, read, token, generation)
	if err != nil {
		if undone := read.Rollback(ctx); undone != nil {
			return supervise.ActivityReport{}, false, errors.Join(err, undone)
		}
		return supervise.ActivityReport{}, false, err
	}
	if err := read.Commit(ctx); err != nil {
		return supervise.ActivityReport{}, false, err
	}
	return report, held, nil
}

const (
	heldActEnd             = "let the work end in the session of the role"
	heldActStop            = "ask the controller to stop the role (in a turn, the stop ends the turn)"
	heldActFresh           = "ask the controller to start a fresh session of the role (only when the role is not in a turn)"
	heldActLeave           = "move the issue to backlog or icebox, or ask the controller to do it (in a turn, the move ends the turn)"
	heldActControllerLeave = "ask the controller to move the issue to backlog or icebox (in a turn, the move ends the turn)"
)

func heldRefreshActions(c supervise.Claim, personKeeps, controllerKeeps bool) []string {
	actions := []string{heldActEnd}
	if !claim.IsTreeArchitect(c.Role, c.Issue, c.Tree) {
		actions = append(actions, heldActStop)
	}
	actions = append(actions, heldActFresh)
	if !personKeeps {
		actions = append(actions, heldActLeave)
	} else if !controllerKeeps {
		actions = append(actions, heldActControllerLeave)
	}
	return actions
}

func heldOperatorActs(held claim.Token, root bool) []string {
	acts := []string{fmt.Sprintf("run `legion claims retry --fresh-session --claim %s` (only when the role is not in a turn)", held)}
	if !root {
		acts = append(acts, fmt.Sprintf("run `legion claims stop --claim %s`, then run `legion claims retry --claim %s`", held, held))
	}
	return acts
}

type heldTelling struct {
	role      claim.Role
	issue     string
	since     time.Time
	limit     time.Duration
	hold      supervise.RefreshHold
	holdErr   error
	report    supervise.ActivityReport
	reported  bool
	reportErr error
	task      *supervise.Delivery
	actions   []string
}

func (t heldTelling) reason() string {
	return strings.Join([]string{
		fmt.Sprintf("The plugin refresh of %s on %s is held since %s.", t.role, t.issue, t.since.UTC().Format(time.RFC3339)),
		fmt.Sprintf("The limit is %s.", t.limit),
		t.holdReason(),
		t.lastReport(),
		t.waiting(),
		"The hold continues and the work continues.",
		"To end the hold, do one of these: " + strings.Join(t.actions, "; ") + ".",
		"Read the state of the role before you do an action, because the hold can end before you get this notice.",
	}, " ")
}

func (t heldTelling) holdReason() string {
	switch t.hold {
	case supervise.HoldTurn:
		return "Reason: the role is in a turn."
	case supervise.HoldBackground:
		return "Reason: the process reported that its background work runs."
	case supervise.HoldUnreported:
		return "Reason: the daemon holds no accepted report of the process's work since its last turn started: the process sent none, or the daemon refused each report it sent (the daemon's `api: refused a session activity report` lines)."
	}
	if t.holdErr == nil {
		return "Reason: the daemon could not read the last report of the process."
	}
	return fmt.Sprintf("Reason: the daemon could not read the last report of the process: %s.", storetext.FarSideError(t.holdErr.Error()))
}

func (t heldTelling) lastReport() string {
	switch {
	case t.reportErr != nil:
		return fmt.Sprintf("Last report: unread (%s).", storetext.FarSideError(t.reportErr.Error()))
	case !t.reported:
		return "Last report: none for this launch."
	case !t.report.Background:
		return fmt.Sprintf("Last report: %s, no background work runs.", t.report.At.UTC().Format(time.RFC3339))
	case len(t.report.Kinds) == 0:
		return fmt.Sprintf("Last report: %s, background work runs.", t.report.At.UTC().Format(time.RFC3339))
	}
	var kinds []string
	for _, kind := range t.report.Kinds {
		if !slices.Contains(kinds, kind) {
			kinds = append(kinds, kind)
		}
	}
	return fmt.Sprintf("Last report: %s, background work runs (%s).", t.report.At.UTC().Format(time.RFC3339), strings.Join(kinds, ", "))
}

func (t heldTelling) waiting() string {
	switch {
	case t.task == nil:
		return "No task waits for the refresh."
	case t.task.Phase == "":
		return fmt.Sprintf("Task %s waits for the refresh.", t.task.ID)
	}
	return fmt.Sprintf("Task %s (%s) waits for the refresh.", t.task.ID, t.task.Phase)
}
