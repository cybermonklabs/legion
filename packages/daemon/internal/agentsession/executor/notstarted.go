//go:build linux

package executor

import (
	"context"
	"errors"
	"fmt"
	"io/fs"
	"os"
	"syscall"

	"github.com/google/uuid"

	"github.com/sjawhar/legion/daemon/internal/agentsession/event"
	"github.com/sjawhar/legion/daemon/internal/agentsession/executor/command"
	"github.com/sjawhar/legion/daemon/internal/agentsession/sessionlog"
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

// ErrNoFork marks a failure that happened before anything was cloned, so no process of this call
// can exist and none can need releasing. It is the proof the not_started rule asks for, and it
// is set where the fact is known — at each failure that precedes the fork — rather than inferred
// from where in Run the error surfaced.
//
// A failure after the fork never carries it, however it reads: a helper that was started and
// whose ready line never came, or a release that could not be confirmed, may have run, and the
// driver must reconcile rather than settle.
var ErrNoFork = errors.New("executor: nothing was cloned, so this call did not run")

// missingWorkspace answers a workspace directory that this executor sees is definitely absent:
// nothing is at the path, a component of it is not a directory, or the path names a file. Any
// other failure to read it answers nil, since the helper may still enter what this executor
// cannot read, and its own failure is then the one that counts.
func missingWorkspace(dir string) error {
	info, err := os.Stat(dir)
	switch {
	case errors.Is(err, fs.ErrNotExist), errors.Is(err, syscall.ENOTDIR):
		return fmt.Errorf("workspace directory %q does not exist: %w", dir, err)
	case err == nil && !info.IsDir():
		return fmt.Errorf("workspace directory %q is not a directory", dir)
	}
	return nil
}

// refuseStart ends a call the log answered with a refusal before anything could fork.
//
// Only a refusal the log ANSWERED is definitive. These are not, and none may be ended as
// not_started, because each can coexist with a process that is running or about to run:
//
//   - An ambiguous reserve, consume or launch — a transport failure, a cancelled context, a
//     timeout. The log may have committed the consume and this executor simply did not see the
//     answer, so another holder's fork may already exist.
//   - A duplicate refused because another holder took the right: a successor is running, and
//     this call did start, elsewhere.
//   - A failure of the authoritative write itself. If the not_started cannot be made durable,
//     the caller must not be told the call is settled.
//
// An ambiguous outcome returns the cause unwrapped by ErrNotStarted, so a driver reconciles
// rather than settling.
func (e *Executor) refuseStart(ctx context.Context, r command.Run, output string, cause error) error {
	e.removeCall(r.Session, r.Call, output)
	if !definitiveRefusal(cause) {
		return fmt.Errorf("executor: %s could not be admitted, and whether anything forked is unknown: %w", r.Call, cause)
	}
	if errors.Is(cause, sessionlog.ErrFenced) {
		// The Run's epoch is not the session's live lease, so the call is not this Run's to end.
		// Nothing forked, but the holder of the live lease may still run the call, and a result
		// written here would close it under that holder: the reservation checks the lease before
		// it checks whether the call started, so a stale Run could even close a call that is
		// running. A lease refusal opens nothing and writes nothing.
		return fmt.Errorf("%w: %s was refused under a lease that is not live, before anything forked: %w", command.ErrNotStarted, r.Call, cause)
	}
	if err := e.writeNotStarted(ctx, r.Session, r.Call, cause); err != nil {
		// The refusal was definitive but could not be recorded. Saying "not started" without the
		// durable half would leave a driver settling a call the log does not hold as settled.
		e.cfg.Logf("executor: record that %s did not start: %v", r.Call, err)
		return fmt.Errorf("executor: %s was refused but its result could not be recorded: %w", r.Call, errors.Join(cause, err))
	}
	return fmt.Errorf("%w: %s was refused before anything forked: %w", command.ErrNotStarted, r.Call, cause)
}

// definitiveRefusal says whether the log answered a refusal that proves nothing forked. Anything
// not named here is ambiguous: the list is of answers, not of failures, so a new failure mode is
// conservative by default rather than silently settling calls.
func definitiveRefusal(err error) bool {
	switch {
	case err == nil:
		return false
	case errors.Is(err, sessionlog.ErrStarted),
		errors.Is(err, sessionlog.ErrAttemptConflict), errors.Is(err, sessionlog.ErrLaunchConflict):
		// Another holder has the right, so a process of this call exists or is about to.
		return false
	case errors.Is(err, context.Canceled), errors.Is(err, context.DeadlineExceeded):
		return false
	case errors.Is(err, ErrNoReaperLaunch), errors.Is(err, ErrNoFork):
		// This executor decided not to fork, before asking anything. Nothing can have forked.
		return true
	case errors.Is(err, command.ErrStaleGeneration), errors.Is(err, sessionlog.ErrStaleGeneration),
		errors.Is(err, sessionlog.ErrFenced), errors.Is(err, sessionlog.ErrHeld),
		errors.Is(err, sessionlog.ErrNotPlanned), errors.Is(err, sessionlog.ErrResultExists),
		errors.Is(err, sessionlog.ErrNoSession), errors.Is(err, sessionlog.ErrForbidden),
		errors.Is(err, sessionlog.ErrCgroupRetired):
		return true
	}
	return false
}
