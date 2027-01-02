//go:build e2e

package daemon

import (
	"encoding/json"
	"fmt"
	"slices"
	"strconv"
	"strings"
	"testing"
	"time"

	"github.com/sjawhar/legion/daemon/internal/runtime"
	"github.com/sjawhar/legion/daemon/internal/testwait"
)

const (
	workspaceIndexReadOnly   = "index-read-only"
	workspaceIndexBuild      = "index-build"
	workspaceIndexIncomplete = "index-incomplete"
	workspaceIndexUnreadable = "index-unreadable"
	workspaceIndexSymbol     = "WorkspaceProofSymbol"
	workspaceIndexJoiner     = "/etc/legion-workspace-proof/codegraph-joiner.sh"
	workspaceIndexEvidence   = ".codegraph/workspace-index-proof"
)

var workspaceIndexControls = []string{workspaceIndexBuild, workspaceIndexIncomplete, workspaceIndexUnreadable}

func workspaceIndexModelFiles(worktree string, installedLauncher string) []kindPodModelFile {
	return []kindPodModelFile{
		{name: "codegraph-proof", mountPath: "/opt/codegraph/bin/codegraph", contents: "#!/bin/sh\nworktree=" + shellQuote(worktree) + "\n" + workspaceIndexWrapperScript},
		{name: "codegraph-original", mountPath: "/opt/codegraph/bin/codegraph-workspace-proof-real", contents: installedLauncher},
		{name: "codegraph-joiner.sh", mountPath: workspaceIndexJoiner, contents: workspaceIndexJoinerScript},
	}
}

const workspaceIndexWrapperScript = `set -eu
real=/opt/codegraph/bin/codegraph-workspace-proof-real
cwd=$(pwd -P)
[ "$cwd" = "$worktree" ] || exec "$real" "$@"
proof=` + workspaceIndexEvidence + `
mkdir -p "$proof"
action=
for arg do
    case "$arg" in --color|--no-color|--color=*|--) continue ;; esac
    action=$arg
    break
done
caller=${LEGION_WORKSPACE_INDEX_ARM:-unmarked}
case "${CODEGRAPH_BUILD_CHILD_FILE:-}" in
    */.codegraph/legion-warm.child) caller=warm-up ;;
esac
lease=absent
if [ -e .codegraph/legion-warm.lock ] || [ -L .codegraph/legion-warm.lock ]; then lease=held; fi
printf '%s\t%s\t%s\t%s\t%s\n' "$caller" "$action" "$lease" "$$" "$*" >>"$proof/calls.tsv"

case "$caller:$action" in
    warm-up:init|warm-up:index)
        if [ ! -f "$proof/release" ]; then
            parent=$(awk '/^PPid:/ {print $2}' "/proc/$$/status")
            /opt/codegraph/node -e 'const a = require("node:fs").readFileSync("/proc/" + process.argv[1] + "/cmdline", "utf8").split("\0"); process.stdout.write(a[1] === "worker-shim" && a.includes("--warm-codegraph") ? "worker-shim\n" : "other\n");' \
                "$parent" >"$proof/warm.parent"
            printf '%s\t%s\n' "$action" "$$" >"$proof/warm.paused"
            ticks=0
            until [ -f "$proof/release" ]; do
                ticks=$((ticks+1))
                [ "$ticks" -lt 2400 ] || { echo 'Timed out waiting to start the installed CodeGraph build' >&2; exit 70; }
                sleep 0.25
            done
            printf '%s\n' "$action" >"$proof/warm.delegated"
            rc=0
            "$real" "$@" >"$proof/warm.stdout" 2>"$proof/warm.stderr" || rc=$?
            if [ -s "$CODEGRAPH_BUILD_CHILD_FILE" ]; then
                cp -p "$CODEGRAPH_BUILD_CHILD_FILE" "$proof/warm.child"
            fi
            printf '%s\n' "$rc" >"$proof/warm.exit"
            cat "$proof/warm.stdout"
            cat "$proof/warm.stderr" >&2
            exit "$rc"
        fi
        ;;
    index-unreadable:status)
        "$real" "$@" >"$proof/$caller/status.upstream"
        printf '%s\n' 'workspace proof: damaged CodeGraph status response'
        exit 0
        ;;
esac
exec "$real" "$@"
`

const workspaceIndexJoinerScript = `#!/bin/sh
set -eu
arm_name=$1
proof=` + workspaceIndexEvidence + `
arm=$proof/$arm_name
lease=.codegraph/legion-warm.lock
node=/opt/codegraph/node
changed=
mkdir "$arm"
set_index_state() {
    "$node" --disable-warning=ExperimentalWarning -e '
        const { DatabaseSync } = require("node:sqlite");
        const db = new DatabaseSync(".codegraph/codegraph.db");
        const change = db.prepare("UPDATE project_metadata SET value = ? WHERE key = ? AND value = ?")
          .run(process.argv[2], "index_state", process.argv[1]);
        if (change.changes !== 1) throw new Error("Expected CodeGraph index_state " + process.argv[1]);
        db.close();
    ' "$1" "$2"
}
finish() {
    rc=$?
    if [ -n "$changed" ]; then
        set_index_state partial complete >"$arm/restore.stdout" 2>"$arm/restore.stderr" || rc=1
    fi
    printf '%s\n' "$rc" >"$arm/done"
    exit "$rc"
}
trap finish 0
observed=
if [ ! -f "$proof/release" ]; then
    cp -p "$lease" "$arm/lease-observed"
    observed=1
fi
ticks=0
while [ -e "$lease" ] || [ -L "$lease" ]; do
    if [ -n "$observed" ] && [ "$ticks" -eq 0 ]; then
        : >"$arm/waiting"
    fi
    ticks=$((ticks+1))
    [ "$ticks" -lt 720 ] || { echo 'The CodeGraph warm-up lease did not go away' >&2; exit 70; }
    sleep 0.25
done
pwd -P >"$arm/worktree"

call() {
    name=$1
    shift
    rc=0
    env LEGION_WORKSPACE_INDEX_ARM="$arm_name" "$@" >"$arm/$name.stdout" 2>"$arm/$name.stderr" || rc=$?
    printf '%s\n' "$rc" >"$arm/$name.exit"
}
case "$arm_name" in
    index-build)
        call build env CODEGRAPH_BUILD_CHILD_FILE="$PWD/$arm/build.child" codegraph index
        ;;
    index-incomplete)
        set_index_state complete partial >"$arm/fault.stdout" 2>"$arm/fault.stderr"
        changed=1
        call status codegraph status --json
        ;;
    index-read-only|index-unreadable)
        call status codegraph status --json
        if [ "$arm_name" = index-read-only ] && [ "$(cat "$arm/status.exit")" = 0 ] &&
            "$node" -e 'const s = JSON.parse(require("node:fs").readFileSync(process.argv[1], "utf8")); process.exit(s.initialized === true && s.index?.state === "complete" ? 0 : 1);' "$arm/status.stdout"; then
            call query codegraph query ` + workspaceIndexSymbol + ` --kind function --limit 1
        fi
        ;;
    *) echo "Unknown workspace index proof arm: $arm_name" >&2; exit 2 ;;
esac
`

func workspaceIndexJoiningCommand(fault string) string {
	if fault == "" {
		fault = workspaceIndexReadOnly
	}
	return "/bin/sh " + workspaceIndexJoiner + " " + shellQuote(fault)
}

func workspaceIndexExec(kubectl func(...string) (string, error), namespace, pod, worktree, script string, args ...string) (string, error) {
	command := []string{"-n", namespace, "exec", pod, "-c", runtime.IssuePodContainer, "--", "/bin/sh", "-ec", `cd -- "$1"; shift
` + script, "workspace-index-proof", worktree}
	return kubectl(append(command, args...)...)
}

func workspaceIndexFiles(exec func(string, ...string) (string, error), paths ...string) (map[string]string, error) {
	out, err := exec(`/opt/codegraph/node -e '
const fs = require("node:fs");
const files = {};
for (const path of process.argv.slice(1)) {
    try { files[path] = fs.readFileSync(path, "utf8"); }
    catch (err) { if (err.code !== "ENOENT") throw err; }
}
process.stdout.write(JSON.stringify(files));
' "$@"`, paths...)
	if err != nil {
		return nil, fmt.Errorf("read workspace index proof files: %w: %s", err, out)
	}
	var files map[string]string
	if err := json.Unmarshal([]byte(out), &files); err != nil {
		return nil, fmt.Errorf("decode workspace index proof files: %w: %s", err, out)
	}
	return files, nil
}

const (
	workspaceIndexWarmLease = ".codegraph/legion-warm.lock"
	workspaceIndexWarmBuild = ".codegraph/legion-warm.build"
)

func workspaceIndexAwaitHeld(t *testing.T, kubectl func(...string) (string, error), namespace, pod, worktree, slot string, generation uint64) {
	t.Helper()
	exec := func(script string, args ...string) (string, error) {
		return workspaceIndexExec(kubectl, namespace, pod, worktree, script, args...)
	}
	var files map[string]string
	var readErr error
	var build struct {
		Run        string    `json:"run"`
		PID        int       `json:"pid"`
		Subcommand string    `json:"subcommand"`
		Started    time.Time `json:"started"`
		Outcome    string    `json:"outcome"`
	}
	if !testwait.Holds(time.Minute, 300*time.Millisecond, func() bool {
		files, readErr = workspaceIndexFiles(exec, workspaceIndexWarmLease, workspaceIndexWarmBuild, workspaceIndexEvidence+"/warm.paused",
			workspaceIndexEvidence+"/warm.parent", workspaceIndexEvidence+"/calls.tsv")
		return readErr == nil && json.Unmarshal([]byte(files[workspaceIndexWarmBuild]), &build) == nil && build.PID > 0 &&
			strings.TrimSpace(files[workspaceIndexEvidence+"/warm.paused"]) == fmt.Sprintf("%s\t%d", build.Subcommand, build.PID)
	}) {
		t.Fatalf("first warm-up never paused with a named lease and build process in %s:%s: %v, %q", pod, worktree, readErr, files)
	}
	lease := strings.Fields(files[workspaceIndexWarmLease])
	trace := fmt.Sprintf("warm-up\t%s\theld\t%d\t%s", build.Subcommand, build.PID, build.Subcommand)
	if !slices.Contains(strings.Split(files[workspaceIndexEvidence+"/calls.tsv"], "\n"), trace) ||
		build.Outcome != "running" || build.Started.IsZero() || (build.Subcommand != "init" && build.Subcommand != "index") {
		t.Fatalf("first launch %s/%d did not hold the CodeGraph warm-up lease: lease=%q warm.build=%s", slot, generation, files[workspaceIndexWarmLease], files[workspaceIndexWarmBuild])
	}
	attribution := build.Run
	if build.Run == "" {
		listing, err := exec(`ps -eo pid=,args=`)
		roles := podRoleCounts(listing)
		parent := strings.TrimSpace(files[workspaceIndexEvidence+"/warm.parent"])
		if len(lease) != 1 || err != nil || len(roles) != 1 || roles[slot] != 1 || parent != "worker-shim" {
			t.Fatalf("could not attribute unowned warm-up to the registered first launch %s/%d: roles=%v, process read=%v, parent=%q, lease=%q, warm.build=%s",
				slot, generation, roles, err, parent, files[workspaceIndexWarmLease], files[workspaceIndexWarmBuild])
		}
		attribution = fmt.Sprintf("worker-shim, sole running role %s/%d", slot, generation)
	} else if len(lease) != 2 || lease[0] != build.Run || !strings.HasSuffix(build.Run, fmt.Sprintf("/%s/%d", slot, generation)) {
		t.Fatalf("first launch %s/%d did not own the launcher warm-up: lease=%q warm.build=%s", slot, generation, files[workspaceIndexWarmLease], files[workspaceIndexWarmBuild])
	}
	if out, err := exec(`lease=.codegraph/legion-warm.lock; proof=` + workspaceIndexEvidence + `
[ -n "$(find "$lease" -mmin -1 -print)" ]
mkdir "$proof/first-launch"
cp -p "$lease" .codegraph/legion-warm.build "$proof/first-launch/"`); err != nil {
		t.Fatalf("retain the first launch's held lease and warm.build: %v: %s", err, out)
	}
	t.Logf("%s:%s first-launch held lease %s=%q warm.build=%s attribution=%s call=%q",
		pod, worktree, workspaceIndexWarmLease, files[workspaceIndexWarmLease], files[workspaceIndexWarmBuild], attribution, trace)
}

func workspaceIndexReleaseAfterWait(t *testing.T, kubectl func(...string) (string, error), namespace, pod, worktree string, faults ...string) {
	t.Helper()
	arm := workspaceIndexReadOnly
	if len(faults) != 0 && faults[0] != "" {
		arm = faults[0]
	}
	exec := func(script string, args ...string) (string, error) {
		return workspaceIndexExec(kubectl, namespace, pod, worktree, script, args...)
	}
	var out string
	var err error
	if !testwait.Holds(time.Minute, 300*time.Millisecond, func() bool {
		out, err = exec(`test -f "$1"`, workspaceIndexEvidence+"/"+arm+"/waiting")
		return err == nil
	}) {
		t.Fatalf("joining session never observed the held lease in %s:%s: %v: %s", pod, worktree, err, out)
	}
	out, err = exec(`proof=`+workspaceIndexEvidence+`
arm=$1
lease=.codegraph/legion-warm.lock
build=.codegraph/legion-warm.build
[ -n "$(find "$lease" -mmin -1 -print)" ]
cmp "$lease" "$proof/first-launch/legion-warm.lock"
cmp "$build" "$proof/first-launch/legion-warm.build"
cmp "$lease" "$proof/$arm/lease-observed"
if awk -F '\t' -v arm="$arm" '$1 == arm { found = 1; print } END { exit !found }' "$proof/calls.tsv"; then
    cat "$proof/calls.tsv" >&2
    exit 1
fi
mkdir "$proof/after-last-attach"
cp -p "$lease" "$build" "$proof/after-last-attach/"
stat -c '%n mtime=%y mode=%a' "$lease" "$build"
printf 'held lease: '; cat "$lease"; printf '\nwarm.build: '; cat "$build"
: >"$proof/release"`, arm)
	if err != nil {
		t.Fatalf("joining session did not wait on the first launch's held build in %s:%s: %v: %s", pod, worktree, err, out)
	}
	t.Logf("%s:%s after last attach, joining session waited while the first warm-up held the lease:\n%s", pod, worktree, out)
}

func workspaceIndexStatus(exit, stdout, stderr string) (classification, detail string) {
	var parsed struct {
		Initialized *bool `json:"initialized"`
		Index       *struct {
			State string `json:"state"`
		} `json:"index"`
	}
	if err := json.Unmarshal([]byte(stdout), &parsed); err != nil {
		return "unreadable", fmt.Sprintf("status --json exit=%q could not decode %q: %v (stderr %q)", exit, stdout, err, stderr)
	}
	if strings.TrimSpace(exit) != "0" || parsed.Initialized == nil || (*parsed.Initialized && (parsed.Index == nil || parsed.Index.State == "")) {
		return "unreadable", fmt.Sprintf("status --json exit=%q could not read initialized and index.state in %q (stderr %q)", exit, stdout, stderr)
	}
	if !*parsed.Initialized {
		return "incomplete", "uninitialized"
	}
	if parsed.Index.State != "complete" {
		return "incomplete", parsed.Index.State
	}
	return "complete", parsed.Index.State
}

func workspaceIndexCheck(t *testing.T, kubectl func(...string) (string, error), namespace, pod, worktree, fault string) {
	t.Helper()
	if fault == "" {
		fault = workspaceIndexReadOnly
	}
	exec := func(script string, args ...string) (string, error) {
		return workspaceIndexExec(kubectl, namespace, pod, worktree, script, args...)
	}
	proof := workspaceIndexEvidence + "/"
	arm := proof + fault + "/"
	var out string
	var err error
	if !testwait.Holds(3*time.Minute, 300*time.Millisecond, func() bool {
		out, err = exec(`test -s "$1"`, arm+"done")
		return err == nil
	}) {
		t.Fatalf("%s: joining session did not record its observation in %s:%s: %v: %s", fault, pod, worktree, err, out)
	}
	paths := []string{proof + "calls.tsv", proof + "warm.delegated", proof + "warm.exit", proof + "warm.child", proof + "warm.stdout", proof + "warm.stderr"}
	for _, name := range []string{"done", "worktree", "status.exit", "status.stdout", "status.stderr", "status.upstream", "query.exit", "query.stdout", "query.stderr", "build.exit", "build.stdout", "build.stderr", "build.child", "fault.stderr", "restore.stderr"} {
		paths = append(paths, arm+name)
	}
	files, err := workspaceIndexFiles(exec, paths...)
	if err != nil {
		t.Fatal(err)
	}
	for _, path := range paths {
		if raw, ok := files[path]; ok {
			t.Logf("%s %s:%s/%s = %q", fault, pod, worktree, path, raw)
		}
	}
	read := func(name string) string { return strings.TrimSpace(files[arm+name]) }
	warmPID, _ := strconv.Atoi(strings.TrimSpace(files[proof+"warm.child"]))
	if read("done") != "0" || read("worktree") != worktree || strings.TrimSpace(files[proof+"warm.exit"]) != "0" || warmPID <= 0 {
		t.Fatalf("%s: joining command or first launch's installed warm-up failed in %s:%s", fault, pod, worktree)
	}

	var actions, forbidden []string
	warmBuilds := 0
	for _, line := range strings.Split(strings.TrimSpace(files[proof+"calls.tsv"]), "\n") {
		f := strings.SplitN(line, "\t", 5)
		if len(f) != 5 {
			t.Fatalf("%s: cannot read CodeGraph call trace row %q", fault, line)
		}
		caller, action, lease := f[0], f[1], f[2]
		maintenance := action == "index" || action == "sync" || action == "init" || action == "unlock"
		if caller == "warm-up" && maintenance {
			warmBuilds++
			if action != strings.TrimSpace(files[proof+"warm.delegated"]) || lease != "held" {
				t.Fatalf("%s: warm-up build does not match the held invocation: %s", fault, line)
			}
		}
		if caller == "unmarked" && maintenance {
			t.Fatalf("%s: unaccounted CodeGraph maintenance call: %s", fault, line)
		}
		if caller != fault {
			continue
		}
		if lease != "absent" {
			t.Fatalf("%s: joining session called CodeGraph while the warm-up held its lease: %s", fault, line)
		}
		actions = append(actions, action)
		if maintenance {
			forbidden = append(forbidden, action)
		}
	}
	if warmBuilds != 1 {
		t.Fatalf("%s: actual warm-up builds on the shared copy = %d, want only the first launch's build", fault, warmBuilds)
	}
	t.Logf("%s: joining CodeGraph calls=%q, forbidden index/sync/init/unlock calls=%q", fault, actions, forbidden)
	if len(forbidden) > 0 || fault == workspaceIndexBuild {
		pid, _ := strconv.Atoi(read("build.child"))
		if fault != workspaceIndexBuild || !slices.Equal(actions, []string{"index"}) || read("build.exit") != "0" || pid <= 0 {
			t.Fatalf("%s: forbidden joining CodeGraph calls %q, actual build exit=%q child=%q", fault, forbidden, read("build.exit"), read("build.child"))
		}
		t.Logf("%s: read-only check rejected the joining session's actual codegraph index (CLI child PID %d)", fault, pid)
		return
	}
	classification, detail := workspaceIndexStatus(files[arm+"status.exit"], files[arm+"status.stdout"], files[arm+"status.stderr"])
	t.Logf("%s: joining status classification=%s, detail=%s", fault, classification, detail)
	switch fault {
	case workspaceIndexReadOnly:
		if classification != "complete" || !slices.Equal(actions, []string{"status", "query"}) || read("query.exit") != "0" ||
			!strings.Contains(read("query.stdout"), workspaceIndexSymbol) || !strings.Contains(read("query.stdout"), "workspace_probe.go") {
			t.Fatalf("%s: expected a complete index and a successful read query returning %s in workspace_probe.go", fault, workspaceIndexSymbol)
		}
		t.Logf("%s: read query found %s in workspace_probe.go after the first launch's lease was released", fault, workspaceIndexSymbol)
	case workspaceIndexIncomplete:
		if classification != "incomplete" || detail != "partial" || !slices.Equal(actions, []string{"status"}) {
			t.Fatalf("%s: expected the read-only check to fail because actual CodeGraph status named a partial index", fault)
		}
	case workspaceIndexUnreadable:
		upstream, _ := workspaceIndexStatus("0", files[arm+"status.upstream"], "")
		if classification != "unreadable" || read("status.exit") != "0" || upstream != "complete" || !slices.Equal(actions, []string{"status"}) {
			t.Fatalf("%s: expected unreadable output from the status boundary and a complete underlying index", fault)
		}
	default:
		t.Fatalf("unknown workspace index proof arm %q", fault)
	}
}
