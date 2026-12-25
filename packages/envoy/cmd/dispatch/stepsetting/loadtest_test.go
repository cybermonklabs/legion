package stepsetting

import (
	"context"
	"encoding/json"
	"fmt"
	"os"
	"os/exec"
	"path/filepath"
	"testing"

	"github.com/sjawhar/envoy/internal/testwait"
)

// The stack starts from a migrated empty dispatch_seed in place of stack.sh seed, whose writes take
// tens of minutes and have no bearing on the server's start: reset installs the commit trigger on
// its copy of that template before Dispatch starts, which needs the migrated schema.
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
	run := func(ctx context.Context, args ...string) error {
		command := exec.CommandContext(ctx, "bash", append([]string{filepath.Join(root, "packages/envoy/loadtest/stack.sh")}, args...)...)
		command.Env = childEnv("LOADTEST_ROOT="+loadtestRoot, "LOADTEST_PG_BINDIR="+pgbin, "LOADTEST_BINARIES="+binaries)
		if out, err := command.CombinedOutput(); err != nil {
			return fmt.Errorf("stack.sh %s: %w\n%s", args[0], err, lastLines(string(out), 80))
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
		if _, err := os.Stat(filepath.Join(loadtestRoot, "stack.json")); err == nil {
			if err := run(context.Background(), "stop"); err != nil {
				t.Error(err)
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
	psql := exec.CommandContext(testwait.Context(t), filepath.Join(pgbin, "psql"), "-X", "-q", "-v", "ON_ERROR_STOP=1",
		"-h", "127.0.0.1", "-p", fmt.Sprint(recorded.Ports.Postgres), "-U", "postgres", "-d", "postgres",
		"-c", "create database dispatch_seed strategy file_copy")
	psql.Env = childEnv()
	if out, err := psql.CombinedOutput(); err != nil {
		t.Fatalf("the stack's Postgres refused the empty seed database: %v\n%s", err, out)
	}
	migrate := exec.CommandContext(testwait.Context(t), filepath.Join(loadtestRoot, "bin", "envoy-dispatch"), "migrate")
	migrate.Env = []string{
		"PATH=/usr/local/bin:/usr/bin:/bin",
		"HOME=" + scratch,
		"TMPDIR=" + scratch,
		fmt.Sprintf("DATABASE_URL=postgres://postgres@127.0.0.1:%d/dispatch_seed?sslmode=disable", recorded.Ports.Postgres),
	}
	if out, err := migrate.CombinedOutput(); err != nil {
		t.Fatalf("the stack's envoy-dispatch migrate on the empty seed database: %v\n%s", err, lastLines(string(out), 80))
	}
	stack("reset", filepath.Join(scratch, "dispatch.log"))
	requireStepOff(t, fmt.Sprintf("http://127.0.0.1:%d", recorded.Ports.Dispatch))
}
