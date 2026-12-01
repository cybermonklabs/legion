package daemon

import (
	"log/slog"
	"os"
	"os/exec"
	"path/filepath"
	"reflect"
	"strings"
	"testing"

	"github.com/sjawhar/legion/daemon/internal/bootprobe"
	"github.com/sjawhar/legion/daemon/internal/config"
	"github.com/sjawhar/legion/daemon/internal/fixtureenv"
	"github.com/sjawhar/legion/daemon/internal/procgroup"
	"github.com/sjawhar/legion/daemon/internal/runtime/shellprefix"
	"github.com/sjawhar/legion/daemon/internal/testlog"
	"github.com/sjawhar/legion/daemon/internal/testtmp"
)

// fakeAnswerSystemdRun installs a systemd-run executable on PATH. It records real invocations,
// requires the scope properties, and answers only the command that reads the cgroup files.
func fakeAnswerSystemdRun(t *testing.T, probe string) (path, calls string) {
	t.Helper()
	dir := t.TempDir()
	calls = filepath.Join(dir, "calls")
	path = writeAnswerExecutable(t, dir, "systemd-run", `
		[ "$#" -ge 10 ] || exit 90
		[ "$1 $2 $3 $4 $5 $6 $7 $8 $9" = '--user --scope --quiet --collect -p MemoryMax=2G -p MemorySwapMax=0 --' ] || exit 91
		shift 9
		case "$3" in
			*'/sys/fs/cgroup'*'/memory.max'*'/proc/self/cgroup'*)
				printf '%s\n' probe >> `+shellprefix.Literal(calls)+`
				`+probe+`
				;;
		esac
		printf '%s\n' scope >> `+shellprefix.Literal(calls)+`
		exec "$@"
	`)
	t.Setenv("PATH", dir+string(os.PathListSeparator)+os.Getenv("PATH"))
	return path, calls
}

// TestAProbeThatReadsTwoGiBTurnsTheMemoryScopeOn requires the exact command line. It also checks
// the boot version read and an answer both run with the same scope properties.
func TestAProbeThatReadsTwoGiBTurnsTheMemoryScopeOn(t *testing.T) {
	// Not parallel: it puts the fake systemd-run on the process's PATH.
	fixtureenv.Unset(t, kubernetesServiceHost)
	path, calls := fakeAnswerSystemdRun(t, "echo 2147483648; exit")
	cfg := config.Config{Answers: &config.Answers{}}
	w := workflowRuntime{log: quietLogger()}
	w.checkAnswersHost(t.Context(), cfg, answerTestEnv(answerOMPFixture(t)), os.LookupEnv, bootprobe.ImageReport{}, answerLaunchOptions{})
	if w.answers == nil || w.answers.host.Release != fixtureOMPVersion {
		t.Fatalf("scoped release read failed: %+v", w.answers)
	}
	cmd := exec.CommandContext(t.Context(), "/bin/echo", "original argument")
	cmd.Env = []string{"ONLY_FOR_COMMAND=yes"}
	procgroup.Configure(cmd)
	if err := procgroup.Run(cmd, w.answers.start); err != nil {
		t.Fatal(err)
	}
	want := []string{path, "--user", "--scope", "--quiet", "--collect", "-p", "MemoryMax=2G", "-p", "MemorySwapMax=0", "--", "/bin/echo", "original argument"}
	if !reflect.DeepEqual(cmd.Args, want) || cmd.Path != path {
		t.Fatalf("starter ran %q with %q; want %q", cmd.Path, cmd.Args, want)
	}
	if body, err := os.ReadFile(calls); err != nil || string(body) != "probe\nscope\nscope\n" {
		t.Fatalf("systemd-run calls = %q, %v; want one probe and two scoped commands", body, err)
	}
}

// TestAProbeThatFailsOrReadsAnotherValueRunsOhMyPiWithNoScopeAndSaysSo holds boot and config
// check to the same fallback, for an execution error and for each wrong memory.max reading.
func TestAProbeThatFailsOrReadsAnotherValueRunsOhMyPiWithNoScopeAndSaysSo(t *testing.T) {
	// Not parallel: it puts the fake systemd-run on the process's PATH.
	fixtureenv.Unset(t, kubernetesServiceHost)
	for _, row := range []struct{ name, probe, why string }{
		{"fails", "echo 'fixture: no user manager' >&2; exit 12", "fixture: no user manager"},
		{"max", "echo max; exit", `memory.max is "max"`},
		{"another_number", "echo 3145728; exit", `memory.max is "3145728"`},
	} {
		t.Run(row.name, func(t *testing.T) {
			_, calls := fakeAnswerSystemdRun(t, row.probe)
			cfg := config.Config{Answers: &config.Answers{}}
			var logs testlog.Buffer
			w := workflowRuntime{log: slog.New(slog.NewJSONHandler(&logs, nil))}
			omp := answerOMPFixture(t)
			w.checkAnswersHost(t.Context(), cfg, answerTestEnv(omp), os.LookupEnv, bootprobe.ImageReport{}, answerLaunchOptions{})
			if w.answers == nil || w.answers.host.Release != fixtureOMPVersion {
				t.Fatalf("plain Oh My Pi release read failed: %+v", w.answers)
			}
			cmd := exec.CommandContext(t.Context(), omp, "--version")
			procgroup.Configure(cmd)
			if err := procgroup.Run(cmd, w.answers.start); err != nil || cmd.Path != omp {
				t.Fatalf("starter ran %s, %v; want unwrapped %s", cmd.Path, err, omp)
			}
			const message = "answers: each answer's Oh My Pi shares the daemon's memory"
			lines := loggedMessages(t, logs.String(), message)
			if len(lines) != 1 || lines[0]["msg"] != message || !strings.Contains(lines[0]["why"].(string), row.why) {
				t.Fatalf("boot log = %v; want one %q warning with %q", lines, message, row.why)
			}
			t.Setenv("LEGION_OMP_PATH", omp)
			if line, ok := CheckAnswerStatus(t.Context(), cfg, os.LookupEnv).AnswersMemoryLine(); !ok || !strings.HasPrefix(line, message+": ") || !strings.Contains(line, row.why) {
				t.Fatalf("config check line = %q, %t; want %q with %q", line, ok, message, row.why)
			}
			if body, err := os.ReadFile(calls); err != nil || string(body) != "probe\nprobe\n" {
				t.Fatalf("systemd-run calls = %q, %v; want only the two probes", body, err)
			}
		})
	}
}

// TestWithARunnerSocketNeitherTheProbeNorTheScopeRuns leaves a scope-capable command on PATH.
// Boot and config check must not use it, and boot still reads Oh My Pi through the relay.
func TestWithARunnerSocketNeitherTheProbeNorTheScopeRuns(t *testing.T) {
	// Not parallel: it puts the fake systemd-run on the process's PATH.
	fixtureenv.Unset(t, kubernetesServiceHost)
	_, calls := fakeAnswerSystemdRun(t, "echo 2147483648; exit")
	socket := testtmp.Socket(t, "runner.sock")
	runnerFixture(t, socket)
	cfg := config.Config{Answers: &config.Answers{RunnerSocket: socket}}
	w := workflowRuntime{log: quietLogger()}
	w.checkAnswersHost(t.Context(), cfg, answerTestEnv(answerOMPFixture(t)), os.LookupEnv, bootprobe.ImageReport{}, answerLaunchOptions{legion: relayExecutable(t)})
	if w.answers == nil || w.answers.host.Release != fixtureOMPVersion {
		t.Fatalf("runner launch failed: %+v", w.answers)
	}
	if line, ok := CheckAnswerStatus(t.Context(), cfg, os.LookupEnv).AnswersMemoryLine(); ok || line != "" {
		t.Fatalf("config check unexpectedly reported memory sharing: %q", line)
	}
	if body, err := os.ReadFile(calls); !os.IsNotExist(err) {
		t.Fatalf("systemd-run was touched with runner set: %q, %v", body, err)
	}
}
