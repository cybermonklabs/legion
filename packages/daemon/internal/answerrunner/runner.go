package answerrunner

import (
	"bytes"
	"context"
	"encoding/gob"
	"errors"
	"fmt"
	"io"
	"net"
	"os"
	"os/exec"
	"path/filepath"
	"slices"
	"sync"
	"syscall"
	"time"

	"github.com/sjawhar/legion/daemon/internal/procgroup"
	"github.com/sjawhar/legion/daemon/internal/subreaper"
)

// handshakeTimeout bounds the first frame of a connection that has not asked to run a command yet.
const handshakeTimeout = 5 * time.Second

// Serve listens on socket until ctx ends, then closes all connections and waits for their command
// groups. It holds its direct children in subreaper.Guard so their waits keep their own statuses.
func Serve(ctx context.Context, socket string, logf func(string, ...any), options ...Option) error {
	guard := subreaper.NewGuard()
	stopReaping, err := guard.Serve(logf)
	if err != nil {
		return err
	}
	defer stopReaping()
	listener, err := listen(socket)
	if err != nil {
		return err
	}
	defer listener.Close()
	serving, cancel := context.WithCancel(ctx)
	var connections sync.WaitGroup
	defer func() { cancel(); connections.Wait() }()
	watch := newMemoryWatch(logf)
	for _, option := range options {
		option(watch)
	}
	connections.Go(func() { watch.run(serving) })
	socketDir := filepath.Dir(socket)
	stopListening := context.AfterFunc(serving, func() { _ = listener.Close() })
	defer stopListening()
	for {
		conn, err := listener.AcceptUnix()
		if err != nil {
			if serving.Err() != nil {
				return nil
			}
			return err
		}
		connections.Go(func() { serveCommand(serving, conn, guard.Starter(), socketDir, watch) })
	}
}

// listen replaces a stale socket but leaves any other file at socket alone. Only the sidecar's
// own user can connect to the socket, which must live in a directory both containers can read.
func listen(socket string) (*net.UnixListener, error) {
	if !filepath.IsAbs(socket) {
		return nil, fmt.Errorf("socket %q is not an absolute path", socket)
	}
	if info, err := os.Lstat(socket); err == nil {
		if info.Mode()&os.ModeSocket == 0 {
			return nil, fmt.Errorf("%s is not a socket", socket)
		}
		if err := os.Remove(socket); err != nil {
			return nil, err
		}
	} else if !errors.Is(err, os.ErrNotExist) {
		return nil, err
	}
	// The runner is a dedicated process starting its only listener. Block other users at bind,
	// then restore the inherited mask before any command can start.
	mask := syscall.Umask(0o177)
	listener, err := net.ListenUnix("unix", &net.UnixAddr{Name: socket, Net: "unix"})
	syscall.Umask(mask)
	if err != nil {
		return nil, err
	}
	if err := os.Chmod(socket, 0o600); err != nil {
		_ = listener.Close()
		return nil, err
	}
	return listener, nil
}

// serveCommand answers a ping or starts one command and reports its reaped child after output.
// A stop request ends only that command; a disconnect stops it without promising delivery.
func serveCommand(parent context.Context, conn *net.UnixConn, start procgroup.Starter, socketDir string, watch *memoryWatch) {
	defer conn.Close()
	stopClosing := context.AfterFunc(parent, func() { _ = conn.Close() })
	defer stopClosing()
	_ = conn.SetDeadline(time.Now().Add(handshakeTimeout))
	kind, body, err := readFrame(conn, maxInvocation, nil)
	if err != nil {
		return
	}
	frames := &frameWriter{out: conn}
	if kind == framePing && len(body) == 0 {
		_ = frames.send(framePong, nil)
		return
	}
	if kind != frameRun {
		return
	}
	_ = conn.SetDeadline(time.Time{})
	fail := func(err error) {
		_, _ = frames.stream(frameStderr, fmt.Appendf(nil, "answer runner: %v\n", err))
	}
	var req invocation
	if err := gob.NewDecoder(bytes.NewReader(body)).Decode(&req); err != nil {
		fail(err)
		return
	}
	if req.ID == (invocationID{}) || len(req.Argv) == 0 || !filepath.IsAbs(req.Argv[0]) || !filepath.IsAbs(req.Dir) {
		fail(fmt.Errorf("the command needs an invocation ID, absolute executable path and working directory"))
		return
	}
	// Only an answer's own working directory (the engine's engine/work/answer-*) gets a tmp/ of
	// its own and is removed at the end. Any other command, such as the engine's version read or
	// a readiness relay run from /, keeps the environment and directory it asked for: making and
	// chmodding <dir>/tmp there would change a directory the runner does not own, /tmp itself
	// for a command run from /.
	work := openAnswerWork(socketDir, req.Dir)
	env := req.Env
	if work != nil {
		defer syscall.Close(work.engine)
		tmp, err := commandTempDir(req.Dir)
		if err != nil {
			fail(err)
			return
		}
		// os/exec keeps the last value for each name, so the request cannot override TMPDIR.
		env = append(slices.Clip(env), "TMPDIR="+tmp)
	}
	if env == nil {
		env = []string{} // exec must not inherit the runner's environment.
	}
	stdin, feed, err := os.Pipe()
	if err != nil {
		fail(err)
		return
	}
	defer feed.Close()
	ctx, cancel := context.WithCancel(parent)
	defer cancel()
	cmd := exec.CommandContext(ctx, req.Argv[0], req.Argv[1:]...)
	cmd.Dir, cmd.Env = req.Dir, env
	cmd.Stdin = stdin
	cmd.Stdout, cmd.Stderr = output{frames, frameStdout}, output{frames, frameStderr}
	stopped := procgroup.Configure(cmd)
	// The exec copier goroutines must not get stdout or stderr ahead of frameStarted.
	frames.mu.Lock()
	done, err := start(cmd)
	_ = stdin.Close()
	if err != nil {
		frames.mu.Unlock()
		fail(err)
		return
	}
	defer done()
	ticks, identityErr := processStartTicks(cmd.Process.Pid)
	child := childIdentity{ID: req.ID, PID: uint32(cmd.Process.Pid), StartTicks: ticks}
	if identityErr == nil {
		identityErr = frames.sendLocked(frameStarted, child.appendTo(nil))
	}
	frames.mu.Unlock()
	if identityErr != nil {
		cancel()
		watch.logf("could not report answer child identity: %v", identityErr)
	}
	untrack := watch.track(cmd.Process)
	input := make(chan []byte, 1)
	var streams sync.WaitGroup
	streams.Go(func() {
		defer cancel()
		defer close(input)
		readStdin(conn, input, req.ID, cancel)
	})
	streams.Go(func() { feedStdin(feed, frames, input) })
	defer func() { _ = conn.Close(); _ = feed.Close(); streams.Wait() }()
	_ = cmd.Wait()
	groupEnded := work == nil || waitForGroup(cmd, stopped())
	untrack()
	if work != nil {
		if !groupEnded {
			watch.logf("keep working directory %s: command group %d is still present", req.Dir, cmd.Process.Pid)
		} else if err := work.remove(); err != nil {
			watch.logf("remove working directory %s: %v", req.Dir, err)
		}
	}
	if status := procgroup.ExitStatus(cmd.ProcessState); identityErr == nil && status >= 0 && status <= 255 {
		_ = frames.send(frameExit, encodeExit(child, byte(status)))
	}
}

// readStdin detects a disconnect or an explicit stop even when feedStdin is blocked or stdin
// has already closed. Only the invocation on this connection can be stopped here.
func readStdin(conn io.Reader, input chan<- []byte, id invocationID, cancel context.CancelFunc) {
	eof := false
	for {
		kind, body, err := readFrame(conn, streamChunk, nil)
		if err != nil {
			return
		}
		if kind == frameStop && bytes.Equal(body, id[:]) {
			cancel()
			continue
		}
		if kind != frameStdin || eof {
			return
		}
		eof = len(body) == 0
		select {
		case input <- body:
		default:
			return
		}
	}
}

// feedStdin writes the pending frame before acknowledging it. A child can close its stdin early;
// later input is discarded in that case, but its output and status still belong to the relay.
func feedStdin(pipe *os.File, frames *frameWriter, input <-chan []byte) {
	for body := range input {
		if len(body) == 0 {
			_ = pipe.Close()
			return
		}
		_, _ = pipe.Write(body)
		if err := frames.send(frameStdinAck, nil); err != nil {
			return
		}
	}
}
