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
	"github.com/sjawhar/legion/daemon/internal/agentsession/reqctx"
	"github.com/sjawhar/legion/daemon/internal/agentsession/sessionlog"
	"github.com/sjawhar/legion/daemon/internal/agentsession/tools"
	core "github.com/sjawhar/legion/daemon/internal/core/agentsession"
)

var _ tools.Session = (*session)(nil)

// refusal is a driver-side tool's failure the model reads as the call's error result, not the
// session's failure.
type refusal struct{ err error }

func (r *refusal) Error() string { return r.err.Error() }

// StartChild creates a task call's child session: its agent and task, the tools tools.RunDriver
// narrowed to this session's, the recursion limit one below, and this session's workspace, root
// and environment. The child's definition is stored in the log under its digest, so the child
// runs the definition the call saw, whichever driver serves it. The child's key is the call's id,
// so a task call run again after a crash finds the child the first run made. The task reaches the
// child as its first input, which wakes it.
func (s *session) StartChild(ctx context.Context, c tools.Child) (uuid.UUID, error) {
	pos, ok := s.taskPositions[core.CallID(c.Key)]
	if !ok || pos.started == 0 {
		return uuid.Nil, fmt.Errorf("task %s has no committed start", c.Key)
	}
	parent := s.id
	actor := event.SessionActor(parent)
	spec := sessionlog.SessionSpec{
		Parent: &parent, Root: s.head.Spec.Root, Key: c.Key, Detached: c.Detached, ParentSeq: pos.started,
		ParentEpoch: s.lease.epoch,
		Workspace:   s.workspace, Depth: c.Depth, Tools: c.Tools, Env: s.head.Spec.Env,
	}
	var child uuid.UUID
	var err error
	if c.Fork {
		child, err = s.forkChild(ctx, actor, spec, pos.planned)
	} else {
		body, path, lookupErr := s.d.cfg.Agents(c.Agent)
		if lookupErr == nil {
			_, lookupErr = agentdef.Parse(body)
		}
		if lookupErr != nil {
			return uuid.Nil, &refusal{fmt.Errorf("agent %q: %w", c.Agent, lookupErr)}
		}
		spec.Agent, spec.AgentOrigin = c.Agent, path
		spec.AgentDigest, err = s.log().PutAgentDefinition(ctx, c.Agent, body)
		if err != nil {
			return uuid.Nil, fmt.Errorf("store agent %q: %w", c.Agent, err)
		}
		child, err = s.log().Create(ctx, actor, spec)
	}
	if err != nil {
		return uuid.Nil, childCreationError(err)
	}
	if err := s.giveTask(ctx, child, c.Task); err != nil {
		return uuid.Nil, err
	}
	return child, nil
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
	if errors.Is(err, sessionlog.ErrForbidden) {
		return &refusal{err}
	}
	return err
}

func (s *session) forkChild(ctx context.Context, actor event.Actor, spec sessionlog.SessionSpec, planned int64) (uuid.UUID, error) {
	digest := s.head.ForkDefinitionDigest()
	if digest == "" {
		return uuid.Nil, &refusal{sessionlog.ErrNoDefinition}
	}
	id, err := uuid.NewV7()
	if err != nil {
		return uuid.Nil, err
	}
	at, err := reqctx.WindowAt(ctx, s.log(), s.id, planned, reqctx.AtOptions{Self: spec.Key, SelfSession: id})
	if err != nil {
		return uuid.Nil, err
	}
	spec.Agent, spec.AgentDigest, spec.AgentOrigin = s.head.Spec.Agent, digest, s.head.DefinitionOrigin
	spec.Fork = &sessionlog.ForkPoint{Session: s.id, Seq: planned, Keep: spec.Tools}
	cp, err := reqctx.ForkCheckpoint(at, event.ForkRef{Session: s.id, Seq: planned}, s.id.String(), false, spec.Tools)
	if err != nil {
		return uuid.Nil, err
	}
	return s.log().CreateFork(ctx, id, actor, spec, cp)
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
	for _, ev := range s.window.Events {
		if ev.Kind != event.KindModelReply {
			continue
		}
		r, err := event.Decode[event.ModelReply](ev.Body)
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

// changedPaths is the files a file tool's call that succeeded wrote, as its arguments name them.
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

// publishChildEnd is the outbox of a child's end: it appends the end to the parent's log as an
// input that wakes it, kept once by its delivery id, hands it to the deployment's publisher, then
// marks the end published in the child's log. A driver that dies before the mark does both again
// on its next acquire, and the parent's log keeps the first input. A parent that has ended takes
// no input and nobody reads the end there, so the end is marked published all the same: else the
// child keeps owing it and is picked up again every lease.
func (s *session) publishChildEnd(e core.PublishChildEnd) error {
	parent, err := uuid.Parse(e.Parent)
	if err != nil {
		return fmt.Errorf("publish the end to parent %q: %w", e.Parent, err)
	}
	end := s.endOfSession()
	var b strings.Builder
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

// closeChildren asks every child of an ended session that was not started detached to end, once
// per child by the delivery id that names this session's end. A child that has ended already is
// skipped.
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

// endOfSession is the session_ended body the window holds, or, where a checkpoint covered it, one
// with the core's end code alone.
func (s *session) endOfSession() event.SessionEnded {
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
