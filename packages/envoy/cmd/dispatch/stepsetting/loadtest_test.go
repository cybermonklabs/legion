package stepsetting

import (
	"context"
	"encoding/json"
	"fmt"
	"os"
	"os/exec"
	"path/filepath"
	"syscall"
	"testing"
	"time"

	"github.com/sjawhar/envoy/internal/testwait"
)

func TestDispatchFromTheLoadTestStackAnswersTheStepOff(t *testing.T) {
	root := checkout(t)
	bundle, stepBinaries := runfile(t, "STEPSETTING_DEV_STACK_BIN"), runfile(t, "STEPSETTING_BINARIES")
	natsServer := runfile(t, "STEPSETTING_NATS_SERVER")
	pgbin := tool(t, "PGBIN")
	scratch := t.TempDir()
	binaries := filepath.Join(scratch, "binaries")
	if err := os.Mkdir(binaries, 0o755); err != nil {
		t.Fatal(err)
	}
	for name, path := range map[string]string{
		"envoy-dispatch":  filepath.Join(bundle, "dispatch"),
		"envoy-listener":  filepath.Join(bundle, "listener"),
		"dev-oidc-issuer": filepath.Join(bundle, "dev-oidc-issuer"),
		"fixturebuckets":  filepath.Join(bundle, "fixturebuckets"),
		"loadgen":         filepath.Join(stepBinaries, "loadgen"),
		"nats-server":     natsServer,
	} {
		if err := os.Symlink(path, filepath.Join(binaries, name)); err != nil {
			t.Fatal(err)
		}
	}
	loadtestRoot := filepath.Join(scratch, "root")
	runCommand := func(ctx context.Context, stage string, command *exec.Cmd) error {
		t.Helper()
		began := time.Now()
		bound := "no bound"
		if end, ok := ctx.Deadline(); ok {
			bound = fmt.Sprintf("%s left of the bound ending at %s", end.Sub(began), end.UTC().Format(time.RFC3339Nano))
		}
		t.Logf("%s: started at %s, %s", stage, began.UTC().Format(time.RFC3339Nano), bound)
		command.WaitDelay = testwait.CleanupShare()
		out, err := command.CombinedOutput()
		t.Logf("%s: took %s, context %v, result %v; its whole output:\n%s", stage, time.Since(began), ctx.Err(), err, out)
		return err
	}
	run := func(ctx context.Context, args ...string) error {
		command := exec.CommandContext(ctx, "bash", append([]string{filepath.Join(root, "packages/envoy/loadtest/stack.sh")}, args...)...)
		command.Env = childEnv("LOADTEST_ROOT="+loadtestRoot, "LOADTEST_PG_BINDIR="+pgbin, "LOADTEST_BINARIES="+binaries)
		if err := runCommand(ctx, "stack.sh "+args[0], command); err != nil {
			return fmt.Errorf("stack.sh %s: %w", args[0], err)
		}
		return nil
	}
	stack := func(args ...string) {
		t.Helper()
		if err := run(testwait.Context(t), args...); err != nil {
			t.Fatal(err)
		}
	}
	t.Cleanup(func() {
		type childLog struct {
			path string
			out  []byte
		}
		var logs []childLog
		for _, pattern := range []string{
			filepath.Join(loadtestRoot, "logs", "*"),
			filepath.Join(loadtestRoot, "pg", "log", "*"),
			filepath.Join(scratch, "dispatch.log"),
		} {
			paths, err := filepath.Glob(pattern)
			if err != nil {
				t.Error(err)
				continue
			}
			for _, path := range paths {
				out, err := os.ReadFile(path)
				if err != nil {
					t.Error(err)
					continue
				}
				logs = append(logs, childLog{path: path, out: out})
			}
		}
		dumpLogs := func() {
			t.Helper()
			for _, log := range logs {
				t.Logf("%s:\n%s", log.path, log.out)
			}
			logs = nil
		}
		if t.Failed() {
			dumpLogs()
		}
		if _, err := os.Stat(filepath.Join(loadtestRoot, "stack.json")); err == nil {
			end := time.Now().Add(testwait.Margin())
			if giveUp, bounded := testwait.GiveUpAt(t); bounded {
				end = testwait.DeadlineGivingUpAt(giveUp).Add(-testwait.CleanupShare())
			}
			ctx, cancel := context.WithDeadline(context.Background(), end)
			defer cancel()
			if err := run(ctx, "stop"); err != nil {
				t.Error(err)
				dumpLogs()
			}
		}
	})
	stack("setup")
	stack("start")
	var recorded struct {
		Ports struct {
			Postgres int `json:"postgres"`
			Dispatch int `json:"dispatch"`
		} `json:"ports"`
	}
	text, err := os.ReadFile(filepath.Join(loadtestRoot, "stack.json"))
	if err != nil {
		t.Fatal(err)
	}
	if err := json.Unmarshal(text, &recorded); err != nil {
		t.Fatalf("stack.json: %v", err)
	}
	ctx := testwait.Context(t)
	psql := exec.CommandContext(ctx, filepath.Join(pgbin, "psql"), "-X", "-q", "-v", "ON_ERROR_STOP=1",
		"-h", "127.0.0.1", "-p", fmt.Sprint(recorded.Ports.Postgres), "-U", "postgres", "-d", "postgres",
		"-c", "create database dispatch_seed strategy file_copy")
	psql.Env = childEnv()
	if err := runCommand(ctx, "create dispatch_seed", psql); err != nil {
		t.Fatalf("the stack's Postgres refused the empty seed database: %v", err)
	}
	migrate := exec.CommandContext(ctx, filepath.Join(loadtestRoot, "bin", "envoy-dispatch"), "migrate")
	migrate.Env = []string{
		"PATH=/usr/local/bin:/usr/bin:/bin",
		"HOME=" + scratch,
		"TMPDIR=" + scratch,
		"GOTRACEBACK=all",
		fmt.Sprintf("DATABASE_URL=postgres://postgres@127.0.0.1:%d/dispatch_seed?sslmode=disable", recorded.Ports.Postgres),
	}
	migrate.Cancel = func() error { return migrate.Process.Signal(syscall.SIGQUIT) }
	if err := runCommand(ctx, "migrate dispatch_seed", migrate); err != nil {
		t.Fatalf("the stack's envoy-dispatch migrate on the empty seed database: %v", err)
	}
	stack("reset", filepath.Join(scratch, "dispatch.log"))
	requireStepOff(t, fmt.Sprintf("http://127.0.0.1:%d", recorded.Ports.Dispatch))
}
