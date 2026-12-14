package claudebridge

import (
	"bufio"
	"bytes"
	"errors"
	"io"
	"os"
	"sync"
	"syscall"

	"golang.org/x/sys/unix"
)

// claudeOutput reads Claude Code's pipe and tells the loop when everything already written has
// been handed over. A ready channel send alone cannot establish this: bytes may still be in the
// pipe, bufio's buffer, or a ReadBytes assembling a line.
//
// parked means the reader reached an empty pipe after handing over every byte it read. Before
// each read it clears parked under mu, then reads without the lock. With mu held, unread can
// therefore check the pipe without racing a read that moves bytes into the reader's buffers.
// No lock is held while waiting for I/O or handing over a line.
type claudeOutput struct {
	raw     syscall.RawConn
	settled chan struct{}
	// queued answers how many bytes the pipe's buffer holds. It is a field so that a test can make
	// the probe fail without depending on how any kernel answers FIONREAD.
	queued func(fd int) (int, error)
	lines  *nativeLines

	mu            sync.Mutex
	parked, ended bool
	failure       error
	// held counts bytes read but not yet handed over, including partial lines and whitespace.
	// Only the reader goroutine uses it.
	held int
	// tryReadFunc is tryRead bound to r once, so that a Read allocates no callback. Read passes
	// its buffer to tryRead, and tryRead its result back, through readBuf, readN and readErr.
	// Only the reader goroutine uses them, and Read leaves them zero.
	tryReadFunc func(fd uintptr) bool
	readBuf     []byte
	readN       int
	readErr     error
	// probeFunc is probe bound to r once, so that an unread allocates no callback. probe passes
	// queued's answer back to unread through probeN and probeErr. mu guards them: only unread
	// uses them, with mu held while Control runs probe on its goroutine.
	probeFunc func(fd uintptr)
	probeN    int
	probeErr  error
}

// newClaudeOutput reads file; wrap, where set, wraps the raw connection it reads through
// (Config.pipeRead).
func newClaudeOutput(file *os.File, wrap func(syscall.RawConn) syscall.RawConn) (*claudeOutput, error) {
	raw, err := file.SyscallConn()
	if err != nil {
		return nil, err
	}
	if wrap != nil {
		raw = wrap(raw)
	}
	r := &claudeOutput{raw: raw, settled: make(chan struct{}, 1), queued: pipeBytes, lines: &nativeLines{}}
	r.tryReadFunc = r.tryRead
	r.probeFunc = r.probe
	return r, nil
}

// pipeBytes answers how many bytes the pipe fd's buffer holds.
func pipeBytes(fd int) (int, error) {
	return unix.IoctlGetInt(fd, fionread)
}

func (r *claudeOutput) Read(p []byte) (int, error) {
	if err := r.lines.reserve(len(p)); err != nil {
		return 0, err
	}
	r.readBuf = p
	err := r.raw.Read(r.tryReadFunc)
	n, readErr := r.readN, r.readErr
	r.readBuf, r.readN, r.readErr = nil, 0, nil
	r.lines.confirm(len(p) - max(n, 0))
	if err != nil {
		return 0, err
	}
	if n < 0 {
		n = 0
	}
	if n == 0 && readErr == nil {
		readErr = io.EOF
	}
	return n, readErr
}

// tryRead is Read's RawConn callback. It reads into readBuf without blocking and returns false
// on an empty pipe, so that RawConn waits for the pipe to become readable and calls it again.
func (r *claudeOutput) tryRead(fd uintptr) bool {
	r.mu.Lock()
	r.parked = false
	r.mu.Unlock()
	// os.Pipe registers this descriptor with Go's poller in nonblocking mode. RawConn
	// waits outside this callback when the read would block, just as os.File.Read does.
	for {
		r.readN, r.readErr = syscall.Read(int(fd), r.readBuf)
		if !errors.Is(r.readErr, syscall.EINTR) {
			break
		}
	}
	if errors.Is(r.readErr, syscall.EAGAIN) {
		r.mu.Lock()
		r.parked = r.held == 0
		r.mu.Unlock()
		// Wake a deferred stop even when this read produced no line (for example after
		// blank lines). A stale wake is harmless: the loop checks the current state.
		select {
		case r.settled <- struct{}{}:
		default:
		}
		return false
	}
	if r.readN > 0 {
		r.held += r.readN
	}
	return true
}

// read preserves whole native lines. Its one fixed buffer and every in-memory pending line share
// the output budget; a partial or pending line that does not fit is spooled instead.
func (r *claudeOutput) read(line func(*nativeLine) bool, end func()) {
	defer end()
	var failure error
	defer func() {
		r.mu.Lock()
		r.ended = true
		r.failure = failure
		r.mu.Unlock()
	}()
	reader := bufio.NewReaderSize(r, nativeReadBuffer)
	var pending *nativeLine
	defer func() {
		if pending != nil {
			pending.close()
		}
	}()
	for {
		raw, err := reader.ReadSlice('\n')
		if pending == nil && !errors.Is(err, bufio.ErrBufferFull) {
			trimmed := bytes.TrimSpace(raw)
			if len(trimmed) > 0 {
				pending = r.lines.keep(trimmed, len(raw))
			} else {
				r.lines.confirm(len(raw))
				r.held -= len(raw)
				if err != nil {
					if !errors.Is(err, io.EOF) {
						failure = err
					}
					return
				}
				continue
			}
		}
		if pending == nil {
			pending, failure = r.lines.spool()
			if failure != nil {
				return
			}
		}
		if pending.file != nil && len(raw) > 0 {
			offset := pending.size
			n, writeErr := pending.file.Write(raw)
			pending.size += int64(n)
			if writeErr != nil || n != len(raw) {
				failure = writeErr
				if failure == nil {
					failure = io.ErrShortWrite
				}
				return
			}
			part := &nativeLine{owner: r.lines, file: pending.file, offset: offset, size: int64(n), partial: true, charged: n}
			if !line(part) {
				part.close()
				return
			}
		}
		r.held -= len(raw)
		if !errors.Is(err, bufio.ErrBufferFull) {
			held := pending
			pending = nil
			if !line(held) {
				held.close()
				return
			}
		}
		if err != nil && !errors.Is(err, bufio.ErrBufferFull) {
			if !errors.Is(err, io.EOF) {
				failure = err
			}
			return
		}
	}
}

// unread reports whether output may still be unread. A false answer is linearized at the
// kernel's empty-pipe check: every earlier byte has reached the loop; a later write races the
// interrupt as it does for a non-deferred stop. A probe error never authorizes an interrupt.
func (r *claudeOutput) unread() (bool, error) {
	r.mu.Lock()
	defer r.mu.Unlock()
	if r.ended {
		return r.failure != nil, r.failure
	}
	if !r.parked {
		return true, nil
	}
	if err := r.raw.Control(r.probeFunc); err != nil {
		return true, err
	}
	return r.probeN != 0 || r.probeErr != nil, r.probeErr
}

// probe is unread's RawConn callback. It stores queued's answer for fd in probeN and probeErr.
func (r *claudeOutput) probe(fd uintptr) {
	r.probeN, r.probeErr = r.queued(int(fd))
}
