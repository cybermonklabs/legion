package main

import (
	"encoding/json"
	"fmt"
	"os"
	"path/filepath"
	"regexp"
	"slices"
	"strconv"
	"strings"
	"testing"

	"github.com/rogpeppe/go-internal/testscript"
	"github.com/sjawhar/envoy/clitest"
	"github.com/sjawhar/envoy/envoyops/envoyopstest"
	"github.com/sjawhar/envoy/internal/cmdtest"
	"github.com/sjawhar/envoy/listenerclient/listenerclienttest"
)

// TestOpsScripts runs the c-envoy-ops scenarios of testdata/ops on the testhooks build. Beside
// envoy-exit and subst, a scenario has a fake broker that broker-start names in its environment;
// broker-refuse makes it refuse each trade, broker-require-session refuses a trade that names no
// session, and broker-trades none|only SESSION checks the sessions its trades named. A block that
// starts with "# tool: NAME" and runs to the next blank line holds the calls of that tool.
func TestOpsScripts(t *testing.T) {
	t.Parallel()
	commandScripts(t, "ops")
}

func commandScripts(t *testing.T, dir string) {
	t.Helper()
	scenarios, err := filepath.Glob(filepath.Join("testdata", dir, "*.txtar"))
	if err != nil || len(scenarios) == 0 {
		t.Fatalf("testdata/%s holds %d scenarios (%v): UNKNOWN", dir, len(scenarios), err)
	}
	clitest.Scripts(t, cmdtest.Build(t, "envoy", "testhooks"), testscript.Params{
		Dir: filepath.Join("testdata", dir),
		Setup: func(env *testscript.Env) error {
			env.Values[brokerKey{}] = listenerclienttest.NewBroker(t)
			return nil
		},
		Cmds: map[string]func(*testscript.TestScript, bool, []string){
			"envoy-exit":             envoyExit,
			"subst":                  subst,
			"broker-start":           brokerStart,
			"broker-refuse":          brokerRefuse,
			"broker-require-session": brokerRequireSession,
			"broker-trades":          brokerTrades,
		},
	})
}

func scriptBroker(ts *testscript.TestScript, neg bool, args []string, use string) *listenerclienttest.Broker {
	if neg || len(args) != 0 {
		ts.Fatalf("use %s", use)
	}
	return ts.Value(brokerKey{}).(*listenerclienttest.Broker)
}

func brokerStart(ts *testscript.TestScript, neg bool, args []string) {
	broker := scriptBroker(ts, neg, args, "broker-start")
	for _, name := range envoyopstest.BrokerVariables {
		ts.Setenv(name, broker.Lookup(name))
	}
}

func brokerRefuse(ts *testscript.TestScript, neg bool, args []string) {
	scriptBroker(ts, neg, args, "broker-refuse").Refuse(true)
}

func brokerRequireSession(ts *testscript.TestScript, neg bool, args []string) {
	scriptBroker(ts, neg, args, "broker-require-session").RequireSession(true)
}

type toolMap struct {
	Source      string            `json:"source"`
	OutOfBranch map[string]string `json:"out_of_branch"`
	Tools       []struct {
		Tool   string   `json:"tool"`
		Leaf   string   `json:"leaf"`
		Inputs []string `json:"inputs"`
	} `json:"tools"`
}

var toolTag = regexp.MustCompile(`^#\s*tool:\s*(\S+)\s*$`)

type toolRun struct{ file, where, call string }

func toolBlocks(t *testing.T, dir string) (map[string][]toolRun, map[string]bool) {
	t.Helper()
	files, err := filepath.Glob(filepath.Join(dir, "*.txtar"))
	if err != nil || len(files) == 0 {
		t.Fatalf("%s holds no scenario (%v): UNKNOWN", dir, err)
	}
	runs, expected := map[string][]toolRun{}, map[string]bool{}
	for _, file := range files {
		data, err := os.ReadFile(file)
		if err != nil {
			t.Fatal(err)
		}
		tool := ""
		for i, line := range strings.Split(string(data), "\n") {
			line = strings.TrimSpace(line)
			if strings.HasPrefix(line, "-- ") && strings.HasSuffix(line, " --") {
				break
			}
			if strings.HasPrefix(line, "fake-expect ") {
				expected[file] = true
			}
			if match := toolTag.FindStringSubmatch(line); match != nil {
				tool = match[1]
				continue
			}
			if line == "" {
				tool = ""
			}
			if call, ok := strings.CutPrefix(line, "envoy-exit 0 "); ok && tool != "" {
				runs[tool] = append(runs[tool], toolRun{file, file + ":" + strconv.Itoa(i+1), call})
			}
		}
	}
	return runs, expected
}

// TestEachToolOfTheMapHasAnOpsScenario is part (1) of c-envoy-ops: each tool of the spec's Design
// table "Envoy tool map" (testdata/ops/tools.json, read apart from the command tree), but the ones
// that another head runs, has a block "# tool: NAME" in testdata/ops whose calls run its leaf with
// each of its inputs, and the file of the block checks the requests with fake-expect.
func TestEachToolOfTheMapHasAnOpsScenario(t *testing.T) {
	var spec toolMap
	data, err := os.ReadFile(filepath.Join("testdata", "ops", "tools.json"))
	if err != nil {
		t.Fatal(err)
	}
	if err := json.Unmarshal(data, &spec); err != nil {
		t.Fatal(err)
	}
	runs, expected := toolBlocks(t, filepath.Join("testdata", "ops"))
	checked := 0
	for _, tool := range spec.Tools {
		if reason, out := spec.OutOfBranch[tool.Tool]; out {
			t.Logf("%s: not on this branch: %s", tool.Tool, reason)
			continue
		}
		checked++
		if problems := toolProblems(tool.Leaf, tool.Inputs, runs[tool.Tool], expected); len(problems) != 0 {
			t.Errorf("tool %s (envoy %s): %s", tool.Tool, tool.Leaf, strings.Join(problems, "; "))
		}
	}
	if checked == 0 {
		t.Fatalf("tools.json names no tool of this branch: UNKNOWN")
	}
	t.Logf("%d tools of the map checked, %d left to another head", checked, len(spec.OutOfBranch))
}

func toolProblems(leaf string, inputs []string, runs []toolRun, expected map[string]bool) []string {
	if len(runs) == 0 {
		return []string{"no scenario: no block \"# tool: NAME\" in testdata/ops runs it with exit 0"}
	}
	var problems []string
	var calls [][]string
	checks := false
	for _, run := range runs {
		rest, ok := strings.CutPrefix(run.call+" ", leaf+" ")
		if !ok {
			problems = append(problems, fmt.Sprintf("%s runs %q, not envoy %s", run.where, run.call, leaf))
			continue
		}
		calls = append(calls, strings.Fields(rest))
		checks = checks || expected[run.file]
	}
	for _, input := range inputs {
		form, _, _ := strings.Cut(input, " ")
		found := slices.ContainsFunc(calls, func(args []string) bool {
			if strings.HasPrefix(form, "--") {
				return slices.ContainsFunc(args, func(arg string) bool { return arg == form || strings.HasPrefix(arg, form+"=") })
			}
			return len(args) > 0 && !strings.HasPrefix(args[0], "-")
		})
		if !found {
			problems = append(problems, fmt.Sprintf("no call gives the input as %s", input))
		}
	}
	if !checks {
		problems = append(problems, "no file of its calls checks the requests with fake-expect")
	}
	return problems
}
