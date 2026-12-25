package main

import (
	"bufio"
	"bytes"
	"cmp"
	"context"
	"encoding/json"
	"fmt"
	"os"
	"os/exec"
	"slices"
	"strings"
	"sync"
	"time"

	"github.com/sjawhar/envoy/internal/pgmigrate"
)

type childAttempt struct {
	Key         string
	Name        string
	Attempt     int
	LockTimeout string
	Reason      string
	Phase       string
	Message     string
	Spent       time.Duration
	Budget      time.Duration
	Pause       time.Duration
	BudgetValid bool
}

type childRun struct {
	Label                 string
	Application           string
	IndexBuildTimeout     time.Duration
	RetryBudget           time.Duration
	LockingTimeoutForTest time.Duration
	Exit                  int
	Elapsed               time.Duration
	Interrupted           string
	Attempts              []childAttempt
	Error                 string
	Output                string
}

func (c childRun) budget() time.Duration {
	return cmp.Or(c.RetryBudget, pgmigrate.LockTimeoutRetryBudget)
}

func (c childRun) settings() string {
	whose := "production's settings"
	if c.LockingTimeoutForTest != 0 {
		whose = "test-only settings"
	} else if c.IndexBuildTimeout != 0 || c.RetryBudget != 0 {
		whose = "the proof's settings"
	}
	return fmt.Sprintf("%s (lock_timeout %s, concurrent index bound %s, retry budget %s)",
		whose, cmp.Or(c.LockingTimeoutForTest, pgmigrate.LockTimeout), cmp.Or(c.IndexBuildTimeout, pgmigrate.IndexBuildLockTimeout), c.budget())
}

func (c childRun) migrationAttempts(name string) []childAttempt {
	var attempts []childAttempt
	for _, a := range c.Attempts {
		if a.Key == "migration" && a.Name == name && !slices.ContainsFunc(attempts, func(previous childAttempt) bool {
			return previous.Attempt == a.Attempt
		}) {
			attempts = append(attempts, a)
		}
	}
	return attempts
}

const (
	retryPauseMessage     = "pgmigrate: a migration gave up waiting for a lock; after its pause the runner tries it again, unless the pause takes the run's timed-out attempts and pauses past its retry budget"
	retryBudgetMessage    = "pgmigrate: a migration gave up waiting for a lock on its last attempt; the next pause would take the run's timed-out attempts and pauses past its retry budget, so the runner fails"
	retryOvershootMessage = "pgmigrate: a migration gave up waiting for a lock on its last attempt; the pause after it took the run's timed-out attempts and pauses past its retry budget, so the runner fails"
)

func (c childRun) exhaustedAttempts(name string) bool {
	attempts := c.migrationAttempts(name)
	if c.Exit <= 0 || c.Interrupted != "" || len(attempts) < 3 || len(c.Attempts) == 0 {
		return false
	}
	last := c.Attempts[len(c.Attempts)-1]
	if last.Key != "migration" || last.Name != name ||
		!strings.HasSuffix(c.Error, fmt.Sprintf("after %d attempts: %s", last.Attempt, last.Reason)) {
		return false
	}
	pause := pgmigrate.LockTimeoutRetryPause
	var spent time.Duration
	number := 0
	for i, a := range c.Attempts {
		bound, err := time.ParseDuration(a.LockTimeout)
		reason := a.Reason
		if a.Key != "migration" || a.Name != name || !a.BudgetValid ||
			a.Budget != c.budget() || a.Spent < spent ||
			err != nil || bound <= 0 || !strings.Contains(reason, "migration "+name+" gave up waiting for ") {
			return false
		}
		lockFailure := strings.Contains(reason, "SQLSTATE "+lockNotAvailable)
		if !lockFailure {
			lockFailure = strings.Contains(reason, "when the lock watch cancelled the wait, which would have taken the run's timed-out attempts and pauses past its retry budget of "+a.Budget.String()) &&
				strings.Contains(reason, "the run's retry budget is spent") && strings.Contains(reason, "SQLSTATE 57014")
		}
		if !lockFailure {
			return false
		}
		terminal := i == len(c.Attempts)-1
		if a.Attempt == number {
			if !terminal || a.Message != retryOvershootMessage || i == 0 {
				return false
			}
			previous := c.Attempts[i-1]
			if previous.Message != retryPauseMessage || a.Reason != previous.Reason ||
				a.LockTimeout != previous.LockTimeout || a.Spent < a.Budget {
				return false
			}
		} else {
			if a.Attempt != number+1 {
				return false
			}
			number = a.Attempt
			switch a.Message {
			case retryPauseMessage:
				if terminal || a.Pause != pause || a.Spent+pause > a.Budget {
					return false
				}
			case retryBudgetMessage:
				if !terminal || a.Spent+pause < a.Budget {
					return false
				}
			default:
				return false
			}
			pause = min(2*pause, pgmigrate.LockTimeoutRetryPauseMax)
		}
		spent = a.Spent
	}
	return number == len(attempts)
}

func attemptPhases(attempts []childAttempt) []string {
	var phases []string
	for _, a := range attempts {
		if !slices.Contains(phases, a.Phase) {
			phases = append(phases, a.Phase)
		}
	}
	return phases
}

type child struct {
	done    chan struct{}
	run     childRun
	output  *childOutput
	logSize int
}

type childOutput struct {
	mu   sync.Mutex
	text bytes.Buffer
}

func (o *childOutput) Write(text []byte) (int, error) {
	o.mu.Lock()
	defer o.mu.Unlock()
	return o.text.Write(text)
}

func (o *childOutput) String() string {
	o.mu.Lock()
	defer o.mu.Unlock()
	return o.text.String()
}

func (c *child) completedAttempt(name string) bool {
	c.output.mu.Lock()
	size := c.output.text.Len()
	if size == c.logSize {
		c.output.mu.Unlock()
		return false
	}
	text := c.output.text.String()
	c.output.mu.Unlock()
	c.logSize = size
	attempts, _ := readChildLog(text)
	return slices.ContainsFunc(attempts, func(a childAttempt) bool {
		return a.Key == "migration" && a.Name == name && a.Attempt >= 1
	})
}

func (c *checker) startChild(ctx context.Context, label, database, application, set string, o runOptions) (*child, error) {
	cmd := exec.CommandContext(ctx, c.applyBinary, "--set", set,
		"--index-build-timeout", o.IndexBuildTimeout.String(), "--retry-budget", o.RetryBudget.String())
	if o.LockingTimeoutForTest != 0 {
		cmd.Args = append(cmd.Args, "--test-lock-timeout", o.LockingTimeoutForTest.String())
	}
	cmd.Env = append(os.Environ(), databaseURLVariable+"="+c.server.databaseURL(database, "application_name="+application))
	output := &childOutput{}
	cmd.Stdout, cmd.Stderr = output, output
	cmd.WaitDelay = 10 * time.Second
	execStarted := time.Now()
	if err := cmd.Start(); err != nil {
		return nil, fmt.Errorf("start the apply child %s: %w", label, err)
	}
	started := time.Now()
	ch := &child{done: make(chan struct{}), output: output, run: childRun{Label: label, Application: application,
		IndexBuildTimeout: o.IndexBuildTimeout, RetryBudget: o.RetryBudget, LockingTimeoutForTest: o.LockingTimeoutForTest}}
	go func() {
		err := cmd.Wait()
		ch.run.Elapsed = time.Since(started)
		if ctx.Err() != nil {
			ch.run.Interrupted = ctx.Err().Error()
		}
		ch.run.Exit = cmd.ProcessState.ExitCode()
		if err != nil && ch.run.Exit == 0 {
			ch.run.Exit = -1
		}
		ch.run.Output = output.String()
		ch.run.Attempts, ch.run.Error = readChildLog(ch.run.Output)
		for line := range strings.SplitSeq(ch.run.Output, "\n") {
			var tagged struct {
				Message string `json:"msg"`
			}
			if json.Unmarshal([]byte(line), &tagged) == nil && tagged.Message == "childphase" {
				c.say("child phase %s (application %s, exec started %s, post-start %s, elapsed %s): %s",
					label, application, execStarted.UTC().Format(time.RFC3339Nano), started.UTC().Format(time.RFC3339Nano), ch.run.Elapsed, line)
			}
		}
		if ch.run.Exit != 0 && ch.run.Error == "" {
			ch.run.Error = fmt.Sprintf("the child exited %d (%v) and logged no error", ch.run.Exit, err)
		}
		close(ch.done)
	}()
	return ch, nil
}

func readChildLog(output string) ([]childAttempt, string) {
	var attempts []childAttempt
	var final string
	scanner := bufio.NewScanner(strings.NewReader(output))
	scanner.Buffer(make([]byte, 0, 64*1024), 16*1024*1024)
	for scanner.Scan() {
		var line struct {
			Message     string          `json:"msg"`
			Error       string          `json:"error"`
			Migration   string          `json:"migration"`
			Table       string          `json:"table"`
			Attempt     int             `json:"attempt"`
			LockTimeout string          `json:"lock_timeout"`
			Reason      string          `json:"reason"`
			Spent       json.RawMessage `json:"spent"`
			Budget      json.RawMessage `json:"budget"`
			Pause       json.RawMessage `json:"pause"`
		}
		if json.Unmarshal(scanner.Bytes(), &line) != nil {
			continue
		}
		if line.Message == applyFailed {
			final = line.Error
			continue
		}
		if line.Attempt <= 0 {
			continue
		}
		a := childAttempt{Attempt: line.Attempt, LockTimeout: line.LockTimeout, Reason: line.Reason,
			Phase: attemptPhase(line.Reason), Message: line.Message}
		if line.Migration != "" {
			a.Key, a.Name = "migration", line.Migration
		} else if line.Table != "" {
			a.Key, a.Name = "table", line.Table
		}
		var spent, budget, pause time.Duration
		if len(line.Spent) > 0 && json.Unmarshal(line.Spent, &spent) == nil &&
			len(line.Budget) > 0 && json.Unmarshal(line.Budget, &budget) == nil {
			a.Spent, a.Budget = spent, budget
			a.BudgetValid = a.Spent > 0 && a.Budget > 0
		}
		if len(line.Pause) > 0 && json.Unmarshal(line.Pause, &pause) == nil {
			a.Pause = pause
		}
		attempts = append(attempts, a)
	}
	if scanner.Err() != nil {
		return attempts, ""
	}
	return attempts, final
}
