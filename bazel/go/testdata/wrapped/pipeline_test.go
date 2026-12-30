package wrapped

import (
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

func TestServicesTools(t *testing.T) {
	TestTools(t)
	requirePostgres(t)
	requireServerOfSmallTest(t)
	if os.Getenv("LEGION_DEADLINE_END") == "" {
		t.Fatal("whole-run deadline missing")
	}
}

func TestServicesDocker(t *testing.T) {
	TestDocker(t)
	requirePostgres(t)
}

// The server's launcher keeps only a small test's server in memory, so a launcher that TEST_SIZE
// does not reach leaves every server on the disk, and no other test notices.
func requireServerOfSmallTest(t *testing.T) {
	t.Helper()
	logs, err := filepath.Glob(filepath.Join(os.Getenv("TEST_UNDECLARED_OUTPUTS_DIR"), "postgres-*.log"))
	if err != nil || len(logs) != 1 {
		t.Fatalf("server logs = %q, %v; want one", logs, err)
	}
	log, err := os.ReadFile(logs[0])
	if err != nil {
		t.Fatal(err)
	}
	place, _, _ := strings.Cut(string(log), "\n")
	if !strings.HasPrefix(place, "PostgreSQL: using ") || strings.Contains(place, "TEST_SIZE") {
		t.Fatalf("the server's log begins %q, want the place of a small test's server", place)
	}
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
