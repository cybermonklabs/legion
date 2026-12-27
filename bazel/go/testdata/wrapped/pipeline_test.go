package wrapped

import (
	"flag"
	"io"
	"net"
	"net/url"
	"os"
	"os/exec"
	"path/filepath"
	"strconv"
	"strings"
	"testing"
	"time"
)

func userEnv(t *testing.T) {
	t.Helper()
	if got := os.Getenv("WRAPPER_USER_ENV"); got != "kept" {
		t.Fatalf("user env = %q, want kept", got)
	}
}

func TestTools(t *testing.T) {
	userEnv(t)
	goTool, err := exec.LookPath("go")
	if err != nil {
		t.Fatal(err)
	}
	if !strings.HasPrefix(goTool, os.Getenv("TEST_SRCDIR")+string(filepath.Separator)) {
		t.Fatalf("go = %q, want the declared runfile, not the host's Go", goTool)
	}
	if output, err := exec.Command(goTool, "version").CombinedOutput(); err != nil {
		t.Fatalf("declared Go did not run: %v: %s", err, output)
	}
	proxy := os.Getenv("LEGION_GO_PROXY")
	if !strings.HasPrefix(proxy, os.Getenv("TEST_SRCDIR")+string(filepath.Separator)) {
		t.Fatalf("Go proxy = %q, want its declared runfile, not the caller's value", proxy)
	}
	if _, err := os.Stat(proxy); err != nil {
		t.Fatal(err)
	}
	if want := os.Getenv("WRAPPER_EXPECT_INHERITED"); want != "" {
		if got := os.Getenv("WRAPPER_TEST_INHERITED"); got != want {
			t.Fatalf("inherited user env = %q, want %q", got, want)
		}
	}
	proof := filepath.Join(os.Getenv("TEST_UNDECLARED_OUTPUTS_DIR"), "declared-tool")
	if err := os.WriteFile(proof, []byte("ok"), 0600); err != nil {
		t.Fatal(err)
	}
}

func TestNoTools(t *testing.T) {
	userEnv(t)
	for _, variable := range []string{"LEGION_TOOL_PATH", "LEGION_WRAPPED_TEST", "LEGION_TOOL_FILES", "LEGION_TOOL_DIRS", "LEGION_TEST_IMAGES"} {
		if got := os.Getenv(variable); got != "" {
			t.Errorf("part inherited %s=%q although it names no tools", variable, got)
		}
	}
}

func TestNoDeadline(t *testing.T) {
	TestNoTools(t)
	for _, variable := range []string{"LEGION_DEADLINE_END", "LEGION_DEADLINE_BUDGET"} {
		if got := os.Getenv(variable); got != "" {
			t.Errorf("the test inherited its base's outer deadline: %s=%q", variable, got)
		}
	}
}

func TestToolWithoutDeadline(t *testing.T) {
	TestTools(t)
	if got := os.Getenv("LEGION_DEADLINE_END"); got != "" {
		t.Errorf("the tool wrapper without a deadline received %q", got)
	}
}

func TestNoServices(t *testing.T) {
	TestNoTools(t)
	for _, key := range []string{"LEGION_TEST_PG_DSN", "DISPATCH_TEST_DATABASE_URL", "BROKER_TEST_DATABASE_URL", "LEGION_TEST_NATS_URL", "LEGION_TEST_NATS_MONITOR_URL"} {
		if value := os.Getenv(key); value != "" {
			t.Errorf("no-service part inherited %s", key)
		}
	}
}

func TestFixedServiceVariables(t *testing.T) {
	if got := os.Getenv("LEGION_TEST_NATS_URL"); got != "private-fixture" {
		t.Fatalf("NATS URL = %q, want the target's fixed value", got)
	}
	if got := os.Getenv("LEGION_TEST_NATS_MONITOR_URL"); got != "" {
		t.Fatalf("NATS monitor URL = %q, want the target's empty value", got)
	}
}

func TestDocker(t *testing.T) {
	userEnv(t)
	if got := os.Getenv("TESTCONTAINERS_RYUK_DISABLED"); got != "true" {
		t.Fatalf("TESTCONTAINERS_RYUK_DISABLED = %q, want true", got)
	}
	if want := os.Getenv("LEGION_TEST_DOCKER_HOST"); want != "" && os.Getenv("DOCKER_HOST") != want {
		t.Fatalf("DOCKER_HOST = %q, want the test Docker %q", os.Getenv("DOCKER_HOST"), want)
	}
	image := os.Getenv("WRAPPER_DOCKER_IMAGE")
	if output, err := exec.Command("docker", "run", "--pull=never", "--rm", "--network=none", image, "printf", "wrapper fixture").CombinedOutput(); err != nil || string(output) != "wrapper fixture" {
		t.Fatalf("run the declared image %s: %v: %s", image, err, output)
	}
}

func TestFullDeadline(t *testing.T) {
	userEnv(t)
	end, err := strconv.ParseInt(os.Getenv("LEGION_DEADLINE_END"), 10, 64)
	if err != nil {
		t.Fatalf("LEGION_DEADLINE_END: %v", err)
	}
	if got := os.Getenv("LEGION_DEADLINE_BUDGET"); got != "45" {
		t.Errorf("LEGION_DEADLINE_BUDGET = %q, want 45, the whole budget of the part's 50 s deadline", got)
	}
	now := time.Now().Unix()
	left := end - now - 1
	timeout, err := strconv.ParseInt(os.Getenv("TEST_TIMEOUT"), 10, 64)
	if err != nil {
		t.Fatalf("TEST_TIMEOUT: %v", err)
	}
	least, why := int64(41), "which only the part's own 50 s deadline leaves: its base's 45 s deadline leaves at most 40"
	stamp, err := strconv.ParseInt(os.Getenv("LEGION_ACTION_DEADLINE_MS"), 10, 64)
	stamped := err == nil
	if byStamp := stamp/1000 - now - 1; stamped && byStamp < least {
		least, why = byStamp, "the whole seconds left until LEGION_ACTION_DEADLINE_MS less one, which comes before the part's own deadline"
	}
	switch {
	case timeout > 44:
		t.Fatalf("TEST_TIMEOUT = %d, want at most 44, the 45 s budget of the part's 50 s deadline less one", timeout)
	case timeout < least:
		t.Fatalf("TEST_TIMEOUT = %d, want %d or more, %s", timeout, least, why)
	case timeout < left:
		t.Fatalf("TEST_TIMEOUT = %d, want at least %d, the whole seconds left until LEGION_DEADLINE_END less one", timeout, left)
	}
	got, want := flag.Lookup("test.timeout").Value.(flag.Getter).Get().(time.Duration), time.Duration(timeout)*time.Second
	lowest, from := want, "TEST_TIMEOUT"
	if remaining := time.Until(time.UnixMilli(stamp)); stamped && remaining < want {
		lowest, from = remaining-time.Millisecond, "what is left until LEGION_ACTION_DEADLINE_MS, less the millisecond the cut truncates"
	}
	switch {
	case got > want:
		t.Fatalf("Go timeout = %s, want at most %s, from TEST_TIMEOUT", got, want)
	case got < lowest:
		t.Fatalf("Go timeout = %s, want at least %s, from %s", got, lowest, from)
	}
}

// packageStart is taken at package initialization, before the test main sets -test.timeout.
var packageStart = time.Now()

func TestAlarmAtTheActionDeadline(t *testing.T) {
	value := os.Getenv("LEGION_ACTION_DEADLINE_MS")
	if value == "" {
		timeout, err := strconv.ParseInt(os.Getenv("TEST_TIMEOUT"), 10, 64)
		if err != nil {
			t.Fatalf("TEST_TIMEOUT: %v", err)
		}
		if got, want := flag.Lookup("test.timeout").Value.(flag.Getter).Get().(time.Duration), time.Duration(timeout)*time.Second; got != want {
			t.Fatalf("with no LEGION_ACTION_DEADLINE_MS, as where test-path.sh cannot read the runner's start, the Go timeout is %s; want TEST_TIMEOUT's %s, uncut", got, want)
		}
		return
	}
	stamp, err := strconv.ParseInt(value, 10, 64)
	if err != nil {
		t.Fatalf("LEGION_ACTION_DEADLINE_MS: %v", err)
	}
	end := time.UnixMilli(stamp)
	deadline, bounded := t.Deadline()
	sinceInit := time.Since(packageStart)
	switch {
	case !bounded:
		t.Fatalf("the test binary has no alarm; want it at LEGION_ACTION_DEADLINE_MS, %s", end.UTC().Format(time.RFC3339Nano))
	case !deadline.After(end.Add(-time.Millisecond)):
		t.Fatalf("the alarm comes at %s, %s before LEGION_ACTION_DEADLINE_MS; want it there, less the millisecond the cut truncates", deadline.UTC().Format(time.RFC3339Nano), end.Sub(deadline))
	case deadline.After(end.Add(sinceInit)):
		t.Fatalf("the alarm comes at %s, %s past LEGION_ACTION_DEADLINE_MS, more than the %s since the test package initialized, before any set of -test.timeout; want it there plus at most the pause between the flag's last set and m.Run", deadline.UTC().Format(time.RFC3339Nano), deadline.Sub(end), sinceInit)
	}
}

func TestActionDeadlineForm(t *testing.T) {
	for _, value := range []string{"01030999", "+1030999", "1030.999", "soon", "0", "-1", "99999999999999999999"} {
		output, code := runWithActionDeadline(t, value, true, "-test.list=.")
		if want := "LEGION_ACTION_DEADLINE_MS=" + strconv.Quote(value); code != 2 || !strings.Contains(output, want) {
			t.Errorf("the test binary with LEGION_ACTION_DEADLINE_MS=%q exited %d: %s; want it refused (2), naming %s", value, code, output, want)
		}
	}
	later := strconv.FormatInt(time.Now().Add(30*time.Second).UnixMilli(), 10)
	for _, run := range []struct {
		what, stamp     string
		keepTestTimeout bool
		args            []string
	}{
		{"an empty stamp, which is none", "", true, []string{"-test.run=^TestAlarmAtTheActionDeadline$"}},
		{"-test.timeout=1h", later, true, []string{"-test.run=^TestAlarmAtTheActionDeadline$", "-test.timeout=1h"}},
		{"no TEST_TIMEOUT and no -test.timeout", later, false, []string{"-test.run=^TestAlarmAtTheActionDeadline$"}},
	} {
		if output, code := runWithActionDeadline(t, run.stamp, run.keepTestTimeout, run.args...); code != 0 {
			t.Errorf("the test binary with LEGION_ACTION_DEADLINE_MS=%q and %s exited %d: %s; want 0", run.stamp, run.what, code, output)
		}
	}
	want, _ := runWithActionDeadline(t, "", true, "-help")
	if got, code := runWithActionDeadline(t, later, true, "-help"); code != 0 || got != want {
		t.Errorf("the test binary's -help with LEGION_ACTION_DEADLINE_MS=%s exited %d, printing:\n%s\nwant 0, printing what it prints with none:\n%s", later, code, got, want)
	}
}

func runWithActionDeadline(t *testing.T, stamp string, keepTestTimeout bool, args ...string) (string, int) {
	t.Helper()
	self, err := os.Executable()
	if err != nil {
		t.Fatal(err)
	}
	cmd := exec.Command(self, args...)
	cmd.Env = []string{"LEGION_ACTION_DEADLINE_MS=" + stamp}
	for _, variable := range os.Environ() {
		if name, _, _ := strings.Cut(variable, "="); name != "LEGION_ACTION_DEADLINE_MS" && (keepTestTimeout || name != "TEST_TIMEOUT") {
			cmd.Env = append(cmd.Env, variable)
		}
	}
	output, err := cmd.CombinedOutput()
	if err != nil && cmd.ProcessState == nil {
		t.Fatal(err)
	}
	return string(output), cmd.ProcessState.ExitCode()
}

func TestServicesTools(t *testing.T) {
	TestTools(t)
	requirePostgres(t)
	if os.Getenv("LEGION_DEADLINE_END") == "" {
		t.Fatal("whole-run deadline missing")
	}
}

func TestServicesDocker(t *testing.T) {
	TestDocker(t)
	requirePostgres(t)
}

func requirePostgres(t *testing.T) {
	t.Helper()
	dsn := os.Getenv("LEGION_TEST_PG_DSN")
	u, err := url.Parse(dsn)
	if err != nil || u.Host == "" {
		t.Fatalf("service DSN %q: %v", dsn, err)
	}
	conn, err := net.DialTimeout("tcp", u.Host, 5*time.Second)
	if err != nil {
		t.Fatalf("service is not reachable at %s: %v", u.Host, err)
	}
	defer conn.Close()
	if err := conn.SetDeadline(time.Now().Add(5 * time.Second)); err != nil {
		t.Fatal(err)
	}
	if _, err := conn.Write([]byte{0, 0, 0, 8, 4, 210, 22, 47}); err != nil {
		t.Fatal(err)
	}
	var response [1]byte
	if _, err := io.ReadFull(conn, response[:]); err != nil || (response[0] != 'N' && response[0] != 'S') {
		t.Fatalf("PostgreSQL at %s replied %q to an SSLRequest: %v", u.Host, response, err)
	}
}

// If this test fails because it is brittle, delete it.
func TestMemoryCap(t *testing.T) {
	userEnv(t)
	if got := os.Getenv("RACE_MEM_LIMIT_KB"); got != "8388608" {
		t.Errorf("RACE_MEM_LIMIT_KB = %q, want the target's cap 8388608", got)
	}
}

// If this test fails because it is brittle, delete it.
func TestNoMemoryCap(t *testing.T) {
	userEnv(t)
	if got := os.Getenv("RACE_MEM_LIMIT_KB"); got != "" {
		t.Errorf("RACE_MEM_LIMIT_KB = %q, inherited from the part's base", got)
	}
}
