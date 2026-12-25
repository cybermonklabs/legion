package intake

import (
	"context"
	"encoding/json"
	"fmt"
	"log/slog"

	"github.com/nats-io/nats.go/jetstream"
	"github.com/sjawhar/envoy/subjectforms"
)

type IssueHint struct {
	Issue    string
	Revision int64
	Event    int64
	Kind     string
	Reload   bool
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
	if !namesStored || envelope.Source != "dispatch" || id != event.ID || event.IssueKey != key || event.Type == "" || event.Seq <= 0 {
		return IssueHint{}, true, fmt.Errorf("the Dispatch notification does not name an event and revision of %s", key)
	}
	hint := IssueHint{Issue: key, Revision: event.Seq, Event: id, Kind: event.Type}
	switch event.Type {
	case "workflow.task.changed", "workflow.task.dependency_changed", "check.state_changed", "issue.pull_request_attribution_changed":
		hint.Reload = true
	}
	return hint, true, nil
}

func (c *Consumers) handoffIssue(ctx context.Context, message jetstream.Msg, progress *consumerProgress, legacy func()) bool {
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
			c.returnIssueMessage(message)
			return
		}
		if !projectIssueKey(hint.Issue, c.spec.Project) {
			legacy()
			return
		}
		if ackMessage(c.spec.Logger, message) {
			progress.handle(c.spec.Clock.Now())
		}
	}
	if !handoff(ctx, hint, complete) {
		c.returnIssueMessage(message)
	}
	return true
}

func (c *Consumers) returnIssueMessage(message jetstream.Msg) {
	if err := message.NakWithDelay(c.spec.NakDelay); err != nil {
		logMessage(c.spec.Logger, slog.LevelWarn, "intake: could not return an issue notification to JetStream", message, "error", err)
	}
}
