package driver

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"slices"
	"strings"

	"github.com/google/uuid"

	"github.com/sjawhar/legion/daemon/internal/agentsession/agentdef"
	"github.com/sjawhar/legion/daemon/internal/agentsession/event"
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
	body, err := s.d.cfg.Agents(c.Agent)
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
	child, err := s.log().Create(ctx, sessionlog.SessionSpec{
		Parent: &parent, Root: s.head.Spec.Root, Key: c.Key, Detached: c.Detached,
		Agent: c.Agent, AgentDigest: digest, Workspace: s.workspace,
		Depth: c.Depth, Tools: c.Tools, Env: s.head.Spec.Env,
	})
	if err != nil {
		return uuid.Nil, fmt.Errorf("create the child: %w", err)
	}
	task, err := event.New(event.KindInput, event.AuthorDriver, event.Input{
		DeliveryID: "task:" + child.String(), Source: event.SourceParent, Wake: true,
		Items: []event.Item{event.Text(event.RoleUser, c.Task)},
	})
	if err != nil {
		return uuid.Nil, err
	}
	if _, _, err := s.log().AppendInput(ctx, child, task, sessionlog.AppendOpts{}); err != nil {
		return uuid.Nil, fmt.Errorf("give the child %s its task: %w", child, err)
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

// sessionEnded is the session_ended body of a child that ends with code: its last reply's
// messages and a summary of recorded facts.
func (s *session) sessionEnded(code core.TurnCode) event.SessionEnded {
	body := event.SessionEnded{Code: logCode(code), FinalMessage: []event.Item{},
		Summary: event.Summary{ChangedFiles: []string{}}}
	results := map[string]event.ResultStatus{}
	var plans []event.ToolPlanned
	for _, ev := range s.window.Events {
		switch ev.Kind {
		case event.KindModelReply:
			r, err := event.Decode[event.ModelReply](ev.Body)
			if err != nil {
				continue
			}
			body.Summary.Model = r.Model
			body.Summary.Tokens += int64(r.Usage.Input + r.Usage.Output)
			if r.Fault == nil {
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
		case event.KindToolPlanned:
			if p, err := event.Decode[event.ToolPlanned](ev.Body); err == nil {
				plans = append(plans, p)
			}
		case event.KindToolResult:
			if r, err := event.Decode[event.ToolResult](ev.Body); err == nil {
				results[r.CallID] = r.Status
			}
		}
	}
	for _, p := range plans {
		if results[p.CallID] != event.StatusOK {
			continue
		}
		for _, path := range changedPaths(p) {
			if !slices.Contains(body.Summary.ChangedFiles, path) {
				body.Summary.ChangedFiles = append(body.Summary.ChangedFiles, path)
			}
		}
	}
	body.Summary.DurationMS = s.d.cfg.Clock.Now().Sub(s.head.CreatedAt).Milliseconds()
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
		Wake: true, Items: []event.Item{event.Text(event.RoleUser, b.String())}})
	if err != nil {
		return err
	}
	switch _, _, err := s.log().AppendInput(s.ctx(), parent, in, sessionlog.AppendOpts{}); {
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
	for _, child := range children {
		req, err := event.New(event.KindCloseRequested, event.AuthorDriver, event.CloseRequested{
			DeliveryID: "parent-ended:" + s.id.String(), Reason: fmt.Sprintf("the parent session %s ended", s.id)})
		if err != nil {
			return err
		}
		if _, _, err := s.log().AppendInput(s.ctx(), child, req, sessionlog.AppendOpts{}); err != nil && !errors.Is(err, sessionlog.ErrEnded) {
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
