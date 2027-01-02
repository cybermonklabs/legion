package daemon

import (
	"context"
	"errors"
	"fmt"
	"log/slog"
	"maps"
	"net/url"
	"slices"
	"strconv"
	"strings"
	"sync"
	"time"

	"github.com/jackc/pgx/v5"

	"github.com/sjawhar/legion/daemon/internal/alertline"
	"github.com/sjawhar/legion/daemon/internal/claim"
	"github.com/sjawhar/legion/daemon/internal/record"
	"github.com/sjawhar/legion/daemon/internal/redact"
	"github.com/sjawhar/legion/daemon/internal/shimwire"
	"github.com/sjawhar/legion/daemon/internal/store"
	"github.com/sjawhar/legion/daemon/internal/store/storetext"
	"github.com/sjawhar/legion/daemon/internal/taskway"
)

const (
	unsavedNoticeSource     = "conversation-unsaved"
	unsavedBeganSource      = "conversation-unsaved-began"
	unsavedOpenSource       = "conversation-unsaved-open"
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
	unsavedHeard   = shimwire.LauncherReconnectCap + 5*time.Second
)

const unsavedErrorKept = 500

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

	projectToken string

	mu         sync.Mutex
	told       map[claim.Token]string
	recovering map[string]bool
	unreported map[string]bool

	keeping, raising sync.Mutex
}

func (w *workflowRuntime) unsavedConversations(st *store.Store) *unsavedConversations {
	after := w.recheckAfter
	if after == nil {
		after = time.After
	}
	return &unsavedConversations{life: w.lifetime(), pool: st.Pool(), records: record.NewStore(), now: w.clockNow, after: after,
		wake: w.wakeOutbox, log: w.log, project: w.dispatchProject, projectToken: w.projectID, alert: w.alerts.Deliver,
		told: map[claim.Token]string{}, recovering: map[string]bool{}, unreported: map[string]bool{}}
}

func (u *unsavedConversations) resume(ctx context.Context) error {
	var open []string
	if err := store.TransactWith(ctx, u.pool, pgx.TxOptions{AccessMode: pgx.ReadOnly}, func(ctx context.Context, tx pgx.Tx) error {
		rows, err := tx.Query(ctx, `select event_id from processed_events where source = $1 order by processed_at, event_id`, unsavedOpenSource)
		if err != nil {
			return err
		}
		open, err = pgx.CollectRows(rows, pgx.RowTo[string])
		return err
	}); err != nil {
		return fmt.Errorf("read the unsaved conversations that wait for a decision: %w", err)
	}
	for _, row := range open {
		token, run, unsaved, err := readOpenUnsaved(row)
		if err != nil {
			u.log.Error("legion daemon cannot read an unsaved conversation that waits for a decision, so nobody hears of it", "row", row, "error", err)
			continue
		}
		if project, _ := token.Project(); project == u.projectToken {
			u.take(token, run, unsaved, false)
		}
	}
	return nil
}

func (u *unsavedConversations) tell(token claim.Token, run taskway.Run, unsaved shimwire.LauncherUnsaved) {
	u.take(token, run, unsaved, true)
}

func (u *unsavedConversations) take(token claim.Token, run taskway.Run, unsaved shimwire.LauncherUnsaved, reported bool) {
	issue, ofIssue := token.IssueKey()
	event := unsavedEvent(unsavedRunPrefix(token, run), unsaved.Since)
	u.mu.Lock()
	taken := u.told[token] == event
	u.told[token] = event
	if reported {
		delete(u.unreported, event)
	} else {
		u.unreported[event] = true
	}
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
			case <-u.after(max(min(unsavedCounted-u.now().Sub(unsaved.Since), unsavedCounted), unsavedHeard)):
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
	if err := store.TransactWith(ctx, u.pool, pgx.TxOptions{AccessMode: pgx.ReadOnly}, func(ctx context.Context, tx pgx.Tx) error {
		return tx.QueryRow(ctx, `select exists (select 1 from processed_events where source = $1 and event_id = $2),
			exists (select 1 from processed_events where source = $1 and starts_with(event_id, $3) and processed_at > now() - $4::interval)`,
			unsavedNoticeSource, event, string(token)+"/", unsavedNoticesApart).Scan(&told, &held)
	}); err != nil {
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

func openUnsaved(event, failed string) string {
	return event + " " + redact.Runes(storetext.Text(failed), unsavedErrorKept)
}

func readOpenUnsaved(row string) (claim.Token, taskway.Run, shimwire.LauncherUnsaved, error) {
	event, failed, _ := strings.Cut(row, " ")
	parts := strings.Split(event, "/")
	if len(parts) != 4 {
		return "", taskway.Run{}, shimwire.LauncherUnsaved{}, fmt.Errorf("%q names no agent, generation, pod and time", event)
	}
	generation, generationErr := strconv.ParseUint(parts[1], 10, 64)
	pod, podErr := url.PathUnescape(parts[2])
	since, sinceErr := time.Parse(time.RFC3339Nano, parts[3])
	return claim.Token(parts[0]), taskway.Run{Generation: generation, PodUID: pod}, shimwire.LauncherUnsaved{Since: since, Error: failed},
		errors.Join(generationErr, podErr, sinceErr)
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
			delete from processed_events where source in ($1, $6)
			and (split_part(event_id, ' ', 1) = any($2::text[]) or ($3 and starts_with(event_id, $4))) returning split_part(event_id, ' ', 1) as failure
		)
		insert into processed_events (source, event_id)
		select $5::text, failure from cleared union select $5::text, unnest($2::text[]) on conflict do nothing`,
			unsavedBeganSource, events, wholeRun, prefix, unsavedRecoveredSource, unsavedOpenSource)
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
	event, since := unsavedEvent(prefix, unsaved.Since), unsaved.Since.Truncate(time.Microsecond)
	return store.Transact(ctx, u.pool, func(ctx context.Context, tx pgx.Tx) error {
		if saved, err := u.began(ctx, tx, event, unsaved.Since); err != nil || saved {
			return err
		}
		if _, err := tx.Exec(ctx, `with saved as (
			delete from processed_events where source in ($1, $2) and starts_with(event_id, $3) and processed_at < $4
			returning split_part(event_id, ' ', 1) as failure
		)
		insert into processed_events (source, event_id) select distinct $5::text, failure from saved on conflict do nothing`,
			unsavedBeganSource, unsavedOpenSource, prefix, since, unsavedRecoveredSource); err != nil {
			return err
		}
		if err := closeUnsaved(ctx, tx, event); err != nil {
			return err
		}
		_, err := tx.Exec(ctx, `insert into processed_events (source, event_id, processed_at) select $1::text, $2::text, $3::timestamptz
			where not exists (select 1 from processed_events where source in ($4, $5) and event_id = $6)`,
			unsavedOpenSource, openUnsaved(event, unsaved.Error), since, unsavedNoticeSource, unsavedControllerSource, event)
		return err
	})
}

func closeUnsaved(ctx context.Context, tx pgx.Tx, event string) error {
	_, err := tx.Exec(ctx, `delete from processed_events where source = $1 and starts_with(event_id, $2)`, unsavedOpenSource, event+" ")
	return err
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

type unsavedDecision struct {
	held   bool
	group  []string
	queued record.OutboxKind
}

func (u *unsavedConversations) keep(ctx context.Context, issue string, token claim.Token, run taskway.Run, unsaved shimwire.LauncherUnsaved) (held bool, err error) {
	u.keeping.Lock()
	defer u.keeping.Unlock()
	prefix := unsavedRunPrefix(token, run)
	if err := u.clearSaved(ctx, prefix); err != nil {
		return false, err
	}
	event := unsavedEvent(prefix, unsaved.Since)
	var decided unsavedDecision
	if err := store.Transact(ctx, u.pool, func(ctx context.Context, tx pgx.Tx) (err error) {
		if decided, err = u.decide(ctx, tx, issue, token, event, unsaved); err != nil || decided.held {
			return err
		}
		return closeUnsaved(ctx, tx, event)
	}); err != nil {
		return false, fmt.Errorf("keep the notice of the unsaved conversation of %s: %w", token, err)
	}
	u.mu.Lock()
	for _, failure := range decided.group {
		agent, _, _ := strings.Cut(failure, "/")
		if token := claim.Token(agent); u.told[token] == failure {
			delete(u.told, token)
		}
	}
	u.mu.Unlock()
	if decided.queued != "" {
		u.wake(issue, decided.queued)
	}
	return decided.held, nil
}

func (u *unsavedConversations) decide(ctx context.Context, tx pgx.Tx, issue string, token claim.Token, event string, unsaved shimwire.LauncherUnsaved) (unsavedDecision, error) {
	named, err := u.records.Processed(ctx, tx, unsavedControllerSource, event)
	if err != nil || named {
		return unsavedDecision{}, err
	}
	saved, err := u.began(ctx, tx, event, unsaved.Since)
	if err != nil || saved {
		return unsavedDecision{}, err
	}
	together, recovering, err := u.failingTogether(ctx, tx, event, unsaved.Since)
	if err != nil || recovering {
		return unsavedDecision{}, err
	}
	if len(together) > unsavedArchitectsHear {
		return u.keepForController(ctx, tx, issue, event, together, unsaved)
	}
	told, err := u.records.Processed(ctx, tx, unsavedNoticeSource, event)
	if err != nil || told {
		return unsavedDecision{}, err
	}
	var held bool
	if err := tx.QueryRow(ctx, `select exists (select 1 from processed_events
		where source in ($1, $2) and starts_with(event_id, $3) and processed_at > now() - $4::interval)`,
		unsavedNoticeSource, unsavedControllerSource, string(token)+"/", unsavedNoticesApart).Scan(&held); err != nil || held {
		return unsavedDecision{held: held}, err
	}
	if kept, err := u.records.MarkProcessed(ctx, tx, unsavedNoticeSource, event); err != nil || !kept {
		return unsavedDecision{}, err
	}
	row, err := record.NewWorkerWarningRow(ctx, tx, u.records, token, issue, u.architectReason(issue, token, event, unsaved), u.now().UTC())
	if err != nil {
		return unsavedDecision{}, err
	}
	return unsavedDecision{queued: record.OutboxKindNotice}, u.records.Enqueue(ctx, tx, row)
}

func (u *unsavedConversations) anyUnreported(failures ...string) bool {
	u.mu.Lock()
	defer u.mu.Unlock()
	return slices.ContainsFunc(failures, func(failure string) bool { return u.unreported[failure] })
}

func (u *unsavedConversations) architectReason(issue string, token claim.Token, event string, unsaved shimwire.LauncherUnsaved) string {
	slot, _ := token.Slot()
	said := "The conversation of the %s of %s (agent %s) is not saved outside its pod. Each save since %s failed. The agent works on. " +
		"If the pod ends before a save succeeds, the next agent starts without the turns since then. What the agent pushed is not affected. " +
		"You get no other notice while this lasts. The error of the last save: %s"
	if u.anyUnreported(event) {
		said = "The saves of the conversation of the %s of %s (agent %s) outside its pod failed since %s. The daemon restarted after it heard this, and the agent has not reported since: " +
			"its run ended, or its launcher has not connected again. So the daemon does not know whether a later save succeeded. " +
			"If none did, the next agent starts without the turns since then. What the agent pushed is not affected. " +
			"You get no other notice of this failure. The error of the last save that the daemon heard of: %s"
	}
	return fmt.Sprintf(said, slot, issue, token, unsaved.Since.UTC().Format(time.RFC3339), storetext.FarSideError(unsaved.Error))
}

func (u *unsavedConversations) keepForController(ctx context.Context, tx pgx.Tx, issue, event string, together []string, unsaved shimwire.LauncherUnsaved) (unsavedDecision, error) {
	var told, allNamed bool
	if err := tx.QueryRow(ctx, `select exists (select 1 from processed_events where source = $1 and event_id = any($2)),
		not exists (select 1 from unnest($2::text[]) failure where not exists (select 1 from processed_events
			where source = $1 and starts_with(event_id, split_part(failure, '/', 1) || '/') and processed_at > now() - $3::interval))`,
		unsavedControllerSource, together, unsavedNoticesApart).Scan(&told, &allNamed); err != nil {
		return unsavedDecision{}, err
	}
	if told {
		_, err := tx.Exec(ctx, `insert into processed_events (source, event_id, processed_at)
			select $1::text, $2::text, max(processed_at) from processed_events where source = $3 and event_id = any($4::text[]) on conflict do nothing`,
			unsavedNoticeSource, event, unsavedControllerSource, together)
		return unsavedDecision{}, err
	}
	if allNamed {
		return unsavedDecision{held: true, group: together}, nil
	}
	if _, err := tx.Exec(ctx, `insert into processed_events (source, event_id) select $1::text, unnest($2::text[])
		union all select $3::text, $4::text on conflict do nothing`, unsavedControllerSource, together, unsavedNoticeSource, event); err != nil {
		return unsavedDecision{}, err
	}
	described := make([]string, 0, len(together))
	for _, failure := range together {
		parts := strings.SplitN(failure, "/", 4)
		if len(parts) == 4 {
			failure = parts[0] + "/" + parts[3]
		}
		described = append(described, failure)
	}
	said := "The conversations of %d agents of this project are not saved outside their pods. Their saves began to fail within %d minutes, so look for one cause, such as the store of the conversations. " +
		"The agents work on. If a pod ends before a save succeeds, the next agent starts without the turns since then, so end none of these pods now. What the agents pushed is not affected. " +
		"The daemon tells nobody of more agents that begin to fail in these minutes. The agents, each with the time since when its saves fail: %s. The error of the last save: %s"
	if u.anyUnreported(together...) {
		said = "The saves of the conversations of %d agents of this project outside their pods failed. They began to fail within %d minutes, so look for one cause, such as the store of the conversations. " +
			"The daemon restarted after it heard this, and not each of these agents has reported since. So a run can have ended, and a later save can have succeeded. " +
			"Where none did, the next agent starts without the turns since then, so end none of these pods now. What the agents pushed is not affected. " +
			"The daemon tells nobody of more agents that begin to fail in these minutes. The agents, each with the time since when its saves failed: %s. The error of the last save that the daemon heard of: %s"
	}
	row, err := record.NewOutboxRow(issue, record.ControllerNotice{Kind: record.ConversationsUnsavedNotice, Reason: fmt.Sprintf(said,
		len(together), int(unsavedTogether.Minutes()), strings.Join(described, ", "), storetext.FarSideError(unsaved.Error))}, u.now().UTC())
	if err != nil {
		return unsavedDecision{}, err
	}
	return unsavedDecision{queued: record.OutboxKindControllerNotice}, u.records.Enqueue(ctx, tx, row)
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
