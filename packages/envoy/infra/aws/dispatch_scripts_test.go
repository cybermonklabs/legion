package aws_test

import (
	"encoding/json"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"testing"

	"github.com/stretchr/testify/require"

	"github.com/sjawhar/envoy/infra/internal/pulumitest"
	"github.com/sjawhar/envoy/testexec"
)

// renderedDispatch is what the oracle's aws:Dispatch registers, by logical name: every script these
// tests run is read from it, as the component renders it, never copied.
func renderedDispatch(t *testing.T) map[string]pulumitest.Registration {
	t.Helper()
	m := newDispatchMocks(t, "oracle/dispatch.values.json")
	c := dispatchArgsFromValues(t, "oracle/dispatch.values.json")
	require.NoError(t, runDispatch(t, m, c.args, true))
	return componentChildren(t, m)
}

// renderedContainer is one container of a task definition aws:Dispatch registers.
type renderedContainer struct {
	Name        string   `json:"name"`
	Image       string   `json:"image"`
	EntryPoint  []string `json:"entryPoint"`
	Command     []string `json:"command"`
	User        string   `json:"user"`
	Environment []struct {
		Name  string `json:"name"`
		Value string `json:"value"`
	} `json:"environment"`
}

// env is the container's environment as a map.
func (c renderedContainer) env() map[string]string {
	out := map[string]string{}
	for _, e := range c.Environment {
		out[e.Name] = e.Value
	}
	return out
}

// renderedContainerOf is the container named name of the task definition task registers.
func renderedContainerOf(t *testing.T, children map[string]pulumitest.Registration, task, name string) renderedContainer {
	t.Helper()
	r, ok := children[task]
	require.True(t, ok, "aws:Dispatch registers %s", task)
	var containers []renderedContainer
	require.NoError(t, json.Unmarshal([]byte(r.Inputs["containerDefinitions"].StringValue()), &containers))
	for _, c := range containers {
		if c.Name == name {
			return c
		}
	}
	t.Fatalf("%s has no container %s", task, name)
	return renderedContainer{}
}

// fakeAWS is a stand-in `aws` on PATH for a script the component runs on the operator's machine
// under /bin/bash -c: it appends each call's arguments to calls, one line a call, and answers ECS
// as the files of its directory say. describe-tasks prints exit_code; list-tasks prints
// running-<family> (0 when absent), or fails as a refused read when list-fails exists;
// describe-services prints desired, or fails when describe-fails exists; run-task prints a task
// ARN; update-service prints 1; get-log-events prints the census's report.
const fakeAWS = `#!/bin/sh
dir=$(dirname "$0")
printf '%s\n' "$*" >> "$dir/calls"
family=
previous=
for arg in "$@"; do
  if [ "$previous" = --family ]; then family=$arg; fi
  previous=$arg
done
case "$1 $2" in
"ecs run-task") echo arn:aws:ecs:us-west-2:000000000000:task/example/0123456789abcdef ;;
"ecs wait") ;;
"logs get-log-events") echo "census: 3 issues need a migration" ;;
"ecs describe-tasks") cat "$dir/exit_code" ;;
"ecs list-tasks")
  if [ -e "$dir/list-fails" ]; then echo "An error occurred (AccessDeniedException) when calling the ListTasks operation" >&2; exit 254; fi
  if [ -e "$dir/running-$family" ]; then cat "$dir/running-$family"; else echo 0; fi ;;
"ecs describe-services")
  if [ -e "$dir/describe-fails" ]; then echo "An error occurred (ClusterNotFoundException)" >&2; exit 254; fi
  cat "$dir/desired" ;;
"ecs update-service") echo 1 ;;
*) echo "fake aws: no answer for $*" >&2; exit 2 ;;
esac
`

// operatorRun runs script under /bin/bash -c, as the component's local.Command runs it, with a
// fake aws whose answer files files writes, and returns its exit code, its output and the aws
// calls it made.
func operatorRun(t *testing.T, script string, files map[string]string) (int, string, []string) {
	t.Helper()
	dir := t.TempDir()
	require.NoError(t, testexec.WriteFile(filepath.Join(dir, "aws"), []byte(fakeAWS), 0o755))
	for name, content := range files {
		require.NoError(t, os.WriteFile(filepath.Join(dir, name), []byte(content+"\n"), 0o600))
	}
	cmd := exec.Command("/bin/bash", "-c", script)
	cmd.Env = append(os.Environ(), "PATH="+dir+":"+os.Getenv("PATH"))
	out, err := cmd.CombinedOutput()
	code := 0
	if err != nil {
		exitErr, ok := err.(*exec.ExitError)
		require.True(t, ok, "run the script: %v", err)
		code = exitErr.ExitCode()
	}
	calls, err := os.ReadFile(filepath.Join(dir, "calls"))
	if !os.IsNotExist(err) {
		require.NoError(t, err)
	}
	return code, string(out), strings.Split(strings.TrimRight(string(calls), "\n"), "\n")
}

// callsTo are the calls whose first two arguments are service and operation.
func callsTo(calls []string, service, operation string) []string {
	var out []string
	for _, call := range calls {
		if strings.HasPrefix(call, service+" "+operation+" ") {
			out = append(out, call)
		}
	}
	return out
}

// The census's run (censusReportOnly, as the oracle sets it) passes a refusal, exit 1, only while
// no task of Dispatch's family runs: a planned stop. A refusal while Dispatch runs, or when the
// task list cannot be read, still fails the apply, and so does any other non-zero exit. Each run
// prints the census's report before it decides.
func TestTheCensusPassesItsRefusalOnlyWhileNoDispatchTaskRuns(t *testing.T) {
	children := renderedDispatch(t)
	script := children["dispatch-census"].Inputs["create"].StringValue()
	const family = "running-example-dispatch"
	for _, row := range []struct {
		name  string
		files map[string]string
		code  int
		said  string
	}{
		{"a refusal while no Dispatch task runs", map[string]string{"exit_code": "1", family: "0"}, 0,
			"dispatch-census exited 1 while no Dispatch task runs: this run reports it and passes"},
		{"a refusal while a Dispatch task runs", map[string]string{"exit_code": "1", family: "1"}, 1,
			"dispatch-census exited 1, which passes only while no Dispatch task runs"},
		{"a refusal when the task list cannot be read", map[string]string{"exit_code": "1", "list-fails": ""}, 1,
			"dispatch-census exited 1, which passes only while no Dispatch task runs"},
		{"an exit it does not pass", map[string]string{"exit_code": "2", family: "0"}, 1,
			"dispatch-census exited 2; container output: aws logs tail '/ecs/example-dispatch-census'"},
		{"a census that passes", map[string]string{"exit_code": "0", family: "1"}, 0, ""},
	} {
		t.Run(row.name, func(t *testing.T) {
			t.Parallel()
			code, out, calls := operatorRun(t, script, row.files)
			require.Equal(t, row.code, code, out)
			require.Contains(t, out, "census: 3 issues need a migration", "the report is printed before the census decides")
			if row.said != "" {
				require.Contains(t, out, row.said)
			}
			require.Len(t, callsTo(calls, "ecs", "run-task"), 1)
			lists := callsTo(calls, "ecs", "list-tasks")
			if row.files["exit_code"] == "1" {
				require.Len(t, lists, 1, "a refusal reads whether Dispatch runs")
				require.Contains(t, lists[0], "--family example-dispatch ")
			} else {
				require.Empty(t, lists, "only a refusal reads whether Dispatch runs")
			}
		})
	}
}

// The start command starts Dispatch with a new deployment only when someone scaled it to zero,
// and refuses while a restore or a backup task runs; it fails, starting nothing, when it cannot
// read the count (with aws's own exit code when aws refuses the read, under set -e).
func TestTheStartCommandStartsOnlyAStoppedDispatchWithNothingHoldingIt(t *testing.T) {
	children := renderedDispatch(t)
	script := children["dispatch-start-if-stopped"].Inputs["create"].StringValue()
	for _, row := range []struct {
		name    string
		files   map[string]string
		code    int
		said    string
		started bool
	}{
		{"a running Dispatch", map[string]string{"desired": "1"}, 0, "Dispatch runs 1 task(s): nothing to start", false},
		{"a stopped Dispatch", map[string]string{"desired": "0"}, 0, "Dispatch was stopped: started it with a new deployment", true},
		{"a stopped Dispatch while a restore runs", map[string]string{"desired": "0", "running-example-dispatch-restore": "1"}, 1,
			"refusing to start Dispatch: 1 example-dispatch-restore task(s) still run", false},
		{"a stopped Dispatch while a backup runs", map[string]string{"desired": "0", "running-example-dispatch-backup": "2"}, 1,
			"refusing to start Dispatch: 2 example-dispatch-backup task(s) still run", false},
		{"a count it cannot read", map[string]string{"desired": "None"}, 1, "cannot read the desired count of dispatch-service: None", false},
		{"a refused read of the count", map[string]string{"describe-fails": ""}, 254, "ClusterNotFoundException", false},
	} {
		t.Run(row.name, func(t *testing.T) {
			t.Parallel()
			code, out, calls := operatorRun(t, script, row.files)
			require.Equal(t, row.code, code, out)
			require.Contains(t, out, row.said)
			updates := callsTo(calls, "ecs", "update-service")
			if !row.started {
				require.Empty(t, updates, "nothing is started")
				return
			}
			require.Len(t, updates, 1)
			require.Contains(t, updates[0], "--service dispatch-service --desired-count 1 --force-new-deployment")
			require.Len(t, callsTo(calls, "ecs", "list-tasks"), 2, "both holding families are read first")
		})
	}
}
