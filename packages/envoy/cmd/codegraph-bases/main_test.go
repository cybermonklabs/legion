package main

import (
	"bufio"
	"bytes"
	"encoding/json"
	"errors"
	"io"
	"io/fs"
	"maps"
	"net"
	"net/http"
	"net/http/httptest"
	"net/url"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"sync/atomic"
	"testing"

	"github.com/sjawhar/envoy/internal/codegraphbases"
)

func TestPrepareRefusesEngineEntryOriginsBeforeRefresh(t *testing.T) {
	var requests atomic.Int32
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.Method == http.MethodGet && r.URL.Path == "/computeMetadata/v1/instance/zone" {
			w.Header().Set("Metadata-Flavor", "Google")
			_, _ = io.WriteString(w, "projects/1/zones/us-west1-a")
			return
		}
		requests.Add(1)
		west := r.URL.Path == "/storage/v1/b/example-west/o/v1/sources.json"
		central := r.URL.Path == "/storage/v1/b/example-central/o/v1/sources.json"
		if r.Method != http.MethodGet || (!west && !central) || r.URL.Query().Get("alt") != "media" {
			t.Errorf("unexpected Storage request %s %s", r.Method, r.URL.RequestURI())
			http.Error(w, "unexpected Storage request", http.StatusBadRequest)
			return
		}
		w.Header().Set("Content-Type", "application/json")
		w.Header().Set("X-Goog-Generation", "1")
		_, _ = io.WriteString(w, `{"revision":1,"sources":[]}`)
	}))
	t.Cleanup(server.Close)
	t.Setenv("STORAGE_EMULATOR_HOST", server.URL)
	t.Setenv("GCE_METADATA_HOST", server.Listener.Addr().String())
	t.Setenv("CODEGRAPH_BASES_BUCKETS", "us-west1=example-west,us-central1=example-central")
	t.Setenv("CODEGRAPH_BASES_IMAGE_LIST", filepath.Join(t.TempDir(), "absent.json"))
	t.Setenv("GIT_CONFIG_GLOBAL", "/dev/null")
	t.Setenv("GIT_CONFIG_NOSYSTEM", "1")
	t.Setenv("GIT_CONFIG_COUNT", "0")
	t.Setenv("GIT_CONFIG_PARAMETERS", "")

	bin := t.TempDir()
	const engine = `{"engine":{},"hash":"44136fa355b3678a1146ad16f7e8649e94fb4fc21fe77e8310c060f61caaff8a"}`
	for name, script := range map[string]string{
		"codegraph":        "#!/bin/sh\n[ \"$*\" = 'base engine-id' ] || exit 64\nprintf '%s\\n' '" + engine + "'\n",
		"record-ssh":       "#!/bin/sh\nprintf 'ssh\\n' >\"$RECORD\"\nprintf '%s\\n' \"$@\" >>\"$RECORD\"\nexit 1\n",
		"record-git-proxy": "#!/bin/sh\nprintf 'git\\n%s\\n' \"$1\" >\"$RECORD\"\nexit 1\n",
	} {
		if err := os.WriteFile(filepath.Join(bin, name), []byte(script), 0700); err != nil {
			t.Fatal(err)
		}
	}
	t.Setenv("PATH", bin+string(os.PathListSeparator)+os.Getenv("PATH"))

	proxy, err := net.Listen("tcp", "127.0.0.1:0")
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = proxy.Close() })
	proxied := make(chan string, 16)
	go func() {
		for {
			conn, err := proxy.Accept()
			if err != nil {
				return
			}
			line, _ := bufio.NewReader(conn).ReadString('\n')
			proxied <- line
			_, _ = io.WriteString(conn, "HTTP/1.1 502 Bad Gateway\r\nContent-Length: 0\r\nConnection: close\r\n\r\n")
			_ = conn.Close()
		}
	}()
	gitContact := func(t *testing.T, origin string) (string, []byte) {
		t.Helper()
		record := filepath.Join(t.TempDir(), "record")
		var env []string
		for _, variable := range os.Environ() {
			if !strings.HasPrefix(variable, "GIT_") && !strings.HasPrefix(variable, "SSH_") {
				env = append(env, variable)
			}
		}
		cmd := exec.CommandContext(t.Context(), "git", "-c", "http.proxy=http://"+proxy.Addr().String(), "ls-remote", origin)
		cmd.Dir = t.TempDir()
		cmd.Env = append(env, "GIT_CONFIG_GLOBAL=/dev/null", "GIT_CONFIG_NOSYSTEM=1", "GIT_CONFIG_COUNT=0", "GIT_CONFIG_PARAMETERS=",
			"GIT_SSH_COMMAND=record-ssh", "GIT_SSH_VARIANT=ssh", "GIT_PROXY_COMMAND=record-git-proxy", "GIT_TERMINAL_PROMPT=0",
			"NO_PROXY=", "no_proxy=", "LC_ALL=C.UTF-8", "RECORD="+record)
		out, _ := cmd.CombinedOutput()
		select {
		case line := <-proxied:
			method, target, _ := strings.Cut(strings.TrimSpace(line), " ")
			target, _, _ = strings.Cut(target, " ")
			if method == http.MethodConnect {
				target = "//" + target
			}
			locator, err := url.Parse(target)
			if err != nil {
				t.Fatalf("Git sent the proxy %q for %q: %v", line, origin, err)
			}
			return strings.ToLower(locator.Hostname()), out
		default:
		}
		recorded, err := os.ReadFile(record)
		if errors.Is(err, fs.ErrNotExist) {
			return "", out
		}
		if err != nil {
			t.Fatal(err)
		}
		lines := strings.Split(strings.TrimSuffix(string(recorded), "\n"), "\n")
		switch {
		case lines[0] == "ssh" && len(lines) >= 3:
			destination := lines[len(lines)-2]
			return strings.ToLower(destination[strings.LastIndexByte(destination, '@')+1:]), out
		case lines[0] == "git" && len(lines) == 2:
			return strings.ToLower(lines[1]), out
		}
		t.Fatalf("Git ran its transport with %q for %q", recorded, origin)
		return "", out
	}
	gitOutput := func(t *testing.T, dir string, args ...string) string {
		t.Helper()
		cmd := exec.CommandContext(t.Context(), "git", args...)
		cmd.Dir = dir
		var stderr bytes.Buffer
		cmd.Stderr = &stderr
		out, err := cmd.Output()
		if err != nil {
			t.Fatalf("git %v: %v: %s", args, err, stderr.Bytes())
		}
		return strings.TrimSuffix(string(out), "\n")
	}
	newCheckout := func(t *testing.T, origin string, extra ...[]string) string {
		t.Helper()
		checkout := t.TempDir()
		for _, args := range append([][]string{{"init", "--quiet"}, {"remote", "add", "origin", origin}}, extra...) {
			gitOutput(t, checkout, args...)
		}
		return checkout
	}
	prepare := func(t *testing.T, checkout string) (int32, error) {
		t.Helper()
		before := requests.Load()
		err := run(t.Context(), []string{"prepare", "--checkout", checkout, "--store", t.TempDir()}, io.Discard, io.Discard)
		return requests.Load() - before, err
	}
	for _, name := range []string{"marks-read", "marks-read.lock", "rebuild.lock", "build.lock"} {
		for _, host := range []string{name, strings.ToUpper(name)} {
			t.Run(host, func(t *testing.T) {
				reads, err := prepare(t, newCheckout(t, "https://"+host+"/owner/widget.git"))
				if err == nil || !strings.Contains(err.Error(), `reserved repository host "`+name+`"`) || reads != 0 {
					t.Fatalf("prepare for %q: err=%v, bucket requests=%d, want reserved-host refusal before refresh", host, err, reads)
				}
			})
		}
	}
	for _, tc := range []struct{ name, origin, repo string }{
		{"ordinary", "https://mirror.lock/owner/widget.git", "mirror.lock/owner/widget"},
		{"ordinary-github", "https://github.com/owner/widget", "github.com/owner/widget"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			reads, err := prepare(t, newCheckout(t, tc.origin))
			if err == nil || err.Error() != "unlisted: "+tc.repo || reads != 1 {
				t.Fatalf("prepare for ordinary unlisted origin %q: err=%v, bucket requests=%d, want one source-list read", tc.origin, err, reads)
			}
		})
	}
	const ordinaryURL = "https://mirror.lock/owner/widget.git"
	const reservedURL = "https://build.lock/owner/widget.git"
	const mappedURL = "https://build\uff0elock/owner/widget.git"
	for _, tc := range []struct{ name, configured, effective string }{
		{"configured-origin", ordinaryURL, reservedURL},
		{"effective-origin", reservedURL, ordinaryURL},
		{"configured-origin-mapped-host", ordinaryURL, mappedURL},
		{"effective-origin-mapped-host", mappedURL, ordinaryURL},
	} {
		t.Run(tc.name, func(t *testing.T) {
			checkout := newCheckout(t, tc.configured, []string{"config", "url." + tc.effective + ".insteadOf", tc.configured})
			if got := gitOutput(t, checkout, "remote", "get-url", "origin"); got != tc.effective {
				t.Fatalf("Git resolved origin %q to %q, want %q", tc.configured, got, tc.effective)
			}
			reads, err := prepare(t, checkout)
			if err == nil || err.Error() != "unlisted: mirror.lock/owner/widget" || reads != 1 {
				t.Fatalf("prepare with Git rewriting %q to %q: err=%v, bucket requests=%d, want one source-list read for mirror.lock/owner/widget", tc.configured, tc.effective, err, reads)
			}
		})
	}
	for _, tc := range []struct{ name, origin string }{
		{"local-path", "build.lock/widget.git"},
		{"local-path-with-colon", "build.lock/subdir:owner/widget.git"},
		{"remote-helper", "build.lock::owner/widget.git"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			if host, out := gitContact(t, tc.origin); host != "" {
				t.Fatalf("Git contacts %q for %q: %s", host, tc.origin, out)
			}
			reads, err := prepare(t, newCheckout(t, tc.origin))
			if err == nil || err.Error() != "unlisted" || reads != 1 {
				t.Fatalf("prepare for ordinary origin %q: err=%v, bucket requests=%d, want one source-list read", tc.origin, err, reads)
			}
		})
	}
	for _, tc := range []struct{ name, origin string }{
		{"scp", "git@build.lock:owner/widget.git"},
		{"scp-bracketed", "git@[BUILD.LOCK]:owner/widget.git"},
		{"scp-port-in-brackets", "[build.lock:22]:owner/widget"},
		{"scp-user-port-in-brackets", "git@[build.lock:22]:owner/widget"},
		{"scp-user-in-brackets", "[git@build.lock]:owner/widget"},
		{"scp-two-users", "a@b@build.lock:owner/widget"},
		{"scp-text-after-brackets", "[build.lock]x:owner/widget"},
		{"scp-user-text-after-brackets", "u@[build.lock]x:owner/widget"},
		{"scp-two-users-bracketed", "a@b@[build.lock]:owner/widget"},
		{"scp-at-sign-user", "@@build.lock:owner/widget"},
		{"ssh-bracketed-host", "ssh://[build.lock]/owner/widget"},
		{"ssh-user-in-brackets", "ssh://[git@build.lock]/owner/widget"},
		{"ssh-bracketed-host-port", "ssh://[build.lock]:22/owner/widget"},
		{"ssh-user-text-after-brackets", "ssh://u@[build.lock]x/owner/widget"},
		{"ssh-signed-port", "ssh://build.lock:+22/owner/widget"},
		{"ssh-percent-encoded-host", "ssh://build%2elock/owner/widget"},
		{"ssh-percent-encoded-port", "ssh://build.lock%3a22/owner/widget"},
		{"ssh-percent-encoded-brackets-in-user", "ssh://x%40%5Bbuild.lock%5D@mirror.lock/owner/widget"},
		{"git-plus-ssh-bracketed-host", "git+ssh://[build.lock]/owner/widget"},
		{"git-bracketed-host", "git://[build.lock]/owner/widget"},
		{"https-percent-encoded-host", "https://build%2elock/owner/widget"},
		{"https-bracket-in-password", "https://user:pa[ss@build.lock/owner/widget"},
		{"https-bracket-in-user", "https://[x@build.lock/owner/widget"},
		{"ftp", "ftp://build.lock/owner/widget"},
		{"ftps", "ftps://build.lock/owner/widget"},
		{"https-helper", "https::https://build.lock/owner/widget"},
		{"http-helper", "http::https://build.lock/owner/widget"},
		{"ftp-helper", "ftp::ftp://build.lock/owner/widget"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			host, out := gitContact(t, tc.origin)
			if host == "" {
				t.Fatalf("Git contacts no host for %q: %s", tc.origin, out)
			}
			reads, err := prepare(t, newCheckout(t, tc.origin))
			if err == nil || !strings.Contains(err.Error(), `reserved repository host "`+host+`"`) || reads != 0 {
				t.Fatalf("prepare for %q, which Git contacts %q for: err=%v, bucket requests=%d, want reserved-host refusal before refresh", tc.origin, host, err, reads)
			}
		})
	}
	for _, tc := range []struct{ name, origin, contacted string }{
		{"https-three-slashes", "https:///build.lock/owner/widget", "build.lock"},
		{"ftp-three-slashes", "ftp:///build.lock/owner/widget", "build.lock"},
		{"https-helper-three-slashes", "https::https:///build.lock/owner/widget", "build.lock"},
		{"https-fullwidth-dot", "https://build\uff0elock/owner/widget", "build.lock"},
		{"https-percent-encoded-fullwidth-dot", "https://build%EF%BC%8Elock/owner/widget", "build.lock"},
		{"https-three-slashes-invalid-escape", "https:///build.lock/owner/widget%zz", "build.lock"},
		{"https-percent-encoded-fullwidth-dot-and-letter", "https://build%EF%BC%8Elo%63k/owner/widget", "build.lock"},
		{"https-fullwidth-letter", "https://\uff42uild.lock/owner/widget", "build.lock"},
		{"https-soft-hyphen", "https://bu\u00adild.lock/owner/widget", "build.lock"},
		{"https-helper-address-without-scheme", "https::build.lock/x://y", "build.lock"},
		{"https-trailing-dot", "https://build.lock./owner/widget", "build.lock."},
		{"https-repository-host-differs", "https:///mirror.lock/owner/widget", "mirror.lock"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			if host, out := gitContact(t, tc.origin); host != tc.contacted {
				t.Fatalf("Git contacts %q for %q, want %q: %s", host, tc.origin, tc.contacted, out)
			}
			reads, err := prepare(t, newCheckout(t, tc.origin))
			if !errors.Is(err, codegraphbases.ErrUnlisted) || reads != 0 {
				t.Fatalf("prepare for %q, which Git contacts %q for: err=%v, bucket requests=%d, want an unlisted refusal before refresh", tc.origin, tc.contacted, err, reads)
			}
		})
	}
}

func TestTestCommandsRefuseProductionBeforeOperating(t *testing.T) {
	const testPair = "west=example-bases-test,central=example-bases-test-central"
	const prodPair = "west=example-bases-prod,central=example-bases-prod-central"
	const generation = "00000000-0000-4000-8000-000000000001"
	commands := [][]string{
		{"guard", "--test"},
		{"publish", "--test", "--list", "source-list.json"},
		{"publish", "--test", "--engine-store", "/example", "--generation", generation, "--engine-row", "engine-row.json"},
		{"publish", "--test", "--withdraw", generation},
		{"fetch", "--test", "--repo", "github.com/example/widget", "--engine", strings.Repeat("a", 64), "--generation", generation, "--store", t.TempDir()},
	}
	for _, tc := range []struct {
		name, target, test, prod string
		marker                   string
		readCount                int32
		want                     string
	}{
		{"production not configured as test", prodPair, testPair, prodPair, "test", 0, "outside the configured test pair"},
		{"overlapping pairs", testPair, testPair, testPair, "test", 0, "overlap"},
		{"misconfigured production target", prodPair, prodPair, testPair, "production", 1, `has role "production"`},
		{"missing role marker", testPair, testPair, prodPair, "", 1, "test role"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			var reads, operations atomic.Int32
			server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
				if r.Method != http.MethodGet || !strings.HasSuffix(r.URL.Path, "/v1/bucket-role.json") {
					operations.Add(1)
					w.WriteHeader(http.StatusBadRequest)
					return
				}
				reads.Add(1)
				w.Header().Set("Content-Type", "application/json")
				if tc.marker == "" {
					w.WriteHeader(http.StatusNotFound)
					_, _ = io.WriteString(w, `{"error":{"message":"not found","code":404}}`)
					return
				}
				_, _ = io.WriteString(w, `{"role":"`+tc.marker+`"}`)
			}))
			defer server.Close()
			t.Setenv("STORAGE_EMULATOR_HOST", server.URL)
			for _, command := range commands {
				args := append(command[:len(command):len(command)], "--buckets", tc.target, "--test-buckets", tc.test, "--production-buckets", tc.prod)
				if err := run(t.Context(), args, io.Discard, io.Discard); err == nil || !strings.Contains(err.Error(), tc.want) {
					t.Errorf("%v returned %v, expected %q", command, err, tc.want)
				}
			}
			if got, expected := reads.Load(), tc.readCount*int32(len(commands)); got != expected || operations.Load() != 0 {
				t.Fatalf("got %d marker reads and %d other calls, wanted %d marker reads only", got, operations.Load(), expected)
			}
		})
	}
}

func TestEngineRowOnlyAllowedForTestSeeds(t *testing.T) {
	const generation = "00000000-0000-4000-8000-000000000001"
	var operations atomic.Int32
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		operations.Add(1)
		w.WriteHeader(http.StatusBadRequest)
	}))
	t.Cleanup(server.Close)
	t.Setenv("STORAGE_EMULATOR_HOST", server.URL)
	for _, tc := range []struct {
		args []string
		want string
	}{
		{[]string{"--engine-store", "/example", "--generation", generation}, "--test is required"},
		{[]string{"--test", "--list", "sources.json"}, "choose one of"},
		{[]string{"--test", "--withdraw", generation}, "choose one of"},
	} {
		command := append([]string{"publish", "--engine-row", "engine-row.json"}, tc.args...)
		if err := run(t.Context(), command, io.Discard, io.Discard); err == nil || !strings.Contains(err.Error(), tc.want) {
			t.Errorf("%v returned %v, expected %q", command, err, tc.want)
		}
	}
	if got := operations.Load(); got != 0 {
		t.Fatalf("refused commands made %d Storage requests", got)
	}
}

func TestGuardChecksBothTestMarkers(t *testing.T) {
	var reads atomic.Int32
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.Method != http.MethodGet || !strings.HasSuffix(r.URL.Path, "/v1/bucket-role.json") {
			t.Errorf("unexpected method/path %s %s", r.Method, r.URL.Path)
			w.WriteHeader(http.StatusBadRequest)
			return
		}
		reads.Add(1)
		_, _ = io.WriteString(w, `{"role":"test"}`)
	}))
	defer server.Close()
	t.Setenv("STORAGE_EMULATOR_HOST", server.URL)
	buckets := []string{"--buckets", "w=example-bases-test,c=example-bases-test-central", "--test-buckets", "w=example-bases-test,c=example-bases-test-central", "--production-buckets", "w=example-bases-prod,c=example-bases-prod-central"}
	for _, tc := range []struct {
		name string
		args []string
	}{
		{"explicit test flag", []string{"guard", "--test"}},
		{"plain guard", []string{"guard"}},
	} {
		t.Run(tc.name, func(t *testing.T) {
			before := reads.Load()
			err := run(t.Context(), append(tc.args, buckets...), io.Discard, io.Discard)
			if got := reads.Load() - before; err != nil || got != 2 {
				t.Fatalf("test pair guard: %v (%d marker reads)", err, got)
			}
		})
	}
}

func TestSourcesPrintBindsTheConfiguredPair(t *testing.T) {
	var requests atomic.Int32
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.Method != http.MethodGet || !strings.HasSuffix(r.URL.Path, "/v1/sources.json") {
			t.Errorf("unexpected request %s %s", r.Method, r.URL.Path)
			w.WriteHeader(http.StatusBadRequest)
			return
		}
		requests.Add(1)
		w.Header().Set("X-Goog-Generation", "1")
		_, _ = io.WriteString(w, `{"revision":15,"sources":[{"repo":"github.com/example/widget","repositoryId":123456789,"defaultBranch":"main"}]}`)
	}))
	t.Cleanup(server.Close)
	t.Setenv("STORAGE_EMULATOR_HOST", server.URL)
	var output bytes.Buffer
	args := []string{"sources", "--print", "--buckets", "west=example-bases-test,central=example-bases-test-central"}
	if err := run(t.Context(), args, &output, io.Discard); err != nil {
		t.Fatal(err)
	}
	var result struct {
		Revision int64             `json:"revision"`
		Buckets  map[string]string `json:"buckets"`
	}
	if err := json.Unmarshal(output.Bytes(), &result); err != nil {
		t.Fatal(err)
	}
	want := map[string]string{"west": "example-bases-test", "central": "example-bases-test-central"}
	if got := requests.Load(); got < 1 || result.Revision != 15 || !maps.Equal(result.Buckets, want) {
		t.Fatalf("sources --print returned %s after %d storage reads, want revision 15 for %v", &output, got, want)
	}
}
