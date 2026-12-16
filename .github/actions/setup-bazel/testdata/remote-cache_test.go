package remotecache_test

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"io/fs"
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
// Target is the bucket its endpoint, bucket and region name: aws, the S3 bucket of baseEnv; r2, the
// R2 bucket of r2Env; empty, any other. Credentials is the credential its environment holds:
// session, the AWS session of baseEnv; key, the R2 key of r2Env with no session token; empty, any
// other. SecretInArguments is whether a credential of either is on its command line.
type observed struct {
	Prefix            string `json:"prefix"`
	Target            string `json:"target"`
	HTTPS             bool   `json:"https"`
	Proxy             bool   `json:"proxy"`
	Credentials       string `json:"credentials"`
	SecretInArguments bool   `json:"secret_in_arguments"`
	Uploaders         string `json:"uploaders"`
	ACDepsCheck       bool   `json:"ac_deps_check"`
	StorageMode       string `json:"storage_mode"`
}

// The R2 settings r2Env gives: the endpoint holds the account id, so it and the bucket are private.
const (
	fixtureR2Endpoint = "fixture-account.r2.example"
	fixtureR2Bucket   = "fixture-r2-bucket"
)

func target(a map[string]string) string {
	switch {
	case a["--s3.endpoint"] == "s3.us-east-1.amazonaws.com" && a["--s3.bucket"] == "fixture-bucket" && a["--s3.region"] == "us-east-1":
		return "aws"
	case a["--s3.endpoint"] == fixtureR2Endpoint && a["--s3.bucket"] == fixtureR2Bucket && a["--s3.region"] == "auto":
		return "r2"
	}
	return ""
}

func credentials() string {
	key, secret, token := os.Getenv("BAZEL_REMOTE_S3_ACCESS_KEY_ID"), os.Getenv("BAZEL_REMOTE_S3_SECRET_ACCESS_KEY"), os.Getenv("BAZEL_REMOTE_S3_SESSION_TOKEN")
	switch {
	case key == fixtureCredential("access") && secret == fixtureCredential("secret") && token == fixtureCredential("session"):
		return "session"
	case key == fixtureCredential("r2access") && secret == fixtureCredential("r2secret") && token == "":
		return "key"
	}
	return ""
}

func secretInArguments() bool {
	for _, arg := range os.Args[1:] {
		for _, kind := range []string{"access", "secret", "session", "r2access", "r2secret"} {
			if strings.Contains(arg, fixtureCredential(kind)) {
				return true
			}
		}
	}
	return false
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
		Prefix:            strings.Trim(a["--s3.prefix"], "/"),
		Target:            target(a),
		HTTPS:             !plain,
		Proxy:             os.Getenv("HTTP_PROXY") != "" || os.Getenv("http_proxy") != "" || os.Getenv("HTTPS_PROXY") != "" || os.Getenv("https_proxy") != "",
		Credentials:       credentials(),
		SecretInArguments: secretInArguments(),
		Uploaders:         a["--num_uploaders"],
		ACDepsCheck:       !noDepsCheck,
		StorageMode:       a["--storage_mode"],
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
	if !seen.HTTPS || seen.Proxy || seen.Target == "" || seen.Credentials == "" || seen.SecretInArguments {
		return fmt.Errorf("the cache would not reach its bucket straight over HTTPS with credentials from its environment")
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

// setupRC stands for the ~/.bazelrc that setup-bazel's first step writes before the cache starts
// (home-rc.sh), by one of its lines: the start adds its lines after them and changes none of them.
const setupRC = "common --repository_cache=/tmp/legion-bazel/repository-cache\n"

// baseEnv is a job of this repository with the S3 cache's three settings, its signed-in session and
// the backend the decision gives them, aws, and no R2 setting.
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
		"LEGION_CACHE_BACKEND":     "aws",
		"LEGION_CACHE_R2_ENDPOINT": "", "LEGION_CACHE_R2_BUCKET": "", "LEGION_CACHE_R2_ACCESS_KEY_ID": "", "LEGION_CACHE_R2_SECRET_ACCESS_KEY": "",
		"GITHUB_EVENT_NAME": "pull_request", "GITHUB_REF": "refs/pull/7/merge", "BAZEL_REMOTE_WAIT_SECONDS": "2",
		// No proxy from the environment that runs the test: the stand-in reads each spelling.
		"HTTP_PROXY": "", "http_proxy": "", "HTTPS_PROXY": "", "https_proxy": "",
		// No drain bound from the environment that runs the test: drainEnv sets the drain tests' own.
		"BAZEL_REMOTE_DRAIN_SECONDS": "",
	}
}

// r2Env sets the four R2 settings in env.
func r2Env(env map[string]string) {
	env["LEGION_CACHE_R2_ENDPOINT"], env["LEGION_CACHE_R2_BUCKET"] = fixtureR2Endpoint, fixtureR2Bucket
	env["LEGION_CACHE_R2_ACCESS_KEY_ID"], env["LEGION_CACHE_R2_SECRET_ACCESS_KEY"] = fixtureCredential("r2access"), fixtureCredential("r2secret")
}

// private is every value no output, ~/.bazelrc or stand-in record may hold.
var private = []string{
	"fixture-bucket", "fixture-role", fixtureR2Endpoint, fixtureR2Bucket,
	fixtureCredential("access"), fixtureCredential("secret"), fixtureCredential("session"),
	fixtureCredential("r2access"), fixtureCredential("r2secret"),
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
// a BUILDS that is neither true nor false is a caller's mistake. With no R2 setting, the three S3
// settings choose the S3 bucket.
func TestDecideForkAndEveryMissingIdentifier(t *testing.T) {
	for _, c := range []struct {
		name, want string
		code       int
	}{
		{"", "use=true\nbackend=aws\n", 0},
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

// All four R2 settings choose the R2 bucket, whether or not the S3 settings are set; a fork still
// uses no cache. A job with only some of the four warns with the names of those that are empty and
// decides as with none.
func TestDecideChoosesR2WhenEveryR2SettingIsSet(t *testing.T) {
	for _, c := range []struct {
		name, empty, want string
		s3, fork          bool
	}{
		{"r2 and s3", "", "use=true\nbackend=r2\n", true, false},
		{"r2 alone", "", "use=true\nbackend=r2\n", false, false},
		{"fork", "", "use=false\n", true, true},
		{"endpoint empty", "LEGION_CACHE_R2_ENDPOINT", "use=true\nbackend=aws\n", true, false},
		{"bucket empty", "LEGION_CACHE_R2_BUCKET", "use=true\nbackend=aws\n", true, false},
		{"key empty", "LEGION_CACHE_R2_ACCESS_KEY_ID", "use=true\nbackend=aws\n", true, false},
		{"secret empty", "LEGION_CACHE_R2_SECRET_ACCESS_KEY", "use=false\n", false, false},
	} {
		t.Run(c.name, func(t *testing.T) {
			env := baseEnv(t)
			r2Env(env)
			if c.empty != "" {
				env[c.empty] = ""
			}
			if !c.s3 {
				env["LEGION_CACHE_BUCKET"], env["LEGION_CACHE_REGION"], env["LEGION_CACHE_ROLE"] = "", "", ""
			}
			if c.fork {
				env["HEAD_REPOSITORY"] = "someone/legion"
			}
			out, code := command(t, env, nil, "decide")
			got, _ := os.ReadFile(env["GITHUB_OUTPUT"])
			if code != 0 || string(got) != c.want {
				t.Fatalf("exit %d, GITHUB_OUTPUT %q, output %q; want %q", code, got, out, c.want)
			}
			w := warnings(out)
			if c.empty == "" && len(w) != 0 {
				t.Fatalf("decision warned: %q", w)
			}
			if c.empty != "" && (len(w) != 1 || !strings.Contains(w[0], c.empty)) {
				t.Fatalf("warnings %q, want one that names %s", w, c.empty)
			}
			for _, value := range private {
				if strings.Contains(out, value) {
					t.Fatal("decision disclosed a private value")
				}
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
			if code != 0 || read(t, env["GITHUB_OUTPUT"]) != "use=true\nbackend=aws\n" {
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
// succeed fails setup.
func TestSignInSucceedsOrFailsSetup(t *testing.T) {
	for _, c := range []struct {
		name, outcome, use string
		code               int
	}{
		{"success", "success", "true", 0},
		{"failure", "failure", "false", 1},
		{"cancelled", "cancelled", "false", 1},
		{"skipped", "skipped", "false", 1},
	} {
		t.Run(c.name, func(t *testing.T) {
			env := baseEnv(t)
			env["SIGN_IN_OUTCOME"] = c.outcome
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

// The start runs bazel-remote against the bucket the decision chose: the S3 bucket with the job's
// session and uncompressed storage, or the R2 bucket with its key in the environment, region auto
// and zstd storage. Bazel sends and reads uncompressed blobs either way: bazel-remote runs on the
// runner, so compressing between them saves no byte to the bucket.
func TestStartReachesItsBucketOverHTTPSWithNoProxy(t *testing.T) {
	for _, c := range []struct{ backend, event, ref, prefix string }{
		{"aws", "pull_request", "refs/pull/7/merge", ""},
		{"aws", "workflow_dispatch", "refs/heads/scratch/probe", "scratch"},
		{"aws", "workflow_dispatch", "refs/tags/scratch/probe", "scratch"},
		{"aws", "merge_group", "refs/heads/gh-readonly-queue/main/probe", ""},
		{"aws", "workflow_dispatch", "refs/heads/legion/INFRA-0000", ""},
		{"r2", "pull_request", "refs/pull/7/merge", ""},
		{"r2", "workflow_dispatch", "refs/heads/scratch/probe", "scratch"},
	} {
		t.Run(c.backend+"/"+c.event+c.ref, func(t *testing.T) {
			env := baseEnv(t)
			if c.backend == "r2" {
				// The S3 sign-in does not run, so its session's outputs are empty.
				r2Env(env)
				env["LEGION_CACHE_BACKEND"] = "r2"
				env["AWS_ACCESS_KEY_ID"], env["AWS_SECRET_ACCESS_KEY"], env["AWS_SESSION_TOKEN"] = "", "", ""
			}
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
			want := observed{Prefix: c.prefix, Target: "aws", HTTPS: true, Credentials: "session", Uploaders: "16", ACDepsCheck: true, StorageMode: "uncompressed"}
			if c.backend == "r2" {
				want.Target, want.Credentials, want.StorageMode = "r2", "key", "zstd"
			}
			if got != want {
				t.Fatalf("the cache started with %+v, want %+v", got, want)
			}
			rc := read(t, filepath.Join(env["HOME"], ".bazelrc"))
			if !strings.HasPrefix(rc, setupRC) {
				t.Errorf("the start changed setup-bazel's own lines of ~/.bazelrc:\n%s", rc)
			}
			if strings.Contains(rc, "--remote_cache_compression") {
				t.Errorf("~/.bazelrc has Bazel compress the blobs it sends bazel-remote on the runner:\n%s", rc)
			}
			for _, option := range []string{
				"--remote_cache=grpc://" + addr,
				"--remote_upload_local_results=true",
				"--remote_download_regex=.*testlogs/.*",
				"--remote_local_fallback",
				"--incompatible_remote_local_fallback_for_remote_cache",
				"--remote_timeout=120s",
				"--remote_retries=3",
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
			for _, value := range private {
				if strings.Contains(out+rc+record, value) {
					t.Fatal("public output disclosed a private value")
				}
			}
		})
	}
}

func TestStartupFailuresKeepNoRemoteConfiguration(t *testing.T) {
	for _, mode := range []string{"exit", "silent", "occupied", "missing-credentials", "missing-r2-credentials", "no-backend"} {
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
			// A backend that names no bucket, or R2 with a setting missing, is refused before
			// bazel-remote starts: the stand-in that would start is a working one, which records its start.
			switch mode {
			case "missing-credentials":
				env["AWS_SESSION_TOKEN"] = ""
			case "missing-r2-credentials":
				cache = wrapper(t, "cache")
				r2Env(env)
				env["LEGION_CACHE_BACKEND"] = "r2"
				env["LEGION_CACHE_R2_SECRET_ACCESS_KEY"] = ""
			case "no-backend":
				cache = wrapper(t, "cache")
				env["LEGION_CACHE_BACKEND"] = ""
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
			refusals := map[string]struct {
				code    int
				message string
			}{
				"missing-r2-credentials": {2, "needs LEGION_CACHE_R2_SECRET_ACCESS_KEY, which is empty"},
				"no-backend":             {1, "LEGION_CACHE_BACKEND is '', not r2 or aws"},
			}
			if want, refused := refusals[mode]; refused {
				if code != want.code || !strings.Contains(out, want.message) {
					t.Fatalf("exit %d, output %q; want exit %d naming %q", code, out, want.code, want.message)
				}
				if _, err := os.Stat(filepath.Join(env["RUNNER_TEMP"], "bazel-remote", "observed.json")); !os.IsNotExist(err) {
					t.Fatal("bazel-remote started before the refusal")
				}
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
	gone, err := ended(data, err, identity[1])
	if err != nil {
		t.Fatal(err)
	}
	if !gone {
		t.Fatal("owned bazel-remote process is still running after stop")
	}
	if _, err := os.Stat(filepath.Join(env["RUNNER_TEMP"], "bazel-remote.pid")); !os.IsNotExist(err) {
		t.Fatal("stop left bazel-remote process state")
	}
}

// statFields is the fields of a /proc/<pid>/stat line after the command name, cut at its last ") "
// as remote-cache.sh's process_stamp cuts it, since the name may itself hold ") ".
func statFields(stat string) ([]string, bool) {
	i := strings.LastIndex(stat, ") ")
	if i < 0 {
		return nil, false
	}
	fields := strings.Fields(stat[i+2:])
	return fields, len(fields) >= 20
}

// ended reports whether a read of a process's /proc stat file, its data or the error of its open
// or read, shows that the process with start time stamp has ended. A reap that overlaps the read
// makes the open or the read answer ESRCH, or the line show state X, the reap's own.
func ended(data []byte, err error, stamp string) (bool, error) {
	if errors.Is(err, fs.ErrNotExist) || errors.Is(err, syscall.ESRCH) {
		return true, nil
	}
	if err != nil {
		return false, err
	}
	fields, ok := statFields(string(data))
	if !ok {
		return false, fmt.Errorf("unreadable /proc stat: %q", data)
	}
	return fields[0] == "Z" || fields[0] == "X" || fields[19] != stamp, nil
}

func TestEveryOverlapOfAReapWithTheStatReadReadsAsEnded(t *testing.T) {
	exited := func(t *testing.T) *exec.Cmd {
		t.Helper()
		cmd := exec.Command("true")
		if err := cmd.Start(); err != nil {
			t.Fatal(err)
		}
		return cmd
	}
	t.Run("the open", func(t *testing.T) {
		cmd := exited(t)
		dir, err := os.Open(fmt.Sprintf("/proc/%d", cmd.Process.Pid))
		if err != nil {
			t.Fatal(err)
		}
		defer dir.Close()
		if err := cmd.Wait(); err != nil {
			t.Fatal(err)
		}
		fd, err := syscall.Openat(int(dir.Fd()), "stat", syscall.O_RDONLY, 0)
		if err == nil {
			_ = syscall.Close(fd)
		}
		if !errors.Is(err, syscall.ESRCH) {
			t.Fatalf("the open of a reaped process's stat answered %v, want ESRCH", err)
		}
		if gone, err := ended(nil, err, "any"); err != nil || !gone {
			t.Fatalf("an open that answered ESRCH: ended %v, %v; want ended", gone, err)
		}
	})
	t.Run("the read", func(t *testing.T) {
		cmd := exited(t)
		stat, err := os.Open(fmt.Sprintf("/proc/%d/stat", cmd.Process.Pid))
		if err != nil {
			t.Fatal(err)
		}
		defer stat.Close()
		if err := cmd.Wait(); err != nil {
			t.Fatal(err)
		}
		data, err := io.ReadAll(stat)
		if !errors.Is(err, syscall.ESRCH) {
			t.Fatalf("the read of a reaped process's stat answered %v, want ESRCH", err)
		}
		if gone, err := ended(data, err, "any"); err != nil || !gone {
			t.Fatalf("a read that answered ESRCH: ended %v, %v; want ended", gone, err)
		}
	})
	pid, stamp := running(t)
	live := read(t, fmt.Sprintf("/proc/%d/stat", pid))
	cut := strings.LastIndex(live, ") ") + 2
	t.Run("state X", func(t *testing.T) {
		reaping := live[:cut] + "X" + live[strings.IndexByte(live[cut:], ' ')+cut:]
		if gone, err := ended([]byte(reaping), nil, stamp); err != nil || !gone {
			t.Fatalf("a line in state X: ended %v, %v; want ended", gone, err)
		}
	})
	t.Run("a live process", func(t *testing.T) {
		if gone, err := ended([]byte(live), nil, stamp); err != nil || gone {
			t.Fatalf("a live process with its own start time: ended %v, %v; want running", gone, err)
		}
		if gone, err := ended([]byte(live), nil, "another-start-time"); err != nil || !gone {
			t.Fatalf("a live process with another start time: ended %v, %v; want ended", gone, err)
		}
	})
}

// The drain reads bazel-remote's own log. Each line below is one bazel-remote 2.6.4 writes, after
// Go's log prefix: its gRPC server's lines for the blobs Bazel writes, its S3 client's line for
// each upload and download (bucket, object key, status), and its line for an upload it drops.
// Its S3 client keys a CAS blob under cas/ in uncompressed storage mode, the S3 bucket's, and under
// cas.v2/ in zstd storage mode, the R2 bucket's (cache/s3proxy's objectKeyV1 and objectKeyV2).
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

// object is the key bazel-remote's S3 client gives a blob: [<prefix>/]<kind>/<first two digits>/<hash>,
// with kind ac, cas or cas.v2.
func object(prefix, kind, hash string) string {
	return prefix + kind + "/" + hash[:2] + "/" + hash
}

func uploaded(prefix, kind, hash string) string {
	return logLine("S3 UPLOAD fixture-bucket %s OK", object(prefix, kind, hash))
}

const dropped = "2026/12/10 06:00:00 too many uploads queued\n"

// drainEnv is a job whose bazel-remote wrote log, with a drain bound of 30 s. A pid of 0 writes no
// bazel-remote.pid; an empty log writes no bazel-remote.log.
func drainEnv(t *testing.T, pid int, stamp, log string) map[string]string {
	t.Helper()
	env := baseEnv(t)
	env["BAZEL_REMOTE_DRAIN_SECONDS"] = "30"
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
	fields, ok := statFields(stat)
	if !ok {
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
		uploaded("scratch/", "cas.v2", zstd) +
		// Already in the bucket: bazel-remote fetched it before Bazel wrote it again.
		logLine("S3 DOWNLOAD fixture-bucket %s OK", object("", "cas", put)) +
		uploaded("", "ac", action) +
		logLine("S3 DOWNLOAD fixture-bucket %s NOT FOUND", object("", "ac", digest(11)))
	env := drainEnv(t, pid, stamp, log)
	out, code, took := drain(t, env)
	if code != 0 || len(warnings(out)) != 0 {
		t.Fatalf("exit %d, output %q; want a success with no warning", code, out)
	}
	if got := hitCounts(t, out); got != [3]int{} {
		t.Fatalf("hits %v from a log that read no action cache entry, want none: %q", got, out)
	}
	if got, want := uploadCounts(t, out), []int{4, 4, 0, 0, 0}; !slices.Equal(got, want) {
		t.Fatalf("uploads accepted, stored, pending, failed, dropped %v, want %v: %q", got, want, out)
	}
	// No bazel-remote directory to size the one download from: it counts, unread.
	if got, want := downloadCounts(t, out), [3]int{1, 0, 1}; got != want {
		t.Fatalf("downloads, bytes, unread %v, want %v: %q", got, want, out)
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
		dropped + dropped + uploaded("", "cas.v2", digest(1))
	env := drainEnv(t, pid, stamp, log)
	out, code, took := drain(t, env)
	if code != 0 {
		t.Fatalf("exit %d: %s", code, out)
	}
	if took > 5*time.Second {
		t.Fatalf("the drain waited %s for uploads bazel-remote dropped", took)
	}
	if got, want := uploadCounts(t, out), []int{3, 1, 0, 0, 2}; !slices.Equal(got, want) {
		t.Fatalf("uploads accepted, stored, pending, failed, dropped %v, want %v: %q", got, want, out)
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
		logLine("S3 UPLOAD fixture-bucket %s Access Denied.", object("", "cas.v2", retried)) +
		uploaded("", "cas.v2", retried) +
		logLine("S3 UPLOAD fixture-bucket %s Access Denied.", object("", "ac", held)) +
		logLine("S3 DOWNLOAD fixture-bucket %s OK", object("", "ac", held))
	env := drainEnv(t, pid, stamp, log)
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
	if got, want := uploadCounts(t, out), []int{3, 2, 0, 1, 0}; !slices.Equal(got, want) {
		t.Fatalf("uploads accepted, stored, pending, failed, dropped %v, want %v: %q", got, want, out)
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

// lineInts is the counts of the one line in out that pattern matches, one a group.
func lineInts(t *testing.T, out, pattern string) []int {
	t.Helper()
	var counts [][]string
	for _, line := range strings.Split(out, "\n") {
		if m := regexp.MustCompile(pattern).FindStringSubmatch(line); m != nil {
			counts = append(counts, m[1:])
		}
	}
	if len(counts) != 1 {
		t.Fatalf("%d lines matching %s in %q, want one", len(counts), pattern, out)
	}
	got := make([]int, len(counts[0]))
	for i, digits := range counts[0] {
		n, err := strconv.Atoi(digits)
		if err != nil {
			t.Fatal(err)
		}
		got[i] = n
	}
	return got
}

// lineCounts is the three counts of the one line in out that pattern matches.
func lineCounts(t *testing.T, out, pattern string) [3]int {
	t.Helper()
	return [3]int(lineInts(t, out, pattern))
}

// uploadCounts is the accepted, stored, pending, failed and dropped counts of the one
// remote-cache-uploads line in out.
func uploadCounts(t *testing.T, out string) []int {
	t.Helper()
	return lineInts(t, out, `^setup-bazel remote-cache-uploads: accepted=(\d+) stored=(\d+) pending=(\d+) failed=(\d+) dropped=(\d+)$`)
}

// hitCounts is the build, test and unread counts of the one remote-cache-hits line in out.
func hitCounts(t *testing.T, out string) [3]int {
	t.Helper()
	return lineCounts(t, out, `^setup-bazel remote-cache-hits: build=(\d+) test=(\d+) unread=(\d+)$`)
}

// downloadCounts is the downloads, bytes and unread counts of the one remote-cache-s3-downloads
// line in out.
func downloadCounts(t *testing.T, out string) [3]int {
	t.Helper()
	return lineCounts(t, out, `^setup-bazel remote-cache-s3-downloads: downloads=(\d+) bytes=(\d+) unread=(\d+)$`)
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

// cached puts a file of size bytes at rel in bazel-remote's directory, as bazel-remote keeps an
// object it downloaded. The file is sparse, so a size of gigabytes takes no disk.
func cached(t *testing.T, env map[string]string, rel string, size int64) {
	t.Helper()
	path := filepath.Join(env["RUNNER_TEMP"], "bazel-remote", rel)
	if err := os.MkdirAll(filepath.Dir(path), 0o700); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(path, nil, 0o600); err != nil {
		t.Fatal(err)
	}
	if err := os.Truncate(path, size); err != nil {
		t.Fatal(err)
	}
}

// The drain prints what the job downloaded from the bucket: each S3 DOWNLOAD line that ends OK is
// one GET, of the object bazel-remote then keeps in its directory byte for byte, a CAS blob at
// cas.v2/<first two digits>/<hash>-<random>.v1 in uncompressed storage mode or
// cas.v2/<first two digits>/<hash>-<size>-<random> in zstd storage mode, and an action cache entry
// at ac.v2/<first two digits>/<hash>-<random>. It counts the GETs, sums the apparent sizes of their
// objects, and counts as unread a GET whose object the directory no longer holds. A download that
// found nothing, a lookup, an upload, a blob the job wrote and an entry of the other kind with the
// same hash are not counted. One job uses one storage mode; this log holds both.
func TestDrainCountsTheBytesTheJobDownloaded(t *testing.T) {
	pid, stamp := running(t)
	blob, large, twice, action, scratch, gone, missing, wrote := digest(41), digest(42), digest(43), digest(44), digest(45), digest(46), digest(47), digest(48)
	download := func(prefix, kind, hash, status string) string {
		return logLine("S3 DOWNLOAD fixture-bucket %s %s", object(prefix, kind, hash), status)
	}
	log := download("", "cas", blob, "OK") +
		download("", "cas.v2", large, "OK") +
		// Two lookups at once that both missed bazel-remote's directory: two GETs.
		download("", "cas.v2", twice, "OK") +
		download("", "cas.v2", twice, "OK") +
		download("", "ac", action, "OK") +
		download("scratch/", "cas.v2", scratch, "OK") +
		download("", "cas.v2", gone, "OK") +
		download("", "cas.v2", missing, "NOT FOUND") +
		logLine("S3 CONTAINS fixture-bucket %s OK", object("", "cas.v2", missing)) +
		written(wrote) + uploaded("", "cas.v2", wrote)
	env := drainEnv(t, pid, stamp, log)
	cached(t, env, "cas.v2/"+blob[:2]+"/"+blob+"-123456789.v1", 120)
	cached(t, env, "cas.v2/"+large[:2]+"/"+large+"-9000000000-223456789", 5<<30)
	cached(t, env, "cas.v2/"+twice[:2]+"/"+twice+"-40-323456789", 31)
	cached(t, env, "ac.v2/"+action[:2]+"/"+action+"-423456789", 77)
	cached(t, env, "cas.v2/"+scratch[:2]+"/"+scratch+"-10-523456789", 9)
	cached(t, env, "cas.v2/"+wrote[:2]+"/"+wrote+"-1000-623456789", 800)
	// An action cache entry with the hash of the CAS blob the directory no longer holds.
	cached(t, env, "ac.v2/"+gone[:2]+"/"+gone+"-723456789", 1000)
	out, code, _ := drain(t, env)
	if code != 0 || len(warnings(out)) != 0 {
		t.Fatalf("exit %d, output %q; want a success with no warning", code, out)
	}
	if got, want := downloadCounts(t, out), [3]int{7, 120 + 5<<30 + 2*31 + 77 + 9, 1}; got != want {
		t.Fatalf("downloads, bytes, unread %v, want %v: %q", got, want, out)
	}
	if strings.Contains(out, "fixture-bucket") {
		t.Fatal("the drain printed a line of the private log")
	}
}
