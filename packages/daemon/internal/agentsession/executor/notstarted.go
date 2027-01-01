//go:build linux

package executor

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io/fs"
	"os"
	"path/filepath"
	"syscall"

	"github.com/google/uuid"

	"github.com/sjawhar/legion/daemon/internal/agentsession/event"
	"github.com/sjawhar/legion/daemon/internal/agentsession/executor/command"
	"github.com/sjawhar/legion/daemon/internal/agentsession/sessionlog"
	"github.com/sjawhar/legion/daemon/internal/agentsession/toolwrap"
)

// writeNotStarted ends a call with a durable result saying the tool never ran. It is written
// through the log's fenced door, the only door the log admits a not_started result through: the
// log writes it only while r's epoch is the live lease, on the lock a lease change takes, only for
// a call placed on this executor in r's workspace, and only while nothing of the call has started.
// A driver cannot author one, and without it a driver that finds no record has to record that the
// tool may have run, which is false whenever the tool was still held at its gate.
//
// attempt is the launch attempt this Run took, with the proof that its tool never ran, or nil
// when the Run took none. The log then refuses while any attempt of the call may still start.
//
// It is for definitive refusals only. An ambiguous outcome — a transport failure, a crash, a tool
// whose state cannot be read — must stay conservative and is never ended this way.
func (e *Executor) writeNotStarted(ctx context.Context, r command.Run, attempt *sessionlog.NotStartedAttempt, cause error) error {
	reporter, err := e.credential()
	if err != nil {
		return err
	}
	result, err := event.New(event.KindToolResult, event.AuthorExecutor, event.ToolResult{
		CallID: r.Call,
		Status: event.StatusNotStarted,
		Result: event.TextResult("the tool did not run: "+cause.Error(), true),
	})
	if err != nil {
		return fmt.Errorf("executor: %w", err)
	}
	if _, _, err := e.cfg.Log.EndNotStarted(ctx, r.Session, reporter, r.Epoch, r.Dir, attempt, result); err != nil {
		return fmt.Errorf("executor: record that %s did not run: %w", r.Call, err)
	}
	return nil
}

// gateShut reads, after the call's toolwrap has ended, whether its gate provably never opened.
// Toolwrap makes its record running before it opens the gate, so a record that still reads
// starting, or reads exited as not started, after toolwrap is gone is that proof. A missing or
// unreadable record, or one that reads running, proves nothing: that the child ended, or that the
// ticket was handed to it, says nothing about the gate.
func gateShut(path string) (string, bool) {
	rec, err := toolwrap.ReadRecord(path)
	switch {
	case err != nil || rec == nil:
		return "", false
	case rec.State == toolwrap.StateStarting:
		return fmt.Sprintf("toolwrap %d ended while its record still read starting, so its gate never opened", rec.Supervisor), true
	case rec.State == toolwrap.StateExited && rec.Ended == toolwrap.EndedNotStarted:
		return fmt.Sprintf("toolwrap %d ended with its gate shut and recorded the call not started", rec.Supervisor), true
	}
	return "", false
}

// gateAbort is the proof, kept beside the call's record, that an attempt's gate stayed shut when
// its tool_started was refused under a lease that had moved. That Run may write nothing, since the
// call is the live holder's; the live holder's retry names the same attempt, whose right is
// consumed, and ends the call under its own lease with this proof, rather than leaving the earlier
// attempt unresolved or starting a second one past it.
type gateAbort struct {
	Attempt  uuid.UUID `json:"attempt"`
	Launcher uuid.UUID `json:"launcher"`
	Proof    string    `json:"proof"`
}

func gateAbortPath(dir string, session uuid.UUID, call string) string {
	return filepath.Join(sessionDir(dir, session), call+".gate")
}

func (e *Executor) keepGateAbort(session uuid.UUID, call string, g gateAbort) error {
	data, err := json.Marshal(g)
	if err != nil {
		return err
	}
	path := gateAbortPath(e.cfg.Dir, session, call)
	tmp, err := os.CreateTemp(filepath.Dir(path), "."+filepath.Base(path)+".*")
	if err != nil {
		return fmt.Errorf("executor: keep the gate proof of %s: %w", call, err)
	}
	_, err = tmp.Write(data)
	if closeErr := tmp.Close(); err == nil {
		err = closeErr
	}
	if err == nil {
		err = os.Rename(tmp.Name(), path)
	}
	if err != nil {
		_ = os.Remove(tmp.Name())
		return fmt.Errorf("executor: keep the gate proof of %s: %w", call, err)
	}
	return nil
}

// keptGateAbort is the gate proof kept for exactly this attempt of the call, or nil.
func (e *Executor) keptGateAbort(session uuid.UUID, call string, attempt, launcher uuid.UUID) *sessionlog.NotStartedAttempt {
	data, err := os.ReadFile(gateAbortPath(e.cfg.Dir, session, call))
	if err != nil {
		return nil
	}
	var g gateAbort
	if json.Unmarshal(data, &g) != nil || g.Attempt != attempt || g.Launcher != launcher || g.Proof == "" {
		return nil
	}
	return &sessionlog.NotStartedAttempt{AttemptID: attempt, LauncherID: launcher, Proof: g.Proof}
}

// errGateShut marks an attempt whose toolwrap ended with its gate shut, so its tool never ran. It
// is set only with a proof read from toolwrap's own record once toolwrap had ended.
var errGateShut = errors.New("executor: the attempt's toolwrap ended with its gate shut, so its tool did not run")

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
func (e *Executor) refuseStart(ctx context.Context, r command.Run, output string, attempt *sessionlog.NotStartedAttempt, cause error) error {
	e.removeCall(r.Session, r.Call, output)
	if !definitiveRefusal(cause) {
		return fmt.Errorf("executor: %s could not be admitted, and whether anything forked is unknown: %w", r.Call, cause)
	}
	if errors.Is(cause, sessionlog.ErrFenced) {
		// The Run's epoch is not the session's live lease, so the call is not this Run's to end.
		// Nothing forked, but the holder of the live lease may still run the call, and a result
		// written here would close it under that holder. A lease refusal writes nothing.
		return fmt.Errorf("%w: %s was refused under a lease that is not live, before anything forked: %w", command.ErrNotStarted, r.Call, cause)
	}
	if err := e.writeNotStarted(ctx, r, attempt, cause); err != nil {
		if errors.Is(err, sessionlog.ErrFenced) {
			// The lease moved before the result could be written, and the log refused it under
			// the same lock the move took. The call is the live holder's, and nothing of it ran.
			return fmt.Errorf("%w: %s was refused, and the lease moved before its result: %w", command.ErrNotStarted, r.Call, errors.Join(cause, err))
		}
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
	case errors.Is(err, errGateShut):
		// The attempt's right was taken, and toolwrap's own record proves its gate never opened.
		return true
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
