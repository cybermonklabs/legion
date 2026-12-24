package main

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"slices"

	"github.com/google/uuid"
	"github.com/jackc/pgx/v5"

	"github.com/sjawhar/legion/daemon/internal/agentsession/event"
	"github.com/sjawhar/legion/daemon/internal/agentsession/sessionlog"
)

// sink is where the writer puts each event, and answers the seqs the log gives them: the log's
// own writes, or rows that one COPY transaction stores as those writes would.
type sink interface {
	appendInput(ev event.Event) (int64, error)
	write(evs ...event.Event) ([]int64, error)
	appendResult(evs ...event.Event) ([]int64, error)
}

// logSink writes each event through the log, under the fixture's lease.
type logSink struct {
	ctx   context.Context
	log   sessionlog.Log
	sid   uuid.UUID
	owner event.Actor
	epoch int64
}

func (s logSink) appendInput(ev event.Event) (int64, error) {
	seq, _, err := s.log.AppendInput(s.ctx, s.sid, s.owner, ev, sessionlog.AppendOpts{})
	return seq, err
}

func (s logSink) write(evs ...event.Event) ([]int64, error) {
	return s.log.Write(s.ctx, s.sid, s.epoch, evs...)
}

func (s logSink) appendResult(evs ...event.Event) ([]int64, error) {
	return s.log.AppendResult(s.ctx, s.sid, evs...)
}

// copyBatch is how many bytes of rows a copySink holds before it sends them.
const copyBatch = 16 << 20

// copySink stores the events the log's writes would store, in one transaction: each event a row
// under the next seq with the columns the log's insert sets (a gateway event with its actor, every
// event with the epoch it carries, which the writer gives as the log would), each output chunk an
// output_chunks row answering seq 0, and at commit the session's head and newest checkpoint. It
// holds only closed turns, which leave the rest of the session row as the log's writes leave it:
// commit refuses an open turn, call or pending input. A fixture test (sink_test.go) compares what
// it stores with what the log's writes store.
type copySink struct {
	ctx        context.Context
	conn       *pgx.Conn
	tx         pgx.Tx
	sid        uuid.UUID
	owner      event.Actor
	head       int64
	checkpoint int64
	events     [][]any
	chunks     [][]any
	held       int
	openTurn   bool
	openCalls  []string
	pending    []int64
}

func newCopySink(ctx context.Context, dsn string, sid uuid.UUID, owner event.Actor, head, checkpoint int64) (*copySink, error) {
	conn, err := pgx.Connect(ctx, dsn)
	if err != nil {
		return nil, err
	}
	tx, err := conn.Begin(ctx)
	if err != nil {
		_ = conn.Close(ctx)
		return nil, err
	}
	return &copySink{ctx: ctx, conn: conn, tx: tx, sid: sid, owner: owner, head: head, checkpoint: checkpoint}, nil
}

func (s *copySink) add(ev event.Event, gateway bool) (int64, error) {
	s.head++
	var actor, via any
	if gateway {
		actor = s.owner.String()
		if s.owner.Via != "" {
			via = s.owner.Via
		}
	}
	s.events = append(s.events, []any{s.sid, s.head, string(ev.Kind), string(ev.Author), ev.Epoch, string(ev.Body), ev.Raw, actor, via})
	s.held += len(ev.Body) + len(ev.Raw)
	var b struct {
		Turn      int     `json:"turn"`
		CallID    string  `json:"call_id"`
		Wake      bool    `json:"wake"`
		InputSeqs []int64 `json:"input_seqs"`
	}
	if err := json.Unmarshal(ev.Body, &b); err != nil {
		return 0, err
	}
	switch ev.Kind {
	case event.KindInput:
		if b.Wake {
			s.pending = append(s.pending, s.head)
		}
	case event.KindTurnStarted:
		s.openTurn = true
		s.pending = slices.DeleteFunc(s.pending, func(seq int64) bool { return slices.Contains(b.InputSeqs, seq) })
	case event.KindTurnEnded:
		s.openTurn = false
	case event.KindToolPlanned:
		s.openCalls = append(s.openCalls, b.CallID)
	case event.KindToolResult:
		s.openCalls = slices.DeleteFunc(s.openCalls, func(call string) bool { return call == b.CallID })
	case event.KindCheckpoint:
		s.checkpoint = s.head
	}
	return s.head, s.sendIfFull()
}

func (s *copySink) appendInput(ev event.Event) (int64, error) {
	return s.add(ev, true)
}

func (s *copySink) write(evs ...event.Event) ([]int64, error) {
	seqs := make([]int64, 0, len(evs))
	for _, ev := range evs {
		seq, err := s.add(ev, false)
		if err != nil {
			return nil, err
		}
		seqs = append(seqs, seq)
	}
	return seqs, nil
}

// appendResult stores a chunk under (call, n), answering seq 0, and every other event as write.
func (s *copySink) appendResult(evs ...event.Event) ([]int64, error) {
	seqs := make([]int64, 0, len(evs))
	for _, ev := range evs {
		if ev.Kind != event.KindOutputChunk {
			seq, err := s.add(ev, false)
			if err != nil {
				return nil, err
			}
			seqs = append(seqs, seq)
			continue
		}
		var b event.OutputChunk
		if err := json.Unmarshal(ev.Body, &b); err != nil {
			return nil, err
		}
		s.chunks = append(s.chunks, []any{s.sid, b.CallID, b.N, ev.Raw})
		s.held += len(ev.Raw)
		seqs = append(seqs, 0)
	}
	return seqs, s.sendIfFull()
}

func (s *copySink) sendIfFull() error {
	if s.held < copyBatch {
		return nil
	}
	return s.send()
}

// send copies the rows held so far into the open transaction.
func (s *copySink) send() error {
	if len(s.events) > 0 {
		if _, err := s.tx.CopyFrom(s.ctx, pgx.Identifier{"events"},
			[]string{"session_id", "seq", "kind", "author", "epoch", "body", "raw", "actor", "actor_via"},
			pgx.CopyFromRows(s.events)); err != nil {
			return fmt.Errorf("copy events: %w", err)
		}
	}
	if len(s.chunks) > 0 {
		if _, err := s.tx.CopyFrom(s.ctx, pgx.Identifier{"output_chunks"}, []string{"session_id", "call_id", "n", "bytes"},
			pgx.CopyFromRows(s.chunks)); err != nil {
			return fmt.Errorf("copy output chunks: %w", err)
		}
	}
	s.events, s.chunks, s.held = s.events[:0], s.chunks[:0], 0
	return nil
}

// commit sends what is held, sets the session's head and newest checkpoint, and commits.
func (s *copySink) commit() error {
	if s.openTurn || len(s.openCalls) > 0 || len(s.pending) > 0 {
		return fmt.Errorf("copy history: commit with an open turn (%v), open calls %v or pending inputs %v", s.openTurn, s.openCalls, s.pending)
	}
	if err := s.send(); err != nil {
		return err
	}
	tag, err := s.tx.Exec(s.ctx, `update sessions set head_seq = $2, checkpoint_seq = $3 where id = $1`, s.sid, s.head, s.checkpoint)
	if err != nil {
		return err
	}
	if tag.RowsAffected() != 1 {
		return fmt.Errorf("copy history: session %s not found", s.sid)
	}
	return s.tx.Commit(s.ctx)
}

// close ends the connection, rolling back what commit did not commit.
func (s *copySink) close() error {
	err := s.tx.Rollback(s.ctx)
	if errors.Is(err, pgx.ErrTxClosed) {
		err = nil
	}
	return errors.Join(err, s.conn.Close(s.ctx))
}
