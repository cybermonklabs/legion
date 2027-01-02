package store

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"time"

	"github.com/jackc/pgx/v5"

	"github.com/sjawhar/legion/daemon/internal/answercall"
)

type AnswerToolCall = answercall.Call

const RefusedPrefix = answercall.RefusedPrefix

const (
	ToolGH        = answercall.GH
	ToolDispatch  = answercall.Dispatch
	ToolWebSearch = answercall.WebSearch
)

var ErrAnswerToolCallRecorded = answercall.ErrRecorded

func (s *Store) StartAnswerToolCall(ctx context.Context, call AnswerToolCall) error {
	args, err := json.Marshal(call.Args)
	if err != nil {
		return fmt.Errorf("record %s call %s.%d: encode its arguments: %w", call.Tool, call.Question, call.Seq, err)
	}
	var recorded bool
	err = Transact(ctx, s.pool, func(ctx context.Context, tx pgx.Tx) error {
		tag, err := tx.Exec(ctx, `insert into answer_tool_calls (question, seq, tool, args, app, owner, started_at)
			values ($1, $2, $3, $4, $5, $6, $7) on conflict (question, seq) do nothing`,
			call.Question, call.Seq, call.Tool, args, call.App, call.Owner, call.StartedAt)
		recorded = tag.RowsAffected() != 0
		return err
	})
	if err != nil {
		return fmt.Errorf("record %s call %s.%d: %w", call.Tool, call.Question, call.Seq, err)
	}
	if !recorded {
		return fmt.Errorf("%s call %s.%d %w", call.Tool, call.Question, call.Seq, ErrAnswerToolCallRecorded)
	}
	return nil
}

func (s *Store) FinishAnswerToolCall(ctx context.Context, question string, seq int, result string, exit *int, at time.Time) error {
	var finished bool
	err := Transact(ctx, s.pool, func(ctx context.Context, tx pgx.Tx) error {
		tag, err := tx.Exec(ctx, `update answer_tool_calls set result = $3, exit = $4, finished_at = $5
			where question = $1 and seq = $2 and result is null`, question, seq, result, exit, at)
		finished = tag.RowsAffected() != 0
		return err
	})
	if err != nil {
		return fmt.Errorf("finish the tool call %s.%d: %w", question, seq, err)
	}
	if !finished {
		return fmt.Errorf("finish the tool call %s.%d: no started, unfinished call has that number", question, seq)
	}
	return nil
}

func (s *Store) AnswerToolCall(ctx context.Context, question string, seq int) (AnswerToolCall, bool, error) {
	call := AnswerToolCall{Question: question, Seq: seq}
	var args []byte
	err := TransactWith(ctx, s.pool, pgx.TxOptions{AccessMode: pgx.ReadOnly}, func(ctx context.Context, tx pgx.Tx) error {
		return tx.QueryRow(ctx, `select tool, args, app, owner, started_at, result, exit, finished_at
			from answer_tool_calls where question = $1 and seq = $2`, question, seq).
			Scan(&call.Tool, &args, &call.App, &call.Owner, &call.StartedAt, &call.Result, &call.Exit, &call.FinishedAt)
	})
	if errors.Is(err, pgx.ErrNoRows) {
		return AnswerToolCall{}, false, nil
	}
	if err != nil {
		return AnswerToolCall{}, false, fmt.Errorf("read the tool call %s.%d: %w", question, seq, err)
	}
	if err := json.Unmarshal(args, &call.Args); err != nil {
		return AnswerToolCall{}, false, fmt.Errorf("read the tool call %s.%d: decode its arguments: %w", question, seq, err)
	}
	return call, true, nil
}
