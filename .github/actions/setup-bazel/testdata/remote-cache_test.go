package reader_test

import (
	"context"
	"encoding/json"
	"fmt"
	"net"
	"os"
	"os/exec"
	"os/signal"
	"path/filepath"
	"strconv"
	"strings"
	"syscall"
	"testing"
)

// These native fixture processes communicate over real sockets. The cache stand-in reads its S3
// settings and its credential environment as bazel-remote does, and refuses to listen when they
// would not reach the bucket straight over HTTPS with the session's credentials. It writes what
// it read into its --dir as observed.json, so a test reads what the process received, not a
// printed copy of the expected arguments; no file it writes holds a private value.
func TestMain(m *testing.M) {
	if mode := os.Getenv("READER_HELPER"); mode != "" {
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
	Prefix   string `json:"prefix"`
	Endpoint string `json:"endpoint"`
	HTTPS    bool   `json:"https"`
	Proxy    bool   `json:"proxy"`
	Auth     bool   `json:"auth"`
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
	if a["--s3.auth_method"] != "access_key" || a["--num_uploaders"] != "0" {
		return fmt.Errorf("reader is not configured for read-only access-key authentication")
	}
	_, plain := a["--s3.disable_ssl"]
	seen := observed{
		Prefix:   strings.Trim(a["--s3.prefix"], "/"),
		Endpoint: a["--s3.endpoint"],
		HTTPS:    !plain,
		Proxy:    os.Getenv("HTTP_PROXY") != "" || os.Getenv("http_proxy") != "" || os.Getenv("HTTPS_PROXY") != "" || os.Getenv("https_proxy") != "",
		Auth: os.Getenv("BAZEL_REMOTE_S3_ACCESS_KEY_ID") == fixtureCredential("access") &&
			os.Getenv("BAZEL_REMOTE_S3_SECRET_ACCESS_KEY") == fixtureCredential("secret") &&
			os.Getenv("BAZEL_REMOTE_S3_SESSION_TOKEN") == fixtureCredential("session"),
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
		return fmt.Errorf("the reader would not reach S3 straight over HTTPS with the session's credentials")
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

// setupRC is the ~/.bazelrc that setup-bazel's first step writes before the reader starts: the
// reader adds its lines after these and changes none of them.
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
		"LEGION_CACHE_BUCKET": "fixture-bucket", "LEGION_CACHE_REGION": "us-east-1", "LEGION_CACHE_READER_ROLE": "fixture-role",
		"AWS_ACCESS_KEY_ID": fixtureCredential("access"), "AWS_SECRET_ACCESS_KEY": fixtureCredential("secret"), "AWS_SESSION_TOKEN": fixtureCredential("session"),
		"GITHUB_EVENT_NAME": "pull_request", "GITHUB_REF": "refs/pull/7/merge", "BAZEL_REMOTE_WAIT_SECONDS": "2",
		// No proxy from the environment that runs the test: the stand-in reads each spelling.
		"HTTP_PROXY": "", "http_proxy": "", "HTTPS_PROXY": "", "https_proxy": "",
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
	body := fmt.Sprintf("#!/usr/bin/env bash\nREADER_HELPER=%s exec %q -test.run='^$' \"$@\"\n", mode, binary)
	if err := os.WriteFile(path, []byte(body), 0o755); err != nil {
		t.Fatal(err)
	}
	return path
}

func TestDecideForkAndEveryMissingIdentifier(t *testing.T) {
	for _, missing := range []string{"", "LEGION_CACHE_BUCKET", "LEGION_CACHE_REGION", "LEGION_CACHE_READER_ROLE", "fork", "no-build"} {
		t.Run(missing, func(t *testing.T) {
			env := baseEnv(t)
			want := "read=false\n"
			switch missing {
			case "":
				want = "read=true\n"
			case "fork":
				env["HEAD_REPOSITORY"] = "someone/legion"
			case "no-build":
				env["BUILDS"] = "false"
			default:
				env[missing] = ""
			}
			out, code := command(t, env, nil, "decide")
			if code != 0 || read(t, env["GITHUB_OUTPUT"]) != want {
				t.Fatalf("exit %d, output %q", code, out)
			}
			if strings.Contains(out, "fixture-bucket") || strings.Contains(out, "fixture-role") {
				t.Fatal("decision disclosed an identifier")
			}
		})
	}
}

// decide reads the cache only for a run whose OIDC subject the reader role's trust admits: a
// pull_request event, or a ref of gh-readonly-queue/main/*, main, scratch/* or
// automation/merge-bot/*. Elsewhere, as on a pull request's own legion/ branch, it reads none,
// signs in to nothing and gives one warning that names the run's event and ref.
func TestDecideReadsOnlyARunTheTrustAdmits(t *testing.T) {
	for _, c := range []struct {
		event, ref string
		read       bool
	}{
		{"pull_request", "refs/pull/7/merge", true},
		{"merge_group", "refs/heads/gh-readonly-queue/main/pr-7-0123456789abcdef", true},
		{"schedule", "refs/heads/main", true},
		{"workflow_dispatch", "refs/heads/main", true},
		{"workflow_dispatch", "refs/heads/scratch/probe", true},
		{"workflow_dispatch", "refs/heads/automation/merge-bot/x", true},
		{"workflow_dispatch", "refs/heads/automation/other/x", false},
		{"workflow_dispatch", "refs/heads/legion/INFRA-0000", false},
		{"workflow_dispatch", "refs/tags/scratch/probe", false},
		{"workflow_dispatch", "refs/heads/mainline", false},
	} {
		t.Run(c.event+"/"+c.ref, func(t *testing.T) {
			env := baseEnv(t)
			env["GITHUB_EVENT_NAME"], env["GITHUB_REF"] = c.event, c.ref
			out, code := command(t, env, nil, "decide")
			want := map[bool]string{true: "read=true\n", false: "read=false\n"}[c.read]
			if code != 0 || read(t, env["GITHUB_OUTPUT"]) != want {
				t.Fatalf("exit %d, output %q, want %q", code, out, want)
			}
			var warnings []string
			for _, line := range strings.Split(out, "\n") {
				if strings.HasPrefix(line, "::warning::") {
					warnings = append(warnings, line)
				}
			}
			switch {
			case c.read && len(warnings) != 0:
				t.Fatalf("a run the trust admits warned: %q", warnings)
			case !c.read && (len(warnings) != 1 || !strings.Contains(warnings[0], c.event) || !strings.Contains(warnings[0], c.ref)):
				t.Fatalf("want one warning naming the event %s and the ref %s, got %q", c.event, c.ref, warnings)
			}
			if strings.Contains(out, "fixture-bucket") || strings.Contains(out, "fixture-role") {
				t.Fatal("decision disclosed an identifier")
			}
		})
	}
}

// A failed sign-in is tolerated only while the calling workflow's new trust is explicitly
// pending application. The output records the credential action's outcome, not mere admission.
func TestSignInOutcomeKeepsPendingTrustSeparateFromFailures(t *testing.T) {
	for _, c := range []struct {
		name, trust, outcome, read string
		code, warnings             int
	}{
		{"trusted success", "", "success", "true", 0, 0},
		{"trusted refusal", "", "failure", "false", 1, 0},
		{"pending success", "pending", "success", "true", 0, 0},
		{"pending refusal", "pending", "failure", "false", 0, 1},
		{"other trust refusal", "other", "failure", "false", 1, 0},
	} {
		t.Run(c.name, func(t *testing.T) {
			env := baseEnv(t)
			env["READER_TRUST"], env["SIGN_IN_OUTCOME"] = c.trust, c.outcome
			out, code := command(t, env, nil, "signed-in")
			if code != c.code || read(t, env["GITHUB_OUTPUT"]) != "read="+c.read+"\n" {
				t.Fatalf("exit %d, output %q", code, out)
			}
			if strings.Count(out, "::warning::") != c.warnings {
				t.Fatalf("warning count: %q", out)
			}
			if c.warnings != 0 && !strings.Contains(out, c.trust) {
				t.Fatalf("warning omits pending trust: %q", out)
			}
			if rc := read(t, filepath.Join(env["HOME"], ".bazelrc")); rc != setupRC {
				t.Fatalf("sign-in outcome configured a reader: %q", rc)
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
			want := observed{Prefix: c.prefix, Endpoint: "s3.us-east-1.amazonaws.com", HTTPS: true, Auth: true}
			if got != want {
				t.Fatalf("the cache started with %+v, want %+v", got, want)
			}
			rc := read(t, filepath.Join(env["HOME"], ".bazelrc"))
			if !strings.HasPrefix(rc, setupRC) {
				t.Errorf("the reader changed setup-bazel's own lines of ~/.bazelrc:\n%s", rc)
			}
			for _, option := range []string{"--remote_cache=grpc://" + addr, "--remote_upload_local_results=false", "--remote_download_regex=.*testlogs/.*", "--remote_timeout=10s", "--remote_retries=1", "--remote_retry_max_delay=1s", "--experimental_circuit_breaker_strategy=failure", "--experimental_remote_failure_rate_threshold=10", "--experimental_remote_failure_window_interval=60s"} {
				if !strings.Contains(rc, "common "+option+"\n") {
					t.Errorf("missing read-only/fallback setting %s", option)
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
