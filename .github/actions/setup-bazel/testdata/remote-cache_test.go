package remotecache_test

import (
	"context"
	"encoding/json"
	"fmt"
	"net"
	"os"
	"os/exec"
	"os/signal"
	"path/filepath"
	"regexp"
	"slices"
	"strconv"
	"strings"
	"sync"
	"syscall"
	"testing"
	"time"
)

// These native fixture processes communicate over real sockets. The cache stand-in reads its S3
// settings and its credential environment as bazel-remote does, and refuses to listen when they
// would not reach the bucket straight over HTTPS with the session's credentials. It writes what
// it read into its --dir as observed.json, so a test reads what the process received, not a
// printed copy of the expected arguments; no file it writes holds a private value.
func TestMain(m *testing.M) {
	if mode := os.Getenv("CACHE_HELPER"); mode != "" {
		if err := helper(mode); err != nil {
			fmt.Fprintln(os.Stderr, err)
			os.Exit(3)
		}
		os.Exit(0)
	}
	os.Exit(m.Run())
}

func arguments() map[string]string {
	args := map[string]string{}
	for i := 1; i < len(os.Args); i++ {
		key, value, found := strings.Cut(os.Args[i], "=")
		if !found && i+1 < len(os.Args) && !strings.HasPrefix(os.Args[i+1], "--") {
			i++
			value = os.Args[i]
		}
		args[key] = value
	}
	return args
}

func inheritedListener(fd int) (net.Listener, error) {
	if err := syscall.Listen(fd, 128); err != nil {
		return nil, err
	}
	f := os.NewFile(uintptr(fd), "listener")
	defer f.Close()
	return net.FileListener(f)
}

// observed is what the cache stand-in read at its start: only facts that hold no private value.
type observed struct {
	Prefix      string `json:"prefix"`
	Endpoint    string `json:"endpoint"`
	HTTPS       bool   `json:"https"`
	Proxy       bool   `json:"proxy"`
	Auth        bool   `json:"auth"`
	Uploaders   string `json:"uploaders"`
	ACDepsCheck bool   `json:"ac_deps_check"`
}

func helper(mode string) error {
	ctx, cancel := signal.NotifyContext(context.Background(), syscall.SIGTERM, syscall.SIGINT)
	defer cancel()
	a := arguments()
	if mode == "exit" {
		return fmt.Errorf("fixture bucket details must stay in the private process log")
	}
	if mode == "silent" {
		<-ctx.Done()
		return nil
	}
	if mode == "stubborn" {
		signal.Ignore(syscall.SIGTERM)
	}
	if a["--s3.auth_method"] != "access_key" {
		return fmt.Errorf("the cache is not configured for access-key authentication")
	}
	_, plain := a["--s3.disable_ssl"]
	_, noDepsCheck := a["--disable_grpc_ac_deps_check"]
	seen := observed{
		Prefix:   strings.Trim(a["--s3.prefix"], "/"),
		Endpoint: a["--s3.endpoint"],
		HTTPS:    !plain,
		Proxy:    os.Getenv("HTTP_PROXY") != "" || os.Getenv("http_proxy") != "" || os.Getenv("HTTPS_PROXY") != "" || os.Getenv("https_proxy") != "",
		Auth: os.Getenv("BAZEL_REMOTE_S3_ACCESS_KEY_ID") == fixtureCredential("access") &&
			os.Getenv("BAZEL_REMOTE_S3_SECRET_ACCESS_KEY") == fixtureCredential("secret") &&
			os.Getenv("BAZEL_REMOTE_S3_SESSION_TOKEN") == fixtureCredential("session"),
		Uploaders:   a["--num_uploaders"],
		ACDepsCheck: !noDepsCheck,
	}
	if err := os.MkdirAll(a["--dir"], 0o700); err != nil {
		return err
	}
	record, err := json.Marshal(seen)
	if err != nil {
		return err
	}
	if err := os.WriteFile(filepath.Join(a["--dir"], "observed.json"), record, 0o600); err != nil {
		return err
	}
	if !seen.HTTPS || seen.Proxy || !seen.Auth {
		return fmt.Errorf("the cache would not reach S3 straight over HTTPS with the session's credentials")
	}
	grpc, err := inheritedListener(3)
	if err != nil {
		return err
	}
	defer grpc.Close()
	go func() {
		for {
			c, err := grpc.Accept()
			if err != nil {
				return
			}
			c.Close()
		}
	}()
	<-ctx.Done()
	return nil
}

// Reserve a bound, non-listening socket. The fixture inherits the descriptor and starts
// listening only after it read its settings. No test releases a port and hopes to reclaim it.
func reserve(t *testing.T) (*os.File, string) {
	t.Helper()
	fd, err := syscall.Socket(syscall.AF_INET, syscall.SOCK_STREAM, syscall.IPPROTO_TCP)
	if err != nil {
		t.Fatal(err)
	}
	f := os.NewFile(uintptr(fd), "reserved")
	t.Cleanup(func() { f.Close() })
	if err := syscall.Bind(fd, &syscall.SockaddrInet4{Addr: [4]byte{127, 0, 0, 1}}); err != nil {
		t.Fatal(err)
	}
	address, err := syscall.Getsockname(fd)
	if err != nil {
		t.Fatal(err)
	}
	return f, net.JoinHostPort("127.0.0.1", strconv.Itoa(address.(*syscall.SockaddrInet4).Port))
}

// fixtureCredential generates deterministic dummy values for the stand-in processes.
func fixtureCredential(kind string) string {
	return strings.Repeat(kind, 8)
}

// setupRC is the ~/.bazelrc that setup-bazel's first step writes before the cache starts: the
// start adds its lines after these and changes none of them.
const setupRC = "common --repository_cache=/tmp/legion-bazel/repository-cache\ncommon --disk_cache=/tmp/legion-bazel/disk-cache\n"

func baseEnv(t *testing.T) map[string]string {
	t.Helper()
	dir := t.TempDir()
	if err := os.WriteFile(filepath.Join(dir, ".bazelrc"), []byte(setupRC), 0o644); err != nil {
		t.Fatal(err)
	}
	return map[string]string{
		"HOME": dir, "RUNNER_TEMP": dir, "GITHUB_OUTPUT": filepath.Join(dir, "output"),
		"BUILDS": "true", "REPOSITORY": "example/legion", "HEAD_REPOSITORY": "example/legion",
		"LEGION_CACHE_BUCKET": "fixture-bucket", "LEGION_CACHE_REGION": "us-east-1", "LEGION_CACHE_ROLE": "fixture-role",
		"AWS_ACCESS_KEY_ID": fixtureCredential("access"), "AWS_SECRET_ACCESS_KEY": fixtureCredential("secret"), "AWS_SESSION_TOKEN": fixtureCredential("session"),
		"GITHUB_EVENT_NAME": "pull_request", "GITHUB_REF": "refs/pull/7/merge", "BAZEL_REMOTE_WAIT_SECONDS": "2",
		// No proxy from the environment that runs the test: the stand-in reads each spelling.
		"HTTP_PROXY": "", "http_proxy": "", "HTTPS_PROXY": "", "https_proxy": "",
		// No drain bound from the environment that runs the test: each drain test sets its own.
		"BAZEL_REMOTE_DRAIN_SECONDS": "",
	}
}

func command(t *testing.T, env map[string]string, files []*os.File, args ...string) (string, int) {
	t.Helper()
	cmd := exec.Command("bash", append([]string{os.Getenv("REMOTE_CACHE_SCRIPT")}, args...)...)
	for _, kv := range os.Environ() {
		key, _, _ := strings.Cut(kv, "=")
		if _, replaced := env[key]; !replaced {
			cmd.Env = append(cmd.Env, kv)
		}
	}
	for k, v := range env {
		cmd.Env = append(cmd.Env, k+"="+v)
	}
	cmd.ExtraFiles = files
	out, err := cmd.CombinedOutput()
	if err == nil {
		return string(out), 0
	}
	if exit, ok := err.(*exec.ExitError); ok {
		return string(out), exit.ExitCode()
	}
	t.Fatal(err)
	return "", -1
}

func read(t *testing.T, path string) string {
	t.Helper()
	data, err := os.ReadFile(path)
	if err != nil {
		t.Fatal(err)
	}
	return string(data)
}

func wrapper(t *testing.T, mode string) string {
	t.Helper()
	binary, err := os.Executable()
	if err != nil {
		t.Fatal(err)
	}
	path := filepath.Join(t.TempDir(), "helper")
	body := fmt.Sprintf("#!/usr/bin/env bash\nCACHE_HELPER=%s exec %q -test.run='^$' \"$@\"\n", mode, binary)
	if err := os.WriteFile(path, []byte(body), 0o755); err != nil {
		t.Fatal(err)
	}
	return path
}

func warnings(out string) []string {
	var lines []string
	for _, line := range strings.Split(out, "\n") {
		if strings.HasPrefix(line, "::warning::") {
			lines = append(lines, line)
		}
	}
	return lines
}

// warnedCounts is the numbers of the one warning in out, in order, so a test reads what the drain
// counted and not the words around the counts.
func warnedCounts(t *testing.T, out string) []int {
	t.Helper()
	w := warnings(out)
	if len(w) != 1 {
		t.Fatalf("warnings %q, want one", w)
	}
	var counts []int
	for _, digits := range regexp.MustCompile(`\d+`).FindAllString(w[0], -1) {
		n, err := strconv.Atoi(digits)
		if err != nil {
			t.Fatal(err)
		}
		counts = append(counts, n)
	}
	return counts
}

// A fork, a job that builds nothing and every missing identifier start no cache and fail nothing;
// a BUILDS that is neither true nor false is a caller's mistake.
func TestDecideForkAndEveryMissingIdentifier(t *testing.T) {
	for _, c := range []struct {
		name, want string
		code       int
	}{
		{"", "use=true\n", 0},
		{"LEGION_CACHE_BUCKET", "use=false\n", 0},
		{"LEGION_CACHE_REGION", "use=false\n", 0},
		{"LEGION_CACHE_ROLE", "use=false\n", 0},
		{"fork", "use=false\n", 0},
		{"no-build", "use=false\n", 0},
		{"unknown-build", "", 2},
	} {
		t.Run(c.name, func(t *testing.T) {
			env := baseEnv(t)
			switch c.name {
			case "":
			case "fork":
				env["HEAD_REPOSITORY"] = "someone/legion"
			case "no-build":
				env["BUILDS"] = "false"
			case "unknown-build":
				env["BUILDS"] = "maybe"
			default:
				env[c.name] = ""
			}
			out, code := command(t, env, nil, "decide")
			got, _ := os.ReadFile(env["GITHUB_OUTPUT"])
			if code != c.code || string(got) != c.want {
				t.Fatalf("exit %d, GITHUB_OUTPUT %q, output %q; want exit %d and %q", code, got, out, c.code, c.want)
			}
			if len(warnings(out)) != 0 {
				t.Fatalf("decision warned: %q", out)
			}
			if strings.Contains(out, "fixture-bucket") || strings.Contains(out, "fixture-role") {
				t.Fatal("decision disclosed an identifier")
			}
		})
	}
}

// Every run of this repository that builds or tests uses the cache, whatever its event and ref:
// no list of refs narrows it, as the role's trust keeps none.
func TestDecideAdmitsEveryRunOfThisRepository(t *testing.T) {
	for _, c := range []struct{ event, ref string }{
		{"pull_request", "refs/pull/7/merge"},
		{"merge_group", "refs/heads/gh-readonly-queue/main/pr-7-0123456789abcdef"},
		{"schedule", "refs/heads/main"},
		{"workflow_dispatch", "refs/heads/main"},
		{"workflow_dispatch", "refs/heads/force-march/gM8"},
		{"workflow_dispatch", "refs/heads/automation/merge-bot/x"},
		{"workflow_dispatch", "refs/heads/scratch/probe"},
		{"workflow_dispatch", "refs/heads/legion/INFRA-0000"},
	} {
		t.Run(c.event+"/"+c.ref, func(t *testing.T) {
			env := baseEnv(t)
			env["GITHUB_EVENT_NAME"], env["GITHUB_REF"] = c.event, c.ref
			env["GITHUB_REF_NAME"] = strings.TrimPrefix(c.ref, "refs/heads/")
			out, code := command(t, env, nil, "decide")
			if code != 0 || read(t, env["GITHUB_OUTPUT"]) != "use=true\n" {
				t.Fatalf("exit %d, output %q, want use=true", code, out)
			}
			if w := warnings(out); len(w) != 0 {
				t.Fatalf("an admitted run warned: %q", w)
			}
			if strings.Contains(out, "fixture-bucket") || strings.Contains(out, "fixture-role") {
				t.Fatal("decision disclosed an identifier")
			}
		})
	}
}

// The output records the credential action's outcome, not the decision. A sign-in that did not
// succeed fails setup, and no input turns that failure into an uncached run.
func TestSignInSucceedsOrFailsSetup(t *testing.T) {
	for _, c := range []struct {
		name, trust, outcome, use string
		code                      int
	}{
		{"success", "", "success", "true", 0},
		{"failure", "", "failure", "false", 1},
		{"cancelled", "", "cancelled", "false", 1},
		{"skipped", "", "skipped", "false", 1},
		{"failure with an old pending trust input", "pending", "failure", "false", 1},
	} {
		t.Run(c.name, func(t *testing.T) {
			env := baseEnv(t)
			env["READER_TRUST"], env["SIGN_IN_OUTCOME"] = c.trust, c.outcome
			out, code := command(t, env, nil, "signed-in")
			if code != c.code || read(t, env["GITHUB_OUTPUT"]) != "use="+c.use+"\n" {
				t.Fatalf("exit %d, output %q", code, out)
			}
			if c.code != 0 && !strings.Contains(out, "::error::") {
				t.Fatalf("a failed sign-in made no error annotation: %q", out)
			}
			if len(warnings(out)) != 0 {
				t.Fatalf("sign-in warned: %q", out)
			}
			if rc := read(t, filepath.Join(env["HOME"], ".bazelrc")); rc != setupRC {
				t.Fatalf("sign-in outcome configured the cache: %q", rc)
			}
		})
	}
}

func TestStartReachesS3OverHTTPSWithNoProxy(t *testing.T) {
	for _, c := range []struct{ event, ref, prefix string }{
		{"pull_request", "refs/pull/7/merge", ""},
		{"workflow_dispatch", "refs/heads/scratch/probe", "scratch"},
		{"workflow_dispatch", "refs/tags/scratch/probe", "scratch"},
		{"merge_group", "refs/heads/gh-readonly-queue/main/probe", ""},
		{"workflow_dispatch", "refs/heads/legion/INFRA-0000", ""},
	} {
		t.Run(c.event+c.ref, func(t *testing.T) {
			env := baseEnv(t)
			env["GITHUB_EVENT_NAME"], env["GITHUB_REF"] = c.event, c.ref
			env["GITHUB_REF_NAME"] = strings.TrimPrefix(strings.TrimPrefix(c.ref, "refs/heads/"), "refs/tags/")
			fd, addr := reserve(t)
			_, httpAddr := reserve(t)
			env["BAZEL_REMOTE_GRPC_ADDRESS"], env["BAZEL_REMOTE_HTTP_ADDRESS"] = addr, httpAddr
			t.Cleanup(func() { command(t, env, nil, "stop") })
			out, code := command(t, env, []*os.File{fd}, "start", wrapper(t, "cache"), "2.6.4")
			if code != 0 {
				t.Fatalf("exit %d: %s", code, out)
			}
			record := read(t, filepath.Join(env["RUNNER_TEMP"], "bazel-remote", "observed.json"))
			var got observed
			if err := json.Unmarshal([]byte(record), &got); err != nil {
				t.Fatalf("the cache's start was not observed: %v", err)
			}
			want := observed{Prefix: c.prefix, Endpoint: "s3.us-east-1.amazonaws.com", HTTPS: true, Auth: true, Uploaders: "16", ACDepsCheck: true}
			if got != want {
				t.Fatalf("the cache started with %+v, want %+v", got, want)
			}
			rc := read(t, filepath.Join(env["HOME"], ".bazelrc"))
			if !strings.HasPrefix(rc, setupRC) {
				t.Errorf("the start changed setup-bazel's own lines of ~/.bazelrc:\n%s", rc)
			}
			for _, option := range []string{
				"--remote_cache=grpc://" + addr,
				"--remote_upload_local_results=true",
				"--remote_download_regex=.*testlogs/.*",
				"--remote_local_fallback",
				"--incompatible_remote_local_fallback_for_remote_cache",
				"--remote_timeout=10s",
				"--remote_retries=1",
				"--remote_retry_max_delay=1s",
				"--experimental_circuit_breaker_strategy=failure",
				"--experimental_remote_failure_rate_threshold=10",
				"--experimental_remote_failure_window_interval=60s",
				"--experimental_remote_min_call_count_to_compute_failure_rate=10",
			} {
				if !strings.Contains(rc, "common "+option+"\n") {
					t.Errorf("missing read/write or fallback setting %s", option)
				}
			}
			// Bazel's defaults stay: top-level downloads, and 5 retries of a command that lost an input.
			for _, option := range []string{"--remote_upload_local_results=false", "--remote_download_outputs", "--experimental_remote_cache_eviction_retries"} {
				if strings.Contains(rc, option) {
					t.Errorf("~/.bazelrc sets %s:\n%s", option, rc)
				}
			}
			if out, code := command(t, env, nil, "stop"); code != 0 {
				t.Fatalf("stop exit %d: %s", code, out)
			}
			if _, err := os.Stat(filepath.Join(env["RUNNER_TEMP"], "bazel-remote.pid")); !os.IsNotExist(err) {
				t.Fatal("owned cache process state remains")
			}
			for _, private := range []string{"fixture-bucket", "fixture-role", fixtureCredential("access"), fixtureCredential("secret"), fixtureCredential("session")} {
				if strings.Contains(out+rc+record, private) {
					t.Fatal("public output disclosed a private value")
				}
			}
		})
	}
}

func TestStartupFailuresKeepNoRemoteConfiguration(t *testing.T) {
	for _, mode := range []string{"exit", "silent", "occupied", "missing-credentials"} {
		t.Run(mode, func(t *testing.T) {
			env := baseEnv(t)
			fd, addr := reserve(t)
			_, httpAddr := reserve(t)
			env["BAZEL_REMOTE_GRPC_ADDRESS"], env["BAZEL_REMOTE_HTTP_ADDRESS"] = addr, httpAddr
			env["BAZEL_REMOTE_WAIT_SECONDS"] = "1"
			cache := wrapper(t, "exit")
			if mode == "silent" {
				cache = wrapper(t, "silent")
			}
			if mode == "missing-credentials" {
				env["AWS_SESSION_TOKEN"] = ""
			}
			if mode == "occupied" {
				ln, err := net.Listen("tcp", "127.0.0.1:0")
				if err != nil {
					t.Fatal(err)
				}
				defer ln.Close()
				env["BAZEL_REMOTE_GRPC_ADDRESS"] = ln.Addr().String()
			}
			out, code := command(t, env, []*os.File{fd}, "start", cache, "2.6.4")
			if code == 0 {
				t.Fatalf("startup failure passed: %s", out)
			}
			if rc := read(t, filepath.Join(env["HOME"], ".bazelrc")); rc != setupRC {
				t.Fatalf("failed startup configured Bazel:\n%s", rc)
			}
			if _, err := os.Stat(filepath.Join(env["RUNNER_TEMP"], "bazel-remote.pid")); !os.IsNotExist(err) {
				t.Fatal("failed startup left bazel-remote.pid")
			}
			if strings.Contains(out, "fixture bucket details") {
				t.Fatal("private process log was printed")
			}
		})
	}
}

func TestStopNeverSignalsAReusedPID(t *testing.T) {
	env := baseEnv(t)
	path := filepath.Join(env["RUNNER_TEMP"], "bazel-remote.pid")
	if err := os.WriteFile(path, []byte(fmt.Sprintf("%d not-the-process-start-time\n", os.Getpid())), 0o600); err != nil {
		t.Fatal(err)
	}
	if out, code := command(t, env, nil, "stop"); code != 0 {
		t.Fatalf("exit %d: %s", code, out)
	}
}

func TestForcedShutdownFailsStopAndStillEndsTheCache(t *testing.T) {
	env := baseEnv(t)
	fd, addr := reserve(t)
	_, httpAddr := reserve(t)
	env["BAZEL_REMOTE_GRPC_ADDRESS"], env["BAZEL_REMOTE_HTTP_ADDRESS"] = addr, httpAddr
	t.Cleanup(func() { command(t, env, nil, "stop") })
	out, code := command(t, env, []*os.File{fd}, "start", wrapper(t, "stubborn"), "2.6.4")
	if code != 0 {
		t.Fatalf("start exit %d: %s", code, out)
	}
	identity := strings.Fields(read(t, filepath.Join(env["RUNNER_TEMP"], "bazel-remote.pid")))
	out, code = command(t, env, nil, "stop")
	if code != 1 {
		t.Fatalf("stop exit %d, want failure after forcing the owned cache to stop: %s", code, out)
	}
	data, err := os.ReadFile("/proc/" + identity[0] + "/stat")
	if err == nil {
		_, rest, ok := strings.Cut(string(data), ") ")
		fields := strings.Fields(rest)
		if !ok || len(fields) < 20 || fields[19] == identity[1] && fields[0] != "Z" {
			t.Fatal("owned bazel-remote process is still running after stop")
		}
	} else if !os.IsNotExist(err) {
		t.Fatal(err)
	}
	if _, err := os.Stat(filepath.Join(env["RUNNER_TEMP"], "bazel-remote.pid")); !os.IsNotExist(err) {
		t.Fatal("stop left bazel-remote process state")
	}
}

// The drain reads bazel-remote's own log. Each line below is one bazel-remote 2.6.4 writes, after
// Go's log prefix: its gRPC server's lines for the blobs Bazel writes, its S3 client's line for
// each upload and download (bucket, object key, status), and its line for an upload it drops.
// Nothing here runs the pinned binary (.github/ci-tools.yaml's bazel-remote rows), so a version
// that writes other lines passes these tests: run the drain over a real log of that version first.

const emptyDigest = "e3b0c44298fc1c149afbf4c8996fb92427ae41e4649b934ca495991b7852b855"

// digest is a distinct SHA-256-shaped hash for each n.
func digest(n int) string {
	return fmt.Sprintf("%064x", n+0x100)
}

func logLine(format string, args ...any) string {
	return "2026/12/10 06:00:00 " + fmt.Sprintf(format, args...) + "\n"
}

func written(hash string) string {
	return logLine("GRPC BYTESTREAM WRITE COMPLETED: uploads/6f0e2f3a-0000-4000-8000-000000000000/blobs/%s/123", hash)
}

func object(prefix, kind, hash string) string {
	return prefix + kind + "/" + hash[:2] + "/" + hash
}

func uploaded(prefix, kind, hash string) string {
	return logLine("S3 UPLOAD fixture-bucket %s OK", object(prefix, kind, hash))
}

const dropped = "2026/12/10 06:00:00 too many uploads queued\n"

// drainEnv is a job whose bazel-remote wrote log. A pid of 0 writes no bazel-remote.pid; an empty
// log writes no bazel-remote.log.
func drainEnv(t *testing.T, pid int, stamp, log string) map[string]string {
	t.Helper()
	env := baseEnv(t)
	if pid != 0 {
		record := fmt.Sprintf("%d %s\n", pid, stamp)
		if err := os.WriteFile(filepath.Join(env["RUNNER_TEMP"], "bazel-remote.pid"), []byte(record), 0o600); err != nil {
			t.Fatal(err)
		}
	}
	if log != "" {
		if err := os.WriteFile(filepath.Join(env["RUNNER_TEMP"], "bazel-remote.log"), []byte(log), 0o600); err != nil {
			t.Fatal(err)
		}
	}
	return env
}

// running starts a process that stands for the job's bazel-remote while the test runs, and gives
// its PID with the start time remote-cache.sh records beside it (field 22 of /proc/<pid>/stat).
func running(t *testing.T) (int, string) {
	t.Helper()
	cmd := exec.Command("sleep", "60")
	if err := cmd.Start(); err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() {
		_ = cmd.Process.Kill()
		_ = cmd.Wait()
	})
	stat := read(t, fmt.Sprintf("/proc/%d/stat", cmd.Process.Pid))
	fields := strings.Fields(stat[strings.LastIndex(stat, ") ")+2:])
	if len(fields) < 20 {
		t.Fatalf("unreadable /proc stat: %q", stat)
	}
	return cmd.Process.Pid, fields[19]
}

func drain(t *testing.T, env map[string]string) (string, int, time.Duration) {
	t.Helper()
	began := time.Now()
	out, code := command(t, env, nil, "drain")
	return out, code, time.Since(began)
}

// Every accepted upload has its S3 line, so the drain ends at once though bazel-remote still runs.
// Nothing else is waited for: a skipped write (the blob was there already), the empty blob, which
// bazel-remote never sends, a put that failed, and a second write of one blob.
func TestDrainReturnsAtOnceWhenEveryAcceptedUploadIsShownComplete(t *testing.T) {
	pid, stamp := running(t)
	zstd, put, action := digest(2), digest(3), digest(4)
	log := written(digest(1)) +
		logLine("GRPC BYTESTREAM WRITE COMPLETED: uploads/6f0e2f3a-0000-4000-8000-000000000001/compressed-blobs/zstd/%s/45", zstd) +
		logLine("GRPC BYTESTREAM SKIPPED WRITE: uploads/6f0e2f3a-0000-4000-8000-000000000002/blobs/%s/10", digest(9)) +
		written(emptyDigest) +
		logLine("GRPC CAS PUT %s OK", put) +
		logLine("GRPC CAS PUT %s OK", emptyDigest) +
		logLine("GRPC CAS PUT %s OK", put) +
		logLine("GRPC AC PUT %s OK", action) +
		logLine("GRPC AC PUT %s Blob size 5 too large", digest(10)) +
		written(digest(1)) +
		uploaded("", "cas", digest(1)) +
		uploaded("scratch/", "cas", zstd) +
		// Already in the bucket: bazel-remote fetched it before Bazel wrote it again.
		logLine("S3 DOWNLOAD fixture-bucket %s OK", object("", "cas", put)) +
		uploaded("", "ac", action) +
		logLine("S3 DOWNLOAD fixture-bucket %s NOT FOUND", object("", "ac", digest(11)))
	env := drainEnv(t, pid, stamp, log)
	env["BAZEL_REMOTE_DRAIN_SECONDS"] = "30"
	out, code, took := drain(t, env)
	if code != 0 || len(warnings(out)) != 0 {
		t.Fatalf("exit %d, output %q; want a success with no warning", code, out)
	}
	if got := hitCounts(t, out); got != [3]int{} {
		t.Fatalf("hits %v from a log that read no action cache entry, want none: %q", got, out)
	}
	if took > 5*time.Second {
		t.Fatalf("the drain waited %s for uploads that were all complete", took)
	}
}

// While bazel-remote runs, the drain waits for the last queued upload's S3 line, then succeeds.
// Until that line is written the drain can end only at its 10 s bound, with a warning, so a quiet
// success well before the bound shows it read the line written after 250 ms.
func TestDrainWaitsForTheLastUploadWhileBazelRemoteRuns(t *testing.T) {
	pid, stamp := running(t)
	log := written(digest(1)) + logLine("GRPC AC PUT %s OK", digest(2)) + uploaded("", "cas", digest(1))
	env := drainEnv(t, pid, stamp, log)
	env["BAZEL_REMOTE_DRAIN_SECONDS"] = "10"
	path := filepath.Join(env["RUNNER_TEMP"], "bazel-remote.log")
	var appended sync.WaitGroup
	appended.Add(1)
	go func() {
		defer appended.Done()
		time.Sleep(250 * time.Millisecond)
		f, err := os.OpenFile(path, os.O_APPEND|os.O_WRONLY, 0)
		if err != nil {
			t.Error(err)
			return
		}
		defer f.Close()
		if _, err := f.WriteString(uploaded("", "ac", digest(2))); err != nil {
			t.Error(err)
		}
	}()
	out, code, took := drain(t, env)
	appended.Wait()
	if code != 0 || len(warnings(out)) != 0 {
		t.Fatalf("exit %d, output %q; want a success with no warning", code, out)
	}
	if took < 200*time.Millisecond || took > 8*time.Second {
		t.Fatalf("the drain took %s; want it to wait for the upload written after 250ms, and no longer", took)
	}
}

// A dropped upload names no blob, and never completes: the drain takes the drops off the count it
// waits for, ends at once, and warns with the counts alone.
func TestDrainCountsDroppedUploadsWithoutWaitingForThem(t *testing.T) {
	pid, stamp := running(t)
	log := written(digest(1)) + written(digest(2)) + logLine("GRPC CAS PUT %s OK", digest(3)) +
		dropped + dropped + uploaded("", "cas", digest(1))
	env := drainEnv(t, pid, stamp, log)
	env["BAZEL_REMOTE_DRAIN_SECONDS"] = "30"
	out, code, took := drain(t, env)
	if code != 0 {
		t.Fatalf("exit %d: %s", code, out)
	}
	if took > 5*time.Second {
		t.Fatalf("the drain waited %s for uploads bazel-remote dropped", took)
	}
	// The counts: uploads not shown finished, the bound in seconds, failed uploads and drops.
	if got, want := warnedCounts(t, out), []int{0, 30, 0, 2}; !slices.Equal(got, want) {
		t.Fatalf("warning counts %v, want %v: %q", got, want, out)
	}
	if strings.Contains(out, "fixture-bucket") {
		t.Fatal("the drain printed a line of the private log")
	}
}

// An upload that S3 refused finishes, so the drain does not wait for it, and it is not stored, so
// the drain warns with it counted as failed: an expired session or a refused write loses the
// upload. A blob that a later upload stored, or that the bucket already held, did not fail.
func TestDrainCountsFailedUploads(t *testing.T) {
	pid, stamp := running(t)
	refused, retried, held := digest(31), digest(32), digest(33)
	log := written(refused) + logLine("GRPC CAS PUT %s OK", retried) + logLine("GRPC AC PUT %s OK", held) +
		logLine("S3 UPLOAD fixture-bucket %s The provided token has expired.", object("", "cas", refused)) +
		logLine("S3 UPLOAD fixture-bucket %s Access Denied.", object("", "cas", retried)) +
		uploaded("", "cas", retried) +
		logLine("S3 UPLOAD fixture-bucket %s Access Denied.", object("", "ac", held)) +
		logLine("S3 DOWNLOAD fixture-bucket %s OK", object("", "ac", held))
	env := drainEnv(t, pid, stamp, log)
	env["BAZEL_REMOTE_DRAIN_SECONDS"] = "30"
	out, code, took := drain(t, env)
	if code != 0 {
		t.Fatalf("exit %d: %s", code, out)
	}
	if took > 5*time.Second {
		t.Fatalf("the drain waited %s for uploads that had finished", took)
	}
	if got, want := warnedCounts(t, out), []int{0, 30, 1, 0}; !slices.Equal(got, want) {
		t.Fatalf("warning counts %v, want %v: %q", got, want, out)
	}
	if strings.Contains(out, "fixture-bucket") {
		t.Fatal("the drain printed a line of the private log")
	}
}

// At its bound, or once bazel-remote no longer runs, the drain warns with the counts and succeeds.
// A download that found nothing shows no upload complete. The bound is counted in bash's whole
// SECONDS, so a bound of 2 waits more than 1 s and not much more than 2 s.
func TestDrainWarnsAtItsBoundAndNeverFails(t *testing.T) {
	log := logLine("GRPC CAS PUT %s OK", digest(1)) + logLine("GRPC AC PUT %s OK", digest(2)) +
		logLine("S3 DOWNLOAD fixture-bucket %s NOT FOUND", object("", "cas", digest(1)))
	for _, c := range []struct {
		name, seconds string
		running       bool
		least, most   time.Duration
	}{
		{"the bound", "2", true, time.Second, 8 * time.Second},
		{"a bound of zero", "0", true, 0, 5 * time.Second},
		{"bazel-remote gone", "30", false, 0, 5 * time.Second},
	} {
		t.Run(c.name, func(t *testing.T) {
			pid, stamp := os.Getpid(), "not-the-process-start-time"
			if c.running {
				pid, stamp = running(t)
			}
			env := drainEnv(t, pid, stamp, log)
			env["BAZEL_REMOTE_DRAIN_SECONDS"] = c.seconds
			out, code, took := drain(t, env)
			if code != 0 {
				t.Fatalf("exit %d: %s", code, out)
			}
			if took < c.least || took > c.most {
				t.Fatalf("the drain took %s, want between %s and %s", took, c.least, c.most)
			}
			seconds, err := strconv.Atoi(c.seconds)
			if err != nil {
				t.Fatal(err)
			}
			if got, want := warnedCounts(t, out), []int{2, seconds, 0, 0}; !slices.Equal(got, want) {
				t.Fatalf("warning counts %v, want %v: %q", got, want, out)
			}
			if strings.Contains(out, "fixture-bucket") {
				t.Fatal("the drain printed a line of the private log")
			}
		})
	}
}

func TestDrainRefusesABoundThatIsNoNumber(t *testing.T) {
	pid, stamp := running(t)
	env := drainEnv(t, pid, stamp, written(digest(1)))
	env["BAZEL_REMOTE_DRAIN_SECONDS"] = "soon"
	out, code, _ := drain(t, env)
	if code != 1 || !strings.Contains(out, "::error::") {
		t.Fatalf("exit %d, output %q; want the bound refused", code, out)
	}
}

// A job that started no bazel-remote, or whose process state is gone, has nothing to wait for.
func TestDrainWithNoBazelRemoteReturnsAtOnce(t *testing.T) {
	pending := written(digest(1))
	for _, c := range []struct {
		name string
		pid  bool
		log  string
	}{
		{"neither file", false, ""},
		{"no log", true, ""},
		{"no process state", false, pending},
	} {
		t.Run(c.name, func(t *testing.T) {
			pid, stamp := 0, ""
			if c.pid {
				pid, stamp = running(t)
			}
			env := drainEnv(t, pid, stamp, c.log)
			env["BAZEL_REMOTE_DRAIN_SECONDS"] = "30"
			out, code, took := drain(t, env)
			if code != 0 || out != "" {
				t.Fatalf("exit %d, output %q; want a quiet success", code, out)
			}
			if took > 5*time.Second {
				t.Fatalf("the drain waited %s with no bazel-remote", took)
			}
		})
	}
}

// hitCounts is the build, test and unread counts of the one remote-cache-hits line in out.
func hitCounts(t *testing.T, out string) [3]int {
	t.Helper()
	var counts [][]string
	for _, line := range strings.Split(out, "\n") {
		if m := regexp.MustCompile(`^setup-bazel remote-cache-hits: build=(\d+) test=(\d+) unread=(\d+)$`).FindStringSubmatch(line); m != nil {
			counts = append(counts, m[1:])
		}
	}
	if len(counts) != 1 {
		t.Fatalf("%d remote-cache-hits lines in %q, want one", len(counts), out)
	}
	var got [3]int
	for i, digits := range counts[0] {
		n, err := strconv.Atoi(digits)
		if err != nil {
			t.Fatal(err)
		}
		got[i] = n
	}
	return got
}

// entry puts an action cache entry in bazel-remote's directory as bazel-remote keeps one it served,
// at ac.v2/<first two digits>/<hash>-<random>.
func entry(t *testing.T, env map[string]string, hash string, body []byte) {
	t.Helper()
	dir := filepath.Join(env["RUNNER_TEMP"], "bazel-remote", "ac.v2", hash[:2])
	if err := os.MkdirAll(dir, 0o700); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(dir, hash+"-4242"), body, 0o600); err != nil {
		t.Fatal(err)
	}
}

// The drain counts each action cache entry the job read and did not write, once however often it
// was read: test where the entry names an output under testlogs/, build otherwise, and unread
// where bazel-remote's directory no longer holds it. A miss and an entry the job wrote itself and
// read back are no remote hit.
func TestDrainCountsTheJobsRemoteHits(t *testing.T) {
	pid, stamp := running(t)
	testEntry, buildEntry, own, gone, miss, unchecked := digest(21), digest(22), digest(23), digest(24), digest(25), digest(26)
	log := logLine("GRPC AC GET %s OK", testEntry) +
		logLine("GRPC AC GET %s OK", buildEntry) +
		logLine("GRPC AC GET %s OK", buildEntry) +
		logLine("GRPC AC GET %s NOT FOUND", own) +
		logLine("GRPC AC PUT %s OK", own) +
		logLine("GRPC AC GET %s OK", own) +
		uploaded("", "ac", own) +
		logLine("GRPC AC GET %s OK", gone) +
		logLine("GRPC AC GET %s NOT FOUND", miss) +
		logLine("GRPC AC GET NODEPSCHECK %s OK", unchecked)
	env := drainEnv(t, pid, stamp, log)
	env["BAZEL_REMOTE_DRAIN_SECONDS"] = "30"
	entry(t, env, testEntry, []byte("\n\x2cbazel-out/k8-fastbuild/testlogs/tools/x/x_test/test.log\x12"))
	entry(t, env, buildEntry, []byte("\n\x1dbazel-out/k8-fastbuild/bin/x.a\x12"))
	entry(t, env, own, []byte("\n\x2cbazel-out/k8-fastbuild/testlogs/tools/y/y_test/test.xml\x12"))
	entry(t, env, unchecked, []byte("\n\x1dbazel-out/k8-fastbuild/bin/y.a\x12"))
	out, code, _ := drain(t, env)
	if code != 0 || len(warnings(out)) != 0 {
		t.Fatalf("exit %d, output %q; want a success with no warning", code, out)
	}
	if got, want := hitCounts(t, out), [3]int{2, 1, 1}; got != want {
		t.Fatalf("hits build, test, unread %v, want %v: %q", got, want, out)
	}
	if strings.Contains(out, "fixture-bucket") {
		t.Fatal("the drain printed a line of the private log")
	}
}
