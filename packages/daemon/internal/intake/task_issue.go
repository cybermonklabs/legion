package intake

import (
	"cmp"
	"context"
	"encoding/json"
	"fmt"
	"log/slog"
	"slices"
	"strings"
	"sync"

	"github.com/jackc/pgx/v5"
	"github.com/nats-io/nats.go"
	"github.com/nats-io/nats.go/jetstream"
	"github.com/sjawhar/envoy/dispatchwire/report"
	"github.com/sjawhar/envoy/subjectforms"
	"github.com/sjawhar/legion/daemon/internal/claim"
	"github.com/sjawhar/legion/daemon/internal/dispatch"
	"github.com/sjawhar/legion/daemon/internal/ghrepo"
	"github.com/sjawhar/legion/daemon/internal/record"
	"github.com/sjawhar/legion/daemon/internal/store"
)

type IssueHint struct {
	Issue     string
	Revision  int64
	Event     int64
	Kind      string
	Reload    bool
	Lifecycle bool
}

type TaskIssueLifecycle struct {
	RemovedLabel bool
	Parked       bool
	Resumed      bool
	Reopened     bool
}

type taskLifecyclePayload struct {
	Key               string   `json:"key"`
	Status            string   `json:"status"`
	Changed           []string `json:"changed"`
	StatusRole        string   `json:"status_role"`
	LegionLabelChange string   `json:"legion_label_change"`
}

func taskLifecyclePayloadOf(event dispatchEvent) (taskLifecyclePayload, error) {
	var payload taskLifecyclePayload
	err := json.Unmarshal(event.Payload, &payload)
	return payload, err
}

func taskIssueParked(status string) bool {
	return dispatch.Parked(status) || status == "triage"
}

func (p taskLifecyclePayload) canChangeWork() bool {
	return p.LegionLabelChange == "removed" ||
		statusChanged("issue.updated", p.Changed) && (taskIssueParked(p.Status) || p.Status == "todo")
}

type taskIssueEventReader func(context.Context, string, int64) (json.RawMessage, bool, error)

func readTaskIssueEvent(ctx context.Context, read taskIssueEventReader, hint IssueHint) (dispatchEvent, bool, error) {
	raw, found, err := read(ctx, hint.Issue, hint.Event)
	if err != nil || !found {
		return dispatchEvent{}, found, err
	}
	var event dispatchEvent
	if err := json.Unmarshal(raw, &event); err != nil {
		return dispatchEvent{}, false, fmt.Errorf("decode Dispatch event %d: %w", hint.Event, err)
	}
	if event.ID != hint.Event || event.Seq != hint.Revision || event.Type != hint.Kind || event.IssueKey != hint.Issue {
		return dispatchEvent{}, false, fmt.Errorf("Dispatch event %d does not match the notification for %s at revision %d", hint.Event, hint.Issue, hint.Revision)
	}
	return event, true, nil
}

// ReadTaskIssueFact reads an actionable event by its stored identity before applying it.
func ReadTaskIssueFact(ctx context.Context, read taskIssueEventReader, hint IssueHint) (Fact, error) {
	event, found, err := readTaskIssueEvent(ctx, read, hint)
	if err != nil || !found {
		return nil, err
	}
	return taskCloseFactOf(event)
}

func taskCloseFactOf(event dispatchEvent) (Fact, error) {
	var unread []string
	fact, err := decodeDispatchEvent(event, &unread)
	if result, ok := fact.(DispatchResultChanged); ok {
		result.RecordedAt = event.CreatedAt
		fact = result
	}
	return fact, err
}

// ReadTaskIssueLifecycle takes the transition from the event Dispatch committed.
func ReadTaskIssueLifecycle(ctx context.Context, read taskIssueEventReader, hint IssueHint) (TaskIssueLifecycle, DispatchIssue, error) {
	if !hint.Lifecycle || hint.Kind != "issue.updated" {
		return TaskIssueLifecycle{}, DispatchIssue{}, nil
	}
	event, found, err := readTaskIssueEvent(ctx, read, hint)
	if err != nil || !found {
		return TaskIssueLifecycle{}, DispatchIssue{}, err
	}
	payload, err := taskLifecyclePayloadOf(event)
	if err != nil {
		return TaskIssueLifecycle{}, DispatchIssue{}, fmt.Errorf("decode the issue of Dispatch lifecycle event %d: %w", hint.Event, err)
	}
	if payload.Key != hint.Issue {
		return TaskIssueLifecycle{}, DispatchIssue{}, fmt.Errorf("Dispatch lifecycle event %d does not match the notification for %s at revision %d", hint.Event, hint.Issue, hint.Revision)
	}
	var unread []string
	fact, err := decodeDispatchEvent(event, &unread)
	if err != nil {
		return TaskIssueLifecycle{}, DispatchIssue{}, err
	}
	issue, ok := fact.(DispatchIssue)
	if !ok {
		return TaskIssueLifecycle{}, DispatchIssue{}, fmt.Errorf("Dispatch lifecycle event %d carries no issue fact", hint.Event)
	}
	if payload.LegionLabelChange == "removed" {
		return TaskIssueLifecycle{RemovedLabel: true}, issue, nil
	}
	if !statusChanged(event.Type, payload.Changed) {
		return TaskIssueLifecycle{}, issue, nil
	}
	personOrController := personOf(dispatch.Actor(event.Actor)) != "" || payload.StatusRole == "controller"
	return TaskIssueLifecycle{
		Parked:   personOrController && taskIssueParked(payload.Status),
		Resumed:  personOrController && payload.Status == "todo",
		Reopened: personOrController && payload.Status == "todo" && slices.Contains(payload.Changed, "closed_at"),
	}, issue, nil
}

// TaskCloseObservation is a stored close or check result in one issue's closed period.
type TaskCloseObservation struct {
	Event int64
	Fact  Fact
}

// ReadTaskClosedPeriod reads only the final verified closed period through the requested revision.
func ReadTaskClosedPeriod(ctx context.Context, read func(context.Context, string, int64) (dispatch.EventPage, error), issue string, after, through int64, closed bool) ([]TaskCloseObservation, error) {
	var facts []TaskCloseObservation
	for after < through {
		page, err := read(ctx, issue, after)
		if err != nil {
			return nil, err
		}
		for _, raw := range page.Events {
			var event dispatchEvent
			if err := json.Unmarshal(raw, &event); err != nil {
				return nil, err
			}
			if event.Seq > through {
				return facts, nil
			}
			if event.ID <= 0 || event.IssueKey != issue {
				return nil, fmt.Errorf("Dispatch returned event %d of %s while reading the closed period of %s", event.ID, event.IssueKey, issue)
			}
			switch event.Type {
			case "issue.closed", "issue.updated":
				fact, err := taskCloseFactOf(event)
				if err != nil {
					return nil, err
				}
				status := fact.(DispatchIssue)
				if status.StatusChanged && status.Status != record.DoneStatus {
					facts, closed = nil, false
				}
				if event.Type == "issue.closed" {
					facts, closed = nil, status.VerifiedCloseAt != nil
					if closed {
						facts = append(facts, TaskCloseObservation{Event: event.ID, Fact: fact})
					}
				}
			case "result.recorded":
				if !closed {
					continue
				}
				fact, err := taskCloseFactOf(event)
				if err != nil {
					return nil, err
				}
				if fact.(DispatchResultChanged).Verdict == "fail" {
					facts = append(facts, TaskCloseObservation{Event: event.ID, Fact: fact})
				}
			}
		}
		if !page.More {
			break
		}
		after = page.Last
	}
	return facts, nil
}

func taskIssueHint(project string, message jetstream.Msg, outsideIssue func(string) bool) (IssueHint, bool, error) {
	key, _, named := subjectforms.IssueEventKey(message.Subject())
	if !named || !projectIssueKey(key, project) && (outsideIssue == nil || !outsideIssue(key)) {
		return IssueHint{}, false, nil
	}
	var envelope envoyEnvelope
	if err := json.Unmarshal(message.Data(), &envelope); err != nil {
		return IssueHint{}, true, fmt.Errorf("read the Dispatch notification: %w", err)
	}
	if err := envelope.valid(); err != nil {
		return IssueHint{}, true, err
	}
	var event dispatchEvent
	if err := json.Unmarshal([]byte(envelope.Payload), &event); err != nil {
		return IssueHint{}, true, fmt.Errorf("read the issue revision of the Dispatch notification: %w", err)
	}
	id, namesStored := dispatchEventNumber(envelope.EventID)
	if !namesStored || envelope.Source != "dispatch" || id != event.ID || event.IssueKey != key {
		return IssueHint{}, true, fmt.Errorf("the Dispatch notification does not name an event for %s", key)
	}
	hint := IssueHint{Issue: key, Revision: event.Seq, Event: id, Kind: event.Type}
	dependencySubject := strings.HasSuffix(message.Subject(), "."+report.TaskDependencyChangedEvent)
	if dependencySubject || event.Type == report.TaskDependencyChangedEvent {
		var dependency report.TaskDependencyWake
		if err := json.Unmarshal([]byte(envelope.Payload), &dependency); err != nil {
			return IssueHint{}, true, fmt.Errorf("read the affected issue of the Dispatch dependency notification: %w", err)
		}
		expected := "notifications.dispatch.issue." + dependency.Project + "." + dependency.IssueKey + "." + report.TaskDependencyChangedEvent
		if !projectIssueKey(key, dependency.Project) || dependency.Type != report.TaskDependencyChangedEvent ||
			event.Seq != 0 || message.Subject() != expected || envelope.Topic != expected {
			return IssueHint{}, true, fmt.Errorf("the Dispatch dependency notification does not name the affected issue %s", key)
		}
		hint.Reload = true
		return hint, true, nil
	}
	if event.Type == "" || event.Seq <= 0 {
		return IssueHint{}, true, fmt.Errorf("the Dispatch notification does not name an issue revision for %s", key)
	}
	switch event.Type {
	case "workflow.task.changed", "check.state_changed", "issue.pull_request_attribution_changed", "pull_request.finalized":
		hint.Reload = true
	case "issue.updated":
		payload, err := taskLifecyclePayloadOf(event)
		if err != nil {
			return IssueHint{}, true, fmt.Errorf("read the potential lifecycle change of %s: %w", key, err)
		}
		hint.Lifecycle = payload.canChangeWork()
	}
	return hint, true, nil
}

func (c *Consumers) handoffIssue(ctx context.Context, message jetstream.Msg, progress *consumerProgress) bool {
	handoff := c.spec.HandoffIssue
	if handoff == nil || progress != c.progress.dispatch {
		return false
	}
	hint, ours, err := taskIssueHint(c.spec.Project, message, c.spec.OutsideIssue)
	if !ours {
		return false
	}
	if err != nil {
		logMessage(c.spec.Logger, slog.LevelWarn, "intake: refused an invalid issue notification", message, "error", err)
		if c.spec.DispatchGap != nil {
			c.spec.DispatchGap()
		}
		if ackMessage(c.spec.Logger, message) {
			progress.handle(c.spec.Clock.Now())
		}
		return true
	}
	complete := func(err error) {
		if ctx.Err() != nil {
			return
		}
		if err != nil {
			logMessage(c.spec.Logger, slog.LevelWarn, "intake: the issue worker could not settle the notification", message,
				"issue", hint.Issue, "revision", hint.Revision, "event", hint.Event, "error", err)
			c.returnDispatchMessage(message)
			return
		}
		if ackMessage(c.spec.Logger, message) {
			progress.handle(c.spec.Clock.Now())
		}
	}
	if !handoff(ctx, hint, complete) {
		c.returnDispatchMessage(message)
	}
	return true
}

func (c *Consumers) returnDispatchMessage(message jetstream.Msg) {
	if err := message.NakWithDelay(c.spec.NakDelay); err != nil {
		logMessage(c.spec.Logger, slog.LevelWarn, "intake: could not return a Dispatch notification to JetStream", message, "error", err)
	}
}

type taskStreamGaps struct {
	mu          sync.Mutex
	first, last uint64
	wake        chan struct{}
}

func (g *taskStreamGaps) enqueue(first, last uint64) {
	g.mu.Lock()
	if g.first == 0 {
		g.first = first
	}
	g.last = last
	g.mu.Unlock()
	select {
	case g.wake <- struct{}{}:
	default:
	}
}

func (c *Consumers) watchTaskStreamGaps(ctx context.Context, closed <-chan struct{}, gaps *taskStreamGaps) {
	for {
		select {
		case <-ctx.Done():
			return
		case <-closed:
			return
		case <-gaps.wake:
		}
		gaps.mu.Lock()
		first, last := gaps.first, gaps.last
		gaps.first, gaps.last = 0, 0
		gaps.mu.Unlock()
		if first == 0 {
			continue
		}
		missing, err := c.taskStreamSequenceMissing(ctx, first, last)
		if ctx.Err() != nil {
			return
		}
		if err != nil {
			c.spec.Logger.Warn("intake: could not check for missing Dispatch stream sequences", "first", first, "last", last, "error", err)
		}
		if missing || err != nil {
			c.spec.DispatchGap()
		}
	}
}

func (c *Consumers) taskStreamSequenceMissing(ctx context.Context, first, last uint64) (bool, error) {
	stream, err := c.js.Stream(ctx, notificationStream)
	if err != nil {
		return false, err
	}
	state := stream.CachedInfo().State
	if state.FirstSeq > first {
		return true, nil
	}
	// A subject filter skips stored messages. Only missing stream sequences require a roster read.
	if state.NumDeleted == 0 {
		return false, nil
	}
	info, err := stream.Info(ctx, jetstream.WithDeletedDetails(true))
	if err != nil {
		return false, err
	}
	state = info.State
	return state.FirstSeq > first || state.NumDeleted > len(state.Deleted) ||
		slices.ContainsFunc(state.Deleted, func(sequence uint64) bool { return first <= sequence && sequence <= last }), nil
}

func (c *Consumers) checkTaskDispatchPosition(ctx context.Context) {
	if c.spec.HandoffIssue == nil || c.spec.DispatchGap == nil {
		return
	}
	c.mu.Lock()
	consumer := c.dispatch
	c.mu.Unlock()
	tail, streamErr := c.DispatchTarget(ctx)
	info, consumerErr := consumer.Info(ctx)
	if err := cmp.Or(streamErr, consumerErr); err != nil {
		if ctx.Err() == nil {
			c.spec.Logger.Warn("intake: could not compare the Dispatch consumer with the stream", "error", err)
		}
	} else if info.Delivered.Stream > uint64(tail) {
		c.spec.Logger.Warn("intake: the Dispatch consumer position is beyond the stream", "delivered", info.Delivered.Stream, "last", tail)
	}
	c.spec.DispatchGap()
}

func (c *Consumers) WatchTaskDispatchConnection(ctx context.Context) {
	conn := c.js.Conn()
	if names, ok := c.names.(*durableNames); ok {
		c.mu.Lock()
		physical := c.dispatch.CachedInfo().Name
		c.mu.Unlock()
		js, err := names.on(ctx, physical)
		if err != nil {
			c.spec.Logger.Warn("intake: could not observe the Dispatch consumer's connection", "error", err)
		} else {
			conn = js.Conn()
		}
	}
	states := conn.StatusChanged(nats.CONNECTED, nats.CLOSED)
	defer conn.RemoveStatusListener(states)
	c.checkTaskDispatchPosition(ctx)
	for {
		select {
		case <-ctx.Done():
			return
		case state, open := <-states:
			if !open || state == nats.CLOSED {
				return
			}
			c.checkTaskDispatchPosition(ctx)
		}
	}
}

func (r consumerRun) acknowledgeTaskSource(ctx context.Context, message jetstream.Msg, metadata *jetstream.MsgMetadata, decoded decodedMessage, failed bool) bool {
	if r.spec.HandoffIssue == nil {
		return acknowledged(ctx, message, metadata, r, failed, true)
	}
	hint, err := r.sourceIssueHint(ctx, decoded.Fact)
	if err != nil {
		r.returnTaskSource(message, err)
		return false
	}
	if !projectIssueKey(hint.Issue, r.spec.Project) {
		return acknowledged(ctx, message, metadata, r, failed, true)
	}
	if !r.spec.HandoffIssue(ctx, hint, func(err error) {
		if ctx.Err() != nil {
			return
		}
		if err != nil {
			r.returnTaskSource(message, err)
			return
		}
		acknowledged(ctx, message, metadata, r, failed, true)
	}) {
		r.returnTaskSource(message, nil)
	}
	return false
}

func (r consumerRun) sourceIssueHint(ctx context.Context, fact Fact) (IssueHint, error) {
	switch f := fact.(type) {
	case ListenerWake:
		token := claim.Token(f.Role)
		issue, _ := token.Issue()
		project, _ := token.Project()
		if f.Kind == ListenerWakeRole && f.Kept && strings.EqualFold(project, r.spec.Project) {
			return IssueHint{Issue: issue, Kind: ListenerWakeRole, Reload: true}, nil
		}
	case PullRequestReview:
		return r.pullRequestIssueHint(ctx, f.Repo, f.Number, "github.review")
	case PullRequestMerged:
		read, cancel := context.WithTimeout(ctx, r.spec.HandlerLimit)
		defer cancel()
		return selectedTaskMergeHint(read, r.spec, r.pool, f)
	case PullRequestOpened:
		return r.pullRequestIssueHint(ctx, f.Repo, f.Number, "github.pull_request_opened")
	case PullRequestSynchronized:
		return r.pullRequestIssueHint(ctx, f.Repo, f.Number, "github.pull_request_synchronized")
	case PullRequestDraft:
		return r.pullRequestIssueHint(ctx, f.Repo, f.Number, "github.pull_request_draft")
	}
	return IssueHint{}, nil
}

func (r consumerRun) pullRequestIssueHint(ctx context.Context, repo string, number int, kind string) (IssueHint, error) {
	read, cancel := context.WithTimeout(ctx, r.spec.HandlerLimit)
	defer cancel()
	return pullRequestIssueHint(read, r.pool, r.spec.Renames, repo, number, kind)
}

func pullRequestIssueHint(ctx context.Context, pool store.TxPool, renames ghrepo.Renames, repo string, number int, kind string) (IssueHint, error) {
	pr, err := store.ReadOnly(ctx, pool, "read the issue of a GitHub pull request", func(ctx context.Context, tx pgx.Tx) (*record.PullRequest, error) {
		return ghrepo.Under(renames, repo, func(name string) (*record.PullRequest, error) {
			return record.NewStore().PullRequestRowByNumber(ctx, tx, name, number)
		})
	})
	if err != nil || pr == nil {
		return IssueHint{}, err
	}
	return IssueHint{Issue: pr.Issue, Kind: kind, Reload: true}, nil
}

func prepareTaskMerge(ctx context.Context, spec ConsumerSpec, pool store.TxPool, fact Fact) (Fact, error) {
	merge, ok := fact.(PullRequestMerged)
	if !ok {
		return fact, nil
	}
	hint, err := selectedTaskMergeHint(ctx, spec, pool, merge)
	merge.TaskIssue = hint.Issue
	return merge, err
}

func selectedTaskMergeHint(ctx context.Context, spec ConsumerSpec, pool store.TxPool, merge PullRequestMerged) (IssueHint, error) {
	if spec.SelectedTaskWorkflow == nil {
		return IssueHint{}, nil
	}
	hint, err := pullRequestIssueHint(ctx, pool, spec.Renames, merge.Repo, merge.Number, "github.pull_request_merged")
	if err != nil || !projectIssueKey(hint.Issue, spec.Project) {
		return IssueHint{}, err
	}
	selected, err := spec.SelectedTaskWorkflow(ctx, hint.Issue)
	if err != nil || !selected {
		return IssueHint{}, err
	}
	return hint, nil
}

func (r consumerRun) returnTaskSource(message jetstream.Msg, cause error) {
	if cause != nil {
		logMessage(r.spec.Logger, slog.LevelWarn, "intake: could not reconcile the issue affected by a retained event", message, "error", cause)
	}
	if err := message.NakWithDelay(r.spec.NakDelay); err != nil {
		logMessage(r.spec.Logger, slog.LevelWarn, "intake: could not return the retained event to JetStream", message, "error", err)
	}
}
