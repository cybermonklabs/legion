package main

import (
	"bufio"
	"context"
	"errors"
	"fmt"
	"io"
	"net/http/httptest"
	"os"
	"os/exec"
	"strconv"
	"strings"
	"testing"
	"time"

	"github.com/sjawhar/legion/daemon/internal/ghroute"
	"github.com/sjawhar/legion/daemon/internal/testwait"
)

func TestCallerBudgetRejectsAnUnusableSuppliedDeadline(t *testing.T) {
	t.Parallel()
	now := time.Date(2026, 12, 27, 0, 0, 0, 0, time.UTC)
	for _, written := range []string{"word", "-1", "99999999999999999999", strconv.FormatInt(now.UnixMilli(), 10), strconv.FormatInt(now.Add(-time.Second).UnixMilli(), 10)} {
		t.Run(written, func(t *testing.T) {
			t.Parallel()
			_, given, err := ghCallerBudget(map[string]string{ghDeadlineVar: written}, now)
			if !given || err == nil {
				t.Fatalf("supplied deadline %q: given=%v, error=%v", written, given, err)
			}
		})
	}
	future := now.Add(time.Minute)
	deadline, given, err := ghCallerBudget(map[string]string{ghDeadlineVar: strconv.FormatInt(future.UnixMilli(), 10)}, now)
	if err != nil || !given || !deadline.Equal(future) {
		t.Fatalf("live budget = %v, %v, %v; want %v", deadline, given, err, future)
	}
	_, given, err = ghCallerBudget(map[string]string{}, now)
	if given || err != nil {
		t.Fatalf("no supplied budget: given=%v, error=%v", given, err)
	}
}

func TestCooperativeReadRefusesBeforeStartingAChild(t *testing.T) {
	t.Parallel()
	ctx, cancel := context.WithDeadline(context.Background(), time.Unix(1, 0))
	defer cancel()
	cmd := exec.Command("/bin/sh", "-c", "exit 0")
	cmd.Dir = t.TempDir()
	cmd.Env = []string{"PATH=/usr/bin:/bin"}
	err := ghroute.RunWaited(ghroute.Cooperative(ctx), "the local read", cmd)
	var notStarted *ghroute.NotStarted
	if !errors.As(err, &notStarted) || !errors.Is(notStarted.Cause, context.DeadlineExceeded) || cmd.Process != nil {
		t.Fatalf("expired read: error=%v, process=%v", err, cmd.Process)
	}
}

func TestCooperativeReadWaitsForItsStartedChildAfterTheDeadline(t *testing.T) {
	t.Parallel()
	input, send, err := os.Pipe()
	if err != nil {
		t.Fatal(err)
	}
	defer input.Close()
	defer send.Close()
	output, receive, err := os.Pipe()
	if err != nil {
		t.Fatal(err)
	}
	defer output.Close()
	defer receive.Close()
	deadline := newPassedDeadline()
	defer deadline.pass()
	cmd := exec.Command("/bin/sh", "-c", `printf 'ready\n'; IFS= read -r answer; printf '%s\n' "$answer"`)
	cmd.Dir = t.TempDir()
	cmd.Env = []string{"PATH=/usr/bin:/bin"}
	cmd.Stdin, cmd.Stdout, cmd.Stderr = input, receive, io.Discard
	ended := make(chan error, 1)
	go func() { ended <- ghroute.RunWaited(ghroute.Cooperative(deadline), "the local read", cmd) }()
	reader := bufio.NewReader(output)
	line, err := reader.ReadString('\n')
	if err != nil || line != "ready\n" {
		t.Fatalf("child ready = %q, %v", line, err)
	}
	deadline.pass()
	if _, err := fmt.Fprintln(send, "complete answer"); err != nil {
		t.Fatal(err)
	}
	line, err = reader.ReadString('\n')
	if err != nil || line != "complete answer\n" {
		t.Fatalf("child answer = %q, %v", line, err)
	}
	if err := testwait.Receive(t, "the already-started child to answer normally", ended); err != nil {
		t.Fatal(err)
	}
	if cmd.SysProcAttr != nil || cmd.Cancel != nil || cmd.WaitDelay != 0 {
		t.Fatalf("cooperative child gained process control: attributes=%v cancel=%v delay=%v", cmd.SysProcAttr, cmd.Cancel != nil, cmd.WaitDelay)
	}
}

func TestRelayReportsItsSpentBudgetOnceAndNotASignal(t *testing.T) {
	t.Parallel()
	deadline := time.Unix(1, 0)
	ctx, cancel := context.WithDeadline(context.Background(), deadline)
	defer cancel()
	request := httptest.NewRequest("GET", "https://api.github.com/repos/example/project", nil).WithContext(ctx)
	relays := &ghRelays{deadline: deadline}
	relays.noteSpent(request)
	relays.noteSpent(request)
	if len(relays.failures) != 1 || !strings.Contains(relays.failures[0], "answer is incomplete") {
		t.Fatalf("spent-budget reports = %v", relays.failures)
	}
	stopped, stop := context.WithCancel(context.Background())
	stop()
	relays = &ghRelays{deadline: deadline}
	relays.noteSpent(request.WithContext(stopped))
	if len(relays.failures) != 0 {
		t.Fatalf("cancellation was reported as a spent budget: %v", relays.failures)
	}
}
