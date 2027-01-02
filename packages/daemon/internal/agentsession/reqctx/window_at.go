package reqctx

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"slices"

	"github.com/google/uuid"

	"github.com/sjawhar/legion/daemon/internal/agentsession/event"
	"github.com/sjawhar/legion/daemon/internal/agentsession/modelcall"
	"github.com/sjawhar/legion/daemon/internal/agentsession/sessionlog"
	core "github.com/sjawhar/legion/daemon/internal/core/agentsession"
)

// AtOptions identifies the task call that started the child making this copy, if any.
type AtOptions struct {
	Self        string
	SelfSession uuid.UUID
}

// At is a window at a committed point, with its opening separate from the items that follow it.
type At struct {
	Head         event.WindowHead
	WindowItems  []event.Item
	AfterItems   []event.Item
	Raw          []byte
	Provider     *event.ProviderRef
	OpensWith    event.Method
	FrameSources []event.FrameSource
	// Turn keeps the next call's turn-and-step prefix distinct from the copied calls' prefixes.
	Turn int64
}

var ErrNoWindow = errors.New("reqctx: the session has no checkpoint, so it has no window yet")

const (
	SelfCallText = "This call started you: you are the subagent session %s. Your task follows."
	OpenCallText = "This call may have run: it had not ended at event %d of session %s, the point this conversation continues from, so its result is not part of this conversation."
)

type copyPoint struct {
	sid uuid.UUID
	seq int64
	AtOptions
}

func (p copyPoint) result(id string) event.Item {
	var text string
	if id == p.Self {
		text = fmt.Sprintf(SelfCallText, p.SelfSession)
	} else {
		text = fmt.Sprintf(OpenCallText, p.seq, p.sid)
	}
	return modelcall.ResultItem(id, event.StatusMayHaveRun, event.TextResult(text, true))
}

type windowLog interface {
	Head(context.Context, uuid.UUID) (sessionlog.Head, error)
	Checkpoint(context.Context, uuid.UUID, int64) (*event.Event, error)
	Raw(context.Context, uuid.UUID, int64) ([]byte, error)
	Range(context.Context, uuid.UUID, int64, int64) ([]event.Event, error)
}

// WindowAt reads the checkpoint and the bounded tail of the session that owns at. The log's
// fork and rewind writes separately reject points in a rewind gap under the source row lock.
func WindowAt(ctx context.Context, log windowLog, sid uuid.UUID, at int64, o AtOptions) (At, error) {
	point := copyPoint{sid: sid, seq: at, AtOptions: o}
	for {
		head, err := log.Head(ctx, sid)
		if err != nil {
			return At{}, err
		}
		if at < 1 || at > head.HeadSeq {
			return At{}, sessionlog.ErrForkPoint
		}
		fork := head.Spec.Fork
		if fork == nil || at > fork.Seq {
			break
		}
		sid = fork.Session
	}
	cp, err := log.Checkpoint(ctx, sid, at)
	if err != nil {
		return At{}, err
	}
	if cp == nil {
		return At{}, ErrNoWindow
	}
	body, err := event.Decode[event.Checkpoint](cp.Body)
	if err != nil {
		return At{}, err
	}
	if body.WindowHead == nil {
		return At{}, fmt.Errorf("reqctx: checkpoint seq %d of session %s records no window head", cp.Seq, sid)
	}
	state, err := core.Init(body.CoreStateVersion, body.CoreState)
	if err != nil {
		return At{}, fmt.Errorf("reqctx: checkpoint seq %d of session %s: %w", cp.Seq, sid, err)
	}
	turn := state.Turn
	var tail []event.Event
	if body.CoversToSeq < at {
		tail, err = log.Range(ctx, sid, body.CoversToSeq+1, at)
		if err != nil {
			return At{}, err
		}
	}
	for _, ev := range tail {
		if ev.Kind == event.KindTurnStarted {
			started, err := event.Decode[event.TurnStarted](ev.Body)
			if err != nil {
				return At{}, fmt.Errorf("seq %d: %w", ev.Seq, err)
			}
			turn = max(turn, int64(started.Turn))
		}
	}
	absolutizeFrames(body.WindowItems, sid, cp.Seq)
	absolutizeFrames(body.AfterItems, sid, cp.Seq)
	after, err := projectItems(Window{Checkpoint: &body, Events: tail}, Target{}, body.AfterItems, &point)
	if err != nil {
		return At{}, err
	}
	out := At{Head: *body.WindowHead, WindowItems: body.WindowItems, AfterItems: after, Turn: turn}
	out.FrameSources = ReferencedFrameSources(body.FrameSources, out.WindowItems, out.AfterItems)
	if body.Frames > 0 {
		out.FrameSources = append(out.FrameSources, event.FrameSource{
			Session: sid, Seq: cp.Seq, CoversTo: body.CoversToSeq, Frames: body.Frames,
		})
	}
	if body.RemoteItem() {
		raw := cp.Raw
		if len(raw) == 0 {
			raw, err = log.Raw(ctx, sid, cp.Seq)
			if err != nil {
				return At{}, err
			}
		}
		out.Raw, out.Provider, out.OpensWith = raw, body.Provider, event.MethodRemote
	}
	return out, nil
}

// ForkCheckpoint starts with fresh core state so no call from the copied window can run in the fork.
func ForkCheckpoint(at At, fork event.ForkRef, parent string, oneTurn bool, keep []string, inheritedHooks json.RawMessage) (event.Event, error) {
	if parent == "" && len(inheritedHooks) != 0 {
		return event.Event{}, errors.New("a root fork cannot inherit task hooks")
	}
	s, _ := core.Step(core.State{Turn: at.Turn}, core.Opened{Parent: parent, OneTurn: oneTurn})
	cp := at.checkpoint(event.MethodFork, fork.Seq, core.EncodeState(s))
	cp.Fork = &fork
	cp.InheritedHooks = inheritedHooks
	if keep != nil {
		allowed := WindowToolNames(at.Head, at.AfterItems, at.WindowItems)
		before := len(allowed)
		allowed = slices.DeleteFunc(allowed, func(name string) bool { return !slices.Contains(keep, name) })
		if len(allowed) < before {
			cp.AfterItems = append(slices.Clone(cp.AfterItems), event.ToolsAllowed(allowed))
		}
	}
	return checkpointEvent(cp, at.Raw)
}

// RewindCheckpoint retains the driver's core state and cannot widen an earlier tool restriction.
func RewindCheckpoint(at At, rw event.RewindRef, coversTo int64, coreState []byte, base []string) (event.Event, error) {
	cp := at.checkpoint(event.MethodRewind, coversTo, coreState)
	cp.Rewind = &rw
	if prior, ok := NewestToolList(at.AfterItems, at.WindowItems); ok {
		before := toolIntersection(at.Head.Tools, prior)
		allowed := toolIntersection(at.Head.Tools, prior, base)
		if len(allowed) < len(before) {
			cp.AfterItems = append(slices.Clone(cp.AfterItems), event.ToolsAllowed(allowed))
		}
	} else if allowed := toolIntersection(at.Head.Tools, base); len(allowed) < len(at.Head.Tools) {
		cp.AfterItems = append(slices.Clone(cp.AfterItems), event.ToolsAllowed(allowed))
	}
	return checkpointEvent(cp, at.Raw)
}

func (a At) checkpoint(method event.Method, coversTo int64, state []byte) event.Checkpoint {
	return event.Checkpoint{Method: method, CoversToSeq: coversTo, CoreState: state,
		CoreStateVersion: core.StateVersion,
		WindowHead:       &a.Head, WindowItems: a.WindowItems, AfterItems: a.AfterItems,
		Provider: a.Provider, OpensWith: a.OpensWith, FrameSources: a.FrameSources}
}

func checkpointEvent(cp event.Checkpoint, raw []byte) (event.Event, error) {
	ev, err := event.New(event.KindCheckpoint, event.AuthorDriver, cp)
	if err == nil {
		ev.Raw = raw
	}
	return ev, err
}

// WindowToolNames gives the advertised tools that the window's latest withdrawal still allows.
// After items follow the opening, so their newest marker takes precedence.
func WindowToolNames(head event.WindowHead, after, opening []event.Item) []string {
	if keep, ok := NewestToolList(after, opening); ok {
		return toolIntersection(head.Tools, keep)
	}
	return toolIntersection(head.Tools)
}

// NewestToolList searches groups from newest to oldest and each group from its last item.
func NewestToolList(groups ...[]event.Item) ([]string, bool) {
	for _, items := range groups {
		for i := len(items) - 1; i >= 0; i-- {
			if names, ok := items[i].AllowedTools(); ok {
				return names, true
			}
		}
	}
	return nil, false
}

func toolIntersection(head []event.ToolSpec, bounds ...[]string) []string {
	allowed := []string{}
next:
	for _, t := range head {
		for _, bound := range bounds {
			if !slices.Contains(bound, t.Name) {
				continue next
			}
		}
		allowed = append(allowed, t.Name)
	}
	return allowed
}
