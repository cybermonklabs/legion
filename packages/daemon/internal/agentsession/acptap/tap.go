package acptap

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"os"
	"os/exec"
	"syscall"
	"time"
)

const (
	dirClientToAgent = "c2a"
	dirAgentToClient = "a2c"
	dirInjected      = "inj"
	dirExit          = "exit"
)

const stopDelay = 5 * time.Second

type Config struct {
	Log     string
	Command []string
	Injects []Inject
}

type Record struct {
	TNs   int64           `json:"t_ns"`
	Dir   string          `json:"dir"`
	Frame json.RawMessage `json:"frame,omitempty"`
	Bad   []byte          `json:"bad,omitempty"`
	Err   string          `json:"err,omitempty"`
	Exit  *int            `json:"exit,omitempty"`
}

func Run(ctx context.Context, cfg Config, clientIn io.Reader, clientOut, stderr io.Writer) (exitCode int, err error) {
	if len(cfg.Command) == 0 {
		return 1, errors.New("no agent command")
	}
	log, err := os.OpenFile(cfg.Log, os.O_WRONLY|os.O_CREATE|os.O_EXCL, 0o600)
	if err != nil {
		return 1, fmt.Errorf("create the log: %w", err)
	}
	defer log.Close()
	t := &tap{log: log, start: time.Now()}
	for _, inject := range cfg.Injects {
		t.injects = append(t.injects, &pendingInject{Inject: inject})
	}

	cmd := exec.CommandContext(ctx, cfg.Command[0], cfg.Command[1:]...)
	cmd.Stderr = stderr
	cmd.Cancel = func() error { return cmd.Process.Signal(syscall.SIGTERM) }
	cmd.WaitDelay = stopDelay
	agentIn, err := cmd.StdinPipe()
	if err != nil {
		return 1, fmt.Errorf("start %s: %w", cfg.Command[0], err)
	}
	agentOut, agentOutW, err := os.Pipe()
	if err != nil {
		return 1, fmt.Errorf("start %s: %w", cfg.Command[0], err)
	}
	defer agentOut.Close()
	cmd.Stdout = agentOutW
	err = cmd.Start()
	agentOutW.Close()
	if err != nil {
		return 1, fmt.Errorf("start %s: %w", cfg.Command[0], err)
	}

	inDone := make(chan struct{})
	go func() {
		defer close(inDone)
		t.clientToAgent(clientIn, agentIn)
	}()
	outDone := make(chan struct{})
	go func() {
		defer close(outDone)
		t.agentToClient(agentOut, clientOut)
	}()
	_ = cmd.Wait()
	if !within(outDone, stopDelay) {
		agentOut.Close()
		within(outDone, stopDelay)
	}
	release := t.holdInput(inDone)
	code := exitStatus(cmd.ProcessState)
	t.write(Record{TNs: t.now(), Dir: dirExit, Exit: &code}, true)
	release()
	return code, t.err()
}

func within(done <-chan struct{}, d time.Duration) bool {
	timer := time.NewTimer(d)
	defer timer.Stop()
	select {
	case <-done:
		return true
	case <-timer.C:
		return false
	}
}

func (t *tap) holdInput(inDone <-chan struct{}) func() {
	deadline := time.Now().Add(stopDelay)
	for {
		select {
		case <-inDone:
			return func() {}
		default:
		}
		if t.inMu.TryLock() {
			return t.inMu.Unlock
		}
		if time.Now().After(deadline) {
			return func() {}
		}
		time.Sleep(10 * time.Millisecond)
	}
}

func exitStatus(state *os.ProcessState) int {
	if status, ok := state.Sys().(syscall.WaitStatus); ok && status.Signaled() {
		return 128 + int(status.Signal())
	}
	return state.ExitCode()
}
