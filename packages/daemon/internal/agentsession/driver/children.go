package driver

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"strings"

	"github.com/google/uuid"

	"github.com/sjawhar/legion/daemon/internal/agentsession/event"
	"github.com/sjawhar/legion/daemon/internal/agentsession/reqctx"
	"github.com/sjawhar/legion/daemon/internal/agentsession/sessionlog"
	"github.com/sjawhar/legion/daemon/internal/agentsession/tools"
	core "github.com/sjawhar/legion/daemon/internal/core/agentsession"
)

var _ tools.Session = (*session)(nil)

type refusal struct{ err error }

func (r *refusal) Error() string { return r.err.Error() }

// StartChild validates the child before committing its start. The fenced create writes the
// child's definition reference and first wake input together, keyed by the parent's call.
func (s *session) StartChild(ctx context.Context, c tools.Child, start func() error) (uuid.UUID, error) {
	parent := s.id
	spec := sessionlog.SessionSpec{
		Parent: &parent, Root: s.head.Spec.Root, Key: c.Key, Detached: c.Detached,
		Workspace: s.workspace, Depth: c.Depth, Tools: c.Tools, Env: s.head.Spec.Env,
		BudgetKey: s.head.Spec.BudgetKey,
	}
	if c.Fork {
		pos, ok := s.taskPositions[core.CallID(c.Key)]
		if !ok || pos.planned == 0 {
			return uuid.Nil, fmt.Errorf("task %s has no committed plan", c.Key)
		}
		return s.forkChild(ctx, spec, pos.planned, c.Task, start)
	}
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
	spec.Agent, spec.AgentOrigin, spec.AgentModels = c.Agent, def.Path, models
	if s.d.cfg.Budgets.Limit(spec.BudgetKey) > 0 {
		if len(models) != 0 {
			def.Models = models
		}
		if err := s.d.cfg.Deployment.RequirePrices(def); err != nil {
			return uuid.Nil, &refusal{err}
		}
	}
	var err error
	spec.AgentDigest, err = s.log().PutAgentDefinition(ctx, c.Agent, def.Raw)
	if err != nil {
		return uuid.Nil, fmt.Errorf("store agent %q: %w", c.Agent, err)
	}
	spec.TaskHooks, err = s.childHooks()
	if err != nil {
		return uuid.Nil, fmt.Errorf("encode hooks for child %q: %w", c.Agent, err)
	}
	if err := start(); err != nil {
		return uuid.Nil, err
	}
	spec.ParentSeq, err = s.taskStart(c.Key)
	if err != nil {
		return uuid.Nil, err
	}
	child, err := s.log().CreateTaskChild(ctx, spec, s.lease.epoch, c.Task)
	if err != nil {
		return uuid.Nil, childCreationError(err)
	}
	return child, nil
}

func (s *session) taskStart(key string) (int64, error) {
	seq := s.taskPositions[core.CallID(key)].started
	if seq == 0 {
		return 0, fmt.Errorf("task %s has no committed start", key)
	}
	return seq, nil
}

func (s *session) giveTask(ctx context.Context, child uuid.UUID, text string) error {
	task, err := event.New(event.KindInput, event.AuthorDriver, event.Input{
		DeliveryID: "task:" + child.String(), Source: event.SourceParent, Wake: true,
		Items: []event.Item{event.Text(event.RoleUser, text)},
	})
	if err != nil {
		return err
	}
	if _, _, err := s.log().AppendInput(ctx, child, event.SessionActor(s.id), task, sessionlog.AppendOpts{ParentEpoch: s.lease.epoch}); err != nil {
		return fmt.Errorf("give the child %s its task: %w", child, err)
	}
	return nil
}

// recoverTask delivers a created child's task at most once without creating another child.
func (s *session) recoverTask(plan event.ToolPlanned) error {
	child, err := s.log().TaskChild(s.ctx(), s.id, plan.CallID)
	if err != nil {
		return err
	}
	result := event.ToolResult{CallID: plan.CallID, Status: event.StatusError}
	switch {
	case child.ID == uuid.Nil:
		result.Result = event.TextResult("No subagent was created before the driver stopped.", true)
	case !child.Delivered:
		args, err := event.Decode[struct {
			Task string `json:"task"`
		}](plan.Args)
		if err != nil {
			return err
		}
		err = s.giveTask(s.ctx(), child.ID, args.Task)
		if errors.Is(err, sessionlog.ErrEnded) {
			result.Result = event.TextResult(fmt.Sprintf("Subagent %s ended before its task input was committed.", child.ID), true)
			break
		}
		if err != nil {
			return err
		}
		fallthrough
	default:
		result.Status = event.StatusOK
		result.Result = tools.TaskStartedResult(child.ID, child.Agent, child.Fork)
	}
	return s.write(event.KindToolResult, result)
}

func childCreationError(err error) error {
	err = fmt.Errorf("create the child: %w", err)
	if errors.Is(err, sessionlog.ErrForbidden) || errors.Is(err, sessionlog.ErrEnded) || errors.Is(err, sessionlog.ErrNoDefinition) {
		return &refusal{err}
	}
	return err
}

func (s *session) forkChild(ctx context.Context, spec sessionlog.SessionSpec, planned int64, task string, start func() error) (uuid.UUID, error) {
	id, err := uuid.NewV7()
	if err != nil {
		return uuid.Nil, err
	}
	at, err := reqctx.WindowAt(ctx, s.log(), s.id, planned, reqctx.AtOptions{Self: spec.Key, SelfSession: id})
	if err != nil {
		return uuid.Nil, err
	}
	spec.Fork = &sessionlog.ForkPoint{Session: s.id, Seq: planned, Keep: spec.Tools}
	var inherited json.RawMessage
	if len(s.inheritedHooks) != 0 {
		inherited, err = json.Marshal(s.inheritedHooks)
		if err != nil {
			return uuid.Nil, fmt.Errorf("encode inherited hooks for fork: %w", err)
		}
	}
	cp, err := reqctx.ForkCheckpoint(at, event.ForkRef{Session: s.id, Seq: planned}, s.id.String(), false, spec.Tools, inherited)
	if err != nil {
		return uuid.Nil, err
	}
	if err := start(); err != nil {
		return uuid.Nil, err
	}
	spec.ParentSeq, err = s.taskStart(spec.Key)
	if err != nil {
		return uuid.Nil, err
	}
	child, err := s.log().CreateForkTaskChild(ctx, id, spec, cp, s.lease.epoch, task)
	if err != nil {
		return uuid.Nil, childCreationError(err)
	}
	return child, nil
}

// SaveNotes writes a revision of the session's notes document, fenced by the lease. The model
// sees the change as its notes call at the end of the window, so no earlier part of the next
// request changes; a soft compaction carries the latest revision into the next window.
func (s *session) SaveNotes(_ context.Context, text string) error {
	return s.write(event.KindDocRevision, event.DocRevision{Doc: event.DocNotes, Text: text})
}

// sessionEnded is the session_ended body of a session that ends with code: its last answered
// reply's messages, and a summary of recorded facts, the session's sums since it opened, which
// each checkpoint carries over.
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
		Wake: true, Items: []event.Item{event.Text(event.RoleUser, b.String())},
		ChildEnd: &event.ChildEndRef{Child: s.id, ParentSeq: s.head.Spec.ParentSeq}})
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
