package executor

import (
	"context"
	"fmt"

	"github.com/google/uuid"

	"github.com/sjawhar/legion/daemon/internal/agentsession/event"
)

// writeNotStarted ends a call with a durable result saying the tool never ran. It is written
// through the executor's own door, which is the only door the log admits a not_started result
// through: a driver cannot author one, and without it a driver that finds no record has to
// record that the tool may have run, which is false whenever the tool was still held at its gate.
//
// It is for definitive refusals only. An ambiguous outcome — a transport failure, a crash, a tool
// whose state cannot be read — must stay conservative and is never ended this way.
func (e *Executor) writeNotStarted(ctx context.Context, session uuid.UUID, call string, cause error) error {
	result, err := event.New(event.KindToolResult, event.AuthorExecutor, event.ToolResult{
		CallID: call,
		Status: event.StatusNotStarted,
		Result: event.TextResult("the tool did not run: "+cause.Error(), true),
	})
	if err != nil {
		return fmt.Errorf("executor: %w", err)
	}
	if _, err := e.cfg.Log.AppendResult(ctx, session, result); err != nil {
		return fmt.Errorf("executor: record that %s did not run: %w", call, err)
	}
	return nil
}

// refuseStart ends a call the log refused before anything could fork. Every such refusal is
// definitive — the fork happens only after a granted consume — so the call is removed, a durable
// not_started result is written through the executor's own door, and the error satisfies
// errors.Is(err, ErrNotStarted) with the cause still in the chain.
//
// A driver can then settle the call without asking for reconciliation, and never has to record
// that the tool may have run.
func (e *Executor) refuseStart(ctx context.Context, r Run, output string, cause error) error {
	e.removeCall(r.Session, r.Call, output)
	if err := e.writeNotStarted(ctx, r.Session, r.Call, cause); err != nil {
		e.cfg.Logf("executor: record that %s did not start: %v", r.Call, err)
	}
	return fmt.Errorf("%w: %s was refused before anything forked: %w", ErrNotStarted, r.Call, cause)
}
