package main

import (
	"context"
	"fmt"
	"io"
	"os"
	"os/exec"
	"time"
)

type codexRoleInput struct {
	pipe   *os.File
	done   chan struct{}
	cancel context.CancelFunc
}

func startCodexLifecycle(ctx context.Context, env []string, dir, bun, entry, codex string) (io.WriteCloser, error) {
	ctx, cancel := context.WithCancel(ctx)
	cmd := exec.CommandContext(ctx, bun, entry, "lifecycle", codex)
	cmd.Env, cmd.Dir = env, dir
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
	if err := cmd.Start(); err != nil {
		_ = pipe.Close()
		cancel()
		return nil, err
	}
	done := make(chan struct{})
	go func() {
		_ = cmd.Wait()
		close(done)
	}()
	return &codexRoleInput{pipe, done, cancel}, nil
}

func (input *codexRoleInput) Write(data []byte) (int, error) {
	if err := input.pipe.SetWriteDeadline(time.Now().Add(2 * time.Second)); err != nil {
		return 0, err
	}
	return input.pipe.Write(data)
}

func (input *codexRoleInput) Close() error {
	err := input.pipe.Close()
	defer input.cancel()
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
