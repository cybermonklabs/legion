package main

import (
	"context"
	"errors"
	"fmt"
	"io"
	"maps"
	"net/http"
	"net/http/httptest"
	"os"
	"runtime"
	"slices"
	"strings"
	"sync/atomic"
	"syscall"
	"testing"
	"time"

	"github.com/cybermonklabs/legion/packages/envoy/internal/cmdtest"
	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/accesslog"
	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/store/storetest"
	"github.com/cybermonklabs/legion/packages/envoy/internal/testwait"
)

type fillablePipe struct {
	read, write *os.File
	filler      int
	copied      <-chan struct{}
}

func newFillablePipe(t *testing.T) *fillablePipe {
	t.Helper()
	if runtime.GOOS != "linux" {
		t.Skip("the test fills Dispatch's standard error through /proc/self/fd")
	}
	read, write, err := os.Pipe()
	if err != nil {
		t.Fatalf("make Dispatch's standard-error pipe: %v", err)
	}
	t.Cleanup(func() { _, _ = read.Close(), write.Close() })
	filler, err := syscall.Open(fmt.Sprintf("/proc/self/fd/%d", write.Fd()), syscall.O_WRONLY|syscall.O_NONBLOCK|syscall.O_CLOEXEC, 0)
	if err != nil {
		t.Fatalf("open Dispatch's standard-error pipe to fill it: %v", err)
	}
	pipe := &fillablePipe{read: read, write: write, filler: filler}
	t.Cleanup(func() { _ = pipe.closeFiller() })
	return pipe
}

func (f *fillablePipe) closeFiller() error {
	if f.filler < 0 {
		return nil
	}
	filler := f.filler
	f.filler = -1
	return syscall.Close(filler)
}

func (f *fillablePipe) follow(p *dispatchProcess) {
	copied := make(chan struct{})
	f.copied = copied
	go func() {
		defer close(copied)
		_, _ = io.Copy(p.Output, f.read)
	}()
}

func (f *fillablePipe) block(t *testing.T) {
	t.Helper()
	if err := f.read.SetReadDeadline(time.Now()); err != nil {
		t.Fatalf("stop reading Dispatch's standard error: %v", err)
	}
	testwait.Receive(t, "the last read of Dispatch's standard error before the hold", f.copied)
	f.fill(t)
}

func (f *fillablePipe) fill(t *testing.T) (took int) {
	t.Helper()
	for {
		_, err := syscall.Write(f.filler, []byte("\n"))
		switch {
		case err == nil:
			took++
		case errors.Is(err, syscall.EAGAIN):
			return took
		case !errors.Is(err, syscall.EINTR):
			t.Fatalf("fill Dispatch's standard-error pipe: %v", err)
		}
	}
}

func (f *fillablePipe) resume(t *testing.T, p *dispatchProcess) {
	t.Helper()
	if err := f.read.SetReadDeadline(time.Time{}); err != nil {
		t.Fatalf("read Dispatch's standard error again: %v", err)
	}
	f.follow(p)
}

func TestAFullLogPipeHoldsNoReadThatEnrollsTheBrokerSession(t *testing.T) {
	t.Parallel()
	pipe := newFillablePipe(t)
	database := storetest.Open(t)
	var brokerReads atomic.Int32
	github := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.Header.Get("Authorization") == "Bearer "+comparisonTestToken {
			brokerReads.Add(1)
		}
		http.NotFound(w, r)
	}))
	t.Cleanup(github.Close)
	podToken := comparisonPodToken("blocked-log-reader")
	p := startDispatchProcessWith(t, databaseURLOf(t, database), dispatchOptions{
		Env: map[string]string{
			"DISPATCH_SERVER_URL":                       "http://127.0.0.1",
			"DISPATCH_GITHUB_API_BASE":                  github.URL,
			"DISPATCH_AGENT_SECRETS_URL":                windowTestReadBroker(t, podToken),
			"DISPATCH_AGENT_SECRETS_ACCOUNT_TOKEN_FILE": writeFile(t, "projected-token", podToken),
			"DISPATCH_GITHUB_READ_BROKER_PROFILE":       comparisonTestProfile,
			"DISPATCH_GITHUB_READ_BROKER_SERVICE":       comparisonTestService,
			"DISPATCH_GITHUB_READ_REPOSITORY":           windowOffRepo,
		},
		Stderr: pipe.write,
	})
	pipe.follow(p)
	p.waitHealthy(t)
	server := &rulesServer{process: p, database: database}
	server.project(t, "FLP", windowOffRepo)
	issue := server.issue(t, "FLP", "A broker session behind a full log pipe", "", rulesCheckBlock("c-pipe", "", "The server builds at the head."))

	pipe.block(t)
	if early := brokerReads.Load(); early != 0 {
		t.Fatalf("GitHub took %d reads with the broker's token before the log pipe was full, want the session unenrolled until then", early)
	}
	answered, cancel := context.WithTimeout(t.Context(), 15*time.Second)
	defer cancel()
	answer, err := p.trySendWithin(answered, http.MethodPost, "/api/v1/issues/"+issue+"/results/dry-run",
		encodedBody(t, map[string]string{"check": "c-pipe", "verdict": "fail", "commit": strings.Repeat("c", 40)}), asUser(dispatchTestLogin))
	if err != nil || answer.status != http.StatusOK {
		t.Errorf("a result's dry run that enrolls the broker session answered %d (%v), want 200: %s", answer.status, err, answer.body)
	}
	if brokerReads.Load() == 0 {
		t.Error("GitHub took no read with the broker's token, so the dry run enrolled no session")
	}

	p.Terminate(t)
	select {
	case <-p.Exited:
	case <-time.After(stopGrace):
		t.Fatalf("Dispatch still ran %s after SIGTERM, with its log pipe full", stopGrace)
	}
	if code := p.Cmd.ProcessState.ExitCode(); code != 0 {
		t.Errorf("Dispatch exited %d after SIGTERM, want 0", code)
	}
}

func serveFailureCommand() cmdtest.Command {
	return cmdtest.Command{Name: "envoy-dispatch-serve-failure", Flags: []string{
		"-tags", serverTag, "-ldflags", "-X main.serveFailureBuild=on",
	}}
}

func TestAStopBeforeTheRoutesOpenKeepsItsLinesPastAFullLogQueue(t *testing.T) {
	t.Parallel()
	stopLines := []lineWant{
		logLine("dispatch embedqueue: stopped holding the queue").at("INFO"),
		logLine("dispatch: deregistered this server process").at("INFO"),
	}
	for _, row := range []struct {
		name    string
		command cmdtest.Command
		stop    syscall.Signal
		code    int
		lines   []lineWant
	}{
		{
			name: "SIGTERM", command: cmdtest.Command{Name: "envoy-dispatch", Flags: []string{"-tags", serverTag}}, stop: syscall.SIGTERM,
			lines: append(slices.Clone(stopLines), logLine("dispatch: stopped before opening application routes").at("INFO")),
		},
		{name: "a Serve failure with no signal", command: serveFailureCommand(), stop: syscall.SIGUSR2, code: 1, lines: stopLines},
	} {
		t.Run(row.name, func(t *testing.T) {
			t.Parallel()
			pipe := newFillablePipe(t)
			database := storetest.Open(t)
			env := stepEnvironment(t, database)
			binary := cmdtest.BuildCommand(t, row.command)
			releaseProcessExit(t, startForReleaseBuild(t, binary, env, "migrate"), 0)
			migrateSQL(t, database, `
				update search_upkeep_state set marking = true, activated_at = now() where id;
				create function forget_dashboard_builds() returns trigger language plpgsql as
					$$ begin delete from dashboard_builds; return null; end $$;
				create constraint trigger forget_dashboard_builds after insert on server_processes
					deferrable initially deferred for each row execute function forget_dashboard_builds()`)
			maps.Copy(env, startAzureEmbeddingsFake(t).settings("embed-x"))
			p := startDispatchProcessWith(t, databaseURLOf(t, database), dispatchOptions{
				Binary: binary, WebDist: env["DISPATCH_WEB_DIST"], Env: env, Stderr: pipe.write,
			})
			pipe.follow(p)
			p.awaitLoggedLine(t, queueHoldLine)
			waitReadyz(t, p, "assets")

			pipe.block(t)
			if err := pipe.closeFiller(); err != nil {
				t.Fatalf("close Dispatch's standard-error filler: %v", err)
			}
			dropped := diagnosticLinesMetric + `{outcome="` + accesslog.LineDropped + `"}`
			testwait.Eventually(t, "the diagnostic queue to drop a line", func() bool {
				if _, err := database.Pool.Exec(t.Context(), `select pg_notify('dispatch_test_hooks', n::text) from generate_series(1, 1024) n`); err != nil {
					t.Fatalf("send Dispatch notifications it logs: %v", err)
				}
				return metricSample(t, scrapeMetrics(t, p), dropped) > 0
			})
			if err := p.Cmd.Process.Signal(row.stop); err != nil {
				t.Fatalf("send Dispatch %s: %v", row.stop, err)
			}
			testwait.Eventually(t, "the stopped server to leave the registry", func() bool {
				return migrateRead[int](t, database, `select count(*) from server_processes`) == 0
			})

			pipe.resume(t, p)
			p.WaitExit(t, row.stop.String()+", once its standard error was read again")
			testwait.Receive(t, "the end of Dispatch's standard error", pipe.copied)
			if code := p.Cmd.ProcessState.ExitCode(); code != row.code {
				t.Errorf("Dispatch exited %d after %s, want %d", code, row.stop, row.code)
			}
			output := p.Output.String()
			for _, line := range row.lines {
				if !line.in(output) {
					t.Errorf("Dispatch's standard error lacks %s", line)
				}
			}
		})
	}
}
