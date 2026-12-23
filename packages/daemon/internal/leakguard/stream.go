package leakguard

import (
	"context"
	"errors"
	"io"
	"os"
	"sync/atomic"
	"syscall"
	"time"

	"golang.org/x/sys/unix"

	"github.com/sjawhar/legion/daemon/internal/procgroup"
)

func (g *Guard) readOutput(ctx context.Context, c child, read func(io.Reader) error) (int, error) {
	cmd, killed := g.command(ctx, c)
	cmd.Stderr = c.stderr
	out, in, err := os.Pipe()
	if err != nil {
		return 0, err
	}
	defer out.Close()
	cmd.Stdout = in
	started := time.Now()
	err = cmd.Start()
	_ = in.Close()
	if err != nil {
		return 0, err
	}
	left := joined(ctx, cmd.Process.Pid)
	waited := make(chan struct{})
	var waitErr error
	go func() {
		waitErr = cmd.Wait()
		left()
		close(waited)
	}()
	reader, stop := newPipeReader(ctx, out)
	finished := make(chan struct{})
	go reader.endAfterExit(waited, finished, func() time.Duration {
		return readEndDelay(waitErr, g.exitDelay())
	})
	readErr := read(reader)
	close(finished)
	stop()
	_ = out.Close()
	<-waited
	progressed(ctx)
	if g.onWait != nil {
		g.onWait(c.argv, waitErr)
	}
	switch {
	case stalledFor(readErr) > 0:
		return 0, readErr
	case killed(), readErr != nil && ctx.Err() != nil:
		return 0, stopped(ctx, c, started)
	case readErr != nil:
		return 0, readErr
	}
	if err := procgroup.Err(waitErr); err != nil {
		return 0, err
	}
	return cmd.ProcessState.ExitCode(), nil
}

func newPipeReader(ctx context.Context, file *os.File) (*pipeReader, func() bool) {
	return &pipeReader{ctx: ctx, file: file}, context.AfterFunc(ctx, func() { _ = file.SetReadDeadline(time.Now()) })
}

func readEndDelay(waitErr error, exitDelay time.Duration) time.Duration {
	if waitErr != nil {
		return 0
	}
	return exitDelay
}

var errShortPipe = errors.New("the pipe held fewer bytes than it counted after the child exited")

type pipeReader struct {
	ctx     context.Context
	file    *os.File
	exited  atomic.Bool
	counted bool
	left    int
}

// Read is one read of the pipe (pipeReader.read), which under a watch (watchProgress) is progress
// where it read any byte.
func (r *pipeReader) Read(p []byte) (int, error) {
	n, err := r.read(p)
	if n > 0 {
		progressed(r.ctx)
	}
	return n, err
}

func (r *pipeReader) read(p []byte) (int, error) {
	if !r.exited.Load() {
		n, err := r.file.Read(p)
		if !errors.Is(err, os.ErrDeadlineExceeded) || r.ctx.Err() != nil || !r.exited.Load() {
			return n, err
		}
	}
	return r.drain(p)
}

func (r *pipeReader) drain(p []byte) (int, error) {
	raw, err := r.file.SyscallConn()
	if err != nil {
		return 0, err
	}
	if !r.counted {
		var countErr error
		if err := raw.Control(func(fd uintptr) {
			r.left, countErr = unix.IoctlGetInt(int(fd), fionread)
		}); err != nil {
			return 0, err
		}
		if countErr != nil {
			return 0, countErr
		}
		r.counted = true
	}
	for {
		if r.ctx.Err() != nil {
			return 0, os.ErrDeadlineExceeded
		}
		if r.left <= 0 {
			return 0, io.EOF
		}
		if err := r.file.SetReadDeadline(time.Time{}); err != nil {
			return 0, err
		}
		buf := p[:min(len(p), r.left)]
		var n int
		var readErr error
		err := raw.Read(func(fd uintptr) bool {
			n, readErr = syscall.Read(int(fd), buf)
			return true
		})
		switch {
		case errors.Is(err, os.ErrDeadlineExceeded), errors.Is(readErr, syscall.EINTR):
			continue
		case err != nil:
			return 0, err
		case errors.Is(readErr, syscall.EAGAIN), readErr == nil && n == 0:
			return 0, errShortPipe
		case readErr != nil:
			return 0, readErr
		}
		r.left -= n
		return n, nil
	}
}

func (r *pipeReader) endAfterExit(waited, finished <-chan struct{}, delay func() time.Duration) {
	select {
	case <-finished:
		return
	case <-waited:
	}
	timer := time.NewTimer(delay())
	defer timer.Stop()
	select {
	case <-finished:
	case <-timer.C:
		r.exited.Store(true)
		_ = r.file.SetReadDeadline(time.Now())
	}
}
