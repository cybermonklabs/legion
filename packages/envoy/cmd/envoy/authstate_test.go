package main

import (
	"bytes"
	"errors"
	"fmt"
	"io/fs"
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

// TestTradedCredentialStateStaysInItsDirectories is c-auth-state part (6). Each leaf whose example
// trades a broker credential (the fake broker records the trade) runs with its own empty HOME,
// TMPDIR, XDG_CACHE_HOME, XDG_CONFIG_HOME, XDG_DATA_HOME, XDG_STATE_HOME and XDG_RUNTIME_DIR, once
// with XDG_RUNTIME_DIR set and once with it unset. After the call, a file that holds the traded
// token or a private key is a session credential: it may be only under XDG_RUNTIME_DIR, with
// owner-only modes, and nowhere when XDG_RUNTIME_DIR is unset. Any other file may be only under
// XDG_CONFIG_HOME (settings) or XDG_STATE_HOME (durable state). A head with no trading leaf is
// UNKNOWN and fails.
func TestTradedCredentialStateStaysInItsDirectories(t *testing.T) {
	t.Parallel()
	bin := cmdtest.Build(t, "envoy", "testhooks")
	examples := catalogueExamples(t, bin)
	paths := slices.Sorted(func(yield func(string) bool) {
		for path := range examples {
			if !yield(path) {
				return
			}
		}
	})
	for _, runtime := range []bool{true, false} {
		traded := 0
		for _, path := range paths {
			args, _, note := ordinaryCall(catalogueCommand{Path: strings.Fields(path), Examples: examples[path]})
			if note != "" {
				continue
			}
			run, dirs := runWithStateDirs(t, bin, args, runtime)
			if len(run.trades) == 0 {
				continue
			}
			traded++
			label := fmt.Sprintf("envoy %s (XDG_RUNTIME_DIR set %t)", strings.Join(args, " "), runtime)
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
		if traded == 0 {
			t.Fatalf("UNKNOWN: no leaf's example traded a broker credential (XDG_RUNTIME_DIR set %t), so no credential state was read", runtime)
		}
		t.Logf("XDG_RUNTIME_DIR set %t: %d leaves traded a broker credential", runtime, traded)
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
