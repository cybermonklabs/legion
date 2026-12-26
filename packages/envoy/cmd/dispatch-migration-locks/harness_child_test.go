package main

import (
	"bufio"
	"bytes"
	"cmp"
	"context"
	"encoding/json"
	"fmt"
	"io"
	"os"
	"os/exec"
	"slices"
	"strings"
	"sync"
	"time"

	"github.com/sjawhar/envoy/internal/pgmigrate"
)

type childAttempt struct {
	At          time.Time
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
	Backends              []int32
	Error                 string
	CompletionError       string
	ObservationError      string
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
	if c.Exit <= 0 || c.Interrupted != "" || c.CompletionError != "" || c.ObservationError != "" || len(attempts) < 3 || len(c.Attempts) == 0 {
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
				a.LockTimeout != previous.LockTimeout || a.Phase != previous.Phase || a.Spent < a.Budget {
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
	done        chan struct{}
	completed   chan error
	acknowledge *os.File
	run         childRun
	output      *childOutput
	logSize     int
	ledger      *os.File
	ledgerPath  string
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
	attempts, _, _ := readChildLog(text)
	return slices.ContainsFunc(attempts, func(a childAttempt) bool {
		return a.Key == "migration" && a.Name == name && a.Attempt >= 1
	})
}

func (c *checker) startChild(ctx context.Context, label, database, application, set string, o runOptions) (*child, error) {
	release, err := c.server.hold(ctx)
	if err != nil {
		return nil, err
	}
	running := false
	defer func() {
		if !running {
			release()
		}
	}()
	cmd := exec.CommandContext(ctx, c.applyBinary, "--set", set,
		"--index-build-timeout", o.IndexBuildTimeout.String(), "--retry-budget", o.RetryBudget.String())
	if o.LockingTimeoutForTest != 0 {
		cmd.Args = append(cmd.Args, "--test-lock-timeout", o.LockingTimeoutForTest.String())
	}
	cmd.Env = append(os.Environ(), databaseURLVariable+"="+c.server.databaseURL(database, "application_name="+application))
	output := &childOutput{}
	cmd.Stdout, cmd.Stderr = output, output
	cmd.WaitDelay = 10 * time.Second
	ch := &child{done: make(chan struct{}), output: output, run: childRun{Label: label, Application: application,
		IndexBuildTimeout: o.IndexBuildTimeout, RetryBudget: o.RetryBudget, LockingTimeoutForTest: o.LockingTimeoutForTest}}
	var completed *os.File
	var ledgerWriter *os.File
	if o.watchCompletion {
		var notify *os.File
		var err error
		completed, notify, err = os.Pipe()
		if err != nil {
			return nil, fmt.Errorf("create the apply child's completion pipe: %w", err)
		}
		defer notify.Close()
		acknowledged, acknowledge, err := os.Pipe()
		if err != nil {
			_ = completed.Close()
			return nil, fmt.Errorf("create the apply child's acknowledgment pipe: %w", err)
		}
		defer acknowledged.Close()
		ch.completed, ch.acknowledge = make(chan error, 1), acknowledge
		ch.ledger, err = os.CreateTemp(c.scratch, "ownership-")
		if err != nil {
			_ = completed.Close()
			_ = acknowledge.Close()
			return nil, fmt.Errorf("create the apply child's ownership ledger: %w", err)
		}
		ch.ledgerPath = ch.ledger.Name()
		ledgerWriter, err = os.OpenFile(ch.ledgerPath, os.O_WRONLY|os.O_APPEND, 0)
		if err != nil {
			_ = completed.Close()
			_ = acknowledge.Close()
			_ = ch.ledger.Close()
			_ = os.Remove(ch.ledgerPath)
			return nil, fmt.Errorf("open the apply child's append-only ownership writer: %w", err)
		}
		cmd.Args = append(cmd.Args, "--watch-completion", "--ownership-run", label, "--ownership-child", application)
		cmd.ExtraFiles = []*os.File{notify, acknowledged, ledgerWriter}
	}
	if err := cmd.Start(); err != nil {
		if completed != nil {
			_ = completed.Close()
			_ = ch.acknowledge.Close()
		}
		if ledgerWriter != nil {
			_ = ledgerWriter.Close()
			_ = ch.ledger.Close()
			_ = os.Remove(ch.ledgerPath)
		}
		return nil, fmt.Errorf("start the apply child %s: %w", label, err)
	}
	running = true
	if ledgerWriter != nil {
		_ = ledgerWriter.Close()
	}
	started := time.Now()
	if completed != nil {
		go func() {
			var notification [1]byte
			_, err := io.ReadFull(completed, notification[:])
			ch.completed <- err
		}()
	}
	go func() {
		err := cmd.Wait()
		if completed != nil {
			_ = completed.Close()
			_ = ch.acknowledge.Close()
		}
		ch.run.Elapsed = time.Since(started)
		if ctx.Err() != nil {
			ch.run.Interrupted = ctx.Err().Error()
		}
		ch.run.Exit = cmd.ProcessState.ExitCode()
		if err != nil && ch.run.Exit == 0 {
			ch.run.Exit = -1
		}
		ch.run.Output = output.String()
		ch.run.Attempts, ch.run.Error, ch.run.CompletionError = readChildLog(ch.run.Output)
		ch.run.ObservationError = readChildObservationError(ch.run.Output)
		if ch.run.Exit != 0 && ch.run.Error == "" && ch.run.ObservationError == "" {
			ch.run.Error = fmt.Sprintf("the child exited %d (%v) and logged no error", ch.run.Exit, err)
		}
		release()
		close(ch.done)
	}()
	return ch, nil
}

func readChildLog(output string) ([]childAttempt, string, string) {
	var attempts []childAttempt
	var final, completionError string
	scanner := bufio.NewScanner(strings.NewReader(output))
	scanner.Buffer(make([]byte, 0, 64*1024), 16*1024*1024)
	for scanner.Scan() {
		var line struct {
			Message     string          `json:"msg"`
			At          time.Time       `json:"time"`
			Error       string          `json:"error"`
			Migration   string          `json:"migration"`
			Table       string          `json:"table"`
			Attempt     int             `json:"attempt"`
			LockTimeout string          `json:"lock_timeout"`
			Reason      string          `json:"reason"`
			Phase       string          `json:"phase"`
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
		if line.Message == completionFailed {
			completionError = line.Error
			if completionError == "" {
				completionError = completionFailed
			}
			continue
		}
		if line.Attempt <= 0 {
			continue
		}
		a := childAttempt{At: line.At, Attempt: line.Attempt, LockTimeout: line.LockTimeout, Reason: line.Reason,
			Phase: line.Phase, Message: line.Message}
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
		return attempts, "", completionError
	}
	return attempts, final, completionError
}

func readChildObservationError(output string) string {
	scanner := bufio.NewScanner(strings.NewReader(output))
	scanner.Buffer(make([]byte, 0, 64*1024), 16*1024*1024)
	var observationError string
	for scanner.Scan() {
		var line struct {
			Message string `json:"msg"`
			Error   string `json:"error"`
		}
		err := json.Unmarshal(scanner.Bytes(), &line)
		if observationError != "" {
			continue
		}
		if err == nil && line.Message == ownershipFailed {
			observationError = cmp.Or(line.Error, ownershipFailed)
		} else if err != nil && bytes.Contains(scanner.Bytes(), []byte(ownershipFailed)) {
			observationError = "malformed connection ownership observation log: " + err.Error()
		}
	}
	if scanner.Err() != nil && observationError == "" {
		observationError = "read connection ownership observation log: " + scanner.Err().Error()
	}
	return observationError
}
