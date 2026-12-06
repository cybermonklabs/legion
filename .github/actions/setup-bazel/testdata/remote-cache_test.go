package reader_test

import (
	"context"
	"encoding/json"
	"fmt"
	"net"
	"net/http"
	"os"
	"os/exec"
	"os/signal"
	"path/filepath"
	"strconv"
	"strings"
	"syscall"
	"testing"
	"time"
)

// These native fixture processes communicate over real sockets. The cache consumes its S3
// settings and credential environment to make a request before it opens the gRPC listener.
// The recorder fixture observes that request, not a printed copy of the expected arguments.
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

func helper(mode string) error {
	ctx, cancel := signal.NotifyContext(context.Background(), syscall.SIGTERM, syscall.SIGINT)
	defer cancel()
	a := arguments()
	if mode == "proxy" {
		ln, err := net.Listen("tcp", "127.0.0.1:0")
		if err != nil {
			return err
		}
		file, err := os.OpenFile(filepath.Join(a["--records"], a["--name"]+".jsonl"), os.O_CREATE|os.O_APPEND|os.O_WRONLY, 0o600)
		if err != nil {
			return err
		}
		defer file.Close()
		srv := &http.Server{Handler: http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
			// The only facts persisted are safe booleans and the object key.
			good := r.Header.Get("X-Test-Access") == fixtureCredential("access") && r.Header.Get("X-Test-Secret") == fixtureCredential("secret") && r.Header.Get("X-Amz-Security-Token") == fixtureCredential("session")
			key := strings.TrimPrefix(r.URL.Path, "/fixture-bucket/")
			_ = json.NewEncoder(file).Encode(map[string]any{"method": r.Method, "key": key, "auth": good})
			if !good {
				w.WriteHeader(http.StatusForbidden)
			}
		})}
		fmt.Printf("bazel-s3proxy listening on http://%s\n", ln.Addr())
		go func() { <-ctx.Done(); _ = srv.Shutdown(context.Background()) }()
		return ignoreClosed(srv.Serve(ln))
	}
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
	if _, ok := a["--s3.disable_ssl"]; !ok {
		return fmt.Errorf("the local proxy leg must use HTTP")
	}
	scheme := "http://"
	key := strings.Trim(a["--s3.prefix"], "/")
	if key != "" {
		key += "/"
	}
	req, err := http.NewRequest(http.MethodGet, scheme+a["--s3.endpoint"]+"/"+a["--s3.bucket"]+"/"+key+"ac/00/"+strings.Repeat("0", 64), nil)
	if err != nil {
		return err
	}
	req.Header.Set("X-Test-Access", os.Getenv("BAZEL_REMOTE_S3_ACCESS_KEY_ID"))
	req.Header.Set("X-Test-Secret", os.Getenv("BAZEL_REMOTE_S3_SECRET_ACCESS_KEY"))
	req.Header.Set("X-Amz-Security-Token", os.Getenv("BAZEL_REMOTE_S3_SESSION_TOKEN"))
	client := &http.Client{Timeout: 2 * time.Second}
	resp, err := client.Do(req)
	if err != nil {
		return fmt.Errorf("startup S3 request failed")
	}
	resp.Body.Close()
	if resp.StatusCode != http.StatusOK {
		return fmt.Errorf("startup S3 request refused")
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

func ignoreClosed(err error) error {
	if err == http.ErrServerClosed {
		return nil
	}
	return err
}

// Reserve a bound, non-listening socket. The fixture inherits the descriptor and starts
// listening only after its startup S3 request. No test releases a port and hopes to reclaim it.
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

func baseEnv(t *testing.T) map[string]string {
	t.Helper()
	dir := t.TempDir()
	return map[string]string{
		"HOME": dir, "RUNNER_TEMP": dir, "GITHUB_OUTPUT": filepath.Join(dir, "output"),
		"BUILDS": "true", "REPOSITORY": "example/legion", "HEAD_REPOSITORY": "example/legion",
		"LEGION_CACHE_BUCKET": "fixture-bucket", "LEGION_CACHE_REGION": "us-east-1", "LEGION_CACHE_READER_ROLE": "fixture-role",
		"AWS_ACCESS_KEY_ID": fixtureCredential("access"), "AWS_SECRET_ACCESS_KEY": fixtureCredential("secret"), "AWS_SESSION_TOKEN": fixtureCredential("session"),
		"GITHUB_EVENT_NAME": "pull_request", "GITHUB_REF": "refs/pull/7/merge", "BAZEL_REMOTE_WAIT_SECONDS": "2",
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
	body := fmt.Sprintf("#!/usr/bin/env bash\nREADER_HELPER=%s exec %q \"$@\"\n", mode, binary)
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

func TestStartRecordsBeforeReadyAndKeepsOneJobRecord(t *testing.T) {
	for _, c := range []struct{ event, ref, prefix string }{
		{"pull_request", "refs/pull/7/merge", ""},
		{"workflow_dispatch", "refs/heads/scratch/probe", "scratch/"},
		{"workflow_dispatch", "refs/tags/scratch/probe", "scratch/"},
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
			out, code := command(t, env, []*os.File{fd}, "start", wrapper(t, "cache"), "2.6.4", wrapper(t, "proxy"))
			if code != 0 {
				t.Fatalf("exit %d: %s", code, out)
			}
			record := read(t, filepath.Join(env["RUNNER_TEMP"], "bazel-s3-requests", "s3-requests.jsonl"))
			var got struct {
				Key  string
				Auth bool
			}
			if err := json.Unmarshal([]byte(record), &got); err != nil || !got.Auth || !strings.HasPrefix(got.Key, c.prefix+"ac/") {
				t.Fatalf("startup request was not observed with its prefix/auth path: %s (%v)", record, err)
			}
			rc := read(t, filepath.Join(env["HOME"], ".bazelrc"))
			for _, option := range []string{"--remote_upload_local_results=false", "--remote_timeout=10s", "--remote_retries=1", "--remote_retry_max_delay=1s", "--experimental_circuit_breaker_strategy=failure", "--experimental_remote_failure_rate_threshold=10", "--experimental_remote_failure_window_interval=60s"} {
				if !strings.Contains(rc, "common "+option+"\n") {
					t.Errorf("missing read-only/fallback setting %s", option)
				}
			}
			results := filepath.Join(env["RUNNER_TEMP"], "results")
			if out, code := command(t, env, nil, "finish", results); code != 0 {
				t.Fatalf("finish exit %d: %s", code, out)
			}
			if read(t, filepath.Join(results, "s3-requests.jsonl")) != record {
				t.Fatal("job record changed or duplicated")
			}
			if out, code := command(t, env, nil, "finish", results); code != 0 {
				t.Fatalf("second finish exit %d: %s", code, out)
			}
			if read(t, filepath.Join(results, "s3-requests.jsonl")) != record {
				t.Fatal("second collection duplicated the cumulative record")
			}
			if _, err := os.Stat(filepath.Join(env["RUNNER_TEMP"], "bazel-remote.pid")); !os.IsNotExist(err) {
				t.Fatal("owned cache process state remains")
			}
			if _, err := os.Stat(filepath.Join(env["RUNNER_TEMP"], "bazel-s3proxy.pid")); !os.IsNotExist(err) {
				t.Fatal("owned proxy process state remains")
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
	for _, mode := range []string{"exit", "silent", "proxy-exit", "occupied", "missing-credentials", "real-proxy"} {
		t.Run(mode, func(t *testing.T) {
			env := baseEnv(t)
			fd, addr := reserve(t)
			_, httpAddr := reserve(t)
			env["BAZEL_REMOTE_GRPC_ADDRESS"], env["BAZEL_REMOTE_HTTP_ADDRESS"] = addr, httpAddr
			env["BAZEL_REMOTE_WAIT_SECONDS"] = "1"
			cache, proxy := wrapper(t, "exit"), wrapper(t, "proxy")
			if mode == "silent" {
				cache = wrapper(t, "silent")
			}
			if mode == "proxy-exit" {
				proxy = wrapper(t, "exit")
			}
			if mode == "missing-credentials" {
				env["AWS_SESSION_TOKEN"] = ""
			}
			if mode == "real-proxy" {
				proxy = os.Getenv("BAZEL_S3PROXY_BIN")
			}
			if mode == "occupied" {
				ln, err := net.Listen("tcp", "127.0.0.1:0")
				if err != nil {
					t.Fatal(err)
				}
				defer ln.Close()
				env["BAZEL_REMOTE_GRPC_ADDRESS"] = ln.Addr().String()
			}
			out, code := command(t, env, []*os.File{fd}, "start", cache, "2.6.4", proxy)
			if code == 0 {
				t.Fatalf("startup failure passed: %s", out)
			}
			if _, err := os.Stat(filepath.Join(env["HOME"], ".bazelrc")); !os.IsNotExist(err) {
				t.Fatal("failed startup configured Bazel")
			}
			for _, name := range []string{"bazel-remote.pid", "bazel-s3proxy.pid"} {
				if _, err := os.Stat(filepath.Join(env["RUNNER_TEMP"], name)); !os.IsNotExist(err) {
					t.Fatalf("failed startup left %s", name)
				}
			}
			if strings.Contains(out, "fixture bucket details") {
				t.Fatal("private process log was printed")
			}
			if mode == "real-proxy" && read(t, filepath.Join(env["RUNNER_TEMP"], "bazel-s3-requests", "s3-requests.jsonl")) != "" {
				t.Fatal("unused recorder invented a request")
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

func TestForcedShutdownStillStopsTheProxyAndCollectsItsRecord(t *testing.T) {
	env := baseEnv(t)
	fd, addr := reserve(t)
	_, httpAddr := reserve(t)
	env["BAZEL_REMOTE_GRPC_ADDRESS"], env["BAZEL_REMOTE_HTTP_ADDRESS"] = addr, httpAddr
	t.Cleanup(func() { command(t, env, nil, "stop") })
	out, code := command(t, env, []*os.File{fd}, "start", wrapper(t, "stubborn"), "2.6.4", wrapper(t, "proxy"))
	if code != 0 {
		t.Fatalf("start exit %d: %s", code, out)
	}
	owned := map[string][]string{}
	for _, name := range []string{"bazel-remote", "bazel-s3proxy"} {
		owned[name] = strings.Fields(read(t, filepath.Join(env["RUNNER_TEMP"], name+".pid")))
	}
	record := read(t, filepath.Join(env["RUNNER_TEMP"], "bazel-s3-requests", "s3-requests.jsonl"))
	results := filepath.Join(env["RUNNER_TEMP"], "results")
	out, code = command(t, env, nil, "finish", results)
	if code != 1 {
		t.Fatalf("finish exit %d, want failure after forcing the owned cache to stop: %s", code, out)
	}
	if read(t, filepath.Join(results, "s3-requests.jsonl")) != record {
		t.Fatal("forced shutdown lost or duplicated the retained request record")
	}
	for name, identity := range owned {
		data, err := os.ReadFile("/proc/" + identity[0] + "/stat")
		if err == nil {
			_, rest, ok := strings.Cut(string(data), ") ")
			fields := strings.Fields(rest)
			if !ok || len(fields) < 20 || fields[19] == identity[1] && fields[0] != "Z" {
				t.Fatalf("owned %s process is still running after finish", name)
			}
		} else if !os.IsNotExist(err) {
			t.Fatal(err)
		}
		if _, err := os.Stat(filepath.Join(env["RUNNER_TEMP"], name+".pid")); !os.IsNotExist(err) {
			t.Fatalf("finish left %s process state", name)
		}
	}
}
