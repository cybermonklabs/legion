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
	"golang.org/x/sys/unix"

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

// keepAttempt keeps a, only in this executor's own record directory: once that directory was
// replaced, the path may name a successor's, whose kept attempt this would replace. The identity
// check finds a replacement made before it; the file itself is written beneath the directory
// descriptor this executor holds, so a replacement made after the check cannot redirect it.
func (e *Executor) keepAttempt(session uuid.UUID, call string, a callAttempt) error {
	if err := e.checkIdentity(); err != nil {
		return fmt.Errorf("executor: keep the attempt of %s: %w", call, err)
	}
	if e.afterIdentityCheck != nil {
		e.afterIdentityCheck()
	}
	if err := validCall(call); err != nil {
		return err
	}
	data, err := json.Marshal(a)
	if err != nil {
		return err
	}
	name := call + ".attempt"
	err = e.inOwnSessionDir(session, func(dir int) error {
		tmp := "." + name + "." + uuid.NewString()
		fd, err := unix.Openat(dir, tmp, unix.O_WRONLY|unix.O_CREAT|unix.O_EXCL|unix.O_NOFOLLOW|unix.O_CLOEXEC, 0o600)
		if err != nil {
			return err
		}
		f := os.NewFile(uintptr(fd), tmp)
		_, err = f.Write(data)
		if err == nil {
			err = f.Sync()
		}
		if closeErr := f.Close(); err == nil {
			err = closeErr
		}
		if err == nil {
			err = unix.Renameat(dir, tmp, dir, name)
		}
		if err != nil {
			_ = unix.Unlinkat(dir, tmp, 0)
		}
		return err
	})
	if err != nil {
		return fmt.Errorf("executor: keep the attempt of %s: %w", call, err)
	}
	return nil
}

// inOwnSessionDir runs op on a descriptor of the session's directory inside the record directory
// this executor holds. The session's directory is opened beneath the held descriptor, never by
// its path: once the record directory's path names a successor's directory, the held descriptor
// still names this executor's own, so nothing op does can reach the successor's files. Every
// name op is given is one component, so it resolves inside that directory.
func (e *Executor) inOwnSessionDir(session uuid.UUID, op func(dir int) error) error {
	if len(e.locks) == 0 {
		return errors.New("executor: this executor holds no record directory")
	}
	conn, err := e.locks[0].dir.SyscallConn()
	if err != nil {
		return fmt.Errorf("executor: the held record directory: %w", err)
	}
	dir, openErr := -1, error(nil)
	if err := conn.Control(func(root uintptr) {
		dir, openErr = unix.Openat(int(root), session.String(), unix.O_RDONLY|unix.O_DIRECTORY|unix.O_NOFOLLOW|unix.O_CLOEXEC, 0)
	}); err != nil {
		return fmt.Errorf("executor: the held record directory: %w", err)
	}
	if openErr != nil {
		return fmt.Errorf("executor: open the directory of session %s in the held record directory: %w", session, openErr)
	}
	defer func() { _ = unix.Close(dir) }()
	return op(dir)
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

// dropAttempt forgets the call's kept attempt once its result is durable, only in this executor's
// own record directory, as keepAttempt keeps it: beneath the held descriptor, after the identity
// check.
func (e *Executor) dropAttempt(session uuid.UUID, call string) {
	if err := e.checkIdentity(); err != nil {
		e.cfg.Logf("executor: leave the kept attempt of %s: %v", call, err)
		return
	}
	if e.afterIdentityCheck != nil {
		e.afterIdentityCheck()
	}
	if err := validCall(call); err != nil {
		e.cfg.Logf("executor: %v", err)
		return
	}
	err := e.inOwnSessionDir(session, func(dir int) error {
		return unix.Unlinkat(dir, call+".attempt", 0)
	})
	if err != nil && !errors.Is(err, fs.ErrNotExist) {
		e.cfg.Logf("executor: forget the kept attempt of %s: %v", call, err)
	}
}

// dropAttemptIf forgets the call's kept attempt only while it is still the one given, so a settle
// never drops an attempt that a later Run kept in its place.
func (e *Executor) dropAttemptIf(session uuid.UUID, call string, want callAttempt) {
	if now, ok := e.keptAttempt(session, call); ok && now.Attempt == want.Attempt && now.Launcher == want.Launcher {
		e.dropAttempt(session, call)
	}
}

// forgetUnproven drops the call's kept attempt when it carries no proof. It is for a Run that ends
// with nothing forked and its record removed: no proof can ever be read for such an attempt, and a
// kept directory alone settles nothing. A kept proof, an earlier Run's, stays until the call's
// result is durable.
func (e *Executor) forgetUnproven(session uuid.UUID, call string) {
	if kept, ok := e.keptAttempt(session, call); ok && kept.proven() == nil {
		e.dropAttempt(session, call)
	}
}

// keepUnrecorded keeps the proof of a definitive refusal whose not_started could not be written,
// so reconciliation, the stop path or a restart can still end the call with it, and close the
// attempt's right if it was never consumed. With no attempt there is nothing to name, and nothing
// new is kept. It answers a keep that failed, so the caller does not remove the record the proof
// would have replaced.
func (e *Executor) keepUnrecorded(r command.Run, attempt *sessionlog.NotStartedAttempt) error {
	if attempt == nil || attempt.AttemptID == uuid.Nil || attempt.Proof == "" {
		e.forgetUnproven(r.Session, r.Call)
		return nil
	}
	return e.keepAttempt(r.Session, r.Call, callAttempt{Dir: r.Dir, Attempt: attempt.AttemptID,
		Launcher: attempt.LauncherID, Proof: attempt.Proof})
}

// keepGateProof keeps the proof that the call's kept attempt never opened its gate, read from the
// call's record once its toolwrap has ended, before that record is removed. It answers the kept
// attempt with its proof, or nil when no attempt is kept or no proof can be read.
//
// The record proves something about the kept attempt only once toolwrap has taken it over, which
// sets its Supervisor. Toolwrap starts only after Run kept the attempt it was admitted under, while
// the record Run writes first may belong to a newer Run whose attempt was never kept: reading that
// record as the kept attempt's proof would invent evidence for an attempt that may have run.
func (e *Executor) keepGateProof(session uuid.UUID, call string) (*sessionlog.NotStartedAttempt, error) {
	kept, ok := e.keptAttempt(session, call)
	if !ok || kept.Attempt == uuid.Nil {
		return nil, nil
	}
	if proven := kept.proven(); proven != nil {
		return proven, nil
	}
	path := recordPath(e.cfg.Dir, session, call)
	if rec, err := toolwrap.ReadRecord(path); err != nil || rec == nil || rec.Supervisor <= 0 {
		return nil, nil
	}
	proof, shut := gateShut(path)
	if !shut {
		return nil, nil
	}
	kept.Proof = proof
	if err := e.keepAttempt(session, call, kept); err != nil {
		return nil, err
	}
	return kept.proven(), nil
}

// settleKept ends a call whose record is gone and whose kept attempt carries the proof that its
// gate stayed shut, through the fenced door. The door writes the call's not_started, closes the
// attempt's right as no_fork when it was never taken, and leaves a consumed right consumed. A call
// that already has a result, a driver's may_have_run for one, gets no second result. For a
// started call the door takes only the attempt its tool_started names.
//
// It answers true once the call has its result, and false, with nothing written, when no proven
// attempt is kept. A refusal no retry can change answers errLeftForDriver, and the kept attempt
// stays. Any other error may pass on a retry.
func (e *Executor) settleKept(ctx context.Context, session uuid.UUID, call string, epoch int64) (bool, error) {
	kept, ok := e.keptAttempt(session, call)
	proven := kept.proven()
	if !ok || proven == nil || kept.Dir == "" {
		return false, nil
	}
	reporter, err := e.credential()
	if err != nil {
		return false, err
	}
	result, err := event.New(event.KindToolResult, event.AuthorExecutor, event.ToolResult{
		CallID: call,
		Status: event.StatusNotStarted,
		Result: event.TextResult("the tool did not run: "+kept.Proof, true),
	})
	if err != nil {
		return false, fmt.Errorf("executor: %w", err)
	}
	if _, _, err := e.cfg.Log.EndNotStarted(ctx, session, reporter, epoch, kept.Dir, proven, result); err != nil {
		if errors.Is(err, sessionlog.ErrAttemptOpen) || errors.Is(err, sessionlog.ErrStarted) ||
			errors.Is(err, sessionlog.ErrNotPlanned) || errors.Is(err, sessionlog.ErrWriter) ||
			errors.Is(err, sessionlog.ErrNoSession) {
			return false, fmt.Errorf("%w: %w", errLeftForDriver, err)
		}
		return false, fmt.Errorf("executor: end %s with its kept proof: %w", call, err)
	}
	e.dropAttemptIf(session, call, kept)
	return true, nil
}

// unrecordedProof says whether call's kept attempt carries a gate proof while its record is gone:
// a call that only the kept proof can still end.
func (e *Executor) unrecordedProof(session uuid.UUID, call string) bool {
	if validCall(call) != nil {
		return false
	}
	if _, err := os.Stat(recordPath(e.cfg.Dir, session, call)); !errors.Is(err, fs.ErrNotExist) {
		return false
	}
	kept, ok := e.keptAttempt(session, call)
	return ok && kept.proven() != nil && kept.Dir != ""
}

// unrecordedProofs lists the session's calls for which unrecordedProof holds.
func (e *Executor) unrecordedProofs(session uuid.UUID) []string {
	files, err := os.ReadDir(sessionDir(e.cfg.Dir, session))
	if err != nil {
		if !errors.Is(err, fs.ErrNotExist) {
			e.cfg.Logf("executor: find the kept attempts of %s: %v", session, err)
		}
		return nil
	}
	var calls []string
	for _, file := range files {
		if call, ok := strings.CutSuffix(file.Name(), ".attempt"); ok && !file.IsDir() && e.unrecordedProof(session, call) {
			calls = append(calls, call)
		}
	}
	return calls
}

// settleKeptLater runs settleKept in the background for a call found when this executor started.
// Startup comes before this executor has a registration to present, so a missing credential is
// retried until it is bound. A lease or credential the log keeps refusing gives up after
// FollowGiveUp, as a follower does; the kept attempt then stays for the driver's reconciliation or
// the stop path.
func (e *Executor) settleKeptLater(session uuid.UUID, call string) {
	e.mu.Lock()
	defer e.mu.Unlock()
	if e.ctx.Err() != nil {
		return
	}
	e.wg.Add(1)
	if e.cfg.Activity != nil {
		e.cfg.Activity(1)
	}
	go func() {
		defer e.wg.Done()
		if e.cfg.Activity != nil {
			defer e.cfg.Activity(-1)
		}
		var fenced time.Time
		err := e.retryAppend(session, 1, func() error {
			_, err := e.settleKept(e.ctx, session, call, e.newestEpoch(session, 0))
			switch {
			case errors.Is(err, sessionlog.ErrFenced):
				if fenced.IsZero() {
					fenced = time.Now()
				}
				if time.Since(fenced) >= e.cfg.FollowGiveUp {
					return fmt.Errorf("%w: no live lease or current credential for %s within %s: %w", errLeftForDriver, call, e.cfg.FollowGiveUp, err)
				}
			default:
				fenced = time.Time{}
			}
			return err
		})
		if err != nil && e.ctx.Err() == nil {
			e.cfg.Logf("executor: the kept proof of %s/%s is not settled: %v", session, call, err)
		}
	}()
}

// accountUnrecorded answers a call Reconcile found with no record: exited once its kept gate proof
// has ended it through the fenced door, so the driver writes no may_have_run for a call that never
// ran, and missing otherwise. A settle that failed for a reason a retry may change is returned, so
// the driver asks again rather than recording that the tool may have run while the proof that it
// did not is still here.
func (e *Executor) accountUnrecorded(ctx context.Context, r command.Reconcile, call string, out *command.Reconciliation) error {
	settled, err := e.settleKept(ctx, r.Session, call, r.Epoch)
	switch {
	case err != nil && !errors.Is(err, errLeftForDriver):
		return err
	case err != nil:
		e.cfg.Logf("executor: reconcile %s/%s: %v", r.Session, call, err)
		out.Missing = append(out.Missing, call)
	case settled:
		out.Exited = append(out.Exited, call)
	default:
		out.Missing = append(out.Missing, call)
	}
	return nil
}

// endUnreleased ends a started call whose toolwrap ended before it released the tool, with the
// proof read from toolwrap's own record that the gate stayed shut. The proof is kept before the
// record it was read from is removed, so a failed write, a retry or a restart still has it; if it
// cannot be kept, the record stays for the driver's reconciliation to read again. The call's
// tool_started names this attempt, which is the only one the door's started-call branch takes.
func (e *Executor) endUnreleased(ctx context.Context, r command.Run, output string, kept callAttempt, proof string, cause error) error {
	kept.Proof = proof
	if err := e.keepAttempt(r.Session, r.Call, kept); err != nil {
		return fmt.Errorf("executor: toolwrap ended before it released %s, and the proof that its gate stayed shut could not be kept: %w", r.Call, errors.Join(cause, err))
	}
	e.removeCall(r.Session, r.Call, output)
	settled, err := e.settleKept(ctx, r.Session, r.Call, r.Epoch)
	if err != nil || !settled {
		e.cfg.Logf("executor: record that %s did not start: %v", r.Call, err)
		return fmt.Errorf("executor: toolwrap ended before it released %s, so the tool did not run, but its not_started could not be recorded: %w", r.Call, errors.Join(cause, err))
	}
	return fmt.Errorf("%w: toolwrap ended before it released %s, so the tool did not run: %w", command.ErrNotStarted, r.Call, cause)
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
//
// Nothing forked in this Run, and its record is removed here, so a kept attempt with no proof
// could never be settled and is forgotten. A definitive refusal that this Run ends as not_started
// keeps its proof before the record goes, so a crash, a Close or a failed write before the result
// still leaves the proof for reconciliation, the stop path or a restart to end the call with.
func (e *Executor) refuseStart(ctx context.Context, r command.Run, output string, attempt *sessionlog.NotStartedAttempt, cause error) error {
	definitive := definitiveRefusal(cause)
	keep := definitive && !errors.Is(cause, sessionlog.ErrFenced) && !errors.Is(cause, sessionlog.ErrWorkspaceChanged)
	if closed := e.closed(); closed != nil {
		// The executor closed while the Run was admitted. Nothing forked, and the Run leaves its
		// record as a process that stopped here would: the next executor drops the starting record
		// it finds with no toolwrap. On an orderly Close, a proof this Run already holds is kept
		// first, while Close still waits for the Run and the directory and this incarnation are
		// intact, so the next executor ends the call with it.
		// An executor that lost its record directory changes nothing there: the path may now name
		// a successor's directory, which the old directory's lock does not cover, and a kept or
		// forgotten attempt would replace or delete the successor's.
		if keep && e.checkIdentity() == nil {
			if err := e.keepUnrecorded(r, attempt); err != nil {
				return fmt.Errorf("%w: %s: %w", closed, r.Call, errors.Join(cause, err))
			}
		}
		return fmt.Errorf("%w: %s: %w", e.closed(), r.Call, cause)
	}
	var keepErr error
	if keep {
		keepErr = e.keepUnrecorded(r, attempt)
	}
	if keepErr != nil {
		// The proof is not kept, so the record stays until the not_started is durable: removed
		// now, a failed write below would leave nothing that could end the call.
		e.cfg.Logf("executor: keep the proof that %s did not start: %v", r.Call, keepErr)
	} else {
		e.removeCall(r.Session, r.Call, output)
	}
	if attempt == nil && errors.Is(cause, sessionlog.ErrCancelled) {
		// The log refused to reserve this attempt because the call's turn was cancelled, so
		// nothing forked for it. The log checks the cancel before it looks for an earlier
		// attempt, so whether one exists is not known here, and an earlier attempt that was
		// cancelled can never have its tool_started. The cause stays ErrCancelled, which the
		// driver settles as the cancel, and this Run writes nothing.
		e.forgetUnproven(r.Session, r.Call)
		return fmt.Errorf("executor: the log refused this attempt of %s before anything forked for it: %w", r.Call, cause)
	}
	if !definitive {
		e.forgetUnproven(r.Session, r.Call)
		return fmt.Errorf("executor: %s could not be admitted, and whether anything forked is unknown: %w", r.Call, cause)
	}
	if errors.Is(cause, sessionlog.ErrFenced) {
		// The Run's epoch is not the session's live lease, so the call is not this Run's to end.
		// Nothing forked, but the holder of the live lease may still run the call, and a result
		// written here would close it under that holder. A lease refusal writes nothing.
		e.forgetUnproven(r.Session, r.Call)
		return fmt.Errorf("%w: %s was refused under a lease that is not live, before anything forked: %w", command.ErrNotStarted, r.Call, cause)
	}
	if errors.Is(cause, sessionlog.ErrWorkspaceChanged) {
		// The Run names a directory that is not the session's workspace, so the log reserved
		// nothing and nothing forked. The fenced door takes a not_started only for the session's
		// workspace, so this Run writes none: the driver records the refusal as the call's end.
		e.forgetUnproven(r.Session, r.Call)
		return fmt.Errorf("%w: %s was refused before anything was reserved: %w", command.ErrNotStarted, r.Call, cause)
	}
	if err := e.writeNotStarted(ctx, r, attempt, cause); err != nil {
		if closed := e.closed(); closed != nil {
			return fmt.Errorf("%w: record that %s did not start: %w", closed, r.Call, errors.Join(cause, keepErr, err))
		}
		if keepErr != nil {
			// Neither the proof nor the result is durable, so the record stays, and the driver
			// must reconcile rather than settle.
			return fmt.Errorf("executor: %s was refused, but neither its proof nor its result could be kept: %w", r.Call, errors.Join(cause, keepErr, err))
		}
		// The proof was kept before the record went, so it stays for the next settle.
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
	if keepErr != nil {
		e.removeCall(r.Session, r.Call, output)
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
		errors.Is(err, sessionlog.ErrCgroupRetired), errors.Is(err, sessionlog.ErrWorkspaceChanged):
		return true
	}
	return false
}
