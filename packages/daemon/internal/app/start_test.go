package app

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"log/slog"
	"net"
	"os"
	"os/exec"
	"os/signal"
	"path/filepath"
	"runtime"
	"strings"
	"syscall"
	"testing"
	"time"

	"github.com/cybermonklabs/legion/packages/envoy/eventline"
	"github.com/cybermonklabs/legion/packages/envoy/eventline/eventlinetest"
	"github.com/cybermonklabs/legion/packages/envoy/programfile"

	"github.com/cybermonklabs/legion/packages/daemon/internal/config"
	"github.com/cybermonklabs/legion/packages/daemon/internal/control"
	"github.com/cybermonklabs/legion/packages/daemon/internal/execfile"
	"github.com/cybermonklabs/legion/packages/daemon/internal/testlog"
	"github.com/cybermonklabs/legion/packages/daemon/internal/testtmp"
	"github.com/cybermonklabs/legion/packages/daemon/internal/testwait"
)

const (
	testHeldLinesEnv = "LEGION_APP_TEST_HELD_LINES"
	testOneLineEnv   = "LEGION_APP_TEST_ONE_LINE"
)

// Each row's times put the wrong ends it is for at least a second past lateExit, the time a loaded
// machine may take to end the process once its stop window has ended.
func TestAStartsLogDrainEndsInsideItsStopWindowWhileItsOutputIsHeld(t *testing.T) {
	t.Parallel()
	const (
		window      = standInStop + 7*time.Second
		heldStart   = 3 * time.Second
		exitAfter   = 500 * time.Millisecond
		lateExit    = 2 * time.Second
		failedWrite = 5 * time.Second
	)
	legiond := legiondBesideALegion(t)
	for _, row := range []struct {
		name        string
		signal      syscall.Signal
		held        bool
		failsBefore time.Duration
		grace       time.Duration
		stop        time.Duration
	}{
		{name: "a SIGTERM to a serving daemon", signal: syscall.SIGTERM, grace: window, stop: standInStop},
		{name: "a SIGINT to a serving daemon", signal: syscall.SIGINT, grace: window, stop: standInStop},
		{name: "a SIGTERM while its start reads its configuration", signal: syscall.SIGTERM, held: true, grace: window, stop: standInStop},
		{name: "a Serve failure, then a SIGTERM whose kill comes later", signal: syscall.SIGTERM, failsBefore: time.Second, grace: window, stop: standInStop},
		{name: "a Serve failure, then a SIGTERM whose kill comes sooner", signal: syscall.SIGTERM, failsBefore: 500 * time.Millisecond, grace: 2 * time.Second, stop: time.Second},
	} {
		t.Run(row.name, func(t *testing.T) {
			t.Parallel()
			body := fmt.Sprintf("project: LEGION\nport: 13370\npostgres_dsn: postgres://127.0.0.1:1/legion\nstate_dir: %s\n", testtmp.Dir(t, control.SocketName))
			config := filepath.Join(t.TempDir(), "legion.yaml")
			if row.held {
				if err := syscall.Mkfifo(config, 0o600); err != nil {
					t.Fatal(err)
				}
			} else if err := os.WriteFile(config, []byte(body), 0o600); err != nil {
				t.Fatal(err)
			}
			command := exec.Command(legiond, "start", "--config", config)
			command.Env = append(os.Environ(), "XDG_STATE_HOME="+t.TempDir(), testHeldLinesEnv+"="+row.grace.String()+" "+row.stop.String())
			var logs testlog.Buffer
			command.Stdout, command.Stderr = &logs, &logs
			if err := command.Start(); err != nil {
				t.Fatalf("start legiond: %v", err)
			}
			exited := make(chan struct{})
			go func() {
				_ = command.Wait()
				close(exited)
			}()
			t.Cleanup(func() {
				_ = command.Process.Kill()
				<-exited
			})
			running := func() bool {
				select {
				case <-exited:
					t.Fatalf("legiond start exited before its signal: %s", logs.String())
				default:
				}
				return true
			}
			var writer *os.File
			if row.held {
				writer = testwait.Until(t, "legiond start to open its configuration's FIFO", func() (*os.File, bool) {
					file, err := os.OpenFile(config, os.O_WRONLY|syscall.O_NONBLOCK, 0)
					return file, running() && err == nil
				})
			} else {
				testwait.Eventually(t, "legiond start to serve", func() bool { return running() && strings.Contains(logs.String(), standInServes) })
			}
			if row.failsBefore > 0 {
				if err := command.Process.Signal(syscall.SIGUSR2); err != nil {
					t.Fatalf("fail legiond start's stand-in: %v", err)
				}
				testwait.Eventually(t, "legiond start's stand-in to begin its stop", func() bool { return running() && strings.Contains(logs.String(), standInStopBegins) })
				failed := time.Now()
				testwait.Eventually(t, "the stop the Serve failure began to run until its signal", func() bool { return running() && time.Since(failed) >= row.failsBefore })
			}
			signalled := time.Now()
			if err := command.Process.Signal(row.signal); err != nil {
				t.Fatalf("signal legiond start: %v", err)
			}
			if row.held {
				testwait.Eventually(t, "the start held past its signal", func() bool { return time.Since(signalled) >= heldStart })
				if _, err := writer.Write([]byte(body)); err != nil {
					t.Fatal(err)
				}
				if err := writer.Close(); err != nil {
					t.Fatal(err)
				}
			}
			testwait.Receive(t, "legiond start to exit after its signal", exited)
			want := 0
			if row.failsBefore > 0 {
				want = 1
			}
			if code := command.ProcessState.ExitCode(); code != want {
				t.Fatalf("legiond start exited %d after its %s, want %d: %s", code, row.signal, want, logs.String())
			}
			began := loggedTime(t, logs.String(), standInStopBegins)
			arrived := loggedTime(t, logs.String(), signalArrived)
			at := loggedTime(t, logs.String(), startReturned)
			end := began.Add(failedWrite)
			if row.signal == syscall.SIGTERM {
				end = arrived.Add(row.grace - exitAfter)
			}
			if row.failsBefore > 0 && began.Add(failedWrite).Before(end) {
				end = began.Add(failedWrite)
			}
			t.Logf("legiond start exited %s after its %s arrived, %s after its stop window's end", at.Sub(arrived), row.signal, at.Sub(end))
			if at.Before(end) || !at.Before(end.Add(lateExit)) {
				t.Fatalf("legiond start exited %s after its %s arrived, want from %s to %s: %s", at.Sub(arrived), row.signal, end.Sub(arrived), end.Add(lateExit).Sub(arrived), logs.String())
			}
		})
	}
}

func TestAStartsLinesCarryTheDaemonProgramAndTheConfiguredProject(t *testing.T) {
	t.Parallel()
	const project = "STAMP"
	config := filepath.Join(t.TempDir(), "legion.yaml")
	body := fmt.Sprintf("project: %s\nport: 13370\npostgres_dsn: postgres://127.0.0.1:1/legion\nstate_dir: %s\n", project, testtmp.Dir(t, control.SocketName))
	if err := os.WriteFile(config, []byte(body), 0o600); err != nil {
		t.Fatal(err)
	}
	command := exec.CommandContext(testwait.Context(t), legiondBesideALegion(t), "start", "--config", config)
	command.Env = append(os.Environ(), "XDG_STATE_HOME="+t.TempDir(), testOneLineEnv+"=1")
	var logs testlog.Buffer
	command.Stderr = &logs
	if err := command.Run(); err != nil {
		t.Fatalf("legiond start: %v: %s", err, logs.String())
	}
	var written []map[string]any
	for line := range strings.Lines(logs.String()) {
		var entry map[string]any
		if json.Unmarshal([]byte(line), &entry) == nil && entry["event"] == "envoy.jetstream_api_error" && entry["caller"] == standInLineCaller {
			written = append(written, entry)
		}
	}
	if len(written) != 1 || written[0]["program"] != "daemon" || written[0]["replica"] != project {
		t.Fatalf("legiond start wrote the stand-in's lines %v, want one of program daemon and replica %s: %s", written, project, logs.String())
	}
}

func TestLegiondCopyRefusesEitherMarkerWhenPresent(t *testing.T) {
	for _, name := range []string{testHeldLinesEnv, testOneLineEnv} {
		t.Setenv(name, "")
		if err := os.Unsetenv(name); err != nil {
			t.Fatal(err)
		}
	}
	if err := legiondCopyRefusal(); err != nil {
		t.Fatalf("copy refused without either marker: %v", err)
	}
	for _, name := range []string{testHeldLinesEnv, testOneLineEnv} {
		for _, row := range []struct{ name, value string }{
			{name: "empty"},
			{name: "nonempty", value: "child"},
		} {
			t.Run(name+"/"+row.name, func(t *testing.T) {
				t.Setenv(name, row.value)
				if err := legiondCopyRefusal(); err == nil {
					t.Errorf("copy permitted with %s present as %q", name, row.value)
				}
				if err := os.Unsetenv(name); err != nil {
					t.Fatal(err)
				}
				if err := legiondCopyRefusal(); err != nil {
					t.Fatalf("copy refused after removing %s: %v", name, err)
				}
			})
		}
	}
}

func legiondBesideALegion(t *testing.T) string {
	t.Helper()
	if err := legiondCopyRefusal(); err != nil {
		t.Fatal(err)
	}
	self, err := os.Executable()
	if err != nil {
		t.Fatal(err)
	}
	src, err := os.Open(self)
	if err != nil {
		t.Fatal(err)
	}
	defer src.Close()
	dir := t.TempDir()
	legiond := filepath.Join(dir, "legiond")
	if err := programfile.Write(legiond, os.O_EXCL, 0o700, src); err != nil {
		t.Fatalf("copy this test binary as legiond: %v", err)
	}
	if err := execfile.Write(filepath.Join(dir, "legion"), []byte("#!/bin/sh\nexit 1\n"), 0o700); err != nil {
		t.Fatalf("write the legion beside it: %v", err)
	}
	return legiond
}

func legiondCopyRefusal() error {
	for _, name := range []string{testHeldLinesEnv, testOneLineEnv} {
		if _, ok := os.LookupEnv(name); ok {
			return fmt.Errorf("refuse to copy this test binary as legiond while %s is present: this build may be missing the TestMain that runs legiond, so another copy would run the tests again; or a parent test set the marker before copying; start copies before setting the marker", name)
		}
	}
	return nil
}

func loggedTime(t *testing.T, logs, marker string) time.Time {
	t.Helper()
	for line := range strings.Lines(logs) {
		if stamp, ok := strings.CutPrefix(strings.TrimSpace(line), marker); ok {
			at, err := time.Parse(time.RFC3339Nano, stamp)
			if err != nil {
				t.Fatalf("read the time of %q: %v", line, err)
			}
			return at
		}
	}
	t.Fatalf("legiond start wrote no line that begins %q: %s", marker, logs)
	return time.Time{}
}

const (
	standInServes     = "legion daemon stand-in serves until its stop"
	standInStop       = 3 * time.Second
	standInStopBegins = "legion daemon stand-in's stop begins at "
	signalArrived     = "legiond start's stop window took a signal that arrived at "
	startReturned     = "legiond start returned at "
)

func startWithItsLinesHeld(graceAndStop string) int {
	logs := os.Stderr
	graceValue, stopValue, _ := strings.Cut(graceAndStop, " ")
	grace, graceErr := time.ParseDuration(graceValue)
	ownStop, stopErr := time.ParseDuration(stopValue)
	if graceErr != nil || stopErr != nil || grace <= 0 || ownStop <= 0 {
		fmt.Fprintf(logs, "TestMain: %s is %q, which is not a grace and the stand-in's stop\n", testHeldLinesEnv, graceAndStop)
		return 2
	}
	runDaemon = func(ctx context.Context, _ config.Config, log *slog.Logger, _ net.Listener, _, _ string, stopBegan func()) error {
		failure := make(chan os.Signal, 1)
		signal.Notify(failure, syscall.SIGUSR2)
		log.Info(standInServes)
		var served error
		select {
		case <-ctx.Done():
		case <-failure:
			served = errors.New("serve the API on the stand-in's address: its socket failed")
		}
		began := time.Now()
		stopBegan()
		fmt.Fprintf(logs, "%s%s\n", standInStopBegins, began.Format(time.RFC3339Nano))
		lines := time.NewTicker(100 * time.Millisecond)
		defer lines.Stop()
		stopped := time.After(ownStop)
		for {
			select {
			case <-stopped:
				return served
			case <-lines.C:
				eventline.APIErrorCode("standInStop", "CONSUMER.INFO", 10014)
			}
		}
	}
	read, held, err := eventlinetest.FullPipe()
	if err != nil {
		fmt.Fprintln(logs, "TestMain: hold the Log's output:", err)
		return 2
	}
	os.Stderr = held
	ctx, stop := signal.NotifyContext(context.Background(), os.Interrupt, syscall.SIGTERM)
	kill := killAfterSIGTERM(ctx, grace)
	startLines.Watch(ctx, func(arrived time.Time) time.Time {
		fmt.Fprintf(logs, "%s%s\n", signalArrived, arrived.Format(time.RFC3339Nano))
		return kill(arrived)
	})
	code := run(ctx, os.Args[1:], os.Stdin, os.Stdout, logs)
	fmt.Fprintf(logs, "%s%s\n", startReturned, time.Now().Format(time.RFC3339Nano))
	stop()
	runtime.KeepAlive(read)
	return code
}

const standInLineCaller = "standInLine"

func startWritingOneLine() int {
	runDaemon = func(context.Context, config.Config, *slog.Logger, net.Listener, string, string, func()) error {
		eventline.APIErrorCode(standInLineCaller, "CONSUMER.INFO", 10014)
		return nil
	}
	return Main(os.Args[1:], os.Stdin, os.Stdout, os.Stderr)
}
