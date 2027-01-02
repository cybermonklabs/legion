package aws_test

import (
	"encoding/json"
	"fmt"
	"net"
	"net/http"
	"net/http/httptest"
	"os"
	"os/exec"
	"path/filepath"
	"slices"
	"strconv"
	"strings"
	"syscall"
	"sync/atomic"
	"testing"

	"github.com/stretchr/testify/require"

	envoyaws "github.com/sjawhar/envoy/infra/aws"
	"github.com/sjawhar/envoy/infra/internal/pulumitest"
	"github.com/sjawhar/envoy/internal/cmdtest"
	"github.com/sjawhar/envoy/internal/testwait"
	"github.com/sjawhar/envoy/testexec"
)

func renderedDispatch(t *testing.T) map[string]pulumitest.Registration {
	t.Helper()
	m := newDispatchMocks(t, "oracle/dispatch.values.json")
	args := dispatchArgsFromValues(t, "oracle/dispatch.values.json")
	require.NoError(t, runDispatch(t, m, args, true))
	return componentChildren(t, m)
}

type renderedContainer struct {
	Name        string   `json:"name"`
	Image       string   `json:"image"`
	EntryPoint  []string `json:"entryPoint"`
	Command     []string `json:"command"`
	User        string   `json:"user"`
	HealthCheck struct {
		Command []string `json:"command"`
	} `json:"healthCheck"`
	Environment []struct {
		Name  string `json:"name"`
		Value string `json:"value"`
	} `json:"environment"`
	Secrets []struct {
		Name      string `json:"name"`
		ValueFrom string `json:"valueFrom"`
	} `json:"secrets"`
}

func (c renderedContainer) env() map[string]string {
	out := map[string]string{}
	for _, e := range c.Environment {
		out[e.Name] = e.Value
	}
	return out
}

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
"ecs list-tasks")
  if [ -e "$dir/running-$family" ]; then cat "$dir/running-$family"; else echo 0; fi ;;
"ecs describe-services")
  if [ -e "$dir/describe-fails" ]; then echo "An error occurred (ClusterNotFoundException)" >&2; exit 254; fi
  cat "$dir/desired" ;;
"ecs update-service") echo 1 ;;
"ecs run-task") echo arn:aws:ecs:us-west-2:000000000000:task/example/one ;;
"ecs describe-tasks")
  [ "$6" = arn:aws:ecs:us-west-2:000000000000:task/example/one ] || exit 2
  rounds=$(cat "$dir/rounds-still-running")
  if [ "$rounds" -gt 0 ]; then
    echo $((rounds - 1)) > "$dir/rounds-still-running"
    printf 'RUNNING\tNone\n'
  else
    printf 'STOPPED\t0\n'
  fi ;;
*) echo "fake aws: no answer for $*" >&2; exit 2 ;;
esac
`

func operatorRun(t *testing.T, script string, files map[string]string) (int, string, []string) {
	t.Helper()
	dir := t.TempDir()
	require.NoError(t, testexec.WriteFile(filepath.Join(dir, "aws"), []byte(fakeAWS), 0o755))
	clock := filepath.Join(dir, "clock")
	require.NoError(t, os.WriteFile(clock, []byte("sleep() { SECONDS=$((SECONDS + 600)); }\n"), 0o600))
	for name, content := range files {
		require.NoError(t, os.WriteFile(filepath.Join(dir, name), []byte(content+"\n"), 0o600))
	}
	cmd := exec.CommandContext(testwait.Context(t), "/bin/bash", "-c", script)
	cmd.Env = append(os.Environ(), "PATH="+dir+":"+os.Getenv("PATH"), "BASH_ENV="+clock)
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

func callsTo(calls []string, service, operation string) []string {
	var out []string
	for _, call := range calls {
		if strings.HasPrefix(call, service+" "+operation+" ") {
			out = append(out, call)
		}
	}
	return out
}

func TestATaskOverTheWholeDatabaseHasThirtyMinutes(t *testing.T) {
	children := renderedDispatch(t)
	for _, command := range []string{"dispatch-database-bootstrap", "dispatch-backup-first-run"} {
		registered, ok := children[command]
		require.True(t, ok, "aws:Dispatch registers %s", command)
		timeouts := registered.RPC.GetCustomTimeouts()
		require.Equal(t, "40m", timeouts.GetCreate(), command)
		require.Equal(t, "40m", timeouts.GetUpdate(), command)
		for _, row := range []struct {
			name, rounds string
			code         int
			said         string
		}{
			{"a task that ends in its third ten minutes", "2", 0, "the task is still running after 20 minutes; waiting again"},
			{"a task that outlasts thirty minutes", "3", 1, "did not stop within 30 minutes"},
		} {
			t.Run(command+", "+row.name, func(t *testing.T) {
				t.Parallel()
				code, out, calls := operatorRun(t, registered.Inputs["create"].StringValue(), map[string]string{"rounds-still-running": row.rounds})
				require.Equal(t, row.code, code, out)
				require.Contains(t, out, row.said)
				require.Len(t, callsTo(calls, "ecs", "run-task"), 1)
				require.Len(t, callsTo(calls, "ecs", "describe-tasks"), 3)
			})
		}
	}
}

func TestTheDatabaseClientTasksWaitForTheCredentialsTheyRead(t *testing.T) {
	t.Parallel()
	children := renderedDispatch(t)
	for _, task := range []string{"dispatch-backup-task", "dispatch-restore-task"} {
		requireWaitsFor(t, children, task, "dispatch-database-credentials-value")
	}
}

func TestTheStartCommandStartsOnlyAStoppedDispatchWithNothingHoldingIt(t *testing.T) {
	children := renderedDispatch(t)
	start, ok := children["dispatch-start-if-stopped"]
	require.True(t, ok, "aws:Dispatch registers its start-if-stopped command")
	script := start.Inputs["create"].StringValue()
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

func TestDispatchGetsItsMachineIDOnlyWithItsOwnReplyInbox(t *testing.T) {
	t.Parallel()
	for _, name := range []string{"dispatch", "example-dispatch"} {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			env := func(on bool) map[string]string {
				m := newDispatchMocks(t, "oracle/dispatch.values.json")
				args := dispatchArgsFromValues(t, "oracle/dispatch.values.json")
				args.OwnReplyInbox = on
				require.NoError(t, runDispatchNamed(t, name, m, args, true))
				return renderedContainerOf(t, componentChildrenNamed(t, name, m), name+"-task", name).env()
			}
			require.NotContains(t, env(false), "ENVOY_MACHINE_ID")
			require.Equal(t, name, env(true)["ENVOY_MACHINE_ID"], "the component runs as the machine of its own name")
		})
	}
}

func TestDispatchGetsTheSecondSetOfNATSServersOnlyWithItsInput(t *testing.T) {
	t.Parallel()
	env := func(urls ...string) map[string]string {
		m := newDispatchMocks(t, "oracle/dispatch.values.json")
		args := dispatchArgsFromValues(t, "oracle/dispatch.values.json")
		args.NativeNatsUrls = urls
		require.NoError(t, runDispatchNamed(t, "dispatch", m, args, true))
		return renderedContainerOf(t, componentChildrenNamed(t, "dispatch", m), "dispatch-task", "dispatch").env()
	}
	require.NotContains(t, env(), "DISPATCH_NATIVE_NATS_URLS")
	require.Equal(t, "nats://one.example:4222,nats://two.example:4222",
		env("nats://one.example:4222", "nats://two.example:4222")["DISPATCH_NATIVE_NATS_URLS"])

	args := dispatchArgsFromValues(t, "oracle/dispatch.values.json")
	args.NativeNatsUrls = []string{"nats://localhost:4222"}
	err := envoyaws.ResolveDispatch("dispatch", args)
	requireInputError(t, err, "nativeNatsUrls")
	require.ErrorContains(t, err, "nativeNatsUrls[0] names a local NATS server")
}

func TestDispatchRefusesANameNoMachineIDTakesOnlyWithItsOwnReplyInbox(t *testing.T) {
	t.Parallel()
	args := dispatchArgsFromValues(t, "oracle/dispatch.values.json")
	owning := dispatchArgsFromValues(t, "oracle/dispatch.values.json")
	owning.OwnReplyInbox = true
	require.NoError(t, envoyaws.ResolveDispatch("dispatch", owning), "control: the oracle's name is taken")
	for _, row := range []struct{ name, refusal string }{
		{"", "is empty: with ownReplyInbox"},
		{"dispatch one", "holds a wildcard, a space or a control character: with ownReplyInbox"},
		{"dispatch*", "holds a wildcard, a space or a control character: with ownReplyInbox"},
		{"dispatch>", "holds a wildcard, a space or a control character: with ownReplyInbox"},
		{"dispatch\tone", "holds a wildcard, a space or a control character: with ownReplyInbox"},
		{"dispatch\x00", "holds a wildcard, a space or a control character: with ownReplyInbox"},
		{`dispatch"1`, "holds a double quote, a character that does not print"},
		{"dispatch\u200b1", "holds a double quote, a character that does not print"},
		{"dispatch%2e1", "holds '%'"},
		{"ci-repairs", "makes the durable name listener-ci-repairs, which the CI repair reader owns: with ownReplyInbox"},
	} {
		t.Run(strconv.Quote(row.name), func(t *testing.T) {
			err := envoyaws.ResolveDispatch(row.name, owning)
			requireInputError(t, err, "name")
			require.ErrorContains(t, err, "name "+strconv.Quote(row.name)+" "+row.refusal)
			require.NoError(t, envoyaws.ResolveDispatch(row.name, args), "%q with no machine id to give", row.name)
		})
	}
	err := envoyaws.ResolveDispatch(strings.Repeat("a", 250), owning)
	requireInputError(t, err, "name")
	require.ErrorContains(t, err, "makes the durable name listener-<id> 259 bytes long")
}

func serversContainer(t *testing.T, standIn string, override ...string) (*exec.Cmd, func() []string) {
	t.Helper()
	container := renderedContainerOf(t, renderedDispatch(t), "dispatch-task", "dispatch")
	dir := t.TempDir()
	path, calls := filepath.Join(dir, "envoy-dispatch"), filepath.Join(dir, "calls")
	require.NoError(t, testexec.WriteFile(path, []byte("#!/bin/sh\nprintf '%s %s\\n' \"$$\" \"$*\" >>\"$CALLS\"\n"+standIn), 0o755))
	if override == nil {
		override = container.Command
	}
	var argv []string
	for _, arg := range append(container.EntryPoint, override...) {
		argv = append(argv, strings.ReplaceAll(arg, "/usr/local/bin/envoy-dispatch", path))
	}
	cmd := exec.Command(argv[0], argv[1:]...)
	cmd.Env = append(os.Environ(), "CALLS="+calls)
	return cmd, func() []string {
		recorded, err := os.ReadFile(calls)
		require.NoError(t, err)
		var got []string
		for line := range strings.Lines(string(recorded)) {
			pid, args, _ := strings.Cut(strings.TrimSuffix(line, "\n"), " ")
			got = append(got, args)
			if args == "" {
				require.Equal(t, strconv.Itoa(cmd.Process.Pid), pid, "the server takes the shell's process, so ECS's signal reaches it")
			}
		}
		return got
	}
}

func TestTheServersContainerRunsTheStepFirst(t *testing.T) {
	t.Parallel()
	for _, row := range []struct {
		name     string
		step     int
		override []string
		calls    []string
	}{
		{"a step that passes", 0, nil, []string{"migrate", ""}},
		{"a step that fails", 3, nil, []string{"migrate"}},
		{"a command in place of the server", 0, []string{"config", "check"}, []string{"config check"}},
	} {
		t.Run(row.name, func(t *testing.T) {
			t.Parallel()
			cmd, calls := serversContainer(t, fmt.Sprintf("[ \"$*\" != migrate ] || exit %d\n", row.step), row.override...)
			out, _ := cmd.CombinedOutput()
			require.Equal(t, row.step, cmd.ProcessState.ExitCode(), "the container ends with the step's status: %s", out)
			require.Equal(t, row.calls, calls())
		})
	}
}

func TestAStopDuringTheStepEndsTheStepAndStartsNoServer(t *testing.T) {
	t.Parallel()
	cmd, calls := serversContainer(t, `[ "$*" = migrate ] || exit 0
trap 'sleep 0.2; echo "$$ the step ended" >>"$CALLS"; exit 1' TERM
echo held
n=0
while [ "$((n += 1))" -lt 200 ]; do sleep 0.02; done
echo "$$ the step ran on" >>"$CALLS"
`)
	container := cmdtest.Start(t, "the server's container", cmd)
	container.WaitForOutput(t, "held")
	container.Terminate(t)
	container.WaitExit(t, "SIGTERM during the step")
	require.Equal(t, []string{"migrate", "the step ended"}, calls())
	require.Equal(t, 143, cmd.ProcessState.ExitCode())
}

func TestAStopAtAnyCommandOfTheStartStartsNoServer(t *testing.T) {
	t.Parallel()
	stopAt := func(t *testing.T, command int) (sent, stopped bool, calls []string) {
		cmd, recorded := serversContainer(t, "")
		dir := t.TempDir()
		hook := filepath.Join(dir, "hook")
		require.NoError(t, testexec.WriteFile(hook, []byte(`#!/bin/sh
[ "$PPID" = "$1" ] || exit 0
: >>"$CALLS"
echo >>"$0.commands"
[ "$(wc -l <"$0.commands")" -eq "$STOP_AT" ] || exit 0
kill -TERM "$1"
echo >"$0.sent"
`), 0o755))
		cmd.Args = slices.Insert(cmd.Args, 1, "-x")
		cmd.Env = append(cmd.Env, "STOP_AT="+strconv.Itoa(command), "PS4=$("+hook+" $$)+ ")
		out, _ := cmd.CombinedOutput()
		t.Logf("a stop at command %d: %s", command, out)
		_, err := os.Stat(hook + ".sent")
		status := cmd.ProcessState.Sys().(syscall.WaitStatus)
		return err == nil, status.ExitStatus() == 143 || status.Signaled() && status.Signal() == syscall.SIGTERM, recorded()
	}
	const most = 30
	for command := 1; command < most; command++ {
		sent, stopped, calls := stopAt(t, command)
		if !sent {
			require.Greater(t, command, 8, "the shell names each command that it runs to the hook")
			require.Equal(t, []string{"migrate", ""}, calls, "no stop came, so the server starts")
			return
		}
		require.NotContains(t, calls, "", "a stop at command %d starts no server", command)
		require.True(t, stopped, "a stop at command %d ends the start", command)
	}
	t.Fatalf("the start runs more than %d commands", most)
}

func TestTheServersHealthCommandAsksForLifeOnceTheServerServed(t *testing.T) {
	t.Parallel()
	command := renderedContainerOf(t, renderedDispatch(t), "dispatch-task", "dispatch").HealthCheck.Command
	require.Len(t, command, 2)
	require.Equal(t, "CMD-SHELL", command[0])
	type health struct{ livez, readyz int }
	var answer atomic.Pointer[health]
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		now := answer.Load()
		switch {
		case now == nil:
			panic(http.ErrAbortHandler)
		case r.URL.Path == "/livez":
			w.WriteHeader(now.livez)
		case r.URL.Path == "/readyz":
			w.WriteHeader(now.readyz)
		default:
			w.WriteHeader(http.StatusNotFound)
		}
	}))
	t.Cleanup(server.Close)
	host, port, err := net.SplitHostPort(server.Listener.Addr().String())
	require.NoError(t, err)
	dir := t.TempDir()
	require.NoError(t, testexec.WriteFile(filepath.Join(dir, "hostname"), []byte("#!/bin/sh\necho "+host+" 192.0.2.1\n"), 0o755))
	script := strings.NewReplacer(":8766", ":"+port, "/tmp/has-served", filepath.Join(dir, "has-served")).Replace(command[1])
	for _, step := range []struct {
		what   string
		answer *health
		passes bool
	}{
		{"a server whose step still runs", nil, false},
		{"one that waits for its database", &health{http.StatusNoContent, http.StatusServiceUnavailable}, false},
		{"one that serves", &health{http.StatusNoContent, http.StatusOK}, true},
		{"one that served and lost its database", &health{http.StatusNoContent, http.StatusServiceUnavailable}, true},
		{"one that answers nothing", nil, false},
	} {
		answer.Store(step.answer)
		check := exec.CommandContext(t.Context(), "/bin/sh", "-c", script)
		check.Env = []string{"PATH=" + dir + ":" + os.Getenv("PATH")}
		output, err := check.CombinedOutput()
		require.Equal(t, step.passes, err == nil, "%s: %v %s", step.what, err, output)
	}
}
