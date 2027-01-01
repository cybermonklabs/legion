package daemon

import (
	"context"
	"errors"
	"fmt"
	"log/slog"
	"maps"
	"slices"
	"sync"
	"time"

	"github.com/jackc/pgx/v5"

	"github.com/sjawhar/legion/daemon/internal/alertline"
	"github.com/sjawhar/legion/daemon/internal/claim"
	"github.com/sjawhar/legion/daemon/internal/record"
	"github.com/sjawhar/legion/daemon/internal/shimwire"
	"github.com/sjawhar/legion/daemon/internal/store"
	"github.com/sjawhar/legion/daemon/internal/store/storetext"
	"github.com/sjawhar/legion/daemon/internal/taskway"
)

const (
	unsavedNoticeSource = "conversation-unsaved"
	unsavedNoticesApart = time.Hour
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
	project string
	alert   func(context.Context, alertline.Alert) error

	mu   sync.Mutex
	told map[claim.Token]time.Time

	keeping, raising sync.Mutex
}

func (w *workflowRuntime) unsavedConversations(st *store.Store) *unsavedConversations {
	return &unsavedConversations{life: w.lifetime(), pool: st.Pool(), records: record.NewStore(), now: w.clockNow,
		wake: w.wakeOutbox, log: w.log, project: w.dispatchProject, alert: w.alerts.Deliver,
		told: map[claim.Token]time.Time{}}
}

func (u *unsavedConversations) tell(token claim.Token, unsaved shimwire.LauncherUnsaved) {
	issue, ofIssue := token.IssueKey()
	u.mu.Lock()
	taken := u.told[token].Equal(unsaved.Since)
	u.told[token] = unsaved.Since
	u.mu.Unlock()
	if taken {
		return
	}
	what, send := "tell the architect of a conversation that is not saved", func(ctx context.Context) (bool, error) { return u.keep(ctx, issue, token, unsaved) }
	if !ofIssue {
		what, send = "raise the alert of a conversation that is not saved", func(ctx context.Context) (bool, error) { return u.raise(ctx, token, unsaved) }
	}
	go retryUntilApplied(u.life, u.log, alertRetryFirst, alertRetryMost, what, func(ctx context.Context) error {
		held, err := send(ctx)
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

func (u *unsavedConversations) raise(ctx context.Context, token claim.Token, unsaved shimwire.LauncherUnsaved) (held bool, err error) {
	u.raising.Lock()
	defer u.raising.Unlock()
	event := unsavedEvent(token, unsaved)
	told := false
	if err := store.Transact(ctx, u.pool, func(ctx context.Context, tx pgx.Tx) (err error) {
		told, held, err = u.heard(ctx, tx, token, event)
		return err
	}); err != nil {
		return false, fmt.Errorf("read the alerts of the unsaved conversation of %s: %w", token, err)
	}
	if told || held {
		return held, nil
	}
	slot, _ := token.Slot()
	since := unsaved.Since.UTC()
	if err := u.alert(ctx, alertline.Alert{Project: u.project, Kind: unsavedNoticeSource, Issue: u.project, Role: string(slot),
		Key: unsavedNoticeSource + "/" + event, Text: fmt.Sprintf(
			"The conversation of the %s (agent %s) is not saved outside its pod. Each save since %s failed. The agent works on. "+
				"If the pod ends before a save succeeds, the next agent starts without the turns since then. The error of the last save: %s",
			slot, token, since.Format(time.RFC3339), storetext.FarSideError(unsaved.Error))}); err != nil && !errors.Is(err, alertline.ErrNoTopic) {
		return false, err
	}
	if err := store.Transact(ctx, u.pool, func(ctx context.Context, tx pgx.Tx) error {
		_, err := u.records.MarkProcessed(ctx, tx, unsavedNoticeSource, event)
		return err
	}); err != nil {
		return false, fmt.Errorf("keep that the alert of the unsaved conversation of %s was raised: %w", token, err)
	}
	return false, nil
}

func unsavedEvent(token claim.Token, unsaved shimwire.LauncherUnsaved) string {
	return string(token) + "/" + unsaved.Since.UTC().Format(time.RFC3339Nano)
}

func (u *unsavedConversations) heard(ctx context.Context, tx pgx.Tx, token claim.Token, event string) (told, held bool, err error) {
	if told, err = u.records.Processed(ctx, tx, unsavedNoticeSource, event); err != nil || told {
		return told, false, err
	}
	err = tx.QueryRow(ctx, `select exists (select 1 from processed_events
		where source = $1 and starts_with(event_id, $2) and processed_at > now() - $3::interval)`,
		unsavedNoticeSource, string(token)+"/", unsavedNoticesApart).Scan(&held)
	return false, held, err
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
	if err := store.Transact(ctx, u.pool, func(ctx context.Context, tx pgx.Tx) error {
		kept = false
		event, told := unsavedEvent(token, unsaved), false
		var err error
		if told, held, err = u.heard(ctx, tx, token, event); err != nil || told || held {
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
		u.wake(issue, row.Kind)
	}
	return held, nil
}
