package driver

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"strings"

	"github.com/google/uuid"

	"github.com/sjawhar/legion/daemon/internal/agentsession/event"
	"github.com/sjawhar/legion/daemon/internal/agentsession/sessionlog"
	"github.com/sjawhar/legion/daemon/internal/agentsession/tools"
	core "github.com/sjawhar/legion/daemon/internal/core/agentsession"
)

var _ tools.Session = (*session)(nil)

type refusal struct{ err error }

func (r *refusal) Error() string { return r.err.Error() }

// StartChild validates the child's definition before recording a start: an agent bundled with this
// session's definition, else the deployment's. The fenced creation commits the child, its pinned
// agent definition reference, the hooks it inherits from this session and its first wake input
// together.
func (s *session) StartChild(ctx context.Context, c tools.Child, start func() error) (uuid.UUID, error) {
	def, indexed := bundledAgent(s.bundleAgents, c.Agent)
	if !indexed {
		var err error
		def, err = s.d.cfg.Agents(c.Agent)
		if err != nil {
			return uuid.Nil, &refusal{fmt.Errorf("agent %q: %w", c.Agent, err)}
		}
	}
	if len(def.Raw) == 0 {
		return uuid.Nil, &refusal{fmt.Errorf("agent %q has no definition body to pin", c.Agent)}
	}
	if err := s.checkChildMCPServers(def, c.Tools, c.NamedTools); err != nil {
		return uuid.Nil, &refusal{err}
	}
	var models []string
	if indexed && len(def.Models) == 0 {
		models = s.def.Models
		if len(models) == 0 {
			return uuid.Nil, &refusal{fmt.Errorf("bundle agent %q has no model to inherit", c.Agent)}
		}
	}
	digest, err := s.log().PutAgentDefinition(ctx, c.Agent, def.Raw)
	if err != nil {
		return uuid.Nil, fmt.Errorf("store agent %q: %w", c.Agent, err)
	}
	inheritedHooks, err := s.childHooks()
	if err != nil {
		return uuid.Nil, fmt.Errorf("encode hooks for child %q: %w", c.Agent, err)
	}
	parent := s.id
	spec := sessionlog.SessionSpec{
		Parent: &parent, Root: s.head.Spec.Root, Key: c.Key, Detached: c.Detached,
		Agent: c.Agent, AgentDigest: digest, AgentOrigin: def.Path, AgentModels: models,
		Workspace: s.workspace, Depth: c.Depth, Tools: c.Tools, Env: s.head.Spec.Env,
		TaskHooks: inheritedHooks,
	}
	if err := start(); err != nil {
		return uuid.Nil, err
	}
	child, err := s.log().CreateTaskChild(ctx, spec, s.lease.epoch, c.Task)
	if err != nil {
		err = fmt.Errorf("create the child: %w", err)
		if errors.Is(err, sessionlog.ErrForbidden) || errors.Is(err, sessionlog.ErrEnded) {
			return uuid.Nil, &refusal{err}
		}
		return uuid.Nil, err
	}
	return child, nil
}

// SaveNotes writes a revision of the session's notes document, fenced by the lease. The model
// sees the change as its notes call at the end of the window, so no earlier part of the next
// request changes; a soft compaction carries the latest revision into the next window.
func (s *session) SaveNotes(_ context.Context, text string) error {
	return s.write(event.KindDocRevision, event.DocRevision{Doc: event.DocNotes, Text: text})
}

func (s *session) Range(ctx context.Context, from, to int64) ([]event.Event, error) {
	return s.log().Range(ctx, s.id, from, to)
}

func (s *session) Chunks(ctx context.Context, callID string, from, to int) ([]byte, error) {
	return s.log().Chunks(ctx, s.id, callID, from, to)
}

func (s *session) sessionEnded(code core.TurnCode) event.SessionEnded {
	body := event.SessionEnded{Code: logCode(code), FinalMessage: []event.Item{}, Summary: event.Summary{
		Model: s.facts.turn.Model, Tokens: s.facts.totals.Tokens,
		ChangedFiles: append([]string{}, s.facts.totals.ChangedFiles...),
		DurationMS:   s.d.cfg.Clock.Now().Sub(s.head.CreatedAt).Milliseconds(),
	}}
	if s.facts.child && len(s.facts.turn.FinalMessage) > 0 {
		body.FinalMessage = s.facts.turn.FinalMessage
		return body
	}
	for _, ev := range s.window.Events {
		if ev.Kind != event.KindModelReply {
			continue
		}
		r, err := s.window.Reply(ev)
		if err != nil || r.Fault != nil {
			continue
		}
		var msgs []event.Item
		for _, item := range r.Items {
			if item.Type == event.ItemMessage && item.Role == event.RoleAssistant {
				msgs = append(msgs, item)
			}
		}
		if msgs != nil {
			body.FinalMessage = msgs
		}
	}
	return body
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

func (s *session) publishChildEnd(e core.PublishChildEnd) error {
	parent, err := uuid.Parse(e.Parent)
	if err != nil {
		return fmt.Errorf("publish the end to parent %q: %w", e.Parent, err)
	}
	end := s.endOfSession()
	var b strings.Builder
	b.WriteString(event.HarnessNotice("Subagent completion") + "\n")
	fmt.Fprintf(&b, "The subagent %s (agent %s) ended with code %s.", s.id, s.head.Spec.Agent, end.Code)
	fmt.Fprintf(&b, "\nModel: %s. Tokens: %d. Duration: %d ms.", end.Summary.Model, end.Summary.Tokens, end.Summary.DurationMS)
	if len(end.Summary.ChangedFiles) > 0 {
		fmt.Fprintf(&b, "\nChanged files: %s.", strings.Join(end.Summary.ChangedFiles, ", "))
	}
	if final := text(end.FinalMessage); final != "" {
		b.WriteString("\n\nIts final message:\n\n" + final)
	}
	delivery := event.ChildEndDeliveryID(s.id)
	in, err := event.New(event.KindInput, event.AuthorDriver, event.Input{DeliveryID: delivery, Source: event.SourceChildEnd,
		Wake: true, Items: []event.Item{event.Text(event.RoleUser, b.String())}})
	if err != nil {
		return err
	}
	switch _, _, err := s.log().AppendInput(s.ctx(), parent, event.SessionActor(s.id), in, sessionlog.AppendOpts{}); {
	case errors.Is(err, sessionlog.ErrEnded):
		s.d.cfg.Logger.Info("driver: the parent has ended; the child's end is marked published", "session", s.id, "parent", parent)
	case err != nil:
		return fmt.Errorf("append the end to parent %s: %w", parent, err)
	default:
		if err := s.d.publisher.PublishChildEnd(s.ctx(), ChildEnd{Parent: parent, Child: s.id, DeliveryID: delivery, Ended: end}); err != nil {
			return fmt.Errorf("publish the end to parent %s: %w", parent, err)
		}
	}
	return s.write(event.KindChildEndPublished, event.ChildEndPublished{Parent: parent, DeliveryID: delivery})
}

func (s *session) closeChildren() error {
	children, err := s.log().Children(s.ctx(), s.id)
	if err != nil {
		return fmt.Errorf("read the children: %w", err)
	}
	actor := event.SessionActor(s.id)
	for _, child := range children {
		req, err := event.New(event.KindCloseRequested, event.AuthorDriver, event.CloseRequested{
			DeliveryID: "parent-ended:" + s.id.String(), Reason: fmt.Sprintf("the parent session %s ended", s.id)})
		if err != nil {
			return err
		}
		if _, _, err := s.log().AppendInput(s.ctx(), child, actor, req, sessionlog.AppendOpts{}); err != nil && !errors.Is(err, sessionlog.ErrEnded) {
			return fmt.Errorf("ask child %s to end: %w", child, err)
		}
	}
	return nil
}

func (s *session) endOfSession() event.SessionEnded {
	if s.facts.childEnd != nil {
		return *s.facts.childEnd
	}
	for i := len(s.window.Events) - 1; i >= 0; i-- {
		ev := s.window.Events[i]
		if ev.Kind != event.KindSessionEnded {
			continue
		}
		if b, err := event.Decode[event.SessionEnded](ev.Body); err == nil {
			return b
		}
	}
	return event.SessionEnded{Code: logCode(s.state.EndCode)}
}
