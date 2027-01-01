package workspace

import (
	"bufio"
	"bytes"
	"context"
	"errors"
	"fmt"
	"io"
	"os/exec"
	"strings"
	"sync"
	"time"
)

type streamStarter interface {
	startStream(ctx context.Context, command Command) (*streamCommand, error)
}

type streamCommand struct {
	command Command
	child   *exec.Cmd
	stdin   io.WriteCloser
	stdout  *bufio.Reader
	stderr  *streamStderr
	stop    context.CancelFunc
	done    func()
	ended   sync.Once
	asked   bool
}

const streamStderrLimit = 64 << 10

type streamStderr struct {
	mu     sync.Mutex
	buffer bytes.Buffer
}

func (s *streamStderr) Write(p []byte) (int, error) {
	s.mu.Lock()
	defer s.mu.Unlock()
	if room := streamStderrLimit - s.buffer.Len(); room > 0 {
		s.buffer.Write(p[:min(len(p), room)])
	}
	return len(p), nil
}

func (s *streamStderr) String() string {
	s.mu.Lock()
	defer s.mu.Unlock()
	return strings.TrimSpace(s.buffer.String())
}

func (s *streamStderr) reset() {
	s.mu.Lock()
	defer s.mu.Unlock()
	s.buffer.Reset()
}

func (r execRunner) startStream(ctx context.Context, command Command) (*streamCommand, error) {
	if command.Timeout <= 0 {
		return nil, fmt.Errorf("workspace command has no timeout: %s", strings.Join(command.Argv, " "))
	}
	if r.start == nil {
		return nil, fmt.Errorf("workspace command %s has no process starter", strings.Join(command.Argv, " "))
	}
	lifetime, stop := context.WithCancel(context.WithoutCancel(ctx))
	env, err := r.env(command)
	if err != nil {
		stop()
		return nil, err
	}
	child, _, err := r.child(lifetime, command, env)
	if err != nil {
		stop()
		return nil, err
	}
	stdin, err := child.StdinPipe()
	if err != nil {
		stop()
		return nil, err
	}
	stdout, err := child.StdoutPipe()
	if err != nil {
		_ = stdin.Close()
		closeChildEnd(child.Stdin)
		stop()
		return nil, err
	}
	stderr := &streamStderr{}
	child.Stderr = stderr
	done, err := r.start(child)
	if err != nil {
		_ = stdin.Close()
		_ = stdout.Close()
		closeChildEnd(child.Stdin)
		closeChildEnd(child.Stdout)
		stop()
		return nil, err
	}
	return &streamCommand{command: command, child: child, stdin: stdin, stdout: bufio.NewReader(stdout), stderr: stderr, stop: stop, done: done}, nil
}

func closeChildEnd(end any) {
	if closer, ok := end.(io.Closer); ok {
		_ = closer.Close()
	}
}

func (c *streamCommand) exchange(ctx context.Context, request string, answer func(*bufio.Reader) error) error {
	if err := ctx.Err(); err != nil {
		c.stop()
		c.end()
		return err
	}
	if c.asked {
		c.stderr.reset()
	}
	c.asked = true
	timer := time.AfterFunc(c.command.Timeout, c.stop)
	stopOnCaller := context.AfterFunc(ctx, c.stop)
	wrote := make(chan error, 1)
	go func() {
		_, err := io.WriteString(c.stdin, request)
		wrote <- err
	}()
	err := answer(c.stdout)
	if err == nil && c.stdout.Buffered() != 0 {
		err = errors.New("Git answered more than was asked")
	}
	if err != nil {
		c.stop()
	}
	writeErr := <-wrote
	timedOut := !timer.Stop()
	stopOnCaller()
	if err == nil && writeErr == nil && !timedOut && ctx.Err() == nil {
		return nil
	}
	c.end()
	argv := strings.Join(c.command.Argv, " ")
	switch {
	case ctx.Err() != nil:
		return ctx.Err()
	case timedOut:
		return fmt.Errorf("%s did not answer within %s", argv, c.command.Timeout)
	case err == nil:
		err = writeErr
	}
	if said := c.stderr.String(); said != "" {
		return fmt.Errorf("%s: %w: %s", argv, err, said)
	}
	return fmt.Errorf("%s: %w", argv, err)
}

func (c *streamCommand) end() {
	c.ended.Do(func() {
		_ = c.stdin.Close()
		timer := time.AfterFunc(c.command.Timeout, c.stop)
		_ = c.child.Wait()
		timer.Stop()
		c.stop()
		c.done()
		if hook := exitedHook.Load(); hook != nil && c.child.ProcessState != nil {
			(*hook)(c.command, c.child.ProcessState)
		}
	})
}

func streamLine(out *bufio.Reader) (string, error) {
	line, err := out.ReadSlice('\n')
	if errors.Is(err, bufio.ErrBufferFull) {
		return "", errors.New("an answer line longer than Git writes")
	}
	if err != nil {
		return "", err
	}
	return string(line[:len(line)-1]), nil
}
