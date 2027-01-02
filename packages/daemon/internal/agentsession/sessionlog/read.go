package sessionlog

import (
	"cmp"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"slices"
	"time"

	"github.com/google/uuid"
	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgconn"

	"github.com/sjawhar/legion/daemon/internal/agentsession/access"
	"github.com/sjawhar/legion/daemon/internal/agentsession/event"
	"github.com/sjawhar/legion/daemon/internal/fault"
	"github.com/sjawhar/legion/daemon/internal/platform/pg"
)

// EndedFileSessions checks only the supplied sessions during executor startup
// or after a missed notification. Normal file calls do not use this query.
func (l *PG) EndedFileSessions(ctx context.Context, sessions []uuid.UUID) ([]uuid.UUID, error) {
	var ended []uuid.UUID
	err := l.pool.Read(ctx, pg.ReadCommitted, func(ctx context.Context, tx pg.Tx) error {
		rows, err := tx.Query(ctx, pg.Read(`select id from sessions where id = any($1::uuid[]) and state = 'ended'`, sessions))
		if err != nil {
			return err
		}
		defer rows.Close()
		for rows.Next() {
			var id uuid.UUID
			if err := rows.Scan(&id); err != nil {
				return err
			}
			ended = append(ended, id)
		}
		return rows.Err()
	})
	return ended, err
}

// EndedOrSetAside names those of sessions that have ended or are set aside. An executor that keeps
// state for each session it serves drops what these name after a missed notice.
func (l *PG) EndedOrSetAside(ctx context.Context, sessions []uuid.UUID) ([]uuid.UUID, error) {
	var gone []uuid.UUID
	err := l.pool.Read(ctx, pg.ReadCommitted, func(ctx context.Context, tx pg.Tx) error {
		rows, err := tx.Query(ctx, pg.Read(`select id from sessions where id = any($1::uuid[]) and (state = 'ended' or quarantined)`, sessions))
		if err != nil {
			return err
		}
		defer rows.Close()
		for rows.Next() {
			var id uuid.UUID
			if err := rows.Scan(&id); err != nil {
				return err
			}
			gone = append(gone, id)
		}
		return rows.Err()
	})
	return gone, err
}

func (l *PG) Permit(ctx context.Context, sid uuid.UUID, actor event.Actor, action access.Action) error {
	return l.pool.Read(ctx, pg.ReadCommitted, func(ctx context.Context, tx pg.Tx) error {
		var ownerText string
		var ancestors []uuid.UUID
		err := tx.QueryRow(ctx, pg.Read(`select owner, ancestors from sessions where id = $1`, sid)).Scan(&ownerText, &ancestors)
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
		relation := access.None
		if actor.CanAct() {
			relation = access.Relate(sid, owner, ancestors, l.operators, actor)
		}
		if !access.Permits(relation, action) {
			return forbidden(sid, actor, relation, action)
		}
		return nil
	})
}

func forbidden(sid uuid.UUID, actor event.Actor, relation access.Relation, action access.Action) error {
	return fmt.Errorf("%s, %s to session %s, may not %s: %w", actor, relation, sid, action, ErrForbidden)
}

// InputAgent reads the committed window policy or the agent reference before the first window.
// AppendInput separately authorizes the actor before using an admission result.
func (l *PG) InputAgent(ctx context.Context, sid uuid.UUID) (SessionSpec, []byte, *event.WindowHead, error) {
	var spec SessionSpec
	var body []byte
	var window *event.WindowHead
	err := l.pool.Read(ctx, pg.ReadCommitted, func(ctx context.Context, tx pg.Tx) error {
		err := tx.QueryRow(ctx, pg.Read(`select s.agent, s.agent_digest, s.definition_origin, s.agent_models, d.body, e.body -> 'window_head'
			from sessions s left join agent_definitions d on d.digest = s.agent_digest
			left join events e on e.session_id = s.id and e.seq = s.checkpoint_seq where s.id = $1`, sid)).
			Scan(&spec.Agent, &spec.AgentDigest, &spec.AgentOrigin, &spec.AgentModels, &body, &window)
		if errors.Is(err, pgx.ErrNoRows) {
			return ErrNoSession
		}
		return err
	})
	return spec, body, window, err
}

// Load reads a session's snapshot in one REPEATABLE READ transaction, so the head row, the
// checkpoint and the tail are one moment of the log. Each read goes by the primary key or the call
// index: the newest checkpoint by its seq, the tail by a seq range, the unfinished inputs and calls
// by the seqs and call ids the head row lists.
func (l *PG) Load(ctx context.Context, sid uuid.UUID) (Snapshot, error) {
	var snap Snapshot
	err := l.pool.Read(ctx, pg.RepeatableRead, func(ctx context.Context, tx pg.Tx) error {
		snap = Snapshot{}
		head, err := readHead(ctx, tx, sid)
		snap.Head = head
		if err != nil {
			return err
		}
		var covers int64
		if head.CheckpointSeq > 0 {
			cps, count, err := queryEvents(ctx, tx, `seq = $2`, sid, head.CheckpointSeq)
			if err != nil {
				return err
			}
			if len(cps) != 1 {
				return fmt.Errorf("%w: checkpoint seq %d holds no event", ErrHistory, head.CheckpointSeq)
			}
			snap.countStoreRead(count)
			if err := cps[0].CheckLayout(); err != nil {
				if errors.Is(err, event.ErrUnsupportedLayout) {
					return err
				}
				return fmt.Errorf("%w: %w", ErrHistory, err)
			}
			if cps[0].Kind != event.KindCheckpoint {
				return fmt.Errorf("%w: seq %d is not a checkpoint", ErrHistory, cps[0].Seq)
			}
			cp, err := event.Decode[event.Checkpoint](cps[0].Body)
			if err != nil {
				return fmt.Errorf("%w: checkpoint seq %d: %w", ErrHistory, cps[0].Seq, err)
			}
			covers = cp.CoversToSeq
			snap.Checkpoint = &cps[0]
		}
		tail, count, err := queryEvents(ctx, tx, `seq > $2 and seq <> $3 order by seq`, sid, covers, head.CheckpointSeq)
		if err != nil {
			return err
		}
		snap.countStoreRead(count)
		if snap.Checkpoint != nil {
			at, _ := slices.BinarySearchFunc(tail, snap.Checkpoint.Seq, func(e event.Event, seq int64) int {
				return cmp.Compare(e.Seq, seq)
			})
			tail = slices.Insert(tail, at, *snap.Checkpoint)
		}
		snap.Tail = tail
		if covers == 0 {
			return nil
		}
		if len(head.PendingInputs) > 0 {
			snap.Inputs, count, err = queryEvents(ctx, tx, `seq = any($2) and seq <= $3 order by seq`, sid, head.PendingInputs, covers)
			if err != nil {
				return err
			}
			snap.countStoreRead(count)
		}
		if len(head.OpenCalls) > 0 {
			snap.Calls, count, err = queryEvents(ctx, tx,
				`call_id = any($2) and kind in ('tool_planned', 'tool_started') and seq <= $3 order by seq`,
				sid, head.OpenCalls, covers)
			if err != nil {
				return err
			}
			snap.countStoreRead(count)
		}
		return nil
	})
	if err != nil {
		return Snapshot{Head: snap.Head}, fmt.Errorf("sessionlog: load %s: %w", sid, err)
	}
	return snap, nil
}

func (s *Snapshot) countStoreRead(read storeRead) {
	s.BytesRead += read.bytes
	s.Rows += read.rows
	if read.rows != 0 && (s.MinSeq == 0 || read.minSeq < s.MinSeq) {
		s.MinSeq = read.minSeq
	}
}

// Range reads session sid's events with from <= seq <= to in one statement outside a transaction.
// The statement takes its own snapshot, as in READ COMMITTED. On a connection failure it reads
// again in a read-only transaction, whose BEGIN replaces each closed connection in the pool.
func (l *PG) Range(ctx context.Context, sid uuid.UUID, from, to int64) ([]event.Event, error) {
	const where = `seq >= $2 and seq <= $3 order by seq`
	rows, err := l.pool.QueryText(ctx, `select `+eventColumns+` from events where session_id = $1 and `+where, sid, from, to)
	if err == nil {
		var evs []event.Event
		evs, _, err = scanEvents(sid, rows)
		rows.Close()
		if err == nil {
			return evs, nil
		}
	}
	var answer *pgconn.PgError
	if ctx.Err() == nil && (!errors.As(err, &answer) || fault.SessionConnectionUnusable(err)) {
		var evs []event.Event
		err = l.pool.Read(ctx, pg.ReadCommitted, func(ctx context.Context, tx pg.Tx) error {
			var err error
			evs, _, err = queryEvents(ctx, tx, where, sid, from, to)
			return err
		})
		if err == nil {
			return evs, nil
		}
	}
	return nil, fmt.Errorf("sessionlog: range %s [%d, %d]: %w", sid, from, to, err)
}

func (l *PG) CallPlanned(ctx context.Context, sid uuid.UUID, callID string, at int64) (bool, error) {
	var planned bool
	err := l.pool.Read(ctx, pg.ReadCommitted, func(ctx context.Context, tx pg.Tx) error {
		return tx.QueryRow(ctx, pg.Read(`select exists (select 1 from events
			where session_id = $1 and call_id = $2 and kind = 'tool_planned' and seq <= $3)`,
			sid, callID, at)).Scan(&planned)
	})
	if err != nil {
		return false, fmt.Errorf("sessionlog: planned call %s in %s through seq %d: %w", callID, sid, at, err)
	}
	return planned, nil
}

// Chunks reads call's output chunks from <= n < to that the log holds, concatenated in order. A
// chunk the executor has not appended yet is not there: a reader of a running call's output reads
// what has arrived.
func (l *PG) Chunks(ctx context.Context, sid uuid.UUID, callID string, from, to int) ([]byte, error) {
	var out []byte
	err := l.pool.Read(ctx, pg.ReadCommitted, func(ctx context.Context, tx pg.Tx) error {
		out = nil
		rows, err := tx.Query(ctx, pg.Read(`select bytes from output_chunks
			where session_id = $1 and call_id = $2 and n >= $3 and n < $4 order by n`, sid, callID, from, to))
		if err != nil {
			return err
		}
		defer rows.Close()
		for rows.Next() {
			var chunk []byte
			if err := rows.Scan(&chunk); err != nil {
				return err
			}
			out = append(out, chunk...)
		}
		return rows.Err()
	})
	if err != nil {
		return nil, fmt.Errorf("sessionlog: chunks of %s call %s [%d, %d): %w", sid, callID, from, to, err)
	}
	return out, nil
}

// Head reads session sid's row alone: no checkpoint and no event.
func (l *PG) Head(ctx context.Context, sid uuid.UUID) (Head, error) {
	var h Head
	err := l.pool.Read(ctx, pg.ReadCommitted, func(ctx context.Context, tx pg.Tx) error {
		var err error
		h, err = readHead(ctx, tx, sid)
		return err
	})
	if err != nil {
		return h, fmt.Errorf("sessionlog: head of %s: %w", sid, err)
	}
	return h, nil
}

func (l *PG) Checkpoint(ctx context.Context, sid uuid.UUID, at int64) (*event.Event, error) {
	var checkpoint *event.Event
	err := l.pool.Read(ctx, pg.ReadCommitted, func(ctx context.Context, tx pg.Tx) error {
		evs, _, err := queryEvents(ctx, tx, `seq = coalesce(
			(select seq from checkpoint_index where session_id = $1 and seq <= $2 order by seq desc limit 1),
			(select seq from checkpoint_index where session_id = $1 order by seq limit 1))`, sid, at)
		checkpoint = nil
		if len(evs) != 0 {
			checkpoint = &evs[0]
		}
		return err
	})
	return checkpoint, err
}

const checkpointRefColumns = `seq, covers_to_seq, method, coalesce(fork_seq, 0),
	coalesce(rewind_to_seq, 0), coalesce(rewind_request_seq, 0), closed_children`

func scanCheckpointRef(row pg.Row) (CheckpointRef, error) {
	var ref CheckpointRef
	var method string
	err := row.Scan(&ref.Seq, &ref.CoversTo, &method, &ref.ForkSeq, &ref.RewindTo, &ref.RewindRequest, &ref.ClosedChildren)
	ref.Method = event.Method(method)
	return ref, err
}

func (l *PG) Checkpoints(ctx context.Context, sid uuid.UUID) ([]CheckpointRef, error) {
	var refs []CheckpointRef
	err := l.pool.Read(ctx, pg.ReadCommitted, func(ctx context.Context, tx pg.Tx) error {
		var err error
		refs, err = readCheckpointRefs(ctx, tx, sid)
		return err
	})
	return refs, err
}

func readCheckpointRefs(ctx context.Context, tx pg.Tx, sid uuid.UUID) ([]CheckpointRef, error) {
	rows, err := tx.Query(ctx, pg.Read(`select `+checkpointRefColumns+` from checkpoint_index where session_id = $1 order by seq`, sid))
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	var refs []CheckpointRef
	for rows.Next() {
		ref, err := scanCheckpointRef(rows)
		if err != nil {
			return nil, err
		}
		refs = append(refs, ref)
	}
	return refs, rows.Err()
}

func (l *PG) NewestRewind(ctx context.Context, sid uuid.UUID) (*CheckpointRef, error) {
	var rewind *CheckpointRef
	err := l.pool.Read(ctx, pg.ReadCommitted, func(ctx context.Context, tx pg.Tx) error {
		ref, err := scanCheckpointRef(tx.QueryRow(ctx, pg.Read(`select `+checkpointRefColumns+` from checkpoint_index
			where session_id = $1 and method = 'rewind' order by seq desc limit 1`, sid)))
		rewind = nil
		if errors.Is(err, pgx.ErrNoRows) {
			return nil
		}
		if err == nil {
			rewind = &ref
		}
		return err
	})
	return rewind, err
}

func (l *PG) OpenChildren(ctx context.Context, parent uuid.UUID) ([]ChildRef, error) {
	var children []ChildRef
	err := l.pool.Read(ctx, pg.ReadCommitted, func(ctx context.Context, tx pg.Tx) error {
		children = children[:0]
		rows, err := tx.Query(ctx, pg.Read(`select id, coalesce(parent_seq, 0), detached from sessions
			where parent_id = $1 and state = 'open' order by created_at, id`, parent))
		if err != nil {
			return err
		}
		defer rows.Close()
		for rows.Next() {
			var child ChildRef
			if err := rows.Scan(&child.ID, &child.ParentSeq, &child.Detached); err != nil {
				return err
			}
			children = append(children, child)
		}
		return rows.Err()
	})
	return children, err
}

func (l *PG) ConfirmRewound(ctx context.Context, sid uuid.UUID, requestSeq int64) (int64, error) {
	var seq int64
	_, key := RewindAnswerKey(sid, requestSeq)
	err := l.pool.Read(ctx, pg.ReadCommitted, func(ctx context.Context, tx pg.Tx) error {
		// The lock is normally uncontended. A test can hold it exclusively across the commit
		// to interrupt the gateway before it answers an already committed request.
		if _, err := tx.Exec(ctx, pg.Lock(pg.KeyAgentSessionRewindAnswer, key)); err != nil {
			return err
		}
		seq = 0
		err := tx.QueryRow(ctx, pg.Read(`select seq from checkpoint_index where session_id = $1 and rewind_request_seq = $2`,
			sid, requestSeq)).Scan(&seq)
		if errors.Is(err, pgx.ErrNoRows) {
			return nil
		}
		return err
	})
	return seq, err
}

// TurnAt is the turn that ran when seq committed, 0 for none: turns do not overlap, so the newest
// turn_started or turn_ended before seq tells it. One indexed read, however long the log.
func (l *PG) TurnAt(ctx context.Context, sid uuid.UUID, seq int64) (int, error) {
	var turn int
	err := l.pool.Read(ctx, pg.ReadCommitted, func(ctx context.Context, tx pg.Tx) error {
		var kind string
		var started *int
		err := tx.QueryRow(ctx, pg.Read(`select kind, (body ->> 'turn')::integer from events
			where session_id = $1 and seq < $2 and kind in ('turn_started', 'turn_ended')
			order by seq desc limit 1`, sid, seq)).Scan(&kind, &started)
		switch {
		case errors.Is(err, pgx.ErrNoRows):
			turn = 0
			return nil
		case err != nil:
			return err
		case kind == string(event.KindTurnStarted) && started != nil:
			turn = *started
		default:
			turn = 0
		}
		return nil
	})
	if err != nil {
		return 0, fmt.Errorf("sessionlog: the turn of %s at seq %d: %w", sid, seq, err)
	}
	return turn, nil
}

// FullChunks counts call's output chunks of size bytes that the log holds. An executor appends a
// call's chunks in order and every one but the last is full, so they are chunks 0 to the count
// less one: a follower that starts again after a restart reads on from there.
func (l *PG) FullChunks(ctx context.Context, sid uuid.UUID, callID string, size int) (int, error) {
	var n int
	err := l.pool.Read(ctx, pg.ReadCommitted, func(ctx context.Context, tx pg.Tx) error {
		return tx.QueryRow(ctx, pg.Read(`select count(*) from output_chunks
			where session_id = $1 and call_id = $2 and octet_length(bytes) = $3`, sid, callID, size)).Scan(&n)
	})
	if err != nil {
		return 0, fmt.Errorf("sessionlog: full chunks of %s call %s: %w", sid, callID, err)
	}
	return n, nil
}

// Raw reads the raw bytes of session sid's event seq, nil for an event that has none.
func (l *PG) Raw(ctx context.Context, sid uuid.UUID, seq int64) ([]byte, error) {
	var raw []byte
	err := l.pool.Read(ctx, pg.ReadCommitted, func(ctx context.Context, tx pg.Tx) error {
		return tx.QueryRow(ctx, pg.Read(`select raw from events where session_id = $1 and seq = $2`, sid, seq)).Scan(&raw)
	})
	if errors.Is(err, pgx.ErrNoRows) {
		err = errors.New("the log holds no such event")
	}
	if err != nil {
		return nil, fmt.Errorf("sessionlog: raw of %s seq %d: %w", sid, seq, err)
	}
	return raw, nil
}

// readHead reads session sid's row.
func readHead(ctx context.Context, tx pg.Tx, sid uuid.UUID) (Head, error) {
	var (
		h          Head
		workspace  []byte
		env        []byte
		leaseOwner *string
		owner      string
		expires    *time.Time
		state      string
		forkSource *uuid.UUID
		fork       ForkPoint
	)
	err := tx.QueryRow(ctx, pg.Read(`select id, parent_id, root_id, coalesce(create_key, ''), depth, detached, agent,
			agent_digest, workspace, tools, env, lease_owner, lease_epoch, lease_expires_at, head_seq, checkpoint_seq,
			state, open_turn, pending_inputs, open_calls, child_end_published, compact_pending, close_pending, created_at, owner, ancestors,
			fork_session, coalesce(fork_seq, 0), fork_keep, one_turn, coalesce(parent_seq, 0), worktree_pending, pending_rewinds,
			definition_origin, definition_digest, agent_models, case when quarantined then fault_reason else '' end, fault_count,
			case when quarantined then coalesce(unreadable_at, 0) else 0 end, budget_key
		from sessions where id = $1`, sid)).Scan(
		&h.ID, &h.Spec.Parent, &h.Spec.Root, &h.Spec.Key, &h.Spec.Depth, &h.Spec.Detached, &h.Spec.Agent,
		&h.Spec.AgentDigest, &workspace, &h.Spec.Tools, &env, &leaseOwner, &h.Epoch, &expires, &h.HeadSeq, &h.CheckpointSeq,
		&state, &h.OpenTurn, &h.PendingInputs, &h.OpenCalls, &h.ChildEndPublished, &h.CompactPending, &h.ClosePending,
		&h.CreatedAt, &owner, &h.Ancestors, &forkSource, &fork.Seq, &fork.Keep,
		&h.Spec.OneTurn, &h.Spec.ParentSeq, &h.WorktreePending, &h.PendingRewinds, &h.DefinitionOrigin, &h.DefinitionDigest, &h.Spec.AgentModels, &h.QuarantineReason, &h.FaultCount, &h.UnreadableAt, &h.Spec.BudgetKey)
	h.Spec.AgentOrigin = h.DefinitionOrigin
	if errors.Is(err, pgx.ErrNoRows) {
		return Head{}, ErrNoSession
	}
	if err != nil {
		return Head{}, err
	}
	if forkSource != nil {
		fork.Session = *forkSource
		h.Spec.Fork = &fork
	}
	h.Spec.WorktreePending = h.WorktreePending
	h.State = State(state)
	h.Owner, err = event.ParseActor(owner)
	if err != nil {
		return h, fmt.Errorf("%w: %w", ErrHistory, err)
	}
	if workspace != nil {
		h.Spec.Workspace = &event.WorkspaceRef{}
		if err := json.Unmarshal(workspace, h.Spec.Workspace); err != nil {
			return h, fmt.Errorf("%w: workspace: %w", ErrHistory, err)
		}
	}
	if err := json.Unmarshal(env, &h.Spec.Env); err != nil {
		return h, fmt.Errorf("%w: env: %w", ErrHistory, err)
	}
	if leaseOwner != nil {
		h.LeaseOwner = *leaseOwner
	}
	if expires != nil {
		h.ExpiresAt = *expires
	}
	return h, nil
}

const eventColumns = "seq, kind, at, author, epoch, body, coalesce(octet_length(raw), 0), coalesce(actor, ''), coalesce(actor_via, ''), body_version"

type storeRead struct {
	bytes, rows, minSeq int64
}

func queryEvents(ctx context.Context, tx pg.Tx, where string, sid uuid.UUID, args ...any) ([]event.Event, storeRead, error) {
	rows, err := tx.Query(ctx, pg.Read(`select `+eventColumns+` from events
		where session_id = $1 and `+where, append([]any{sid}, args...)...))
	if err != nil {
		return nil, storeRead{}, err
	}
	defer rows.Close()
	return scanEvents(sid, rows)
}

func scanEvents(sid uuid.UUID, rows interface {
	Next() bool
	Scan(dest ...any) error
	Err() error
}) ([]event.Event, storeRead, error) {
	var (
		evs  []event.Event
		read storeRead
	)
	for rows.Next() {
		ev := event.Event{Session: sid}
		var kind, author, actor, via string
		var body []byte
		if err := rows.Scan(&ev.Seq, &kind, &ev.At, &author, &ev.Epoch, &body, &ev.RawSize, &actor, &via, &ev.Version); err != nil {
			return nil, storeRead{}, err
		}
		read.bytes += int64(len(body))
		if read.rows == 0 || ev.Seq < read.minSeq {
			read.minSeq = ev.Seq
		}
		read.rows++
		if actor != "" {
			var err error
			ev.Actor, err = event.ParseActor(actor)
			if err != nil {
				return nil, storeRead{}, fmt.Errorf("%w: event seq %d: %w", ErrHistory, ev.Seq, err)
			}
			ev.Actor.Via = via
		}
		ev.Kind, ev.Author, ev.Body = event.Kind(kind), event.Author(author), body
		evs = append(evs, ev)
	}
	return evs, read, rows.Err()
}
