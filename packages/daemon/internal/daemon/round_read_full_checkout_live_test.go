//go:build e2e

// The full-checkout round-read live proof, run by scripts/e2e/round-read-full-checkout-kind.sh on a
// throwaway kind cluster: the whole daemon with its listener, NATS, PostgreSQL and a scratch
// Dispatch (startFirstMessageRig), on its Agent Sandbox runtime, with one issue in a pod under
// gVisor on the worker image of the checkout's own commit. The issue's repository is the run's own
// https git origin (upgradeOrigin), whose default branch holds one commit of 451,940 files in 1,393
// folders, 578,480,128 bytes, so the issue's workspace is a checkout of that size.
//
// What it holds: a pod update round's read of the workspace (the daemon's readPodWorkspace, made
// through the implementer's shim) is not bounded by slow_command_timeout_seconds alone, but has at
// least 30 minutes. The run sets that setting below what this checkout's snapshot takes (the
// probe), so where the round's read has the setting alone, the read times out in its snapshot, the
// round keeps the pod, and the run fails at its last step; where it has the 30 minutes, the read
// finds no work and the round replaces the pod.
//
// The setting also bounds the working-copy adoption before the implementer's phase task, which
// snapshots the same checkout, at every commit, and a failed adoption is charged to the claim. So
// the daemon first boots with the setting at an hour (fullCheckoutLargeBudget), the adoption passes, and the
// run's model stand-in holds the implementer's first turn open from its start to the end of the
// run (fullCheckoutModel). The run then measures the snapshot as the shim runs it, stops the daemon
// and boots it again with the small setting on the same held API and worker-stream sockets, so the
// pod and the turn stay. The held turn keeps the pod busy, so no second task is sent and no idle
// release could read the pod; the release is switched off as well (idle_minutes: 0), since its
// read keeps the setting at every commit and a failed one holds the round back an hour.
//
// The plan the issue holds from the seed on names the implementer's role alone; version 2, given
// once the small setting is in force, names implementer-2, a slot the pod was built without, as the
// automatic-upgrade proof's part 2 does (automatic_upgrade_live_test.go). That drift is of a kind a
// start waits on, so the daemon opens the round over the pod by itself, and at the round's bound
// reads the workspace through the implementer's shim while the held turn runs.
//
// The pod's watchman cannot serve: the pod block mounts a read-only empty directory over the
// image's /var/run/legion/watchman, so the launcher's watchman cannot make its listener there, every
// role is told a socket that nothing serves, and jj walks the tree at each snapshot, as an issue pod
// did before the launcher ran a watchman. A watchman that serves answers a snapshot of this tree in
// about a tenth of a second, which the probe's void rules catch.
//
// Every step prints `== <name>`, what it read, and `ok <name>` or `FAIL <name>: <why>`; the first
// failure ends the run. A probe whose snapshot is under 3 s, or, after the restart, under twice the
// small setting, ends the run VOID, and so does a replacement whose line comes within the small
// setting of the round's bound: it prints `VOID <step>: <why>` and writes the reason to `void` in
// the evidence, which the script turns into its exit 2. The probes wait for the implementer's
// CodeGraph warm-up to end first, so they and the round's read run on an equally quiet pod.
// report.json in the evidence holds every value the run measured.
package daemon

import (
	"bytes"
	"context"
	"encoding/json"
	"fmt"
	"log/slog"
	"os"
	"os/exec"
	"path/filepath"
	"slices"
	"strconv"
	"strings"
	"testing"
	"time"

	corev1 "k8s.io/api/core/v1"
	apierrors "k8s.io/apimachinery/pkg/api/errors"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
	"k8s.io/client-go/kubernetes"
	"k8s.io/client-go/rest"

	"github.com/sjawhar/legion/daemon/internal/api"
	"github.com/sjawhar/legion/daemon/internal/claim"
	"github.com/sjawhar/legion/daemon/internal/ghrepo"
	"github.com/sjawhar/legion/daemon/internal/intake"
	"github.com/sjawhar/legion/daemon/internal/launcher"
	planmodel "github.com/sjawhar/legion/daemon/internal/plan"
	"github.com/sjawhar/legion/daemon/internal/pods"
	"github.com/sjawhar/legion/daemon/internal/record"
	"github.com/sjawhar/legion/daemon/internal/runtime"
	"github.com/sjawhar/legion/daemon/internal/runtime/sandbox"
	"github.com/sjawhar/legion/daemon/internal/shimwire"
	"github.com/sjawhar/legion/daemon/internal/supervise"
	"github.com/sjawhar/legion/daemon/internal/testwait"
	"github.com/sjawhar/legion/daemon/internal/workflow"
	"github.com/sjawhar/legion/daemon/internal/workflow/workflowtest"
	"github.com/sjawhar/legion/daemon/internal/workspace"
)

// fullCheckoutScript is the script that runs this driver.
const fullCheckoutScript = "scripts/e2e/round-read-full-checkout-kind.sh"

// The checkout the origin's default branch holds: the size of the largest issue workspace a
// deployment's pod is known to read.
const (
	fullCheckoutFiles   = 451_940
	fullCheckoutFolders = 1_393
	fullCheckoutBytes   = 578_480_128
)

// The run's clocks and bounds.
const (
	// fullCheckoutRoundBudget is the least budget the round's read has where it has a budget of its
	// own, whatever slow_command_timeout_seconds is.
	fullCheckoutRoundBudget = 30 * time.Minute
	// fullCheckoutLargeBudget is slow_command_timeout_seconds at the first boot, under which the
	// adoption's two snapshots of the checkout pass: a warm snapshot of a tree this size can take
	// minutes in a pod, so two can pass the default of 300 s.
	fullCheckoutLargeBudget = time.Hour
	// fullCheckoutSweep is how often the daemon sweeps its claims and walks its pods
	// (overrides.orphanSweep), and so how soon after the plan's change the round opens and after
	// its bound it reads.
	fullCheckoutSweep = 10 * time.Second
	// fullCheckoutGrace is pod_update_grace_minutes, the shortest the loader takes: the round reads
	// at its bound, since the held turn never answers the round.
	fullCheckoutGrace = time.Minute
	// fullCheckoutBootTimeout is worker_boot_timeout_seconds: the pod's Oh My Pi starts in the
	// whole checkout.
	fullCheckoutBootTimeout = 10 * time.Minute
	// fullCheckoutLaunchWait bounds the pod's start, whose workspace-init clones and checks out the
	// whole tree under gVisor, as the issue-pod start proof bounds its own (issuePodStartLiveWait).
	fullCheckoutLaunchWait = 30 * time.Minute
	// fullCheckoutCommandWait bounds each command the run itself makes in the pod.
	fullCheckoutCommandWait = 30 * time.Minute
	// fullCheckoutWarmupWait bounds the wait for the end of the implementer's CodeGraph warm-up,
	// which runs up to 30 minutes.
	fullCheckoutWarmupWait = 35 * time.Minute
	// fullCheckoutVoidBelow is the shortest snapshot a small setting can be measured below.
	fullCheckoutVoidBelow = 3 * time.Second
	// fullCheckoutPing is how often the stand-in writes to a turn it holds, as a long model answer
	// does, so the turn stays open.
	fullCheckoutPing = 15 * time.Second
	// fullCheckoutOutcomeMargin is what the run gives the round's outcome beyond its bound and the
	// 30 minutes: the sweeps before and after the read, and the replacement's call.
	fullCheckoutOutcomeMargin = 5 * time.Minute
)

// fullCheckoutIdleReleaseOff is the runtime.kubernetes member that switches the idle release off.
const fullCheckoutIdleReleaseOff = "    idle_release:\n      idle_minutes: 0\n"

// The daemon's lines the run reads.
const (
	fullCheckoutKeptLine = "supervise: the read of this update round's pod found work that no branch or tag on origin holds, or could not be made; " +
		"the round ends with no replacement, and the pod and its roles keep working on the old image and settings"
	// fullCheckoutReplacedOverLine is the replacement's line where the round was over already when
	// its record was finished, which carries the same read as podUpdateReplacedLine.
	fullCheckoutReplacedOverLine = "supervise: the record of this update round's replacement is finished, and the round was over already"
	// fullCheckoutStaleAddress is the runtime's word for a pod that holds an address the daemon no
	// longer hands, which a relaunch replaces, ending every process in it.
	fullCheckoutStaleAddress = "holds addresses a pod launched now is not handed"
)

// The pod's watchman socket, which every role is told and nothing serves.
var fullCheckoutWatchmanSocket = launcher.WatchmanDir + "/sock"

// fullCheckoutRepository is the repository the run's git origin serves and the issue is on.
var fullCheckoutRepository = ghrepo.MustParse("legion-e2e/round-read-full-checkout")

// fullCheckoutShim is the bash program, run in the implementer's namespaces (role_enter_sh of
// scripts/e2e/lib/role-namespaces.sh, which enters the worker-shim's user namespace), that runs its
// arguments as the shim runs its own commands: in the workspace its LEGION_WORKSPACE names, under its
// environment alone, WATCHMAN_SOCK and PATH's jj among it.
const fullCheckoutShim = `shim=
for d in /proc/[0-9]*; do
  [ "$(sed -n "s/^PPid:[[:space:]]*//p" "$d/status" 2>/dev/null)" = 1 ] || continue
  [ "$(tr "\0" "\n" 2>/dev/null <"$d/cmdline" | sed -n 2p)" = worker-shim ] || continue
  [ -z "$shim" ] || { echo "two worker-shims: $shim and ${d##*/}" >&2; exit 1; }
  shim=${d##*/}
done
[ -n "$shim" ] || { echo "no worker-shim runs in these namespaces" >&2; exit 1; }
mapfile -d "" -t environ <"/proc/$shim/environ" || exit 1
dir=
for entry in "${environ[@]}"; do
  case $entry in LEGION_WORKSPACE=*) dir=${entry#LEGION_WORKSPACE=} ;; esac
done
[ -n "$dir" ] || { echo "the worker-shim names no LEGION_WORKSPACE" >&2; exit 1; }
cd "$dir" || exit 1
exec env -i "${environ[@]}" "$@"`

// fullCheckoutProbe times the round read's one snapshot of the working copy (workspace.ReadWork's
// `jj log -R <workspace> -r @`, the template its first argument) in the pod's own clock, and prints
// the nanoseconds it took and what jj answered.
const fullCheckoutProbe = `start=$(date +%s%N) && out=$(jj log -R "$PWD" -r @ --no-graph -T "$1") && end=$(date +%s%N) && printf '%s %s\n' "$((end - start))" "$out"`

// fullCheckoutSnapshotTemplate is the template of that snapshot.
const fullCheckoutSnapshotTemplate = `commit_id ++ " " ++ empty`

// TestThePodUpdateRoundReadsAFullCheckoutLive is the proof (the file's header).
func TestThePodUpdateRoundReadsAFullCheckoutLive(t *testing.T) {
	// Not parallel: it gives the process back the operator's own environment, as t.Setenv does
	// (fixtureenv.Live, which startRig calls first).
	f := newFullCheckoutRun(t)
	defer f.writeReport()
	f.step("origin", f.serveOrigin)
	f.step("boot-large-budget", f.bootLargeBudget)
	f.step("the-pod-holds-the-full-checkout", f.podHoldsTheCheckout)
	f.step("probe", f.probe)
	f.step("restart-small-budget", f.restartSmallBudget)
	f.step("the-plan-names-a-slot-the-pod-lacks", f.planNamesASlot)
	f.step("the-round-reads-the-full-checkout", f.roundReads)
}

// ---- the run ------------------------------------------------------------------------------------

// fullCheckoutRun is one run of the proof.
type fullCheckoutRun struct {
	t *testing.T
	r *rig
	// host is the driver container's address on the kind network, where every pod reaches the
	// run's services.
	host, image, kubeconfig, kubeContext string
	rc                                   *rest.Config
	kube                                 *kubernetes.Clientset
	origin                               *upgradeOrigin
	gitCA                                []byte
	model                                *fullCheckoutModel
	tokens                               *firstMessagePodTokens
	leakAPI                              string
	// streamSocket is the worker stream's listening socket, held for the whole run and handed to
	// both boots, and streamURL the one relay to it every pod is told: a pod whose launcher dials
	// another address than the daemon hands is replaced, every process in it ended.
	streamSocket *os.File
	streamPort   int
	streamURL    string
	roleEnter    string

	issue       string
	implementer claim.Token
	generation  uint64
	pod         runtime.SandboxLocator
	small       time.Duration
	// turnStart is the implementer's last turn start as the restarted daemon records it, which
	// every later check holds to.
	turnStart time.Time
	// planMark is the daemon's log count before the plan's version 2.
	planMark int
	round    upgradeRound
	report   fullCheckoutReport
}

// fullCheckoutReport is report.json: every value the run measured.
type fullCheckoutReport struct {
	Project            string               `json:"project"`
	Issue              string               `json:"issue"`
	Implementer        string               `json:"implementer"`
	Image              string               `json:"image"`
	Origin             fullCheckoutOrigin   `json:"origin"`
	Pod                string               `json:"pod"`
	PodName            string               `json:"podName"`
	Workspace          string               `json:"workspace"`
	WorkingTreeFiles   int                  `json:"workingTreeFiles"`
	CodegraphWarmup    string               `json:"codegraphWarmup"`
	WatchmanSocket     string               `json:"watchmanSocket"`
	Watchman           string               `json:"watchman"`
	AdoptionTook       string               `json:"adoptionTook"`
	LargeBudgetSeconds int                  `json:"largeBudgetSeconds"`
	ProbeNanos         []int64              `json:"probeNanos"`
	TProbe             string               `json:"tProbe"`
	SmallBudgetSeconds int                  `json:"smallBudgetSeconds"`
	RestartProbeNanos  []int64              `json:"restartProbeNanos"`
	TProbe2            string               `json:"tProbe2"`
	Stopped            time.Time            `json:"stopped"`
	Serving            time.Time            `json:"serving"`
	TurnStart          time.Time            `json:"turnStart"`
	Round              upgradeRound         `json:"round"`
	Outcome            *fullCheckoutOutcome `json:"outcome,omitempty"`
	OutcomePolls       int                  `json:"outcomePolls"`
	Decline            *fullCheckoutDecline `json:"decline,omitempty"`
	Replacement        *upgradePod          `json:"replacement,omitempty"`
	ModelTurns         int                  `json:"modelTurns"`
	Steps              []*upgradeStepResult `json:"steps"`
	NotClaimed         []string             `json:"notClaimed"`
	Void               string               `json:"void,omitempty"`
	Failure            string               `json:"failure,omitempty"`
}

// fullCheckoutOrigin is the origin's checkout as git reads it back.
type fullCheckoutOrigin struct {
	Base    string `json:"base"`
	Head    string `json:"head"`
	Files   int    `json:"files"`
	Folders int    `json:"folders"`
	Bytes   int64  `json:"bytes"`
}

// fullCheckoutOutcome is the daemon's line that ended the round, as the run read it.
type fullCheckoutOutcome struct {
	Line               string    `json:"line"`
	At                 time.Time `json:"at"`
	WorkspaceRead      string    `json:"workspaceRead"`
	WorkspaceReadBy    string    `json:"workspaceReadBy"`
	WorkspaceReadError string    `json:"workspaceReadError,omitempty"`
	// FromBoundSeconds is from the round's bound to the line: an upper bound of the read's time,
	// since the daemon logs no start of the read.
	FromBoundSeconds float64 `json:"fromBoundSeconds"`
}

// fullCheckoutDecline is the issue's row of idle_release_declines.
type fullCheckoutDecline struct {
	Reason    string    `json:"reason"`
	PodUID    string    `json:"podUid"`
	CheckedAt time.Time `json:"checkedAt"`
}

// fullCheckoutNotClaimed is what the run stands in for or leaves out, which report.json repeats.
var fullCheckoutNotClaimed = []string{
	"the issue is created in scratch Dispatch through its API, but its daemon record, plan version 1, the implementer's claim and its phase task are seeded into the daemon's store, not made by the daemon from Dispatch and its routes",
	"plan version 2 is applied with intake.ApplyFact under register_plan's id, as register_plan applies it, not through the register_plan route",
	"the model is a stand-in that only holds the implementer's turn open; what the run asserts is the daemon's and the shim's",
	"slow_command_timeout_seconds is lowered by a restart after the adoption, since the adoption snapshots the checkout under that setting at every commit",
	"the pod's watchman cannot serve: its socket directory is a read-only mount, every role is told a socket that nothing serves, and jj walks the tree, " +
		"as in an issue pod of legion-v30.25.4, which runs no watchman; the launcher runs one from legion-v30.29.0 on, and with it serving the read is far faster",
	"the run shows the round's budget, not a deployment's timing: this checkout's snapshot on this runner is far shorter than 300 s",
}

// ---- steps --------------------------------------------------------------------------------------

// fullCheckoutStep is one step of the run.
type fullCheckoutStep struct {
	f       *fullCheckoutRun
	name    string
	started time.Time
	result  *upgradeStepResult
}

// step runs body as the step named name: it prints `== name`, each note, and `ok name` once body
// returns; a failure prints `FAIL name: why` and ends the run, and so does a void.
func (f *fullCheckoutRun) step(name string, body func(s *fullCheckoutStep)) {
	s := &fullCheckoutStep{f: f, name: name, started: time.Now(), result: &upgradeStepResult{Name: name, Notes: []string{}}}
	f.report.Steps = append(f.report.Steps, s.result)
	fmt.Printf("== %s\n", name)
	body(s)
	s.result.OK, s.result.Seconds = true, int(time.Since(s.started).Seconds())
	fmt.Printf("ok %s (%ds)\n", name, s.result.Seconds)
}

func (s *fullCheckoutStep) note(format string, args ...any) {
	line := fmt.Sprintf(format, args...)
	s.result.Notes = append(s.result.Notes, line)
	fmt.Printf("   %s\n", line)
}

// fail ends the run at this step.
func (s *fullCheckoutStep) fail(format string, args ...any) {
	why := fmt.Sprintf(format, args...)
	s.result.Seconds = int(time.Since(s.started).Seconds())
	s.f.report.Failure = s.name + ": " + why
	fmt.Printf("FAIL %s: %s\n", s.name, why)
	s.f.t.FailNow()
}

// void ends the run at this step with nothing measured: the reason goes to the evidence's `void`,
// which the script reads to exit 2 rather than 1.
func (s *fullCheckoutStep) void(format string, args ...any) {
	why := fmt.Sprintf(format, args...)
	s.result.Seconds = int(time.Since(s.started).Seconds())
	s.f.report.Void = s.name + ": " + why
	fmt.Printf("VOID %s: %s\n", s.name, why)
	writeProofFile(s.f.t, filepath.Join(s.f.r.evidence, "void"), s.f.report.Void+"\n")
	s.f.t.FailNow()
}

// await reads met every two seconds until it answers true, and fails the step once bound has
// passed, naming what did not happen and the last read.
func (s *fullCheckoutStep) await(bound time.Duration, what string, met func() (bool, string)) string {
	var read string
	if !testwait.Holds(bound, 2*time.Second, func() bool {
		var done bool
		done, read = met()
		return done
	}) {
		s.fail("%s did not happen within %s; the last read: %s", what, bound, read)
	}
	return read
}

// writeReport writes report.json into the evidence.
func (f *fullCheckoutRun) writeReport() {
	if f.model != nil {
		f.report.ModelTurns = f.model.turnsTaken()
	}
	body, err := json.MarshalIndent(f.report, "", "  ")
	if err == nil {
		err = os.WriteFile(filepath.Join(f.r.evidence, "report.json"), body, 0o644)
	}
	if err != nil {
		f.t.Errorf("write the report: %v", err)
	}
}

// podHoldsTheCheckout waits for the implementer's pod, its adoption of the working copy and its
// held first turn, and reads that the pod's watchman cannot serve and that the workspace holds the
// whole checkout, clean, as the shim sees it.
func (f *fullCheckoutRun) podHoldsTheCheckout(s *fullCheckoutStep) {
	r := f.r
	var held supervise.Claim
	s.await(fullCheckoutLaunchWait, "the implementer's process in its issue pod", func() (bool, string) {
		c, found := firstMessageRecordedClaim(f.t, r, f.implementer)
		held = c
		return found && c.SessionFile != "" && c.Locator != nil && c.Locator.Sandbox != nil,
			fmt.Sprintf("found %t, state %s, locator %+v", found, c.State, c.Locator)
	})
	if held.Locator.Sandbox.Container != runtime.IssuePodContainer {
		s.fail("the implementer's locator is not an issue pod: %+v", held.Locator)
	}
	f.pod = *held.Locator.Sandbox
	actual, err := f.kube.CoreV1().Pods(f.pod.Namespace).Get(testwait.Context(f.t), f.pod.Name, metav1.GetOptions{})
	if err != nil || string(actual.UID) != f.pod.PodUID {
		s.fail("read the issue pod %s/%s: %v (uid %v, want %s)", f.pod.Namespace, f.pod.Name, err, actualUID(actual), f.pod.PodUID)
	}
	f.report.Pod, f.report.PodName = f.pod.PodUID, f.pod.Name
	adopted := f.awaitLine(s, fullCheckoutLaunchWait, "the adoption of the working copy for the implementer's phase task", 0, func(rec loggedRecord) bool {
		return rec.Message == idleRigAdoptedLine && rec.Attrs["claim"] == string(f.implementer)
	})
	took, _ := adopted.Attrs["took"].(string)
	f.report.AdoptionTook = took
	s.await(fullCheckoutLaunchWait, "the implementer's first turn, held by the stand-in", func() (bool, string) {
		listed, ok := r.heldClaim(f.implementer)
		return ok && listed.State == string(supervise.StateWorking) && f.model.holdingTurns() == 1,
			fmt.Sprintf("state %s, the stand-in holds %d turns of %d", listed.State, f.model.holdingTurns(), f.model.turnsTaken())
	})
	f.watchmanCannotServe(s)
	ws, err := f.asShim("printenv", "LEGION_WORKSPACE")
	if err != nil {
		s.fail("read the shim's workspace: %v", err)
	}
	want, err := workspace.Location(sandbox.TreeRoot, fullCheckoutRepository, f.issue)
	if err != nil || ws != want.Dir {
		s.fail("the shim's LEGION_WORKSPACE is %q, where the issue's workspace is %q (%v)", ws, want.Dir, err)
	}
	f.report.Workspace = ws
	f.codegraphWarmupEnded(s)
	// The working copy is the whole tree, written out: jj's sparse patterns cover the root, and the
	// files on disk outside .git, .jj and CodeGraph's index, which the clone's info/exclude keeps out
	// of the working copy, are as many as the tree holds, besides git's index entries.
	sparse, err := f.asShim("jj", "sparse", "list", "--ignore-working-copy")
	if err != nil || sparse != "." {
		s.fail("jj sparse list --ignore-working-copy in %s printed %q (%v), where it prints . alone", ws, sparse, err)
	}
	present, err := f.asShim("bash", "-c", `set -o pipefail; find . \( -path ./.git -o -path ./.jj -o -path ./.codegraph \) -prune -o \( -type f -o -type l \) -print | wc -l`)
	if err != nil || strings.TrimSpace(present) != strconv.Itoa(fullCheckoutFiles) {
		s.fail("find in %s counts %q files and links outside .git, .jj and .codegraph (%v), where %d are wanted", ws, present, err, fullCheckoutFiles)
	}
	f.report.WorkingTreeFiles = fullCheckoutFiles
	files, err := f.asShim("bash", "-c", "set -o pipefail; git ls-files | wc -l")
	if err != nil || strings.TrimSpace(files) != strconv.Itoa(fullCheckoutFiles) {
		s.fail("git ls-files in %s counts %q tracked files (%v), where %d are wanted", ws, files, err, fullCheckoutFiles)
	}
	status, err := f.asShim("git", "status", "--porcelain", "--untracked-files=no")
	if err != nil || status != "" {
		s.fail("git status --porcelain --untracked-files=no in %s printed %q (%v), where the workspace is clean", ws, status, err)
	}
	s.note("pod %s (%s) runs the implementer in session file %s; the adoption took %s; the stand-in holds its first turn",
		f.pod.Name, f.pod.PodUID, held.SessionFile, took)
	s.note("the shim's workspace %s is the whole tree: jj sparse list prints ., %d files are on disk outside .git and .jj and %d tracked (find, git ls-files), and it is clean (git status), read as the shim runs its commands",
		ws, fullCheckoutFiles, fullCheckoutFiles)
}

// actualUID is a pod's uid, "" for none.
func actualUID(pod *corev1.Pod) string {
	if pod == nil {
		return ""
	}
	return string(pod.UID)
}

// watchmanCannotServe reads that the pod's watchman serves nothing: the shim is told the socket
// in the image's watchman directory, nothing is at that path as the shim sees it, the launcher
// never logged watchman serving, and it logged the init's end and its next start.
func (f *fullCheckoutRun) watchmanCannotServe(s *fullCheckoutStep) {
	told, err := f.asShim("printenv", launcher.WatchmanSockVariable)
	if err != nil || told != fullCheckoutWatchmanSocket {
		s.fail("the shim is told %s=%q (%v), where it is told %s", launcher.WatchmanSockVariable, told, err, fullCheckoutWatchmanSocket)
	}
	there, err := f.asShim("sh", "-c", `if [ -e "$1" ] || [ -L "$1" ]; then echo present; else echo absent; fi`, "socket", fullCheckoutWatchmanSocket)
	if err != nil || there != "absent" {
		s.fail("the watchman socket %s is %q as the shim sees it (%v), where nothing is there", fullCheckoutWatchmanSocket, there, err)
	}
	logged, err := f.kube.CoreV1().Pods(f.pod.Namespace).GetLogs(f.pod.Name, &corev1.PodLogOptions{Container: runtime.IssuePodContainer}).DoRaw(testwait.Context(f.t))
	if err != nil {
		s.fail("read the launcher's log of pod %s: %v", f.pod.Name, err)
	}
	var restarts []string
	for line := range strings.Lines(string(logged)) {
		line = strings.TrimSpace(line)
		if strings.Contains(line, "watchman: serving at") {
			s.fail("the pod's launcher logged watchman serving: %q", line)
		}
		if strings.HasPrefix(line, "launcher: watchman: ") && strings.Contains(line, "it starts again in") {
			restarts = append(restarts, line)
		}
	}
	if len(restarts) == 0 {
		s.fail("the pod's launcher logged no end of its watchman's init and no next start (`launcher: watchman: … it starts again in`)")
	}
	f.report.WatchmanSocket = told
	f.report.Watchman = restarts[len(restarts)-1]
	s.note("watchman cannot serve: the shim is told %s, nothing is there, and the launcher logged %d ends of its init, the last %q",
		told, len(restarts), restarts[len(restarts)-1])
}

// fullCheckoutWarmupEnds are the words of each line the implementer's CodeGraph warm-up ends on
// (workspace's codegraph warm-up): built, timed out, capped, killed, failed, skipped or not run.
var fullCheckoutWarmupEnds = []string{"built the index", "timed out after", "ended at its memory cap", "was ended by", "failed for",
	"skipped", "could not run", "ended with its process before"}

// codegraphWarmupEnded waits for the end of the CodeGraph warm-up the implementer's shim runs over
// the workspace in the background at its start, which reads the whole tree for up to 30 minutes:
// run beside the probes and not beside the round's read, it would make the probes slower than the
// read. The launcher's log carries the warm-up's line behind the role's name, and its lease under
// the index is gone once it ends.
func (f *fullCheckoutRun) codegraphWarmupEnded(s *fullCheckoutStep) {
	prefix := string(claim.RoleImplementer) + ": [legion] codegraph"
	ended := s.await(fullCheckoutWarmupWait, "the end of the implementer's CodeGraph warm-up over "+f.report.Workspace, func() (bool, string) {
		logged, err := f.kube.CoreV1().Pods(f.pod.Namespace).GetLogs(f.pod.Name, &corev1.PodLogOptions{Container: runtime.IssuePodContainer}).DoRaw(testwait.Context(f.t))
		if err != nil {
			s.fail("read the launcher's log of pod %s: %v", f.pod.Name, err)
		}
		last := ""
		for line := range strings.Lines(string(logged)) {
			line = strings.TrimSpace(line)
			if !strings.HasPrefix(line, prefix) || !strings.Contains(line, f.report.Workspace) {
				continue
			}
			last = line
			if slices.ContainsFunc(fullCheckoutWarmupEnds, func(end string) bool { return strings.Contains(line, end) }) {
				return true, line
			}
		}
		return false, fmt.Sprintf("the last warm-up line: %q", last)
	})
	f.codegraphLeaseGone(s)
	f.report.CodegraphWarmup = ended
	s.note("the implementer's CodeGraph warm-up ended: %q", ended)
}

// codegraphLeaseGone fails the step where a CodeGraph warm-up still holds its lease in the
// workspace's index, as the shim sees it.
func (f *fullCheckoutRun) codegraphLeaseGone(s *fullCheckoutStep) {
	lease := f.report.Workspace + "/.codegraph/legion-warm.lock"
	there, err := f.asShim("sh", "-c", `if [ -e "$1" ] || [ -L "$1" ]; then echo present; else echo absent; fi`, "lease", lease)
	if err != nil || there != "absent" {
		s.fail("the CodeGraph warm-up's lease %s is %q as the shim sees it (%v), where no warm-up runs", lease, there, err)
	}
}

// probe times the round read's snapshot of the working copy three times as the shim runs it, and
// sets the small slow_command_timeout_seconds a third of the fastest, in whole seconds.
func (f *fullCheckoutRun) probe(s *fullCheckoutStep) {
	runs := f.snapshots(s)
	fastest := slices.Min(runs)
	f.report.ProbeNanos = nanos(runs)
	f.report.TProbe = fastest.String()
	if fastest < fullCheckoutVoidBelow {
		s.void("the snapshot of the checkout took %s at its fastest of %v, under %s: no slow_command_timeout_seconds below this read would be measured",
			fastest, runs, fullCheckoutVoidBelow)
	}
	f.small = max(time.Second, (fastest / 3).Truncate(time.Second))
	f.report.SmallBudgetSeconds = int(f.small.Seconds())
	s.note("the snapshot (jj log -R %s -r @ --no-graph -T '%s', the shim's environment) took %v; T_probe %s; the small slow_command_timeout_seconds is %d",
		f.report.Workspace, fullCheckoutSnapshotTemplate, runs, fastest, int(f.small.Seconds()))
}

// snapshots runs the probe three times and answers what each took in the pod's own clock.
func (f *fullCheckoutRun) snapshots(s *fullCheckoutStep) []time.Duration {
	var runs []time.Duration
	for range 3 {
		out, err := f.asShim("sh", "-c", fullCheckoutProbe, "probe", fullCheckoutSnapshotTemplate)
		fields := strings.Fields(out)
		if err != nil || len(fields) != 3 || fields[2] != "true" {
			s.fail("the snapshot probe printed %q (%v), not its nanoseconds, the working copy's commit and true for a working copy that holds no change", out, err)
		}
		took, err := strconv.ParseInt(fields[0], 10, 64)
		if err != nil || took <= 0 {
			s.fail("the snapshot probe printed %q, whose first word is no positive count of nanoseconds", out)
		}
		runs = append(runs, time.Duration(took))
	}
	return runs
}

// nanos is each duration in nanoseconds.
func nanos(runs []time.Duration) []int64 {
	out := make([]int64, len(runs))
	for i, run := range runs {
		out[i] = int64(run)
	}
	return out
}

// restartSmallBudget stops the daemon and boots it again with the small setting on the same held
// sockets, and reads that the pod, its process and the held turn stay, that nothing was adopted or
// replaced, and that the snapshot is still at least twice the small setting.
func (f *fullCheckoutRun) restartSmallBudget(s *fullCheckoutStep) {
	r := f.r
	mark := r.daemon.count()
	r.d.stop()
	f.report.Stopped = time.Now().UTC()
	r.cfg.SlowCommandTimeout = f.small
	r.d = startDaemonLoggingFor(f.t, f.t, r.cfg, f.overrides(), slog.New(r.daemon))
	f.report.Serving = time.Now().UTC()
	var listed api.OperatorClaim
	s.await(5*time.Minute, "the restarted daemon's hold of the implementer, working in pod "+f.pod.PodUID, func() (bool, string) {
		var ok bool
		listed, ok = r.heldClaim(f.implementer)
		return ok && listed.State == string(supervise.StateWorking) && listed.LastTurnStart != nil && listed.Locator != nil &&
				listed.Locator.Sandbox != nil && listed.Locator.Sandbox.PodUID == f.pod.PodUID && listed.Locator.Sandbox.Generation == f.pod.Generation,
			fmt.Sprintf("state %s, locator %+v, last turn start %v", listed.State, listed.Locator, listed.LastTurnStart)
	})
	f.turnStart = *listed.LastTurnStart
	f.report.TurnStart = f.turnStart.UTC()
	// Two sweeps, in which an adoption, a refused adoption or a relaunch of the pod would show.
	time.Sleep(2 * fullCheckoutSweep)
	for _, rec := range r.daemon.matching(func(loggedRecord) bool { return true })[mark:] {
		switch {
		case rec.Message == idleRigAdoptedLine && rec.Attrs["claim"] == string(f.implementer):
			s.fail("the restarted daemon adopted the working copy again, under the small setting: %+v", rec.Attrs)
		case recordSays(rec, "refused "+shimwire.TypeAdoptWorkingCopy) || rec.Attrs["outcome"] == string(runtime.OutcomeAdoptionRefused):
			s.fail("the restarted daemon's adoption of the working copy was refused, which charges the claim: %s %+v", rec.Message, rec.Attrs)
		case recordSays(rec, fullCheckoutStaleAddress) && (recordSays(rec, f.pod.PodUID) || recordSays(rec, f.pod.Name)):
			s.fail("the restarted daemon reads the pod %s as holding addresses it no longer hands: %s %+v", f.pod.Name, rec.Message, rec.Attrs)
		}
	}
	f.heldTurnStands(s)
	live := f.livePods(s)
	if len(live) != 1 || live[0].UID != f.pod.PodUID {
		s.fail("after the restart the issue runs in %+v, where the pod %s alone is wanted", live, f.pod.PodUID)
	}
	f.watchmanCannotServe(s)
	runs := f.snapshots(s)
	fastest := slices.Min(runs)
	f.report.RestartProbeNanos = nanos(runs)
	f.report.TProbe2 = fastest.String()
	if fastest < 2*f.small {
		s.void("after the restart the snapshot took %s at its fastest of %v, under twice the small setting %s: the round's read at that setting would not show its budget",
			fastest, runs, f.small)
	}
	s.note("the daemon stopped at %s and served again at %s with slow_command_timeout_seconds %d; the implementer still works in pod %s at generation %d, its turn held since %s",
		f.report.Stopped.Format(time.RFC3339), f.report.Serving.Format(time.RFC3339), int(f.small.Seconds()), f.pod.PodUID, f.pod.Generation,
		f.turnStart.UTC().Format(time.RFC3339Nano))
	s.note("no adoption, refused adoption or stale address was logged after the restart; the snapshot now took %v, T_probe2 %s, at least twice %s",
		runs, fastest, f.small)
}

// recordSays is whether the record's message or one of its text attributes holds text.
func recordSays(rec loggedRecord, text string) bool {
	if strings.Contains(rec.Message, text) {
		return true
	}
	for _, value := range rec.Attrs {
		if said, ok := value.(string); ok && strings.Contains(said, text) {
			return true
		}
	}
	return false
}

// heldTurnStands fails the step unless the stand-in still holds the implementer's one turn, which
// no other turn followed and no provider error ended, and the daemon lists the implementer working
// in the turn the restarted daemon recorded.
func (f *fullCheckoutRun) heldTurnStands(s *fullCheckoutStep) {
	f.oneTurn(s, time.Now())
	if holding := f.model.holdingTurns(); holding != 1 {
		s.fail("the stand-in holds %d turns, where it holds the implementer's first turn", holding)
	}
	held, ok := f.r.heldClaim(f.implementer)
	if !ok || held.State != string(supervise.StateWorking) || held.LastTurnStart == nil || !held.LastTurnStart.Equal(f.turnStart) {
		s.fail("the daemon lists the implementer %s, its last turn started %v, where it works in the turn started %s", held.State, held.LastTurnStart, f.turnStart)
	}
}

// oneTurn fails the step unless the stand-in was asked for the implementer's first turn alone, so
// no second task was sent, and no turn of the implementer ended in a provider error before before.
func (f *fullCheckoutRun) oneTurn(s *fullCheckoutStep, before time.Time) {
	if turns := f.model.turnsTaken(); turns != 1 {
		s.fail("the stand-in was asked for %d turns, where it was asked for the implementer's first turn alone", turns)
	}
	if errored := f.r.daemon.firstAfter(0, func(rec loggedRecord) bool {
		return rec.Message == providerErroredMessage && rec.Attrs["claim"] == string(f.implementer) && rec.at.Before(before)
	}); errored != nil {
		s.fail("a turn of the implementer ended in a provider error: %+v", errored.Attrs)
	}
}

// planNamesASlot gives version 2 of the owner's plan, which names implementer-2, and waits for the
// round the daemon opens over the pod for it.
func (f *fullCheckoutRun) planNamesASlot(s *fullCheckoutStep) {
	f.heldTurnStands(s)
	f.watchmanCannotServe(s)
	f.codegraphLeaseGone(s)
	if decline := f.decline(s); decline != nil {
		s.fail("the issue holds a decline before the round, %+v, which would hold the round back", decline)
	}
	f.planMark = f.r.daemon.count()
	agent := f.nameSecondImplementer(s)
	round := supervise.PodRound(f.pod.PodUID)
	read := s.await(5*time.Minute, "the update round the plan's slot opens over the pod", func() (bool, string) {
		f.round = f.roundOnRecord(s)
		return f.round.Round == round && f.round.OpenedAt != nil, fmt.Sprintf("%+v", f.round)
	})
	f.report.Round = f.round
	var built []claim.Role
	for _, p := range f.livePods(s) {
		if p.UID == f.pod.PodUID {
			built = fullCheckoutBuiltRoles(p.spec)
		}
	}
	if len(built) == 0 {
		s.fail("the pod %s is not live, or its spec names no role it was built with", f.pod.PodUID)
	}
	if !fullCheckoutSlotReasonAlone(f.round.Reasons, built, agent) {
		s.fail("the round %s is over %q, where it is over one reason alone: the slot %s that the pod, built with %s, lacks",
			round, f.round.Reasons, agent, runtime.JoinRoles(built))
	}
	s.note("the plan names %s, and the daemon opened the round %s at %s over %q: %s",
		agent, round, f.round.OpenedAt.UTC().Format(time.RFC3339Nano), f.round.Reasons, read)
}

// nameSecondImplementer gives version 2 of the owner's plan as register_plan gives it once its reads
// are made, as automatic_upgrade_live_test.go's nameSecondImplementer does, and answers the name of
// the new key's agent.
func (f *fullCheckoutRun) nameSecondImplementer(s *fullCheckoutStep) claim.Agent {
	r := f.r
	agent := claim.NumberedAgentName(claim.RoleImplementer, claim.FirstAgentNumber)
	given := f.plan(2)
	if refused := planmodel.Refusals(given, r.cfg.Deployment()); len(refused) > 0 {
		s.fail("register_plan's checks refuse version %d of the plan: %+v", given.Version, refused)
	}
	owner, err := claim.NewToken(r.project, f.issue, claim.RoleArchitect)
	if err != nil {
		s.fail("the token of the architect of %s: %v", f.issue, err)
	}
	fact := intake.PlanGiven{Issue: f.issue, Generation: f.generation, Plan: given, GivenBy: owner, Held: intake.HeldPlanOf(f.plan(1))}
	id := fmt.Sprintf("plan:%s:%d:%s:%d", f.issue, f.generation, given.ArtifactID, given.Version)
	engine := workflow.New(record.NewStore(), engineConfig(r.cfg, "", nil), quietLogger(), workflowtest.Core)
	result, err := intake.ApplyFact(context.Background(), r.st.Pool(), "api", id, fact, engine)
	if err != nil || result.Refusal != nil {
		s.fail("give version %d of the plan, which names %s: %+v (%v)", given.Version, agent, result.Refusal, err)
	}
	return agent
}

// roundReads waits for the round's outcome for the pod: the replacement after a read that found no
// work, which passes, or the keep after a read that failed, which fails the run naming the read's
// error.
func (f *fullCheckoutRun) roundReads(s *fullCheckoutStep) {
	round := supervise.PodRound(f.pod.PodUID)
	bound := f.round.OpenedAt.Add(f.r.cfg.PodUpdateGrace)
	deadline := bound.Add(fullCheckoutRoundBudget + fullCheckoutOutcomeMargin)
	want := func(rec loggedRecord) bool {
		return (rec.Message == fullCheckoutKeptLine || rec.Message == podUpdateReplacedLine || rec.Message == fullCheckoutReplacedOverLine) && rec.Attrs["round"] == round
	}
	// Every poll before the outcome is logged reads that the stand-in still holds the implementer's
	// turn, so the read ran inside it. A replacement deletes the pod before it logs its line, and
	// the turn ends with the pod: a poll that finds the pod ending already is the replacement's own.
	var outcome *loggedRecord
	polls := 0
	s.await(time.Until(deadline), "the outcome of the round "+round, func() (bool, string) {
		polls++
		if outcome = f.r.daemon.firstAfter(f.planMark, want); outcome != nil {
			return true, ""
		}
		holding := f.model.holdingTurns()
		if holding != 1 {
			if ending, state := f.podEnding(s); !ending {
				s.fail("at poll %d of the round's outcome, at %s, the stand-in held %d turns while the pod %s was %s and no outcome was logged: the implementer's turn ended before the round's read",
					polls, time.Now().UTC().Format(time.RFC3339Nano), holding, f.pod.PodUID, state)
			}
		}
		return false, fmt.Sprintf("round %+v, the stand-in holding %d turns", f.roundOnRecord(s), holding)
	})
	f.report.OutcomePolls = polls
	read, _ := outcome.Attrs["workspaceRead"].(string)
	by, _ := outcome.Attrs["workspaceReadBy"].(string)
	readErr, _ := outcome.Attrs["workspaceReadError"].(string)
	f.report.Outcome = &fullCheckoutOutcome{Line: outcome.Message, At: outcome.at.UTC(), WorkspaceRead: read, WorkspaceReadBy: by,
		WorkspaceReadError: readErr, FromBoundSeconds: outcome.at.Sub(bound).Seconds()}
	if outcome.Message == fullCheckoutKeptLine {
		// The kept pod still runs the turn the restarted daemon recorded, held by the stand-in.
		f.heldTurnStands(s)
		f.kept(s, round, read, by, readErr)
		return
	}
	// The replacement deleted the pod that held the turn: no other turn was asked for before the
	// outcome, no turn ended in a provider error before it, and every poll before it read the turn
	// held (above).
	f.oneTurn(s, outcome.at)
	f.replaced(s, round, read, by, outcome.Attrs["atTheBound"], outcome.at.Sub(bound))
}

// podEnding is whether the implementer's pod is gone or being deleted, as a replacement leaves it,
// and what the cluster shows of it.
func (f *fullCheckoutRun) podEnding(s *fullCheckoutStep) (bool, string) {
	pod, err := f.kube.CoreV1().Pods(f.pod.Namespace).Get(context.Background(), f.pod.Name, metav1.GetOptions{})
	switch {
	case apierrors.IsNotFound(err):
		return true, "gone"
	case err != nil:
		s.fail("read the pod %s/%s: %v", f.pod.Namespace, f.pod.Name, err)
	case string(pod.UID) != f.pod.PodUID:
		return true, "gone, its name now another pod's, " + string(pod.UID)
	case pod.DeletionTimestamp != nil:
		return true, "being deleted since " + pod.DeletionTimestamp.UTC().Format(time.RFC3339)
	}
	return false, "live, in phase " + string(pod.Status.Phase)
}

// fullCheckoutBuiltRoles is the roles and slots spec's launchers serve, read as the Sandbox runtime
// reads a live pod's (its builtRoles): each value of a `--role` argument of a container's command.
func fullCheckoutBuiltRoles(spec corev1.PodSpec) []claim.Role {
	var roles []claim.Role
	for _, container := range spec.Containers {
		for i := 0; i+1 < len(container.Command); i++ {
			if container.Command[i] == "--role" {
				roles = append(roles, claim.Role(container.Command[i+1]))
				i++
			}
		}
	}
	return roles
}

// fullCheckoutSlotReasonAlone is whether a round's reasons are one reason alone: the drift of the
// slot agent that a pod built with built lacks, as the Sandbox runtime words it (its slotsDrift:
// "slots <built>, now <the issue's roles and the plan's slots>"), with no mark of a drift that
// breaks the pod and nothing beside it.
func fullCheckoutSlotReasonAlone(reasons string, built []claim.Role, agent claim.Agent) bool {
	rest, ok := strings.CutPrefix(reasons, "slots "+runtime.JoinRoles(built)+", now ")
	if !ok {
		return false
	}
	now := strings.Split(rest, ", ")
	want := []string{string(agent)}
	for _, role := range built {
		want = append(want, string(role))
	}
	slices.Sort(now)
	slices.Sort(want)
	return slices.Equal(now, want)
}

// kept reads the round's keep of the pod, which fails the run: the read failed, the issue holds the
// workspace_unread decline of the pod, and the pod stays. The failure says whether the read timed
// out in its snapshot of the checkout at the small setting, the result where the round's read has
// that setting alone.
func (f *fullCheckoutRun) kept(s *fullCheckoutStep, round, read, by, readErr string) {
	if read != "failed" || by != string(claim.RoleImplementer) {
		s.fail("the round %s kept the pod on a read by %q that %s, where only a read by the implementer can fail here: %s", round, by, read, readErr)
	}
	var decline *fullCheckoutDecline
	s.await(2*time.Minute, "the workspace_unread decline of the pod", func() (bool, string) {
		decline = f.decline(s)
		return decline != nil && decline.Reason == pods.DeclineWorkspaceUnread && decline.PodUID == f.pod.PodUID, fmt.Sprintf("%+v", decline)
	})
	f.report.Decline = decline
	live := f.livePods(s)
	if len(live) != 1 || live[0].UID != f.pod.PodUID {
		s.fail("the round that kept the pod %s did not keep it: the issue runs in %+v", f.pod.PodUID, live)
	}
	f.watchmanCannotServe(s)
	timedOut := fmt.Sprintf("Command timed out after %d s (", int(f.small.Seconds()))
	command := timedOutCommand(readErr)
	switch {
	case strings.Contains(readErr, timedOut) && snapshotCommand(command, f.report.Workspace):
		s.fail("the round's read timed out after %d s, the slow_command_timeout_seconds it has here, in its snapshot of the %d-file checkout (%s): "+
			"the round kept the pod %s with no replacement and wrote its %s decline, so this commit gives the round's read no budget of its own; the read's error: %s",
			int(f.small.Seconds()), fullCheckoutFiles, command, f.pod.PodUID, decline.Reason, readErr)
	case strings.Contains(readErr, "Command timed out after "):
		s.fail("the round's read timed out in another command than its snapshot of the working copy (%s): %s", command, readErr)
	default:
		s.fail("the round's read failed with no timeout of the shim's: %s", readErr)
	}
}

// timedOutCommand is the command a shim's timeout names (workspace.RunCommand: `Command timed out
// after <s> s (…): <argv>`), up to the end of its line, "" where the text names none.
func timedOutCommand(readErr string) string {
	_, after, found := strings.Cut(readErr, "Command timed out after ")
	if !found {
		return ""
	}
	if _, after, found = strings.Cut(after, "): "); !found {
		return ""
	}
	command, _, _ := strings.Cut(after, "\n")
	return command
}

// snapshotCommand is whether command is the round read's snapshot of the issue's working copy: a
// jj log of workspace at @ that reads the working copy, not a task copy's.
func snapshotCommand(command, workspace string) bool {
	return strings.Contains(command, " log -R "+workspace+" -r @ ") && !strings.Contains(command, "--ignore-working-copy")
}

// replaced reads the round's replacement of the pod, which passes the run: the read by the
// implementer found no work, no line kept the pod, the replacement came at the round's bound and
// its line within the round's budget of that bound, and the pod is replaced by one built with the
// slot.
func (f *fullCheckoutRun) replaced(s *fullCheckoutStep, round, read, by string, atTheBound any, fromBound time.Duration) {
	if read != "found no work" || by != string(claim.RoleImplementer) {
		s.fail("the round %s replaced the pod on a read by %q that %s, where the implementer's read finds no work", round, by, read)
	}
	if kept := f.r.daemon.firstAfter(0, func(rec loggedRecord) bool { return rec.Message == fullCheckoutKeptLine && rec.Attrs["round"] == round }); kept != nil {
		s.fail("the round %s was also kept: %+v", round, kept.Attrs)
	}
	// The held turn never answers the round, so its read and replacement come at the bound, and the
	// time from the bound to the line bounds the read from above.
	if atTheBound != true {
		s.fail("the round %s replaced the pod with atTheBound %v, where the held turn lets it through at its bound alone", round, atTheBound)
	}
	if fromBound < 0 || fromBound >= fullCheckoutRoundBudget+fullCheckoutSweep {
		s.fail("the round's outcome came %s after its bound, not within 0 and %s and a sweep", fromBound.Round(time.Second), fullCheckoutRoundBudget)
	}
	// The read began at or after the bound, so it took at most the time to the line: a line within
	// the small setting shows a read the setting alone would have held too.
	if fromBound < f.small {
		s.void("the round's line came %s after its bound, under the small setting %s: the read finished within the setting, so this run shows nothing of the round's budget",
			fromBound.Round(time.Millisecond), f.small)
	}
	if decline := f.decline(s); decline != nil && decline.Reason == pods.DeclineWorkspaceUnread && decline.PodUID == f.pod.PodUID {
		s.fail("the issue holds a workspace_unread decline of the pod %s: %+v", f.pod.PodUID, decline)
	}
	agent := claim.NumberedAgentName(claim.RoleImplementer, claim.FirstAgentNumber)
	var replacement upgradePod
	s.await(15*time.Minute, "the replacement of the pod by one built with the slot "+string(agent), func() (bool, string) {
		live := f.livePods(s)
		gone := !slices.ContainsFunc(live, func(p upgradePod) bool { return p.UID == f.pod.PodUID })
		for _, p := range live {
			if p.UID != f.pod.PodUID {
				replacement = p
			}
		}
		return gone && replacement.UID != "", fmt.Sprintf("pods %+v", live)
	})
	f.report.Replacement = &replacement
	if built := fullCheckoutBuiltRoles(replacement.spec); !slices.Contains(built, claim.Role(agent)) {
		s.fail("the pod %s that replaced %s is built with %s, without the slot %s", replacement.UID, f.pod.PodUID, runtime.JoinRoles(built), agent)
	}
	s.note("the implementer's read found no work and the round replaced the pod %s at its bound, its line %s after the bound (an upper bound of the read's time); T_probe2 %s is a separate snapshot of the same checkout, measured before the round",
		f.pod.PodUID, fromBound.Round(time.Second), f.report.TProbe2)
	s.note("the pod %s that replaced it is built with the slot %s", replacement.UID, agent)
}

// ---- reads ----------------------------------------------------------------------------------------

// awaitLine waits for the first daemon line after the record numbered from that matches want.
func (f *fullCheckoutRun) awaitLine(s *fullCheckoutStep, bound time.Duration, what string, from int, want func(loggedRecord) bool) loggedRecord {
	var found *loggedRecord
	s.await(bound, what, func() (bool, string) {
		found = f.r.daemon.firstAfter(from, want)
		return found != nil, fmt.Sprintf("round %+v, the stand-in holding %d turns", f.roundOnRecord(s), f.model.holdingTurns())
	})
	return *found
}

// livePods is every pod of the issue the cluster holds that is not ending.
func (f *fullCheckoutRun) livePods(s *fullCheckoutStep) []upgradePod {
	list, err := f.kube.CoreV1().Pods(f.r.cfg.Runtime.Kubernetes.Namespace).List(context.Background(),
		metav1.ListOptions{LabelSelector: "legion.dev/issue=" + f.issue})
	if err != nil {
		s.fail("list the pods of %s: %v", f.issue, err)
	}
	var live []upgradePod
	for _, pod := range list.Items {
		if pod.DeletionTimestamp != nil || pod.Status.Phase == corev1.PodSucceeded || pod.Status.Phase == corev1.PodFailed {
			continue
		}
		live = append(live, upgradePodOf(pod))
	}
	return live
}

// decline is the issue's decline of its pod on record (store.Store.IdleDeclineOf), nil where none
// stands.
func (f *fullCheckoutRun) decline(s *fullCheckoutStep) *fullCheckoutDecline {
	d, err := f.r.st.IdleDeclineOf(testwait.Context(f.t), f.r.project, f.issue)
	if err != nil {
		s.fail("read the decline of %s: %v", f.issue, err)
	}
	if d.At.IsZero() && d.CheckedAt.IsZero() {
		return nil
	}
	return &fullCheckoutDecline{Reason: d.Reason, PodUID: d.PodUID, CheckedAt: d.CheckedAt}
}

// roundOnRecord is the implementer's claim's update round on record.
func (f *fullCheckoutRun) roundOnRecord(s *fullCheckoutStep) upgradeRound {
	c, found := firstMessageRecordedClaim(f.t, f.r, f.implementer)
	if !found {
		s.fail("the store holds no claim of the implementer %s", f.implementer)
	}
	return upgradeRound{Round: c.UpdateRound, Reasons: c.UpdateReasons, OpenedAt: c.UpdateOpenedAt}
}

// roleEnterProgram is role_enter_sh of scripts/e2e/lib/role-namespaces.sh, the one program the
// proofs reach a role of a gVisor issue pod with.
func (f *fullCheckoutRun) roleEnterProgram(s *fullCheckoutStep) string {
	library := filepath.Join(proofCheckoutRoot(f.t), "scripts", "e2e", "lib", "role-namespaces.sh")
	out, err := exec.Command("bash", "-c", `. "$1" && printf '%s' "$role_enter_sh"`, "role-enter", library).Output()
	if err != nil || len(out) == 0 {
		s.fail("read role_enter_sh from %s: %v", library, err)
	}
	return string(out)
}

// asShim runs command in the issue pod in the implementer's namespaces, as its worker-shim runs its
// own commands (fullCheckoutShim), and answers its trimmed standard output, or an error carrying
// its standard error.
func (f *fullCheckoutRun) asShim(command ...string) (string, error) {
	ctx, cancel := context.WithTimeout(testwait.Context(f.t), fullCheckoutCommandWait)
	defer cancel()
	args := append([]string{"--kubeconfig", f.kubeconfig, "--context", f.kubeContext, "-n", f.pod.Namespace, "exec", f.pod.Name,
		"-c", runtime.IssuePodContainer, "--", "sh", "-c", f.roleEnter, "role-enter", string(claim.RoleImplementer),
		"bash", "-c", fullCheckoutShim, "as-shim"}, command...)
	cmd := exec.CommandContext(ctx, "kubectl", args...)
	var stdout, stderr bytes.Buffer
	cmd.Stdout, cmd.Stderr = &stdout, &stderr
	if err := cmd.Run(); err != nil {
		return strings.TrimSpace(stdout.String()), fmt.Errorf("%s: %w: %s", strings.Join(command, " "), err, strings.TrimSpace(stderr.String()))
	}
	return strings.TrimSpace(stdout.String()), nil
}
