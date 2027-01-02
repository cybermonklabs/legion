package sessionlog

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"slices"
	"strconv"
	"strings"

	"github.com/google/uuid"
	"github.com/jackc/pgx/v5"

	"github.com/sjawhar/legion/daemon/internal/agentsession/event"
	"github.com/sjawhar/legion/daemon/internal/platform/pg"
)

// requestStop keeps the cut of the first request, or the cut a migrated completion carried, so
// work the request did not see stays admissible.
func (h *lockedHead) requestStop(seq int64, b event.StopRequested) {
	h.stopPending = append(h.stopPending, seq)
	h.stopLast = seq
	if h.stopCut == 0 {
		h.stopCut = seq
		if b.MigratedCut != 0 {
			h.stopCut = b.MigratedCut
		}
	}
}

// localCut is the earliest sequence this session's own block admits work below: its stop cut, or
// the first hold it still carries. It is 0 when only an ancestor blocks the session, which admits
// no start at all.
func (h *lockedHead) localCut(ctx context.Context, tx pg.Tx) (int64, error) {
	cut := h.stopCut
	if len(h.heldBy) == 0 {
		return cut, nil
	}
	var held *int64
	if err := tx.QueryRow(ctx, pg.Read(`select min(seq) from events
		where session_id = $1 and kind = 'hold_set'`, h.sid)).Scan(&held); err != nil {
		return 0, err
	}
	if held != nil && (cut == 0 || *held < cut) {
		cut = *held
	}
	return cut, nil
}

// holdForAncestors keeps a woken descendant from working while a stop above it is pending: the
// origins of that block become its holds, recorded before the input they would otherwise wake.
func (h *lockedHead) holdForAncestors(ctx context.Context, tx pg.Tx) error {
	rows, err := tx.Query(ctx, pg.Write(`select id, cardinality(stop_pending) > 0, held_by
		from sessions where id = any($1::uuid[]) order by id for share`, h.ancestors))
	if err != nil {
		return err
	}
	var origins []uuid.UUID
	for rows.Next() {
		var id uuid.UUID
		var stopping bool
		var holds []uuid.UUID
		if err := rows.Scan(&id, &stopping, &holds); err != nil {
			rows.Close()
			return err
		}
		if stopping {
			origins = append(origins, id)
		}
		origins = append(origins, holds...)
	}
	rows.Close()
	if err := rows.Err(); err != nil {
		return err
	}
	added := false
	for _, origin := range origins {
		if !slices.Contains(h.heldBy, origin) {
			h.heldBy = append(h.heldBy, origin)
			added = true
		}
	}
	if !added {
		return nil
	}
	ev, err := event.New(event.KindHoldSet, event.AuthorDriver, event.HoldSet{Origins: h.heldBy})
	if err != nil {
		return err
	}
	_, err = h.insert(ctx, tx, ev)
	return err
}

// stopTree asks each session of the stopping session's active tree, depth first, each child
// locked after its parent. A child whose pending request its parent already made is reused, so a
// second stop of the same parent asks it no twice.
func stopTree(ctx context.Context, tx pg.Tx, h *lockedHead, requestSeq int64, b event.StopRequested) error {
	// The revocation checks the request against the row, so the request it names must be on the
	// row before it runs; the append saves the head again when it ends.
	if err := h.save(ctx, tx); err != nil {
		return err
	}
	if err := revokeLaunchTickets(ctx, tx, h.sid, requestSeq); err != nil {
		return err
	}
	asked, err := askChildren(ctx, tx, h.sid, requestSeq, b, append([]uuid.UUID{h.sid}, h.heldBy...))
	if err != nil {
		return err
	}
	return recordChildren(ctx, tx, h, requestSeq, asked)
}

func recordChildren(ctx context.Context, tx pg.Tx, h *lockedHead, requestSeq int64, asked []event.ChildAsked) error {
	ev, err := event.New(event.KindStopChildren, event.AuthorDriver, event.StopChildren{
		RequestSeq: requestSeq, Children: asked})
	if err != nil {
		return err
	}
	if _, err := h.insert(ctx, tx, ev); err != nil {
		return err
	}
	h.stopAwaiting += len(asked)
	return nil
}

func askChildren(ctx context.Context, tx pg.Tx, parent uuid.UUID, requestSeq int64, b event.StopRequested, origins []uuid.UUID) ([]event.ChildAsked, error) {
	children, err := activeChildren(ctx, tx, parent)
	if err != nil {
		return nil, err
	}
	asked := make([]event.ChildAsked, 0, len(children))
	for _, child := range children {
		seq, err := askChild(ctx, tx, parent, child, requestSeq, b, origins)
		if err != nil {
			return nil, err
		}
		asked = append(asked, event.ChildAsked{Child: child, ChildRequestSeq: seq})
	}
	return asked, nil
}

func activeChildren(ctx context.Context, tx pg.Tx, parent uuid.UUID) ([]uuid.UUID, error) {
	rows, err := tx.Query(ctx, pg.Write(`select id from sessions
		where parent_id = $1 and (unfinished or cardinality(stop_pending) > 0) order by id`, parent))
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	var children []uuid.UUID
	for rows.Next() {
		var id uuid.UUID
		if err := rows.Scan(&id); err != nil {
			return nil, err
		}
		children = append(children, id)
	}
	return children, rows.Err()
}

func askChild(ctx context.Context, tx pg.Tx, parent, child uuid.UUID, parentRequestSeq int64, b event.StopRequested, origins []uuid.UUID) (int64, error) {
	h, err := lockHead(ctx, tx, child, nil)
	if err != nil {
		return 0, err
	}
	actor := event.SessionActor(parent)
	delivery := event.StopTreeDeliveryID(parent, parentRequestSeq)
	seq, err := pendingRequestOf(ctx, tx, child, delivery)
	if err != nil {
		return 0, err
	}
	if seq == 0 {
		ask, err := event.New(event.KindStopRequested, event.AuthorGateway, event.StopRequested{
			DeliveryID: delivery, Reason: b.Reason, Origins: origins})
		if err != nil {
			return 0, err
		}
		ask.Actor = actor
		if seq, err = h.insert(ctx, tx, ask); err != nil {
			return 0, err
		}
		h.requestStop(seq, b)
	}
	asked, err := askChildren(ctx, tx, child, seq, b, append(slices.Clone(origins), child))
	if err != nil {
		return 0, err
	}
	if err := recordChildren(ctx, tx, h, seq, asked); err != nil {
		return 0, err
	}
	return seq, commitSession(ctx, tx, h)
}

func pendingRequestOf(ctx context.Context, tx pg.Tx, sid uuid.UUID, deliveryID string) (int64, error) {
	var seq *int64
	if err := tx.QueryRow(ctx, pg.Read(`select e.seq from events e join sessions s on s.id = e.session_id
		where e.session_id = $1 and e.kind = 'stop_requested' and e.delivery_id = $2
			and e.seq = any(s.stop_pending)`, sid, deliveryID)).Scan(&seq); err != nil {
		if !errors.Is(err, pgx.ErrNoRows) {
			return 0, err
		}
		return 0, nil
	}
	if seq == nil {
		return 0, nil
	}
	return *seq, nil
}

func (h *lockedHead) completeStop(ctx context.Context, tx pg.Tx, ev event.Event) (int64, bool, error) {
	b, err := event.Decode[event.StopComplete](ev.Body)
	if err != nil {
		return 0, false, fmt.Errorf("%w: %w", ErrWriter, err)
	}
	if !slices.Contains(h.stopPending, b.RequestSeq) {
		if done, err := completedAt(ctx, tx, h.sid, b.RequestSeq); err != nil || done != 0 {
			return done, done != 0, err
		}
		return 0, false, fmt.Errorf("%w: no pending stop at %d", ErrStopNotDone, b.RequestSeq)
	}
	if err := h.readyToComplete(ctx, tx, b); err != nil {
		return 0, false, err
	}
	seq, err := h.insert(ctx, tx, ev)
	if err != nil {
		return 0, false, err
	}
	h.settleStop(b, seq)
	if err := h.releaseWorkspace(ctx, tx, b.RequestSeq); err != nil {
		return 0, false, err
	}
	if len(h.stopPending) == 0 {
		if err := releaseOrigin(ctx, tx, h.sid); err != nil {
			return 0, false, err
		}
	}
	if err := tellTheParent(ctx, tx, h.sid, b.RequestSeq, seq); err != nil {
		return 0, false, err
	}
	return seq, false, nil
}

// releaseOrigin frees every session this one holds, once it has no pending stop left.
func releaseOrigin(ctx context.Context, tx pg.Tx, origin uuid.UUID) error {
	rows, err := tx.Query(ctx, pg.Write(`select id from sessions where held_by @> array[$1::uuid] order by id`, origin))
	if err != nil {
		return err
	}
	var holders []uuid.UUID
	for rows.Next() {
		var id uuid.UUID
		if err := rows.Scan(&id); err != nil {
			rows.Close()
			return err
		}
		holders = append(holders, id)
	}
	rows.Close()
	if err := rows.Err(); err != nil {
		return err
	}
	released, err := event.New(event.KindHoldReleased, event.AuthorDriver, event.HoldReleased{Origin: origin})
	if err != nil {
		return err
	}
	for _, id := range holders {
		holder, err := lockHead(ctx, tx, id, nil)
		if err != nil {
			return err
		}
		holder.heldBy = slices.DeleteFunc(holder.heldBy, func(o uuid.UUID) bool { return o == origin })
		if _, err := holder.insert(ctx, tx, released); err != nil {
			return err
		}
		if err := commitSession(ctx, tx, holder); err != nil {
			return err
		}
	}
	return nil
}

// releaseWorkspace gives up the session's workspace when its stop request asked for it. The
// record carries the request's actor, since the log writes it on that actor's behalf.
func (h *lockedHead) releaseWorkspace(ctx context.Context, tx pg.Tx, requestSeq int64) error {
	var actor string
	var asked bool
	if err := tx.QueryRow(ctx, pg.Read(`select coalesce(actor, ''),
		coalesce((body ->> 'release_workspace')::boolean, false)
		from events where session_id = $1 and seq = $2`, h.sid, requestSeq)).Scan(&actor, &asked); err != nil {
		return err
	}
	if !asked {
		return nil
	}
	ev, err := event.New(event.KindWorkspaceSet, event.AuthorGateway, event.WorkspaceSet{
		DeliveryID: "stop-release:" + h.sid.String() + ":" + strconv.FormatInt(requestSeq, 10),
		Reason:     event.WorkspaceRelease})
	if err != nil {
		return err
	}
	if ev.Actor, err = event.ParseActor(actor); err != nil {
		return fmt.Errorf("%w: stop actor %q: %w", ErrHistory, actor, err)
	}
	if _, err := h.insert(ctx, tx, ev); err != nil {
		return err
	}
	h.workspace, h.workspaceSet = nil, true
	return nil
}

// tellTheParent answers the stop its parent asked for, and stops waiting for this session.
func tellTheParent(ctx context.Context, tx pg.Tx, sid uuid.UUID, requestSeq, completeSeq int64) error {
	var actor, delivery string
	if err := tx.QueryRow(ctx, pg.Read(`select coalesce(actor, ''), coalesce(delivery_id, '')
		from events where session_id = $1 and seq = $2`, sid, requestSeq)).Scan(&actor, &delivery); err != nil {
		return err
	}
	parent, ok := strings.CutPrefix(actor, "session:")
	if !ok {
		return nil
	}
	id, err := uuid.Parse(parent)
	if err != nil {
		return fmt.Errorf("%w: stop actor %q: %w", ErrHistory, actor, err)
	}
	asked, err := event.New(event.KindChildStopped, event.AuthorDriver, event.ChildStopped{
		Child: sid, ChildRequestSeq: requestSeq, ChildCompleteSeq: completeSeq})
	if err != nil {
		return err
	}
	h, err := lockHead(ctx, tx, id, nil)
	if err != nil {
		return err
	}
	if _, err := h.insert(ctx, tx, asked); err != nil {
		return err
	}
	if h.stopAwaiting > 0 {
		h.stopAwaiting--
	}
	h.activeChildren = slices.DeleteFunc(h.activeChildren, func(c uuid.UUID) bool { return c == sid })
	return commitSession(ctx, tx, h)
}

func (h *lockedHead) readyToComplete(ctx context.Context, tx pg.Tx, b event.StopComplete) error {
	switch {
	case h.openTurn > 0:
		return fmt.Errorf("%w: turn %d is open", ErrStopNotDone, h.openTurn)
	case len(h.openCalls) > 0:
		return fmt.Errorf("%w: %d calls are open", ErrStopNotDone, len(h.openCalls))
	case h.compactPending:
		return fmt.Errorf("%w: a manual compaction is pending", ErrStopNotDone)
	case h.stopAwaiting > 0:
		return fmt.Errorf("%w: %d children have not answered", ErrStopNotDone, h.stopAwaiting)
	}
	var automatic *uuid.UUID
	var awaiting, children bool
	if err := tx.QueryRow(ctx, pg.Read(`select s.auto_compact_id, s.awaiting_evidence,
			exists (select 1 from events e where e.session_id = s.id and e.kind = 'stop_children'
				and (e.body ->> 'request_seq')::bigint = $2)
		from sessions s where s.id = $1`, h.sid, b.RequestSeq)).Scan(&automatic, &awaiting, &children); err != nil {
		return err
	}
	switch {
	case automatic != nil:
		return fmt.Errorf("%w: an automatic compaction is reserved", ErrStopNotDone)
	case !children:
		return fmt.Errorf("%w: the request's stop_children is not in the log", ErrStopNotDone)
	case awaiting:
		return fmt.Errorf("%w: an incarnation the session used owes evidence", ErrStopNotDone)
	}
	for _, settled := range b.SettledInputSeqs {
		if !slices.Contains(h.pendingWake, settled) {
			return fmt.Errorf("%w: input %d is not waiting", ErrWriter, settled)
		}
	}
	return nil
}

func (h *lockedHead) settleStop(b event.StopComplete, seq int64) {
	h.stopPending = slices.DeleteFunc(h.stopPending, func(p int64) bool { return p == b.RequestSeq })
	h.pendingWake = slices.DeleteFunc(h.pendingWake, func(p int64) bool {
		return slices.Contains(b.SettledInputSeqs, p)
	})
	h.pendingInputs = slices.DeleteFunc(h.pendingInputs, func(p int64) bool {
		return slices.Contains(b.SettledInputSeqs, p)
	})
	h.stoppedSeq = &seq
	h.keptInputs += len(b.SettledInputSeqs)
	if len(h.stopPending) == 0 {
		h.stopCut, h.stopLast = 0, 0
	} else {
		h.stopLast = slices.Max(h.stopPending)
	}
}

func completedAt(ctx context.Context, tx pg.Tx, sid uuid.UUID, requestSeq int64) (int64, error) {
	var seq *int64
	if err := tx.QueryRow(ctx, pg.Read(`select seq from events where session_id = $1
		and kind = 'stop_complete' and (body ->> 'request_seq')::bigint = $2`, sid, requestSeq)).Scan(&seq); err != nil {
		if !errors.Is(err, pgx.ErrNoRows) {
			return 0, err
		}
		return 0, nil
	}
	if seq == nil {
		return 0, nil
	}
	return *seq, nil
}

func commitSession(ctx context.Context, tx pg.Tx, h *lockedHead) error {
	if !h.changed {
		return nil
	}
	if err := h.save(ctx, tx); err != nil {
		return err
	}
	payload, err := json.Marshal(Notice{Session: h.sid, Seq: h.seq, Owner: h.holder})
	if err != nil {
		return err
	}
	_, err = tx.Exec(ctx, pg.Write(`select pg_notify($1, $2)`, Channel, string(payload)))
	return err
}
