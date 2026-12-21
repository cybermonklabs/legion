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
// the daemon first boots with the setting at its default, 300 s, the adoption passes, and the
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
// small setting, ends the run VOID: it prints `VOID <step>: <why>` and writes the reason to `void`
// in the evidence, which the script turns into its exit 2. report.json in the evidence holds every
// value the run measured.
package daemon

import (
	"bufio"
	"bytes"
	"context"
	"encoding/json"
	"fmt"
	"io"
	"log/slog"
	"net"
	"net/http"
	"net/http/httptest"
	"net/url"
	"os"
	"os/exec"
	"path/filepath"
	"slices"
	"strconv"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/jackc/pgx/v5"
	corev1 "k8s.io/api/core/v1"
	apierrors "k8s.io/apimachinery/pkg/api/errors"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
	"k8s.io/client-go/kubernetes"
	"k8s.io/client-go/rest"

	"github.com/sjawhar/legion/daemon/internal/api"
	"github.com/sjawhar/legion/daemon/internal/appauth"
	"github.com/sjawhar/legion/daemon/internal/claim"
	"github.com/sjawhar/legion/daemon/internal/config"
	"github.com/sjawhar/legion/daemon/internal/ghrepo"
	"github.com/sjawhar/legion/daemon/internal/intake"
	"github.com/sjawhar/legion/daemon/internal/launcher"
	"github.com/sjawhar/legion/daemon/internal/phase"
	planmodel "github.com/sjawhar/legion/daemon/internal/plan"
	"github.com/sjawhar/legion/daemon/internal/pods"
	"github.com/sjawhar/legion/daemon/internal/record"
	"github.com/sjawhar/legion/daemon/internal/record/recordtest"
	"github.com/sjawhar/legion/daemon/internal/runtime"
	"github.com/sjawhar/legion/daemon/internal/runtime/sandbox"
	"github.com/sjawhar/legion/daemon/internal/shimwire"
	"github.com/sjawhar/legion/daemon/internal/store"
	"github.com/sjawhar/legion/daemon/internal/stream"
	"github.com/sjawhar/legion/daemon/internal/supervise"
	"github.com/sjawhar/legion/daemon/internal/testpg/testdb"
	"github.com/sjawhar/legion/daemon/internal/testwait"
	"github.com/sjawhar/legion/daemon/internal/treelifecycle"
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
	// fullCheckoutLargeBudget is slow_command_timeout_seconds at the first boot, its default, under
	// which the adoption's two snapshots of the checkout pass.
	fullCheckoutLargeBudget = 300 * time.Second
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
	"the issue, plan version 1, the implementer's claim and its phase task are seeded into the daemon's store, not made through Dispatch and the daemon's routes",
	"plan version 2 is applied with intake.ApplyFact under register_plan's id, as register_plan applies it, not through the register_plan route",
	"the model is a stand-in that only holds the implementer's turn open; what the run asserts is the daemon's and the shim's",
	"slow_command_timeout_seconds is lowered by a restart after the adoption, since the adoption snapshots the checkout under that setting at every commit",
	"the pod's watchman cannot serve: its socket directory is a read-only mount, every role is told a socket that nothing serves, and jj walks the tree, " +
		"as in an issue pod of legion-v30.25.4, which runs no watchman; the launcher runs one from legion-v30.29.0 on, and with it serving the read is far faster",
	"the run shows the round's budget, not a deployment's timing: this checkout's snapshot on this runner is far shorter than 300 s",
}

func newFullCheckoutRun(t *testing.T) *fullCheckoutRun {
	t.Helper()
	f := &fullCheckoutRun{t: t, host: os.Getenv("LEGION_E2E_STREAM_HOST"), image: os.Getenv("LEGION_E2E_IMAGE"),
		kubeconfig: os.Getenv("LEGION_E2E_KUBECONFIG"), kubeContext: os.Getenv("LEGION_E2E_KUBE_CONTEXT")}
	for name, value := range map[string]string{"LEGION_E2E_STREAM_HOST": f.host, "LEGION_E2E_IMAGE": f.image,
		"LEGION_E2E_KUBECONFIG": f.kubeconfig, "LEGION_E2E_KUBE_CONTEXT": f.kubeContext} {
		if value == "" {
			t.Fatalf("%s is required by %s", name, fullCheckoutScript)
		}
	}
	if !strings.HasPrefix(f.kubeContext, "kind-") {
		t.Fatalf("LEGION_E2E_KUBE_CONTEXT %q is no kind cluster's context (kind-<name>): the proof makes and deletes Sandboxes", f.kubeContext)
	}
	f.r = startFirstMessageRig(t, fullCheckoutScript, "Full-checkout round-read proof", nil)
	r := f.r
	dispatchCall(t, r.scratch.base, http.MethodPut, "/api/v1/projects/"+r.cfg.Project+"/default-repository", map[string]any{"repo": fullCheckoutRepository.String()}, nil)
	f.issue = firstMessageIssue(t, r, "Full-checkout round-read proof", false)
	dispatchCall(t, r.scratch.base, http.MethodPatch, "/api/v1/issues/"+f.issue,
		map[string]any{"status": workflow.PhaseStatus(phase.Implementing), "labels": []string{"legion"}}, nil)
	f.implementer = r.token(f.issue, claim.RoleImplementer)
	f.report = fullCheckoutReport{Project: r.cfg.Project, Issue: f.issue, Implementer: string(f.implementer), Image: f.image,
		LargeBudgetSeconds: int(fullCheckoutLargeBudget.Seconds()), NotClaimed: fullCheckoutNotClaimed}
	fmt.Printf("   project %s, issue %s, implementer %s; image %s; services at %s; evidence %s\n",
		r.cfg.Project, f.issue, f.implementer, f.image, f.host, r.evidence)
	return f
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

// serveOrigin starts the run's git origin, imports the checkout as one commit on its default
// branch, reads its counts back from git and points the issue's branch at it.
func (f *fullCheckoutRun) serveOrigin(s *fullCheckoutStep) {
	f.origin = serveUpgradeOrigin(f.t, f.t.TempDir(), f.r.evidence, f.host, f.host, fullCheckoutRepository)
	started := time.Now()
	f.importTree(s)
	head := f.origin.head(f.origin.branch)
	files, folders, size := f.census(s, head)
	if files != fullCheckoutFiles || folders != fullCheckoutFolders || size != fullCheckoutBytes {
		s.fail("origin's %s at %s holds %d files in %d folders, %d bytes, where %d files in %d folders, %d bytes are wanted",
			f.origin.branch, head, files, folders, size, fullCheckoutFiles, fullCheckoutFolders, fullCheckoutBytes)
	}
	branch := claim.IssueBranch(f.issue)
	f.origin.setBranch(branch, head)
	if got := f.origin.head(branch); got != head {
		s.fail("origin's %s is at %q after it was pointed at %s", branch, got, head)
	}
	var err error
	if f.gitCA, err = os.ReadFile(f.origin.caFile); err != nil {
		s.fail("read the origin's CA: %v", err)
	}
	f.report.Origin = fullCheckoutOrigin{Base: f.origin.base, Head: head, Files: files, Folders: folders, Bytes: size}
	s.note("origin %s: %s and %s at %s, %d regular files in %d folders, %d bytes (git ls-tree -r -l), made in %s",
		f.origin.base, f.origin.branch, branch, head, files, folders, size, time.Since(started).Round(time.Second))
}

// importTree writes the checkout's one commit onto origin's default branch with git fast-import,
// fed through a pipe so no stream of the whole tree lands on disk: each file is
// project-<folder>/entry-<n>.txt, of 512, 2048 or 8192 bytes of ordinary text.
func (f *fullCheckoutRun) importTree(s *fullCheckoutStep) {
	o := f.origin
	parent := o.head(o.branch)
	cmd := exec.Command(o.git, "--git-dir="+o.bare, "fast-import", "--quiet", "--done")
	cmd.Env = append(os.Environ(), "HOME="+o.home, "GIT_CONFIG_NOSYSTEM=1", "GIT_CONFIG_GLOBAL=/dev/null")
	var output bytes.Buffer
	cmd.Stdout, cmd.Stderr = &output, &output
	stdin, err := cmd.StdinPipe()
	if err != nil {
		s.fail("open git fast-import's input: %v", err)
	}
	if err := cmd.Start(); err != nil {
		s.fail("start git fast-import: %v", err)
	}
	in := bufio.NewWriterSize(stdin, 1<<20)
	// A buffered writer keeps its first error and reports it at Flush.
	const message = "The full-checkout round-read proof's tree\n"
	fmt.Fprintf(in, "commit refs/heads/%s\ncommitter Round read proof <round-read-proof@example.invalid> %d +0000\ndata %d\n%s\nfrom %s\ndeleteall\n",
		o.branch, time.Now().Unix(), len(message), message, parent)
	padding := strings.Repeat("A generated entry carries ordinary text. This fixture has no production data.\n", 128)
	for n := range fullCheckoutFiles {
		folder := n % fullCheckoutFolders
		header := fmt.Sprintf("Project %04d, entry %06d\n", folder, n)
		size := 512
		switch n % 16 {
		case 12, 13, 14:
			size = 2048
		case 15:
			size = 8192
		}
		fmt.Fprintf(in, "M 100644 inline project-%04d/entry-%06d.txt\ndata %d\n%s%s\n\n", folder, n, size, header, padding[:size-len(header)-1])
	}
	fmt.Fprint(in, "\ndone\n")
	flushed := in.Flush()
	closed := stdin.Close()
	if err := cmd.Wait(); err != nil || flushed != nil || closed != nil {
		s.fail("git fast-import into origin: %v (write %v, close %v): %s", err, flushed, closed, output.String())
	}
}

// census counts the regular files, the top-level folders that hold them and their bytes in the
// tree of commit, failing on any entry that is not a regular file one folder deep.
func (f *fullCheckoutRun) census(s *fullCheckoutStep, commit string) (files, folders int, size int64) {
	out, err := f.origin.gitBytes("ls-tree", "-r", "-l", "--end-of-options", commit)
	if err != nil {
		s.fail("git ls-tree -r -l %s: %v", commit, err)
	}
	seen := map[string]bool{}
	for line := range strings.Lines(string(out)) {
		meta, path, cut := strings.Cut(strings.TrimSuffix(line, "\n"), "\t")
		fields := strings.Fields(meta)
		folder, name, _ := strings.Cut(path, "/")
		if !cut || folder == "" || name == "" || strings.Count(path, "/") != 1 || len(fields) != 4 || fields[0] != "100644" || fields[1] != "blob" {
			s.fail("git ls-tree -r -l %s listed %q, which is no regular file one folder deep", commit, line)
		}
		n, err := strconv.ParseInt(fields[3], 10, 64)
		if err != nil {
			s.fail("git ls-tree -r -l %s gave no size in %q", commit, line)
		}
		files++
		size += n
		seen[folder] = true
	}
	return files, len(seen), size
}

// bootLargeBudget configures the daemon for the run, seeds the issue and boots the daemon with
// slow_command_timeout_seconds at its default.
func (f *fullCheckoutRun) bootLargeBudget(s *fullCheckoutStep) {
	t, r := f.t, f.r
	configPath := writeBurstableLiveConfig(t, t.TempDir(), r.cfg.Project, f.host, f.image, f.kubeconfig, f.kubeContext,
		issuePodStartLiveResources+fullCheckoutIdleReleaseOff+firstMessagePodBroker(t, kindBrokerFromEnv(t)))
	podConfig, err := config.LoadForValidation(configPath, nil)
	if err != nil {
		s.fail("load the kind configuration: %v", err)
	}
	r.cfg.Runtime = podConfig.Runtime
	if minutes := r.cfg.Runtime.Kubernetes.IdleRelease.IdleMinutes; minutes != 0 {
		s.fail("the idle release waits %d minutes, where the run switches it off", minutes)
	}
	r.cfg.DaemonURL = podURLForward(t, f.host, r.cfg.DaemonURL)
	r.cfg.EnvoyURL = podURLForward(t, f.host, r.front.url)
	// Under kubernetes no launch carries a Dispatch token, so the panes' bearer file has no reader,
	// and the loader refuses it.
	r.cfg.DispatchURL, r.cfg.DispatchTokenBroker, r.cfg.DispatchTokenFile = podURLForward(t, f.host, r.scratch.base), true, ""
	// The daemon signs each Dispatch request for the forward's origin, which Dispatch refuses unless
	// DISPATCH_PROOF_ORIGINS names it.
	r.scratch.acceptProofsAt(r.cfg.DispatchURL)
	r.cfg.NatsURLs = []string{podURLForward(t, f.host, r.nats.url)}
	storeURL, err := url.Parse(r.cfg.PostgresDSN)
	if err != nil {
		s.fail("parse the test store URL: %v", err)
	}
	sessionDSN, err := testdb.DatabaseURL(r.cfg.PostgresDSN, strings.TrimPrefix(storeURL.Path, "/"))
	if err != nil {
		s.fail("derive the plain session database URL: %v", err)
	}
	if f.rc, err = kubeClient(*r.cfg.Runtime.Kubernetes); err != nil {
		s.fail("the cluster's client: %v", err)
	}
	if f.kube, err = kubernetes.NewForConfig(f.rc); err != nil {
		s.fail("the cluster's client: %v", err)
	}
	secret, err := liveProvidersSecret(r.cfg, quietLogger())
	if err != nil {
		s.fail("the providers Secret: %v", err)
	}
	secret.Data[r.cfg.Runtime.Kubernetes.SessionStore.DSNSecretKey()] = []byte(podURLForward(t, f.host, sessionDSN))
	if _, err := f.kube.CoreV1().Secrets(secret.Namespace).Create(testwait.Context(t), secret, metav1.CreateOptions{}); err != nil {
		s.fail("create the session Secret: %v", err)
	}
	t.Cleanup(func() {
		_ = f.kube.CoreV1().Secrets(secret.Namespace).Delete(context.Background(), secret.Name, metav1.DeleteOptions{})
	})
	f.model = serveFullCheckoutModel(t)
	f.configurePod(s)
	f.leakAPI = serveLiveLeakCheck(t)
	f.tokens = &firstMessagePodTokens{workflowTokenRecorder: &workflowTokenRecorder{}}
	r.cfg.GitOrigin = workspace.GitOrigin{Base: f.origin.base, CAFile: f.origin.caFile}
	r.cfg.SlowCommandTimeout, r.cfg.PodUpdateGrace, r.cfg.WorkerBootTimeout = fullCheckoutLargeBudget, fullCheckoutGrace, fullCheckoutBootTimeout
	f.seed(s)
	r.githubAPI = f.origin.serveGitHub(r.evidence)
	f.streamSocket, f.streamPort = heldSocket(t)
	r.cfg.WorkerStreamPort = f.streamPort
	f.streamURL = "tcp://" + podTCPForward(t, f.host, net.JoinHostPort("127.0.0.1", strconv.Itoa(f.streamPort)))
	f.roleEnter = f.roleEnterProgram(s)
	r.d = startDaemonLoggingFor(t, t, r.cfg, f.overrides(), slog.New(r.daemon))
	s.note("the daemon serves with slow_command_timeout_seconds %d, pod_update_grace_minutes %s, a sweep every %s and the idle release off; its worker stream is held at 127.0.0.1:%d and told to pods as %s",
		int(r.cfg.SlowCommandTimeout.Seconds()), r.cfg.PodUpdateGrace, fullCheckoutSweep, f.streamPort, f.streamURL)
}

// configurePod points the pods' Oh My Pi at the run's model stand-in, as
// configureFirstMessagePodModel points them at the rig's, and mounts a read-only empty directory
// over the image's watchman directory, so the pod's watchman cannot serve.
func (f *fullCheckoutRun) configurePod(s *fullCheckoutStep) {
	t, r := f.t, f.r
	models, err := os.ReadFile(filepath.Join(r.home, ".omp", "profiles", r.profile, "agent", "models.yml"))
	if err != nil {
		s.fail("read the rig's models.yml: %v", err)
	}
	if strings.Count(string(models), r.standin.url) != 1 {
		s.fail("the rig's stand-in endpoint is not in its models.yml once: %s", models)
	}
	models = []byte(strings.Replace(string(models), r.standin.url, podURLForward(t, f.host, f.model.url), 1))
	name := "round-read-model-" + r.project
	ns := r.cfg.Runtime.Kubernetes.Namespace
	cm := &corev1.ConfigMap{ObjectMeta: metav1.ObjectMeta{Name: name, Namespace: ns},
		Data: map[string]string{"models.yml": string(models), "overlay.yml": "modelRoles:\n  default: " + r.model + "\n"}}
	if _, err := f.kube.CoreV1().ConfigMaps(ns).Create(testwait.Context(t), cm, metav1.CreateOptions{}); err != nil {
		s.fail("create the model route's ConfigMap: %v", err)
	}
	t.Cleanup(func() { _ = f.kube.CoreV1().ConfigMaps(ns).Delete(context.Background(), name, metav1.DeleteOptions{}) })
	pod := &r.cfg.Runtime.Kubernetes.Pod
	pod.Env["PI_CONFIG_FILES"] = "/etc/legion-round-read/overlay.yml"
	pod.Volumes = append(pod.Volumes,
		corev1.Volume{Name: "round-read-model", VolumeSource: corev1.VolumeSource{ConfigMap: &corev1.ConfigMapVolumeSource{LocalObjectReference: corev1.LocalObjectReference{Name: name}}}},
		corev1.Volume{Name: "round-read-no-watchman", VolumeSource: corev1.VolumeSource{EmptyDir: &corev1.EmptyDirVolumeSource{}}})
	pod.VolumeMounts = append(pod.VolumeMounts,
		corev1.VolumeMount{Name: "round-read-model", MountPath: "/home/legion/.omp/profiles/legion/agent/models.yml", SubPath: "models.yml", ReadOnly: true},
		corev1.VolumeMount{Name: "round-read-model", MountPath: "/etc/legion-round-read/overlay.yml", SubPath: "overlay.yml", ReadOnly: true},
		corev1.VolumeMount{Name: "round-read-no-watchman", MountPath: launcher.WatchmanDir, ReadOnly: true})
}

// seed records the issue as the daemon's start path leaves it, in one transaction whose commit
// runs its hooks (seedTransact), as the automatic-upgrade proof's seed does: a root of its own tree
// in implementing on the origin's repository, holding a slot, its owner's plan in force at version
// 1 (fullCheckoutPlan: task a running at its one step, the implementer's, and task b waiting on a),
// task a on the issue's own branch, and its implementer started on a's step.
func (f *fullCheckoutRun) seed(s *fullCheckoutStep) {
	r := f.r
	ctx := context.Background()
	engine := workflow.New(r.records, engineConfig(r.cfg, "", nil), quietLogger(), workflowtest.Core)
	issue := record.Issue{
		Key: f.issue, Repo: fullCheckoutRepository.String(), DefaultBranch: f.origin.branch, GitHubRepo: fullCheckoutRepository.String(),
		Tree: f.issue, Project: r.cfg.Project, Title: f.taskTitle(), Phase: phase.Implementing, Generation: 1,
		Status: workflow.PhaseStatus(phase.Implementing), DispatchStatus: workflow.PhaseStatus(phase.Implementing), Rank: "A",
		LastDispatchSeq: 1, HandedOver: true,
	}
	if err := seedTransact(ctx, r.st.Pool(), func(ctx context.Context, tx pgx.Tx) error {
		if err := recordtest.WriteIssue(ctx, tx, r.records, issue); err != nil {
			return err
		}
		if err := r.admit(ctx, tx, f.issue); err != nil {
			return err
		}
		architect, err := claim.NewToken(r.project, f.issue, claim.RoleArchitect)
		if err != nil {
			return err
		}
		given := f.plan(1)
		version := record.PlanVersion{Issue: f.issue, Generation: issue.Generation, Version: given.Version, ArtifactID: given.ArtifactID,
			Source: record.PlanSourceOwner, GivenBy: architect, GivenAt: time.Now()}
		var tasks []record.PlanTask
		var steps []record.PlanStep
		for _, task := range given.Tasks {
			version.Added = append(version.Added, task.ID)
			row := record.PlanTask{Issue: f.issue, Generation: issue.Generation, Task: task.ID, PlanVersion: given.Version, BlockText: task.Text,
				Needs: task.Needs, State: record.TaskWaiting}
			if len(task.Needs) == 0 {
				row.State, row.Place = record.TaskRunning, record.TaskPlace{Kind: record.PlaceStep, Position: 1}
			}
			tasks = append(tasks, row)
			for i, step := range task.Steps {
				steps = append(steps, record.PlanStep{Issue: f.issue, Generation: issue.Generation, Task: task.ID, Position: i + 1, Role: step.Role,
					Type: record.BuiltinDeployment.Roles[step.Role].Type, Agent: claim.RoleAgentName(claim.Role(step.Role))})
			}
		}
		if err := r.records.PutPlan(ctx, tx, version, tasks, steps); err != nil {
			return err
		}
		stored, err := r.records.Plan(ctx, tx, f.issue, issue.Generation)
		if err != nil {
			return err
		}
		running, ok := stored.TaskOf("a")
		if !ok {
			return fmt.Errorf("the plan of %s at generation %d holds no task a", f.issue, issue.Generation)
		}
		if _, err := r.records.AssignTaskBranch(ctx, tx, running.ID); err != nil {
			return err
		}
		seeded, err := seedIssueAt(ctx, tx, r.records, issue, phase.Implementing)
		if err != nil {
			return err
		}
		return startRoles(ctx, tx, r.records, engine, seeded, []claim.Role{claim.RoleImplementer})
	}); err != nil {
		s.fail("seed the issue through the daemon's start path: %v", err)
	}
	if _, err := r.st.OpenTreeLifecycle(ctx, r.project, f.issue, treelifecycle.AuthorityWorkflow); err != nil {
		s.fail("open the lifecycle of %s: %v", f.issue, err)
	}
	f.generation = issue.Generation
	s.note("seeded %s in implementing on %s, plan version 1 (task a: the implementer; task b, waiting on a: the reviewer), its implementer %s started",
		f.issue, fullCheckoutRepository, f.implementer)
}

// taskTitle is the issue's title, which is also the text of its plan's task a.
func (f *fullCheckoutRun) taskTitle() string { return "full-checkout round-read proof: " + f.issue }

// plan is the owner's plan at version, as automatic_upgrade_live_test.go's upgradePlan gives it:
// task a, whose one step is the implementer's, and task b, which needs a. Version 1 gives b a step
// of the reviewer; every later version gives b a step of the implementer's role under a key of its
// own, whose agent the workflow names implementer-2, since a's agent holds the role's own name.
func (f *fullCheckoutRun) plan(version int) planmodel.Plan {
	followUp := planmodel.Step{Role: string(claim.RoleReviewer)}
	if version > 1 {
		followUp = planmodel.Step{Role: string(claim.RoleImplementer), Key: "followup"}
	}
	return planmodel.Plan{ArtifactID: upgradePlanDocument, Version: version, Tasks: []planmodel.Task{
		{ID: "a", Text: f.taskTitle(), Steps: []planmodel.Step{{Role: string(claim.RoleImplementer)}}},
		{ID: "b", Text: "full-checkout round-read proof: the work after " + f.issue, Needs: []string{"a"}, Steps: []planmodel.Step{followUp}},
	}}
}

// overrides is one boot of the daemon: the rig's API listener on its held socket, the worker
// stream on the run's held socket, the Sandbox runtime built from the daemon's configuration as the
// first-message pod proof builds it, which reads the daemon's own store, every pod told the one
// stream relay and the run's git origin, and the run's sweep. Both boots take it, so a pod launched
// under the first is handed the same addresses by the second.
func (f *fullCheckoutRun) overrides() overrides {
	r := f.r
	o := r.overrides()
	o.workflowTokens = f.tokens
	o.streamListen = heldSocketListen(f.streamSocket, f.streamPort)
	o.orphanSweep = fullCheckoutSweep
	o.runtime = func(ctx context.Context, listener *stream.Listener, _ string, _ appauth.Source, _ appauth.RoleApps,
		_ func(context.Context, string) (ghrepo.Repository, string, error), st *store.Store, _ func() []ghrepo.Repository) (runtime.Runtime, error) {
		rt, _, err := burstableLiveRuntime(ctx, r.cfg, f.rc, listener, f.leakAPI, slog.New(r.daemon), fullCheckoutRepository,
			func(opts *sandbox.Options) {
				opts.Agent = nil
				opts.Store = st
				opts.StreamURL = f.streamURL
				opts.GitBaseURL, opts.GitCA = f.origin.base, f.gitCA
			})
		return rt, err
	}
	return o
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
	files, err := f.asShim("sh", "-c", "git ls-files | wc -l")
	if err != nil || strings.TrimSpace(files) != strconv.Itoa(fullCheckoutFiles) {
		s.fail("git ls-files in %s counts %q tracked files (%v), where %d are wanted", ws, files, err, fullCheckoutFiles)
	}
	status, err := f.asShim("git", "status", "--porcelain", "--untracked-files=no")
	if err != nil || status != "" {
		s.fail("git status --porcelain --untracked-files=no in %s printed %q (%v), where the workspace is clean", ws, status, err)
	}
	s.note("pod %s (%s) runs the implementer in session file %s; the adoption took %s; the stand-in holds its first turn",
		f.pod.Name, f.pod.PodUID, held.SessionFile, took)
	s.note("the shim's workspace %s holds %d tracked files and is clean (git ls-files, git status), read as the shim runs its commands", ws, fullCheckoutFiles)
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
		if err != nil || len(fields) != 3 || (fields[2] != "true" && fields[2] != "false") {
			s.fail("the snapshot probe printed %q (%v), not its nanoseconds, the working copy's commit and whether it is empty", out, err)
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
	f.oneTurn(s)
	if holding := f.model.holdingTurns(); holding != 1 {
		s.fail("the stand-in holds %d turns, where it holds the implementer's first turn", holding)
	}
	held, ok := f.r.heldClaim(f.implementer)
	if !ok || held.State != string(supervise.StateWorking) || held.LastTurnStart == nil || !held.LastTurnStart.Equal(f.turnStart) {
		s.fail("the daemon lists the implementer %s, its last turn started %v, where it works in the turn started %s", held.State, held.LastTurnStart, f.turnStart)
	}
}

// oneTurn fails the step unless the stand-in was asked for the implementer's first turn alone, so
// no second task was sent, and no turn of the implementer ended in a provider error.
func (f *fullCheckoutRun) oneTurn(s *fullCheckoutStep) {
	if turns := f.model.turnsTaken(); turns != 1 {
		s.fail("the stand-in was asked for %d turns, where it was asked for the implementer's first turn alone", turns)
	}
	if errored := f.r.daemon.firstAfter(0, func(rec loggedRecord) bool {
		return rec.Message == providerErroredMessage && rec.Attrs["claim"] == string(f.implementer)
	}); errored != nil {
		s.fail("a turn of the implementer ended in a provider error: %+v", errored.Attrs)
	}
}

// planNamesASlot gives version 2 of the owner's plan, which names implementer-2, and waits for the
// round the daemon opens over the pod for it.
func (f *fullCheckoutRun) planNamesASlot(s *fullCheckoutStep) {
	f.heldTurnStands(s)
	f.watchmanCannotServe(s)
	if decline := f.decline(); decline != nil {
		s.fail("the issue holds a decline before the round, %+v, which would hold the round back", decline)
	}
	f.planMark = f.r.daemon.count()
	agent := f.nameSecondImplementer(s)
	round := supervise.PodRound(f.pod.PodUID)
	read := s.await(5*time.Minute, "the update round the plan's slot opens over the pod", func() (bool, string) {
		f.round = f.roundOnRecord()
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
		return (rec.Message == fullCheckoutKeptLine || rec.Message == podUpdateReplacedLine) && rec.Attrs["round"] == round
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
		return false, fmt.Sprintf("round %+v, the stand-in holding %d turns", f.roundOnRecord(), holding)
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
	// outcome, and every poll before it read the turn held (above).
	f.oneTurn(s)
	f.replaced(s, round, read, by, outcome.at.Sub(bound))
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
		decline = f.decline()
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
	case strings.Contains(readErr, timedOut) && snapshotCommand(command):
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

// snapshotCommand is whether command is the round read's snapshot of the working copy: a jj log of
// the workspace at @ that reads the working copy.
func snapshotCommand(command string) bool {
	return strings.Contains(command, " log -R ") && strings.Contains(command, " -r @ ") && !strings.Contains(command, "--ignore-working-copy")
}

// replaced reads the round's replacement of the pod, which passes the run: the read by the
// implementer found no work, no line kept the pod, the line came within the round's budget of its
// bound, and the pod is replaced by one built with the slot.
func (f *fullCheckoutRun) replaced(s *fullCheckoutStep, round, read, by string, fromBound time.Duration) {
	if read != "found no work" || by != string(claim.RoleImplementer) {
		s.fail("the round %s replaced the pod on a read by %q that %s, where the implementer's read finds no work", round, by, read)
	}
	if kept := f.r.daemon.firstAfter(0, func(rec loggedRecord) bool { return rec.Message == fullCheckoutKeptLine && rec.Attrs["round"] == round }); kept != nil {
		s.fail("the round %s was also kept: %+v", round, kept.Attrs)
	}
	if fromBound >= fullCheckoutRoundBudget+fullCheckoutSweep {
		s.fail("the round's outcome came %s after its bound, not within %s and a sweep", fromBound.Round(time.Second), fullCheckoutRoundBudget)
	}
	if decline := f.decline(); decline != nil && decline.Reason == pods.DeclineWorkspaceUnread && decline.PodUID == f.pod.PodUID {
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
	s.note("the implementer's read found no work and the round replaced the pod %s %s after its bound (an upper bound of the read's time; its lower bound is T_probe2 %s)",
		f.pod.PodUID, fromBound.Round(time.Second), f.report.TProbe2)
	s.note("the pod %s that replaced it is built with the slot %s", replacement.UID, agent)
}

// ---- reads ----------------------------------------------------------------------------------------

// awaitLine waits for the first daemon line after the record numbered from that matches want.
func (f *fullCheckoutRun) awaitLine(s *fullCheckoutStep, bound time.Duration, what string, from int, want func(loggedRecord) bool) loggedRecord {
	var found *loggedRecord
	s.await(bound, what, func() (bool, string) {
		found = f.r.daemon.firstAfter(from, want)
		return found != nil, fmt.Sprintf("round %+v, the stand-in holding %d turns", f.roundOnRecord(), f.model.holdingTurns())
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

// decline is the issue's row of idle_release_declines, nil where none is on record.
func (f *fullCheckoutRun) decline() *fullCheckoutDecline {
	var d fullCheckoutDecline
	if err := f.r.st.Pool().QueryRow(context.Background(), `select reason, pod_uid, checked_at from idle_release_declines where issue = $1`,
		f.issue).Scan(&d.Reason, &d.PodUID, &d.CheckedAt); err != nil {
		return nil
	}
	return &d
}

// roundOnRecord is the implementer's claim's update round on record.
func (f *fullCheckoutRun) roundOnRecord() upgradeRound {
	var round upgradeRound
	_ = f.r.st.Pool().QueryRow(context.Background(), `select update_round, update_reasons, update_opened_at from claims where token = $1`,
		string(f.implementer)).Scan(&round.Round, &round.Reasons, &round.OpenedAt)
	return round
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

// ---- the model stand-in ---------------------------------------------------------------------------

// fullCheckoutModel is the pods' model: it holds each turn of the task open, writing the answer's
// start at once and a ping every fullCheckoutPing, as a long model answer does, until the run lets
// it go at its end or the turn's request ends; Oh My Pi's own side questions it answers at once. So
// the implementer stays in its first turn from its start to the end of the run, and the stand-in
// counts the turns it was asked for, which a second task's send would add to. It reads no word of a
// prompt.
type fullCheckoutModel struct {
	url      string
	released chan struct{}

	mu      sync.Mutex
	turns   int
	holding int
}

// serveFullCheckoutModel starts the stand-in on loopback; the pods reach it through a relay. The
// run lets every held turn go before the server closes, since a close waits for every request.
func serveFullCheckoutModel(t *testing.T) *fullCheckoutModel {
	t.Helper()
	m := &fullCheckoutModel{released: make(chan struct{})}
	server := httptest.NewServer(m)
	t.Cleanup(server.Close)
	t.Cleanup(func() { close(m.released) })
	m.url = server.URL
	return m
}

func (m *fullCheckoutModel) ServeHTTP(w http.ResponseWriter, req *http.Request) {
	if req.Method != http.MethodPost {
		w.Header().Set("Content-Type", "application/json")
		_, _ = io.WriteString(w, `{"data":[]}`)
		return
	}
	body, _ := io.ReadAll(req.Body)
	if !strings.HasSuffix(req.URL.Path, "/v1/messages") {
		w.Header().Set("Content-Type", "application/json")
		_, _ = io.WriteString(w, `{"input_tokens":1000}`)
		return
	}
	if isSideQuestion(string(body)) {
		streamAnthropicText(w, rigModelProvider, "PROCEEDING")
		return
	}
	m.mu.Lock()
	m.turns++
	m.holding++
	m.mu.Unlock()
	defer func() {
		m.mu.Lock()
		m.holding--
		m.mu.Unlock()
	}()
	stream := anthropicHead(w, rigModelProvider+standinModelID)
	ticker := time.NewTicker(fullCheckoutPing)
	defer ticker.Stop()
	for {
		select {
		case <-m.released:
			anthropicTail(stream, "end_turn", anthropicText("The held turn ends here."))
			return
		case <-req.Context().Done():
			return
		case <-ticker.C:
			stream.Ping()
		}
	}
}

// turnsTaken is how many turns the stand-in was asked for.
func (m *fullCheckoutModel) turnsTaken() int {
	m.mu.Lock()
	defer m.mu.Unlock()
	return m.turns
}

// holdingTurns is how many turns the stand-in holds open now.
func (m *fullCheckoutModel) holdingTurns() int {
	m.mu.Lock()
	defer m.mu.Unlock()
	return m.holding
}
