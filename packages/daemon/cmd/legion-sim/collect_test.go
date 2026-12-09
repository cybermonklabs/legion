package main

//ci:reads packages/daemon/internal/sim/raw/testdata/raw/r2-complete/** TestTheRemovedCapacityFlagsAreRefused hands the real CLI the existing complete fixture's window, parts and daemon log, so each removed flag is the one fault of its call
//ci:reads packages/daemon/cmd/legion-sim/testdata/capacity-run/traces.json TestTheRemovedCapacityFlagsAreRefused supplies the valid trace manifest to the real CLI

import (
	"bytes"
	"encoding/json"
	"errors"
	"fmt"
	"net"
	"net/http"
	"net/http/httptest"
	"os"
	"os/exec"
	"path/filepath"
	"slices"
	"strings"
	"sync/atomic"
	"testing"
	"time"

	"github.com/sjawhar/envoy/clitest"
	"github.com/sjawhar/legion/daemon/internal/githubtest"
	"github.com/sjawhar/legion/daemon/internal/sim/raw"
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

// `legion-sim collect` and `legion-sim collect git-wants` make no capacity read: the collector's
// census, occupancy and trace-manifest reads are gone with --census-repository,
// --occupancy-repository and --trace-manifest, and no alias keeps any of them. Each is an unknown
// flag of the command: the call exits 2, names the flag on stderr with the line that points at the
// command's help, prints nothing on stdout, writes no raw directory and sends no request, to the
// Dispatch or the GitHub it names or to any other host through the proxies Go's HTTP client takes
// from the environment, which point at a recorder.
//
// Every other flag of each call is one a native collection runs with: the complete raw fixture's
// window, parts and daemon log, a Dispatch token file and a GitHub token variable of the test's.
// The removed flag comes after all of them, so a refusal names it only once each of them has been
// read, and no other usage fault can stand in for it. The trace manifest named is the capacity-run
// fixture's, which `capacity run` reads strictly, so the flag is refused for itself and not for
// its file. The child's environment is built whole, so no Dispatch URL, token file, proxy socket or
// credential of the shell that runs the tests reaches it.
func TestTheRemovedCapacityFlagsAreRefused(t *testing.T) {
	t.Parallel()
	const dispatchToken, githubToken = "dispatch-token-of-the-test", "github-token-of-the-test"
	binary := buildLegionSim(t)
	fixture := filepath.Join("..", "..", "internal", "sim", "raw", "testdata", "raw", "r2-complete")
	manifestBytes, err := os.ReadFile(filepath.Join(fixture, raw.RawManifestFile))
	if err != nil {
		t.Fatal(err)
	}
	var manifest raw.RawManifest
	if err := json.Unmarshal(manifestBytes, &manifest); err != nil {
		t.Fatal(err)
	}
	token := filepath.Join(t.TempDir(), "dispatch-token")
	if err := os.WriteFile(token, []byte(dispatchToken+"\n"), 0o600); err != nil {
		t.Fatal(err)
	}
	// The flags of a native collection of the fixture's window, but for the Dispatch and the
	// GitHub it reads, which each call names for itself.
	native := []string{
		"--project", manifest.Project,
		"--from", manifest.From.Format(time.RFC3339), "--to", manifest.To.Format(time.RFC3339),
		"--before", time.Duration(manifest.Before).String(), "--after", time.Duration(manifest.After).String(),
		"--tick-interval", time.Duration(manifest.TickInterval).String(), "--collector", manifest.Collector,
		"--log", filepath.Join(fixture, raw.RawLogFile),
		"--dispatch-token-file", token, "--github-token-env", "LEGION_SIM_TEST_GITHUB_TOKEN",
	}
	for _, part := range manifest.Parts {
		native = append(native, "--part",
			fmt.Sprintf("%s,%s,%s,%s", part.Start.Format(time.RFC3339Nano), part.Release, part.Commit, part.Rule))
	}
	// Each call names its command, whether that command writes a raw directory at --out (git-wants
	// writes nothing anywhere and takes no --out), and the removed flag with its value.
	for _, row := range []struct {
		command     []string
		writes      bool
		flag, value string
	}{
		{[]string{"collect"}, true, "--census-repository", "cybermonklabs/legion"},
		{[]string{"collect"}, true, "--occupancy-repository", "cybermonklabs/oh-my-pi"},
		{[]string{"collect"}, true, "--trace-manifest", filepath.Join(runFixture, "traces.json")},
		{[]string{"collect", "git-wants"}, false, "--census-repository", "cybermonklabs/legion"},
	} {
		words := strings.Join(row.command, " ")
		t.Run(words+" "+row.flag, func(t *testing.T) {
			recorder := clitest.NewRecorder(t)
			var githubRequests, dispatchRequests atomic.Int64
			github := githubtest.Server(t, githubtest.Spec{
				Token:  githubToken,
				Record: func(*http.Request) { githubRequests.Add(1) },
				Handle: func(w http.ResponseWriter, r *http.Request) { githubtest.Unexpected(t, w, r) },
			})
			dispatch := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
				dispatchRequests.Add(1)
				t.Errorf("unexpected Dispatch request %s %s, with the test's token: %t", r.Method, r.URL.Path,
					r.Header.Get("Authorization") == "Bearer "+dispatchToken)
				http.NotFound(w, r)
			}))
			t.Cleanup(dispatch.Close)
			args := slices.Concat(row.command, native, []string{"--dispatch-url", dispatch.URL, "--github-api", github})
			out := filepath.Join(t.TempDir(), "raw")
			if row.writes {
				args = append(args, "--out", out)
			}
			args = append(args, row.flag, row.value)
			cmd := exec.Command(binary, args...)
			cmd.Env = []string{
				"PATH=" + os.Getenv("PATH"), "HOME=" + t.TempDir(), "TMPDIR=" + t.TempDir(),
				"HTTP_PROXY=" + recorder.URL(), "HTTPS_PROXY=" + recorder.URL(),
				"LEGION_SIM_TEST_GITHUB_TOKEN=" + githubToken,
			}
			var stdout, stderr bytes.Buffer
			cmd.Stdout, cmd.Stderr = &stdout, &stderr
			code := 0
			var exit *exec.ExitError
			if err := cmd.Run(); errors.As(err, &exit) {
				code = exit.ExitCode()
			} else if err != nil {
				t.Fatalf("legion-sim %s: %v", strings.Join(args, " "), err)
			}

			help := "Run 'legion-sim " + words + " --help' for usage."
			if code != 2 || !strings.Contains(stderr.String(), "unknown flag: "+row.flag) ||
				!strings.Contains(stderr.String(), help) || stdout.Len() > 0 {
				t.Errorf("`legion-sim %s ... %s %s` exited %d\nstdout: %q\nstderr: %q\nwant exit 2, stderr naming the "+
					"unknown flag %s and saying %q, and nothing on stdout", words, row.flag, row.value, code,
					stdout.String(), stderr.String(), row.flag, help)
			}
			if proxied := recorder.Requests(); len(proxied) > 0 || githubRequests.Load() > 0 || dispatchRequests.Load() > 0 {
				t.Errorf("`legion-sim %s ... %s` sent %d requests to the Dispatch it names, %d to the GitHub it names "+
					"and %q through the proxies; want none", words, row.flag, dispatchRequests.Load(),
					githubRequests.Load(), proxied)
			}
			if row.writes {
				if _, err := os.Stat(out); !errors.Is(err, os.ErrNotExist) {
					t.Errorf("`legion-sim %s ... %s` left its --out %s (stat: %v); want no raw directory", words,
						row.flag, out, err)
				}
			}
		})
	}
}
