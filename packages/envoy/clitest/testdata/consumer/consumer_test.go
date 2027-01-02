// Package consumer is a module apart from Envoy's that uses clitest's exported conformance API
// alone: SensitiveConformance, ServerConformance and ReadBoundaryConformance, each on a good
// fixture and, in a child test, on a faulty one that must fail. TestPublicCrossModuleConformanceAPI
// in clitest builds the fixtures and names them in the JSON file at CLITEST_CONSUMER_FIXTURES.
package consumer

import (
	"encoding/json"
	"errors"
	"flag"
	"os"
	"os/exec"
	"strings"
	"testing"

	"github.com/sjawhar/envoy/clitest"
)

const (
	fixturesEnv = "CLITEST_CONSUMER_FIXTURES"
	childEnv    = "CLITEST_CONSUMER_CHILD"
)

type entry struct {
	Bin          string
	Sensitive    *clitest.SensitiveCase
	Server       *clitest.ServerCase
	ReadBoundary *clitest.ReadBoundaryCase
	Want         string
}

var given = []string{"sensitive-good", "sensitive-faulty", "server-good", "server-faulty", "read-boundary-good", "read-boundary-faulty"}

func TestMain(m *testing.M) {
	flag.Parse()
	if os.Getenv(childEnv) == "" {
		if err := flag.Set("test.skip", "^TestConsumerChild$"); err != nil {
			panic(err)
		}
	}
	os.Exit(m.Run())
}

func fixtures(t *testing.T) map[string]entry {
	t.Helper()
	path := os.Getenv(fixturesEnv)
	if path == "" {
		t.Fatalf("%s is not set, so no fixture is known: UNKNOWN", fixturesEnv)
	}
	data, err := os.ReadFile(path)
	if err != nil {
		t.Fatalf("%v: UNKNOWN", err)
	}
	var entries map[string]entry
	if err := json.Unmarshal(data, &entries); err != nil {
		t.Fatalf("%s: %v: UNKNOWN", path, err)
	}
	for _, name := range given {
		if _, ok := entries[name]; !ok {
			t.Fatalf("%s names no %s: UNKNOWN", path, name)
		}
	}
	good := entries["sensitive-good"]
	if good.Sensitive == nil || len(good.Sensitive.Endpoints) == 0 {
		t.Fatalf("%s gives sensitive-good no case with Endpoints: UNKNOWN", path)
	}
	recorded := *good.Sensitive
	recorded.Endpoints = nil
	entries["sensitive-case-recorder"] = entry{Bin: good.Bin, Sensitive: &recorded}
	entries["sensitive-endpoints-and-case-server"] = entry{Bin: good.Bin, Sensitive: good.Sensitive, Want: "the case gives both Endpoints and Case.Server"}
	override := *good.Sensitive
	override.Env = []string{override.Endpoints[0].Variable + "=http://127.0.0.1:9"}
	entries["sensitive-env-names-an-endpoint"] = entry{Bin: good.Bin, Sensitive: &override, Want: "Case.Env sets " + override.Endpoints[0].Variable}
	return entries
}

func run(t *testing.T, name string, e entry) {
	t.Helper()
	switch {
	case e.Sensitive != nil:
		c := *e.Sensitive
		if name == "sensitive-case-recorder" || name == "sensitive-endpoints-and-case-server" {
			c.Server = clitest.NewRecorder(t)
		}
		if name == "sensitive-case-recorder" {
			c.Env = append(c.Env, "FIXTURE_URL="+c.Server.URL())
		}
		clitest.SensitiveConformance(t, e.Bin, c)
	case e.Server != nil:
		clitest.ServerConformance(t, e.Bin, *e.Server)
	case e.ReadBoundary != nil:
		clitest.ReadBoundaryConformance(t, *e.ReadBoundary)
	default:
		t.Fatalf("%s names no entry point: UNKNOWN", name)
	}
}

func TestConsumer(t *testing.T) {
	entries := fixtures(t)
	for _, name := range []string{
		"sensitive-faulty", "sensitive-endpoints-and-case-server", "sensitive-env-names-an-endpoint", "sensitive-good", "sensitive-case-recorder",
		"server-faulty", "server-good", "read-boundary-faulty", "read-boundary-good",
	} {
		e := entries[name]
		t.Run(name, func(t *testing.T) {
			if e.Want == "" {
				run(t, name, e)
				return
			}
			wantChildFailure(t, name, e.Want)
		})
	}
}

func TestConsumerChild(t *testing.T) {
	name := os.Getenv(childEnv)
	run(t, name, fixtures(t)[name])
}

func wantChildFailure(t *testing.T, name, want string) {
	t.Helper()
	exe, err := os.Executable()
	if err != nil {
		t.Fatalf("%v: UNKNOWN", err)
	}
	cmd := exec.Command(exe, "-test.run=^TestConsumerChild$", "-test.v")
	cmd.Env = append(os.Environ(), childEnv+"="+name)
	out, err := cmd.CombinedOutput()
	var exit *exec.ExitError
	switch {
	case err == nil:
		t.Fatalf("the child test passed on %s, which must fail it\n%s", name, out)
	case !errors.As(err, &exit) || exit.ExitCode() != 1 || !strings.Contains(string(out), "--- FAIL: TestConsumerChild "):
		t.Fatalf("the child test on %s did not fail as a test (%v): UNKNOWN\n%s", name, err, out)
	}
	for line := range strings.Lines(string(out)) {
		if strings.Contains(line, want) {
			t.Logf("the child test failed as it must: %s", strings.TrimSpace(line))
			return
		}
	}
	t.Fatalf("the child test on %s failed without %q\n%s", name, want, out)
}
