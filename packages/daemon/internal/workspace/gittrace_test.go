package workspace

import (
	"compress/gzip"
	"crypto/sha1"
	"fmt"
	"io"
	"net"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/cybermonklabs/legion/packages/daemon/internal/procgroup"
	"github.com/cybermonklabs/legion/packages/daemon/internal/testport"
)

func gitPacket(data string) string {
	return fmt.Sprintf("%04x%s", len(data)+4, data)
}

var emptyPack = func() string {
	header := "PACK\x00\x00\x00\x02\x00\x00\x00\x00"
	sum := sha1.Sum([]byte(header))
	return header + string(sum[:])
}()

const tracedProgress = "\x02Counting objects: 10%\r"

func gitServer(t *testing.T, features string, fetch func(w http.ResponseWriter)) http.HandlerFunc {
	return func(w http.ResponseWriter, r *http.Request) {
		if r.Method == http.MethodGet {
			w.Header().Set("Content-Type", "application/x-git-upload-pack-advertisement")
			_, _ = io.WriteString(w, gitPacket("version 2\n")+gitPacket("ls-refs\n")+gitPacket("fetch"+features+"\n")+"0000")
			return
		}
		body := io.Reader(r.Body)
		if r.Header.Get("Content-Encoding") == "gzip" {
			unzipped, err := gzip.NewReader(r.Body)
			if err != nil {
				t.Error(err)
				return
			}
			body = unzipped
		}
		request, err := io.ReadAll(body)
		if err != nil {
			t.Error(err)
			return
		}
		if strings.Contains(string(request), "command=ls-refs") {
			w.Header().Set("Content-Type", "application/x-git-upload-pack-result")
			_, _ = io.WriteString(w, gitPacket(strings.Repeat("1", 40)+" refs/heads/main\n")+"0000")
			return
		}
		fetch(w)
	}
}

func answering(body string) func(w http.ResponseWriter) {
	return func(w http.ResponseWriter) {
		w.Header().Set("Content-Type", "application/x-git-upload-pack-result")
		_, _ = io.WriteString(w, body)
	}
}

func resettingAfter(t *testing.T, body string) func(w http.ResponseWriter) {
	return func(w http.ResponseWriter) {
		conn, buffered, err := w.(http.Hijacker).Hijack()
		if err != nil {
			t.Error(err)
			return
		}
		_, _ = fmt.Fprintf(buffered, "HTTP/1.1 200 OK\r\nContent-Type: application/x-git-upload-pack-result\r\nContent-Length: %d\r\n\r\n%s", len(body)+64, body)
		_ = buffered.Flush()
		time.Sleep(250 * time.Millisecond)
		_ = conn.(*net.TCPConn).SetLinger(0)
		_ = conn.Close()
	}
}

func refusingFirstRequest(status int) http.HandlerFunc {
	return func(w http.ResponseWriter, _ *http.Request) {
		w.Header().Set("WWW-Authenticate", `Basic realm="widgets"`)
		http.Error(w, "Not this time.", status)
	}
}

func fetchWithGit(t *testing.T, url string) Result {
	t.Helper()
	into := filepath.Join(t.TempDir(), "into.git")
	runSetup(t, filepath.Dir(into), "git", "init", "--quiet", "--bare", into)
	// An empty GIT_TRACE2_EVENT clears a target the test's own environment names, so the runner traces the fetch.
	env := merge(os.Environ(), []string{"no_proxy=127.0.0.1", "NO_PROXY=127.0.0.1", "GIT_CONFIG_NOSYSTEM=1", "GIT_CONFIG_GLOBAL=" + os.DevNull,
		"LC_ALL=C", "GIT_TERMINAL_PROMPT=0", "GIT_TRACE2_EVENT="})
	result, err := NewRunnerIn(procgroup.NoReaper, env, testTimeout, testTools(t)).Run(t.Context(), Command{
		Argv: []string{"git", "--git-dir=" + into, "fetch", "--no-tags", url, "refs/heads/main"}, Dir: t.TempDir(), Timeout: time.Minute,
		Env: []string{"GIT_ALLOW_PROTOCOL=http:https"}})
	if err != nil || result.ExitCode != gitFatalExit || result.trace == nil {
		t.Fatalf("git fetch = exit %d, stderr %q, traced %t, %v; want git's fatal exit and its trace", result.ExitCode, result.Stderr, result.trace != nil, err)
	}
	return result
}

func serving(t *testing.T, handler http.HandlerFunc) string {
	server := httptest.NewServer(handler)
	t.Cleanup(server.Close)
	return server.URL + "/acme/widgets"
}

type transportReading struct{ transient, outside, review bool }

func readTransport(result Result) transportReading {
	return transportReading{transientCloneFailure(result), outsideVolumeFailure(result), reviewTransportFailure(result)}
}

func TestEachFailureGitTracesIsReadFromItsFormat(t *testing.T) {
	t.Parallel()
	failed := transportReading{true, true, true}
	refused := transportReading{false, true, true}
	for _, tc := range []struct {
		name, says string
		url        func(t *testing.T) string
		want       transportReading
	}{
		{"a refused connection", "Failed to connect to", func(t *testing.T) string { return "http://" + testport.Refused(t) + "/acme/widgets" }, failed},
		{"a 503 on the first request", "error: 503", func(t *testing.T) string { return serving(t, refusingFirstRequest(http.StatusServiceUnavailable)) }, failed},
		{"a 403 on the first request", "error: 403", func(t *testing.T) string { return serving(t, refusingFirstRequest(http.StatusForbidden)) }, refused},
		{"a certificate git did not verify", "certificate", func(t *testing.T) string {
			server := httptest.NewTLSServer(refusingFirstRequest(http.StatusForbidden))
			t.Cleanup(server.Close)
			return server.URL + "/acme/widgets"
		}, transportReading{false, false, true}},
		{"the repository GitHub does not find", "remote: Repository not found.\nfatal: repository '", func(t *testing.T) string {
			return serving(t, func(w http.ResponseWriter, _ *http.Request) {
				http.Error(w, "Repository not found.", http.StatusNotFound)
			})
		}, refused},
		{"another origin's 404", "fatal: repository '", func(t *testing.T) string { return serving(t, refusingFirstRequest(http.StatusNotFound)) }, transportReading{}},
		{"the credential refused", "fatal: Authentication failed for '", func(t *testing.T) string {
			return strings.Replace(serving(t, refusingFirstRequest(http.StatusUnauthorized)), "http://", "http://reader:wrong@", 1)
		}, refused},
		{"a 500 on the pack request", "error: RPC failed; HTTP 500", func(t *testing.T) string {
			return serving(t, gitServer(t, "", func(w http.ResponseWriter) { http.Error(w, "Not this time.", http.StatusInternalServerError) }))
		}, failed},
		{"a reset after the server's progress", "error: RPC failed; curl ", func(t *testing.T) string {
			return serving(t, gitServer(t, "", resettingAfter(t, gitPacket("packfile\n")+gitPacket("\x01"+emptyPack)+gitPacket(tracedProgress)+"0040\x02x")))
		}, failed},
		{"a pack cut in its data", "fatal: early EOF", func(t *testing.T) string {
			return serving(t, gitServer(t, "", answering(gitPacket("packfile\n")+gitPacket("\x01PACK\x00\x00\x00\x02\x00\x00\x00\x01\x95")+"0000")))
		}, failed},
		{"a pack answer that ended before its pack", "fatal: protocol error: bad pack header", func(t *testing.T) string {
			return serving(t, gitServer(t, "", answering(gitPacket("packfile\n")+gitPacket("\x01NOTAPACK0000")+"0000")))
		}, failed},
		{"a stream that ended after the server's progress", "fatal: the remote end hung up unexpectedly", func(t *testing.T) string {
			return serving(t, gitServer(t, "=sideband-all", answering(gitPacket(tracedProgress)+"00ff\x02abc")))
		}, failed},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			result := fetchWithGit(t, tc.url(t))
			if !strings.Contains(result.Stderr, tc.says) {
				t.Fatalf("git fetch said %q; want %q in it", result.Stderr, tc.says)
			}
			if got := readTransport(result); got != tc.want {
				t.Fatalf("git's failure %q reads as transient %t, outside the volume %t, review %t; want %t, %t, %t", result.Stderr,
					got.transient, got.outside, got.review, tc.want.transient, tc.want.outside, tc.want.review)
			}
		})
	}
}

func TestAServersSidebandWordsAreNoTransportFailure(t *testing.T) {
	t.Parallel()
	reset := "error: RPC failed; curl 56 Recv failure: Connection reset by peer"
	access := "fatal: unable to access 'https://github.com/acme/widgets/': "
	for _, tc := range []struct{ name, features, answer, says string }{
		{"an error after the server's progress, with curl's words on its next line", "=sideband-all",
			gitPacket(tracedProgress) + gitPacket("ERR Negotiation failed.\n"+reset), "fatal: remote error: Negotiation failed.\n" + reset + "\n"},
		{"a sideband error with curl's words on its next line", "",
			gitPacket("packfile\n") + gitPacket("\x01"+emptyPack) + gitPacket("\x03Negotiation failed.\n"+reset) + "0000", "remote: Negotiation failed.\n" + reset + "\n"},
		{"a sideband error with a cut stream on its next line", "",
			gitPacket("packfile\n") + gitPacket("\x01"+emptyPack) + gitPacket("\x03Negotiation failed.\nfatal: early EOF") + "0000", "remote: Negotiation failed.\nfatal: early EOF\n"},
		{"a sideband error with git's access report on its next line", "",
			gitPacket("packfile\n") + gitPacket("\x01"+emptyPack) + gitPacket("\x03Negotiation failed.\n"+access+"Could not resolve host: github.com") + "0000",
			"remote: Negotiation failed.\n" + access + "Could not resolve host: github.com\n"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			result := fetchWithGit(t, serving(t, gitServer(t, tc.features, answering(tc.answer))))
			if !strings.Contains(result.Stderr, tc.says) {
				t.Fatalf("git fetch said %q; want the server's words %q in it", result.Stderr, tc.says)
			}
			if got := readTransport(result); got != (transportReading{}) {
				t.Fatalf("the server's words %q read as transient %t, outside the volume %t, review %t; want none", result.Stderr, got.transient, got.outside, got.review)
			}
		})
	}
}

func TestARealResetAndAServersCopyOfItsWordsAreToldApart(t *testing.T) {
	t.Parallel()
	const demultiplexed = "\nfatal: error in sideband demultiplexer\n"
	pack := gitPacket("packfile\n") + gitPacket("\x01"+emptyPack)
	genuine := fetchWithGit(t, serving(t, gitServer(t, "", resettingAfter(t, pack+gitPacket(tracedProgress)+"0040\x02x"))))
	said, isServer := strings.CutPrefix(genuine.Stderr, "remote: ")
	said, isDemultiplexed := strings.CutSuffix(said, demultiplexed)
	if !isServer || !isDemultiplexed || !strings.Contains(said, "error: RPC failed; curl ") {
		t.Fatalf("git fetch said %q after the reset; want the server's progress, curl's report and %q", genuine.Stderr, demultiplexed)
	}
	copied := fetchWithGit(t, serving(t, gitServer(t, "", answering(pack+gitPacket("\x03"+said)+"0000"))))
	if copied.Stderr != genuine.Stderr {
		t.Fatalf("git fetch said %q for the server's copy, want the reset's words %q", copied.Stderr, genuine.Stderr)
	}
	if got := readTransport(genuine); got != (transportReading{true, true, true}) {
		t.Fatalf("the reset %q reads as transient %t, outside the volume %t, review %t; want all three", genuine.Stderr, got.transient, got.outside, got.review)
	}
	if got := readTransport(copied); got != (transportReading{}) {
		t.Fatalf("the server's copy %q reads as transient %t, outside the volume %t, review %t; want none", copied.Stderr, got.transient, got.outside, got.review)
	}
}

func TestATransferWhoseTraceFileTheRunnerCannotMakeStillRuns(t *testing.T) {
	origin := filepath.Join(t.TempDir(), "origin.git")
	runSetup(t, filepath.Dir(origin), "git", "init", "--quiet", "--bare", origin)
	dir, tools := t.TempDir(), testTools(t)
	t.Setenv("TMPDIR", os.DevNull)
	result, err := NewRunnerIn(procgroup.NoReaper, os.Environ(), testTimeout, tools).Run(t.Context(), Command{
		Argv: []string{"git", "ls-remote", origin}, Dir: dir, Timeout: time.Minute})
	if err != nil || result.ExitCode != 0 || result.trace != nil {
		t.Fatalf("git ls-remote with TMPDIR=%s = exit %d, stderr %q, traced %t, %v; want git to run untraced", os.DevNull, result.ExitCode, result.Stderr, result.trace != nil, err)
	}
}

func TestAFixtureFetchIsTracedWhateverTraceTargetTheTestsEnvironmentNames(t *testing.T) {
	t.Setenv("GIT_TRACE2_EVENT", "0")
	fetchWithGit(t, "http://"+testport.Refused(t)+"/acme/widgets")
}
