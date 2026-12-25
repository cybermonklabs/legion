package main

import (
	"os"
	"os/exec"
	"path/filepath"
	"slices"
	"strings"
	"syscall"
	"testing"

	"github.com/sjawhar/envoy/tlstimeout/tlstimeouttest"

	"github.com/sjawhar/legion/daemon/internal/execfile"
	"github.com/sjawhar/legion/daemon/internal/ghroute/ghroutetest"
	"github.com/sjawhar/legion/daemon/internal/leakguard"
	"github.com/sjawhar/legion/daemon/internal/leakguard/leakguardtest"
	"github.com/sjawhar/legion/daemon/internal/runtime/shellprefix"
	"github.com/sjawhar/legion/daemon/internal/testwait"
)

func tlsRecordLine(host, event string) string {
	return "legion-gh: tls handshake timeout recorded: host=" + host + " event=" + event + " "
}

func tlsRecordEnv(t *testing.T, env map[string]string) map[string]string {
	t.Helper()
	env[testTLSStampsEnv] = filepath.Join(t.TempDir(), "stamps")
	env[testTLSBoundEnv] = "1s"
	return env
}

func tlsCurlStandIn(t *testing.T, answer string) (program, probe string) {
	t.Helper()
	dir := t.TempDir()
	program, probe = filepath.Join(dir, "curl"), filepath.Join(dir, "probe")
	script := "#!/bin/sh\ncase \" $* \" in\n*\" -w \"*)\n  printf '%s\\n' \"$@\" > " + shellprefix.Literal(probe) + "\n  env > " + shellprefix.Literal(probe+".env") + "\n" +
		"  printf '0.001 0.002 0.000 1.000'\n  exit 28;;\nesac\ncat >/dev/null\n" + answer
	if err := execfile.Write(program, []byte(script), 0o700); err != nil {
		t.Fatal(err)
	}
	return program, probe
}

const curlReadsPublic = "printf '%s\\r\\n' 'HTTP/2 200' ''\nprintf '%s\\n' '{\"visibility\":\"public\"}'\nexit 0\n"

func TestTheRelayRecordsItsOwnTLSHandshakeTimeout(t *testing.T) {
	t.Parallel()
	env, _ := ghRelayRig(t)
	silent := tlstimeouttest.Silent(t)
	env["HTTPS_PROXY"], env["https_proxy"] = "https://"+silent, "https://"+silent
	curl, _ := tlsCurlStandIn(t, "")
	env[testCurlEnv] = curl
	tlsRecordEnv(t, env)
	run := ghRelayRun(t, env, "api", "rate_limit")
	if run.code != 1 {
		t.Fatalf("legion gh exited %d, want gh's 1: %s", run.code, run.stderr)
	}
	if strings.Count(run.stderr, tlsRecordLine("api.github.com", "handshake_timeout")) != 1 {
		t.Errorf("want one record of the relay's TLS handshake timeout: %s", run.stderr)
	}
	if strings.Contains(run.stderr, "child_user_s=") || strings.Contains(run.stderr, "child_sys_s=") {
		t.Errorf("the relay recorded a child's CPU: %s", run.stderr)
	}
	ghRelayRequireSocket(t, env)
}

func TestLegionGhRecordsTheGuardsGhTLSHandshakeTimeoutWhenTheCallIsOver(t *testing.T) {
	t.Parallel()
	root, defaultDir := gitCredentialBundle(t)
	help, err := filepath.Abs(ghHelpDir)
	if err != nil {
		t.Fatal(err)
	}
	stub := filepath.Join(t.TempDir(), "real-gh")
	script := ghStandInHelp(help) + "case \" $* \" in\n" + ghVisibilityReadArgv + ")\n" +
		"  echo 'Get \"https://api.github.com/repos/acme/widgets\": net/http: TLS handshake timeout' >&2\n  exit 1;;\nesac\nexit 0\n"
	if err := execfile.Write(stub, []byte(script), 0o700); err != nil {
		t.Fatal(err)
	}
	curl, probe := tlsCurlStandIn(t, curlReadsPublic)
	args := []string{"pr", "create", "-R", "acme/widgets", "--title", "a title the rules pass"}
	code, _, stderr := legionGh(t, tlsRecordEnv(t, map[string]string{
		"GH_CONFIG_DIR":        defaultDir,
		"LEGION_GH_OWNERS_DIR": root,
		"LEGION_GH_PATH":       stub,
		"PUBLIC_LEAK_CHECK":    leakguardtest.Write(t, t.TempDir(), leakguardtest.Passes),
		leakguard.RulesFileVar: leakguardtest.WriteRules(t, t.TempDir()),
		testCurlEnv:            curl,
		"HTTPS_PROXY":          "http://" + tlstimeouttest.Silent(t),
	}), args...)
	if code != 0 {
		t.Fatalf("legion gh %q = exit %d, stderr %q; want gh's own 0", args, code, stderr)
	}
	if lines := strings.Split(strings.TrimSuffix(stderr, "\n"), "\n"); len(lines) != 1 || !strings.HasPrefix(lines[0], tlsRecordLine("api.github.com", "handshake_timeout")) || strings.Contains(lines[0], "child_user_s") {
		t.Errorf("legion gh wrote %q, want one record line naming %q and no child CPU", stderr, tlsRecordLine("api.github.com", "handshake_timeout"))
	}
	asked, err := os.ReadFile(probe)
	if err != nil {
		t.Fatalf("the record ran no curl probe: %v", err)
	}
	if argv := strings.Split(strings.TrimSuffix(string(asked), "\n"), "\n"); argv[0] != "-q" || argv[len(argv)-1] != "https://api.github.com/" {
		t.Errorf("the record's curl ran as %q, want -q first and https://api.github.com/ last", argv)
	}
	environ, err := os.ReadFile(probe + ".env")
	if err != nil {
		t.Fatal(err)
	}
	for _, token := range []string{"ghs_acme", "GH_TOKEN", "GITHUB_TOKEN", "GH_CONFIG_DIR"} {
		if strings.Contains(string(environ), token) {
			t.Errorf("the record's curl was handed %q:\n%s", token, environ)
		}
	}
}

func TestLeakCheckPrePushRecordsTheGuardsGhTLSHandshakeTimeout(t *testing.T) {
	t.Parallel()
	root, defaultDir := gitCredentialBundle(t)
	stub, _ := visibilityReadGh(t, ghCannotReachGitHub)
	curl, probe := tlsCurlStandIn(t, "printf 'HTTP/2 404\\r\\ncontent-type: application/json; charset=utf-8\\r\\n\\r\\n{\"message\":\"Not Found\"}'\nexit 0\n")
	state := t.TempDir()
	code, _, printed := legionIn(t, t.TempDir(), tlsRecordEnv(t, map[string]string{
		"LEGION_GH_PATH": stub, "GH_CONFIG_DIR": defaultDir, "LEGION_GH_OWNERS_DIR": root, "XDG_STATE_HOME": state,
		"PUBLIC_LEAK_CHECK":    leakguardtest.Write(t, t.TempDir(), leakguardtest.Passes),
		leakguard.RulesFileVar: leakguardtest.WriteRules(t, t.TempDir()),
		testCurlEnv:            curl,
		"HTTPS_PROXY":          "http://" + tlstimeouttest.Silent(t),
	}), refusedRefDeletion, "leak-check", "pre-push", "origin", "https://github.com/"+noSuchRepo+".git")
	if code != leakguard.StatusClean {
		t.Errorf("exited %d, want %d: %s", code, leakguard.StatusClean, printed)
	}
	unchecked, record, _ := strings.Cut(strings.TrimSuffix(printed, "\n"), "\nlegion-gh: ")
	if want := uncheckedLine(notFoundWhy, "This push to origin"); unchecked+"\n" != want || !strings.HasPrefix("legion-gh: "+record, tlsRecordLine("api.github.com", "handshake_timeout")) || strings.Contains(record, "\n") {
		t.Errorf("the hook printed %q, want %q and then one record line naming %q", printed, want, tlsRecordLine("api.github.com", "handshake_timeout"))
	}
	missedOnce(t, state, leakCheckMiss{Mode: "pre-push", Destination: noSuchRepo, Why: notFoundWhy})
	if _, err := os.Stat(probe); err != nil {
		t.Errorf("the record ran no curl probe: %v", err)
	}
}

func legionWithTheProductsBounds(t *testing.T, env map[string]string, stdin string, args ...string) (code int, stdout, stderr string) {
	t.Helper()
	cmd := legionCommand(t, t.TempDir(), env, args...)
	cmd.Env = slices.DeleteFunc(cmd.Env, func(entry string) bool {
		return strings.HasPrefix(entry, testDeadlineEnv+"=") || strings.HasPrefix(entry, testSpanEnv+"=")
	})
	return runLegionCommand(t, cmd, stdin)
}

// If this test fails because it is brittle, delete it.
func TestTheGuardsOwnBoundOnItsGhReadIsRecordedAsItsOwnTLSEvent(t *testing.T) {
	t.Parallel()
	root, defaultDir := gitCredentialBundle(t)
	help, err := filepath.Abs(ghHelpDir)
	if err != nil {
		t.Fatal(err)
	}
	for _, tc := range []struct {
		name   string
		args   []string
		stdin  string
		gh     func(t *testing.T) string
		answer string
		code   int
		before string
		missed []leakCheckMiss
	}{
		{
			name: "legion gh", args: []string{"gh", "pr", "create", "-R", "acme/widgets", "--title", "a title the rules pass"}, answer: curlReadsPublic,
			gh: func(t *testing.T) string {
				stub := filepath.Join(t.TempDir(), "real-gh")
				script := ghStandInHelp(help) + "case \" $* \" in\n" + ghVisibilityReadArgv + ")\n  exec sleep 30;;\nesac\nexit 0\n"
				if err := execfile.Write(stub, []byte(script), 0o700); err != nil {
					t.Fatal(err)
				}
				return stub
			},
		},
		{
			name: "legion leak-check pre-push", args: []string{"leak-check", "pre-push", "origin", "https://github.com/" + noSuchRepo + ".git"}, stdin: refusedRefDeletion,
			answer: "printf 'HTTP/2 404\\r\\ncontent-type: application/json; charset=utf-8\\r\\n\\r\\n{\"message\":\"Not Found\"}'\nexit 0\n",
			before: strings.TrimSuffix(uncheckedLine(notFoundWhy, "This push to origin"), "\n"),
			missed: []leakCheckMiss{{Mode: "pre-push", Destination: noSuchRepo, Why: notFoundWhy}},
			gh: func(t *testing.T) string {
				stub, _ := visibilityReadGh(t, "exec sleep 30\n")
				return stub
			},
		},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			curl, probe := tlsCurlStandIn(t, tc.answer)
			state := t.TempDir()
			code, _, printed := legionWithTheProductsBounds(t, tlsRecordEnv(t, map[string]string{
				"GH_CONFIG_DIR": defaultDir, "LEGION_GH_OWNERS_DIR": root, "LEGION_GH_PATH": tc.gh(t), "XDG_STATE_HOME": state,
				"PUBLIC_LEAK_CHECK":    leakguardtest.Write(t, t.TempDir(), leakguardtest.Passes),
				leakguard.RulesFileVar: leakguardtest.WriteRules(t, t.TempDir()),
				testCurlEnv:            curl,
				"HTTPS_PROXY":          "http://" + tlstimeouttest.Silent(t),
			}), tc.stdin, tc.args...)
			if code != tc.code {
				t.Errorf("legion %s exited %d, want %d: %s", tc.args[0], code, tc.code, printed)
			}
			lines := strings.Split(strings.TrimSuffix(printed, "\n"), "\n")
			record, earlier := lines[len(lines)-1], strings.Join(lines[:len(lines)-1], "\n")
			want := tlsRecordLine("api.github.com", "guard_bound")
			if !strings.HasPrefix(record, want) || strings.Contains(record, "child_user_s") || strings.Count(printed, "tls handshake timeout recorded") != 1 || earlier != tc.before {
				t.Errorf("legion %s printed %q; want %q and then one record line naming %q and no child CPU", tc.args[0], printed, tc.before, want)
			}
			if got := missesUnder(t, state); !slices.Equal(got, tc.missed) {
				t.Errorf("the misses file records %+v, want %+v", got, tc.missed)
			}
			asked, err := os.ReadFile(probe)
			if err != nil {
				t.Fatalf("the record ran no curl probe: %v", err)
			}
			if argv := strings.Split(strings.TrimSuffix(string(asked), "\n"), "\n"); argv[len(argv)-1] != "https://api.github.com/" {
				t.Errorf("the record's curl ran as %q, want https://api.github.com/ last", argv)
			}
		})
	}
}

func TestASignalDuringATLSRecordEndsTheCommandWithTheSignalsStatus(t *testing.T) {
	t.Parallel()
	root, defaultDir := gitCredentialBundle(t)
	help, err := filepath.Abs(ghHelpDir)
	if err != nil {
		t.Fatal(err)
	}
	silent := tlstimeouttest.Silent(t)
	standIn := func(t *testing.T, script string) string {
		t.Helper()
		stub := filepath.Join(t.TempDir(), "real-gh")
		if err := execfile.Write(stub, []byte(script), 0o700); err != nil {
			t.Fatal(err)
		}
		return stub
	}
	for _, tc := range []struct {
		name                 string
		args                 []string
		stdin                string
		gh                   func(t *testing.T) string
		answer, host, before string
		seconds              string
		relay                bool
	}{
		{
			name: "the relay's own timeout", args: []string{"gh", "api", "rate_limit"},
			host: "api.github.com", seconds: "86387", relay: true, gh: ghRelayStandInProgram,
		},
		{
			name: "the guard's gh read's timeout, once the call is over", args: []string{"gh", "pr", "create", "-R", "acme/widgets", "--title", "a title the rules pass"},
			host: "api.github.com", seconds: "86386", answer: curlReadsPublic,
			gh: func(t *testing.T) string {
				return standIn(t, ghStandInHelp(help)+"case \" $* \" in\n"+ghVisibilityReadArgv+")\n"+
					"  echo 'Get \"https://api.github.com/repos/acme/widgets\": net/http: TLS handshake timeout' >&2\n  exit 1;;\nesac\nexit 0\n")
			},
		},
		{
			name: "the guard's gh read's timeout, once the pre-push went out unchecked", args: []string{"leak-check", "pre-push", "origin", "https://github.com/" + noSuchRepo + ".git"},
			stdin: refusedRefDeletion, host: "api.github.com", seconds: "86385", before: strings.TrimSuffix(uncheckedLine(notFoundWhy, "This push to origin"), "\n"),
			answer: "printf 'HTTP/2 404\\r\\ncontent-type: application/json; charset=utf-8\\r\\n\\r\\n{\"message\":\"Not Found\"}'\nexit 0\n",
			gh: func(t *testing.T) string {
				stub, _ := visibilityReadGh(t, ghCannotReachGitHub)
				return stub
			},
		},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			pidFile := filepath.Join(t.TempDir(), "curl.pid")
			ghroutetest.KillRecordedHelper(t, pidFile, tc.seconds)
			curl := filepath.Join(t.TempDir(), "curl")
			script := "#!/bin/sh\ncase \" $* \" in\n*\" -w \"*)\n" + ghroutetest.HoldsStandIn(pidFile, tc.seconds) + ";;\nesac\ncat >/dev/null\n" + tc.answer
			if err := execfile.Write(curl, []byte(script), 0o700); err != nil {
				t.Fatal(err)
			}
			capture, err := filepath.Abs("testdata/gh-relay/gh-2.98.0-request.txt")
			if err != nil {
				t.Fatal(err)
			}
			command := legionCommand(t, t.TempDir(), map[string]string{
				"GH_CONFIG_DIR": defaultDir, "LEGION_GH_OWNERS_DIR": root, "LEGION_GH_PATH": tc.gh(t), "XDG_STATE_HOME": t.TempDir(),
				"PUBLIC_LEAK_CHECK":        leakguardtest.Write(t, t.TempDir(), leakguardtest.Passes),
				leakguard.RulesFileVar:     leakguardtest.WriteRules(t, t.TempDir()),
				testCurlEnv:                curl,
				"HTTPS_PROXY":              "https://" + silent,
				testTLSStampsEnv:           filepath.Join(t.TempDir(), "stamps"),
				testTLSBoundEnv:            "48h",
				"GH_STANDIN_RELAY_CAPTURE": capture,
				"GH_STANDIN_RELAY_SEEN":    filepath.Join(t.TempDir(), "relay-seen"),
			}, tc.args...)
			command.Stdin = strings.NewReader(tc.stdin)
			printed, err := os.Create(filepath.Join(t.TempDir(), "printed"))
			if err != nil {
				t.Fatal(err)
			}
			t.Cleanup(func() { printed.Close() })
			command.Stdout, command.Stderr = printed, printed
			if err := command.Start(); err != nil {
				t.Fatal(err)
			}
			exited := make(chan struct{})
			var waited error
			go func() {
				waited = command.Wait()
				close(exited)
			}()
			t.Cleanup(func() {
				select {
				case <-exited:
				default:
					_ = command.Process.Kill()
					<-exited
					t.Logf("legion %s still ran when the test ended, having printed: %s", tc.args[0], readRecord(t, printed.Name()))
				}
			})
			var pid int
			testwait.Eventually(t, "the record's curl probe to hold the record, or the command to end", func() bool {
				select {
				case <-exited:
					return true
				default:
				}
				var running bool
				pid, running = ghroutetest.RecordedHelper(pidFile, tc.seconds)
				return running
			})
			select {
			case <-exited:
				t.Fatalf("legion %s = %v before its record's curl held the record: %s", tc.args[0], waited, readRecord(t, printed.Name()))
			default:
			}
			if pid <= 0 || !ghroutetest.HelperRunning(pid, tc.seconds) {
				t.Fatalf("the record's curl had recorded no running pid (%d) in %s when the signal was to be sent", pid, pidFile)
			}
			if err := command.Process.Signal(syscall.SIGTERM); err != nil {
				t.Fatal(err)
			}
			testwait.Receive(t, "legion "+tc.args[0]+" to end after a SIGTERM during its record", exited)
			out := readRecord(t, printed.Name())
			if exit, ok := waited.(*exec.ExitError); !ok || exit.ExitCode() != 143 {
				t.Errorf("legion %s after a SIGTERM during its record = %v; want exit 143: %s", tc.args[0], waited, out)
			}
			if tc.relay {
				if strings.Count(out, tlsRecordLine(tc.host, "handshake_timeout")) != 1 {
					t.Errorf("the relay lost its record during a signal: %s", out)
				}
			} else {
				lines := strings.Split(strings.TrimSuffix(out, "\n"), "\n")
				if last := lines[len(lines)-1]; !strings.HasPrefix(last, tlsRecordLine(tc.host, "handshake_timeout")) || !strings.Contains(strings.Join(lines[:len(lines)-1], "\n"), tc.before) {
					t.Errorf("legion %s printed %q; want %q and then the record line, naming %q", tc.args[0], out, tc.before, tlsRecordLine(tc.host, "handshake_timeout"))
				}
			}
			if ghroutetest.HelperRunning(pid, tc.seconds) {
				t.Errorf("the record's curl (pid %d) still runs after legion %s exited; want it stopped with the record", pid, tc.args[0])
			}
		})
	}
}
