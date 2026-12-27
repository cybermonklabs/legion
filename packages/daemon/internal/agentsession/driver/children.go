package driver

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"strings"

	"github.com/google/uuid"

	"github.com/sjawhar/legion/daemon/internal/agentsession/agentdef"
	"github.com/sjawhar/legion/daemon/internal/agentsession/event"
	"github.com/sjawhar/legion/daemon/internal/agentsession/sessionlog"
	"github.com/sjawhar/legion/daemon/internal/agentsession/tools"
)

var _ tools.Session = (*session)(nil)

type refusal struct{ err error }

func (r *refusal) Error() string { return r.err.Error() }

func (s *session) StartChild(ctx context.Context, c tools.Child, start func() error) (uuid.UUID, error) {
	body, path, err := s.d.cfg.Agents(c.Agent)
	if err == nil {
		_, err = agentdef.Parse(body)
	}
	if err != nil {
		return uuid.Nil, &refusal{fmt.Errorf("agent %q: %w", c.Agent, err)}
	}
	digest, err := s.log().PutAgentDefinition(ctx, c.Agent, body)
	if err != nil {
		return uuid.Nil, fmt.Errorf("store agent %q: %w", c.Agent, err)
	}
	parent := s.id
	spec := sessionlog.SessionSpec{
		Parent: &parent, Root: s.head.Spec.Root, Key: c.Key,
		Agent: c.Agent, AgentDigest: digest, AgentOrigin: path, Workspace: s.workspace,
		Depth: c.Depth, Tools: c.Tools, Env: s.head.Spec.Env,
	}
	if err := start(); err != nil {
		return uuid.Nil, err
	}
	child, err := s.log().CreateTaskChild(ctx, spec, s.lease.epoch, c.Task)
	if err != nil {
		err = fmt.Errorf("create the child: %w", err)
		if errors.Is(err, sessionlog.ErrForbidden) || errors.Is(err, sessionlog.ErrStopping) {
			return uuid.Nil, &refusal{err}
		}
		return uuid.Nil, err
	}
	return child, nil
}

func (s *session) SaveNotes(_ context.Context, text string) error {
	return s.write(event.KindDocRevision, event.DocRevision{Doc: event.DocNotes, Text: text})
}

func (s *session) Range(ctx context.Context, from, to int64) ([]event.Event, error) {
	return s.log().Range(ctx, s.id, from, to)
}

func (s *session) Chunks(ctx context.Context, callID string, from, to int) ([]byte, error) {
	return s.log().Chunks(ctx, s.id, callID, from, to)
}

func (s *session) ResultReceipt(ctx context.Context) (int64, error) {
	if s.head.Spec.Parent == nil {
		return 0, &refusal{errors.New("a root session has no parent")}
	}
	head, err := s.log().Head(ctx, *s.head.Spec.Parent)
	if err != nil {
		return 0, fmt.Errorf("read the parent head: %w", err)
	}
	return head.HeadSeq, nil
}

func (s *session) SendResult(ctx context.Context, callID, text string, receivedAfter int64) error {
	if s.head.Spec.Parent == nil {
		return &refusal{errors.New("a root session has no parent")}
	}
	parent := *s.head.Spec.Parent
	summary := event.Summary{
		Model: s.facts.turn.Model, Tokens: s.facts.totals.Tokens,
		ChangedFiles: append([]string{}, s.facts.totals.ChangedFiles...),
		DurationMS:   s.d.cfg.Clock.Now().Sub(s.head.CreatedAt).Milliseconds(),
	}
	var notice strings.Builder
	notice.WriteString(event.HarnessNotice("Subagent result") + "\n")
	fmt.Fprintf(&notice, "The subagent %s (agent %s) sent a result.", s.id, s.head.Spec.Agent)
	fmt.Fprintf(&notice, "\nModel: %s. Tokens: %d. Duration: %d ms.", summary.Model, summary.Tokens, summary.DurationMS)
	if len(summary.ChangedFiles) > 0 {
		fmt.Fprintf(&notice, "\nChanged files: %s.", strings.Join(summary.ChangedFiles, ", "))
	}
	notice.WriteString("\n\n" + text)
	items := []event.Item{event.Text(event.RoleUser, notice.String())}
	delivery := event.ChildResultDeliveryID(s.id, callID)
	input, err := event.New(event.KindInput, event.AuthorDriver, event.Input{
		DeliveryID: delivery, Source: event.SourceChildResult, SourceCall: callID,
		Wake: true, Items: items, ReceivedAfter: &receivedAfter,
	})
	if err != nil {
		return err
	}
	lease := &sessionlog.Held{Session: s.id, Epoch: s.lease.epoch}
	if _, _, err := s.log().AppendInput(ctx, parent, event.SessionActor(s.id), input, sessionlog.AppendOpts{SourceLease: lease}); err != nil {
		return fmt.Errorf("append child result to parent %s: %w", parent, err)
	}
	return s.d.publisher.PublishChildResult(ctx, ChildResult{
		Parent: parent, Child: s.id, DeliveryID: delivery, CallID: callID, Items: items, Summary: summary,
	})
}

func changedPaths(p event.ToolPlanned) []string {
	var args struct {
		Path  string `json:"path"`
		Input string `json:"input"`
	}
	if json.Unmarshal(p.Args, &args) != nil {
		return nil
	}
	switch p.Name {
	case tools.Write, tools.Edit:
		if args.Path != "" {
			return []string{args.Path}
		}
	case tools.ApplyPatch:
		var paths []string
		for line := range strings.SplitSeq(args.Input, "\n") {
			for _, marker := range []string{"*** Add File: ", "*** Update File: ", "*** Delete File: ", "*** Move to: "} {
				if path, ok := strings.CutPrefix(line, marker); ok {
					paths = append(paths, strings.TrimSpace(path))
				}
			}
		}
		return paths
	}
	return nil
}
