package storetest

import (
	"encoding/json"
	"errors"
	"net/url"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"testing"

	"github.com/cybermonklabs/legion/packages/envoy/testcheckout"
)

// template writes the pilot's timing line of the template (timing.go) once per server URL,
// however many tests ask for it, with the seconds this process took to find or build it. The URL
// names an application, so its key is the row's own and no earlier test of the binary has asked
// for it.
//
// Not parallel: it calls t.Setenv, for the outputs directory Bazel gives a test.
func TestATemplateWritesItsTimingLineOnce(t *testing.T) {
	server, err := url.Parse(serverURL(t))
	if err != nil {
		// url.Parse's error, and the error it wraps, can quote the URL's password, so none of it is printed.
		t.Fatalf("%s does not parse", DatabaseURLEnv)
	}
	query := server.Query()
	query.Set("application_name", "storetest_timing_row")
	server.RawQuery = query.Encode()
	outputs := t.TempDir()
	t.Setenv(outputsVariable, outputs)
	first := template(t, server.String())
	if again := template(t, server.String()); again != first {
		t.Fatalf("the second ask for the template answered %s, and the first %s", again, first)
	}
	text, err := os.ReadFile(filepath.Join(outputs, timingFile))
	if err != nil {
		t.Fatalf("read the timing file: %v", err)
	}
	lines := strings.Split(strings.TrimSuffix(string(text), "\n"), "\n")
	if len(lines) != 1 {
		t.Fatalf("the timing file holds %d lines, want the template's one: %q", len(lines), text)
	}
	var got struct {
		Service string  `json:"service"`
		Part    string  `json:"part"`
		Seconds float64 `json:"seconds"`
		PID     int     `json:"pid"`
	}
	if err := json.Unmarshal([]byte(lines[0]), &got); err != nil {
		t.Fatalf("the timing line %q is no JSON object: %v", lines[0], err)
	}
	if got.Service != "postgres" || got.Part != "template" || got.PID != os.Getpid() || got.Seconds <= 0 {
		t.Errorf("the timing line is %+v, want service postgres, part template, seconds above 0 and this process's pid %d", got, os.Getpid())
	}
}

// containerModule is the import prefix every testcontainers package shares.
const containerModule = "github.com/testcontainers/testcontainers-go"

// storetest links no testcontainers package. Every Postgres-backed broker test binary links this
// package, ciphertest's and cmd/cipher's among them, and testcontainers' internal/core init
// walks every process on the machine, before any test runs, to name its session: on a box running
// 26,582 processes that took 9.8 s of an agent-secrets test binary's start (GODEBUG=inittrace=1),
// past the 10 s a prompt test gives its helper process to start. storetest makes a database on a
// server it is given (testdb.DatabaseOn) and starts no container, so it needs none of it.
//
// Control: import internal/testpg here again (or in testdb) and this fails, naming the path.
func TestStoretestLinksNoContainerRuntime(t *testing.T) {
	list := exec.Command("go", "list", "-deps", "-f", "{{.ImportPath}}", ".")
	list.Dir = testcheckout.Dir(t)
	out, err := list.Output()
	if err != nil {
		var exit *exec.ExitError
		if errors.As(err, &exit) {
			t.Fatalf("go list -deps .: %v: %s", err, exit.Stderr)
		}
		t.Fatalf("go list -deps .: %v", err)
	}
	deps := strings.Fields(string(out))
	if len(deps) == 0 {
		t.Fatal("go list -deps . listed no package, so it read nothing this test can judge")
	}
	for _, dep := range deps {
		if dep == containerModule || strings.HasPrefix(dep, containerModule+"/") {
			t.Errorf("storetest links %s: every broker test binary would run testcontainers' process walk at start", dep)
		}
	}
}
