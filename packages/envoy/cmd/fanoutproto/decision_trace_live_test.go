//go:build natslive

package main

import (
	"bytes"
	"context"
	"io"
	"log/slog"
	"os"
	"path/filepath"
	"strings"
	"syscall"
	"testing"

	"github.com/nats-io/nats.go/jetstream"

	"github.com/sjawhar/envoy/internal/fanout/scan"
	"github.com/sjawhar/envoy/internal/logtest"
	"github.com/sjawhar/envoy/internal/testnats"
	"github.com/sjawhar/envoy/internal/testwait"
	"github.com/sjawhar/envoy/topology"
)

// The arm's decision hook is set whatever the trace, and logs a source an owner decides only while
// the trace is on: from the start, off with ENVOY_FANOUT_DECISION_TRACE unset or off and on with it
// on, and after that as each switch leaves it.
func TestTheDecisionHookLogsADecisionOnlyWhileTheTraceIsOn(t *testing.T) {
	decision := scan.Decision{Arm: scan.ArmScan, Partition: 1, Seq: 7, Subject: "envoy.github.INFRA.issues", Decision: scan.DecisionCopied}
	for _, row := range []struct {
		name    string
		environ []string
		// atStart is how many decision lines the hook logs for one decision with the trace as the
		// setting leaves it, and switched how many in all once the trace is switched the other way
		// and the hook takes the decision again.
		atStart, switched int
	}{
		{name: "unset", atStart: 0, switched: 1},
		{name: "off", environ: []string{decisionTraceSetting + "=off"}, atStart: 0, switched: 1},
		{name: "on", environ: []string{decisionTraceSetting + "=on"}, atStart: 1, switched: 1},
	} {
		t.Run(row.name, func(t *testing.T) {
			v, err := readSettings(append(prototypeEnvironment(t), row.environ...))
			if err != nil {
				t.Fatal(err)
			}
			var logs bytes.Buffer
			logger := slog.New(slog.NewJSONHandler(&logs, nil))
			trace := &decisionTrace{logger: logger}
			cfg := armConfig(v, nil, logger, nil, trace)
			if cfg.OnDecided == nil {
				t.Fatal("the arm's configuration has no decision hook")
			}
			trace.set(v.decisionTrace)
			cfg.OnDecided(decision)
			if got := decisionLines(t, logs.String()); got != row.atStart {
				t.Fatalf("the hook logged %d decision lines with the trace as %s leaves it, want %d:\n%s", got, decisionTraceSetting, row.atStart, logs.String())
			}
			trace.set(!v.decisionTrace)
			cfg.OnDecided(decision)
			if got := decisionLines(t, logs.String()); got != row.switched {
				t.Fatalf("the hook logged %d decision lines in all once the trace was switched, want %d:\n%s", got, row.switched, logs.String())
			}
		})
	}
}

// decisionLines is how many lines of logged say an owner decided the source at sequence 7.
func decisionLines(t *testing.T, logged string) int {
	t.Helper()
	n := 0
	for _, line := range logtest.JSONLines(t, logged) {
		if line["msg"] == "fan-out decided a source" && line["seq"] == float64(7) {
			n++
		}
	}
	return n
}

// While the replica runs, SIGUSR1 turns its decision trace on and SIGUSR2 off, and it logs the
// trace's state as it starts and at each signal: "fan-out decision trace" with on. Its server holds
// the liveness bucket alone, so the replica acquires no partition and runs until its context ends,
// then stops as it always does.
func TestSIGUSR1AndSIGUSR2SwitchTheDecisionTraceWhileTheReplicaRuns(t *testing.T) {
	for _, row := range []struct {
		name    string
		environ []string
		atStart bool
	}{
		{name: "unset", atStart: false},
		{name: "on", environ: []string{decisionTraceSetting + "=on"}, atStart: true},
	} {
		t.Run(row.name, func(t *testing.T) {
			seed, public := testnats.User(t)
			url := testnats.StartNkeyAuthorized(t, public)
			js, err := jetstream.New(testnats.Connect(t, url, testnats.SeedOption(t, seed)))
			if err != nil {
				t.Fatal(err)
			}
			if _, err := js.CreateKeyValue(testnats.Context(t), jetstream.KeyValueConfig{Bucket: topology.FanoutLivenessBucket}); err != nil {
				t.Fatalf("create %s: %v", topology.FanoutLivenessBucket, err)
			}
			seedFile := filepath.Join(t.TempDir(), "seed")
			if err := os.WriteFile(seedFile, []byte(seed), 0600); err != nil {
				t.Fatal(err)
			}
			environ := append(prototypeEnvironment(t), natsURLsSetting+"="+url, credentialsFileSetting+"="+seedFile)
			environ = append(environ, row.environ...)

			var stderr logtest.Buffer
			ctx, cancel := context.WithCancel(context.Background())
			defer cancel()
			exited := make(chan int, 1)
			go func() { exited <- run(ctx, nil, environ, io.Discard, &stderr) }()
			traceIsOn := func(what string) bool {
				t.Helper()
				line := testwait.Next(t, what, stderr.Stream(), func(line string) bool {
					if strings.Contains(line, `"level":"ERROR"`) && strings.Contains(line, `"msg":"fan-out prototype `) {
						t.Fatalf("the replica stopped before %s: %s", what, line)
					}
					return strings.Contains(line, `"msg":"fan-out decision trace"`)
				})
				on, ok := logtest.JSONLines(t, line)[0]["on"].(bool)
				if !ok {
					t.Fatalf("the trace's line carries no on: %s", line)
				}
				return on
			}

			if on := traceIsOn("the trace's line at the start"); on != row.atStart {
				t.Fatalf("the trace is on=%t at the start, want %t", on, row.atStart)
			}
			for _, step := range []struct {
				signal syscall.Signal
				on     bool
			}{
				{syscall.SIGUSR1, true},
				{syscall.SIGUSR2, false},
				{syscall.SIGUSR2, false},
				{syscall.SIGUSR1, true},
			} {
				if err := syscall.Kill(syscall.Getpid(), step.signal); err != nil {
					t.Fatal(err)
				}
				if on := traceIsOn("the trace's line after " + step.signal.String()); on != step.on {
					t.Fatalf("the trace is on=%t after %s, want %t", on, step.signal, step.on)
				}
			}

			cancel()
			if code := testwait.Receive(t, "the replica's exit", exited); code != 0 {
				t.Fatalf("the replica exited %d after its context ended, want 0:\n%s", code, stderr.String())
			}
		})
	}
}
