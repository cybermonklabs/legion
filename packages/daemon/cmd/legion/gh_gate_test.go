package main

import (
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"testing"

	"github.com/sjawhar/legion/daemon/internal/execfile"
	"github.com/sjawhar/legion/daemon/internal/paneuser"
	"github.com/sjawhar/legion/daemon/internal/runtime/workerbin"
	"github.com/sjawhar/legion/daemon/internal/testwait"
)

// ghGateStandIn writes a gh that answers its help from the saved pages and prints each other
// call's arguments, one per line, so a test sees whether the gate ran it and with what.
func ghGateStandIn(t *testing.T, dir string) string {
	t.Helper()
	help, err := filepath.Abs(ghHelpDir)
	if err != nil {
		t.Fatal(err)
	}
	gh := filepath.Join(dir, "gh")
	if err := execfile.Write(gh, []byte(ghStandInHelp(help)+"printf '<%s>\\n' \"$@\"\n"), 0o700); err != nil {
		t.Fatal(err)
	}
	return gh
}

// testGhGate runs gh as the shell finds it under path, as an agent's gh does, and checks that
// both watches are refused without running the real gh, and that a single read runs it once.
func testGhGate(t *testing.T, path string, env []string) {
	t.Helper()
	run := func(t *testing.T, args ...string) (code int, stdout, stderr string) {
		t.Helper()
		cmd := exec.CommandContext(testwait.Context(t), "/bin/sh", append([]string{"-c", `gh "$@"`, "sh"}, args...)...)
		cmd.Dir = t.TempDir()
		cmd.Env = append([]string{"HOME=" + cmd.Dir, "PATH=" + path}, env...)
		return runLegionCommand(t, cmd, "")
	}
	const runTopic, checksTopic = "notifications.github.<owner>.<repo>.workflow.<file>.completed", "notifications.github.<owner>.<repo>.pr.<n>.checks"
	for _, tc := range []struct {
		name  string
		args  []string
		topic string
	}{
		{"run watch", []string{"run", "watch", "42", "-R", "acme/widgets"}, runTopic},
		{"run watch in the current repository", []string{"run", "watch", "42"}, runTopic},
		{"pr checks --watch", []string{"pr", "checks", "1", "-R", "acme/widgets", "--watch"}, checksTopic},
		{"pr checks --watch=true", []string{"pr", "checks", "1", "--watch=true", "-i", "5"}, checksTopic},
	} {
		t.Run("refused: "+tc.name, func(t *testing.T) {
			code, stdout, stderr := run(t, tc.args...)
			if code != 2 || stdout != "" {
				t.Errorf("gh %q = exit %d, stdout %q; want exit 2 and no run of the real gh", tc.args, code, stdout)
			}
			if !strings.Contains(stderr, tc.topic) || !strings.Contains(stderr, "so it sends nothing") {
				t.Errorf("gh %q's refusal = %q; want it to name the Envoy topic %s", tc.args, stderr, tc.topic)
			}
		})
	}
	for _, tc := range []struct {
		name string
		args []string
		want string
	}{
		{"pr checks read once", []string{"pr", "checks", "1", "-R", "acme/widgets"}, "<pr>\n<checks>\n<1>\n<-R>\n<acme/widgets>\n"},
		{"pr checks --watch=false", []string{"pr", "checks", "1", "-R", "acme/widgets", "--watch=false"}, "<pr>\n<checks>\n<1>\n<-R>\n<acme/widgets>\n<--watch=false>\n"},
		{"run view", []string{"run", "view", "42", "-R", "acme/widgets", "--json", "jobs"}, "<run>\n<view>\n<42>\n<-R>\n<acme/widgets>\n<--json>\n<jobs>\n"},
	} {
		t.Run("runs: "+tc.name, func(t *testing.T) {
			code, stdout, stderr := run(t, tc.args...)
			if code != 0 || stdout != tc.want || stderr != "" {
				t.Errorf("gh %q = exit %d, argv %q, stderr %q; want exit 0, argv %q and nothing on stderr", tc.args, code, stdout, stderr, tc.want)
			}
		})
	}
}

func TestAPodsGhRefusesBothWatchesAndRunsEveryOtherCall(t *testing.T) {
	t.Parallel()
	dir := t.TempDir()
	real := ghGateStandIn(t, t.TempDir())
	read, err := os.ReadFile(filepath.Join("..", "..", "docker", "gh-stock.sh"))
	if err != nil {
		t.Fatal(err)
	}
	script := strings.ReplaceAll(string(read), "/usr/local/libexec/gh-real", shellWord(real))
	script = strings.ReplaceAll(script, "/opt/legion/bin/legion", shellWord(fixtureExecutable(t, "LEGION_TEST_FIXTURE_WORKER_CLI")))
	if !strings.Contains(script, shellWord(real)) {
		t.Fatal("packages/daemon/docker/gh-stock.sh names no /usr/local/libexec/gh-real to repoint")
	}
	if err := execfile.Write(filepath.Join(dir, "gh"), []byte(script), 0o700); err != nil {
		t.Fatal(err)
	}
	testGhGate(t, dir+":/usr/bin:/bin", nil)
}

func TestAPanesGhRefusesBothWatchesAndRunsEveryOtherCall(t *testing.T) {
	t.Parallel()
	root, stock := t.TempDir(), t.TempDir()
	ghGateStandIn(t, stock)
	path := stock + ":/usr/bin:/bin"
	if err := workerbin.Install(root, legionCopy(t), path, paneuser.Modes{}); err != nil {
		t.Fatalf("Install: %v", err)
	}
	testGhGate(t, workerbin.Path(path, root), append([]string{testMainEnv + "=1", testRoleStateEnv + "=" + t.TempDir()}, legionCopyEnviron()...))
}
