package executor

import (
	"bytes"
	"errors"
	"fmt"
	"io"
	"io/fs"
	"os"
	"syscall"
	"time"
	"unicode/utf8"

	"github.com/google/uuid"

	"github.com/cybermonklabs/legion/packages/daemon/internal/agentsession/event"
	"github.com/cybermonklabs/legion/packages/daemon/internal/agentsession/sessionlog"
	"github.com/cybermonklabs/legion/packages/daemon/internal/agentsession/toolwrap"
)

const (
	// ChunkSize is the size of each output chunk but a call's last: the log holds a call's exact
	// output as chunks 0..n, and chunk k starts at byte k*ChunkSize.
	ChunkSize = 64 << 10
	// HeadTail is how much of the start and of the end of a call's output the model sees as text
	// when the output is longer than twice it.
	HeadTail   = 16 << 10
	chunkBatch = 16
	retryFirst = 100 * time.Millisecond
	retryLast  = 5 * time.Second
)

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
		if err := e.followCall(sid, call, exited); err != nil && e.ctx.Err() == nil {
			e.cfg.Logf("executor: follow %s/%s: %v", sid, call, err)
		}
	}()
}

func (e *Executor) followCall(sid uuid.UUID, call string, exited <-chan struct{}) error {
	path := recordPath(e.cfg.Dir, sid, call)
	out := &output{e: e, sid: sid, call: call}
	defer out.close()
	tick := time.NewTicker(e.cfg.Poll)
	defer tick.Stop()
	for {
		rec, err := toolwrap.ReadRecord(path)
		if err != nil && !errors.Is(err, syscall.ENOTDIR) && !errors.Is(err, syscall.EISDIR) {
			return err
		}
		if rec == nil {
			e.mu.Lock()
			removed := e.watching[callKey{sid, call}]
			e.mu.Unlock()
			if removed {
				return nil
			}
			return e.lose(fmt.Sprintf("record of call %s/%s is missing", sid, call))
		}
		out.path = rec.Output
		out.epoch = rec.Epoch
		if rec.State == toolwrap.StateExited {
			return out.finish(rec)
		}
		if err := out.pump(false); err != nil {
			return err
		}
		supervised := toolwrap.Alive(rec.Supervisor, rec.SupervisorStart)
		if !supervised && !toolwrap.Alive(rec.PID, rec.Start) {
			s := e.session(sid)
			err := e.markLost(sid, call)
			s.mu.Unlock()
			if err != nil {
				return err
			}
			continue
		}
		if !supervised && rec.State == toolwrap.StateRunning && !rec.DeadlineAt.IsZero() && !time.Now().Before(rec.DeadlineAt) {
			if err := e.endPastDeadline(sid, call); err != nil {
				return err
			}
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

func (e *Executor) endPastDeadline(sid uuid.UUID, call string) error {
	s := e.session(sid)
	defer s.mu.Unlock()
	path := recordPath(e.cfg.Dir, sid, call)
	rec, err := toolwrap.ReadRecord(path)
	if err != nil || rec == nil || rec.State != toolwrap.StateRunning || toolwrap.Alive(rec.Supervisor, rec.SupervisorStart) {
		return err
	}
	if start, ok := toolwrap.StartTime(rec.PID); !ok || start == rec.Start {
		toolwrap.StopGroup(rec.PGID, e.cfg.Grace, toolwrap.KillBound)
	}
	rec.State, rec.Ended = toolwrap.StateExited, toolwrap.EndedTimeout
	return toolwrap.WriteRecord(path, rec)
}

type output struct {
	e     *Executor
	sid   uuid.UUID
	call  string
	epoch int64
	path  string
	file  *os.File
	off   int64
	sent  int
	bufs  [chunkBatch][]byte
}

func (o *output) close() {
	if o.file != nil {
		_ = o.file.Close()
	}
}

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

func (o *output) pump(final bool) error {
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

func (o *output) finish(rec *toolwrap.Record) error {
	if err := o.pump(true); err != nil {
		return err
	}
	text, err := o.text()
	if err != nil {
		return err
	}
	status, note := ending(rec)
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
	s := o.e.session(o.sid)
	defer s.mu.Unlock()
	if failures, err := os.ReadFile(logPath(o.e.cfg.Dir, o.sid, o.call)); err == nil && len(bytes.TrimSpace(failures)) > 0 {
		o.e.cfg.Logf("executor: toolwrap of %s/%s wrote: %s", o.sid, o.call, bytes.TrimSpace(failures))
	}
	o.e.removeCall(o.sid, o.call, rec.Output)
	return nil
}

func (o *output) text() (string, error) {
	total := o.off
	if total == 0 {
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

func ending(rec *toolwrap.Record) (event.ResultStatus, string) {
	switch rec.Ended {
	case toolwrap.EndedCancelled:
		return event.StatusCancelled, "cancelled"
	case toolwrap.EndedTimeout:
		return event.StatusTimeout, "timed out"
	case toolwrap.EndedLost:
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
