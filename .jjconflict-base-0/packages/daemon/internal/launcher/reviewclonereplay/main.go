// Command reviewclonereplay is a legacy cross-release reproducer for binaries that provisioned
// private reviewer clones. It checks missing-ancestor repair and failed-setup process cleanup.
// scripts/e2e/review-clone-refs-job.sh builds the harness at one commit and runs binaries from
// other commits or old images through their own `legion launcher role-init` under gVisor.
// scripts/e2e/docs/review-clone-refs-job.md describes its legacy launch and ref assertions.
// A current harness does not make a shared-workspace binary a clone-era fixed candidate.
// Current-workspace verification uses scripts/e2e/shared-review-kind.sh and
// scripts/e2e/review-head-relaunch.sh instead. This harness adds no current launch protocol.
//
// `reviewclonereplay state -work <dir>` builds, with the image's plain git and jj, the state every
// launch starts from, under <dir>/scenario. An origin and a shared clone replay the life of a
// branch beside the issue's, `legion/ACME-4.behavior`: fetched into the shared clone at depth one
// at b1, above a b0 the shared clone never holds, and again after its advance to b2, so the shared
// clone's .git/shallow lists both; b3, a child of b2, force-pushed over a sibling and fetched with
// no depth; the issue's branch moved to the next head under review and fetched by name; and the
// branch deleted at origin while the shared clone keeps its tracking ref at b3. The reviewer's
// clone is made as legion-v26.106.2 made one, before that branch existed, each git of it with the
// environment of that release's refresh fetch: `git clone --no-checkout --filter=blob:none` of the
// shared clone; that refresh fetch, run once there as the release ran it at a clone's making; the
// ref of the head under review; a checkout of it; and jj colocated. The fetch runs within a
// minute, in a process group of its own that the deadline kills whole, and the step records its
// exit, whether the deadline ended it, how long it ran, the peak of the container's processes but
// the harness's own while it ran and what it printed.
//
// After the deletion the step plants the legacy failure state in the review clone at every run:
// git's pack of b3's history above b1 (`pack-objects --revs` in the shared clone), indexed into
// the review clone (`index-pack --stdin`), and the stale tracking ref set at b3.
// The clone therefore holds b2 and b3, lacks b1 and has no .git/shallow.
// The step does not run that fetch there: on this history the
// fetch fetches what it lacks again from inside its own fetch, process after process, and in a
// gVisor Job that loop never leaves the state within a bound (it ran to its deadline at peaks
// above 10,000 processes), while a replay of that release whose loop ended when its forks failed
// left exactly this state. The step records what the review clone holds after the plant; the
// scenario is then copied whole to <dir>/pristine, and the record written to
// <dir>/out/state.json.
//
// `reviewclonereplay binary -work <dir> -name <name> -legion <path> -source <text> [-fixed]` runs
// one legion binary over its own copy of that state (`cp -a` of <dir>/pristine back to
// <dir>/scenario, whose paths every clone's configuration names): two launches of the
// reviewer's role-init. An explicitly designated clone-era fixed binary (-fixed) gets two more
// launches whose provision fails, the second with a process planted in role-init's user namespace.
// Each launch runs role-init as the launcher of a gVisor issue pod runs it: the argv
// launcher.RoleInitArgv writes, its first word the binary under test, cloned into namespaces of
// its own (launcher.RoleNamespaceAttr), over a layout launcher.LayOutRole makes, with the status
// pipe as its descriptor 3. The record, <dir>/out/<name>.json, holds each launch's exit, the wait
// status on descriptor 3, stdout and stderr, the role's processes counted before, at their peak
// during and after it, the shared clone's refs and .git/shallow hashed before and after, and the
// review clone's refs after.
//
// `reviewclonereplay report -work <dir> -run <id> -harness <commit> -image <ref> -binary <name>…`
// prints the state's record and each binary's as one JSON document, the Job's result;
// scripts/e2e/review-clone-refs-job.sh judges it.
//
// `reviewclonereplay shim` is each launch's shim: it prints the directory it starts in and the
// commit `git rev-parse HEAD` reads there, then exits 0.
//
// Run under the name git, as the copy at <fault>/bin/git that a forced failure puts first on
// role-init's PATH (role-init takes the first compiled git there), it hands every call to the
// image's git but the provision's first fetch: there it starts a child in a session of its own,
// which writes its own pid first, and fails the fetch.
//
// Counting. The role's processes are those in role-init's user namespace or in one nested under
// it, the rule of the launcher's sweep (sweepUserNamespace), read through /proc/<pid>/ns/user, or
// a live thread's where the leader has exited. Each git and jj of the provision starts in a user
// namespace nested under role-init's. gVisor answers NS_GET_PARENT with ENOTTY, so no walk to a
// parent can place a nested namespace there; the harness places each process by three cases
// instead. A process in role-init's user namespace is the role's. A process in the harness's own,
// the container's, is not. A process in any other user namespace is the role's, counted as nested,
// since nothing else in the Job's container makes a user namespace. The harness holds both
// namespaces open from the start, so no namespace made later takes the number of either. It also
// counts every live process of the container but its own known ones (itself and its ancestors),
// and after a launch the two counts must agree.
package main

import (
	"encoding/json"
	"fmt"
	"os"
	"path/filepath"
	"strings"
	"time"
)

// The scenario's repository, issue, default branch and role, and the refs the harness reads in the
// review clone after each launch.
const (
	repository    = "acme/widgets"
	issue         = "ACME-4"
	defaultBranch = "main"
	role          = "reviewer"
	reviewHeadRef = "refs/remotes/legion/head-under-review"
	originMainRef = "refs/remotes/origin/" + defaultBranch
)

const (
	// v26FetchDeadline bounds legion-v26.106.2's refresh fetch at the review clone's making; its
	// whole process group is killed at it, so no process of it outlives the step.
	v26FetchDeadline = time.Minute
	// launchDeadline bounds one launch; role-init is killed at it, and its PID namespace with it.
	launchDeadline = 5 * time.Minute
	// plantWait bounds the planted launch's wait for its provision's first fetch.
	plantWait = 2 * time.Minute
	// joinWait bounds the wait for the planted process to stand in role-init's user namespace.
	joinWait = 10 * time.Second
	// holdWait bounds how long the forced failure's git holds the first fetch for the planted
	// process before it fails the fetch anyway.
	holdWait = time.Minute
	// childWait bounds the forced failure's wait for its child's pid.
	childWait = 30 * time.Second
	// settleWait bounds the wait for the processes the harness killed to be gone.
	settleWait = 5 * time.Second
	// versionWait bounds `legion version`.
	versionWait = 30 * time.Second
	// sampleEvery is how often the harness counts the processes while a step runs.
	sampleEvery = 50 * time.Millisecond
	// outputKept is how much of each end of a long output a record keeps; the log keeps it whole.
	outputKept = 3000
	// statusFD is role-init's --status-fd: the harness hands it the status pipe as its one extra
	// file, so the first descriptor after the standard three, as the launcher does.
	statusFD = 3
)

// The work directory's layout: the live scenario every launch reads; the scenario as the state step
// left it, copied back before each binary; each binary's own role-init layout, TMPDIR and launches;
// and the records.
const (
	scenarioDir = "scenario"
	pristineDir = "pristine"
	runsDir     = "runs"
	outDir      = "out"
	stateFile   = "state.json"
)

func main() {
	if filepath.Base(os.Args[0]) == "git" {
		faultGit()
		return
	}
	if len(os.Args) < 2 {
		usage()
	}
	args := os.Args[2:]
	switch os.Args[1] {
	case "state":
		os.Exit(stateCommand(args))
	case "binary":
		os.Exit(binaryCommand(args))
	case "report":
		os.Exit(reportCommand(args))
	case "shim":
		shim()
	default:
		usage()
	}
}

func usage() {
	fmt.Fprint(os.Stderr, `usage: reviewclonereplay state -work <dir>
       reviewclonereplay binary -work <dir> -name <name> -legion <path> -source <text> [-fixed]
       reviewclonereplay report -work <dir> -run <id> -harness <commit> -image <ref> -binary <name>...
       reviewclonereplay shim
`)
	os.Exit(2)
}

func logf(format string, args ...any) { fmt.Printf("reviewclonereplay: "+format+"\n", args...) }

// writeRecord writes record as indented JSON to path, and answers the process's exit status: 0
// once the record is written, whatever it holds, and 1 where it could not be.
func writeRecord(path string, record any) int {
	body, err := json.MarshalIndent(record, "", "  ")
	if err == nil {
		err = os.MkdirAll(filepath.Dir(path), 0o755)
	}
	if err == nil {
		err = os.WriteFile(path, append(body, '\n'), 0o644)
	}
	if err != nil {
		logf("write %s: %v", path, err)
		return 1
	}
	logf("wrote %s", path)
	return 0
}

// stringList is a flag given once for each value.
type stringList []string

func (l *stringList) String() string     { return strings.Join(*l, ",") }
func (l *stringList) Set(v string) error { *l = append(*l, v); return nil }
