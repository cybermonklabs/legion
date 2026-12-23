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

type claudeOutput struct {
	raw     syscall.RawConn
	settled chan struct{}
	queued  func(fd int) (int, error)
	lines   *nativeLines

	mu            sync.Mutex
	parked, ended bool
	failure       error
	held          int
	tryReadFunc   func(fd uintptr) bool
	readBuf       []byte
	readN         int
	readErr       error
	probeFunc     func(fd uintptr)
	probeN        int
	probeErr      error
}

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

func (r *claudeOutput) tryRead(fd uintptr) bool {
	r.mu.Lock()
	r.parked = false
	r.mu.Unlock()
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

func (r *claudeOutput) probe(fd uintptr) {
	r.probeN, r.probeErr = r.queued(int(fd))
}
