package executor

import (
	"bytes"
	"errors"
	"fmt"
	"io"
	"io/fs"
	"os"
	"runtime/debug"
	"strings"
	"syscall"
	"time"
	"unicode/utf8"

	"github.com/google/uuid"

	"github.com/sjawhar/legion/daemon/internal/agentsession/event"
	"github.com/sjawhar/legion/daemon/internal/agentsession/sessionlog"
	"github.com/sjawhar/legion/daemon/internal/agentsession/toolwrap"
)

const (
	// ChunkSize is the size of each output chunk but a call's last: the log holds a call's exact
	// output as chunks 0..n, and chunk k starts at byte k*ChunkSize.
	ChunkSize = 64 << 10
	// HeadTail is how much of the start and of the end of a call's output the model sees as text
	// when the output is longer than twice it.
	HeadTail = 16 << 10
	// chunkBatch is how many chunks one append carries: a follower holds at most this many
	// chunks' bytes at once, however much the tool prints.
	chunkBatch = 16
	// retryFirst and retryLast bound the backoff of an append the log refused, which a follower
	// tries again until it lands or the executor closes: a result is never dropped.
	retryFirst = 100 * time.Millisecond
	retryLast  = 5 * time.Second
)

var errFollowerPanic = errors.New("a panic stopped the tool output reader")

// follow makes sure one goroutine of this executor follows the call: it appends the call's
// output in chunks as it grows and, once the call has ended, its result. exited, when not nil,
// closes when this executor's own toolwrap child of the call has been reaped.
func (e *Executor) follow(sid uuid.UUID, call string, exited <-chan struct{}) {
	key := callKey{sid, call}
	e.mu.Lock()
	defer e.mu.Unlock()
	if _, followed := e.watching[key]; followed || e.ctx.Err() != nil {
		return
	}
	e.watching[key] = false
	e.wg.Add(1)
	if e.cfg.Activity != nil {
		e.cfg.Activity(1)
	}
	go func() {
		defer e.wg.Done()
		if e.cfg.Activity != nil {
			defer e.cfg.Activity(-1)
		}
		defer func() {
			e.mu.Lock()
			delete(e.watching, key)
			e.mu.Unlock()
		}()
		var unreadable error
		for attempt := range 4 {
			err, panicked := e.tryFollow(sid, call, exited, unreadable)
			if panicked && attempt == 3 {
				_ = e.lose(fmt.Sprintf("follower %s/%s panicked again while recording the result without output", sid, call))
				return
			}
			if !panicked {
				if err != nil && e.ctx.Err() == nil {
					e.cfg.Logf("executor: stopped following %s/%s: %v", sid, call, err)
				}
				return
			}
			if attempt == 2 {
				unreadable = err // Finish from the durable exit even if reading output panics.
			}
			select {
			case <-e.ctx.Done():
				return
			case <-time.After(retryFirst << attempt):
			}
		}
	}()
}

func (e *Executor) tryFollow(sid uuid.UUID, call string, exited <-chan struct{}, unreadable error) (err error, panicked bool) {
	defer func() {
		if recover() != nil {
			e.cfg.Logf("executor: retry following %s/%s after panic:\n%s", sid, call, debug.Stack())
			err, panicked = errFollowerPanic, true
		}
	}()
	return e.followCall(sid, call, exited, unreadable), false
}

// followCall follows the call until its result is in the log, the executor closes, or the log
// refuses the call's events for good. A record or output it cannot read, or a record it cannot
// write, is tried again after a backoff, as append's, each failure logged. Once such failures have
// lasted FollowGiveUp the follower gives up: on the record, the executor is lost, as for a missing
// record, so its restart registers a new incarnation and the driver reconciles the call; on the
// output, it reads no more of it, and the call's result says so.
func (e *Executor) followCall(sid uuid.UUID, call string, exited <-chan struct{}, unreadable error) error {
	out := &output{e: e, sid: sid, call: call, unreadable: unreadable}
	defer out.close()
	tick := time.NewTicker(e.cfg.Poll)
	defer tick.Stop()
	var failing time.Time
	wait := retryFirst
	for {
		next, err := e.look(out, sid, call)
		var record *recordError
		switch {
		case err == nil:
			failing, wait = time.Time{}, retryFirst
		case e.ctx.Err() != nil:
			return nil
		case errors.Is(err, ErrRecordDirLost), errors.Is(err, sessionlog.ErrNoSession), errors.Is(err, sessionlog.ErrNotPlanned),
			errors.Is(err, sessionlog.ErrWriter):
			return err
		default:
			if failing.IsZero() {
				failing = time.Now()
			}
			if time.Since(failing) >= e.cfg.FollowGiveUp {
				if errors.As(err, &record) {
					return e.lose(fmt.Sprintf("the record of call %s/%s failed for %s: %v", sid, call, e.cfg.FollowGiveUp, record.err))
				}
				e.cfg.Logf("executor: gave up reading the output of %s/%s after %s; its result says so: %v", sid, call, e.cfg.FollowGiveUp, err)
				out.unreadable = err
				failing, wait = time.Time{}, retryFirst
				continue
			}
			e.cfg.Logf("executor: follow %s/%s, again in %s: %v", sid, call, wait, err)
			select {
			case <-e.ctx.Done():
				return nil
			case <-time.After(wait):
			}
			wait = min(2*wait, retryLast)
			continue
		}
		switch next {
		case lookDone:
			return nil
		case lookAgain:
			continue
		}
		select {
		case <-e.ctx.Done():
			return nil
		case <-exited:
			exited = nil
		case <-tick.C:
		}
	}
}

// collectExited makes one recovery attempt. A failed process stop is a result,
// not a reason to strand the turn; the saved identities keep the stop retryable.
func (e *Executor) collectExited(out *output, path string, rec *toolwrap.Record, stop func(string, *toolwrap.Record) error) error {
	if len(rec.GroupRemaining) != 0 {
		s := e.lockFollowerSession(out.sid)
		if s == nil {
			return e.ctx.Err()
		}
		current, err := toolwrap.ReadRecord(path)
		if err == nil && current != nil {
			rec = current
			err = stop(path, rec)
		}
		s.unlock()
		if err != nil {
			rec.Ended = toolwrap.EndedLost
			e.cfg.Logf("executor: stop exited group for %s/%s: %v", out.sid, out.call, err)
		}
	}
	return out.finish(rec)
}

// lookNext is what a follower does after one look at its call.
type lookNext int

const (
	// lookWait looks again at the next poll.
	lookWait lookNext = iota
	// lookAgain looks again at once: the look changed the record.
	lookAgain
	// lookDone ends the follower: the result is in the log, or the record was removed.
	lookDone
)

// recordError is a failure to read or write the record of a call, as against its output.
type recordError struct{ err error }

func (r *recordError) Error() string { return "the call's record: " + r.err.Error() }
func (r *recordError) Unwrap() error { return r.err }

// look reads the call's record once and acts on it: it appends the output that grew, the result
// of a call that ended, or the end of a call whose toolwrap is gone.
func (e *Executor) look(out *output, sid uuid.UUID, call string) (lookNext, error) {
	path := recordPath(e.cfg.Dir, sid, call)
	rec, err := toolwrap.ReadRecord(path)
	if err != nil && !errors.Is(err, syscall.ENOTDIR) && !errors.Is(err, syscall.EISDIR) {
		return lookWait, &recordError{err}
	}
	if rec == nil {
		e.mu.Lock()
		removed := e.watching[callKey{sid, call}]
		e.mu.Unlock()
		if removed {
			return lookDone, nil
		}
		return lookDone, e.lose(fmt.Sprintf("record of call %s/%s is missing", sid, call))
	}
	out.path = rec.Output
	out.epoch = rec.Epoch
	if rec.State == toolwrap.StateExited {
		return lookDone, e.collectExited(out, path, rec, e.stopExited)
	}
	if err := out.pump(false); err != nil {
		return lookWait, err
	}
	supervised := toolwrap.Alive(rec.Supervisor, rec.SupervisorStart)
	if !supervised && !toolwrap.Alive(rec.PID, rec.Start) {
		s := e.lockFollowerSession(sid)
		if s == nil {
			return lookDone, e.ctx.Err()
		}
		err := func() error {
			defer s.unlock()
			return e.markLost(sid, call)
		}()
		if err != nil {
			return lookWait, &recordError{err}
		}
		return lookAgain, nil
	}
	if !supervised && rec.State == toolwrap.StateRunning && !rec.DeadlineAt.IsZero() && !time.Now().Before(rec.DeadlineAt) {
		if err := e.endPastDeadline(sid, call); err != nil {
			return lookWait, &recordError{err}
		}
		return lookAgain, nil
	}
	return lookWait, nil
}

// Close joins followers but does not join a Run that holds the session's
// command slot. A follower must be able to leave that wait on shutdown.
func (e *Executor) lockFollowerSession(sid uuid.UUID) *session {
	s := e.sessionEntry(sid)
	if !s.mu.TryLock() {
		tick := time.NewTicker(e.cfg.Poll)
		defer tick.Stop()
		for {
			select {
			case <-e.ctx.Done():
				s.release()
				return nil
			case <-tick.C:
				if s.mu.TryLock() {
					goto locked
				}
			}
		}
	}
locked:
	if e.ctx.Err() != nil {
		s.unlock()
		return nil
	}
	return s
}

// endPastDeadline stops the group of a running call whose toolwrap is gone once its deadline has
// passed, as toolwrap would have, and records it exited by its deadline.
func (e *Executor) endPastDeadline(sid uuid.UUID, call string) error {
	s := e.lockFollowerSession(sid)
	if s == nil {
		return e.ctx.Err()
	}
	defer s.unlock()
	path := recordPath(e.cfg.Dir, sid, call)
	rec, err := toolwrap.ReadRecord(path)
	if err != nil || rec == nil || rec.State != toolwrap.StateRunning || toolwrap.Alive(rec.Supervisor, rec.SupervisorStart) {
		return err
	}
	rec.State, rec.Ended = toolwrap.StateExited, toolwrap.EndedTimeout
	if err := e.stopRecordedGroup(rec); err != nil {
		e.cfg.Logf("executor: deadline: %v", err)
		rec.Ended = toolwrap.EndedLost
	}
	return toolwrap.WriteRecord(path, rec)
}

// output is a follower's read of one call's output file. unreadable is why the follower gave up
// reading it: no more of it is appended, and the call's result says so.
type output struct {
	e          *Executor
	sid        uuid.UUID
	call       string
	epoch      int64
	path       string
	file       *os.File
	off        int64
	sent       int
	bufs       [chunkBatch][]byte
	unreadable error
}

func (o *output) close() {
	if o.file != nil {
		_ = o.file.Close()
	}
}

// open opens the output file; a call whose file is gone has no output to read.
func (o *output) open() (bool, error) {
	if o.file != nil {
		return true, nil
	}
	f, err := os.Open(o.path)
	if errors.Is(err, fs.ErrNotExist) {
		return false, nil
	}
	if err != nil {
		return false, err
	}
	o.file = f
	return true, nil
}

// pump appends each whole chunk the file holds past what was sent, and with final the last part
// chunk as well. A follower that starts again sends from chunk 0: the log keeps the first copy of
// each chunk number.
func (o *output) pump(final bool) error {
	if o.unreadable != nil {
		return nil
	}
	if ok, err := o.open(); !ok || err != nil {
		return err
	}
	var batch []event.Event
	for {
		buf := o.bufs[len(batch)]
		if buf == nil {
			buf = make([]byte, ChunkSize)
			o.bufs[len(batch)] = buf
		}
		n, err := o.file.ReadAt(buf, o.off+int64(len(batch))*ChunkSize)
		if err != nil && !errors.Is(err, io.EOF) {
			return err
		}
		if n == ChunkSize || final && n > 0 {
			ev, err := event.New(event.KindOutputChunk, event.AuthorExecutor, event.OutputChunk{CallID: o.call, N: o.sent + len(batch)})
			if err != nil {
				return err
			}
			ev.Epoch, ev.Raw = o.epoch, buf[:n]
			batch = append(batch, ev)
		}
		if n < ChunkSize || len(batch) == chunkBatch {
			if len(batch) > 0 {
				if err := o.e.append(o.sid, batch...); err != nil {
					return err
				}
				o.off += int64(len(batch)-1)*ChunkSize + int64(len(batch[len(batch)-1].Raw))
				o.sent += len(batch)
				batch = batch[:0]
			}
			if n < ChunkSize {
				return nil
			}
		}
	}
}

// append appends evs to the log, and tries again after a backoff until the log takes them or the
// executor closes. A refusal no retry can change (a session or call the log does not hold, an
// event it does not take) is returned at once.
func (e *Executor) append(sid uuid.UUID, evs ...event.Event) error {
	wait := retryFirst
	for {
		_, err := e.cfg.Log.AppendResult(e.ctx, sid, evs...)
		if err == nil {
			return nil
		}
		if e.ctx.Err() != nil {
			return e.ctx.Err()
		}
		if errors.Is(err, sessionlog.ErrNoSession) || errors.Is(err, sessionlog.ErrNotPlanned) || errors.Is(err, sessionlog.ErrWriter) {
			return err
		}
		e.cfg.Logf("executor: append %d events of session %s, again in %s: %v", len(evs), sid, wait, err)
		select {
		case <-e.ctx.Done():
			return e.ctx.Err()
		case <-time.After(wait):
		}
		wait = min(2*wait, retryLast)
	}
}

// finish appends the remaining output and the result. It retains the call's record
// only if it still names processes that need to be stopped.
func (o *output) finish(rec *toolwrap.Record) error {
	if rec.Published {
		return o.awaitRetained(rec)
	}
	if err := o.pump(true); err != nil {
		return err
	}
	text, err := o.text()
	if err != nil {
		return err
	}
	status, note := ending(rec)
	if errors.Is(o.unreadable, errFollowerPanic) {
		status = event.StatusError
	}
	result := event.ToolResult{
		CallID:   o.call,
		Status:   status,
		Result:   event.CallToolResult{Content: []event.Content{{Type: "text", Text: text}}, IsError: status != event.StatusOK},
		ExitCode: rec.ExitCode,
		RunNS:    rec.RunNS,
	}
	if note != "" {
		result.Result.Content = append(result.Result.Content, event.Content{Type: "text", Text: note})
	}
	if rec.OutputIncomplete {
		result.Result.Content = append(result.Result.Content, event.Content{Type: "text",
			Text: "Tool output is incomplete: the executor stopped reading the output pipe before the end."})
	}
	if o.e.namespaceNotice != "" {
		o.e.noticeOnce.Do(func() {
			result.Result.Content = append(result.Result.Content, event.Content{Type: "text", Text: o.e.namespaceNotice})
		})
	}
	if len(rec.Background) != 0 {
		var list strings.Builder
		fmt.Fprintf(&list, "%d detached processes were still running at normal exit. They stop when the session closes. PIDs are local to this call:", len(rec.Background))
		for _, p := range rec.Background {
			fmt.Fprintf(&list, "\n%d %q", p.PID, strings.ToValidUTF8(p.Command, "�"))
		}
		result.Result.Content = append(result.Result.Content, event.Content{Type: "text", Text: list.String()})
	}
	if o.unreadable != nil {
		lost := "none of it is in the log"
		if o.sent > 0 {
			lost = fmt.Sprintf("output chunks 0 to %d hold what it read before", o.sent-1)
		}
		result.Result.Content = append(result.Result.Content, event.Content{Type: "text",
			Text: fmt.Sprintf("the executor could not read the rest of the output (%v); %s", o.unreadable, lost)})
	}
	if o.sent > 0 {
		result.OutputRef = &event.OutputRef{From: 0, To: o.sent}
	}
	ev, err := event.New(event.KindToolResult, event.AuthorExecutor, result)
	if err != nil {
		return err
	}
	ev.Epoch = rec.Epoch
	if err := o.e.append(o.sid, ev); err != nil {
		return err
	}
	s := o.e.lockFollowerSession(o.sid)
	if s == nil {
		return o.e.ctx.Err()
	}
	if rec.Namespace && len(rec.Background) != 0 && toolwrap.Alive(rec.Supervisor, rec.SupervisorStart) {
		rec.Published = true
		err := toolwrap.WriteRecord(recordPath(o.e.cfg.Dir, o.sid, o.call), rec)
		if err == nil {
			for _, path := range []string{rec.Output, stdinPath(o.e.cfg.Dir, o.sid, o.call), logPath(o.e.cfg.Dir, o.sid, o.call)} {
				_ = toolwrap.RemoveFile(path)
			}
		}
		s.unlock()
		if err != nil {
			return err
		}
		return o.awaitRetained(rec)
	}
	defer s.unlock()
	// Toolwrap writes its own failures only to its stderr log, which goes with the call's files.
	if failures, err := os.ReadFile(logPath(o.e.cfg.Dir, o.sid, o.call)); err == nil && len(bytes.TrimSpace(failures)) > 0 {
		o.e.cfg.Logf("executor: toolwrap of %s/%s wrote: %s", o.sid, o.call, bytes.TrimSpace(failures))
	}
	if len(rec.GroupRemaining) != 0 {
		current, err := toolwrap.ReadRecord(recordPath(o.e.cfg.Dir, o.sid, o.call))
		if err != nil || (current != nil && len(current.GroupRemaining) != 0) {
			return nil
		}
	}
	o.e.removeCall(o.sid, o.call, rec.Output)
	return nil
}

func (o *output) awaitRetained(rec *toolwrap.Record) error {
	tick := time.NewTicker(time.Second)
	defer tick.Stop()
	for toolwrap.Alive(rec.Supervisor, rec.SupervisorStart) {
		select {
		case <-o.e.ctx.Done():
			return o.e.ctx.Err()
		case <-tick.C:
		}
	}
	s := o.e.lockFollowerSession(o.sid)
	if s == nil {
		return o.e.ctx.Err()
	}
	defer s.unlock()
	o.e.removeCall(o.sid, o.call, rec.Output)
	return nil
}

// text is the output as the model reads it: all of it up to 2*HeadTail bytes, else its first and
// last HeadTail bytes, each cut at a whole character, around a line that says how much was left
// out. The result's event holds it to the text rule (event.New).
func (o *output) text() (string, error) {
	total := o.off
	if total == 0 || o.unreadable != nil {
		return "", nil
	}
	if total <= 2*HeadTail {
		all := make([]byte, total)
		if _, err := o.file.ReadAt(all, 0); err != nil && !errors.Is(err, io.EOF) {
			return "", err
		}
		return string(all), nil
	}
	head := make([]byte, HeadTail)
	if _, err := o.file.ReadAt(head, 0); err != nil {
		return "", err
	}
	tail := make([]byte, HeadTail)
	if _, err := o.file.ReadAt(tail, total-HeadTail); err != nil && !errors.Is(err, io.EOF) {
		return "", err
	}
	for i := len(head) - 1; i >= 0 && i >= len(head)-utf8.UTFMax; i-- {
		if utf8.RuneStart(head[i]) {
			if !utf8.FullRune(head[i:]) {
				head = head[:i]
			}
			break
		}
	}
	for i := range min(utf8.UTFMax, len(tail)) {
		if utf8.RuneStart(tail[i]) {
			tail = tail[i:]
			break
		}
	}
	left := total - int64(len(head)) - int64(len(tail))
	return fmt.Sprintf("%s\n[%d bytes of output left out here; the whole output is in output chunks 0 to %d]\n%s",
		head, left, o.sent-1, tail), nil
}

// ending is the result status of an exited call and, for any status but ok, the line that tells
// the model why. A call whose tool never ran is StatusNotStarted, which readers match on; its line
// is for the model alone.
func ending(rec *toolwrap.Record) (event.ResultStatus, string) {
	if len(rec.GroupRemaining) != 0 {
		pids := make([]int, 0, len(rec.GroupRemaining))
		for _, member := range rec.GroupRemaining {
			pids = append(pids, member.PID)
		}
		return event.StatusError, fmt.Sprintf("the tool exited, but the executor could not stop these processes: %v", pids)
	}
	switch rec.Ended {
	case toolwrap.EndedCancelled:
		return event.StatusCancelled, "cancelled"
	case toolwrap.EndedTimeout:
		return event.StatusTimeout, "timed out"
	case toolwrap.EndedLost:
		if rec.ExitCode != nil {
			return event.StatusError, "the tool exited, but the executor could not confirm that its process group stopped"
		}
		return event.StatusError, "the tool's supervisor ended before it recorded how the tool ended, so the exit status is unknown"
	case toolwrap.EndedNotStarted:
		return event.StatusNotStarted, "the tool did not run: its executor ended before it released the tool"
	}
	switch {
	case rec.ExitCode == nil:
		return event.StatusError, "the exit status is unknown"
	case rec.Signal != "":
		return event.StatusError, fmt.Sprintf("killed by %s", rec.Signal)
	case *rec.ExitCode != 0:
		return event.StatusError, fmt.Sprintf("exit status %d", *rec.ExitCode)
	}
	return event.StatusOK, ""
}
