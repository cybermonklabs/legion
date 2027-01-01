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

// The sources under which processed_events keeps each failure that somebody was told of, the beginning of
// each failure, and the failures that belong to a notice which the controller got.
const (
	unsavedNoticeSource     = "conversation-unsaved"
	unsavedBeganSource      = "conversation-unsaved-began"
	unsavedControllerSource = "conversation-unsaved-controller"
)

const unsavedNoticesApart = time.Hour

// When the saves of more than unsavedArchitectsHear agents begin to fail within unsavedTogether, the cause is
// not in one issue: the project's controller hears of them once, and no further architect does.
const (
	unsavedTogether       = 5 * time.Minute
	unsavedArchitectsHear = 5
)

type unsavedOfRun struct {
	run     taskway.Run
	unsaved shimwire.LauncherUnsaved
}

func (t *taskwayRuns) unsavedConversation(token claim.Token, run taskway.Run, agent *shimwire.LauncherAgent) {
	t.mu.Lock()
	runs, tell := t.runs, t.tellUnsaved
	delete(t.unsaved, token)
	if agent == nil || agent.Unsaved == nil {
		t.mu.Unlock()
		return
	}
	if runs == nil || tell == nil {
		if t.unsaved == nil {
			t.unsaved = map[claim.Token]unsavedOfRun{}
		}
		t.unsaved[token] = unsavedOfRun{run: run, unsaved: *agent.Unsaved}
		t.mu.Unlock()
		return
	}
	t.mu.Unlock()
	if ordered, ok := runs.AgentRun(token); ok && ordered == run {
		tell(token, *agent.Unsaved)
	}
}

func (t *taskwayRuns) tellsUnsaved(tell func(claim.Token, shimwire.LauncherUnsaved)) {
	t.mu.Lock()
	t.tellUnsaved = tell
	held := slices.Collect(maps.Keys(t.unsaved))
	t.mu.Unlock()
	for _, token := range held {
		t.mu.Lock()
		one, still := t.unsaved[token]
		t.mu.Unlock()
		if still {
			t.unsavedConversation(token, one.run, &shimwire.LauncherAgent{Unsaved: &one.unsaved})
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

	mu   sync.Mutex
	told map[claim.Token]time.Time

	keeping sync.Mutex
}

func (w *workflowRuntime) unsavedConversations(st *store.Store) *unsavedConversations {
	return &unsavedConversations{life: w.lifetime(), pool: st.Pool(), records: record.NewStore(), now: w.clockNow,
		wake: w.wakeOutbox, log: w.log, told: map[claim.Token]time.Time{}}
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
	if err := store.Transact(ctx, u.pool, func(ctx context.Context, tx pgx.Tx) error {
		held, kept, kind = false, false, row.Kind
		event := string(token) + "/" + since.Format(time.RFC3339Nano)
		told, err := u.records.Processed(ctx, tx, unsavedNoticeSource, event)
		if err != nil || told {
			return err
		}
		together, err := u.failingTogether(ctx, tx, event, since)
		if err != nil {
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

// keepForController queues one notice of the failures in together. A later failure among them belongs to that
// notice, and other failures wait until the last notice is an hour old.
func (u *unsavedConversations) keepForController(ctx context.Context, tx pgx.Tx, issue, event string, together []string, unsaved shimwire.LauncherUnsaved) (held, kept bool, err error) {
	var told, recent bool
	if err := tx.QueryRow(ctx, `select exists (select 1 from processed_events where source = $1 and event_id = any($2)),
		exists (select 1 from processed_events where source = $1 and processed_at > now() - $3::interval)`,
		unsavedControllerSource, together, unsavedNoticesApart).Scan(&told, &recent); err != nil {
		return false, false, err
	}
	if recent && !told {
		return true, false, nil
	}
	if _, err := tx.Exec(ctx, `insert into processed_events (source, event_id) select $1::text, unnest($2::text[])
		union all select $3::text, $4::text on conflict do nothing`, unsavedControllerSource, together, unsavedNoticeSource, event); err != nil || told {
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

// failingTogether keeps that the failure named event began at since. It returns the most failures, one of
// each agent, that began within one period of unsavedTogether with it.
func (u *unsavedConversations) failingTogether(ctx context.Context, tx pgx.Tx, event string, since time.Time) ([]string, error) {
	since = since.Truncate(time.Microsecond)
	if _, err := tx.Exec(ctx, `delete from processed_events where source = $1 and processed_at < $2`,
		unsavedBeganSource, since.Add(-24*time.Hour)); err != nil {
		return nil, err
	}
	if _, err := tx.Exec(ctx, `insert into processed_events (source, event_id, processed_at) values ($1, $2, $3) on conflict do nothing`,
		unsavedBeganSource, event, since); err != nil {
		return nil, err
	}
	rows, err := tx.Query(ctx, `select event_id, processed_at from processed_events
		where source = $1 and processed_at between $2 and $3 order by processed_at, event_id`,
		unsavedBeganSource, since.Add(-unsavedTogether), since.Add(unsavedTogether))
	if err != nil {
		return nil, err
	}
	began, err := pgx.CollectRows(rows, pgx.RowToStructByPos[unsavedBegan])
	if err != nil {
		return nil, err
	}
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
	return most, nil
}

type unsavedBegan struct {
	Failure string
	At      time.Time
}
