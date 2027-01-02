package sessionlog

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"math"
	"path/filepath"
	"slices"
	"strconv"
	"strings"

	"github.com/google/uuid"
	"github.com/jackc/pgx/v5"

	"github.com/sjawhar/legion/daemon/internal/agentsession/access"
	"github.com/sjawhar/legion/daemon/internal/agentsession/event"
	"github.com/sjawhar/legion/daemon/internal/platform/pg"
)

// CreateFork commits a fork's row and opening checkpoint together. A task child uses its parent's lease.
func (l *PG) CreateFork(ctx context.Context, id uuid.UUID, creator event.Actor, s SessionSpec, open event.Event) (uuid.UUID, error) {
	return l.createFork(ctx, id, creator, s, open, "")
}

func (l *PG) CreateForkTaskChild(ctx context.Context, id uuid.UUID, s SessionSpec, open event.Event, parentEpoch int64, task string) (uuid.UUID, error) {
	if err := setTaskEpoch(&s, parentEpoch, task); err != nil {
		return uuid.Nil, err
	}
	return l.createFork(ctx, id, event.SessionActor(*s.Parent), s, open, task)
}

func (l *PG) createFork(ctx context.Context, id uuid.UUID, creator event.Actor, s SessionSpec, open event.Event, task string) (uuid.UUID, error) {
	if s.Fork == nil || id == uuid.Nil || admit(forkDoor, open) != nil {
		return uuid.Nil, ErrWriter
	}
	b, err := event.Decode[checkpointFields](open.Body)
	if err != nil {
		return uuid.Nil, fmt.Errorf("%w: %w", ErrWriter, err)
	}
	if len(b.InheritedHooks) != 0 && (task == "" || s.Parent == nil || *s.Parent != s.Fork.Session) {
		return uuid.Nil, fmt.Errorf("%w: only a task fork of its immediate parent carries inherited hooks", ErrWriter)
	}
	if b.Method != event.MethodFork || b.CoversToSeq != s.Fork.Seq || b.Fork == nil ||
		b.Fork.Session != s.Fork.Session || b.Fork.Seq != s.Fork.Seq || b.Rewind != nil {
		return uuid.Nil, fmt.Errorf("%w: the opening checkpoint must name the fork point", ErrWriter)
	}
	return l.create(ctx, id, creator, s, &open, task)
}

func (l *PG) checkForkSource(ctx context.Context, tx pg.Tx, actor event.Actor, fork ForkPoint) error {
	var ownerText string
	var ancestors []uuid.UUID
	var head int64
	err := tx.QueryRow(ctx, pg.Write(`select owner, ancestors, head_seq from sessions where id = $1 for key share`, fork.Session)).
		Scan(&ownerText, &ancestors, &head)
	if errors.Is(err, pgx.ErrNoRows) {
		return ErrNoSession
	}
	if err != nil {
		return err
	}
	owner, err := event.ParseActor(ownerText)
	if err != nil {
		return err
	}
	relation := access.Relate(fork.Session, owner, ancestors, l.operators, actor)
	if !access.Permits(relation, access.Fork) {
		return forbidden(fork.Session, actor, relation, access.Fork)
	}
	if fork.Seq < 1 || fork.Seq > head || fork.Seq == math.MaxInt64 {
		return ErrForkPoint
	}
	gap, err := pointInRewindGap(ctx, tx, fork.Session, fork.Seq)
	if err == nil && gap {
		return ErrForkPoint
	}
	return err
}

func (h *lockedHead) applyRewindRequest(ctx context.Context, tx pg.Tx, ev event.Event) (int64, bool, error) {
	b, err := event.Decode[event.RewindRequested](ev.Body)
	if err != nil {
		return 0, false, fmt.Errorf("%w: %w", ErrWriter, err)
	}
	if b.HeadSeq >= 0 && b.HeadSeq < h.seq {
		var first int64
		err := tx.QueryRow(ctx, pg.Read(`select seq from events where session_id = $1 and seq = $2
			and kind = 'rewind_requested' and actor = $3 and (body ->> 'head_seq')::bigint = $4
			and (body ->> 'to_seq')::bigint = $5`, h.sid, b.HeadSeq+1, ev.Actor.String(), b.HeadSeq, b.ToSeq)).Scan(&first)
		if err == nil {
			return first, true, nil
		}
		if !errors.Is(err, pgx.ErrNoRows) {
			return 0, false, err
		}
	}
	if h.state == StateEnded || h.closePending {
		return 0, false, ErrEnded
	}
	if h.isChild || h.oneTurn {
		return 0, false, ErrNotRewindable
	}
	if b.HeadSeq != h.seq {
		return 0, false, ErrHeadMoved
	}
	if b.ToSeq < 1 || b.ToSeq > h.seq {
		return 0, false, ErrRewindPoint
	}
	gap, err := pointInRewindGap(ctx, tx, h.sid, b.ToSeq)
	if err != nil {
		return 0, false, err
	}
	if gap {
		return 0, false, ErrRewindPoint
	}
	seq, err := h.insert(ctx, tx, ev)
	if err == nil {
		h.pendingRewinds = append(h.pendingRewinds, seq)
	}
	return seq, false, err
}

func isForkWorktree(reason event.WorkspaceReason) bool {
	return reason == event.WorkspaceForkWorktree || reason == event.WorkspaceForkWorktreeFailed
}

func (h *lockedHead) setWorkspace(workspace *event.WorkspaceRef) {
	h.workspace, h.workspaceSet, h.worktreePending = workspace, true, false
}

func (h *lockedHead) applyForkWorktree(ctx context.Context, tx pg.Tx, ev event.Event) (int64, bool, error) {
	if h.closePending || h.state == StateEnded {
		return 0, false, ErrEnded
	}
	if !h.worktreePending || ev.Actor != (event.Actor{}) {
		return 0, false, ErrWriter
	}
	b, err := event.Decode[event.WorkspaceSet](ev.Body)
	if err != nil {
		return 0, false, fmt.Errorf("%w: %w", ErrWriter, err)
	}
	switch b.Reason {
	case event.WorkspaceForkWorktree:
		if b.Workspace == nil || b.Workspace.ExecutorID == "" || !filepath.IsAbs(b.Workspace.Dir) {
			return 0, false, ErrWriter
		}
	case event.WorkspaceForkWorktreeFailed:
		if b.Workspace != nil || b.Detail == "" {
			return 0, false, ErrWriter
		}
	default:
		return 0, false, ErrWriter
	}
	h.forkWorkspace = b.Workspace
	ev.Actor = event.SessionActor(h.sid)
	seq, err := h.insert(ctx, tx, ev)
	if err == nil {
		h.setWorkspace(b.Workspace)
	}
	return seq, false, err
}

// Read only the index fields on the append path, not the decoded context window.
type checkpointFields struct {
	RequestSeq     int64                   `json:"request_seq"`
	Frames         int                     `json:"frames"`
	Method         event.Method            `json:"method"`
	CoversToSeq    int64                   `json:"covers_to_seq"`
	Fork           *event.ForkRef          `json:"fork"`
	Rewind         *event.RewindRef        `json:"rewind"`
	Definition     *event.WindowDefinition `json:"definition"`
	InheritedHooks json.RawMessage         `json:"inherited_hooks"`
}

func (h *lockedHead) applyCheckpoint(ctx context.Context, tx pg.Tx, through door, ev event.Event, frameCount int) (int64, bool, error) {
	b, err := event.Decode[checkpointFields](ev.Body)
	if err != nil {
		return 0, false, fmt.Errorf("%w: %w", ErrWriter, err)
	}
	if b.CoversToSeq < 0 || b.CoversToSeq > h.seq {
		return 0, false, fmt.Errorf("%w: checkpoint covers seq %d of a log at seq %d", ErrWriter, b.CoversToSeq, h.seq)
	}
	if (b.Method == event.MethodFork) != (through == forkDoor) ||
		(b.Method == event.MethodFork) != (b.Fork != nil) || (b.Method == event.MethodRewind) != (b.Rewind != nil) {
		return 0, false, ErrWriter
	}
	if b.Frames != frameCount {
		return 0, false, fmt.Errorf("%w: checkpoint names %d frames, got %d", ErrWriter, b.Frames, frameCount)
	}
	if (b.Fork != nil || b.Rewind != nil) && b.RequestSeq != 0 {
		return 0, false, fmt.Errorf("%w: fork and rewind checkpoints do not answer a compaction request", ErrWriter)
	}
	if len(b.InheritedHooks) != 0 && through != forkDoor {
		return 0, false, fmt.Errorf("%w: inherited hooks only belong to the fork opening", ErrWriter)
	}
	if b.Method != event.MethodOpen {
		if err := h.answerCompact(ctx, tx, b.RequestSeq); err != nil {
			return 0, false, err
		}
	} else if b.RequestSeq != 0 {
		return 0, false, fmt.Errorf("%w: an opening checkpoint cannot answer compaction", ErrWriter)
	}
	if rev := b.Definition; rev != nil {
		if through != leaseDoor || b.Rewind != nil || !strings.HasPrefix(rev.Origin, "/") || rev.Digest == "" {
			return 0, false, fmt.Errorf("%w: invalid deployment window definition", ErrWriter)
		}
		tag, err := tx.Exec(ctx, pg.Write(`update sessions set definition_origin = $2, definition_digest = $3
			where id = $1 and agent_digest = '' and definition_origin not like 'embedded:%'
			and exists (select 1 from agent_definitions where digest = $3)`, h.sid, rev.Origin, rev.Digest))
		if err != nil {
			return 0, false, err
		}
		if tag.RowsAffected() != 1 {
			return 0, false, fmt.Errorf("%w: replacement window needs stored deployment bytes and an unpinned session", ErrWriter)
		}
	}
	var forkSeq, rewindTo, rewindRequest *int64
	children := []uuid.UUID{}
	var copies []event.Event
	if b.Fork != nil {
		forkSeq = &b.Fork.Seq
	}
	if r := b.Rewind; r != nil {
		if h.closePending {
			return 0, false, ErrClosing
		}
		if !slices.Contains(h.pendingRewinds, r.RequestSeq) || len(r.Reappended) != 0 ||
			!samePendingInputs(h.pendingInputs, r.ClearedInputs) {
			return 0, false, fmt.Errorf("%w: rewind checkpoint must name a pending request and exactly the pending inputs", ErrWriter)
		}
		var target int64
		if err := tx.QueryRow(ctx, pg.Read(`select (body ->> 'to_seq')::bigint from events
			where session_id = $1 and seq = $2 and kind = 'rewind_requested'`, h.sid, r.RequestSeq)).Scan(&target); err != nil {
			return 0, false, err
		}
		if r.ToSeq != target || b.CoversToSeq < r.RequestSeq {
			return 0, false, fmt.Errorf("%w: checkpoint must cover its rewind request and continue from its target", ErrWriter)
		}
		copies, err = h.rewindCopies(ctx, tx, r.RequestSeq)
		if err != nil {
			return 0, false, err
		}
		if len(copies) != 0 {
			r.Reappended = make([]int64, len(copies))
			for i := range copies {
				r.Reappended[i] = h.seq + 2 + int64(i)
			}
			ev.Body, err = replaceRewindRef(ev.Body, r)
			if err != nil {
				return 0, false, err
			}
		}
		if r.ClosedChildren != nil {
			children = r.ClosedChildren
		}
		rewindTo, rewindRequest = &r.ToSeq, &r.RequestSeq
	}
	seq, err := h.insert(ctx, tx, ev)
	if err != nil {
		return 0, false, err
	}
	if _, err := tx.Exec(ctx, pg.Write(`insert into checkpoint_index (session_id, seq, method, covers_to_seq,
		fork_seq, rewind_to_seq, rewind_request_seq, closed_children) values ($1,$2,$3,$4,$5,$6,$7,$8)`,
		h.sid, seq, string(b.Method), b.CoversToSeq, forkSeq, rewindTo, rewindRequest, children)); err != nil {
		return 0, false, err
	}
	h.checkpointSeq = seq
	if r := b.Rewind; r != nil {
		for _, copy := range copies {
			if _, err := h.insert(ctx, tx, copy); err != nil {
				return 0, false, err
			}
		}
		h.pendingInputs = append(h.pendingInputs[:0], r.Reappended...)
		h.pendingWake = append(h.pendingWake[:0], r.Reappended...)
		h.pendingRewinds = slices.DeleteFunc(h.pendingRewinds, func(seq int64) bool { return seq == r.RequestSeq })
	}
	return seq, false, nil
}

func samePendingInputs(pending, cleared []int64) bool {
	if slices.Equal(pending, cleared) {
		return true
	}
	if len(pending) != len(cleared) {
		return false
	}
	ordered := slices.Clone(cleared)
	slices.Sort(ordered)
	return slices.Equal(pending, ordered)
}

func replaceRewindRef(body json.RawMessage, r *event.RewindRef) (json.RawMessage, error) {
	var fields map[string]json.RawMessage
	if err := json.Unmarshal(body, &fields); err != nil {
		return nil, err
	}
	encoded, err := json.Marshal(r)
	if err != nil {
		return nil, err
	}
	fields["rewind"] = encoded
	return json.Marshal(fields)
}

const rewoundDeliveryPrefix = "rewound:"

func (h *lockedHead) rewindCopies(ctx context.Context, tx pg.Tx, request int64) ([]event.Event, error) {
	if len(h.pendingInputs) == 0 {
		return nil, nil
	}
	inputs, _, err := queryEvents(ctx, tx, `seq = any($2) and kind = 'input' order by seq`, h.sid, h.pendingInputs)
	if err != nil {
		return nil, err
	}
	if len(inputs) != len(h.pendingInputs) {
		return nil, fmt.Errorf("pending inputs of %s: read %d of %d", h.sid, len(inputs), len(h.pendingInputs))
	}
	prefix := rewoundDeliveryPrefix + strconv.FormatInt(request, 10) + ":"
	copies := inputs[:0]
	for _, old := range inputs {
		var fields map[string]json.RawMessage
		if err := json.Unmarshal(old.Body, &fields); err != nil {
			return nil, err
		}
		var prompt bool
		if value, exists := fields["prompt"]; exists {
			if err := json.Unmarshal(value, &prompt); err != nil {
				return nil, err
			}
		}
		if prompt {
			continue
		}
		var delivery string
		if err := json.Unmarshal(fields["delivery_id"], &delivery); err != nil {
			return nil, err
		}
		if original := fields["original_delivery_id"]; original == nil || string(original) == "null" {
			fields["original_delivery_id"] = fields["delivery_id"]
		}
		fields["delivery_id"], _ = json.Marshal(prefix + delivery)
		fields["wake"] = json.RawMessage("true")
		old.Body, err = json.Marshal(fields)
		if err != nil {
			return nil, err
		}
		copies = append(copies, old)
	}
	return copies, nil
}
