package daemon

import (
	"context"
	"errors"
	"fmt"
	"log/slog"
	"maps"
	"net/url"
	"slices"
	"strings"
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

const (
	unsavedCounted = 100 * time.Second
	unsavedHeard   = 35 * time.Second
)

type unsavedOfRun struct {
	run        taskway.Run
	connection uint64
	unsaved    *shimwire.LauncherUnsaved
}

func (t *taskwayRuns) unsavedConversation(token claim.Token, run taskway.Run, connection uint64, agent *shimwire.LauncherAgent) {
	if agent == nil {
		return
	}
	t.mu.Lock()
	tell := t.tellUnsaved
	if tell != nil && !currentUnsavedRun(t.runs, token, run) {
		t.mu.Unlock()
		return
	}
	held, known := t.unsaved[token]
	if known && (held.run.Generation > run.Generation || (held.run == run && held.connection > connection)) {
		t.mu.Unlock()
		return
	}
	if t.unsaved == nil {
		t.unsaved = map[claim.Token]unsavedOfRun{}
	}
	t.unsaved[token] = unsavedOfRun{run: run, connection: connection, unsaved: agent.Unsaved}
	if agent.Unsaved == nil {
		if t.clearUnsaved != nil {
			switch {
			case !known || held.run != run:
				t.clearUnsaved(token, run, nil)
			case held.unsaved != nil:
				t.clearUnsaved(token, run, held.unsaved)
			}
		}
		t.mu.Unlock()
		return
	}
	t.mu.Unlock()
	if tell != nil {
		tell(token, run, *agent.Unsaved)
	}
}

func currentUnsavedRun(runs *taskway.Registry, token claim.Token, run taskway.Run) bool {
	if runs == nil {
		return false
	}
	ordered, ok := runs.AgentRun(token)
	return ok && ordered == run
}

func (t *taskwayRuns) tellsUnsaved(tell func(claim.Token, taskway.Run, shimwire.LauncherUnsaved), clear func(claim.Token, taskway.Run, *shimwire.LauncherUnsaved)) {
	t.mu.Lock()
	t.tellUnsaved, t.clearUnsaved = tell, clear
	held := slices.Collect(maps.Keys(t.unsaved))
	t.mu.Unlock()
	for _, token := range held {
		t.mu.Lock()
		one, still := t.unsaved[token]
		runs := t.runs
		if !still || !currentUnsavedRun(runs, token, one.run) {
			t.mu.Unlock()
			continue
		}
		if one.unsaved == nil {
			if clear != nil {
				clear(token, one.run, nil)
			}
			t.mu.Unlock()
			continue
		}
		t.mu.Unlock()
		tell(token, one.run, *one.unsaved)
	}
}

type unsavedConversations struct {
	life    context.Context
	pool    *store.Pool
	records record.Store
	now     func() time.Time
	after   func(time.Duration) <-chan time.Time
	wake    func(issue string, kind record.OutboxKind)
	log     *slog.Logger
	project string
	alert   func(context.Context, alertline.Alert) error

	mu         sync.Mutex
	told       map[claim.Token]string
	recovering map[string]bool

	keeping, raising sync.Mutex
}

func (w *workflowRuntime) unsavedConversations(st *store.Store) *unsavedConversations {
	return &unsavedConversations{life: w.lifetime(), pool: st.Pool(), records: record.NewStore(), now: w.clockNow, after: time.After,
		wake: w.wakeOutbox, log: w.log, project: w.dispatchProject, alert: w.alerts.Deliver,
		told: map[claim.Token]string{}, recovering: map[string]bool{}}
}

func (u *unsavedConversations) tell(token claim.Token, run taskway.Run, unsaved shimwire.LauncherUnsaved) {
	issue, ofIssue := token.IssueKey()
	event := unsavedEvent(unsavedRunPrefix(token, run), unsaved.Since)
	u.mu.Lock()
	taken := u.told[token] == event
	u.told[token] = event
	u.mu.Unlock()
	if taken {
		return
	}
	what, send := "tell the architect of a conversation that is not saved", func(ctx context.Context) (bool, error) {
		return u.keep(ctx, issue, token, run, unsaved)
	}
	if !ofIssue {
		what, send = "raise the alert of a conversation that is not saved", func(ctx context.Context) (bool, error) {
			return u.raise(ctx, token, event, unsaved)
		}
	}
	go func() {
		if ofIssue {
			retryUntilApplied(u.life, u.log, alertRetryFirst, alertRetryMost, "count a conversation that is not saved", func(ctx context.Context) error {
				return u.count(ctx, token, run, unsaved)
			})
			select {
			case <-u.life.Done():
				return
			case <-u.after(min(max(unsavedCounted-u.now().Sub(unsaved.Since), unsavedHeard), unsavedCounted)):
			}
		}
		retryUntilApplied(u.life, u.log, alertRetryFirst, alertRetryMost, what, func(ctx context.Context) error {
			held, err := send(ctx)
			if err == nil && held {
				u.mu.Lock()
				if u.told[token] == event {
					delete(u.told, token)
				}
				u.mu.Unlock()
			}
			return err
		})
	}()
}

func (u *unsavedConversations) raise(ctx context.Context, token claim.Token, event string, unsaved shimwire.LauncherUnsaved) (held bool, err error) {
	u.raising.Lock()
	defer u.raising.Unlock()
	var told bool
	if err := u.pool.QueryRow(ctx, `select exists (select 1 from processed_events where source = $1 and event_id = $2),
		exists (select 1 from processed_events where source = $1 and starts_with(event_id, $3) and processed_at > now() - $4::interval)`,
		unsavedNoticeSource, event, string(token)+"/", unsavedNoticesApart).Scan(&told, &held); err != nil {
		return false, fmt.Errorf("read the alerts of the unsaved conversation of %s: %w", token, err)
	}
	if told || held {
		return held && !told, nil
	}
	slot, _ := token.Slot()
	if err := u.alert(ctx, alertline.Alert{Project: u.project, Kind: unsavedNoticeSource, Issue: u.project, Role: string(slot),
		Key: unsavedNoticeSource + "/" + event, Text: fmt.Sprintf(
			"The conversation of the %s (agent %s) is not saved outside its pod. Each save since %s failed. The agent works on. "+
				"If the pod ends before a save succeeds, the next agent starts without the turns since then. The error of a failed save: %s",
			slot, token, unsaved.Since.UTC().Format(time.RFC3339), storetext.FarSideError(unsaved.Error))}); err != nil && !errors.Is(err, alertline.ErrNoTopic) {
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

func unsavedRunPrefix(token claim.Token, run taskway.Run) string {
	return fmt.Sprintf("%s/%d/%s/", token, run.Generation, url.PathEscape(run.PodUID))
}

func unsavedEvent(prefix string, since time.Time) string {
	return prefix + since.UTC().Format(time.RFC3339Nano)
}

func (u *unsavedConversations) recovered(token claim.Token, run taskway.Run, unsaved *shimwire.LauncherUnsaved) {
	if _, ofIssue := token.IssueKey(); !ofIssue {
		return
	}
	prefix := unsavedRunPrefix(token, run)
	event := prefix
	if unsaved != nil {
		event = unsavedEvent(prefix, unsaved.Since)
	}
	u.mu.Lock()
	u.recovering[event] = true
	u.mu.Unlock()
	go retryUntilApplied(u.life, u.log, alertRetryFirst, alertRetryMost, "clear a saved conversation from the count", func(ctx context.Context) error {
		u.keeping.Lock()
		defer u.keeping.Unlock()
		return u.clearSaved(ctx, prefix)
	})
}

func (u *unsavedConversations) clearSaved(ctx context.Context, prefix string) error {
	u.mu.Lock()
	wholeRun := u.recovering[prefix]
	var events []string
	for event := range u.recovering {
		if event != prefix && strings.HasPrefix(event, prefix) {
			events = append(events, event)
		}
	}
	u.mu.Unlock()
	if len(events) == 0 && !wholeRun {
		return nil
	}
	if err := store.Transact(ctx, u.pool, func(ctx context.Context, tx pgx.Tx) error {
		_, err := tx.Exec(ctx, `with cleared as (
			delete from processed_events where source = $1
			and (event_id = any($2::text[]) or ($3 and starts_with(event_id, $4))) returning event_id
		)
		insert into processed_events (source, event_id)
		select $5::text, event_id from cleared union select $5::text, unnest($2::text[]) on conflict do nothing`,
			unsavedBeganSource, events, wholeRun, prefix, unsavedRecoveredSource)
		return err
	}); err != nil {
		return err
	}
	u.mu.Lock()
	for _, event := range events {
		delete(u.recovering, event)
	}
	if wholeRun {
		delete(u.recovering, prefix)
	}
	u.mu.Unlock()
	return nil
}

func (u *unsavedConversations) count(ctx context.Context, token claim.Token, run taskway.Run, unsaved shimwire.LauncherUnsaved) error {
	u.keeping.Lock()
	defer u.keeping.Unlock()
	prefix := unsavedRunPrefix(token, run)
	if err := u.clearSaved(ctx, prefix); err != nil {
		return err
	}
	return store.Transact(ctx, u.pool, func(ctx context.Context, tx pgx.Tx) error {
		_, err := u.began(ctx, tx, unsavedEvent(prefix, unsaved.Since), unsaved.Since)
		return err
	})
}

func (u *unsavedConversations) began(ctx context.Context, tx pgx.Tx, event string, since time.Time) (saved bool, err error) {
	if saved, err = u.records.Processed(ctx, tx, unsavedRecoveredSource, event); err != nil || saved {
		return saved, err
	}
	if _, err := tx.Exec(ctx, `delete from processed_events where source = $1 and processed_at < $2`,
		unsavedBeganSource, since.Add(-24*time.Hour)); err != nil {
		return false, err
	}
	_, err = tx.Exec(ctx, `insert into processed_events (source, event_id, processed_at) values ($1, $2, $3) on conflict do nothing`,
		unsavedBeganSource, event, since.Truncate(time.Microsecond))
	return false, err
}

func (u *unsavedConversations) failingStill(ctx context.Context, tx pgx.Tx, event string, since time.Time) (together []string, saved bool, err error) {
	if saved, err = u.began(ctx, tx, event, since); err != nil || saved {
		return nil, saved, err
	}
	if together, saved, err = u.failingTogether(ctx, tx, event, since); err != nil || !saved {
		return together, false, err
	}
	_, err = tx.Exec(ctx, `delete from processed_events where source = $1 and event_id = $2`, unsavedBeganSource, event)
	return nil, true, err
}

func (u *unsavedConversations) keep(ctx context.Context, issue string, token claim.Token, run taskway.Run, unsaved shimwire.LauncherUnsaved) (held bool, err error) {
	slot, _ := token.Slot()
	since := unsaved.Since.UTC()
	reason := fmt.Sprintf(
		"The conversation of the %s of %s (agent %s) is not saved outside its pod. Each save since %s failed. The agent works on. "+
			"If the pod ends before a save succeeds, the next agent starts without the turns since then. What the agent pushed is not affected. "+
			"You get no other notice while this lasts. The error of the last save: %s",
		slot, issue, token, since.Format(time.RFC3339), storetext.FarSideError(unsaved.Error))
	u.keeping.Lock()
	defer u.keeping.Unlock()
	prefix := unsavedRunPrefix(token, run)
	if err := u.clearSaved(ctx, prefix); err != nil {
		return false, err
	}
	kept := false
	kind := record.OutboxKindNotice
	event := unsavedEvent(prefix, since)
	var heldGroup []string
	if err := store.Transact(ctx, u.pool, func(ctx context.Context, tx pgx.Tx) error {
		held, kept, kind = false, false, record.OutboxKindNotice
		heldGroup = nil
		told, err := u.records.Processed(ctx, tx, unsavedNoticeSource, event)
		if err != nil {
			return err
		}
		named, err := u.records.Processed(ctx, tx, unsavedControllerSource, event)
		if err != nil {
			return err
		}
		together, saved, err := u.failingStill(ctx, tx, event, since)
		if err != nil || saved {
			return err
		}
		if named {
			_, err := u.records.MarkProcessed(ctx, tx, unsavedNoticeSource, event)
			return err
		}
		if len(together) > unsavedArchitectsHear {
			kind = record.OutboxKindControllerNotice
			held, kept, err = u.keepForController(ctx, tx, issue, event, together, unsaved)
			if held {
				heldGroup = together
			}
			return err
		}
		if told {
			return nil
		}
		if err := tx.QueryRow(ctx, `select exists (select 1 from processed_events
			where source in ($1, $2) and starts_with(event_id, $3) and processed_at > now() - $4::interval)`,
			unsavedNoticeSource, unsavedControllerSource, string(token)+"/", unsavedNoticesApart).Scan(&held); err != nil || held {
			return err
		}
		if kept, err = u.records.MarkProcessed(ctx, tx, unsavedNoticeSource, event); err != nil || !kept {
			return err
		}
		row, err := record.NewWorkerWarningRow(ctx, tx, u.records, token, issue, reason, u.now().UTC())
		if err != nil {
			return err
		}
		return u.records.Enqueue(ctx, tx, row)
	}); err != nil {
		return false, fmt.Errorf("keep the notice of the unsaved conversation of %s: %w", token, err)
	}
	if len(heldGroup) != 0 {
		u.mu.Lock()
		for _, event := range heldGroup {
			agent, _, _ := strings.Cut(event, "/")
			token := claim.Token(agent)
			if u.told[token] == event {
				delete(u.told, token)
			}
		}
		u.mu.Unlock()
	}
	if kept {
		u.wake(issue, kind)
	}
	return held, nil
}

func (u *unsavedConversations) keepForController(ctx context.Context, tx pgx.Tx, issue, event string, together []string, unsaved shimwire.LauncherUnsaved) (held, kept bool, err error) {
	var told, named bool
	if err := tx.QueryRow(ctx, `select exists (select 1 from processed_events where source = $1 and event_id = any($2)),
		not exists (select 1 from unnest($2::text[]) failure where not exists (select 1 from processed_events
			where source = $1 and starts_with(event_id, split_part(failure, '/', 1) || '/') and processed_at > now() - $3::interval))`,
		unsavedControllerSource, together, unsavedNoticesApart).Scan(&told, &named); err != nil {
		return false, false, err
	}
	if told {
		_, err := u.records.MarkProcessed(ctx, tx, unsavedNoticeSource, event)
		return false, false, err
	}
	if named {
		return true, false, nil
	}
	if _, err := tx.Exec(ctx, `insert into processed_events (source, event_id) select $1::text, unnest($2::text[])
		union all select $3::text, $4::text on conflict do nothing`, unsavedControllerSource, together, unsavedNoticeSource, event); err != nil {
		return false, false, err
	}
	described := make([]string, 0, len(together))
	for _, failure := range together {
		parts := strings.SplitN(failure, "/", 4)
		if len(parts) == 4 {
			failure = parts[0] + "/" + parts[3]
		}
		described = append(described, failure)
	}
	row, err := record.NewOutboxRow(issue, record.ControllerNotice{Kind: record.ConversationsUnsavedNotice, Reason: fmt.Sprintf(
		"The conversations of %d agents of this project are not saved outside their pods. Their saves began to fail within %d minutes, so look for one cause, such as the store of the conversations. "+
			"The agents work on. If a pod ends before a save succeeds, the next agent starts without the turns since then, so end none of these pods now. What the agents pushed is not affected. "+
			"The daemon tells nobody of more agents that begin to fail in these minutes. The agents, each with the time since when its saves fail: %s. The error of the last save: %s",
		len(together), int(unsavedTogether.Minutes()), strings.Join(described, ", "), storetext.FarSideError(unsaved.Error))}, u.now().UTC())
	if err != nil {
		return false, false, err
	}
	return false, true, u.records.Enqueue(ctx, tx, row)
}

func (u *unsavedConversations) failingTogether(ctx context.Context, tx pgx.Tx, event string, since time.Time) ([]string, bool, error) {
	since = since.Truncate(time.Microsecond)
	rows, err := tx.Query(ctx, `select start.event_id, start.processed_at, covered.event_id is not null
		from processed_events start left join processed_events covered on covered.source = $4 and covered.event_id = start.event_id
		where start.source = $1 and start.processed_at between $2 and $3 order by start.processed_at, start.event_id`,
		unsavedBeganSource, since.Add(-unsavedTogether), since.Add(unsavedTogether), unsavedControllerSource)
	if err != nil {
		return nil, false, err
	}
	began, err := pgx.CollectRows(rows, pgx.RowToStructByPos[unsavedBegan])
	if err != nil {
		return nil, false, err
	}
	u.mu.Lock()
	recovering := u.recovering[event] || u.recovering[event[:strings.LastIndexByte(event, '/')+1]]
	began = slices.DeleteFunc(began, func(start unsavedBegan) bool {
		return u.recovering[start.Failure] || u.recovering[start.Failure[:strings.LastIndexByte(start.Failure, '/')+1]]
	})
	u.mu.Unlock()
	var most, mostUntold []string
	for i, first := range began {
		if first.At.After(since) {
			break
		}
		var failures []string
		covered := false
		agents := map[string]bool{}
		for _, next := range began[i:] {
			if next.At.Sub(first.At) > unsavedTogether {
				break
			}
			if agent, _, _ := strings.Cut(next.Failure, "/"); !agents[agent] {
				agents[agent] = true
				failures = append(failures, next.Failure)
				covered = covered || next.Covered
			}
		}
		if len(failures) > len(most) {
			most = failures
		}
		if !covered && len(failures) > len(mostUntold) {
			mostUntold = failures
		}
	}
	if len(mostUntold) > unsavedArchitectsHear {
		most = mostUntold
	}
	return most, recovering, nil
}

type unsavedBegan struct {
	Failure string
	At      time.Time
	Covered bool
}
