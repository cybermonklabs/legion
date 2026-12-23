package wrapped

import (
	"flag"
	"io"
	"net"
	"net/url"
	"os"
	"os/exec"
	"path/filepath"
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
	// The real post-test checker requires this line in the inner's retained output.
	println("declared tool and user env reached the inner")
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
	if os.Getenv("LEGION_DEADLINE_END") != "" {
		t.Fatal("the test inherited its base's outer deadline")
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

// TestDocker starts an image with pulling disabled.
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

// TestFullDeadline runs in full_deadline_test, whose deadline is 480 s: deadline.sh exports its
// budget, the deadline less its 5 s lead, as TEST_TIMEOUT, from which rules_go sets the Go timeout
// that t.Deadline() reports and the tests' waits budget from, so the tests have the whole budget and
// go test's alarm rings 5 s before deadline.sh's TERM.
func TestFullDeadline(t *testing.T) {
	userEnv(t)
	if got := os.Getenv("TEST_TIMEOUT"); got != "475" {
		t.Fatalf("TEST_TIMEOUT = %q, want 475, the budget deadline.sh exports for a deadline of 480 s", got)
	}
	if got := flag.Lookup("test.timeout").Value.String(); got != "7m55s" {
		t.Fatalf("Go timeout = %q, want 7m55s, the whole 475 s budget", got)
	}
}

func TestServicesTools(t *testing.T) {
	TestTools(t)
	requirePostgres(t)
	if os.Getenv("LEGION_DEADLINE_END") == "" {
		t.Fatal("whole-run deadline missing")
	}
}

// TestServicesDocker exercises the container and PostgreSQL in the same wrapper.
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
	// PostgreSQL SSLRequest: eight bytes, with request code 80877103.
	if _, err := conn.Write([]byte{0, 0, 0, 8, 4, 210, 22, 47}); err != nil {
		t.Fatal(err)
	}
	var response [1]byte
	if _, err := io.ReadFull(conn, response[:]); err != nil || (response[0] != 'N' && response[0] != 'S') {
		t.Fatalf("PostgreSQL at %s replied %q to an SSLRequest: %v", u.Host, response, err)
	}
}

// The wrapper supplies the per-target limit. //bazel/tools:race_memory_cap_test
// exercises enforcement, including an otherwise passing process that exceeds it.
func TestMemoryCap(t *testing.T) {
	userEnv(t)
	if got := os.Getenv("RACE_MEM_LIMIT_KB"); got != "8388608" {
		t.Errorf("RACE_MEM_LIMIT_KB = %q, want the target's cap 8388608", got)
	}
}

// TestNoMemoryCap runs in a part of a capped base that names no cap of its own.
func TestNoMemoryCap(t *testing.T) {
	userEnv(t)
	if got := os.Getenv("RACE_MEM_LIMIT_KB"); got != "" {
		t.Errorf("RACE_MEM_LIMIT_KB = %q, inherited from the part's base", got)
	}
}
