package main

import (
	"fmt"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"testing"
)

// A legion command's program holds what its own runner reaches. The runner a command builder
// makes from a function value it is handed (a declare function that returns the action, or a
// function that returns that declare function) is that command's own, and a sibling whose runner
// calls an action of the same type does not reach it. A PreRunE hook is its command's own too.
// Building the command tree runs none of them, even where the startup calls a hook of the actions'
// type. Two commands whose runners one factory makes (claimRequest("stop"), claimRequest("close"))
// run the same functions, so only the calls that built each runner (built_by) tell them apart.
func TestReachPlacementCommandActions(t *testing.T) {
	legion := `package main

import (
	"github.com/sjawhar/legion/daemon/internal/clicmd"
	"github.com/spf13/cobra"
)

type call struct{ cmd *cobra.Command }

func newCall(cmd *cobra.Command) *call { return &call{cmd: cmd} }

func claimsCommand(sub string, declare func(c *call) clicmd.Action) *cobra.Command {
	cmd := &cobra.Command{Use: sub}
	cmd.RunE = clicmd.Runs(declare(newCall(cmd)))
	return cmd
}

func claimsList(c *call) clicmd.Action {
	return func(args []string) int {
		listOnly()
		return 0
	}
}

func claimsSpawn(c *call) clicmd.Action {
	return func(args []string) int {
		spawnOnly()
		return 0
	}
}

func claimRequest(name string) func(c *call) clicmd.Action {
	return func(c *call) clicmd.Action {
		return func(args []string) int {
			requestOnly(name)
			return 0
		}
	}
}

func listOnly()           {}
func spawnOnly()          {}
func requestOnly(string)  {}
func checkOnly()          {}
func preOnly()            {}
func audit([]string) int  { return 0 }
func check([]string) int  { checkOnly(); return 0 }

var hooks = []clicmd.Action{audit}

func root() *cobra.Command {
	return clicmd.Group(&cobra.Command{Use: "legion"},
		clicmd.Group(&cobra.Command{Use: "claims"},
			claimsCommand("list", claimsList),
			claimsCommand("spawn", claimsSpawn),
			claimsCommand("stop", claimRequest("stop")),
			claimsCommand("close", claimRequest("close")),
		),
		&cobra.Command{Use: "check", RunE: clicmd.Runs(check), PreRunE: func(*cobra.Command, []string) error {
			preOnly()
			return nil
		}},
	)
}

func main() {
	for _, hook := range hooks {
		hook(nil)
	}
	_ = root().Execute()
}
`
	cobraDir := t.TempDir()
	for name, text := range map[string]string{
		"go.mod": "module github.com/spf13/cobra\n\ngo 1.27.3\n",
		"cobra.go": `package cobra

type Command struct {
	Use     string
	Run     func(*Command, []string)
	RunE    func(*Command, []string) error
	PreRunE func(*Command, []string) error
	Args    func(*Command, []string) error
}

func (c *Command) AddCommand(...*Command) {}
func (c *Command) UsageString() string  { return "" }
func (c *Command) Execute() error       { return nil }
`,
	} {
		if err := os.WriteFile(filepath.Join(cobraDir, name), []byte(text), 0o644); err != nil {
			t.Fatal(err)
		}
	}
	p := reachPlace(t, map[string]string{
		".github/workflows/release.yaml": `name: release
on:
  push:
    tags: ['v*']
jobs:
  build:
    runs-on: ubuntu-latest
    permissions:
      contents: write
    steps:
      - uses: actions/checkout@v5
      - run: go build ./cmd/legion
        working-directory: packages/daemon
`,
		"packages/daemon/go.mod": "module github.com/sjawhar/legion/daemon\n\ngo 1.27.3\n\nrequire github.com/spf13/cobra v0.0.0\nreplace github.com/spf13/cobra => " + cobraDir + "\n",
		"packages/daemon/internal/clicmd/clicmd.go": `package clicmd

import (
	"fmt"
	"os"

	"github.com/spf13/cobra"
)

type Action func(args []string) int

func Runs(do Action) func(*cobra.Command, []string) error {
	return func(_ *cobra.Command, args []string) error {
		if code := do(args); code != 0 {
			return fmt.Errorf("exit %d", code)
		}
		return nil
	}
}

func Group(cmd *cobra.Command, children ...*cobra.Command) *cobra.Command {
	cmd.RunE = func(cmd *cobra.Command, _ []string) error {
		_, _ = fmt.Fprint(os.Stderr, cmd.UsageString())
		return nil
	}
	cmd.AddCommand(children...)
	return cmd
}
`,
		"packages/daemon/cmd/legion/main.go": legion,
	})
	const cli = "github.com/sjawhar/legion/daemon/cmd/legion"
	const list, spawn, stop, closeP, checkP = "prog:legion claims list", "prog:legion claims spawn", "prog:legion claims stop", "prog:legion claims close", "prog:legion check"
	for _, test := range []struct {
		name, symbol string
		want         []string
	}{
		{"declared_action", cli + ".listOnly", []string{list}},
		{"declared_action_sibling", cli + ".spawnOnly", []string{spawn}},
		{"action_of_returned_declare", cli + ".requestOnly", []string{closeP, stop}},
		{"action_handed_directly", cli + ".checkOnly", []string{checkP}},
		{"pre_run_hook", cli + ".preOnly", []string{checkP}},
		{"startup_hook", cli + ".audit", []string{checkP, closeP, list, spawn, stop}},
		{"declare_runs_while_building", cli + ".claimsList", []string{checkP, closeP, list, spawn, stop}},
	} {
		t.Run(test.name, func(t *testing.T) { reachWantPlaced(t, p, test.symbol, test.want...) })
	}
	t.Run("built_by", func(t *testing.T) {
		lineOf := func(code string) string {
			return fmt.Sprintf("packages/daemon/cmd/legion/main.go:%d", strings.Count(legion[:strings.Index(legion, code)], "\n")+1)
		}
		stopAt, closeAt := lineOf(`claimsCommand("stop"`), lineOf(`claimsCommand("close"`)
		for _, want := range []struct {
			program     string
			has, hasNot []string
		}{
			{stop, []string{stopAt}, []string{closeAt}},
			{closeP, []string{closeAt}, []string{stopAt}},
			{list, nil, []string{stopAt, closeAt}},
		} {
			program := p.program(want.program)
			if program == nil {
				t.Fatalf("no program %s", want.program)
			}
			for _, at := range want.has {
				if !slices.Contains(program.BuiltBy, at) {
					t.Errorf("%s built_by %q, want it to hold %s", want.program, program.BuiltBy, at)
				}
			}
			for _, at := range want.hasNot {
				if slices.Contains(program.BuiltBy, at) {
					t.Errorf("%s built_by %q holds %s", want.program, program.BuiltBy, at)
				}
			}
		}
	})
}
