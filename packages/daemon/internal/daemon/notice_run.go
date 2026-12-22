package daemon

import (
	"context"
	"encoding/json"
	"fmt"
	"slices"

	"github.com/jackc/pgx/v5"

	"github.com/sjawhar/legion/daemon/internal/core"
	"github.com/sjawhar/legion/daemon/internal/core/notice"
	"github.com/sjawhar/legion/daemon/internal/record"
	"github.com/sjawhar/legion/daemon/internal/store"
)

// noticeRun is what the runner keeps of the project's notice core between rows: the core's state;
// the effects the core asked for that no row has carried out yet, in the order it asked for them;
// the ids raised whose rows the outbox still holds, so a row that runs again is not raised twice;
// and how each notice the core no longer holds left it, for its row's ending.
type noticeRun struct {
	State notice.State    `json:"state"`
	Owed  []notice.Effect `json:"owed,omitempty"`
	record.NoticeRaises
	Ends     map[string]string        `json:"ends,omitempty"`
	Keys     map[string]string        `json:"keys,omitempty"`
	Launches map[string]uint64        `json:"launches,omitempty"`
	Attempts map[string]noticeAttempt `json:"attempts,omitempty"`
}

// noticeAttempt records receipt attribution, proof of an unsent retry, open operation failures,
// and whether Envoy holds a copy of the notice's last answered publish (EnvoyKeeps: stored for a
// session, or kept for the role's next one), which a stop leaves to Envoy (fallBackAtStop).
type noticeAttempt struct {
	StoredTo      string `json:"stored_to,omitempty"`
	TakingSession string `json:"taking_session,omitempty"`
	RetryUnsent   bool   `json:"retry_unsent,omitempty"`
	TrackLaunch   bool   `json:"track_launch,omitempty"`
	PublishOutage bool   `json:"publish_outage,omitempty"`
	StartOutage   bool   `json:"start_outage,omitempty"`
	EnvoyKeeps    bool   `json:"envoy_keeps,omitempty"`
}

func (r *noticeRun) keepAttempt(id string, attempt noticeAttempt) {
	if r.Attempts == nil {
		r.Attempts = make(map[string]noticeAttempt)
	}
	r.Attempts[id] = attempt
}

func (r *noticeRun) creditLaunch(id string, launch uint64) {
	if launch == 0 {
		delete(r.Launches, id)
		return
	}
	if r.Launches == nil {
		r.Launches = make(map[string]uint64)
	}
	r.Launches[id] = launch
}

type noticeProgress struct {
	launch    uint64
	holder    string
	unsent    bool
	operation noticeOperation
	end       string
}

// How a notice left the core, as noticeRun.Ends records it.
const (
	// noticeReached is a session of its recipient, a role, that took it.
	noticeReached = "reached"
	// noticeController is a session of the controller that took a notice addressed to it.
	noticeController = "controller"
	// noticeToIssue is a notice its recipient could not take, written on its issue with one alert.
	noticeToIssue = "issue"
	// noticeToAlert records a fallback with no issue post.
	noticeToAlert = "alert"
)

func noticeFallbackOutcome(how string) string {
	if how == noticeToAlert {
		return "not delivered: sent an alert without an issue post"
	}
	return "not delivered: written on its issue"
}

// stepNotice locks the project's notice core, gives it the events events builds from the state it
// holds, at the runner's time (never before the core's clock), and saves what the core answers, in
// a transaction of its own (stepNoticeIn).
func (r *outbox) stepNotice(ctx context.Context, events func(context.Context, pgx.Tx, *noticeRun, core.Time) ([]notice.Event, error)) (noticeRun, error) {
	var run noticeRun
	err := store.Transact(ctx, r.pool, func(ctx context.Context, tx pgx.Tx) error {
		var err error
		run, err = r.stepNoticeIn(ctx, tx, events)
		return err
	})
	return run, err
}

// stepNoticeIn is stepNotice in tx, the caller's transaction: an intake fact's, for Envoy's report
// of a notice (noticeReports). Each row whose notice the core asked an effect of is made due at
// once, so its own attempt carries the effect out.
func (r *outbox) stepNoticeIn(ctx context.Context, tx pgx.Tx, events func(context.Context, pgx.Tx, *noticeRun, core.Time) ([]notice.Event, error)) (noticeRun, error) {
	run, err := lockNoticeRun(ctx, tx, r.dispatchProject)
	if err != nil {
		return run, err
	}
	at := max(core.Time(r.now().UnixMilli()), run.State.Now)
	evs, err := events(ctx, tx, &run, at)
	if err != nil {
		return run, err
	}
	owed := len(run.Owed)
	limits := r.noticeLimits()
	for _, e := range evs {
		applyNotice(limits, &run, e)
	}
	err = r.saveNoticeRun(ctx, tx, &run, slices.Clone(run.Owed[owed:]))
	return run, err
}

// applyNotice runs a step under the outbox's limits and records its effects and ended notices.
func applyNotice(limits notice.Limits, run *noticeRun, e notice.Event) {
	var raised, withdrawn string
	switch e.Kind {
	case notice.EventRaise:
		raised = e.ID
	case notice.EventWithdrawUnsent:
		withdrawn = e.ID
	}
	recordNoticeTransition(run, notice.CarrierStep(limits, run.State, notice.CarrierNoticeEvent(e)), raised, withdrawn)
}

func recordNoticeTransition(run *noticeRun, step notice.CarrierResult, raised, withdrawn string) {
	before := run.State
	next, effects := step.State, step.Effects
	run.State = next
	run.Owed = append(run.Owed, effects...)
	left := func(id string, toController bool) {
		how := noticeReached
		if toController {
			how = noticeController
		}
		for _, f := range effects {
			if f.ID == id && f.Kind == notice.Issue {
				how = noticeToIssue
			}
		}
		if run.Ends == nil {
			run.Ends = map[string]string{}
		}
		run.Ends[id] = how
	}
	for _, x := range before.Notices {
		if x.ID != withdrawn && !coreHolds(next, x.ID) {
			left(x.ID, x.To.Controller())
		}
	}
	if raised != "" && !coreHolds(before, raised) && !coreHolds(next, raised) {
		left(raised, false)
	}
}

// settleOwedWith records a completed effect and any transport observation in the same transaction.
// The optional also carries out a related store write before the effect is removed.
func (r *outbox) settleOwedWith(ctx context.Context, id string, f notice.Effect, outcome *notice.Outcome, progress noticeProgress, also func(context.Context, pgx.Tx) error) (noticeRun, error) {
	return r.stepNotice(ctx, func(ctx context.Context, tx pgx.Tx, run *noticeRun, at core.Time) ([]notice.Event, error) {
		i := slices.Index(run.Owed, f)
		attempt := run.Attempts[id]
		if progress.launch != 0 && attempt.TakingSession == "" && (i >= 0 || run.Ends[id] == noticeReached) {
			run.creditLaunch(id, progress.launch)
			attempt.StoredTo = progress.holder
		}
		if i >= 0 && progress.unsent {
			attempt.RetryUnsent = true
		}
		if i >= 0 && outcome != nil && (f.Kind == notice.Deliver || f.Kind == notice.Escalate) {
			attempt.EnvoyKeeps = outcome.Kind == notice.Stored || outcome.Kind == notice.Held
		}
		if i >= 0 && progress.operation.carrier != "" {
			if err := r.setNoticeOperation(ctx, tx, id, &attempt, progress.operation); err != nil {
				return nil, err
			}
		}
		if attempt != run.Attempts[id] {
			run.keepAttempt(id, attempt)
		}
		if i < 0 {
			// Another attempt carried f out and settled it already: nothing more is written.
			return nil, nil
		}
		if progress.end != "" {
			if run.Ends == nil {
				run.Ends = make(map[string]string)
			}
			run.Ends[id] = progress.end
		}
		if also != nil {
			if err := also(ctx, tx); err != nil {
				return nil, err
			}
		}
		run.Owed = slices.Delete(run.Owed, i, i+1)
		if outcome == nil {
			return nil, nil
		}
		return []notice.Event{notice.ResultEvent(id, f.Attempt, *outcome, at)}, nil
	})
}

// lockNoticeRun reads project's notice core under its row lock, making the row where the project
// has none yet. A drop of outbox rows takes the same lock first (record's lockNoticeDrops), so a row
// the core raised is never deleted under it.
func lockNoticeRun(ctx context.Context, tx pgx.Tx, project string) (noticeRun, error) {
	body, err := record.LockNoticeState(ctx, tx, project)
	if err != nil {
		return noticeRun{}, err
	}
	var run noticeRun
	if err := json.Unmarshal(body, &run); err != nil {
		return noticeRun{}, fmt.Errorf("decode the project's notice core: %w", err)
	}
	if err := noticeStateUnique(run.State); err != nil {
		return noticeRun{}, err
	}
	return run, nil
}

func noticeStateUnique(s notice.State) error {
	ids := make(map[string]struct{}, len(s.Notices))
	for _, n := range s.Notices {
		if _, exists := ids[n.ID]; exists {
			return fmt.Errorf("loaded notice core state contains duplicate notice ID %q", n.ID)
		}
		ids[n.ID] = struct{}{}
	}
	return nil
}

// noticeRaised says whether the notice core has raised row's notice.
func (r *outbox) noticeRaised(ctx context.Context, row int64) (bool, error) {
	var raised bool
	err := store.TransactWith(ctx, r.pool, pgx.TxOptions{AccessMode: pgx.ReadOnly}, func(ctx context.Context, tx pgx.Tx) error {
		var err error
		raised, err = record.NoticeRaised(ctx, tx, r.dispatchProject, row)
		return err
	})
	return raised, err
}

// saveNoticeRun writes run back, keeping of Raised and Ends only the ids whose rows the outbox still
// holds and of the owed effects only what a row can still carry out, and makes due at once each row
// of a notice fresh names an effect of.
func (r *outbox) saveNoticeRun(ctx context.Context, tx pgx.Tx, run *noticeRun, fresh []notice.Effect) error {
	var rows []int64
	for _, id := range run.Raised {
		if row, ok := record.NoticeOutboxRow(id); ok {
			rows = append(rows, row)
		}
	}
	held, err := record.NoticeOutboxRows(ctx, tx, rows)
	if err != nil {
		return err
	}
	gone := func(id string) bool {
		row, ok := record.NoticeOutboxRow(id)
		_, kept := held[row]
		return !ok || !kept
	}
	run.Raised = slices.DeleteFunc(run.Raised, gone)
	for id := range run.Ends {
		if gone(id) {
			delete(run.Ends, id)
		}
	}
	for id := range run.Keys {
		if gone(id) {
			delete(run.Keys, id)
		}
	}
	for id := range run.Launches {
		if gone(id) {
			delete(run.Launches, id)
		}
	}
	for id, attempt := range run.Attempts {
		if (attempt.PublishOutage || attempt.StartOutage) && !coreHolds(run.State, id) {
			row, _ := record.NoticeOutboxRow(id)
			issue := held[row].Issue
			if issue == "" {
				issue = r.dispatchProject // A withdrawn carrier can already be gone in this transaction.
			}
			if err := r.setNoticeOperation(ctx, tx, id, &attempt, noticeOperation{carrier: noticePublishCarrier, issue: issue}); err != nil {
				return err
			}
			if err := r.setNoticeOperation(ctx, tx, id, &attempt, noticeOperation{carrier: noticeStartCarrier, issue: issue}); err != nil {
				return err
			}
			run.Attempts[id] = attempt
		}
		if gone(id) {
			delete(run.Attempts, id)
		}
	}
	run.Owed = slices.DeleteFunc(run.Owed, func(f notice.Effect) bool {
		switch f.Kind {
		case notice.Start:
			return gone(f.ID) || !coreHolds(run.State, f.ID)
		case notice.Deliver, notice.Escalate:
			return gone(f.ID) || !current(run.State, f)
		default:
			return gone(f.ID)
		}
	})
	// A later raise reads its role's holder again, so only notices still held need these entries.
	if len(run.State.Holders) != 0 {
		var targets map[string]struct{}
		for _, n := range run.State.Notices {
			if n.To.Controller() {
				continue
			}
			if targets == nil {
				targets = make(map[string]struct{})
			}
			targets[n.To.Role()] = struct{}{}
		}
		if targets == nil {
			run.State.Holders = nil
		} else {
			run.State.Holders = slices.DeleteFunc(run.State.Holders, func(h notice.RoleHolder) bool {
				_, held := targets[h.Role]
				return !held
			})
		}
	}
	body, err := json.Marshal(run)
	if err != nil {
		return fmt.Errorf("encode the project's notice core: %w", err)
	}
	if err := record.SaveNoticeState(ctx, tx, r.dispatchProject, body, int64(run.State.Now)); err != nil {
		return err
	}
	now := r.now().UTC()
	for _, f := range fresh {
		row, ok := record.NoticeOutboxRow(f.ID)
		if !ok {
			continue
		}
		if leased, kept := held[row]; kept && leased.NextAt.After(now) {
			if _, err := r.records.ExpediteOutbox(ctx, tx, leased, now); err != nil {
				return err
			}
		}
	}
	return nil
}
