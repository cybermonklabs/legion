package main

import (
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"testing"

	"github.com/sjawhar/legion/daemon/internal/execfile"
	"github.com/sjawhar/legion/daemon/internal/paneuser"
	"github.com/sjawhar/legion/daemon/internal/runtime/shellprefix"
	"github.com/sjawhar/legion/daemon/internal/runtime/workerbin"
	"github.com/sjawhar/legion/daemon/internal/testwait"
)

// ghGateStandIn writes a gh that answers its help from a copy of the saved pages and prints each
// other call's arguments, one per line, so a test sees whether the gate ran it and with what.
// Its own help lists, as gh's does for a configuration that holds them, two aliases for the
// watches (rw for `run watch`, chk for `pr checks --watch`) and two extensions: stack, which
// also prints the two update-notifier settings it was given, and nest, which runs
// `gh run watch 42` through PATH, as an extension or a git hook gh starts may.
func ghGateStandIn(t *testing.T, dir string) string {
	t.Helper()
	help := t.TempDir()
	pages, err := os.ReadDir(ghHelpDir)
	if err != nil {
		t.Fatal(err)
	}
	for _, page := range pages {
		body, err := os.ReadFile(filepath.Join(ghHelpDir, page.Name()))
		if err != nil {
			t.Fatal(err)
		}
		if page.Name() == "gh.txt" {
			text := string(body)
			if !strings.Contains(text, "\nALIAS COMMANDS\n") || !strings.Contains(text, "\nADDITIONAL COMMANDS\n") {
				t.Fatal("testdata/gh-help/gh.txt has no ALIAS COMMANDS or ADDITIONAL COMMANDS section to extend")
			}
			text = strings.Replace(text, "\nALIAS COMMANDS\n", "\nALIAS COMMANDS\n  chk:           Alias for \"pr checks --watch\"\n  rw:            Alias for \"run watch\"\n", 1)
			text = strings.Replace(text, "\nADDITIONAL COMMANDS\n", "\nEXTENSION COMMANDS\n  nest:          Extension nest\n  stack:         Extension stack\n\nADDITIONAL COMMANDS\n", 1)
			body = []byte(text)
		}
		if err := os.WriteFile(filepath.Join(help, page.Name()), body, 0o600); err != nil {
			t.Fatal(err)
		}
	}
	gh := filepath.Join(dir, "gh")
	// nest keeps WRAPPED_GH_READ, the mark under test, and drops WRAPPED_GH_AT: a pane's gate
	// that gh re-enters runs only a compiled gh after it (pickAfter's helper), which the real gh
	// is and this script stand-in is not.
	script := ghStandInHelp(help) +
		"if [ \"$1\" = nest ]; then unset " + wrappedGhAt + "; exec gh run watch 42; fi\n" +
		"printf '<%s>\\n' \"$@\"\n" +
		"if [ \"$1\" = stack ]; then printf 'notifiers %s %s\\n' \"${GH_NO_UPDATE_NOTIFIER-unset}\" \"${GH_NO_EXTENSION_UPDATE_NOTIFIER-unset}\"; fi\n"
	if err := execfile.Write(gh, []byte(script), 0o700); err != nil {
		t.Fatal(err)
	}
	return gh
}

// testGhGate runs gh as the shell finds it under path, as an agent's gh does. It checks that
// both watches, an alias for either, and the commands that write an alias are refused without
// running the real gh, also where WRAPPED_GH_READ names another call's arguments and where an
// extension runs the watch, and that every other call, an extension's included, runs it once.
func testGhGate(t *testing.T, path string, env []string) {
	t.Helper()
	run := func(t *testing.T, extra []string, args ...string) (code int, stdout, stderr string) {
		t.Helper()
		cmd := exec.CommandContext(testwait.Context(t), "/bin/sh", append([]string{"-c", `gh "$@"`, "sh"}, args...)...)
		cmd.Dir = t.TempDir()
		cmd.Env = append(append([]string{"HOME=" + cmd.Dir, "PATH=" + path}, env...), extra...)
		return runLegionCommand(t, cmd, "")
	}
	const runTopic, checksTopic = "notifications.github.<owner>.<repo>.workflow.<file>.completed", "notifications.github.<owner>.<repo>.pr.<n>.checks"
	for _, tc := range []struct {
		name string
		env  []string
		args []string
		want []string
	}{
		{"run watch", nil, []string{"run", "watch", "42", "-R", "acme/widgets"}, []string{runTopic, "so it sends nothing"}},
		{"run watch in the current repository", nil, []string{"run", "watch", "42"}, []string{runTopic, "so it sends nothing"}},
		{"pr checks --watch", nil, []string{"pr", "checks", "1", "-R", "acme/widgets", "--watch"}, []string{checksTopic, "so it sends nothing"}},
		{"pr checks --watch=true", nil, []string{"pr", "checks", "1", "--watch=true", "-i", "5"}, []string{checksTopic, "so it sends nothing"}},
		{"an alias for run watch", nil, []string{"rw", "42"}, []string{`"rw" is a gh alias`}},
		{"an alias for pr checks --watch", nil, []string{"chk", "5"}, []string{`"chk" is a gh alias`}},
		{"alias set", nil, []string{"alias", "set", "rw", "run watch"}, []string{"`gh alias set`", "so it sends nothing"}},
		{"alias import", nil, []string{"alias", "import", "aliases.yml"}, []string{"`gh alias import`", "so it sends nothing"}},
		{"run watch under another call's read mark", []string{wrappedGhRead + "=" + ghRead([]string{"run", "view", "42"})}, []string{"run", "watch", "42"}, []string{runTopic, "so it sends nothing"}},
		{"run watch that an extension runs through PATH", nil, []string{"nest"}, []string{runTopic, "so it sends nothing"}},
	} {
		t.Run("refused: "+tc.name, func(t *testing.T) {
			code, stdout, stderr := run(t, tc.env, tc.args...)
			if code != 2 || stdout != "" {
				t.Errorf("gh %q = exit %d, stdout %q; want exit 2 and no run of the real gh", tc.args, code, stdout)
			}
			for _, want := range tc.want {
				if !strings.Contains(stderr, want) {
					t.Errorf("gh %q's refusal = %q; want it to hold %q", tc.args, stderr, want)
				}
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
		{"pr view in the current repository", []string{"pr", "view", "1"}, "<pr>\n<view>\n<1>\n"},
		{"an extension, with gh's update notices off", []string{"stack", "--version"}, "<stack>\n<--version>\nnotifiers 1 1\n"},
	} {
		t.Run("runs: "+tc.name, func(t *testing.T) {
			code, stdout, stderr := run(t, nil, tc.args...)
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

// TestAGateBehindAGateReadsTheCallOnce is a pod's shape: the shim's gh is a gate whose real gh,
// /usr/local/bin/gh, is gh-stock.sh, a second gate. The inner gate runs, unread, a call the
// outer gate has read, help reads included, so the real gh runs once per help page and once
// for the call, as behind one gate. Without that, `gh pr view 1` ran the real gh 12 times.
func TestAGateBehindAGateReadsTheCallOnce(t *testing.T) {
	t.Parallel()
	dir := t.TempDir()
	help, err := filepath.Abs(ghHelpDir)
	if err != nil {
		t.Fatal(err)
	}
	real := filepath.Join(dir, "gh-real")
	script := "#!/bin/sh\nprintf '%s\\n' \"$*\" >>\"$GH_STANDIN_RECORD\"\n" +
		strings.TrimPrefix(ghStandInHelp(help), "#!/bin/sh\n") + "printf '<%s>\\n' \"$@\"\n"
	if err := execfile.Write(real, []byte(script), 0o700); err != nil {
		t.Fatal(err)
	}
	inner := filepath.Join(dir, "gh")
	if err := execfile.Write(inner, []byte("#!/bin/sh\nexec "+shellprefix.Literal(legionCopy(t))+" gh-gate --real "+shellprefix.Literal(real)+" -- \"$@\"\n"), 0o700); err != nil {
		t.Fatal(err)
	}
	record := filepath.Join(t.TempDir(), "runs")
	code, stdout, stderr := legionIn(t, t.TempDir(), map[string]string{"GH_STANDIN_RECORD": record}, "", "gh-gate", "--real", inner, "--", "pr", "view", "1")
	if code != 0 || stdout != "<pr>\n<view>\n<1>\n" || stderr != "" {
		t.Fatalf("gh pr view 1 behind two gates = exit %d, stdout %q, stderr %q; want exit 0, the call's argv and nothing on stderr", code, stdout, stderr)
	}
	if got, want := readRecord(t, record), "--help\npr --help\npr view --help\npr view 1\n"; got != want {
		t.Errorf("the real gh behind two gates ran\n%swant one run per help page and one for the call:\n%s", got, want)
	}
	code, stdout, _ = legionIn(t, t.TempDir(), map[string]string{"GH_STANDIN_RECORD": record}, "", "gh-gate", "--real", inner, "--", "run", "watch", "42")
	if code != 2 || stdout != "" {
		t.Errorf("gh run watch 42 behind two gates = exit %d, stdout %q; want exit 2 and no run of the real gh", code, stdout)
	}
}
