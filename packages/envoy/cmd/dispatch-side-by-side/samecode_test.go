package main

import (
	"encoding/json"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/sidebyside"
)

func listed(t *testing.T, toolchain string, files map[string]string) []byte {
	t.Helper()
	root := t.TempDir()
	var list []byte
	add := func(built builtPackage) {
		encoded, err := json.Marshal(built)
		if err != nil {
			t.Fatal(err)
		}
		list = append(list, encoded...)
	}
	add(builtPackage{ImportPath: "net/http", Dir: toolchain + "/src/net/http", Standard: true, GoFiles: []string{"server.go"}})
	built := builtPackage{ImportPath: "example/api", Dir: root}
	for _, name := range []string{"asks.go", "schema.sql"} {
		text, held := files[name]
		if !held {
			continue
		}
		if err := os.WriteFile(filepath.Join(root, name), []byte(text), 0o600); err != nil {
			t.Fatal(err)
		}
		if strings.HasSuffix(name, ".go") {
			built.GoFiles = append(built.GoFiles, name)
		} else {
			built.EmbedFiles = append(built.EmbedFiles, name)
		}
	}
	add(built)
	return list
}

// Two checkouts build one server where every file the server is compiled from is the same, wherever the
// checkouts lie. go list names no test file among them, so a head that changes tests alone is no change.
func TestTwoCheckoutsBuildOneServerWhereTheFilesItIsCompiledFromAreTheSame(t *testing.T) {
	t.Parallel()
	digest := func(toolchain string, files map[string]string) string {
		t.Helper()
		sum, err := digestServer(listed(t, toolchain, files))
		if err != nil {
			t.Fatal(err)
		}
		return sum
	}
	server := map[string]string{"asks.go": "package api", "schema.sql": "select 1"}
	base := digest("/go1", server)
	if again := digest("/go1", server); again != base {
		t.Errorf("the same files in another checkout: %s, want the base's %s", again, base)
	}
	for name, other := range map[string]string{
		"a changed source file":   digest("/go1", map[string]string{"asks.go": "package api // moved", "schema.sql": "select 1"}),
		"a changed embedded file": digest("/go1", map[string]string{"asks.go": "package api", "schema.sql": "select 2"}),
		"a file less":             digest("/go1", map[string]string{"asks.go": "package api"}),
		"another toolchain":       digest("/go2", server),
	} {
		if other == base {
			t.Errorf("%s: the head's server is the base's, want another", name)
		}
	}
}

// The server is its API and every module that is mounted beside it, so a change to a module that the API
// never imports makes another server, and a change to a command does not.
func TestAModuleTheServerMountsIsPartOfItsCode(t *testing.T) {
	t.Parallel()
	root := t.TempDir()
	server := filepath.Join(envoyDir(root), "internal", "dispatch")
	writeFile(t, envoyDir(root), "go.mod", "module example\n\ngo 1.24\n")
	writeFile(t, filepath.Join(server, "api"), "api.go", "package api\n")
	writeFile(t, filepath.Join(server, "app"), "app.go", "package app\n\nimport (\n\t_ \"example/internal/dispatch/api\"\n\t_ \"example/internal/dispatch/holds\"\n)\n")
	code := func(module, command string) string {
		t.Helper()
		writeFile(t, filepath.Join(server, "holds"), "holds.go", "package holds\n"+module)
		writeFile(t, filepath.Join(envoyDir(root), "cmd", "tool"), "main.go", "package main\n\nfunc main() {}\n"+command)
		sum, err := serverCode(t.Context(), root)
		if err != nil {
			t.Fatal(err)
		}
		return sum
	}
	base := code("", "")
	if code("", "\nconst moved = 1\n") != base {
		t.Error("a change to a command that is no part of the server makes another server")
	}
	if code("\nconst Moved = 1\n", "") == base {
		t.Error("a change to a module that the server mounts leaves the same server")
	}
}

// A run of one server against itself finds no difference whatever the head changed, so its report and its
// last line say so, before the count that would else read as a judgement of the change.
func TestARunOfTheSameCodeOnBothSidesSaysSoFirst(t *testing.T) {
	t.Parallel()
	const says = "both sides are the same code"
	log := newRunLog(nil)
	log.Requests = []sidebyside.Request{{World: "reads", Mount: "GET /asks"}}
	same, moved := newReport(nil, nil, log, scope{}), newReport(nil, nil, log, scope{})
	same.SameCode = true
	text := strings.ToLower(same.markdown())
	at := strings.Index(text, says)
	if at < 0 || at > strings.Index(text, "no difference") {
		t.Errorf("the report of one server on both sides does not say it before its verdict:\n%s", text)
	}
	if exit, why := same.verdict(); exit != 0 || !strings.Contains(why, says) {
		t.Errorf("the run of one server on both sides ends %d, %q; want 0, and that it was one", exit, why)
	}
	if _, why := moved.verdict(); strings.Contains(why, says) || strings.Contains(strings.ToLower(moved.markdown()), says) {
		t.Errorf("the run of two servers says %q", says)
	}
}
