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
	"strconv"
	"strings"
	"syscall"
	"time"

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

// callAttempt is what this executor keeps beside a call's record so that any later not_started
// for the call can go through the fenced door: the workspace directory the Run named, the launch
// attempt and launcher once the log admitted it, and the proof that the attempt's gate stayed
// shut once toolwrap's own record showed it. It is written before the thing it describes can be
// lost: the directory with the starting record, the attempt before anything is cloned, and the
// proof before the record it was read from is removed. It is removed only once the call's result
// is durable, so a crash, a failed write or a replaced executor on the same host still finds it.
type callAttempt struct {
	Dir      string    `json:"dir"`
	Attempt  uuid.UUID `json:"attempt,omitzero"`
	Launcher uuid.UUID `json:"launcher,omitzero"`
	Proof    string    `json:"proof,omitempty"`
}

func attemptPath(dir string, session uuid.UUID, call string) string {
	return filepath.Join(sessionDir(dir, session), call+".attempt")
}

func (e *Executor) keepAttempt(session uuid.UUID, call string, a callAttempt) error {
	data, err := json.Marshal(a)
	if err != nil {
		return err
	}
	path := attemptPath(e.cfg.Dir, session, call)
	tmp, err := os.CreateTemp(filepath.Dir(path), "."+filepath.Base(path)+".*")
	if err != nil {
		return fmt.Errorf("executor: keep the attempt of %s: %w", call, err)
	}
	_, err = tmp.Write(data)
	if err == nil {
		err = tmp.Sync()
	}
	if closeErr := tmp.Close(); err == nil {
		err = closeErr
	}
	if err == nil {
		err = os.Rename(tmp.Name(), path)
	}
	if err != nil {
		_ = os.Remove(tmp.Name())
		return fmt.Errorf("executor: keep the attempt of %s: %w", call, err)
	}
	return nil
}

// keptAttempt is the call's kept attempt, and whether one is kept.
func (e *Executor) keptAttempt(session uuid.UUID, call string) (callAttempt, bool) {
	data, err := os.ReadFile(attemptPath(e.cfg.Dir, session, call))
	if err != nil {
		return callAttempt{}, false
	}
	var a callAttempt
	if json.Unmarshal(data, &a) != nil {
		return callAttempt{}, false
	}
	return a, true
}

// dropAttempt forgets the call's kept attempt once its result is durable.
func (e *Executor) dropAttempt(session uuid.UUID, call string) {
	if err := toolwrap.RemoveFile(attemptPath(e.cfg.Dir, session, call)); err != nil {
		e.cfg.Logf("executor: %v", err)
	}
}

// proven is the kept attempt with its gate proof, for the fenced door, or nil without one.
func (a callAttempt) proven() *sessionlog.NotStartedAttempt {
	if a.Attempt == uuid.Nil || a.Proof == "" {
		return nil
	}
	return &sessionlog.NotStartedAttempt{AttemptID: a.Attempt, LauncherID: a.Launcher, Proof: a.Proof}
}

// newestEpoch is the newest lease epoch this executor has been told for the session, which a
// follower writes under: a follower has no command of its own, and the Run that launched the call
// may have run under a lease that has since moved.
func (e *Executor) newestEpoch(session uuid.UUID, fallback int64) int64 {
	data, err := os.ReadFile(filepath.Join(sessionDir(e.cfg.Dir, session), "epoch"))
	if err != nil {
		return fallback
	}
	n, err := strconv.ParseInt(strings.TrimSpace(string(data)), 10, 64)
	if err != nil || n < fallback {
		return fallback
	}
	return n
}

// errLeftForDriver is a record that ended not started which this executor cannot settle: it kept
// no workspace for the call, the log holds an attempt of the call that may still start or a start
// this executor's kept attempt does not name, or no lease it learns of stays live long enough.
// The executor writes nothing and drops its record, and the driver settles the call. Any kept
// attempt and proof stay, so a later Run of the call can still close that attempt.
var errLeftForDriver = errors.New("executor: this call's not_started cannot be settled here, so the driver settles it")

// endRecordedNotStarted settles a call whose record ended not started and which a follower, not
// the Run that launched it, found: after this executor restarted, for one. It goes through the
// fenced door like every other not_started, naming the kept attempt with the gate proof read from
// toolwrap's own record, which the door takes under any lease since the attempt's consumed right
// lets no other attempt start. Without a consumed attempt the door needs the live lease: the
// newest epoch this executor knows is retried for as long as a follower waits on a failing file,
// since the live holder's next command teaches this executor its epoch.
func (e *Executor) endRecordedNotStarted(session uuid.UUID, call string, rec *toolwrap.Record, result event.Event) error {
	kept, ok := e.keptAttempt(session, call)
	if !ok || kept.Dir == "" {
		return fmt.Errorf("%w: no workspace of %s is kept", errLeftForDriver, call)
	}
	var attempt *sessionlog.NotStartedAttempt
	if kept.Attempt != uuid.Nil {
		if kept.Proof == "" {
			proof, shut := gateShut(recordPath(e.cfg.Dir, session, call))
			if !shut {
				return fmt.Errorf("%w: the gate of %s cannot be proven shut", errLeftForDriver, call)
			}
			kept.Proof = proof
			if err := e.keepAttempt(session, call, kept); err != nil {
				return err
			}
		}
		attempt = kept.proven()
	}
	var fenced time.Time
	err := e.retryAppend(session, 1, func() error {
		reporter, err := e.credential()
		if err != nil {
			return err
		}
		_, _, err = e.cfg.Log.EndNotStarted(e.ctx, session, reporter, e.newestEpoch(session, rec.Epoch), kept.Dir, attempt, result)
		switch {
		case errors.Is(err, sessionlog.ErrAttemptOpen), errors.Is(err, sessionlog.ErrStarted):
			return fmt.Errorf("%w: %w", errLeftForDriver, err)
		case errors.Is(err, sessionlog.ErrFenced):
			if fenced.IsZero() {
				fenced = time.Now()
			}
			if time.Since(fenced) >= e.cfg.FollowGiveUp {
				return fmt.Errorf("%w: no live lease for %s within %s: %w", errLeftForDriver, call, e.cfg.FollowGiveUp, err)
			}
		default:
			fenced = time.Time{}
		}
		return err
	})
	if err == nil {
		e.dropAttempt(session, call)
	}
	return err
}

// errGateShut marks an attempt whose toolwrap ended with its gate shut, so its tool never ran. It
// is set only with a proof read from toolwrap's own record once toolwrap had ended.
var errGateShut = errors.New("executor: the attempt's toolwrap ended with its gate shut, so its tool did not run")

// isNotStarted says whether ev is a not_started result, which only the fenced door may write.
func isNotStarted(ev event.Event) bool {
	if ev.Kind != event.KindToolResult {
		return false
	}
	body, err := event.Decode[event.ToolResult](ev.Body)
	return err == nil && body.Status == event.StatusNotStarted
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
	e.dropAttempt(r.Session, r.Call)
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
