package sessionlog

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"slices"

	"github.com/google/uuid"
	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgconn"

	"github.com/sjawhar/legion/daemon/internal/agentsession/access"
	"github.com/sjawhar/legion/daemon/internal/agentsession/event"
	"github.com/sjawhar/legion/daemon/internal/fault"
	"github.com/sjawhar/legion/daemon/internal/platform/pg"
)

// Channel is the channel every commit that adds events notifies, with a Notice as payload.
const Channel = "agentsession"

// Notice is the payload of a NOTIFY on Channel: the session and its head seq once the commit
// landed, and Owner, the holder of the session's lease when the commit locked the session's row,
// empty when no lease was live. Follow yields one whose Session is uuid.Nil after a redial.
type Notice struct {
	Session uuid.UUID `json:"session"`
	Seq     int64     `json:"seq"`
	Owner   string    `json:"owner,omitempty"`
	Ended   bool      `json:"ended,omitempty"`
	// StateChanged marks an out-of-band session row change, not a new event.
	StateChanged bool `json:"state_changed,omitempty"`
}

// door is the call an event comes through, which decides the kinds and authors it takes.
type door uint8

const (
	gatewayDoor  door = iota + 1 // AppendInput: unfenced, idempotent by delivery id
	executorDoor                 // AppendResult: unfenced results and chunks
	leaseDoor                    // Write: fenced by the caller's epoch
)

// AppendInput appends one gateway input under opts.
func (l *PG) AppendInput(ctx context.Context, sid uuid.UUID, actor event.Actor, in event.Event, opts AppendOpts) (int64, bool, error) {
	var seq int64
	var dup bool
	err := l.pool.Write(ctx, func(ctx context.Context, tx pg.Tx) error {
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
	seqs, err := l.appendStepOrBatch(ctx, sid, nil, executorDoor, evs)
	if err != nil {
		return nil, fmt.Errorf("sessionlog: append results to %s: %w", sid, err)
	}
	return seqs, nil
}

// AppendFileResult returns the sequence only when this call inserted its result.
// A prior driver may have recorded a failure for the same call instead.
func (l *PG) AppendFileResult(ctx context.Context, sid uuid.UUID, ev event.Event) (int64, error) {
	if checked, call, ok := stepEvent(executorDoor, ev); ok && ev.Kind == event.KindToolResult {
		seq, inserted, err := l.appendStep(ctx, sid, nil, checked, call)
		if inserted {
			return seq, err
		}
		return 0, err
	}
	return 0, ErrWriter
}

// Write appends evs fenced by epoch. Each event's Epoch becomes epoch.
func (l *PG) Write(ctx context.Context, sid uuid.UUID, epoch int64, evs ...event.Event) ([]int64, error) {
	seqs, err := l.appendStepOrBatch(ctx, sid, &epoch, leaseDoor, evs)
	if err != nil {
		return nil, fmt.Errorf("sessionlog: write to %s at epoch %d: %w", sid, epoch, err)
	}
	return seqs, nil
}

// appendStepOrBatch gives each single reply, plan, start and result one statement between BEGIN
// and COMMIT. Mixed batches, chunks and other kinds keep their common summary update in Go.
func (l *PG) appendStepOrBatch(ctx context.Context, sid uuid.UUID, epoch *int64, through door, evs []event.Event) ([]int64, error) {
	if len(evs) == 1 {
		if ev, callID, ok := stepEvent(through, evs[0]); ok {
			seq, _, err := l.appendStep(ctx, sid, epoch, ev, callID)
			if err != nil {
				return nil, err
			}
			return []int64{seq}, nil
		}
	}
	if through == leaseDoor && len(evs) == 2 && evs[0].Kind == event.KindModelReply && evs[1].Kind == event.KindToolPlanned {
		reply, _, validReply := stepEvent(through, evs[0])
		plan, call, validPlan := stepEvent(through, evs[1])
		if validReply && validPlan {
			body, err := event.Decode[event.ModelReply](reply.Body)
			if err == nil && body.RequestSeq > 0 {
				return l.appendReplyPlan(ctx, sid, *epoch, body.RequestSeq, reply, plan, call)
			}
		}
	}
	var seqs []int64
	err := l.pool.Write(ctx, func(ctx context.Context, tx pg.Tx) error {
		var err error
		seqs, _, err = appendEvents(ctx, tx, sid, epoch, through, event.Actor{}, nil, AppendOpts{}, evs)
		return err
	})
	return seqs, err
}

// appendReplyPlan composes two existing appends after taking the session lock and checking the
// fence. Only the plan advances the head and notifies; the reply and plan commit together.
func (l *PG) appendReplyPlan(ctx context.Context, sid uuid.UUID, epoch, expected int64, reply, plan event.Event, call string) ([]int64, error) {
	var seq *int64
	stmt := pg.Write(`with locked as materialized (
		select head_seq, lease_epoch, lease_expires_at from sessions where id = $1 for no key update
	), permitted as materialized (
		select head_seq from locked where `+fence("$2", "clock_timestamp()")+`
	), replied as materialized (
		select public.agentsession_append_event($1, head_seq + 1, 'model_reply', 'driver', $2, $4, $5, '', null) as seq
		from permitted where head_seq = $3
	), planned as materialized (
		select public.agentsession_append_event($1, seq + 1, 'tool_planned', 'driver', $2, $6, $7, $8, $9) as seq
		from replied
	)
	select planned.seq from permitted left join planned on true`,
		sid, epoch, expected, string(reply.Body), reply.Raw, string(plan.Body), plan.Raw, call, Channel)
	err := l.pool.Write(ctx, func(ctx context.Context, tx pg.Tx) error {
		return tx.QueryRow(ctx, stmt).Scan(&seq)
	})
	if errors.Is(err, pgx.ErrNoRows) {
		return nil, l.pool.Write(ctx, func(ctx context.Context, tx pg.Tx) error {
			return missingOr(ctx, tx, sid, ErrFenced)
		})
	}
	if err != nil {
		return nil, appendCallError(err)
	}
	if seq == nil {
		return nil, ErrHeadMoved
	}
	return []int64{*seq - 1, *seq}, nil
}

// Let the batch path produce validation errors under the lock, preserving the precedence
// of a missing session or stale lease over an invalid event.
func stepEvent(through door, ev event.Event) (event.Event, string, bool) {
	switch ev.Kind {
	case event.KindModelReply, event.KindToolPlanned, event.KindToolStarted, event.KindToolResult:
	default:
		return ev, "", false
	}
	if err := admit(through, ev); err != nil {
		return ev, "", false
	}
	body, err := event.ValidBody(ev.Body)
	if err != nil {
		return ev, "", false
	}
	ev.Body = body
	if ev.Kind == event.KindModelReply {
		return ev, "", true
	}
	callID, err := appendCallID(through, ev)
	return ev, callID, err == nil
}

func (l *PG) appendStep(ctx context.Context, sid uuid.UUID, epoch *int64, ev event.Event, callID string) (int64, bool, error) {
	if epoch != nil {
		ev.Epoch = *epoch
	}
	var seq int64
	// Check the database clock and epoch on the version returned by the row lock, not
	// the statement's initial snapshot. The function reads call facts after that lock.
	stmt := pg.Write(`with locked as materialized (
		select head_seq, lease_epoch, lease_expires_at from sessions where id = $1 for no key update
	), appended as materialized (
		select public.agentsession_append_event($1, head_seq + 1, $3, $4, $5, $6, $7, $8, $9) as seq,
			head_seq + 1 as expected
		from locked where $2::bigint is null or (`+fence("$2", "clock_timestamp()")+`)
	)
	select case when seq = expected then seq else -seq end from appended`,
		sid, epoch, string(ev.Kind), string(ev.Author), ev.Epoch, string(ev.Body), ev.Raw, callID, Channel)
	err := l.pool.Write(ctx, func(ctx context.Context, tx pg.Tx) error {
		return tx.QueryRow(ctx, stmt).Scan(&seq)
	})
	if errors.Is(err, pgx.ErrNoRows) {
		if epoch == nil {
			return 0, false, ErrNoSession
		}
		return 0, false, l.pool.Write(ctx, func(ctx context.Context, tx pg.Tx) error {
			return missingOr(ctx, tx, sid, ErrFenced)
		})
	}
	if err != nil {
		return 0, false, fmt.Errorf("event 0 (%s): %w", ev.Kind, appendCallError(err))
	}
	// A negative sequence is the existing result, not evidence that this
	// particular event committed. Scalars keep the same one-statement path.
	if seq < 0 {
		return -seq, false, nil
	}
	return seq, true, nil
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
	if opts.ObservedQuarantine != nil {
		*opts.ObservedQuarantine = h.quarantineReason
	}
	if !h.changed {
		return seqs, dups, nil
	}
	if err := h.save(ctx, tx); err != nil {
		return nil, nil, err
	}
	payload, err := json.Marshal(Notice{Session: sid, Seq: h.seq, Owner: h.holder, Ended: h.state == StateEnded})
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
	if ev.Version != 0 || !ev.Kind.Valid() || !ev.Author.Valid() {
		return ErrWriter
	}
	_, gateway := kindAction(ev.Kind)
	switch through {
	case gatewayDoor:
		if gateway && ev.Author != event.AuthorExecutor {
			return nil
		}
	case executorDoor:
		if (ev.Kind == event.KindToolResult || ev.Kind == event.KindOutputChunk) && ev.Author == event.AuthorExecutor {
			return nil
		}
	case leaseDoor:
		switch {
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
	chunkPlan         string // last call verified for output in this transaction
	changed           bool
	// holder is the owner of the session's lease while it was live when the row was locked, else
	// empty; the commit's Notice carries it.
	holder           string
	quarantineReason string
}

// lockHead locks session sid's row and then, with epoch, judges the fence on the version the lock
// returned, by the database's clock read after the lock, as appendStep does: a write that waited
// behind an Acquire that raised the epoch, or behind another lock while the lease ran out, is
// refused. Postgres reads a waiting lock's row again only when another transaction changed it, so
// a fence judged in the locking statement itself would let a stale write that waited on a lock
// alone commit.
func lockHead(ctx context.Context, tx pg.Tx, sid uuid.UUID, epoch *int64) (*lockedHead, error) {
	h := &lockedHead{sid: sid}
	var state, owner string
	err := tx.QueryRow(ctx, pg.Write(`with locked as materialized (
			select head_seq, pending_inputs, pending_wake, open_turn, open_calls, state, checkpoint_seq,
				child_end_published, compact_pending, close_pending, owner, ancestors, root_id,
				lease_epoch, lease_owner, lease_expires_at, quarantined, fault_reason
			from sessions where id = $1 for no key update
		)
		select head_seq, pending_inputs, pending_wake, open_turn, open_calls, state, checkpoint_seq,
			child_end_published, compact_pending, close_pending, owner, ancestors, root_id,
			case when lease_expires_at > clock_timestamp() then coalesce(lease_owner, '') else '' end,
			case when quarantined then fault_reason else '' end
		from locked where $2::bigint is null or (`+fence("$2", "clock_timestamp()")+`)`, sid, epoch)).Scan(
		&h.seq, &h.pendingInputs, &h.pendingWake, &h.openTurn, &h.openCalls, &state, &h.checkpointSeq, &h.childEndPublished,
		&h.compactPending, &h.closePending, &owner, &h.ancestors, &h.root, &h.holder, &h.quarantineReason)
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
			close_pending = $13,
			workspace = case when $10 then $11::jsonb else workspace end
		where id = $1`,
		h.sid, h.seq, h.pendingInputs, h.pendingWake, h.openTurn, h.openCalls, string(h.state), h.checkpointSeq,
		h.childEndPublished, h.workspaceSet, workspace, h.compactPending, h.closePending))
	return err
}

// apply checks ev against what the log holds, inserts it under the next seq and updates the
// summary. A repeated delivery, and a second result for a call, insert nothing and answer the
// first entry's seq. A chunk is stored by (call, n) and answers seq 0.
func (h *lockedHead) apply(ctx context.Context, tx pg.Tx, through door, actor event.Actor, operators []string, opts AppendOpts, ev event.Event) (int64, bool, error) {
	switch ev.Kind {
	case event.KindOutputChunk:
		return 0, false, h.insertChunk(ctx, tx, ev)
	case event.KindInput, event.KindCancelRequested, event.KindCompactRequested, event.KindCloseRequested,
		event.KindWorkspaceSet:
		return h.applyGateway(ctx, tx, actor, operators, opts, ev)
	case event.KindToolPlanned, event.KindToolStarted, event.KindToolResult:
		return h.applyCall(ctx, tx, through, ev)
	case event.KindTurnStarted, event.KindTurnEnded:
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
		var b struct {
			CoversToSeq int64 `json:"covers_to_seq"`
		}
		if err := json.Unmarshal(ev.Body, &b); err != nil {
			return 0, false, fmt.Errorf("%w: %w", ErrWriter, err)
		}
		if b.CoversToSeq < 0 || b.CoversToSeq > h.seq {
			return 0, false, fmt.Errorf("%w: checkpoint covers seq %d of a log at seq %d", ErrWriter, b.CoversToSeq, h.seq)
		}
		seq, err := h.insert(ctx, tx, ev)
		if err == nil {
			h.checkpointSeq, h.compactPending = seq, false
		}
		return seq, false, err
	case event.KindCancelApplied:
		b, err := event.Decode[event.CancelApplied](ev.Body)
		if err != nil {
			return 0, false, fmt.Errorf("%w: %w", ErrWriter, err)
		}
		switch b.Code {
		case event.CodeCancelled, event.CodeCostLimit, event.CodeContextOverflow, event.CodeHistoryRefused, event.CodeRefusedLoop:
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
		seq, err := h.insert(ctx, tx, ev)
		if err == nil {
			h.state = StateEnded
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
	var b struct {
		DeliveryID string              `json:"delivery_id"`
		Wake       bool                `json:"wake"`
		Workspace  *event.WorkspaceRef `json:"workspace"`
	}
	if err := json.Unmarshal(ev.Body, &b); err != nil {
		return 0, false, fmt.Errorf("%w: %w", ErrWriter, err)
	}
	if b.DeliveryID == "" {
		return 0, false, fmt.Errorf("%w: %s needs a delivery id", ErrWriter, ev.Kind)
	}
	first, storedActor, storedVia, err := deliverySeq(ctx, tx, h.sid, b.DeliveryID)
	if err != nil {
		return 0, false, err
	}
	if first != 0 {
		if storedActor != actor.String() || storedVia != actor.Via {
			return 0, false, fmt.Errorf("delivery id %q of session %s is held by another actor: %w", b.DeliveryID, h.sid, ErrDeliveryTaken)
		}
		return first, true, nil
	}
	if opts.RequireRunnable && h.quarantineReason != "" {
		return 0, false, &Quarantined{Reason: h.quarantineReason}
	}
	if h.state == StateEnded {
		return 0, false, ErrEnded
	}
	busy := h.openTurn > 0 || len(h.pendingWake) > 0
	if opts.IfIdle && busy {
		return 0, false, ErrBusy
	}
	if opts.IfBusy && !busy && h.quarantineReason == "" {
		return 0, false, ErrIdle
	}
	if ev.Kind == event.KindWorkspaceSet && b.Workspace != nil {
		dir, err := canonicalDirectory(b.Workspace.Dir)
		if err != nil {
			return 0, false, err
		}
		b.Workspace.Dir = dir
		if err := claimDirectory(ctx, tx, *b.Workspace, h.owner, h.root, relation == access.Operator, h.sid); err != nil {
			return 0, false, err
		}
		var fields map[string]json.RawMessage
		if err := json.Unmarshal(ev.Body, &fields); err != nil {
			return 0, false, err
		}
		fields["workspace"], err = json.Marshal(b.Workspace)
		if err != nil {
			return 0, false, err
		}
		if ev.Body, err = json.Marshal(fields); err != nil {
			return 0, false, err
		}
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
	ev.Actor = actor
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
		h.workspace, h.workspaceSet = b.Workspace, true
	}
	return seq, false, nil
}

// appendCallID validates the call fields used by the log; the database checks the existing
// plan, start, result and cancellation under the session lock.
func appendCallID(through door, ev event.Event) (string, error) {
	var b struct {
		Turn   int                `json:"turn"`
		CallID string             `json:"call_id"`
		Status event.ResultStatus `json:"status"`
	}
	if err := json.Unmarshal(ev.Body, &b); err != nil {
		return "", fmt.Errorf("%w: %w", ErrWriter, err)
	}
	if b.CallID == "" {
		return "", fmt.Errorf("%w: %s names no call", ErrWriter, ev.Kind)
	}
	if ev.Kind == event.KindToolPlanned && b.Turn <= 0 {
		return "", fmt.Errorf("%w: call %s names turn %d", ErrWriter, b.CallID, b.Turn)
	}
	if ev.Kind == event.KindToolResult && !resultStatus(through, b.Status) {
		return "", fmt.Errorf("%w: status %q from %s", ErrWriter, b.Status, ev.Author)
	}
	return b.CallID, nil
}

func (h *lockedHead) applyCall(ctx context.Context, tx pg.Tx, through door, ev event.Event) (int64, bool, error) {
	callID, err := appendCallID(through, ev)
	if err != nil {
		return 0, false, err
	}
	next := h.seq + 1
	var seq int64
	err = tx.QueryRow(ctx, pg.Write(`select public.agentsession_append_event($1, $2, $3, $4, $5, $6, $7, $8, null)`,
		h.sid, next, string(ev.Kind), string(ev.Author), ev.Epoch, string(ev.Body), ev.Raw, callID)).Scan(&seq)
	if err != nil {
		return 0, false, appendCallError(err)
	}
	if seq != next {
		return seq, true, nil
	}
	h.seq, h.changed = seq, true
	switch ev.Kind {
	case event.KindToolPlanned:
		h.openCalls = append(h.openCalls, callID)
	case event.KindToolResult:
		h.openCalls = slices.DeleteFunc(h.openCalls, func(c string) bool { return c == callID })
	}
	return seq, false, nil
}

// appendCallError translates the PostgreSQL boundary's append refusal into the log's error.
func appendCallError(err error) error {
	refusal := fault.Postgres(fault.SessionLogAppend, err)
	if refusal == nil {
		return err
	}
	var db *pgconn.PgError
	if !errors.As(err, &db) {
		return err
	}
	var reason error
	switch refusal.Code {
	case "invalid_write":
		reason = ErrWriter
	case "not_planned":
		reason = ErrNotPlanned
	case "already_started":
		reason = ErrStarted
	case "result_exists":
		reason = ErrResultExists
	case "cancelled":
		reason = ErrCancelled
	default:
		return err
	}
	return fmt.Errorf("%s: %w", db.Message, reason)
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
	var planned bool
	if err := tx.QueryRow(ctx, pg.Read(`select exists (select 1 from events
		where session_id = $1 and call_id = $2 and kind = 'tool_planned')`, h.sid, call)).Scan(&planned); err != nil {
		return err
	}
	if !planned {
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
