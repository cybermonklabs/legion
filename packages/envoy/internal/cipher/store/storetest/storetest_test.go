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

	"github.com/sjawhar/envoy/internal/testpg/testdb"
	"github.com/sjawhar/envoy/testcheckout"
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
	application, err := testdb.NewDatabaseName("storetest_timing_row")
	if err != nil {
		t.Fatal(err)
	}
	query.Set("application_name", application)
	server.RawQuery = query.Encode()
	outputs := os.Getenv(outputsVariable)
	if outputs == "" {
		outputs = t.TempDir()
		t.Setenv(outputsVariable, outputs)
	}
	path := filepath.Join(outputs, timingFile)
	before := readTemplateTiming(t, path)
	first := template(t, server.String())
	if again := template(t, server.String()); again != first {
		t.Fatalf("the second ask for the template answered %s, and the first %s", again, first)
	}
	endpoint := testdb.Endpoint(server.String())
	matched := 0
	for _, got := range readTemplateTiming(t, path)[len(before):] {
		if got.Service != "postgres" || got.Part != "template" || got.PID != os.Getpid() || got.Server != endpoint {
			continue
		}
		matched++
		if got.Seconds <= 0 {
			t.Errorf("the template's timing line has non-positive seconds: %+v", got)
		}
	}
	if matched != 1 {
		t.Errorf("the template appended %d lines for pid %d and server %q, want 1", matched, os.Getpid(), endpoint)
	}
}

func TestATemplateOnAnOwnServerNamesItsSocketEndpoint(t *testing.T) {
	// Not parallel: it sets the outputs directory only when none was inherited.
	outputs := os.Getenv(outputsVariable)
	if outputs == "" {
		outputs = t.TempDir()
		t.Setenv(outputsVariable, outputs)
	}
	path := filepath.Join(outputs, timingFile)
	before := readTemplateTiming(t, path)
	own := ownServer(t)
	template(t, own.String())
	endpoint := testdb.Endpoint(own.String())
	if !strings.HasPrefix(endpoint, own.Query().Get("host")+":") {
		t.Fatalf("the server endpoint %q does not name its socket directory", endpoint)
	}
	counts := map[string]int{}
	processPID := 0
	for _, got := range readTemplateTiming(t, path)[len(before):] {
		if got.Service != "postgres" || got.Server != endpoint {
			continue
		}
		counts[got.Part]++
		switch got.Part {
		case "process-start", "process-ready":
			if got.PID <= 0 || got.PID == os.Getpid() {
				t.Errorf("the process line names pid %d, want the child server's pid", got.PID)
			}
			if processPID != 0 && got.PID != processPID {
				t.Errorf("the process lines name different pids: %d and %d", processPID, got.PID)
			}
			processPID = got.PID
		case "template":
			if got.PID != os.Getpid() {
				t.Errorf("the template names pid %d, want %d", got.PID, os.Getpid())
			}
		default:
			t.Errorf("unexpected socket-server timing part %q", got.Part)
		}
	}
	for _, part := range []string{"process-start", "process-ready", "template"} {
		if counts[part] != 1 {
			t.Errorf("server %q appended %d %s lines, want 1", endpoint, counts[part], part)
		}
	}
}

type templateTimingLine struct {
	Service string  `json:"service"`
	Part    string  `json:"part"`
	Seconds float64 `json:"seconds"`
	PID     int     `json:"pid"`
	Server  string  `json:"server"`
}

func readTemplateTiming(t *testing.T, path string) []templateTimingLine {
	t.Helper()
	text, err := os.ReadFile(path)
	if os.IsNotExist(err) {
		return nil
	}
	if err != nil {
		t.Fatal(err)
	}
	var lines []templateTimingLine
	for _, line := range strings.FieldsFunc(string(text), func(r rune) bool { return r == '\n' }) {
		var got templateTimingLine
		if err := json.Unmarshal([]byte(line), &got); err != nil {
			t.Fatalf("decode a timing line: %v", err)
		}
		lines = append(lines, got)
	}
	return lines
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
