package daemon

import (
	"context"
	"fmt"
	"log/slog"
	"maps"
	"slices"
	"strings"
	"sync"
	"time"

	"github.com/jackc/pgx/v5"

	"github.com/sjawhar/legion/daemon/internal/claim"
	"github.com/sjawhar/legion/daemon/internal/record"
	"github.com/sjawhar/legion/daemon/internal/shimwire"
	"github.com/sjawhar/legion/daemon/internal/store"
	"github.com/sjawhar/legion/daemon/internal/store/storetext"
	"github.com/sjawhar/legion/daemon/internal/taskway"
)

const (
	unsavedNoticeSource     = "conversation-unsaved"
	unsavedBeganSource      = "conversation-unsaved-began"
	unsavedControllerSource = "conversation-unsaved-controller"
	unsavedRecoveredSource  = "conversation-unsaved-recovered"
)

const unsavedNoticesApart = time.Hour

const (
	unsavedTogether       = 5 * time.Minute
	unsavedArchitectsHear = 5
)

type unsavedOfRun struct {
	run     taskway.Run
	unsaved shimwire.LauncherUnsaved
}

func (t *taskwayRuns) unsavedConversation(token claim.Token, run taskway.Run, agent *shimwire.LauncherAgent) {
	if agent == nil {
		return
	}
	t.mu.Lock()
	tell := t.tellUnsaved
	if tell != nil && !currentUnsavedRun(t.runs, token, run) {
		t.mu.Unlock()
		return
	}
	if agent.Unsaved == nil {
		if held, ok := t.unsaved[token]; ok && held.run == run {
			delete(t.unsaved, token)
			if t.clearUnsaved != nil {
				t.clearUnsaved(token, held.unsaved)
			}
		}
		t.mu.Unlock()
		return
	}
	if t.unsaved == nil {
		t.unsaved = map[claim.Token]unsavedOfRun{}
	}
	t.unsaved[token] = unsavedOfRun{run: run, unsaved: *agent.Unsaved}
	t.mu.Unlock()
	if tell != nil {
		tell(token, *agent.Unsaved)
	}
}

func currentUnsavedRun(runs *taskway.Registry, token claim.Token, run taskway.Run) bool {
	if runs == nil {
		return false
	}
	ordered, ok := runs.AgentRun(token)
	return ok && ordered == run
}

func (t *taskwayRuns) tellsUnsaved(tell, clear func(claim.Token, shimwire.LauncherUnsaved)) {
	t.mu.Lock()
	t.tellUnsaved, t.clearUnsaved = tell, clear
	held := slices.Collect(maps.Keys(t.unsaved))
	t.mu.Unlock()
	for _, token := range held {
		t.mu.Lock()
		one, still := t.unsaved[token]
		runs := t.runs
		t.mu.Unlock()
		if still && currentUnsavedRun(runs, token, one.run) {
			tell(token, one.unsaved)
		}
	}
}

type unsavedConversations struct {
	life    context.Context
	pool    *store.Pool
	records record.Store
	now     func() time.Time
	wake    func(issue string, kind record.OutboxKind)
	log     *slog.Logger

	mu         sync.Mutex
	told       map[claim.Token]time.Time
	recovering map[string]bool

	keeping sync.Mutex
}

func (w *workflowRuntime) unsavedConversations(st *store.Store) *unsavedConversations {
	return &unsavedConversations{life: w.lifetime(), pool: st.Pool(), records: record.NewStore(), now: w.clockNow,
		wake: w.wakeOutbox, log: w.log, told: map[claim.Token]time.Time{}, recovering: map[string]bool{}}
}

func (u *unsavedConversations) tell(token claim.Token, unsaved shimwire.LauncherUnsaved) {
	issue, ofIssue := token.IssueKey()
	if !ofIssue {
		u.log.Warn("the conversation of an agent of no issue is not saved outside its pod", "claim", token, "since", unsaved.Since, "error", unsaved.Error)
		return
	}
	u.mu.Lock()
	taken := u.told[token].Equal(unsaved.Since)
	u.told[token] = unsaved.Since
	u.mu.Unlock()
	if taken {
		return
	}
	go retryUntilApplied(u.life, u.log, alertRetryFirst, alertRetryMost, "tell the architect of a conversation that is not saved", func(ctx context.Context) error {
		held, err := u.keep(ctx, issue, token, unsaved)
		if err == nil && held {
			u.mu.Lock()
			if u.told[token].Equal(unsaved.Since) {
				delete(u.told, token)
			}
			u.mu.Unlock()
		}
		return err
	})
}

func unsavedEvent(token claim.Token, since time.Time) string {
	return string(token) + "/" + since.UTC().Format(time.RFC3339Nano)
}

func (u *unsavedConversations) recovered(token claim.Token, unsaved shimwire.LauncherUnsaved) {
	if _, ofIssue := token.IssueKey(); !ofIssue {
		return
	}
	event := unsavedEvent(token, unsaved.Since)
	u.mu.Lock()
	u.recovering[event] = true
	u.mu.Unlock()
	go retryUntilApplied(u.life, u.log, alertRetryFirst, alertRetryMost, "clear a saved conversation from the count", func(ctx context.Context) error {
		u.keeping.Lock()
		defer u.keeping.Unlock()
		if err := store.Transact(ctx, u.pool, func(ctx context.Context, tx pgx.Tx) error {
			if _, err := u.records.MarkProcessed(ctx, tx, unsavedRecoveredSource, event); err != nil {
				return err
			}
			_, err := tx.Exec(ctx, `delete from processed_events where source = $1 and event_id = $2`, unsavedBeganSource, event)
			return err
		}); err != nil {
			return err
		}
		u.mu.Lock()
		delete(u.recovering, event)
		u.mu.Unlock()
		return nil
	})
}

func (u *unsavedConversations) keep(ctx context.Context, issue string, token claim.Token, unsaved shimwire.LauncherUnsaved) (held bool, err error) {
	slot, _ := token.Slot()
	since := unsaved.Since.UTC()
	row, err := record.NewOutboxRow(issue, record.Notice{Kind: record.MessageRefusedNotice, Role: claim.RoleArchitect, Reason: fmt.Sprintf(
		"The conversation of the %s of %s (agent %s) is not saved outside its pod. Each save since %s failed. The agent works on. "+
			"If the pod ends before a save succeeds, the next agent starts without the turns since then. What the agent pushed is not affected. "+
			"You get no other notice while this lasts. The error of the last save: %s",
		slot, issue, token, since.Format(time.RFC3339), storetext.FarSideError(unsaved.Error))}, u.now().UTC())
	if err != nil {
		return false, err
	}
	u.keeping.Lock()
	defer u.keeping.Unlock()
	kept := false
	kind := row.Kind
	event := unsavedEvent(token, since)
	if err := store.Transact(ctx, u.pool, func(ctx context.Context, tx pgx.Tx) error {
		held, kept, kind = false, false, row.Kind
		told, err := u.records.Processed(ctx, tx, unsavedNoticeSource, event)
		if err != nil || told {
			return err
		}
		recovered, err := u.records.Processed(ctx, tx, unsavedRecoveredSource, event)
		if err != nil || recovered {
			return err
		}
		together, recovering, err := u.failingTogether(ctx, tx, event, since)
		if err != nil || recovering {
			return err
		}
		if len(together) > unsavedArchitectsHear {
			kind = record.OutboxKindControllerNotice
			held, kept, err = u.keepForController(ctx, tx, issue, event, together, unsaved)
			return err
		}
		if err := tx.QueryRow(ctx, `select exists (select 1 from processed_events
			where source = $1 and starts_with(event_id, $2) and processed_at > now() - $3::interval)`,
			unsavedNoticeSource, string(token)+"/", unsavedNoticesApart).Scan(&held); err != nil || held {
			return err
		}
		if kept, err = u.records.MarkProcessed(ctx, tx, unsavedNoticeSource, event); err != nil || !kept {
			return err
		}
		return u.records.Enqueue(ctx, tx, row)
	}); err != nil {
		return false, fmt.Errorf("keep the notice of the unsaved conversation of %s: %w", token, err)
	}
	if kept {
		u.wake(issue, kind)
	}
	return held, nil
}

func (u *unsavedConversations) keepForController(ctx context.Context, tx pgx.Tx, issue, event string, together []string, unsaved shimwire.LauncherUnsaved) (held, kept bool, err error) {
	var told, recent bool
	if err := tx.QueryRow(ctx, `select exists (select 1 from processed_events where source = $1 and event_id = any($2)),
		exists (select 1 from processed_events where source = $1 and processed_at > now() - $3::interval)`,
		unsavedControllerSource, together, unsavedNoticesApart).Scan(&told, &recent); err != nil {
		return false, false, err
	}
	if told {
		_, err := u.records.MarkProcessed(ctx, tx, unsavedNoticeSource, event)
		return false, false, err
	}
	if recent {
		return true, false, nil
	}
	if _, err := tx.Exec(ctx, `insert into processed_events (source, event_id) select $1::text, unnest($2::text[])
		union all select $3::text, $4::text on conflict do nothing`, unsavedControllerSource, together, unsavedNoticeSource, event); err != nil {
		return false, false, err
	}
	row, err := record.NewOutboxRow(issue, record.ControllerNotice{Kind: record.ConversationsUnsavedNotice, Reason: fmt.Sprintf(
		"The conversations of %d agents of this project are not saved outside their pods. Their saves began to fail within %d minutes, so look for one cause, such as the store of the conversations. "+
			"The agents work on. If a pod ends before a save succeeds, the next agent starts without the turns since then, so end none of these pods now. What the agents pushed is not affected. "+
			"The daemon tells nobody of more agents that begin to fail in these minutes. The agents, each with the time since when its saves fail: %s. The error of the last save: %s",
		len(together), int(unsavedTogether.Minutes()), strings.Join(together, ", "), storetext.FarSideError(unsaved.Error))}, u.now().UTC())
	if err != nil {
		return false, false, err
	}
	return false, true, u.records.Enqueue(ctx, tx, row)
}

func (u *unsavedConversations) failingTogether(ctx context.Context, tx pgx.Tx, event string, since time.Time) ([]string, bool, error) {
	since = since.Truncate(time.Microsecond)
	if _, err := tx.Exec(ctx, `delete from processed_events where source = $1 and processed_at < $2`,
		unsavedBeganSource, since.Add(-24*time.Hour)); err != nil {
		return nil, false, err
	}
	if _, err := tx.Exec(ctx, `insert into processed_events (source, event_id, processed_at) values ($1, $2, $3) on conflict do nothing`,
		unsavedBeganSource, event, since); err != nil {
		return nil, false, err
	}
	rows, err := tx.Query(ctx, `select event_id, processed_at from processed_events
		where source = $1 and processed_at between $2 and $3 order by processed_at, event_id`,
		unsavedBeganSource, since.Add(-unsavedTogether), since.Add(unsavedTogether))
	if err != nil {
		return nil, false, err
	}
	began, err := pgx.CollectRows(rows, pgx.RowToStructByPos[unsavedBegan])
	if err != nil {
		return nil, false, err
	}
	u.mu.Lock()
	recovering := u.recovering[event]
	began = slices.DeleteFunc(began, func(start unsavedBegan) bool { return u.recovering[start.Failure] })
	u.mu.Unlock()
	var most []string
	for i, first := range began {
		if first.At.After(since) {
			break
		}
		var failures []string
		agents := map[string]bool{}
		for _, next := range began[i:] {
			if next.At.Sub(first.At) > unsavedTogether {
				break
			}
			if agent, _, _ := strings.Cut(next.Failure, "/"); !agents[agent] {
				agents[agent] = true
				failures = append(failures, next.Failure)
			}
		}
		if len(failures) > len(most) {
			most = failures
		}
	}
	return most, recovering, nil
}

type unsavedBegan struct {
	Failure string
	At      time.Time
}
