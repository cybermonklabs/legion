package wrapped

import (
	"flag"
	"net"
	"net/url"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"testing"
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

// TestDocker runs in docker_test and docker_part_test (contract.bzl, docker_contract):
// with-tools.sh has loaded the image the target names into the Docker the test reaches, the
// setup's test Docker where CI names one, and Testcontainers' reaper is off.
func TestDocker(t *testing.T) {
	userEnv(t)
	if got := os.Getenv("TESTCONTAINERS_RYUK_DISABLED"); got != "true" {
		t.Fatalf("TESTCONTAINERS_RYUK_DISABLED = %q, want true", got)
	}
	if want := os.Getenv("LEGION_TEST_DOCKER_HOST"); want != "" && os.Getenv("DOCKER_HOST") != want {
		t.Fatalf("DOCKER_HOST = %q, want the test Docker %q", os.Getenv("DOCKER_HOST"), want)
	}
	image := os.Getenv("WRAPPER_DOCKER_IMAGE")
	if output, err := exec.Command("docker", "image", "inspect", "--format", "{{.Id}}", image).CombinedOutput(); err != nil {
		t.Fatalf("the image %s is not in the test's Docker: %v: %s", image, err, output)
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
	dsn := os.Getenv("LEGION_TEST_PG_DSN")
	u, err := url.Parse(dsn)
	if err != nil || u.Host == "" {
		t.Fatalf("service DSN %q: %v", dsn, err)
	}
	conn, err := net.Dial("tcp", u.Host)
	if err != nil {
		t.Fatalf("service is not reachable at %s: %v", u.Host, err)
	}
	conn.Close()
	if os.Getenv("LEGION_DEADLINE_END") == "" {
		t.Fatal("whole-run deadline missing")
	}
}
