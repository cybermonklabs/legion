package main

import (
	"bytes"
	"errors"
	"fmt"
	"net"
	"net/http"
	"net/http/httptest"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"sync/atomic"
	"testing"
	"time"

	"github.com/sjawhar/legion/daemon/internal/sim/collect"
	"github.com/sjawhar/legion/daemon/internal/testtmp"
)

// testGitHubTokenVariable names the variable a test collection reads its GitHub token from, and
// testGitHubToken is the made-up token it holds there. The collections of this file read no
// GitHub at all: each points --github-api at a port nothing listens on.
const (
	testGitHubTokenVariable = "LEGION_SIM_TEST_GITHUB_TOKEN"
	testGitHubToken         = "github-token-of-the-test"
)

// collectEntrypoint is a command that collects a window, by its name, with the arguments that
// name what it writes under dir.
type collectEntrypoint struct {
	name string
	args func(dir string) []string
}

// collectEntrypoints is `legion-sim collect`, which writes a raw directory, and `legion-sim
// collect git-wants`, which writes nothing.
var collectEntrypoints = []collectEntrypoint{
	{name: "collect", args: func(dir string) []string { return []string{"collect", "--out", filepath.Join(dir, "raw")} }},
	{name: "collect git-wants", args: func(string) []string { return []string{"collect", "git-wants"} }},
}

// proxiedCollection is the run of entry, in dir, of a window of no issue, whose daemon's lines
// are the boot the window's one part stands on, under the environment `dispatch proxy` gives a
// command it starts in a pod: the socket, beside the pod's DISPATCH_URL and DISPATCH_TOKEN_FILE.
// The Dispatch at that URL fails the test for any read.
func proxiedCollection(t *testing.T, binary string, entry collectEntrypoint, dir, socket, tokenFile string) *exec.Cmd {
	t.Helper()
	direct := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		t.Errorf("`legion-sim %s` read %s of Dispatch at its URL; given a proxy's socket, it reads through "+
			"that alone", entry.name, r.URL.RequestURI())
		http.Error(w, `{"error":"read through the socket"}`, http.StatusUnauthorized)
	}))
	t.Cleanup(direct.Close)
	logs := filepath.Join(dir, "daemon.jsonl")
	boot := `{"time":"2001-03-05T09:30:00Z","level":"INFO","msg":"legion daemon started","project":"ACME","admissionCap":4}`
	if err := os.WriteFile(logs, []byte(boot+"\n"), 0o644); err != nil {
		t.Fatal(err)
	}
	args := append(entry.args(dir),
		"--project", "ACME", "--from", "2001-03-05T10:00:00Z", "--to", "2001-03-05T13:00:00Z",
		"--before", "1h", "--after", "30m", "--tick-interval", "5m", "--collector", "abc1234",
		"--part", "2001-03-05T09:00:00Z,legion-v20.42.5,"+strings.Repeat("a", 40)+",legion-v20.42.5",
		"--github-api", "http://127.0.0.1:9", "--github-token-env", testGitHubTokenVariable, "--log", logs)
	run := exec.Command(binary, args...)
	run.Dir = dir
	run.Env = []string{
		"PATH=" + os.Getenv("PATH"), "HOME=" + dir,
		"DISPATCH_URL=" + direct.URL,
		"DISPATCH_TOKEN_FILE=" + tokenFile,
		"DISPATCH_PROXY_SOCKET=" + socket,
		testGitHubTokenVariable + "=" + testGitHubToken,
	}
	return run
}

// `dispatch proxy` starts its command with its own environment and DISPATCH_PROXY_SOCKET added,
// so a collection it runs in a pod inherits whatever DISPATCH_URL and DISPATCH_TOKEN_FILE the pod
// holds. Given the socket, `legion-sim collect` and `legion-sim collect git-wants` each read
// Dispatch through it alone: a token file the environment names and that does not exist is
// neither required nor read, Dispatch at its URL is sent nothing, and the run ends well.
func TestLegionSimCollectReadsThroughTheProxySocketBesideAnInheritedTokenFile(t *testing.T) {
	t.Parallel()
	binary := buildLegionSim(t)
	for _, entry := range collectEntrypoints {
		t.Run(entry.name, func(t *testing.T) {
			t.Parallel()
			socket, reads := emptyDispatchOnASocket(t)
			dir := t.TempDir()
			run := proxiedCollection(t, binary, entry, dir, socket, filepath.Join(dir, "no-such-token-file"))
			if out, err := run.CombinedOutput(); err != nil {
				t.Fatalf("`legion-sim %s` through the proxy's socket, beside a token file that does not exist: %v\n%s",
					entry.name, err, out)
			}
			if reads.Load() == 0 {
				t.Errorf("`legion-sim %s` sent the proxy's socket no read", entry.name)
			}
		})
	}
}

// A proxy's socket that nothing answers on ends the collection there. Given the socket,
// `legion-sim collect` and `legion-sim collect git-wants` read Dispatch through it alone, so they
// fall back neither to Dispatch at its URL nor to the token file the environment names, which no
// one can read: each exits non-zero naming the socket. The collector tries the socket again with
// its growing wait before it gives up, so each run takes about a minute.
func TestLegionSimCollectFailsOnAProxySocketNothingAnswers(t *testing.T) {
	t.Parallel()
	binary := buildLegionSim(t)
	for _, entry := range collectEntrypoints {
		t.Run(entry.name, func(t *testing.T) {
			t.Parallel()
			socket := testtmp.Socket(t, "sock")
			dir := t.TempDir()
			token := filepath.Join(dir, "token")
			if err := os.WriteFile(token, []byte("dispatch-token-of-the-test\n"), 0o000); err != nil {
				t.Fatal(err)
			}
			out, err := proxiedCollection(t, binary, entry, dir, socket, token).CombinedOutput()
			var exit *exec.ExitError
			if !errors.As(err, &exit) {
				t.Fatalf("`legion-sim %s` through a socket nothing answers on ended with %v, where a non-zero exit "+
					"is wanted:\n%s", entry.name, err, out)
			}
			if !strings.Contains(string(out), socket) {
				t.Errorf("`legion-sim %s` exited %d saying\n%s\nwhich names no socket %s", entry.name, exit.ExitCode(), out, socket)
			}
			if strings.Contains(string(out), token) {
				t.Errorf("`legion-sim %s` said\n%s\nwhich names the token file %s, which a run given a socket reads "+
					"nothing of", entry.name, out, token)
			}
		})
	}
}

// emptyDispatchOnASocket is a stand-in of `dispatch proxy` on a unix socket of the test's own,
// sending on to a Dispatch that holds no event and no issue, and the count of the reads it took.
// It fails the test for a read that carries an Authorization header, which the proxy adds itself,
// and for one of a route a collection of no issue does not read.
func emptyDispatchOnASocket(t *testing.T) (string, *atomic.Int64) {
	t.Helper()
	socket := testtmp.Socket(t, "sock")
	listener, err := net.Listen("unix", socket)
	if err != nil {
		t.Fatalf("listen on %s: %v", socket, err)
	}
	reads := &atomic.Int64{}
	server := httptest.NewUnstartedServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		reads.Add(1)
		if r.Header.Get("Authorization") != "" {
			t.Errorf("GET %s reached the proxy's socket with an Authorization header; the proxy adds the "+
				"session's credential itself", r.URL.RequestURI())
		}
		w.Header().Set("Content-Type", "application/json")
		switch r.URL.Path {
		case "/api/v1/events/log":
			fmt.Fprint(w, "[]")
		case "/api/v1/issues":
			fmt.Fprint(w, `{"issues":[],"limit":250,"offset":0,"total":0}`)
		default:
			t.Errorf("unexpected Dispatch read %s %s through the proxy's socket", r.Method, r.URL.RequestURI())
			http.Error(w, `{"error":"no such route"}`, http.StatusNotFound)
		}
	}))
	_ = server.Listener.Close()
	server.Listener = listener
	server.Start()
	t.Cleanup(server.Close)
	return socket, reads
}

// `legion-sim collect --resume` carries on the collection its --out holds. A directory of
// another window is refused before any read, by each field of the collection's own marker that
// differs, so an operator who resumes with a command they have changed is told which change
// refuses it rather than collecting a window of two configurations. The collector's own commit
// is no such field: a collection of several days outlives the collector that started it, and a
// resume by another commit of it carries the directory on.
func TestLegionSimCollectResumeRefusesADirectoryOfAnotherWindow(t *testing.T) {
	// The run reads a GitHub token from the environment, which this test sets, so it does not
	// run beside the other tests of this package.
	t.Setenv(testGitHubTokenVariable, testGitHubToken)
	binary := buildLegionSim(t)
	dir := t.TempDir()
	out := filepath.Join(dir, "raw")
	if err := os.MkdirAll(out, 0o755); err != nil {
		t.Fatal(err)
	}
	// The marker a collection of another window left, which no read of this one is made under.
	marker := `{"project":"ACME","from":"2001-03-05T10:00:00Z","to":"2001-03-05T13:00:00Z","before":"1h","after":"30m",` +
		`"parts":[],"collector":"","skipRepositories":[],"clones":[],"logs":["daemon.jsonl"],"launcherLogs":[],` +
		`"provider":"","manifests":[]}`
	if err := os.WriteFile(filepath.Join(out, "collect.json"), []byte(marker+"\n"), 0o644); err != nil {
		t.Fatal(err)
	}
	token := filepath.Join(dir, "token")
	if err := os.WriteFile(token, []byte("dispatch-token-of-the-test\n"), 0o600); err != nil {
		t.Fatal(err)
	}
	logs := filepath.Join(dir, "daemon.jsonl")
	if err := os.WriteFile(logs, []byte("\n"), 0o644); err != nil {
		t.Fatal(err)
	}

	out2, code := runLegionSimFailing(t, binary, "collect", "--resume",
		"--project", "ACME", "--from", "2001-03-05T10:00:00Z", "--to", "2001-03-05T14:00:00Z",
		"--before", "1h", "--after", "30m", "--tick-interval", "5m", "--collector", "abc1234",
		"--dispatch-url", "http://127.0.0.1:9", "--dispatch-token-file", token,
		"--github-api", "http://127.0.0.1:9", "--github-token-env", testGitHubTokenVariable,
		"--log", logs, "--out", out)
	if code == 0 {
		t.Fatalf("`legion-sim collect --resume` of a directory of another window exited 0:\n%s", out2)
	}
	for _, says := range []string{
		"to (2001-03-05T13:00:00Z in the directory, 2001-03-05T14:00:00Z now)",
		"logs ([daemon.jsonl] in the directory, [" + logs + "] now)",
	} {
		if !strings.Contains(out2, says) {
			t.Errorf("`legion-sim collect --resume` said\n%s\nwant %q among the differences it names", out2, says)
		}
	}
	if strings.Contains(out2, "collector (") {
		t.Errorf("`legion-sim collect --resume` said\n%s\nand the collector of the run that stopped is no field a "+
			"resume is refused by", out2)
	}
}

// `legion-sim collect git-wants --resume` is refused, and the command's help names no such flag:
// git-wants writes no raw directory, so there is nothing of an earlier collection for it to
// carry on.
func TestLegionSimCollectGitWantsTakesNoResume(t *testing.T) {
	t.Parallel()
	binary := buildLegionSim(t)
	out, code := runLegionSimFailing(t, binary, "collect", "git-wants", "--resume")
	if code != 2 || !strings.Contains(out, "--resume") {
		t.Errorf("`legion-sim collect git-wants --resume` exited %d saying\n%s\nwant 2 and a refusal naming --resume",
			code, out)
	}
	// A line of the help's flags begins with the flag it lists; another flag's text may name
	// --resume (--out's does).
	help := runLegionSim(t, binary, "collect", "git-wants", "--help")
	for line := range strings.Lines(help) {
		if fields := strings.Fields(line); len(fields) > 0 && fields[0] == "--resume" {
			t.Errorf("`legion-sim collect git-wants --help` lists --resume, which git-wants refuses:\n%s", help)
		}
	}
}

func TestCollectAdminTokenVariablesRequireOwnersAndStaySecret(t *testing.T) {
	const variable = "LEGION_SIM_TEST_ADMIN_TOKEN"
	const token = "synthetic-admin-token-not-for-output"
	t.Setenv(variable, token)
	got, err := readGitHubAdminTokens([]string{"acme=" + variable})
	if err != nil || got["acme"] != token {
		t.Fatalf("owner admin grant: %v, %v", got, err)
	}
	for _, values := range [][]string{
		{variable}, {"=" + variable}, {"acme="}, {"acme=" + variable, "acme=" + variable},
		{"acme=LEGION_SIM_MISSING_ADMIN_TOKEN"},
	} {
		_, err := readGitHubAdminTokens(values)
		if err == nil {
			t.Errorf("accepted invalid admin variables %q", values)
		} else if strings.Contains(err.Error(), token) {
			t.Errorf("error disclosed token: %v", err)
		}
	}
}

func TestCollectBudgetStopPrintsReasonCountsResetAndExitStatus(t *testing.T) {
	t.Parallel()
	reset := time.Date(2001, 3, 5, 14, 0, 0, 0, time.UTC)
	stop := &collect.BudgetStop{Kind: collect.SpendREST, Resource: "core", Grant: "acme's read token",
		Spent: 50, Next: 1, Limit: 100, Reset: reset,
		Spending: []collect.GitHubSpend{{Kind: collect.SpendREST, Resource: "core", Grant: "acme's read token",
			Requests: 50, Spent: 50, Limit: 100, Reset: reset}}}
	var stderr bytes.Buffer
	err := budgetStopped(&stderr, fmt.Errorf("repository read: %w", stop))
	var status exitCode
	if !errors.As(err, &status) || status != 3 {
		t.Fatalf("budget stop exit: %v", err)
	}
	for _, text := range []string{"rest-core", "core", "50", "100", "2001-03-05T14:00:00Z", "--resume", "exit status 3"} {
		if !strings.Contains(stderr.String(), text) {
			t.Errorf("budget stop output omits %q:\n%s", text, stderr.String())
		}
	}
	var stdout bytes.Buffer
	printCollected(&stdout, "synthetic-raw", collect.Collected{GitHubSpend: stop.Spending})
	if !strings.Contains(stdout.String(), "rest-core (core)") || strings.Contains(stdout.String(), "of GitHub;") {
		t.Errorf("summary does not report reads by kind:\n%s", stdout.String())
	}
}
