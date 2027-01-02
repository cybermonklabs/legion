package answerrunner

import (
	"bytes"
	"context"
	"encoding/gob"
	"fmt"
	"io"
	"net"
	"os"
	"os/exec"
	"path/filepath"
	"time"

	"github.com/sjawhar/legion/daemon/internal/procgroup"
)

// Starter runs legion answer-relay in place of cmd's program. It changes only Path and Args,
// keeping the working directory, environment, pipes and process group the caller set on cmd.
func Starter(legion, socket string) procgroup.Starter {
	return func(cmd *exec.Cmd) (func(), error) {
		if cmd.Err != nil {
			return nil, cmd.Err
		}
		program, err := filepath.Abs(cmd.Path)
		if err != nil {
			return nil, err
		}
		cmd.Args = append([]string{legion, "answer-relay", "--socket", socket, "--", program}, cmd.Args[1:]...)
		cmd.Path = legion
		return procgroup.NoReaper(cmd)
	}
}

// Probe checks for a runner's pong. An open Unix listener alone does not prove the runner is ready.
func Probe(ctx context.Context, socket string) error {
	conn, err := (&net.Dialer{}).DialContext(ctx, "unix", socket)
	if err != nil {
		return err
	}
	defer conn.Close()
	stop := context.AfterFunc(ctx, func() { _ = conn.Close() })
	defer stop()
	if err := (&frameWriter{out: conn}).send(framePing, nil); err != nil {
		return err
	}
	kind, _, err := readFrame(conn, 0, nil)
	if err != nil {
		return err
	}
	if kind != framePong {
		return fmt.Errorf("expected a readiness reply, got frame %d", kind)
	}
	return nil
}

// Relay carries one command over socket, with the relay process's own environment and working
// directory. When ctx ends it asks the runner to stop this invocation, then awaits its exit.
// The caller exits when Relay returns, even if stdin is still open and quiet.
func Relay(ctx context.Context, socket string, argv []string, stdin io.Reader, stdout, stderr io.Writer) (int, error) {
	dir, err := os.Getwd()
	if err != nil {
		return 1, err
	}
	id, evidence, env, err := relayEvidence(os.Environ())
	if err != nil {
		return 1, err
	}
	if evidence != nil {
		defer evidence.Close()
	}
	conn, err := (&net.Dialer{Timeout: handshakeTimeout}).DialContext(ctx, "unix", socket)
	if err != nil {
		return 1, err
	}
	defer conn.Close()
	var request bytes.Buffer
	if err := gob.NewEncoder(&request).Encode(invocation{ID: id, Argv: argv, Env: env, Dir: dir}); err != nil {
		return 1, err
	}
	if request.Len() > maxInvocation {
		return 1, fmt.Errorf("command frame exceeds %d bytes", maxInvocation)
	}
	frames := &frameWriter{out: conn}
	_ = conn.SetWriteDeadline(time.Now().Add(handshakeTimeout))
	if err := frames.send(frameRun, request.Bytes()); err != nil {
		return 1, err
	}
	_ = conn.SetWriteDeadline(time.Time{})
	stop := context.AfterFunc(ctx, func() {
		_ = conn.SetDeadline(time.Now().Add(ExitWait))
		if err := frames.send(frameStop, id[:]); err != nil {
			_ = conn.Close()
		}
	})
	defer stop()
	acks := make(chan struct{}, 1)
	defer close(acks)
	go relayStdin(conn, stdin, frames, acks)
	var bodyBuffer []byte
	var started childIdentity
	for {
		kind, body, err := readFrame(conn, streamChunk, bodyBuffer)
		if err != nil {
			return 1, fmt.Errorf("runner connection closed before an exit status: %w", err)
		}
		bodyBuffer = body[:0]
		switch kind {
		case frameStdout:
			if _, err := stdout.Write(body); err != nil {
				return 1, err
			}
		case frameStderr:
			if _, err := stderr.Write(body); err != nil {
				return 1, err
			}
		case frameStarted:
			child, ok := decodeChild(body)
			if !ok || child.ID != id || started != (childIdentity{}) {
				return 1, fmt.Errorf("invalid runner child identity")
			}
			started = child
		case frameExit:
			child, code, ok := decodeExit(body)
			if !ok || child != started {
				return 1, fmt.Errorf("runner exit status does not identify the started child")
			}
			if evidence != nil {
				if _, err := evidence.Write(body); err != nil {
					return 1, fmt.Errorf("record runner exit status: %w", err)
				}
			}
			return code, nil
		case frameStdinAck:
			if len(body) == 0 {
				select {
				case acks <- struct{}{}:
					continue
				default:
				}
			}
			return 1, fmt.Errorf("invalid stdin acknowledgement frame")
		default:
			return 1, fmt.Errorf("unexpected runner frame %d", kind)
		}
	}
}

// relayStdin sends at most one data frame before waiting for an acknowledgement. Closing acks
// ends a wait for acknowledgement without treating stdin EOF as a full disconnect.
func relayStdin(conn io.Closer, stdin io.Reader, frames *frameWriter, acks <-chan struct{}) {
	var chunk [streamChunk]byte
	for {
		n, err := stdin.Read(chunk[:])
		if n > 0 {
			if err := frames.send(frameStdin, chunk[:n]); err != nil {
				return
			}
			if _, ok := <-acks; !ok {
				return
			}
		}
		if err == io.EOF {
			_ = frames.send(frameStdin, nil)
			return
		}
		if err != nil {
			_ = conn.Close()
			return
		}
	}
}
