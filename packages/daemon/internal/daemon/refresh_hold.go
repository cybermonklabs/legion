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

// refreshHoldEventID is the once-only mark of the telling of the hold of token's launch generation
// that began at since (processed_events, under terminalSource), and refreshHoldTaskEventID the
// mark of a telling that names the task delivery: the launch's telling writes it for the task it
// names, and a later telling for a waiting task that no telling named. The start is in both:
// it never moves while its row stands (store.StartStaleRefreshHold), so a restart tells nothing
// twice, and a hold whose row the migration's way back deleted starts again with a start of its
// own at the roll forward, and is told again, though nothing deletes the marks.
func refreshHoldEventID(token claim.Token, generation uint64, since time.Time) string {
	return fmt.Sprintf("refresh-hold:%s:%d:%d", token, generation, since.UnixNano())
}

func refreshHoldTaskEventID(token claim.Token, generation uint64, since time.Time, delivery string) string {
	return fmt.Sprintf("refresh-hold:%s:%d:%d:%s", token, generation, since.UnixNano(), delivery)
}

// refreshHeld is the teller of a held stale-plugin refresh: each decision of a machine's
// replacement hold that holds the claim's automatic refresh (supervise.Deps.RefreshHeld), and each
// hold a machine publishes that the minute sweep finds (tellHeldRefreshes), with c the claim as
// the machine holds it and held the decision. It runs inside the machine's decision, under its
// lock, so it reads nothing of the machine: c and held are all it is given.
//
// The hold of one launch (c's token and held's generation) starts at the first decision that held
// it, which the store keeps (store.StartStaleRefreshHold, on the daemon's clock), so a turn, a
// change of the hold's class, a settled report between two holds and a restart all count from that
// start, and a relaunch starts a hold of its own. Once now is past that start by more than
// `worker_background_hours` (config.Config.WorkerBackground, workflow.PastBound, so at the limit
// itself nothing is told), the owner of c's issue is told once for the launch (heldRefreshDue), and
// once more for each task that waits for the refresh, has itself waited past the limit, and that no
// telling named. The telling is a refresh-held notice queued on c's issue, naming c's claim where
// it is not its role's own; the outbox routes it to the issue's owner (record.OwningArchitect), as
// it routes every notice, and writes it on the issue and alerts it where that owner does not take
// it (writeUnheardTelling). A role held on another project's issue (the operator's spawn) has no
// owner this daemon routes to and no issue it writes on, so its telling is a refresh-held-alert
// keyed by this daemon's project, naming the held issue, which the alert route delivers. Its acts
// are the operator's commands (heldOperatorActs), since its reader runs the daemon. The start, the
// decision, the once-only marks (of the launch, and of the task a telling names), the told mark and
// the telling are one transaction (enqueueOutboxOnceWith, markHeldTelling), so no restart and no
// second teller tells anyone twice. A deployment with no workflow has no outbox: its telling is a
// line of the daemon's log (logHeldRefresh).
//
// A store or record read or write that fails tells nothing and writes one Warn line, and the next
// decision or sweep tries again. The telling holds the refresh as it was: it changes no credit, no
// pacing, no task and no session.
func (s *supervision) refreshHeld(ctx context.Context, c supervise.Claim, held supervise.RefreshHeld) {
	s.refreshHeldAt(ctx, c, held, s.plan.clock.Now())
}

// refreshHeldAt is refreshHeld at now, the moment the telling counts from and its told mark keeps.
// A telling a waiting task owes past its own limit reads that task's mark first (heldRefreshOwed),
// so a task the launch's telling named costs each later decision and sweep that read alone.
func (s *supervision) refreshHeldAt(ctx context.Context, c supervise.Claim, held supervise.RefreshHeld, now time.Time) {
	if held.Hold == supervise.HoldNone {
		return
	}
	queue := s.plan.enqueueOnceWith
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
			kept, err := s.plan.leaveKeeps(ctx, tx, c.Token)
			if err != nil {
				return nil, fmt.Errorf("read whether a move of %s to backlog keeps %s: %w", c.Issue, c.Token, err)
			}
			return heldRefreshActions(c, kept), nil
		})
		if err != nil || owed == nil {
			return nil, err
		}
		named, err := c.Token.NamedForRole(s.plan.project, c.Issue, c.Role)
		if err != nil {
			return nil, err
		}
		if fresh, err := markHeldTelling(ctx, tx, records, owed, c.Token, held.Generation, now); err != nil || !fresh {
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

// heldOwed is the telling one decision of the teller owes, as heldRefreshOwed reads it in the
// decision's transaction: the hold the store keeps, the once-only mark the telling goes under and
// the marks it covers (heldRefreshDue), and its words.
type heldOwed struct {
	hold    store.StaleRefreshHold
	eventID string
	covers  []string
	telling heldTelling
}

// heldRefreshOwed is the telling the hold of c's launch owes at now, nil for none, read through tx:
// it keeps the hold's start (store.StartStaleRefreshHold), reads through records whether the
// once-only mark of a hold told already is written (processed_events, under terminalSource), then
// reads the acts that end the hold (acts) and the launch's report (launchReport).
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

// markHeldTelling writes through tx and records the once-only mark owed goes under and, where that
// mark is fresh, each mark it covers (processed_events, under terminalSource), and the told mark of
// token's launch generation at now where the hold was not told yet (store.MarkStaleRefreshHoldTold).
// It answers whether the mark was fresh: a telling whose mark a restart or a second teller wrote
// already marks nothing more and is not told again.
func markHeldTelling(ctx context.Context, tx pgx.Tx, records record.Store, owed *heldOwed, token claim.Token, generation uint64,
	now time.Time) (bool, error) {
	fresh, err := records.MarkProcessed(ctx, tx, terminalSource, owed.eventID)
	if err != nil || !fresh {
		return false, err
	}
	for _, covered := range owed.covers {
		if _, err := records.MarkProcessed(ctx, tx, terminalSource, covered); err != nil {
			return false, fmt.Errorf("mark %s covered by %s: %w", covered, owed.eventID, err)
		}
	}
	if owed.hold.ToldAt.IsZero() {
		if err := store.MarkStaleRefreshHoldTold(ctx, tx, token, generation, now); err != nil {
			return false, err
		}
	}
	return true, nil
}

// heldRefreshOperatorLine is the line, at Warn, that tells the operator of a held refresh in a
// deployment with no workflow (logHeldRefresh).
const heldRefreshOperatorLine = "supervise: a held stale-plugin refresh has passed its limit; the daemon has no workflow, so this line is the telling to the operator"

// logHeldRefresh is refreshHeldAt in a deployment with no workflow, which has no outbox to queue a
// telling on and no issue to write on: the telling is one line of the daemon's log, at Warn
// (heldRefreshOperatorLine), for the operator who runs the daemon, the one reader left, with the
// operator's commands as its acts (heldOperatorActs). The daemon's own store (the supervisor's)
// keeps the hold's start, its told mark and the once-only marks of the launch and of the task a
// line names, under the source a queued telling's marks take (markHeldTelling), all in one
// transaction, and the line is written only once that transaction commits, so no restart and no
// second teller writes a line twice. A supervision with no store tells nothing.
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
		if fresh, err := markHeldTelling(ctx, tx, records, owed, c.Token, held.Generation, now); err != nil || !fresh {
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

// heldRefreshWarnLine is the line the teller writes, at Warn, of a telling it could not write.
const heldRefreshWarnLine = "supervise: the telling of a held stale-plugin refresh could not be written; nothing was told, and the next decision or sweep tries again"

// tellHeldRefreshes is the minute sweep's teller of held refreshes (refreshHeld), over the claims
// the sweep read: for each claim whose machine publishes a hold of the launch the claim records
// (supervise.ClaimView.RefreshHold), it hands the teller that hold, which reads the launch's report
// from the store itself. It runs beside the stale-plugin pass and not inside it
// (refreshStalePlugins), and reads the hold the machine published, never one of its own from the
// sweep's row: the pass posts nothing to an idle role whose task waits, nor to a hold of a failed
// read whose row reads settled while the refresh gate is full, and each of those is told all the
// same.
//
// A claim the stale-plugin lane does not take (laneTakes) is told nothing: one with no session, no
// process or no capability, and one in a pod update round, whose round serves it on its contract
// and has a bound and a telling of its own; the sweep reads it again once that round ends. A read of
// the lane's rule that fails tells nothing for that claim and writes one Warn line. A supervision
// that neither queues a telling (plan.enqueueOnceWith) nor keeps a hold in the daemon's own store
// (the supervisor's), which a test builds by hand over the pass alone, tells nothing.
func (s *supervision) tellHeldRefreshes(ctx context.Context, claims []supervise.Claim) {
	if s.plan.enqueueOnceWith == nil && (s.supervisor == nil || s.supervisor.store == nil) {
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
		takes, err := s.laneTakes(ctx, c)
		if err != nil {
			if ctx.Err() == nil {
				s.log.Warn("supervise: the sweep could not read whether the stale-plugin lane takes this held claim, so it tells nothing of its hold; the next sweep reads it again",
					"claim", c.Token, "hold", view.RefreshHold, "error", err)
			}
			continue
		}
		if !takes {
			continue
		}
		s.refreshHeldAt(ctx, c, supervise.RefreshHeld{Hold: view.RefreshHold, Generation: view.RefreshHoldGeneration}, now)
	}
}

// heldRefreshDue is the once-only mark of the telling hold owes at now, "" for none, the further
// marks that telling covers (markHeldTelling), and the task it names, nil where none waits. A
// hold not told yet owes its telling once now is past its start by more than limit, and that
// telling covers the mark of the task it names. A hold told already owes one more for a waiting
// task that no telling named, once it has waited past limit itself, under that task's own mark.
// Which tasks a telling named is kept by those marks, never by comparing a task's QueuedAt with
// the told mark: a machine stamps a delivery's QueuedAt before it publishes the claim, so a task
// that the claim the teller was handed does not show can be older than the telling.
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

// waitingTask is c's task that waits for the refresh: its pending delivery while no turn has taken
// it (supervise.Delivery.ConfirmedAt), nil otherwise. A task a turn took is the work in hand.
func waitingTask(c supervise.Claim) *supervise.Delivery {
	if c.Pending == nil || !c.Pending.ConfirmedAt.IsZero() {
		return nil
	}
	return c.Pending
}

// launchReport is the activity report the store holds for launch generation of token's claim, read
// through tx by the rule the hold was decided by (store.ClaimActivityTx), and whether it holds one.
// The read runs in a savepoint, so one that fails leaves tx usable and the telling goes on, naming
// the report unread.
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

// The acts that end a held refresh, as a telling names them. A tree's root architect is not
// offered the stop, which the daemon refuses for that claim (supervise's stop); a role that its
// issue's leave keeps is not offered the move to backlog or icebox, which does not stop it
// (workflow.Engine.LeaveKeeps).
const (
	heldActEnd     = "let the work end in the session of the role"
	heldActStop    = "ask the controller to stop the role (in a turn, the stop ends the turn)"
	heldActSuspend = "ask the controller to suspend the role and then resume it (in a turn, the suspend occurs at the end of the turn or at the stop timeout)"
	heldActFresh   = "ask the controller to start a fresh session of the role (only when the role is not in a turn)"
	heldActLeave   = "move the issue to backlog or icebox, or ask the controller to do it (in a turn, the move occurs at the end of the turn)"
)

// heldRefreshActions is each act that ends c's hold, in their order, where kept is whether a move
// of c's issue to backlog or icebox leaves c running.
func heldRefreshActions(c supervise.Claim, kept bool) []string {
	actions := []string{heldActEnd}
	if !claim.IsTreeArchitect(c.Role, c.Issue, c.Tree) {
		actions = append(actions, heldActStop)
	}
	actions = append(actions, heldActSuspend, heldActFresh)
	if !kept {
		actions = append(actions, heldActLeave)
	}
	return actions
}

// heldOperatorActs is each command of the operator that ends the hold of held, in their order: the
// suspend, then the resume, which relaunches the role on the current plugin, and the stop, which
// the daemon refuses for a tree's root architect (root). They are the acts of a telling whose reader
// runs the daemon: the message and the alert of one its owner did not take (unheardTellingWords),
// the alert of a role held on another project's issue, and the log line of a deployment with no
// workflow (logHeldRefresh).
func heldOperatorActs(held claim.Token, root bool) []string {
	acts := []string{fmt.Sprintf("run `legion claims suspend --claim %s`, then run `legion claims resume --claim %s`", held, held)}
	if !root {
		acts = append(acts, fmt.Sprintf("run `legion claims stop --claim %s`", held))
	}
	return acts
}

// heldTelling is what a refresh-held telling says: the held role and its issue, the hold's start,
// the limit, the hold's class and, for a failed read, its error, the launch's last report as the
// store holds it (or the error of its read), the task that waits, and the acts that end the hold.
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

// reason is the telling's words, in ASD-STE100, its last sentence telling the owner to read the
// role's state first: a telling to an owner whose claim was suspended can arrive after the hold
// ended.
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
		return "Reason: the process did not report its work after its last turn started."
	}
	// A hold the sweep tells from the machine's published hold carries no error of the machine's
	// read, which the machine does not publish.
	if t.holdErr == nil {
		return "Reason: the daemon could not read the last report of the process."
	}
	return fmt.Sprintf("Reason: the daemon could not read the last report of the process: %s.", storetext.FarSideError(t.holdErr.Error()))
}

// lastReport names the report's kinds with repeats removed, each once in the order it first
// appears: the store keeps only the three known kinds (claim.BackgroundWork.KnownKinds) but keeps a
// kind the session repeats, up to the activity route's request bound, and the telling, with the
// message and the alert of one its owner does not take, must stay within Dispatch's bounds.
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
