package launcher

import (
	"context"
	"errors"
	"fmt"
	"os"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/cybermonklabs/legion/packages/daemon/internal/agentrun"
)

type heardOutput struct {
	mu   sync.Mutex
	text strings.Builder
}

func (h *heardOutput) Write(data []byte) (int, error) {
	h.mu.Lock()
	defer h.mu.Unlock()
	return h.text.Write(data)
}

func (h *heardOutput) String() string {
	h.mu.Lock()
	defer h.mu.Unlock()
	return h.text.String()
}

func TestTheRunnerLearnsHowACommandOfAClientEnded(t *testing.T) {
	t.Parallel()
	for name, tc := range map[string]struct {
		line   string
		output string
		code   int
		end    func(m *manager, cancel context.CancelFunc)
	}{
		"well":              {line: "echo out; echo err >&2", output: "out\n"},
		"with a code":       {line: "echo out; exit 3", output: "out\n", code: 3},
		"on a signal":       {line: "echo out; kill -9 $$", output: "out\n", code: 137},
		"with its context":  {line: "echo out; sleep 600", output: "out\n", end: func(_ *manager, cancel context.CancelFunc) { cancel() }},
		"with its launcher": {line: "echo out; sleep 600", output: "out\n", end: func(m *manager, _ context.CancelFunc) { m.endRoleCommands(1) }},
	} {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			m := agentManager(t)
			host := &agentHost{m: m, generation: 1, active: &child{generation: 1}}
			ctx, cancel := context.WithTimeout(t.Context(), waitBound(t))
			defer cancel()
			heard := &heardOutput{}
			ended := make(chan error, 1)
			go func() {
				ended <- host.Run(ctx, agentrun.Command{Argv: []string{"/bin/bash", "-c", tc.line}, Directory: t.TempDir(), Output: heard})
			}()
			if tc.end != nil {
				for heard.String() != tc.output && ctx.Err() == nil {
					time.Sleep(time.Millisecond)
				}
				tc.end(m, cancel)
			}
			err := <-ended
			exit := &agentrun.ExitError{}
			switch {
			case heard.String() != tc.output:
				t.Errorf("the runner heard %q, want %q", heard, tc.output)
			case tc.end != nil:
				if !errors.Is(err, context.Canceled) || errors.As(err, &exit) {
					t.Errorf("a command that was ended returned %v, want that its context ended", err)
				}
			case tc.code == 0:
				if err != nil {
					t.Errorf("the command returned %v", err)
				}
			case !errors.As(err, &exit) || exit.Code != tc.code:
				t.Errorf("the command returned %v (code %d), want the code %d", err, exit.Code, tc.code)
			}
		})
	}
}

func TestTheOutputOfACommandHasNoWordsOfRoleInit(t *testing.T) {
	t.Parallel()
	r := newRoleCommandRig(t)
	r.startProgram(t)
	host := &agentHost{m: r.m, generation: 5, active: r.m.child}
	ctx, cancel := context.WithTimeout(t.Context(), waitBound(t))
	defer cancel()
	heard := &heardOutput{}
	err := host.Run(ctx, agentrun.Command{Argv: []string{"/bin/sh", "-c", "echo out; exit 3"}, Environment: os.Environ(), Directory: "/", Output: heard})
	exit := &agentrun.ExitError{}
	if !errors.As(err, &exit) || exit.Code != 3 || !strings.Contains(err.Error(), roleDrainEmptied) {
		t.Fatalf("the command returned %v (code %d), want the code 3 with the words of role-init", err, exit.Code)
	}
	if heard.String() != "out\n" {
		t.Errorf("the runner heard %q, want what the command wrote", heard)
	}
}

type lateContext struct{ context.Context }

func (c lateContext) Done() <-chan struct{} {
	time.Sleep(time.Millisecond)
	return c.Context.Done()
}

func TestACommandThatEndsAtTheEndOfItsContextWasEnded(t *testing.T) {
	t.Parallel()
	ctx, cancel := context.WithCancel(t.Context())
	cancel()
	for name, command := range map[string]struct{ ended, want error }{
		"nothing of it is left":    {errors.New("exit status 137"), context.Canceled},
		"a process of it is there": {fmt.Errorf("%w: end what it left", errCommandLeft), errCommandLeft},
	} {
		for range 20 {
			err := (&manager{}).awaitRoleCommand(lateContext{ctx}, roleCommand{Argv: []string{"/bin/bash"}}, func() error { return command.ended }, func() {})
			if !errors.Is(err, command.want) {
				t.Fatalf("%s: the command returned %v, want %v", name, err, command.want)
			}
		}
	}
}
