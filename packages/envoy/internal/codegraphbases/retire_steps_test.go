package codegraphbases

import (
	"bufio"
	"context"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/sjawhar/envoy/clock/clocktest"
	"github.com/sjawhar/envoy/internal/testwait"
	"golang.org/x/sys/unix"
)

const retirementStepShell = `
retirement_step() {
	printf '%s %s\n' "$1" "$PWD" > "$RETIREMENT_STEPS/started"
	IFS= read -r retirement_reply < "$RETIREMENT_STEPS/$1-${PWD##*/}"
	printf '%s\n' "$retirement_reply"
}
`

type retirementStep struct{ kind, checkout string }

type retirementSteps struct {
	dir     string
	started chan retirementStep
	held    map[retirementStep]*os.File
}

func holdRetirementSteps(t *testing.T) *retirementSteps {
	t.Helper()
	steps := &retirementSteps{dir: t.TempDir(), started: make(chan retirementStep, 64), held: make(map[retirementStep]*os.File)}
	started := steps.fifo(t, "started")
	go func() {
		lines := bufio.NewScanner(started)
		for lines.Scan() {
			kind, checkout, _ := strings.Cut(lines.Text(), " ")
			steps.started <- retirementStep{kind, checkout}
		}
	}()
	t.Setenv("RETIREMENT_STEPS", steps.dir)
	return steps
}

func (s *retirementSteps) fifo(t *testing.T, name string) *os.File {
	t.Helper()
	path := filepath.Join(s.dir, name)
	if err := unix.Mkfifo(path, 0o600); err != nil {
		t.Fatal(err)
	}
	file, err := os.OpenFile(path, os.O_RDWR, 0)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { file.Close() })
	return file
}

func (s *retirementSteps) hold(t *testing.T, kind, checkout string) {
	t.Helper()
	s.held[retirementStep{kind, checkout}] = s.fifo(t, kind+"-"+filepath.Base(checkout))
}

func (s *retirementSteps) next(t *testing.T, what string) retirementStep {
	t.Helper()
	return testwait.Receive(t, what, s.started)
}

func (s *retirementSteps) expect(t *testing.T, what, kind, checkout string) {
	t.Helper()
	if got := s.next(t, what); got != (retirementStep{kind, checkout}) {
		t.Fatalf("%s: %s started in %q, want %s in %q", what, got.kind, got.checkout, kind, checkout)
	}
}

func (s *retirementSteps) release(t *testing.T, kind, checkout, reply string) {
	t.Helper()
	if _, err := fmt.Fprintln(s.held[retirementStep{kind, checkout}], reply); err != nil {
		t.Fatal(err)
	}
}

func startRetirementPass(t *testing.T, fake *clocktest.Fake, budget time.Duration, run func(context.Context) error) <-chan error {
	t.Helper()
	ctx, cancel := fake.WithTimeout(t.Context(), budget)
	done := make(chan error, 1)
	go func() {
		defer cancel()
		done <- run(ctx)
	}()
	return done
}

func endRetirementPass(t *testing.T, fake *clocktest.Fake, budget time.Duration, done <-chan error, what string) {
	t.Helper()
	fake.Advance(budget)
	if err := testwait.Receive(t, what+" to return at its deadline", done); !errors.Is(err, context.DeadlineExceeded) {
		t.Fatalf("%s did not end at its deadline: %v", what, err)
	}
}

func awaitRetirementPass(t *testing.T, what string, done <-chan error) error {
	t.Helper()
	return testwait.Receive(t, what, done)
}

func awaitRetirementState(t *testing.T, what string, holds func() (string, bool)) {
	t.Helper()
	testwait.Until(t, what, holds)
}
