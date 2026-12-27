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
	"path/filepath"
	"strconv"
	"strings"
	"testing"
	"time"

	"github.com/sjawhar/legion/daemon/internal/execfile"
	"github.com/sjawhar/legion/daemon/internal/ghroute"
	"github.com/sjawhar/legion/daemon/internal/runtime/shellprefix"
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
	if !strings.Contains(err.Error(), "deadline passed before the local read could start") {
		t.Fatalf("expired read refusal = %q", err)
	}
	stopped, stop := context.WithCancelCause(context.Background())
	stop(errors.New("interrupt signal received"))
	cmd = exec.Command("/bin/sh", "-c", "exit 0")
	cmd.Dir = t.TempDir()
	err = ghroute.RunWaited(ghroute.Cooperative(stopped), "the local read", cmd)
	if !errors.As(err, &notStarted) || !strings.Contains(err.Error(), "stopped (interrupt signal received) before the local read could start") || cmd.Process != nil {
		t.Fatalf("stopped read: error=%v, process=%v", err, cmd.Process)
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
	if cmd.ProcessState == nil || !cmd.ProcessState.Exited() {
		t.Fatalf("the read returned before its child ended: %v", cmd.ProcessState)
	}
	if cmd.SysProcAttr != nil || cmd.Cancel != nil || cmd.WaitDelay != 0 {
		t.Fatalf("cooperative child gained process control: attributes=%v cancel=%v delay=%v", cmd.SysProcAttr, cmd.Cancel != nil, cmd.WaitDelay)
	}
}

func standInWaitingForRelease(t *testing.T, dir, name, answer string) (started, release string) {
	t.Helper()
	started, release = filepath.Join(dir, name+".started"), filepath.Join(dir, name+".release")
	script := "#!/bin/sh\n: > " + shellprefix.Literal(started) + "\nwhile [ ! -e " + shellprefix.Literal(release) + " ]; do sleep 0.05; done\nprintf '%s' " + shellprefix.Literal(answer) + "\n"
	if err := execfile.Write(filepath.Join(dir, name), []byte(script), 0o700); err != nil {
		t.Fatal(err)
	}
	return started, release
}

func TestCooperativeLocalReadsAnswerAfterTheDeadlinePassedWhileTheyRan(t *testing.T) {
	bin := t.TempDir()
	t.Setenv("PATH", bin+string(os.PathListSeparator)+os.Getenv("PATH"))
	for _, tc := range []struct {
		name, program, answer string
		read                  func(context.Context) error
	}{
		{"the remotes read", "git", "", func(ctx context.Context) error {
			_, err := ghroute.ReadGitRemotes(ctx, os.Environ())
			return err
		}},
		{"the branch read", "git", "refs/heads/main\n", func(ctx context.Context) error {
			branch, err := ghroute.ReadGitBranch(ctx, os.Environ())
			if err == nil && branch != "main" {
				err = fmt.Errorf("branch %q", branch)
			}
			return err
		}},
		{"the configuration read", "git", "", func(ctx context.Context) error { return ghRepoGitConfigRefusal(ctx, os.Environ()) }},
		{"the help read", "gh", "Usage: gh api <endpoint> [flags]\n", func(ctx context.Context) error {
			_, err := ghroute.ReadHelp(ctx, filepath.Join(bin, "gh"), os.Environ(), []string{"api"})
			return err
		}},
	} {
		t.Run(tc.name, func(t *testing.T) {
			started, release := standInWaitingForRelease(t, bin, tc.program, tc.answer)
			defer os.Remove(started)
			defer os.Remove(release)
			deadline := newPassedDeadline()
			defer deadline.pass()
			answered := make(chan error, 1)
			go func() { answered <- tc.read(ghroute.Cooperative(deadline)) }()
			testwait.Eventually(t, "the stand-in "+tc.program+" to start", func() bool { _, err := os.Stat(started); return err == nil })
			deadline.pass()
			if err := os.WriteFile(release, nil, 0o600); err != nil {
				t.Fatal(err)
			}
			if err := testwait.Receive(t, tc.name+" whose deadline passed while its child ran", answered); err != nil {
				t.Fatalf("%s = %v, want the child's own answer", tc.name, err)
			}
		})
	}
}

func TestCooperativeBranchReadRefusesWithoutStartingGitOnceTheDeadlinePassed(t *testing.T) {
	bin := t.TempDir()
	t.Setenv("PATH", bin+string(os.PathListSeparator)+os.Getenv("PATH"))
	started, _ := standInWaitingForRelease(t, bin, "git", "refs/heads/main\n")
	deadline := newPassedDeadline()
	deadline.pass()
	_, err := ghroute.ReadGitBranch(ghroute.Cooperative(deadline), os.Environ())
	if !errors.As(err, new(*ghroute.NotStarted)) {
		t.Fatalf("branch read after the deadline = %v, want the not-started refusal", err)
	}
	if _, statErr := os.Stat(started); !errors.Is(statErr, os.ErrNotExist) {
		t.Fatalf("git started after the deadline had passed: %v", statErr)
	}
}

func TestRelayBaseContextCarriesTheCallersDeadline(t *testing.T) {
	t.Parallel()
	free, cancel := ghRelayBase(time.Time{})
	defer cancel()
	if _, ok := free.Deadline(); ok {
		t.Fatal("a relay with no budget has a deadline")
	}
	budget := time.Now().Add(time.Hour)
	bounded, cancel := ghRelayBase(budget)
	defer cancel()
	if got, ok := bounded.Deadline(); !ok || !got.Equal(budget) {
		t.Fatalf("relay deadline = %v, %v; want %v", got, ok, budget)
	}
}

func TestRelayReportsOnlyAResponseItsBudgetCut(t *testing.T) {
	t.Parallel()
	deadline := time.Unix(1, 0)
	ctx, cancel := context.WithDeadline(context.Background(), deadline)
	defer cancel()
	read := httptest.NewRequest("GET", "https://api.github.com/repos/example/project", nil).WithContext(ctx)
	relays := &ghRelays{deadline: deadline}
	relays.noteSpent(read, true)
	if len(relays.failures) != 0 {
		t.Fatalf("an answered request was reported as cut: %v", relays.failures)
	}
	relays.noteSpent(read, false)
	relays.noteSpent(read, false)
	if len(relays.failures) != 1 || !strings.Contains(relays.failures[0], "answer is incomplete") || strings.Contains(relays.failures[0], "write") {
		t.Fatalf("cut read reports = %v", relays.failures)
	}
	write := httptest.NewRequest("POST", "https://api.github.com/graphql", nil).WithContext(ctx)
	relays = &ghRelays{deadline: deadline}
	relays.noteSpent(write, false)
	if len(relays.failures) != 1 || !strings.Contains(relays.failures[0], "may or may not have taken effect") {
		t.Fatalf("cut write reports = %v", relays.failures)
	}
	cancelled, stop := context.WithCancel(context.Background())
	stop()
	relays = &ghRelays{deadline: deadline}
	relays.noteSpent(read.WithContext(cancelled), false)
	if len(relays.failures) != 0 {
		t.Fatalf("a cancelled request was reported as a spent budget: %v", relays.failures)
	}
}
