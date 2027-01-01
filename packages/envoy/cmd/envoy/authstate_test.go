package main

import (
	"bytes"
	"encoding/json"
	"errors"
	"fmt"
	"io/fs"
	"maps"
	"os"
	"os/exec"
	"path/filepath"
	"slices"
	"strings"
	"testing"

	"github.com/sjawhar/envoy/internal/cmdtest"
)

// stateDirs are the directories c-auth-state part (6) watches during a call: HOME, the temporary
// directory, each XDG_* directory and the working directory.
var stateDirs = []string{"HOME", "TMPDIR", "XDG_CACHE_HOME", "XDG_CONFIG_HOME", "XDG_DATA_HOME", "XDG_STATE_HOME", "XDG_RUNTIME_DIR", "work"}

// TestTradedCredentialStateStaysInItsDirectories is c-auth-state part (6). The leaves that must
// trade a broker credential come from testdata/authstate/trading.json, written from the spec apart
// from the code; each of them that does not trade fails and is named. Each other leaf whose example
// trades (the fake broker records the trade) is checked as well. Each call runs with its own empty
// HOME, TMPDIR, XDG_CACHE_HOME, XDG_CONFIG_HOME, XDG_DATA_HOME, XDG_STATE_HOME and XDG_RUNTIME_DIR,
// once with XDG_RUNTIME_DIR set and once with it unset. After the call, a file that holds the traded
// token or a private key is a session credential: it may be only under XDG_RUNTIME_DIR, with
// owner-only modes, and nowhere when XDG_RUNTIME_DIR is unset. Any other file may be only under
// XDG_CONFIG_HOME (settings) or XDG_STATE_HOME (durable state). An empty expected list is UNKNOWN
// and fails.
func TestTradedCredentialStateStaysInItsDirectories(t *testing.T) {
	t.Parallel()
	expected := expectedTraders(t, filepath.Join("testdata", "authstate", "trading.json"))
	bin := cmdtest.Build(t, "envoy", "testhooks")
	examples := catalogueExamples(t, bin)
	calls := []traderCall{}
	listed := map[string]bool{}
	for _, leaf := range expected {
		listed[leaf.Path] = true
		calls = append(calls, traderCall{path: leaf.Path, args: leaf.Args, expected: true})
	}
	for _, path := range slices.Sorted(maps.Keys(examples)) {
		if listed[path] {
			continue
		}
		args, _, note := ordinaryCall(catalogueCommand{Path: strings.Fields(path), Examples: examples[path]})
		if note == "" {
			calls = append(calls, traderCall{path: path, args: args})
		}
	}
	for _, runtime := range []bool{true, false} {
		traded, tradedListed := 0, 0
		for _, c := range calls {
			run, dirs := runWithStateDirs(t, bin, c.args, runtime)
			label := fmt.Sprintf("envoy %s (XDG_RUNTIME_DIR set %t)", strings.Join(c.args, " "), runtime)
			if len(run.trades) == 0 {
				if c.expected {
					t.Errorf("%s: %s is in the spec's list of leaves that trade a broker credential, and it did not trade (exit %d, stderr %q)", label, c.path, run.exit, run.stderr)
				}
				continue
			}
			traded++
			if c.expected {
				tradedListed++
			} else {
				t.Logf("%s: %s traded a broker credential, and the spec's list does not name it", label, c.path)
			}
			if run.exit != 0 {
				t.Errorf("%s: exit %d, stderr %q; want 0", label, run.exit, run.stderr)
			}
			problems, files := stateProblems(dirs, runtime, run.token)
			for _, problem := range problems {
				t.Errorf("%s: %s", label, problem)
			}
			if len(files) == 0 {
				t.Logf("%s: traded for sessions %q and wrote no file: %s each stay empty", label, run.trades, strings.Join(stateDirs, ", "))
			} else {
				t.Logf("%s: traded for sessions %q and wrote %q", label, run.trades, files)
			}
		}
		t.Logf("XDG_RUNTIME_DIR set %t: %d calls traded a broker credential, %d of the %d leaves of the spec's list", runtime, traded, tradedListed, len(expected))
	}
}

type traderCall struct {
	path     string
	args     []string
	expected bool
}

type expectedTrader struct {
	Path    string   `json:"path"`
	Args    []string `json:"args"`
	Sources []string `json:"sources"`
}

// expectedTraders reads the spec's list of leaves that trade a broker credential, and prints how
// many it read. An empty list is UNKNOWN and fails.
func expectedTraders(t *testing.T, file string) []expectedTrader {
	t.Helper()
	leaves, err := readTraders(file)
	if err != nil {
		t.Fatal(err)
	}
	t.Logf("%s: %d leaves must trade a broker credential", file, len(leaves))
	return leaves
}

func readTraders(file string) ([]expectedTrader, error) {
	data, err := os.ReadFile(file)
	if err != nil {
		return nil, err
	}
	var fixture struct {
		Leaves []expectedTrader `json:"leaves"`
	}
	if err := json.Unmarshal(data, &fixture); err != nil {
		return nil, fmt.Errorf("%s: %w", file, err)
	}
	if len(fixture.Leaves) == 0 {
		return nil, fmt.Errorf("UNKNOWN: %s lists no leaf that trades a broker credential, so no credential state was read", file)
	}
	for _, leaf := range fixture.Leaves {
		words := strings.Fields(leaf.Path)
		if len(words) == 0 || len(leaf.Args) < len(words) || !slices.Equal(leaf.Args[:len(words)], words) || len(leaf.Sources) == 0 {
			return nil, fmt.Errorf("%s: the entry %q needs args that begin with its path and at least one source", file, leaf.Path)
		}
	}
	return fixture.Leaves, nil
}

// TestReadTradersRefusesAnEmptyList is the control of the expected list: an empty list is UNKNOWN,
// and an entry whose call does not begin with its path is refused.
func TestReadTradersRefusesAnEmptyList(t *testing.T) {
	t.Parallel()
	dir := t.TempDir()
	for body, want := range map[string]string{
		`{"leaves":[]}`: "UNKNOWN: ",
		`{"leaves":[{"path":"session list","args":["role","view"],"sources":["x"]}]}`: "needs args that begin with its path",
	} {
		file := filepath.Join(dir, "trading.json")
		if err := os.WriteFile(file, []byte(body), 0o600); err != nil {
			t.Fatal(err)
		}
		if _, err := readTraders(file); err == nil || !strings.Contains(err.Error(), want) {
			t.Errorf("readTraders(%s) = %v, want an error with %q", body, err, want)
		}
	}
}

type stateRun struct {
	exit          int
	stderr, token string
	trades        []string
}

// runWithStateDirs runs envoy args as runExample does, against the example rig, with each watched
// directory new and empty. Without runtime, XDG_RUNTIME_DIR is unset.
func runWithStateDirs(t *testing.T, bin string, args []string, runtime bool) (stateRun, map[string]string) {
	t.Helper()
	r := exampleRig(t)
	root := t.TempDir()
	dirs := map[string]string{}
	for _, name := range stateDirs {
		dirs[name] = filepath.Join(root, name)
		if err := os.Mkdir(dirs[name], 0o700); err != nil {
			t.Fatal(err)
		}
	}
	config := filepath.Join(dirs["work"], "envoy.json")
	if err := os.WriteFile(config, []byte(`{"envoy":{"url":"`+r.Env["ENVOY_URL"]+`"}}`), 0o600); err != nil {
		t.Fatal(err)
	}
	cmd := exec.Command(bin, args...)
	cmd.Dir = dirs["work"]
	cmd.Env = []string{"PATH=/usr/bin:/bin", "ENVOY_TEST_ANCESTRY=omp", "ENVOY_TEST_SOCKET_TIMEOUT=2s"}
	for name, value := range r.Env {
		if name != "HOME" {
			cmd.Env = append(cmd.Env, name+"="+value)
		}
	}
	for name, dir := range dirs {
		if name != "work" && (runtime || name != "XDG_RUNTIME_DIR") {
			cmd.Env = append(cmd.Env, name+"="+dir)
		}
	}
	cmd.Stdin = strings.NewReader("hello")
	var stderr bytes.Buffer
	cmd.Stderr = &stderr
	err := cmd.Run()
	run := stateRun{stderr: stderr.String(), token: r.Broker.Token, trades: r.Broker.Sessions()}
	var exited *exec.ExitError
	switch {
	case errors.As(err, &exited):
		run.exit = exited.ExitCode()
	case err != nil:
		t.Fatalf("run envoy: %v", err)
	}
	if err := os.Remove(config); err != nil {
		t.Errorf("the example's ./envoy.json: %v", err)
	}
	return run, dirs
}

// stateProblems walks each watched directory after a call.
func stateProblems(dirs map[string]string, runtime bool, token string) (problems, files []string) {
	for _, name := range stateDirs {
		err := filepath.WalkDir(dirs[name], func(path string, entry fs.DirEntry, err error) error {
			if err != nil || path == dirs[name] {
				return err
			}
			info, err := entry.Info()
			if err != nil {
				return err
			}
			rel := name + "/" + strings.TrimPrefix(path, dirs[name]+"/")
			files = append(files, fmt.Sprintf("%s (%v)", rel, info.Mode()))
			if entry.IsDir() {
				if name == "XDG_RUNTIME_DIR" && info.Mode().Perm()&0o077 != 0 {
					problems = append(problems, fmt.Sprintf("the directory %s under the runtime directory has mode %v, not owner-only", rel, info.Mode()))
				}
				return nil
			}
			data, err := os.ReadFile(path)
			if err != nil {
				return err
			}
			credential := bytes.Contains(data, []byte(token)) || bytes.Contains(data, []byte("PRIVATE KEY"))
			switch {
			case credential && !runtime:
				problems = append(problems, fmt.Sprintf("a session credential at %s, and XDG_RUNTIME_DIR is unset", rel))
			case credential && name != "XDG_RUNTIME_DIR":
				problems = append(problems, fmt.Sprintf("a session credential at %s, outside XDG_RUNTIME_DIR", rel))
			case credential && info.Mode().Perm()&0o077 != 0:
				problems = append(problems, fmt.Sprintf("a session credential at %s with mode %v, not owner-only", rel, info.Mode()))
			case !credential && name != "XDG_CONFIG_HOME" && name != "XDG_STATE_HOME":
				problems = append(problems, fmt.Sprintf("a file at %s, outside the config and state directories", rel))
			}
			return nil
		})
		if err != nil {
			problems = append(problems, fmt.Sprintf("walk %s: %v", name, err))
		}
	}
	return problems, files
}

type catalogueCommand struct {
	Path     []string  `json:"path"`
	Kind     string    `json:"kind"`
	Examples []example `json:"examples"`
}

// ordinaryCall gives the leaf's first example of class fake or dry-run, without its envoy word. A
// leaf with none (cobra's help and completion commands) runs its bare path, and the note says so.
func ordinaryCall(leaf catalogueCommand) (args []string, dryRun bool, note string) {
	for _, e := range leaf.Examples {
		if e.Class != "fake" && e.Class != "dry-run" {
			continue
		}
		words, err := exampleWords(e.Command)
		if err != nil || len(words) < 2 || words[0] != "envoy" {
			return nil, false, fmt.Sprintf("the example %q cannot run: %v", e.Command, err)
		}
		return words[1:], e.Class == "dry-run", ""
	}
	return slices.Clone(leaf.Path), false, "no example of class fake or dry-run; the ordinary call is the bare path"
}
