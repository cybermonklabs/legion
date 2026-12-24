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

type noticeRun struct {
	State notice.State    `json:"state"`
	Owed  []notice.Effect `json:"owed,omitempty"`
	record.NoticeRaises
	Ends     map[string]string        `json:"ends,omitempty"`
	Keys     map[string]string        `json:"keys,omitempty"`
	Launches map[string]uint64        `json:"launches,omitempty"`
	Attempts map[string]noticeAttempt `json:"attempts,omitempty"`
}

type noticeAttempt struct {
	StoredTo      string `json:"stored_to,omitempty"`
	TakingSession string `json:"taking_session,omitempty"`
	RetryUnsent   bool   `json:"retry_unsent,omitempty"`
	TrackLaunch   bool   `json:"track_launch,omitempty"`
	TrackSession  bool   `json:"track_session,omitempty"`
	PublishOutage bool   `json:"publish_outage,omitempty"`
	StartOutage   bool   `json:"start_outage,omitempty"`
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
	launch         uint64
	holder         string
	unsent         bool
	operation      noticeOperation
	end            string
	keepAcceptance func(context.Context, pgx.Tx) error
}

const (
	noticeReached          = "reached"
	noticeController       = "controller"
	noticeToIssue          = "issue"
	noticeIssueUnavailable = "issue_unavailable"
)

func noticeFallbackOutcome(how string) string {
	if how == noticeIssueUnavailable {
		return "not delivered: could not write on its issue"
	}
	return "not delivered: written on its issue"
}

func (r *outbox) stepNotice(ctx context.Context, events func(context.Context, pgx.Tx, *noticeRun, core.Time) ([]notice.Event, error)) (noticeRun, error) {
	var run noticeRun
	err := store.Transact(ctx, r.pool, func(ctx context.Context, tx pgx.Tx) error {
		var err error
		run, err = r.stepNoticeIn(ctx, tx, events)
		return err
	})
	return run, err
}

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

func applyNotice(limits notice.Limits, run *noticeRun, e notice.Event) {
	var raised, withdrawn string
	switch e.Kind {
	case notice.EventRaise:
		raised = e.ID
	case notice.EventWithdrawUnsent:
		withdrawn = e.ID
	}
	before := run.State
	next, effects := notice.Step(limits, before, e)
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
		if i >= 0 && progress.operation.carrier != "" {
			if err := r.setNoticeOperation(ctx, tx, id, &attempt, progress.operation); err != nil {
				return nil, err
			}
		}
		if progress.keepAcceptance != nil {
			if err := progress.keepAcceptance(ctx, tx); err != nil {
				return nil, err
			}
		}
		if attempt != run.Attempts[id] {
			run.keepAttempt(id, attempt)
		}
		if i < 0 {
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

func (r *outbox) noticeRaised(ctx context.Context, row int64) (bool, error) {
	var raised bool
	err := store.TransactWith(ctx, r.pool, pgx.TxOptions{AccessMode: pgx.ReadOnly}, func(ctx context.Context, tx pgx.Tx) error {
		var err error
		raised, err = record.NoticeRaised(ctx, tx, r.dispatchProject, row)
		return err
	})
	return raised, err
}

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
				issue = r.dispatchProject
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
