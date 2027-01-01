package launcher

import (
	"bufio"
	"bytes"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"maps"
	"os"
	"os/exec"
	"path/filepath"
	"slices"
	"strings"
	"testing"

	"github.com/cybermonklabs/legion/packages/daemon/internal/modelfake"
	"github.com/cybermonklabs/legion/packages/daemon/internal/runtime"
	"github.com/cybermonklabs/legion/packages/daemon/internal/runtime/omprules"
	"github.com/cybermonklabs/legion/packages/daemon/internal/shimwire"
	"github.com/cybermonklabs/legion/packages/daemon/internal/testbin"
	"github.com/cybermonklabs/legion/packages/daemon/internal/testtmp"
	"github.com/cybermonklabs/legion/packages/daemon/internal/testwait"
)

const (
	// ompTurnEnv names the file where ompTurn writes what Oh My Pi printed in one turn, and
	// ompTurnDirEnv the directory it runs Oh My Pi in.
	ompTurnEnv    = "LEGION_LAUNCHER_TEST_OMP_TURN"
	ompTurnDirEnv = "LEGION_LAUNCHER_TEST_OMP_TURN_DIR"
	launchRule    = omprules.Dir + "/rules/github-api-budget.md"
)

func init() { mainHelpers[ompTurnEnv] = ompTurn }

// ompTurn stands in for the worker shim, which feeds a pod's Oh My Pi its RPC frames: it runs the
// rest of its command line, Oh My Pi in RPC mode, sends one prompt, closes Oh My Pi's input when
// the prompt's result arrives, and writes every line Oh My Pi printed to the file ompTurnEnv names.
func ompTurn() {
	cmd := exec.Command(os.Args[1], os.Args[2:]...)
	cmd.Dir, cmd.Stderr = os.Getenv(ompTurnDirEnv), os.Stderr
	stdin, err := cmd.StdinPipe()
	if err != nil {
		ompTurnFailed(err)
	}
	stdout, err := cmd.StdoutPipe()
	if err != nil {
		ompTurnFailed(err)
	}
	if err := cmd.Start(); err != nil {
		ompTurnFailed(err)
	}
	if _, err := io.WriteString(stdin, `{"type":"prompt","id":"turn","message":"Check the run."}`+"\n"); err != nil {
		ompTurnFailed(err)
	}
	var printed bytes.Buffer
	answered := false
	lines := bufio.NewScanner(stdout)
	lines.Buffer(make([]byte, 0, 64*1024), 4*1024*1024)
	for lines.Scan() {
		printed.Write(lines.Bytes())
		printed.WriteByte('\n')
		var frame testbin.OMPFrame
		if json.Unmarshal(lines.Bytes(), &frame) == nil && frame.Type == "prompt_result" && frame.ID == "turn" && !answered {
			answered = true
			_ = stdin.Close()
		}
	}
	if !answered {
		_ = stdin.Close()
	}
	waited := cmd.Wait()
	file := os.Getenv(ompTurnEnv)
	if err := os.WriteFile(file+".part", printed.Bytes(), 0o600); err != nil {
		ompTurnFailed(err)
	}
	if err := os.Rename(file+".part", file); err != nil {
		ompTurnFailed(err)
	}
	if waited != nil || !answered {
		fmt.Fprintf(os.Stderr, "omp turn: the prompt was answered: %t; Oh My Pi ended: %v\n", answered, waited)
		os.Exit(1)
	}
	os.Exit(0)
}

func ompTurnFailed(err error) {
	fmt.Fprintln(os.Stderr, "omp turn:", err)
	os.Exit(2)
}

// TestARoleStartLoadsTheLaunchRuleFromItsPrivateFilesAndIsRefusedWithoutIt sends the real
// launcher a start of the shape the daemon sends an Oh My Pi role (the rule legiond embeds as a
// start file, and agentArgv's three extensions, the last the rule's directory among the
// generation's private files), and runs the command in it, the pinned Oh My Pi behind a stand-in
// for the worker shim, against a fake model whose one tool call is gh run watch.
// The launcher writes the rule in the generation's private directory, and Oh My Pi loads it from
// there and fires it. A start that lacks the extension, or the rule, is refused with an error that
// names what is missing, before the launcher writes a file or starts a process, so the model is
// never asked. An ordinary start, with neither, starts as before and fires no rule.
func TestARoleStartLoadsTheLaunchRuleFromItsPrivateFilesAndIsRefusedWithoutIt(t *testing.T) {
	t.Parallel()
	omp := testbin.OMP(t)
	self, err := os.Executable()
	if err != nil {
		t.Fatal(err)
	}
	for _, tc := range []struct {
		name            string
		rule, extension bool
		refused         bool
	}{
		{"an ordinary start, with no rule and no rule extension", false, false, false},
		{"the rule without its extension", true, false, true},
		{"the extension without its rule", false, true, true},
		{"the rule and its extension", true, true, false},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			const generation = 3
			g := newRig(t)
			gen := g.generationDir(generation)
			extension := filepath.Join(gen, omprules.Dir)
			dir := testtmp.Without(t, "", "?\\")
			home, work, bin := filepath.Join(dir, "home"), filepath.Join(dir, "work"), filepath.Join(dir, "bin")
			envoy, legion := filepath.Join(dir, "envoy"), filepath.Join(dir, "legion")
			for _, made := range []string{home, work, bin, envoy, legion} {
				if err := os.MkdirAll(made, 0o700); err != nil {
					t.Fatal(err)
				}
			}
			if err := os.WriteFile(filepath.Join(bin, "gh"), []byte("#!/bin/sh\necho \"$@\" >> \"$(dirname \"$0\")/gh-calls\"\n"), 0o700); err != nil {
				t.Fatal(err)
			}
			fake := modelfake.Start(t, modelfake.Options{})
			fake.Script(
				modelfake.Rule{API: modelfake.Anthropic, Once: true,
					Match: func(request modelfake.Request) bool { return slices.Contains(request.Tools, "bash") },
					Turn:  modelfake.Turn{Calls: []modelfake.Call{{ID: "toolu_budget", Name: "bash", Input: `{"command":"gh run watch 12345"}`}}}},
				modelfake.Rule{API: modelfake.Anthropic, Turn: modelfake.Turn{Text: "done"}},
			)
			testbin.OMPHome(t, omp, home)
			testbin.WriteOMPProfile(t, home,
				"providers:\n  operator:\n    baseUrl: "+fake.BaseURL(modelfake.Anthropic, "")+"\n    auth: apiKey\n    api: anthropic-messages\n"+
					"    apiKey: unused\n    models:\n      - id: configured\n        name: Configured\n",
				"modelRoles:\n  default: operator/configured\n")

			files := map[string]string{"LEGION_BOOT_TOKEN": "boot-3", runtime.SystemPromptFile: "The test's system prompt."}
			if tc.rule {
				maps.Copy(files, omprules.Files())
			}
			argv := []string{self, omp, "--extension", envoy, "--extension", legion}
			if tc.extension {
				argv = append(argv, "--extension", extension)
			}
			argv = append(argv, "--model", "operator/configured", "--mode", "rpc", "--append-system-prompt", filepath.Join(gen, runtime.SystemPromptFile))
			printed := filepath.Join(dir, "printed.jsonl")
			env := slices.DeleteFunc(testbin.OMPEnviron(home), func(pair string) bool { return strings.HasPrefix(pair, "PATH=") })
			env = append(env, "PATH="+bin+":/usr/local/bin:/usr/bin:/bin", ompTurnEnv+"="+printed, ompTurnDirEnv+"="+work,
				"LEGION_WORKSPACE="+filepath.Join(dir, "workspace"))

			got := g.start(shimwire.LauncherStart{ID: "start-3", Generation: generation, Argv: argv, Env: env, Files: files})
			if tc.refused {
				if got.OK || !strings.Contains(got.Error, launchRule) || !strings.Contains(got.Error, extension) {
					t.Fatalf("start result = %#v; want a refusal that names the rule %s and the extension %s", got, launchRule, extension)
				}
				if _, err := os.Lstat(gen); !errors.Is(err, os.ErrNotExist) {
					t.Errorf("the refused start left its generation's directory %s (%v); want no file written", gen, err)
				}
				if _, err := os.Lstat(printed); !errors.Is(err, os.ErrNotExist) {
					t.Errorf("Oh My Pi ran for the refused start: %s holds what it printed (%v)", printed, err)
				}
				if requests := fake.Requests(); len(requests) != 0 {
					t.Errorf("the model was asked %d times for the refused start, want none", len(requests))
				}
				if log := g.stderr.String(); !strings.Contains(log, launchRule) {
					t.Errorf("the launcher's log does not name the missing input %s:\n%s", launchRule, log)
				}
				return
			}
			if !got.OK {
				t.Fatalf("start result = %#v; the launcher's log:\n%s", got, g.stderr.String())
			}
			if !testwait.Holds(waitBound(t), testwait.Poll, func() bool { _, err := os.Stat(printed); return err == nil }) {
				t.Fatalf("Oh My Pi's turn wrote nothing to %s; the launcher's log:\n%s", printed, g.stderr.String())
			}
			body, err := os.ReadFile(printed)
			if err != nil {
				t.Fatal(err)
			}
			var fired []string
			for _, line := range strings.Split(string(body), "\n") {
				var frame testbin.OMPFrame
				if json.Unmarshal([]byte(line), &frame) != nil || frame.Type != "ttsr_triggered" {
					continue
				}
				for _, rule := range frame.Rules {
					fired = append(fired, rule.Name+" "+rule.Path)
				}
			}
			var want []string
			if tc.rule {
				want = []string{"github-api-budget " + filepath.Join(gen, filepath.FromSlash(launchRule))}
			}
			if !slices.Equal(fired, want) {
				t.Errorf("the rules that fired = %q, want %q; the launcher's log:\n%s", fired, want, g.stderr.String())
			}
			if calls, err := os.ReadFile(filepath.Join(bin, "gh-calls")); err != nil || string(calls) != "run watch 12345\n" {
				t.Errorf("the stub gh ran %q, %v; want the one call the model made, run watch 12345", calls, err)
			}
		})
	}
}
