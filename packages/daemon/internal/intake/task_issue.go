package intake

import (
	"cmp"
	"context"
	"encoding/json"
	"fmt"
	"log/slog"
	"strings"

	"github.com/nats-io/nats.go"
	"github.com/nats-io/nats.go/jetstream"
	"github.com/sjawhar/envoy/dispatchwire/report"
	"github.com/sjawhar/envoy/subjectforms"
	"github.com/sjawhar/legion/daemon/internal/claim"
)

type IssueHint struct {
	Issue    string
	Revision int64
	Event    int64
	Kind     string
	Reload   bool
}

func taskIssueHint(project string, message jetstream.Msg) (IssueHint, bool, error) {
	key, _, named := subjectforms.IssueEventKey(message.Subject())
	if !named || !projectIssueKey(key, project) {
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
		if dependency.Project != project || dependency.Type != report.TaskDependencyChangedEvent ||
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
	}
	return hint, true, nil
}

func (c *Consumers) handoffIssue(ctx context.Context, message jetstream.Msg, progress *consumerProgress) bool {
	handoff := c.spec.HandoffIssue
	if handoff == nil || progress != c.progress.dispatch {
		return false
	}
	hint, ours, err := taskIssueHint(c.spec.Project, message)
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

func (r consumerRun) acknowledgeTaskWake(ctx context.Context, message jetstream.Msg, metadata *jetstream.MsgMetadata, decoded decodedMessage, failed bool) bool {
	wake, isWake := decoded.Fact.(ListenerWake)
	token := claim.Token(wake.Role)
	issue, named := token.Issue()
	project, _ := token.Project()
	if r.spec.HandoffIssue == nil || !isWake || wake.Kind != ListenerWakeRole || !wake.Kept ||
		!named || !strings.EqualFold(project, r.spec.Project) || !projectIssueKey(issue, r.spec.Project) {
		return acknowledged(ctx, message, metadata, r, failed, true)
	}
	hint := IssueHint{Issue: issue, Kind: ListenerWakeRole, Reload: true}
	if !r.spec.HandoffIssue(ctx, hint, func(err error) {
		if ctx.Err() != nil {
			return
		}
		if err != nil {
			r.returnTaskWake(message, err)
			return
		}
		acknowledged(ctx, message, metadata, r, failed, true)
	}) {
		r.returnTaskWake(message, nil)
	}
	return false
}

func (r consumerRun) returnTaskWake(message jetstream.Msg, cause error) {
	if cause != nil {
		logMessage(r.spec.Logger, slog.LevelWarn, "intake: could not reconcile a retained role wake", message, "error", cause)
	}
	if err := message.NakWithDelay(r.spec.NakDelay); err != nil {
		logMessage(r.spec.Logger, slog.LevelWarn, "intake: could not return a role wake to JetStream", message, "error", err)
	}
}
