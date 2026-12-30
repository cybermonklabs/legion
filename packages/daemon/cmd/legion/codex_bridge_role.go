package main

import (
	"context"
	"fmt"
	"io"
	"os"
	"os/exec"
	"time"

	"github.com/sjawhar/legion/daemon/internal/runtime"
)

const codexLifecycleReceiptTimeout = 30 * time.Second

type codexRoleInput struct {
	pipe   *os.File
	output *os.File
	done   chan struct{}
	cancel context.CancelFunc
	// receiptTimeout bounds the wait for each receipt. startCodexLifecycle sets
	// it to codexLifecycleReceiptTimeout; a test may shorten it after startup.
	receiptTimeout time.Duration
	// sawReceiptDue, when set, is told the deadline of each receipt wait just
	// before the output pipe's read deadline is set to it. A test sets it to
	// observe the deadline each caller, Write included, derives from
	// receiptTimeout.
	sawReceiptDue func(due time.Time)
}

func startCodexLifecycle(ctx context.Context, env []string, dir, bun, entry, codex string, stderr io.Writer) (io.WriteCloser, error) {
	ctx, cancel := context.WithCancel(ctx)
	cmd := exec.CommandContext(ctx, bun, runtime.CodexRoleArgs(entry, "lifecycle", codex)...)
	cmd.Env, cmd.Dir, cmd.Stderr = env, dir, stderr
	in, err := cmd.StdinPipe()
	if err != nil {
		cancel()
		return nil, err
	}
	pipe, ok := in.(*os.File)
	if !ok {
		_ = in.Close()
		cancel()
		return nil, fmt.Errorf("the Codex role lifecycle stdin does not support write deadlines")
	}
	output, childOutput, err := os.Pipe()
	if err != nil {
		_ = pipe.Close()
		cancel()
		return nil, err
	}
	cmd.Stdout = childOutput
	err = cmd.Start()
	_ = childOutput.Close()
	if err != nil {
		_ = pipe.Close()
		_ = output.Close()
		cancel()
		return nil, err
	}
	done := make(chan struct{})
	go func() {
		_ = cmd.Wait()
		close(done)
	}()
	input := &codexRoleInput{pipe: pipe, output: output, done: done, cancel: cancel, receiptTimeout: codexLifecycleReceiptTimeout}
	if err := input.awaitReceipt("ready", time.Now().Add(input.receiptTimeout)); err != nil {
		_ = input.Close()
		return nil, err
	}
	return input, nil
}

func (input *codexRoleInput) Write(data []byte) (int, error) {
	start := time.Now()
	if err := input.pipe.SetWriteDeadline(start.Add(2 * time.Second)); err != nil {
		return 0, err
	}
	n, err := input.pipe.Write(data)
	if err != nil {
		return n, err
	}
	return n, input.awaitReceipt("handled", start.Add(input.receiptTimeout))
}

func (input *codexRoleInput) awaitReceipt(want string, due time.Time) error {
	if input.sawReceiptDue != nil {
		input.sawReceiptDue(due)
	}
	if err := input.output.SetReadDeadline(due); err != nil {
		return err
	}
	line := make([]byte, len(want)+1)
	if _, err := io.ReadFull(input.output, line); err != nil {
		return fmt.Errorf("read the Codex role lifecycle %s receipt: %w", want, err)
	}
	if string(line) != want+"\n" {
		return fmt.Errorf("the Codex role lifecycle returned an invalid %s receipt", want)
	}
	return nil
}

func (input *codexRoleInput) Done() <-chan struct{} { return input.done }

func (input *codexRoleInput) Close() error {
	err := input.pipe.Close()
	defer input.cancel()
	defer input.output.Close()
	timer := time.NewTimer(2 * time.Second)
	defer timer.Stop()
	select {
	case <-input.done:
	case <-timer.C:
		input.cancel()
		<-input.done
	}
	return err
}
