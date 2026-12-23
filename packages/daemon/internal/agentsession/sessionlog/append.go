package sessionlog

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"slices"
	"strings"

	"github.com/google/uuid"
	"github.com/jackc/pgx/v5"

	"github.com/sjawhar/legion/daemon/internal/agentsession/access"
	"github.com/sjawhar/legion/daemon/internal/agentsession/event"
	"github.com/sjawhar/legion/daemon/internal/platform/pg"
)

// Channel is the channel every commit that adds events notifies, with a Notice as payload.
const Channel = "agentsession"

// Notice is the payload of a NOTIFY on Channel: the session and its head seq once the commit
// landed. Follow yields one whose Session is uuid.Nil after a redial.
type Notice struct {
	Session uuid.UUID `json:"session"`
	Seq     int64     `json:"seq"`
}

// door is the call an event comes through, which decides the kinds and authors it takes.
type door uint8

const (
	gatewayDoor  door = iota + 1 // AppendInput: unfenced, idempotent by delivery id
	executorDoor                 // AppendResult: unfenced results and chunks
	leaseDoor                    // Write: fenced by the caller's epoch
	forkDoor                     // CreateFork: the first checkpoint, before a lease is possible
)

// AppendInput appends one gateway input under opts.
func (l *PG) AppendInput(ctx context.Context, sid uuid.UUID, actor event.Actor, in event.Event, opts AppendOpts) (int64, bool, error) {
	var seq int64
	var dup bool
	var parent uuid.UUID
	if opts.ParentEpoch != 0 {
		var err error
		parent, err = uuid.Parse(actor.ID)
		if err != nil || actor != event.SessionActor(parent) || in.Kind != event.KindInput {
			return 0, false, fmt.Errorf("%w: a task input needs its parent as author", ErrWriter)
		}
	}
	err := l.pool.Write(ctx, func(ctx context.Context, tx pg.Tx) error {
		if opts.ParentEpoch != 0 {
			if err := lockParentLease(ctx, tx, parent, opts.ParentEpoch); err != nil {
				return err
			}
		}
		seqs, dups, err := appendEvents(ctx, tx, sid, nil, gatewayDoor, actor, l.operators, opts, []event.Event{in})
		if err != nil {
			return err
		}
		seq, dup = seqs[0], dups[0]
		return nil
	})
	if err != nil {
		return 0, false, fmt.Errorf("sessionlog: append input to %s: %w", sid, err)
	}
	return seq, dup, nil
}

// AppendResult appends an executor's results and output chunks.
func (l *PG) AppendResult(ctx context.Context, sid uuid.UUID, evs ...event.Event) ([]int64, error) {
	var seqs []int64
	err := l.pool.Write(ctx, func(ctx context.Context, tx pg.Tx) error {
		var err error
		seqs, _, err = appendEvents(ctx, tx, sid, nil, executorDoor, event.Actor{}, nil, AppendOpts{}, evs)
		return err
	})
	if err != nil {
		return nil, fmt.Errorf("sessionlog: append results to %s: %w", sid, err)
	}
	return seqs, nil
}

// Write appends evs fenced by epoch. Each event's Epoch becomes epoch.
// A turn_started loses to an already committed rewind request, leaving its inputs pending.
func (l *PG) Write(ctx context.Context, sid uuid.UUID, epoch int64, evs ...event.Event) ([]int64, error) {
	var seqs []int64
	err := l.pool.Write(ctx, func(ctx context.Context, tx pg.Tx) error {
		var err error
		seqs, _, err = appendEvents(ctx, tx, sid, &epoch, leaseDoor, event.Actor{}, nil, AppendOpts{}, evs)
		return err
	})
	if err != nil {
		return nil, fmt.Errorf("sessionlog: write to %s at epoch %d: %w", sid, epoch, err)
	}
	return seqs, nil
}

// WriteChunks stores chunks as call's output chunks from, from+1, ..., fenced by epoch as Write is.
func (l *PG) WriteChunks(ctx context.Context, sid uuid.UUID, epoch int64, callID string, from int, chunks [][]byte) error {
	err := l.pool.Write(ctx, func(ctx context.Context, tx pg.Tx) error {
		h, err := lockHead(ctx, tx, sid, &epoch)
		if err != nil {
			return err
		}
		if len(chunks) > 0 {
			if err := h.requireChunkPlan(ctx, tx, callID); err != nil {
				return err
			}
		}
		for i, chunk := range chunks {
			if err := storeChunk(ctx, tx, sid, callID, from+i, chunk); err != nil {
				return err
			}
		}
		return nil
	})
	if err != nil {
		return fmt.Errorf("sessionlog: write chunks of %s call %s at epoch %d: %w", sid, callID, epoch, err)
	}
	return nil
}

// appendEvents appends evs to session sid in tx, under the lock of the session's row, which it
// takes first and, with epoch, only while the fence holds. Every check below reads the log under
// that lock, so no other append of the session runs between a check and its insert. It answers
// each event's seq (0 for a chunk) and whether it was a repeat that appended nothing. The row's
// head seq and summary are written back, and the commit notified, once, after the last event.
func appendEvents(ctx context.Context, tx pg.Tx, sid uuid.UUID, epoch *int64, through door, actor event.Actor, operators []string, opts AppendOpts, evs []event.Event) ([]int64, []bool, error) {
	h, err := lockHead(ctx, tx, sid, epoch)
	if err != nil {
		return nil, nil, err
	}
	seqs := make([]int64, len(evs))
	dups := make([]bool, len(evs))
	for i, ev := range evs {
		ev.Session = sid
		if epoch != nil {
			ev.Epoch = *epoch
		} else if through == gatewayDoor {
			ev.Epoch = 0
		}
		if err := admit(through, ev); err != nil {
			return nil, nil, fmt.Errorf("event %d (%s by %s): %w", i, ev.Kind, ev.Author, err)
		}
		body, err := event.ValidBody(ev.Body)
		if err != nil {
			return nil, nil, fmt.Errorf("event %d (%s): %w: %w", i, ev.Kind, ErrWriter, err)
		}
		ev.Body = body
		seqs[i], dups[i], err = h.apply(ctx, tx, through, actor, operators, opts, ev)
		if err != nil {
			return nil, nil, fmt.Errorf("event %d (%s): %w", i, ev.Kind, err)
		}
	}
	if !h.changed {
		return seqs, dups, nil
	}
	if err := h.save(ctx, tx); err != nil {
		return nil, nil, err
	}
	payload, err := json.Marshal(Notice{Session: sid, Seq: h.seq})
	if err != nil {
		return nil, nil, err
	}
	if _, err := tx.Exec(ctx, pg.Write(`select pg_notify($1, $2)`, Channel, string(payload))); err != nil {
		return nil, nil, fmt.Errorf("notify %s: %w", Channel, err)
	}
	return seqs, dups, nil
}

func kindAction(kind event.Kind) (access.Action, bool) {
	switch kind {
	case event.KindInput:
		return access.Message, true
	case event.KindCancelRequested:
		return access.Cancel, true
	case event.KindCloseRequested:
		return access.Close, true
	case event.KindCompactRequested:
		return access.Compact, true
	case event.KindRewindRequested:
		return access.Rewind, true
	case event.KindWorkspaceSet:
		return access.Workspace, true
	default:
		return "", false
	}
}

// admit refuses an event its door does not take: the gateway's door takes inputs and requests,
// the executor's results and chunks, and the lease holder's every other kind, tool_started by
// the executor (fenced by its Run's epoch) and the rest by the driver.
func admit(through door, ev event.Event) error {
	if !ev.Kind.Valid() || !ev.Author.Valid() {
		return ErrWriter
	}
	_, gateway := kindAction(ev.Kind)
	switch through {
	case gatewayDoor:
		if gateway && ev.Author != event.AuthorExecutor && (ev.Kind != event.KindRewindRequested || ev.Author == event.AuthorGateway) {
			return nil
		}
	case executorDoor:
		if (ev.Kind == event.KindToolResult || ev.Kind == event.KindOutputChunk) && ev.Author == event.AuthorExecutor {
			return nil
		}
	case forkDoor:
		if ev.Kind == event.KindCheckpoint && ev.Author != event.AuthorExecutor && ev.Epoch == 0 && ev.Actor == (event.Actor{}) {
			return nil
		}
	case leaseDoor:
		switch {
		case ev.Kind == event.KindWorkspaceSet && ev.Author == event.AuthorDriver:
			b, err := event.Decode[event.WorkspaceSet](ev.Body)
			if err == nil && isForkWorktree(b.Reason) {
				return nil
			}
		case gateway || ev.Kind == event.KindOutputChunk:
			return ErrWriter
		case ev.Kind == event.KindToolStarted:
			if ev.Author == event.AuthorExecutor || ev.Author == event.AuthorDriver {
				return nil
			}
		case ev.Author == event.AuthorDriver:
			return nil
		}
	}
	return ErrWriter
}

// lockedHead is a session's row as an append holds it locked: the next seq and the summary the
// appended events change.
type lockedHead struct {
	sid               uuid.UUID
	root              uuid.UUID
	owner             event.Actor
	ancestors         []uuid.UUID
	seq               int64
	pendingInputs     []int64
	pendingWake       []int64
	openTurn          int
	openCalls         []string
	state             State
	checkpointSeq     int64
	childEndPublished bool
	compactPending    bool
	closePending      bool
	workspace         *event.WorkspaceRef
	workspaceSet      bool
	pendingRewinds    []int64
	worktreePending   bool
	isChild           bool
	oneTurn           bool
	chunkPlan         string // last call verified for output in this transaction
	changed           bool
}

// lockHead locks session sid's row, with epoch only while the fence holds by the database's clock.
// In READ COMMITTED a lock that waited reads the row again and judges the fence on that version,
// so a write queued behind an Acquire that raised the epoch is refused.
func lockHead(ctx context.Context, tx pg.Tx, sid uuid.UUID, epoch *int64) (*lockedHead, error) {
	where, args := "id = $1", []any{sid}
	if epoch != nil {
		where += " and " + fence("$2", "clock_timestamp()")
		args = append(args, *epoch)
	}
	h := &lockedHead{sid: sid}
	var state, owner string
	err := tx.QueryRow(ctx, pg.Write(`select head_seq, pending_inputs, pending_wake, open_turn, open_calls, state,
			checkpoint_seq, child_end_published, compact_pending, close_pending, owner, ancestors, root_id,
			pending_rewinds, worktree_pending, parent_id is not null, one_turn
		from sessions where `+where+` for no key update`, args...)).Scan(
		&h.seq, &h.pendingInputs, &h.pendingWake, &h.openTurn, &h.openCalls, &state, &h.checkpointSeq, &h.childEndPublished,
		&h.compactPending, &h.closePending, &owner, &h.ancestors, &h.root,
		&h.pendingRewinds, &h.worktreePending, &h.isChild, &h.oneTurn)
	if errors.Is(err, pgx.ErrNoRows) {
		if epoch == nil {
			return nil, ErrNoSession
		}
		return nil, missingOr(ctx, tx, sid, ErrFenced)
	}
	if err != nil {
		return nil, err
	}
	h.owner, err = event.ParseActor(owner)
	if err != nil {
		return nil, err
	}
	h.state = State(state)
	return h, nil
}

func (h *lockedHead) save(ctx context.Context, tx pg.Tx) error {
	var workspace *string
	if h.workspace != nil {
		encoded, err := json.Marshal(h.workspace)
		if err != nil {
			return err
		}
		text := string(encoded)
		workspace = &text
	}
	_, err := tx.Exec(ctx, pg.Write(`update sessions set head_seq = $2, pending_inputs = $3, pending_wake = $4,
			open_turn = $5, open_calls = $6, state = $7, checkpoint_seq = $8, child_end_published = $9, compact_pending = $12,
			close_pending = $13, pending_rewinds = $14, worktree_pending = $15,
			workspace = case when $10 then $11::jsonb else workspace end
		where id = $1`,
		h.sid, h.seq, h.pendingInputs, h.pendingWake, h.openTurn, h.openCalls, string(h.state), h.checkpointSeq,
		h.childEndPublished, h.workspaceSet, workspace, h.compactPending, h.closePending, h.pendingRewinds, h.worktreePending))
	return err
}

// apply checks ev against what the log holds, inserts it under the next seq and updates the
// summary. A repeated delivery, and a second result for a call, insert nothing and answer the
// first entry's seq. A chunk is stored by (call, n) and answers seq 0.
func (h *lockedHead) apply(ctx context.Context, tx pg.Tx, through door, actor event.Actor, operators []string, opts AppendOpts, ev event.Event) (int64, bool, error) {
	switch ev.Kind {
	case event.KindOutputChunk:
		return 0, false, h.insertChunk(ctx, tx, ev)
	case event.KindWorkspaceSet:
		if through == leaseDoor {
			return h.applyForkWorktree(ctx, tx, ev)
		}
		return h.applyGateway(ctx, tx, actor, operators, opts, ev)
	case event.KindInput, event.KindCancelRequested, event.KindCompactRequested, event.KindCloseRequested,
		event.KindRewindRequested:
		return h.applyGateway(ctx, tx, actor, operators, opts, ev)
	case event.KindToolPlanned, event.KindToolStarted, event.KindToolResult:
		return h.applyCall(ctx, tx, through, ev)
	case event.KindTurnStarted, event.KindTurnEnded:
		if ev.Kind == event.KindTurnStarted && len(h.pendingRewinds) != 0 {
			return 0, false, ErrRewinding
		}
		var b struct {
			Turn      int            `json:"turn"`
			InputSeqs []int64        `json:"input_seqs"`
			Code      event.TurnCode `json:"code"`
		}
		if err := json.Unmarshal(ev.Body, &b); err != nil {
			return 0, false, fmt.Errorf("%w: %w", ErrWriter, err)
		}
		if b.Turn <= 0 {
			return 0, false, fmt.Errorf("%w: turn %d is not positive", ErrWriter, b.Turn)
		}
		if ev.Kind == event.KindTurnEnded && !b.Code.Valid() {
			return 0, false, fmt.Errorf("%w: a turn does not end with %q", ErrWriter, b.Code)
		}
		seq, err := h.insert(ctx, tx, ev)
		if err != nil {
			return 0, false, err
		}
		h.openTurn = 0
		if ev.Kind == event.KindTurnStarted {
			h.openTurn = b.Turn
		}
		taken := func(s int64) bool { return slices.Contains(b.InputSeqs, s) }
		h.pendingInputs = slices.DeleteFunc(h.pendingInputs, taken)
		h.pendingWake = slices.DeleteFunc(h.pendingWake, taken)
		return seq, false, nil
	case event.KindCheckpoint:
		return h.applyCheckpoint(ctx, tx, through, ev)
	case event.KindCancelApplied:
		b, err := event.Decode[event.CancelApplied](ev.Body)
		if err != nil {
			return 0, false, fmt.Errorf("%w: %w", ErrWriter, err)
		}
		switch b.Code {
		case event.CodeCancelled, event.CodeCostLimit, event.CodeContextOverflow, event.CodeRefusedLoop:
		default:
			return 0, false, fmt.Errorf("%w: a turn is not stopped for %q", ErrWriter, b.Code)
		}
		if len(h.openCalls) > 0 {
			// The same row lock fences tool_started, so no call removed here can still start.
			if err := tx.QueryRow(ctx, pg.Read(`select array(
				select calls.id from unnest($2::text[]) with ordinality as calls(id, position)
				where exists (select 1 from events where session_id = $1 and kind = 'tool_started'
					and call_id = calls.id) order by calls.position
			)`, h.sid, h.openCalls)).Scan(&h.openCalls); err != nil {
				return 0, false, err
			}
		}
		seq, err := h.insert(ctx, tx, ev)
		return seq, false, err
	case event.KindCompactionFailed:
		seq, err := h.insert(ctx, tx, ev)
		if err == nil {
			h.compactPending = false
		}
		return seq, false, err
	case event.KindSessionEnded:
		b, err := event.Decode[event.SessionEnded](ev.Body)
		if err != nil {
			return 0, false, fmt.Errorf("%w: %w", ErrWriter, err)
		}
		if !slices.Equal(b.RefusedRewinds, h.pendingRewinds) ||
			(len(b.RefusedRewinds) != 0 && (!h.closePending || b.Code != event.CodeClosed)) {
			return 0, false, fmt.Errorf("%w: a close must refuse exactly the pending rewinds", ErrWriter)
		}
		seq, err := h.insert(ctx, tx, ev)
		if err == nil {
			h.state = StateEnded
			h.pendingRewinds = h.pendingRewinds[:0]
		}
		return seq, false, err
	case event.KindChildEndPublished:
		seq, err := h.insert(ctx, tx, ev)
		if err == nil {
			h.childEndPublished = true
		}
		return seq, false, err
	default:
		seq, err := h.insert(ctx, tx, ev)
		return seq, false, err
	}
}

func (h *lockedHead) applyGateway(ctx context.Context, tx pg.Tx, actor event.Actor, operators []string, opts AppendOpts, ev event.Event) (int64, bool, error) {
	if !actor.CanAct() {
		return 0, false, fmt.Errorf("invalid actor %q (via %q): %w", actor, actor.Via, ErrWriter)
	}
	if ev.Actor != (event.Actor{}) {
		return 0, false, ErrWriter
	}
	action, _ := kindAction(ev.Kind)
	relation := access.Relate(h.sid, h.owner, h.ancestors, operators, actor)
	if !access.Permits(relation, action) {
		return 0, false, forbidden(h.sid, actor, relation, action)
	}
	ev.Actor = actor
	if ev.Kind == event.KindRewindRequested {
		return h.applyRewindRequest(ctx, tx, ev)
	}
	var b struct {
		DeliveryID         string                `json:"delivery_id"`
		Wake               bool                  `json:"wake"`
		Source             event.Source          `json:"source"`
		Workspace          *event.WorkspaceRef   `json:"workspace"`
		Reason             event.WorkspaceReason `json:"reason"`
		OriginalDeliveryID json.RawMessage       `json:"original_delivery_id"`
	}
	if err := json.Unmarshal(ev.Body, &b); err != nil {
		return 0, false, fmt.Errorf("%w: %w", ErrWriter, err)
	}
	task := ev.Kind == event.KindInput && b.Source == event.SourceParent
	if task != (opts.ParentEpoch != 0) {
		return 0, false, fmt.Errorf("%w: only task inputs carry a parent lease epoch", ErrWriter)
	}
	if task && (ev.Author != event.AuthorDriver || len(h.ancestors) == 0 ||
		actor != event.SessionActor(h.ancestors[len(h.ancestors)-1]) || b.DeliveryID != "task:"+h.sid.String()) {
		return 0, false, fmt.Errorf("%w: invalid task input for child %s", ErrWriter, h.sid)
	}
	if ev.Kind == event.KindWorkspaceSet && isForkWorktree(b.Reason) {
		return 0, false, ErrWriter
	}
	if ev.Kind == event.KindWorkspaceSet && b.Workspace != nil {
		if err := claimDirectory(ctx, tx, *b.Workspace, h.owner, h.root, relation == access.Operator, h.sid); err != nil {
			return 0, false, err
		}
	}
	if b.DeliveryID == "" {
		return 0, false, fmt.Errorf("%w: %s needs a delivery id", ErrWriter, ev.Kind)
	}
	first, storedActor, storedVia, err := deliverySeq(ctx, tx, h.sid, b.DeliveryID)
	if err != nil {
		return 0, false, err
	}
	forgedOriginal := ev.Kind == event.KindInput && b.OriginalDeliveryID != nil
	if first != 0 && !forgedOriginal {
		if storedActor != actor.String() || storedVia != actor.Via {
			return 0, false, fmt.Errorf("delivery id %q of session %s is held by another actor: %w", b.DeliveryID, h.sid, ErrDeliveryTaken)
		}
		return first, true, nil
	}
	if forgedOriginal {
		return 0, false, fmt.Errorf("%w: original_delivery_id is reserved for rewind replacements", ErrWriter)
	}
	if strings.HasPrefix(b.DeliveryID, rewoundDeliveryPrefix) {
		return 0, false, fmt.Errorf("%w: %q is reserved for rewind replacements", ErrWriter, rewoundDeliveryPrefix)
	}
	if h.state == StateEnded {
		return 0, false, ErrEnded
	}
	if ev.Kind == event.KindInput && len(h.pendingRewinds) != 0 {
		return 0, false, ErrRewinding
	}
	busy := h.openTurn > 0 || len(h.pendingWake) > 0
	if opts.IfIdle && busy {
		return 0, false, ErrBusy
	}
	if opts.IfBusy && !busy {
		return 0, false, ErrIdle
	}
	if ev.Kind == event.KindInput && opts.ValidateInput != nil {
		if err := opts.ValidateInput(); err != nil {
			return 0, false, err
		}
	}
	wake := b.Wake
	if ev.Kind == event.KindInput && len(opts.WakeWhenAllOf) > 0 {
		wake = true
		for _, id := range opts.WakeWhenAllOf {
			if id == b.DeliveryID {
				continue
			}
			seq, _, _, err := deliverySeq(ctx, tx, h.sid, id)
			if err != nil {
				return 0, false, err
			}
			if seq == 0 {
				wake = false
				break
			}
		}
		if wake != b.Wake {
			var fields map[string]json.RawMessage
			if err := json.Unmarshal(ev.Body, &fields); err != nil {
				return 0, false, fmt.Errorf("%w: %w", ErrWriter, err)
			}
			fields["wake"], _ = json.Marshal(wake)
			body, err := json.Marshal(fields)
			if err != nil {
				return 0, false, err
			}
			ev.Body = body
		}
	}
	seq, err := h.insert(ctx, tx, ev)
	if err != nil {
		return 0, false, err
	}
	switch ev.Kind {
	case event.KindInput:
		// A quiet input waits for no turn: one at or before a checkpoint is in its window, and
		// one after it is in the tail, so only a wake input is unfinished.
		if wake {
			h.pendingInputs = append(h.pendingInputs, seq)
			h.pendingWake = append(h.pendingWake, seq)
		}
	case event.KindCompactRequested:
		h.compactPending = true
	case event.KindCloseRequested:
		h.closePending = true
	case event.KindWorkspaceSet:
		h.setWorkspace(b.Workspace)
	}
	return seq, false, nil
}

// applyCall takes a call's plan, start or result. A call is planned once in a turn and started
// once, starts only once planned, before its result and while its turn has no cancel applied, and
// has one result: a later result, the executor's or the driver's, commits nothing and answers the
// first one's seq, as a repeated delivery does.
func (h *lockedHead) applyCall(ctx context.Context, tx pg.Tx, through door, ev event.Event) (int64, bool, error) {
	var b struct {
		Turn   int                `json:"turn"`
		CallID string             `json:"call_id"`
		Status event.ResultStatus `json:"status"`
	}
	if err := json.Unmarshal(ev.Body, &b); err != nil {
		return 0, false, fmt.Errorf("%w: %w", ErrWriter, err)
	}
	if b.CallID == "" {
		return 0, false, fmt.Errorf("%w: %s names no call", ErrWriter, ev.Kind)
	}
	call, err := callState(ctx, tx, h.sid, b.CallID)
	if err != nil {
		return 0, false, err
	}
	switch ev.Kind {
	case event.KindToolPlanned:
		if b.Turn <= 0 {
			return 0, false, fmt.Errorf("%w: call %s names turn %d", ErrWriter, b.CallID, b.Turn)
		}
		if call.planned {
			return 0, false, fmt.Errorf("%w: call %s is already planned", ErrWriter, b.CallID)
		}
		seq, err := h.insert(ctx, tx, ev)
		if err == nil {
			h.openCalls = append(h.openCalls, b.CallID)
		}
		return seq, false, err
	case event.KindToolStarted:
		if len(h.pendingRewinds) != 0 {
			return 0, false, fmt.Errorf("%w: a rewind is pending", ErrCancelled)
		}
		switch {
		case !call.planned:
			return 0, false, fmt.Errorf("call %s: %w", b.CallID, ErrNotPlanned)
		case call.started:
			return 0, false, fmt.Errorf("call %s: %w", b.CallID, ErrStarted)
		case call.result > 0:
			return 0, false, fmt.Errorf("call %s: %w", b.CallID, ErrResultExists)
		case (ev.Author == event.AuthorDriver) != (call.placement == event.PlacementDriver):
			return 0, false, fmt.Errorf("%w: %s starts call %s placed on the %s", ErrWriter, ev.Author, b.CallID, call.placement)
		}
		var cancelled bool
		if err := tx.QueryRow(ctx, pg.Read(`select exists (select 1 from events
			where session_id = $1 and kind = 'cancel_applied' and (body ->> 'turn')::integer = $2)`,
			h.sid, call.turn)).Scan(&cancelled); err != nil {
			return 0, false, err
		}
		if cancelled {
			return 0, false, fmt.Errorf("call %s of turn %d: %w", b.CallID, call.turn, ErrCancelled)
		}
		seq, err := h.insert(ctx, tx, ev)
		return seq, false, err
	default:
		if !resultStatus(through, b.Status) {
			return 0, false, fmt.Errorf("%w: status %q from %s", ErrWriter, b.Status, ev.Author)
		}
		if !call.planned {
			return 0, false, fmt.Errorf("call %s: %w", b.CallID, ErrNotPlanned)
		}
		if call.result > 0 {
			return call.result, true, nil
		}
		seq, err := h.insert(ctx, tx, ev)
		if err == nil {
			h.openCalls = slices.DeleteFunc(h.openCalls, func(c string) bool { return c == b.CallID })
		}
		return seq, false, err
	}
}

// resultStatus reports whether a result of status may come through door: not_started is the
// executor's alone and may_have_run the driver's alone.
func resultStatus(through door, status event.ResultStatus) bool {
	switch status {
	case event.StatusOK, event.StatusError, event.StatusCancelled, event.StatusTimeout:
		return true
	case event.StatusNotStarted:
		return through == executorDoor
	case event.StatusMayHaveRun:
		return through == leaseDoor
	}
	return false
}

func (h *lockedHead) insert(ctx context.Context, tx pg.Tx, ev event.Event) (int64, error) {
	seq := h.seq + 1
	var actor, via any
	if _, gateway := kindAction(ev.Kind); gateway {
		actor = ev.Actor.String()
		if ev.Actor.Via != "" {
			via = ev.Actor.Via
		}
	}
	_, err := tx.Exec(ctx, pg.Write(`insert into events (session_id, seq, kind, author, epoch, body, raw, actor, actor_via)
		values ($1, $2, $3, $4, $5, $6, $7, $8, $9)`,
		h.sid, seq, string(ev.Kind), string(ev.Author), ev.Epoch, string(ev.Body), ev.Raw, actor, via))
	if err != nil {
		return 0, err
	}
	h.seq = seq
	h.changed = true
	return seq, nil
}

func (h *lockedHead) insertChunk(ctx context.Context, tx pg.Tx, ev event.Event) error {
	var b event.OutputChunk
	if err := json.Unmarshal(ev.Body, &b); err != nil {
		return fmt.Errorf("%w: %w", ErrWriter, err)
	}
	if err := h.requireChunkPlan(ctx, tx, b.CallID); err != nil {
		return err
	}
	return storeChunk(ctx, tx, ev.Session, b.CallID, b.N, ev.Raw)
}

// requireChunkPlan runs under the session lock. A plan remains in the log after the call ends;
// late and repeated output from that call is still valid. A batch for one call needs one lookup.
func (h *lockedHead) requireChunkPlan(ctx context.Context, tx pg.Tx, call string) error {
	if call == "" {
		return fmt.Errorf("%w: a chunk needs a call", ErrWriter)
	}
	if h.chunkPlan == call {
		return nil
	}
	state, err := callState(ctx, tx, h.sid, call)
	if err != nil {
		return err
	}
	if !state.planned {
		return fmt.Errorf("call %s: %w", call, ErrNotPlanned)
	}
	h.chunkPlan = call
	return nil
}

// storeChunk stores chunk n of call's output, keeping a chunk already stored under (call, n).
func storeChunk(ctx context.Context, tx pg.Tx, sid uuid.UUID, call string, n int, chunk []byte) error {
	if call == "" || n < 0 || chunk == nil {
		return fmt.Errorf("%w: a chunk needs a call, an n >= 0 and its bytes", ErrWriter)
	}
	_, err := tx.Exec(ctx, pg.Write(`insert into output_chunks (session_id, call_id, n, bytes) values ($1, $2, $3, $4)
		on conflict do nothing`, sid, call, n, chunk))
	return err
}

// deliverySeq returns the first event and its actor for id, or a zero seq if id has not been used.
func deliverySeq(ctx context.Context, tx pg.Tx, sid uuid.UUID, id string) (seq int64, actor, via string, err error) {
	err = tx.QueryRow(ctx, pg.Read(`select seq, actor, coalesce(actor_via, '') from events
		where session_id = $1 and delivery_id = $2`, sid, id)).Scan(&seq, &actor, &via)
	if errors.Is(err, pgx.ErrNoRows) {
		return 0, "", "", nil
	}
	return seq, actor, via, err
}

// callFacts is what a session's log holds of one call: its plan and the turn that planned it, its
// start, and its result's seq.
type callFacts struct {
	planned, started bool
	turn             int
	placement        event.Placement
	result           int64
}

// callState reads session sid's facts of call. Only the plan's body is read, for its turn: a
// result's body can be large.
func callState(ctx context.Context, tx pg.Tx, sid uuid.UUID, call string) (callFacts, error) {
	var facts callFacts
	rows, err := tx.Query(ctx, pg.Read(`select kind, seq,
			case when kind = 'tool_planned' then (body ->> 'turn')::integer else 0 end,
			case when kind = 'tool_planned' then coalesce(body ->> 'placement', '') else '' end
		from events where session_id = $1 and call_id = $2`, sid, call))
	if err != nil {
		return facts, err
	}
	defer rows.Close()
	for rows.Next() {
		var kind string
		var seq int64
		var turn int
		var placement string
		if err := rows.Scan(&kind, &seq, &turn, &placement); err != nil {
			return facts, err
		}
		switch event.Kind(kind) {
		case event.KindToolPlanned:
			facts.planned, facts.turn, facts.placement = true, turn, event.Placement(placement)
		case event.KindToolStarted:
			facts.started = true
		case event.KindToolResult:
			facts.result = seq
		}
	}
	return facts, rows.Err()
}
