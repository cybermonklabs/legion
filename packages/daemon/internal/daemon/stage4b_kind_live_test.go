// Stage 4b's tree on the kind rig (kind_tree_rig_live_test.go), which the kind job of ci.yaml runs:
// the whole daemon drives an issue tree on the Agent Sandbox runtime, its roles real Oh My Pi
// agents of the worker image under test in issue pods under gVisor, each pod's launcher dialling
// the daemon's worker stream at advertise_host, the kind network's gateway. Three tests hold the
// checkpoints, each on a rig of its own and run by a kind leg of its own, since one rig running
// all thirteen runs past the kind chain's budget. One subtest per checkpoint prints
// `CHECK <name>: PASS`, and in each test the first that fails ends the test, since every
// checkpoint reads the state the ones before it left. The checkpoints hold the checks of the
// deleted devbox script this replaces, scripts/e2e/stage4b-sandbox-tree.sh, in the sections of the
// same names.
//
// The trees: tree 1 is seeded in planning, its architect and planner launched into its pod by the
// boot. A second root is seeded in accepting on an open pull request, with two children filed
// under it in Dispatch, so the boot's first admission pass moves it to awaiting_children holding
// its acceptance; once both children are on the backlog it goes back to testing and is taken out
// of the workflow (awaiting_children). Two children filed under tree 1 then move it to
// awaiting_children too, holding its planning (a parent starts no phase while a Dispatch child of
// it is open, #4592), and take the cap's two slots, each in a pod and on a disk of its own, while
// tree 2, a root set todo, waits in the line; child 1 closed and child 2 parked free the slots,
// tree 2 takes one, and tree 1, back in planning, the other. Tree 1's planner completes planning
// through the `legion` tool, so its implementer starts in the same pod.
// TestStage4bSandboxTreeOnTheKindRigLive drives those trees, then ends one role's generation and
// loses its pod. The daemon's restarts start from the claims tree 1 and tree 2 hold at the end of
// it, seeded (newStage4bRunningTree), one test each: TestStage4bDaemonRestartsOnTheKindRigLive at
// the same addresses, and TestStage4bControllerRestartOnTheKindRigLive under `controller: daemon`.
// A restart that moves the listener's address or the worker stream is internal/runtime/sandbox's
// restage_test.go's (TestARoleToldAStaleDaemonURLGetsANewGenerationInTheSamePod and
// TestAnIssuePodDialingAStaleStreamIsReplacedAndEveryRoleResumesIntoTheNewPod). The model is the
// rig's stand-in, which answers every turn with a WAITING line and the turns a checkpoint scripts
// with a call of the tool the checkpoint names.
//
// What the devbox script judged in these checkpoints and this test does not, and why:
//
//   - What reads a production system, the operator's to prove: preflight, with its read of the
//     room the cluster's nodes have for the run's pods (no node count is asserted there or here);
//     the deployment's own pod block; the projected token's rotation; the bot logins GitHub records
//     for a head's committer and the check runs on it (github-credential); the autoscaler's node
//     release; and the operator-launched controller's own files on the devbox: its gh bundle and
//     the pull request state it reads with it, controller.stderr, github-credential.log, and the
//     operator's profile root it must leave alone (controller). This test reads the
//     daemon-launched controller's pod instead.
//   - What judges GitHub itself, which the rig's fake stands in for: the token read before a
//     refresh answering 401 once its lease expires (github-credential-refresh).
//   - What a real model's work makes, left to the tests that own it: a task subagent's gh and the
//     bash commands around it, the pull request's commits (none changing only .legion/), its head
//     and the implementer's completion recorded at it (github-credential); the MCP servers and the
//     extension the repository fixture adds to a session's report (full-agent; the fixture is
//     repository-configuration's); the hold of a tree the controller is told of, which the script
//     reaches through a spec and a plan a model writes (supervise's
//     TestLaunchFailuresRunOutIntoFailed and the daemon's
//     TestAControllerNoticeWaitsForALiveHolderOfTheControllerRoleThenGoesToItsRoleTopicOnce); and
//     the round after a parent's return from awaiting_children (awaiting_children): the tester's
//     run on the head merged with the base's tip, the head unmoved by it, the reviewer's approval,
//     the sign-off into retro and the implementer's retro, which admit's
//     TestTheReturnStartsTheHeldPhaseOrTesting (the return asks for no forward merge and counts no
//     round) and workflow's TestAnApprovalMovesTheIssueIntoAcceptingStartingNobody and
//     TestSignOffInAcceptingStartsRetro hold. The base commit the script makes during the wait is
//     that round's input alone.
//   - What belongs to a checkpoint this suite does not keep: issue-independence's memory hog,
//     pod-watch-verdict's control; the planner's and the implementer's sessions it records for
//     the resident checks; tree 2's planning, which spec-posted drives; and its part (c), whose
//     covers are the workflow's and supervise's own tests.
//
// The file is under the e2e tag only while the live-proof harness its rig builds on
// (kind_tree_rig_live_test.go's header) is: it leaves the tag when that harness does.
package daemon

import (
	"context"
	"encoding/base64"
	"encoding/json"
	"fmt"
	"maps"
	"net"
	"os"
	"os/exec"
	"path/filepath"
	"regexp"
	"slices"
	"sort"
	"strconv"
	"strings"
	"testing"
	"time"

	"github.com/sjawhar/legion/daemon/internal/api"
	"github.com/sjawhar/legion/daemon/internal/claim"
	"github.com/sjawhar/legion/daemon/internal/leakguard"
	"github.com/sjawhar/legion/daemon/internal/phase"
	"github.com/sjawhar/legion/daemon/internal/runtime"
	"github.com/sjawhar/legion/daemon/internal/runtime/sandbox"
	"github.com/sjawhar/legion/daemon/internal/supervise"
	"github.com/sjawhar/legion/daemon/internal/testwait"
)

// The daemon's own lines the checkpoints read.
const (
	stage4bProbePassed = "sandbox runtime: the worker image passed its probe"
	stage4bDeleted     = "sandbox runtime: deleted the closed issue's Sandbox and the role Secrets it owned"
	stage4bWritten     = "sandbox runtime: github credential written"
	stage4bRefreshed   = "sandbox runtime: github credential refreshed"
	stage4bStale       = "supervise: the process is alive at a stale address; replacing it with one at the current address"
	stage4bStaleHello  = "worker-stream: rejected hello (stale worker generation)"
	stage4bReported    = "capabilities: session reported"
	stage4bLaunched    = "supervise: launched"
	stage4bReturned    = "workflow: a parent's open children are finished, so it goes back to the step its return takes"
	// stage4bRetroOpened and stage4bRetroReported are the opening and the report of the retro
	// after a close (workflow's openRetroAfterClose and retroReported).
	stage4bRetroOpened   = "workflow: the retro after the close opened"
	stage4bRetroReported = "workflow: the retro after the close reported"
)

// The capability rows: those the image probe proves, and those each live session reports.
var (
	stage4bImageRows = []string{"eval-js", "eval-python", "browser", "lsp", "codegraph", "skills", "toolchain"}
	stage4bLiveRows  = []string{"subagents", "web-search", "mcp", "repository-extensions", "dispatch-envoy-tools", "github"}
)

// What the daemon's log may not hold: a token route, and a live capability row read open.
var (
	stage4bTokenRoute  = regexp.MustCompile(`/legion/v1/(gh-token|git-credential|provisioning-credential)`)
	stage4bLiveRowOpen = regexp.MustCompile(`^capability (subagents|web-search|mcp|repository-extensions|dispatch-envoy-tools|github) is open`)
)

// stage4bLive is one run: the rig, the trees, and what one checkpoint reads for the next.
type stage4bLive struct {
	*kindTreeRig
	tree1, tree2, child1, child2  string
	rootPod, child1Pod, child2Pod string
	// accepting is the root seeded in accepting, and child3 and child4 the children filed under it
	// (awaiting_children).
	accepting, child3, child4 string
}

// TestStage4bSandboxTreeOnTheKindRigLive drives tree 1 and its children through the checkpoints of
// the stage 4b proof up to one role's end and its pod's loss, each a subtest, with the root seeded
// in accepting through awaiting_children before them. The daemon's restarts are the other tests',
// each on a rig of its own: one rig running all thirteen checkpoints runs past the kind chain's
// budget, and with the controller's restart this test's leg took 21.8 minutes in CI runs
// 44816526076 to 44868985209, 3.2 of them that restart. awaiting_children adds about four minutes
// to the leg, an estimate until a CI run measures it: two refused sign-offs, the release of the
// one child that ran, and the tester's launch in the root's pod and its first turn, beside the
// accepting root's pod and its child's starting at the boot with tree 1's.
func TestStage4bSandboxTreeOnTheKindRigLive(t *testing.T) {
	// Not parallel: it sets environment variables of the whole process (fixtureenv.Live, t.Setenv).
	// A token lives seventeen minutes, so the daemon's refresh, which comes at least fifteen
	// minutes before a lease's expiry, comes inside the run. A quiet pod is kept thirty minutes,
	// past the test's -timeout, so no idle release takes a pod a checkpoint reads. The cap is two:
	// tree 1's two children fill it while tree 1 waits on them, and tree 2 waits in the line; and
	// at most three issue pods run at once, which is what the kind node holds.
	rig := newKindTreeRig(t, kindTreeOptions{prefix: "SB", admissionCap: 2, tokenLifetime: 17 * time.Minute, idleMinutes: 30})
	r := &stage4bLive{kindTreeRig: rig}
	r.tree1 = r.seedRoot("stage 4b tree 1", phase.Planning, claim.RolePlanner)
	r.branch(r.tree1)
	// The accepting root's two children are filed and set todo before the boot, so the boot's
	// listing records both and its first admission pass sees both at once: a pass between two
	// todo events would move the root holding one child, and its notice would name that one alone.
	r.accepting = r.seedRoot("stage 4b accepting root", phase.Accepting)
	r.child3 = r.newIssue("stage 4b accepting root child 3: open while its root waits on its children", r.accepting)
	r.child4 = r.newIssue("stage 4b accepting root child 4: the last open child, whose move to the backlog ends the wait", r.accepting)
	r.setStatus(r.child3, "todo")
	r.setStatus(r.child4, "todo")
	r.boot()
	r.checkpoint("boot", r.bootCheck)
	r.checkpoint("advertise-host", r.advertiseHost)
	r.checkpoint("awaiting_children", r.awaitingChildren)
	r.checkpoint("issue-independence", r.issueIndependence)
	r.checkpoint("child-release", r.childRelease)
	r.checkpoint("github-credential", r.githubCredential)
	r.checkpoint("github-credential-refresh", r.githubCredentialRefresh)
	r.checkpoint("full-agent", r.fullAgent)
	r.checkpoint("kill-role-resume", r.killRoleResume)
	r.checkpoint("fence", r.fence)
	r.checkpoint("pod-shape", r.podShape)
}

// TestStage4bDaemonRestartsOnTheKindRigLive restarts the daemon over a running tree at the same
// addresses.
func TestStage4bDaemonRestartsOnTheKindRigLive(t *testing.T) {
	// Not parallel: it sets environment variables of the whole process (fixtureenv.Live, t.Setenv).
	r := newStage4bRunningTree(t)
	r.checkpoint("restart-mid-tree", r.restartMidTree)
}

// TestStage4bControllerRestartOnTheKindRigLive restarts the daemon over a running tree under
// `controller: daemon`, a restart that reads nothing of the tree.
func TestStage4bControllerRestartOnTheKindRigLive(t *testing.T) {
	// Not parallel: it sets environment variables of the whole process (fixtureenv.Live, t.Setenv).
	r := newStage4bRunningTree(t)
	r.checkpoint("controller", r.controllerCheck)
}

// newStage4bRunningTree brings up a rig and boots the daemon on the claims
// TestStage4bSandboxTreeOnTheKindRigLive's tree holds when the daemon's restarts begin: tree 1 in
// implementing, its architect, planner and implementer in its pod, and tree 2 promoted from the
// line, its architect in a pod of its own, each registered. Tree 1's planner and implementer are
// seeded mid-launch beside its architect (seedRoot), and tree 2 is filed and set todo after the
// boot, as issue-independence files it, so admission's promotion starts its architect. The first
// checkpoint of each test reads the live claims at once, so the four are waited for here.
func newStage4bRunningTree(t *testing.T) *stage4bLive {
	// A quiet pod is kept thirty minutes, past each test's -timeout: the seeded roles take no
	// turn, and the checkpoints read their pods for longer than the default ten minutes.
	r := &stage4bLive{kindTreeRig: newKindTreeRig(t, kindTreeOptions{prefix: "SB", admissionCap: 3, idleMinutes: 30})}
	r.tree1 = r.seedRoot("stage 4b tree 1", phase.Implementing, claim.RolePlanner, claim.RoleImplementer)
	r.branch(r.tree1)
	r.boot()
	r.tree2 = r.newIssue("stage 4b tree 2", "")
	r.setStatus(r.tree2, "todo")
	for _, role := range []claim.Role{claim.RoleArchitect, claim.RolePlanner, claim.RoleImplementer} {
		r.awaitLive(r.tree1, role)
	}
	r.awaitLive(r.tree2, claim.RoleArchitect)
	r.note("%s in implementing runs its architect, planner and implementer; %s runs its architect", r.tree1, r.tree2)
	return r
}

// boot: the daemon boots on the run's file, which `legion config check` accepts, its image probe
// passes, and its capability report carries the probe's verdict on every image row, every one
// present; every live row is unchecked until a session reports; the only open rows are secrets,
// and pool-capacity where the pool had no room for the probe; and the daemon's state_dir holds no
// workspaces directory under the Sandbox runtime, which provisions every workspace in its pod.
func (r *stage4bLive) bootCheck() {
	t := r.t
	// The daemon probes its image before its API serves, and the rig's boot returns only once the
	// API answers, so the pass is already in the log: it is read there rather than waited for.
	probe := r.lastLog(func(l loggedRecord) bool { return l.Message == stage4bProbePassed })
	if probe == nil {
		t.Fatalf("the daemon logged no %q before its API served", stage4bProbePassed)
	}
	r.note("image probe: %v", probe.Attrs)
	var state kindState
	r.await("the capability report to carry the probe's verdict on every image row", time.Minute, kindPoll, func() bool {
		state = r.state()
		return !slices.ContainsFunc(state.Capabilities, func(row kindCapability) bool {
			return slices.Contains(stage4bImageRows, row.Name) && row.Status == "unchecked"
		})
	})
	rows := map[string]string{}
	var open []string
	for _, row := range state.Capabilities {
		rows[row.Name] = row.Status + ": " + row.Detail
		if row.Status == "open" {
			open = append(open, row.Name)
		}
		switch {
		case slices.Contains(stage4bImageRows, row.Name) && row.Status != "present":
			t.Errorf("the image row %s reads %s %q after the image probe passed, not present", row.Name, row.Status, row.Detail)
		case slices.Contains(stage4bLiveRows, row.Name) && (row.Status != "unchecked" || !strings.HasPrefix(row.Detail, "no session has reported yet (")):
			t.Errorf("the live row %s reads %s %q, not unchecked awaiting the first session's report", row.Name, row.Status, row.Detail)
		}
	}
	for _, name := range append(slices.Clone(stage4bImageRows), stage4bLiveRows...) {
		if _, ok := rows[name]; !ok {
			t.Errorf("the capability report has no row %s", name)
		}
	}
	sort.Strings(open)
	if !slices.Equal(open, []string{"secrets"}) && !slices.Equal(open, []string{"pool-capacity", "secrets"}) {
		t.Errorf("the open capabilities are %v, not secrets with or without pool-capacity", open)
	}
	if _, err := os.Stat(r.cfg.StateDir + "/workspaces"); err == nil {
		t.Errorf("the daemon's state_dir has a workspaces/ directory under the Sandbox runtime")
	}
	checked, err := stage4bRun(r.legion, "config", "check", "--config", r.configPath)
	if err != nil || !strings.Contains(checked, "Config OK: project="+r.cfg.Project) {
		t.Errorf("legion config check refused the run's file: %q (%v)", checked, err)
	}
	r.note("capabilities at boot: every image row present, every live row unchecked; open: %v", open)
}

// advertise-host: the daemon's file binds every interface and advertises the kind network's
// gateway. Both its listeners answer on loopback and at the gateway; every issue pod the watch has
// seen ready keeps the pod shape (stage4bPodShape), its launcher dialling the worker stream at
// advertise_host among it, and each seeded root's architect, tree 1's and the accepting root's,
// registered from such a pod; a recorded pod whose launcher dials the bound address instead departs
// from the pod shape; and `legion config check` refuses the file with advertise_host dropped, and
// with a loopback bind beside it, each naming bind.
func (r *stage4bLive) advertiseHost() {
	t := r.t
	for _, port := range []int{r.apiPort, r.streamPort} {
		for _, host := range []string{"127.0.0.1", r.kind.Gateway} {
			conn, err := net.DialTimeout("tcp", net.JoinHostPort(host, strconv.Itoa(port)), 5*time.Second)
			if err != nil {
				t.Fatalf("port %d does not answer on %s, so it does not listen on every interface: %v", port, host, err)
			}
			conn.Close()
		}
	}
	architect := r.awaitLive(r.tree1, claim.RoleArchitect)
	accepting := r.awaitLive(r.accepting, claim.RoleArchitect)
	stream := r.stream()
	var pods map[string]kindPod
	var streams map[string]string
	r.await("the pod watch to record the architects' pods ready", time.Minute, kindPoll, func() bool {
		pods, streams = r.watch.recorded()
		_, one := pods[architect.Locator.Sandbox.PodUID]
		_, other := pods[accepting.Locator.Sandbox.PodUID]
		return one && other
	})
	for uid, pod := range pods {
		for _, departure := range stage4bPodShape(pod, r.shape(streams[uid])) {
			t.Errorf("%s", departure)
		}
	}
	r.note("%d pods seen ready keep the pod shape; %s's architect registered (%s) from pod %s and %s's (%s) from pod %s, each launcher dialling %s",
		len(pods), r.tree1, architect.State, architect.Locator.Sandbox.Name, r.accepting, accepting.State, accepting.Locator.Sandbox.Name, stream)
	wrong := pods[architect.Locator.Sandbox.PodUID]
	wrong.Spec.Containers = slices.Clone(wrong.Spec.Containers)
	for i, container := range wrong.Spec.Containers {
		argv := slices.Clone(container.Command)
		if j := slices.Index(argv, "--connect"); j >= 0 && j+1 < len(argv) {
			argv[j+1] = fmt.Sprintf("tcp://0.0.0.0:%d", r.streamPort)
		}
		wrong.Spec.Containers[i].Command = argv
	}
	want := fmt.Sprintf("launcher dials tcp://0.0.0.0:%d, not advertise_host at %s", r.streamPort, stream)
	if verdict := strings.Join(stage4bPodShape(wrong, r.shape(stream)), "; "); !strings.Contains(verdict, want) {
		t.Errorf("the pod shape did not refuse a pod told --connect tcp://0.0.0.0:%d: %q", r.streamPort, verdict)
	}
	file, err := os.ReadFile(r.configPath)
	if err != nil {
		t.Fatal(err)
	}
	for _, refusal := range []struct{ edit, want string }{
		{regexp.MustCompile(`(?m)^advertise_host: .*\n`).ReplaceAllString(string(file), ""), "bind 0.0.0.0 is not an address a pod can reach"},
		{regexp.MustCompile(`(?m)^bind: .*$`).ReplaceAllString(string(file), "bind: 127.0.0.1"), "bind 127.0.0.1 is loopback, where no pod reaches the worker stream"},
	} {
		path := r.configPath + ".refused"
		if err := os.WriteFile(path, []byte(refusal.edit), 0o600); err != nil {
			t.Fatal(err)
		}
		out, err := stage4bRun(r.legion, "config", "check", "--config", path)
		if err == nil || !strings.Contains(out, refusal.want) {
			t.Errorf("legion config check answered %q (%v) for the edited file, want a refusal naming %q", out, err, refusal.want)
		}
		r.note("legion config check refused the edited file: %s", out)
	}
}

// awaiting_children (#4592's checkpoint of the devbox script's children-first-acceptance): no
// phase of a parent starts while an open Dispatch child stands under it, and a parent in accepting
// does not wait there for its children. The root seeded in accepting has two children filed under
// it, todo, before the boot; the boot's listing records both under its live tree (admission's
// recordChildUnderLiveTree path), one takes the cap's free slot and runs its planner in a pod of
// its own, and the other waits in the line. The first admission pass moves the root to
// awaiting_children holding its acceptance: no slot, in admission.blocked with both children and
// in admission.held as awaiting_children, in neither admission.active nor admission.waiting, and
// Dispatch in_progress; its architect is told once, by an awaiting-children notice naming the held
// start of accepting and both children. The architect's sign_off, which the stand-in scripts, is
// refused WAITING_ON_CHILDREN naming both open children, and the root stays in awaiting_children;
// after one child moves to the backlog the next refusal names the other alone. Each child the
// proof human moves to the backlog leaves the workflow, done in the daemon's record, with no
// Sandbox, pod or disk, the one that ran with its planner suspended. Once both are on the backlog
// the admission pass takes the root back to testing in place of the acceptance it held, logged
// once, and the tester it starts in the root's pod is given a task that names that held start and
// asks for the round on the head merged with the tip of the pull request's base branch. The round
// itself is a real tester's and reviewer's work (this file's header). The root is then taken out
// of the workflow from the operator shell (`legion issue status … backlog`), which frees its slot
// and its pod for issue-independence.
func (r *stage4bLive) awaitingChildren() {
	t := r.t
	root, children := r.accepting, []string{r.child3, r.child4}
	architect := r.awaitLive(root, claim.RoleArchitect)
	var state kindState
	blockedByBoth := func() bool {
		for _, blocked := range state.Admission.Blocked {
			if blocked.Issue == root && slices.Contains(blocked.BlockedBy, r.child3) && slices.Contains(blocked.BlockedBy, r.child4) {
				return true
			}
		}
		return false
	}
	// The child that takes the cap's free slot starts; the other waits in the line, open all the
	// same, so exactly one of them stands in admission.waiting once the pass has placed both.
	r.await(root+" to leave accepting for awaiting_children, held by "+r.child3+" and "+r.child4, 5*time.Minute, kindPoll, func() bool {
		state = r.state()
		oneWaits := slices.Contains(state.Admission.Waiting, r.child3) != slices.Contains(state.Admission.Waiting, r.child4)
		return state.Issues[root].Phase == string(phase.AwaitingChildren) && blockedByBoth() && oneWaits
	})
	var held []string
	for _, h := range state.Admission.Held {
		if h.Issue == root {
			held = append(held, h.Reason)
		}
	}
	if slices.Contains(state.Admission.Active, root) || slices.Contains(state.Admission.Waiting, root) || !slices.Equal(held, []string{"awaiting_children"}) {
		t.Errorf("%s in awaiting_children reads active %v, waiting %v, held %v, want no slot, no place in the line and held as awaiting_children",
			root, state.Admission.Active, state.Admission.Waiting, held)
	}
	r.await("the daemon's in_progress status for "+root+" on the Dispatch board", 2*time.Minute, kindPoll, func() bool { return r.dispatchStatus(root) == "in_progress" })
	ran, waited := r.child3, r.child4
	if slices.Contains(state.Admission.Waiting, r.child3) {
		ran, waited = r.child4, r.child3
	}
	planner := r.awaitLive(ran, claim.RolePlanner)
	if now := r.state().Issues[ran].Phase; planner.Tree != root || now != string(phase.Planning) {
		t.Errorf("%s's planner runs under tree %q with the child in %s, want under %s in planning", ran, planner.Tree, now, root)
	}
	r.assertOwnDisk(planner.Locator.Sandbox.Name)
	r.assertClaimEndpoints(planner)

	notice := root + " is in awaiting_children, holding the start of accepting"
	r.await("the awaiting-children notice to reach "+root+"'s architect", 5*time.Minute, kindSlowPoll, func() bool { return len(r.turnsWith(time.Time{}, notice)) > 0 })
	told := r.turnsWith(time.Time{}, notice)
	if len(told) != 1 || !strings.Contains(told[0].turn, r.child3) || !strings.Contains(told[0].turn, r.child4) {
		turns := make([]string, len(told))
		for i, seen := range told {
			turns[i] = seen.turn
		}
		t.Errorf("%s's architect took %d awaiting-children notices, want one naming %s and %s: %q", root, len(told), r.child3, r.child4, turns)
	}
	refusedNaming := func(since time.Time, open []string) bool {
		want := slices.Sorted(slices.Values(open))
		return slices.ContainsFunc(r.model.requests(since, "WAITING_ON_CHILDREN"), func(seen kindSeen) bool {
			return slices.ContainsFunc(stage4bRefusedChildren(seen.body), func(named []string) bool { return slices.Equal(named, want) })
		})
	}
	signOff := func(label string, open ...string) {
		since := time.Now()
		marker := "Kind proof acceptance operation " + label + " " + root
		r.model.callOn(func(seen kindSeen) bool { return strings.Contains(seen.turn, marker) }, "legion", map[string]any{"op": "sign_off", "issue": root})
		r.send(architect.Session, marker+": sign off "+root+" now.")
		r.await(fmt.Sprintf("the daemon to refuse %s's sign_off WAITING_ON_CHILDREN naming %v", root, open), 5*time.Minute, kindSlowPoll, func() bool { return refusedNaming(since, open) })
		if now := r.state().Issues[root].Phase; now != string(phase.AwaitingChildren) {
			t.Errorf("%s is %s after the refused sign_off, want it still in awaiting_children", root, now)
		}
	}
	signOff("first", children...)
	r.setStatus(waited, "backlog")
	r.awaitLeft(waited, "")
	signOff("again", ran)
	since := time.Now()
	r.setStatus(ran, "backlog")

	r.await(root+" to go back to testing once neither child is open", 5*time.Minute, kindPoll, func() bool {
		return r.state().Issues[root].Phase == string(phase.Testing)
	})
	if returned := r.logged(stage4bReturned, map[string]string{"issue": root, "held": string(phase.Accepting), "to": string(phase.Testing)}); len(returned) != 1 {
		t.Errorf("the daemon logged %q for %s with held=accepting to=testing %d times, want once", stage4bReturned, root, len(returned))
	}
	tester := r.awaitLive(root, claim.RoleTester)
	if tester.Locator.Sandbox.PodUID != architect.Locator.Sandbox.PodUID {
		t.Errorf("%s's tester runs in pod uid %s, not its issue's pod %s", root, tester.Locator.Sandbox.PodUID, architect.Locator.Sandbox.PodUID)
	}
	task := []string{"Issue: " + root + ". Phase: testing.", "starts testing in place of the start of accepting it held",
		"Test the head merged with the tip of the pull request's base branch"}
	r.await("the tester's task after the wait to name the start it held and the base-merge round", 5*time.Minute, kindSlowPoll, func() bool {
		return len(r.turnsWith(since, task...)) > 0
	})
	r.awaitLeft(ran, planner.Locator.Sandbox.Name)
	r.note("%s held its acceptance in awaiting_children while %s and %s were open, refused two sign-offs naming the children still open, and went back to testing in place of the acceptance once both were on the backlog; its tester runs in pod %s",
		root, r.child3, r.child4, tester.Locator.Sandbox.Name)

	if out, err := stage4bRun(r.legion, "issue", "status", root, "backlog", "--operator-token-file", filepath.Join(r.work, "operator-token"), "--config", r.configPath); err != nil {
		t.Fatalf("legion issue status %s backlog from the operator shell: %v %s", root, err, out)
	}
	r.await(root+" to leave the workflow and Dispatch to show it in backlog", 2*time.Minute, kindPoll, func() bool {
		return !slices.Contains(r.state().Admission.Active, root) && r.dispatchStatus(root) == "backlog"
	})
}

// awaitLeft waits until child, moved to the backlog, has left the workflow: done in the daemon's
// record, with no Sandbox or pod, and with no disk of pod where it ran in one. A child that ran
// has its planner suspended, as a park leaves it.
func (r *stage4bLive) awaitLeft(child, pod string) {
	r.await(child+" to leave the workflow", 5*time.Minute, kindPoll, func() bool { return r.state().Issues[child].Phase == string(phase.Done) })
	if pod == "" {
		r.await(child+" to have no Sandbox and no pod", 5*time.Minute, kindSlowPoll, func() bool {
			out, err := r.kubectl("get", "sandboxes,pods", "-l", "legion.dev/project="+r.project+",legion.dev/issue="+child, "-o", "name")
			return err == nil && strings.TrimSpace(out) == ""
		})
		return
	}
	r.await(child+"'s park to suspend its planner", 5*time.Minute, kindPoll, func() bool {
		held, ok := r.claimOf(child, claim.RolePlanner)
		return ok && held.State == string(supervise.StateSuspended)
	})
	r.awaitReleased(child, pod)
}

// turnsWith is every Messages request since since whose turn, the messages after its last
// assistant message, carries each of needles: the turn of the session that was handed them, not
// a later request that carries them in its history.
func (r *stage4bLive) turnsWith(since time.Time, needles ...string) []kindSeen {
	return slices.DeleteFunc(r.model.requests(since, needles...), func(seen kindSeen) bool {
		return slices.ContainsFunc(needles, func(needle string) bool { return !strings.Contains(seen.turn, needle) })
	})
}

// assertClaimEndpoints holds the Oh My Pi of held's role to the run's own services: its
// environment names the Dispatch, the Envoy listener, the NATS and the daemon the run's file hands
// the pods, and carries no Anthropic key, so a turn off the operator route or a pod reaching
// another rig would not pass for this run.
func (r *stage4bLive) assertClaimEndpoints(held api.OperatorClaim) {
	env, err := r.agentEnviron(held.Locator.Sandbox.Name, held.Role)
	if err != nil {
		r.t.Errorf("no readable Oh My Pi environment in %s's %s namespaces: %v", held.Issue, held.Role, err)
		return
	}
	for name, want := range map[string]string{"DISPATCH_URL": r.dispatchURL, "ENVOY_URL": r.listenerURL, "ENVOY_NATS_URL": r.natsURL,
		"LEGION_DAEMON_URL": fmt.Sprintf("http://%s:%d", r.kind.Gateway, r.apiPort)} {
		if got, _ := envValue(env, name); got != want {
			r.t.Errorf("%s's %s in pod %s has %s=%s, want %s", held.Issue, held.Role, held.Locator.Sandbox.Name, name, got, want)
		}
	}
	if slices.ContainsFunc(env, func(line string) bool { return strings.HasPrefix(line, "ANTHROPIC_API_KEY=") }) {
		r.t.Errorf("%s's %s in pod %s has ANTHROPIC_API_KEY in its Oh My Pi's environment", held.Issue, held.Role, held.Locator.Sandbox.Name)
	}
}

// issue-independence: while tree 1's planner holds, two children filed under tree 1 and set todo
// are entered by the daemon under the live tree, each its planner in an issue pod of its own, its
// Oh My Pi on the run's own services. Their opening moves tree 1 to awaiting_children holding its
// planning (#4592): tree 1 gives its slot back, so the two children hold the whole cap of two, and
// tree 2, set todo, waits in the line. The three pods, the root's still running its architect,
// are Running with no affinity, each its own disk Bound and owned by the pod, and no pod lists
// another issue's workspace, each way. Where the pods landed is noted and no node count is
// asserted. Tree 1's planning, which the devbox script's issue-independence completed here,
// completes once tree 1 is back in planning (child-release).
func (r *stage4bLive) issueIndependence() {
	t := r.t
	r.awaitLive(r.tree1, claim.RolePlanner)
	r.child1 = r.newIssue("stage 4b tree 1 child 1: closed done", r.tree1)
	r.child2 = r.newIssue("stage 4b tree 1 child 2: parked in backlog", r.tree1)
	r.setStatus(r.child1, "todo")
	r.setStatus(r.child2, "todo")
	for _, child := range []string{r.child1, r.child2} {
		held := r.awaitLive(child, claim.RolePlanner)
		if held.Tree != r.tree1 {
			t.Fatalf("the daemon records %s's planner under tree %q, not %s", child, held.Tree, r.tree1)
		}
		r.assertClaimEndpoints(held)
	}
	r.tree2 = r.newIssue("stage 4b tree 2", "")
	r.setStatus(r.tree2, "todo")
	r.await("the cap full of tree 1's two children, tree 1 waiting on them and tree 2 in the line", 5*time.Minute, kindPoll, func() bool {
		state := r.state()
		active := slices.Sorted(slices.Values(state.Admission.Active))
		want := slices.Sorted(slices.Values([]string{r.child1, r.child2}))
		return state.Admission.Cap == 2 && slices.Equal(active, want) && slices.Equal(state.Admission.Waiting, []string{r.tree2}) &&
			state.Issues[r.tree1].Phase == string(phase.AwaitingChildren)
	})
	architect, _ := r.claimOf(r.tree1, claim.RoleArchitect)
	one, _ := r.claimOf(r.child1, claim.RolePlanner)
	two, _ := r.claimOf(r.child2, claim.RolePlanner)
	r.rootPod, r.child1Pod, r.child2Pod = architect.Locator.Sandbox.Name, one.Locator.Sandbox.Name, two.Locator.Sandbox.Name
	pods := []string{r.rootPod, r.child1Pod, r.child2Pod}
	if distinct := slices.Compact(slices.Sorted(slices.Values(pods))); len(distinct) != 3 {
		t.Fatalf("tree 1's root and children do not run in three pods: %v", pods)
	}
	disks := map[string]bool{}
	nodes := map[string]bool{}
	for _, name := range pods {
		pod, err := r.pod(name)
		if err != nil {
			t.Fatalf("read pod %s: %v", name, err)
		}
		if pod.Status.Phase != "Running" || (len(pod.Spec.Affinity) > 0 && string(pod.Spec.Affinity) != "null") {
			t.Errorf("pod %s is %s with affinity %s, want Running with none", name, pod.Status.Phase, pod.Spec.Affinity)
		}
		nodes[pod.Spec.NodeName] = true
		disk := r.assertOwnDisk(name)
		disks[disk] = true
	}
	if len(disks) != 3 {
		t.Errorf("the three issue pods' disks are not three: %v", disks)
	}
	for _, pair := range []struct {
		own        string
		ownRole    claim.Role
		other      string
		otherRole  claim.Role
		otherIssue string
	}{
		{r.rootPod, claim.RoleArchitect, r.child1Pod, claim.RolePlanner, r.child1},
		{r.child1Pod, claim.RolePlanner, r.rootPod, claim.RoleArchitect, r.tree1},
	} {
		path := "/legion/workspaces/" + r.repo.Slug() + "/" + strings.ToLower(pair.otherIssue)
		if out, err := r.roleExec(pair.other, pair.otherRole, "ls", path); err != nil {
			t.Fatalf("%s's own workspace %s is not in its pod %s: %v %s", pair.otherIssue, path, pair.other, err, out)
		}
		out, err := r.roleExec(pair.own, pair.ownRole, "ls", path)
		if err == nil || !strings.Contains(out+err.Error(), "No such file or directory") {
			t.Errorf("pod %s lists %s's workspace %s, or fails for another reason than its absence: %v %s", pair.own, pair.otherIssue, path, err, out)
		}
	}
	r.note("tree 1 (%s) waits in awaiting_children on its children %s and %s; the three run in pods %v on nodes %v (no node count is asserted), each on a disk of its own; tree 2 (%s) waits",
		r.tree1, r.child1, r.child2, pods, slices.Sorted(maps.Keys(nodes)), r.tree2)
}

// assertOwnDisk holds pod's disk, <pod>-issue, Bound and owned by the pod itself, and returns
// its uid.
func (r *stage4bLive) assertOwnDisk(pod string) string {
	out, err := r.kubectl("get", "pvc", pod+"-issue", "-o", `jsonpath={.status.phase} {.metadata.uid} {.metadata.ownerReferences[?(@.controller==true)].kind}/{.metadata.ownerReferences[?(@.controller==true)].name}`)
	fields := strings.Fields(out)
	if err != nil || len(fields) != 3 || fields[0] != "Bound" || fields[2] != "Pod/"+pod {
		r.t.Fatalf("pod %s's disk %s-issue reads %q (%v), want Bound and owned by the pod", pod, pod, out, err)
	}
	return fields[1]
}

// child-release: child 1, which ran and had no retro, closed done opens the retro after its close,
// logged once: its implementer runs it in the child's pod, which is kept until the retro is
// reported (workflow's openRetroAfterClose), and the stand-in reports it on the turn the retro's
// task starts, through the `legion` tool's handoff_complete with the plan's rating. Child 1 is then
// released while its parent waits on its children: every claim of it is retired keeping its
// session, its Sandbox is deleted, logged once, its pod goes and its disk with it, and no lost
// volume is reported; the root's Sandbox stays Running, its own disk Bound and its pod the same.
// Child 2 parked in backlog leaves no Sandbox, pod or disk either, and opens no retro, since a
// backlog is no close. The two slots go, and tree 2, first in the line, takes one. With neither
// child open, tree 1 goes back to planning, the start it held (#4592), logged once, and takes the
// other slot. Its planner, handed that start, completes planning through the `legion` tool, naming
// the plan record written under its session, and its implementer starts in the same pod.
func (r *stage4bLive) childRelease() {
	t := r.t
	root, err := r.pod(r.rootPod)
	if err != nil {
		t.Fatal(err)
	}
	lost := len(r.logs(func(l loggedRecord) bool { return strings.Contains(l.Message, "volume was lost") }))
	if n := len(r.logged(stage4bDeleted, map[string]string{"issue": r.child1})); n != 0 {
		t.Fatalf("the daemon deleted %s's Sandbox before its done", r.child1)
	}
	retroTask := []string{"Issue: " + r.child1 + ". Phase: retro.", "Report the retro with the legion tool's handoff_complete"}
	r.model.callOn(func(seen kindSeen) bool {
		return !slices.ContainsFunc(retroTask, func(needle string) bool { return !strings.Contains(seen.turn, needle) })
	}, "legion", map[string]any{"op": "handoff_complete", "summary": "The retro of " + r.child1 + ", closed done.",
		"plan_rating": 5, "plan_reason": "The plan fit the closed child's work."})
	r.setStatus(r.child1, "done")
	r.await("the daemon to open "+r.child1+"'s retro after the close", time.Minute, kindSlowPoll, func() bool {
		return len(r.logged(stage4bRetroOpened, map[string]string{"issue": r.child1})) > 0
	})
	agent := string(r.token(r.child1, claim.RoleImplementer))
	if opened := r.logged(stage4bRetroOpened, map[string]string{"issue": r.child1, "agent": agent, "running": "false"}); len(opened) != 1 {
		t.Errorf("the daemon logged %q for %s with agent %s and running false %d times, want once", stage4bRetroOpened, r.child1, agent, len(opened))
	}
	r.await(r.child1+"'s implementer to report the retro after the close", kindTreeWait, kindSlowPoll, func() bool {
		return len(r.logged(stage4bRetroReported, map[string]string{"issue": r.child1, "agent": agent})) > 0
	})
	r.awaitReleased(r.child1, r.child1Pod)
	mode, err := r.kubectl("get", "sandbox", r.rootPod, "-o", "jsonpath={.spec.operatingMode}")
	if err != nil || (mode != "" && mode != "Running") {
		t.Errorf("the root's Sandbox %s is %q (%v) after %s's release, want Running", r.rootPod, mode, err, r.child1)
	}
	r.assertOwnDisk(r.rootPod)
	if now, err := r.pod(r.rootPod); err != nil || now.Metadata.UID != root.Metadata.UID {
		t.Errorf("the root's pod %s changed from uid %s across %s's release: %+v %v", r.rootPod, root.Metadata.UID, r.child1, now.Metadata, err)
	}
	// The daemon logs the deletion once the API server has answered it, so the line can land a
	// moment after the Sandbox, the pod and the disk read gone (CI run 44656539661: 02:17:01.77,
	// after the read above returned).
	r.await("the daemon to log its deletion of "+r.child1+"'s Sandbox", time.Minute, kindSlowPoll, func() bool {
		return len(r.logged(stage4bDeleted, map[string]string{"issue": r.child1})) > 0
	})
	if n := len(r.logged(stage4bDeleted, map[string]string{"issue": r.child1})); n != 1 {
		t.Errorf("the daemon logged %q for %s %d times, want once", stage4bDeleted, r.child1, n)
	}
	if now := len(r.logs(func(l loggedRecord) bool { return strings.Contains(l.Message, "volume was lost") })); now != lost {
		t.Errorf("the daemon reported a lost volume across %s's release", r.child1)
	}
	retired := 0
	for _, held := range r.d.claims() {
		if held.Issue != r.child1 {
			continue
		}
		retired++
		if held.State != "retired" || held.Session == "" || held.SessionFile == "" {
			t.Errorf("%s's claim %s is %s with session %q at %q after its done, want retired with its session kept", r.child1, held.Token, held.State, held.Session, held.SessionFile)
		}
	}
	if retired == 0 {
		t.Errorf("the operator's listing holds no claim of %s after its done, want each one retired with its session kept", r.child1)
	}
	planner := r.awaitLive(r.tree1, claim.RolePlanner)
	since := time.Now()
	r.setStatus(r.child2, "backlog")
	r.awaitReleased(r.child2, r.child2Pod)
	if opened := r.logged(stage4bRetroOpened, map[string]string{"issue": r.child2}); len(opened) != 0 {
		t.Errorf("the daemon opened a retro after the close of %s, which moved to the backlog: %+v", r.child2, opened)
	}
	r.await("tree 2 to take a slot the two children freed, and tree 1 back in planning the other", 5*time.Minute, kindPoll, func() bool {
		state := r.state()
		return slices.Contains(state.Admission.Active, r.tree2) && !slices.Contains(state.Admission.Waiting, r.tree2) &&
			slices.Contains(state.Admission.Active, r.tree1) && state.Issues[r.tree1].Phase == string(phase.Planning)
	})
	if returned := r.logged(stage4bReturned, map[string]string{"issue": r.tree1, "held": string(phase.Planning), "to": string(phase.Planning)}); len(returned) != 1 {
		t.Errorf("the daemon logged %q for %s with held=planning to=planning %d times, want once", stage4bReturned, r.tree1, len(returned))
	}
	r.note("%s done ran its retro after the close in its pod and, with %s in backlog, left no Sandbox, pod or disk; the root kept pod uid %s; tree 2 took a slot and tree 1, back in planning, the other",
		r.child1, r.child2, root.Metadata.UID)

	// The planner completes planning on the entry the return raised: its start reaches it first,
	// as a turn that names the phase, and the plan record is written under its session after it.
	r.await("tree 1's planner to be handed the start of planning the return made", kindTreeWait, kindSlowPoll, func() bool {
		return len(r.turnsWith(since, "Issue: "+r.tree1+". Phase: planning.")) > 0
	})
	marker := "Kind proof planning operation " + r.tree1
	record := r.writeRecord(r.tree1, planner.Session, "plan")
	r.model.callOn(func(seen kindSeen) bool { return strings.Contains(seen.turn, marker) }, "legion",
		map[string]any{"op": "handoff_complete", "summary": "Planned the one-file smoke change."})
	r.send(planner.Session, marker+": complete planning now.")
	r.await(r.tree1+" in implementing", kindTreeWait, kindPoll, func() bool { return r.state().Issues[r.tree1].Phase == string(phase.Implementing) })
	implementer := r.awaitLive(r.tree1, claim.RoleImplementer)
	if implementer.Locator.Sandbox.PodUID != root.Metadata.UID {
		t.Errorf("tree 1's implementer runs in pod uid %s, not its issue's pod %s", implementer.Locator.Sandbox.PodUID, root.Metadata.UID)
	}
	r.note("tree 1's planner completed planning naming its record %s (version %d); its implementer runs in pod %s", record.ID, record.Version, implementer.Locator.Sandbox.Name)
}

// awaitReleased waits until the cluster holds no Sandbox or pod of issue and no disk of pod.
func (r *stage4bLive) awaitReleased(issue, pod string) {
	r.await(issue+"'s Sandbox, pod and disk to be gone", 10*time.Minute, kindSlowPoll, func() bool {
		out, err := r.kubectl("get", "sandboxes,pods", "-l", "legion.dev/project="+r.project+",legion.dev/issue="+issue, "-o", "name")
		if err != nil || strings.TrimSpace(out) != "" {
			return false
		}
		disk, err := r.kubectl("get", "pvc", pod+"-issue", "--ignore-not-found", "-o", "name")
		return err == nil && strings.TrimSpace(disk) == ""
	})
}

// github-credential: each role's GitHub App token is a file its plain gh and git read. In tree 1's
// pod the implementer's namespaces hold the implement App's hosts.yml and the architect's the
// review App's (the devbox script read the reviewer's, a role tree 1 here never reaches; the
// architect holds the review App too), each its own role directory's copy, which differ; each
// role's gh answers its own App's bot; each role's bundle holds the repository owner's directory
// with its two gh files and nothing else, the kubelet's `..data` of the projection the refresh
// rewrites in place and the renames file (stage4bGhBundleProblems); the agent's environment names
// GH_CONFIG_DIR and no grant file or tool pin, its PATH the image's legion directory first and no
// worker-bin shim; inside a role's namespaces the roles directory is covered empty and /proc lists
// one worker-shim, its own, while the container holds all six roles' directories; the daemon wrote
// every role's credential and serves no token route; the real gh with no files is nobody; the
// planner's handoff is the Dispatch record its completion named, written under its claim session,
// at review round 0; the implementer's own bash runs jj undo --help and reads jj's own first help
// line; and the implementer's push, made with its App's token, reaches the listener as a signed
// webhook the listener takes.
func (r *stage4bLive) githubCredential() {
	t := r.t
	implementer := r.awaitLive(r.tree1, claim.RoleImplementer)
	pod := implementer.Locator.Sandbox.Name
	configDir := sandbox.GHConfigDir + "/" + strings.ToLower(r.repo.Owner)
	if bin, err := r.roleExec(pod, claim.RoleImplementer, "sh", "-c", "command -v gh"); err != nil || bin != "/opt/legion/bin/gh" {
		t.Errorf("the implementer's gh is %q (%v), want the image's wrapper /opt/legion/bin/gh", bin, err)
	}
	status, err := r.agentShell(pod, claim.RoleImplementer, "LEGION_GH_PATH=/usr/local/bin/gh LEGION_GH_OWNERS_DIR="+sandbox.GHConfigDir+
		" GH_CONFIG_DIR="+configDir+" GH_TOKEN= GITHUB_TOKEN= GH_HOST= gh auth status 2>&1")
	if err != nil || !strings.Contains(status, "x-access-token") {
		t.Errorf("gh auth status in the implementer's namespaces names no x-access-token account, or failed: %q (%v)", status, err)
	}
	hashes := map[claim.Role]string{}
	for role, app := range map[claim.Role]string{claim.RoleImplementer: r.implement.Slug, claim.RoleArchitect: r.review.Slug} {
		if viewer := r.viewer(pod, role); viewer != app+"[bot]" {
			t.Errorf("gh in the %s's namespaces of %s acts as %q, want %s[bot]", role, pod, viewer, app)
		}
		root, rootErr := r.roleExec(pod, role, "ls", "-A", sandbox.GHConfigDir)
		owned, ownedErr := r.roleExec(pod, role, "ls", "-A", configDir)
		if rootErr != nil || ownedErr != nil {
			t.Errorf("list the %s's gh bundle in %s: %v %v", role, pod, rootErr, ownedErr)
		}
		for _, problem := range stage4bGhBundleProblems(strings.ToLower(r.repo.Owner), root, owned) {
			t.Errorf("the %s's %s in %s: %s", role, sandbox.GHConfigDir, pod, problem)
		}
		inside, err := r.roleExec(pod, role, "sh", "-c", "sha256sum "+configDir+"/hosts.yml | cut -d' ' -f1")
		if err != nil {
			t.Fatalf("hash the %s's hosts.yml: %v", role, err)
		}
		outside, err := r.podExec(pod, "sh", "-c", fmt.Sprintf("sha256sum %s/%s/gh/%s/hosts.yml | cut -d' ' -f1", sandbox.RolesDir, role, strings.ToLower(r.repo.Owner)))
		if err != nil || outside != inside {
			t.Errorf("the %s's %s/hosts.yml (sha256 %s) is not its own %s/%s/gh copy (sha256 %s, %v)", role, configDir, inside, sandbox.RolesDir, role, outside, err)
		}
		hashes[role] = inside
		if seen, err := r.roleExec(pod, role, "ls", "-A", sandbox.RolesDir); err != nil || seen != "" {
			t.Errorf("the %s's namespaces of %s see %s holding %q (%v), want it covered empty", role, pod, sandbox.RolesDir, seen, err)
		}
		shims, err := r.roleExec(pod, role, "sh", "-c", `for d in /proc/[0-9]*; do [ "$(tr '\0' '\n' 2>/dev/null <"$d/cmdline" | sed -n 2p)" = worker-shim ] && echo "${d##*/}"; done; true`)
		if err != nil || len(strings.Fields(shims)) != 1 {
			t.Errorf("the %s's namespaces of %s list worker-shims %q (%v), want its own alone", role, pod, shims, err)
		}
	}
	if hashes[claim.RoleImplementer] == hashes[claim.RoleArchitect] {
		t.Errorf("the implementer's and the architect's hosts.yml in %s are one file", pod)
	}
	env, err := r.agentEnviron(pod, claim.RoleImplementer)
	if err != nil {
		t.Fatalf("no readable Oh My Pi environment in the implementer's namespaces of %s: %v", pod, err)
	}
	for _, want := range []string{"GH_CONFIG_DIR=" + configDir, "GH_TOKEN=", "GITHUB_TOKEN=", "GH_HOST=", "LEGION_GH_OWNERS_DIR=" + sandbox.GHConfigDir, "LEGION_GH_PATH=/usr/local/bin/gh"} {
		if !slices.Contains(env, want) {
			t.Errorf("the implementer's Oh My Pi environment lacks %s", want)
		}
	}
	for _, absent := range []string{"LEGION_GIT_PATH", "LEGION_JJ_PATH", "LEGION_CREDENTIAL_HELPER", "LEGION_GRANT_FILE", "LEGION_GRANT", "LEGION_IMPLEMENT_APP_LOGIN", "LEGION_REVIEW_APP_LOGIN"} {
		if _, set := envValue(env, absent); set {
			t.Errorf("the implementer's Oh My Pi environment still carries %s", absent)
		}
	}
	if path, _ := envValue(env, "PATH"); !strings.HasPrefix(path+":", "/opt/legion/bin:") || strings.Contains(":"+path+":", "worker-bin") {
		t.Errorf("the implementer's PATH is %s, want the image's legion directory first and no worker-bin shim", path)
	}
	if spec, err := r.pod(pod); err != nil || (spec.Spec.ShareProcessNamespace != nil && *spec.Spec.ShareProcessNamespace) {
		t.Errorf("%s shares its process namespace (%v)", pod, err)
	}
	held, err := r.podExec(pod, "ls", "-A", sandbox.RolesDir)
	if err != nil {
		t.Fatalf("list %s in the roles container of %s: %v", sandbox.RolesDir, pod, err)
	}
	for _, role := range claim.Roles {
		if !slices.Contains(strings.Fields(held), string(role)) {
			t.Errorf("the roles container of %s holds no %s/%s: %s", pod, sandbox.RolesDir, role, held)
		}
		if len(r.logged(stage4bWritten, map[string]string{"sandbox": pod, "role": string(role)})) == 0 {
			t.Errorf("the daemon log has no %q line for %s of %s", stage4bWritten, role, pod)
		}
	}
	if routes := r.logs(func(l loggedRecord) bool {
		return stage4bTokenRoute.MatchString(l.Message + fmt.Sprint(l.Attrs))
	}); len(routes) > 0 {
		t.Errorf("the daemon log names a token route: %+v", routes[0])
	}
	if out, err := r.roleExec(pod, claim.RoleImplementer, "sh", "-c", "GH_CONFIG_DIR=/nonexistent GH_TOKEN= GITHUB_TOKEN= GH_HOST= /usr/local/bin/gh api graphql -f query='{viewer{login}}' --jq .data.viewer.login 2>&1"); err == nil || !strings.Contains(out, "GH_TOKEN") {
		t.Errorf("gh with GH_CONFIG_DIR=/nonexistent answered %q (%v), want gh's own not-logged-in refusal", out, err)
	}
	// The planner's handoff is a record on the Dispatch issue written under the planner's claim
	// session, which its completion named, at review round 0: no phase pushes a commit to hand off.
	planner, _ := r.claimOf(r.tree1, claim.RolePlanner)
	id, version := r.handoffRecordOf(r.tree1, claim.RolePlanner)
	var handoff handoffRecord
	if id != "" {
		r.dispatch.agentGet("/api/v1/handoffs/"+id, &handoff)
	}
	if id == "" || handoff.IssueKey != r.tree1 || handoff.Phase != "plan" || handoff.Version != version || handoff.Author.Kind != "session" || handoff.Author.ID != planner.Session {
		t.Errorf("the daemon's state names the planner's handoff record %q version %d, which Dispatch holds as %+v, want %s's plan record at that version written by the planner's session %s",
			id, version, handoff, r.tree1, planner.Session)
	}
	var rounds int
	if err := r.st.Pool().QueryRow(context.Background(), `select coalesce((select rounds from phases where issue = $1 and role = 'implementer'), 0)`, r.tree1).Scan(&rounds); err != nil || rounds != 0 {
		t.Errorf("%s is at review round %d (%v) at its planner's handoff, want 0", r.tree1, rounds, err)
	}

	since := time.Now()
	jj := "Kind proof jj operation " + r.tree1
	r.model.callOn(func(seen kindSeen) bool { return strings.Contains(seen.turn, jj) }, "bash", map[string]any{"command": "jj undo --help | head -n 1"})
	r.send(implementer.Session, jj+": run jj undo --help.")
	r.await("the implementer's bash to read jj undo --help's first line", 5*time.Minute, kindSlowPoll, func() bool {
		return len(r.model.requests(since, "Undo the last operation")) > 0
	})
	push := "Kind proof push operation " + r.tree1
	workspace := "/legion/workspaces/" + r.repo.Slug() + "/" + strings.ToLower(r.tree1)
	before := len(r.kind.GitHub.Deliveries())
	r.model.callOn(func(seen kindSeen) bool { return strings.Contains(seen.turn, push) }, "bash", map[string]any{"command": fmt.Sprintf(
		"cd %s && mkdir -p smoke && echo %s > smoke/%s.md && jj commit -m 'Add the smoke file' && jj bookmark set legion/%s -r @- && jj git push --bookmark legion/%s",
		workspace, r.tree1, strings.ToLower(r.tree1), r.tree1, r.tree1)})
	r.send(implementer.Session, push+": commit and push the smoke file.")
	r.await("the implementer's push to reach the listener as a signed webhook it takes", 5*time.Minute, kindPoll, func() bool {
		return slices.ContainsFunc(r.kind.GitHub.Deliveries()[before:], func(line string) bool {
			return strings.HasPrefix(line, "push from "+r.implement.Slug+"[bot] ") && strings.Contains(line, "-> 200")
		})
	})
	r.note("in %s the implementer's gh is %s[bot] and the architect's %s[bot], from their own hosts.yml; the planner's handoff is record %s version %d under its session; the implementer's push by its App reached the listener",
		pod, r.implement.Slug, r.review.Slug, id, version)
}

// handoffRecordOf is the handoff record the daemon's state names for role's worker of issue, its
// id and version: the record the worker's completion named.
func (r *stage4bLive) handoffRecordOf(issue string, role claim.Role) (string, int) {
	_, body := r.d.request("GET", "/legion/v1/state", nil, true)
	var state struct {
		Issues map[string]struct {
			Workers map[string]struct {
				HandoffRecord *struct {
					ID      string `json:"id"`
					Version int    `json:"version"`
				} `json:"handoffRecord"`
			} `json:"workers"`
		} `json:"issues"`
	}
	if err := json.Unmarshal(body, &state); err != nil {
		r.t.Fatalf("decode the state: %v", err)
	}
	record := state.Issues[issue].Workers[string(role)].HandoffRecord
	if record == nil {
		return "", 0
	}
	return record.ID, record.Version
}

// viewer is the login gh answers GraphQL's viewer with in role's namespaces of pod, run as the
// role's agent runs it (agentShell).
func (r *stage4bLive) viewer(pod string, role claim.Role) string {
	out, _ := r.agentShell(pod, role, "gh api graphql -f query='{viewer{login}}' --jq .data.viewer.login")
	return strings.TrimSpace(out)
}

// agentGhEnv is what a role's agent hands its gh that an exec into the role's namespaces does not
// have: the shared public leak check every `legion gh` resolves before it writes or reads
// (leakguard.CheckVar) and the deployment's manifest digest it holds that check to
// (leakguard.CheckerVar), which the runtime sets in each role's environment and the container's own
// exec does not carry, the real gh and the bundle it reads, and the PATH that puts the image's
// wrapper first.
var agentGhEnv = []string{leakguard.CheckVar, leakguard.CheckerVar, "LEGION_GH_PATH", "LEGION_GH_OWNERS_DIR", "GH_CONFIG_DIR", "PATH"}

// agentShell runs script in role's namespaces of pod with agentGhEnv as role's agent holds it
// (agentEnviron), so a command there meets what the agent's own bash would. Its output comes back
// whatever the command's status, as roleExec's does, so a checkpoint that fails on a status still
// reads what the command printed.
func (r *stage4bLive) agentShell(pod string, role claim.Role, script string) (string, error) {
	in := func(command ...string) (string, error) { return r.roleExec(pod, role, command...) }
	out, err := agentShellIn(in, script)
	if err != nil {
		return out, fmt.Errorf("the %s's agent shell in %s: %w", role, pod, err)
	}
	return out, nil
}

// agentShellIn runs script through in, an exec that sees the agent's processes (a role's
// namespaces, or the controller's container), with agentGhEnv as the agent there holds it
// (agentEnvironIn).
func agentShellIn(in func(command ...string) (string, error), script string) (string, error) {
	env, err := agentEnvironIn(in)
	if err != nil {
		return "", fmt.Errorf("read the agent's environment: %w", err)
	}
	var exports strings.Builder
	for _, name := range agentGhEnv {
		if value, _ := envValue(env, name); value != "" {
			fmt.Fprintf(&exports, "export %s='%s'; ", name, strings.ReplaceAll(value, "'", `'\''`))
		}
	}
	return in("sh", "-c", exports.String()+script)
}

// agentEnviron is the environment of role's agent in pod (agentEnvironIn in role's namespaces).
func (r *stage4bLive) agentEnviron(pod string, role claim.Role) ([]string, error) {
	return agentEnvironIn(func(command ...string) (string, error) { return r.roleExec(pod, role, command...) })
}

// agentEnvironIn is the environment of the agent in, an exec that sees its processes: the child
// of its worker-shim that holds the gh bundle's variable (LEGION_GH_OWNERS_DIR), one NAME=value a
// line, each name once, since the shim starts the agent through os/exec, which keeps one value of
// each name. The shim has other children beside the agent at times (agent-secrets renews, a
// codegraph warm-up), and a role's processes come and go across a launch, so the read is tried
// again every two seconds for up to half a minute before it fails, naming what it found.
func agentEnvironIn(in func(command ...string) (string, error)) ([]string, error) {
	const read = `for d in /proc/[0-9]*; do [ "$(tr '\0' '\n' 2>/dev/null <"$d/cmdline" | sed -n 2p)" = worker-shim ] && shim=${d##*/}; done
[ -n "$shim" ] || { echo "no worker-shim among the processes"; exit 1; }
for d in /proc/[0-9]*; do
  [ "$(cut -d' ' -f4 "$d/stat" 2>/dev/null)" = "$shim" ] || continue
  env=$(tr '\0' '\n' <"$d/environ" 2>/dev/null) || continue
  case "$env" in *LEGION_GH_OWNERS_DIR=*) printf '%s\n' "$env"; exit 0 ;; esac
done
echo "no child of worker-shim $shim holds LEGION_GH_OWNERS_DIR"; exit 1`
	var out string
	var err error
	if testwait.Holds(30*time.Second, 2*time.Second, func() bool {
		out, err = in("sh", "-c", read)
		return err == nil
	}) {
		return strings.Split(out, "\n"), nil
	}
	return nil, fmt.Errorf("%w: %s", err, strings.TrimSpace(out))
}

// hostsToken is the oauth_token role's hosts.yml holds in pod.
func (r *stage4bLive) hostsToken(pod string, role claim.Role) string {
	out, err := r.roleExec(pod, role, "sh", "-c", "sed -n 's/^ *oauth_token: *//p' "+sandbox.GHConfigDir+"/"+strings.ToLower(r.repo.Owner)+"/hosts.yml | head -n 1")
	if err != nil {
		r.t.Fatalf("read the %s's hosts.yml in %s: %v", role, pod, err)
	}
	return strings.TrimSpace(out)
}

// github-credential-refresh: the daemon refreshes tree 1's architect's credential in its running
// pod: its lease chain in the log starts with one written line, every later line is a refresh by
// the review App at least fifteen minutes before the expiry of the lease it replaced, each
// expiring later; the pod's hosts.yml changes to a new token, in the same pod; and the architect's
// gh still answers the review App.
func (r *stage4bLive) githubCredentialRefresh() {
	t := r.t
	architect := r.awaitLive(r.tree1, claim.RoleArchitect)
	pod, uid := architect.Locator.Sandbox.Name, architect.Locator.Sandbox.PodUID
	read := time.Now()
	token := r.hostsToken(pod, claim.RoleArchitect)
	if token == "" {
		t.Fatalf("the architect's hosts.yml in %s names no oauth_token", pod)
	}
	chain := func() []loggedRecord {
		return r.logs(func(l loggedRecord) bool {
			return (l.Message == stage4bWritten || l.Message == stage4bRefreshed) && fmt.Sprint(l.Attrs["sandbox"]) == pod && fmt.Sprint(l.Attrs["role"]) == "architect"
		})
	}
	r.await("the daemon to refresh the architect's github credential", 20*time.Minute, kindSlowPoll, func() bool {
		return slices.ContainsFunc(chain(), func(l loggedRecord) bool { return l.Message == stage4bRefreshed && l.at.After(read) })
	})
	leases := chain()
	if leases[0].Message != stage4bWritten {
		t.Fatalf("the architect's lease chain does not start with a written line: %+v", leases[0])
	}
	for i := 1; i < len(leases); i++ {
		line, previous := leases[i], leases[i-1]
		if line.Message != stage4bRefreshed || fmt.Sprint(line.Attrs["app"]) != "review" {
			t.Errorf("the architect's lease chain carries %q by %v after its first line, want a refresh by the review App", line.Message, line.Attrs["app"])
		}
		was, now := stage4bTime(t, previous.Attrs["expiresAt"]), stage4bTime(t, line.Attrs["expiresAt"])
		if line.at.After(was.Add(-15 * time.Minute)) {
			t.Errorf("the daemon refreshed the architect's credential at %s, fewer than fifteen minutes before the expiry %s of the lease it replaced", line.at, was)
		}
		if !now.After(was) {
			t.Errorf("the refreshed lease expires at %s, no later than the one it replaced, %s", now, was)
		}
	}
	var refreshed string
	r.await("the architect's hosts.yml in its pod to carry the refreshed token", 5*time.Minute, kindSlowPoll, func() bool {
		refreshed = r.hostsToken(pod, claim.RoleArchitect)
		return refreshed != "" && refreshed != token
	})
	if now, err := r.pod(pod); err != nil || now.Metadata.UID != uid {
		t.Errorf("the architect's pod %s was replaced while the refresh was awaited", pod)
	}
	if viewer := r.viewer(pod, claim.RoleArchitect); viewer != r.review.Slug+"[bot]" {
		t.Errorf("the architect's gh acts as %q after the refresh, want %s[bot]", viewer, r.review.Slug)
	}
	r.note("the architect's lease chain holds %d lines, each refresh at least fifteen minutes before the expiry it replaced; its hosts.yml carries the refreshed token in pod uid %s", len(leases), uid)
}

// stage4bTime is a log attribute's time.
func stage4bTime(t *testing.T, value any) time.Time {
	text := fmt.Sprint(value)
	for _, layout := range []string{time.RFC3339Nano, "2006-01-02 15:04:05.999999999 -0700 MST"} {
		if at, err := time.Parse(layout, text); err == nil {
			return at
		}
	}
	t.Fatalf("a lease line's expiresAt %q is not a time", text)
	return time.Time{}
}

// full-agent: every live session measures the six live capability rows at an idle tick and sends
// them; the daemon renders each row present from the live reports, every row's detail naming the
// pod of a live claim; tree 1's planner's own view carries its report at its running incarnation,
// every row proved; the log's report line for that incarnation holds the rows; and no live row has
// read open.
func (r *stage4bLive) fullAgent() {
	t := r.t
	var rows []kindCapability
	r.await("the six live capability rows to read present", 5*time.Minute, kindPoll, func() bool {
		rows = rows[:0]
		for _, row := range r.state().Capabilities {
			if slices.Contains(stage4bLiveRows, row.Name) {
				rows = append(rows, row)
			}
		}
		return len(rows) == len(stage4bLiveRows) && !slices.ContainsFunc(rows, func(row kindCapability) bool {
			return row.Status != "present"
		})
	})
	live := r.liveClaims()
	for _, row := range rows {
		if !strings.Contains(row.Detail, "pod ") || !slicesContainsFunc(live, func(held api.OperatorClaim) bool { return strings.Contains(row.Detail, held.Locator.Sandbox.Name) }) {
			t.Errorf("the live row %s's detail names no pod of a live claim: %s", row.Name, row.Detail)
		}
	}
	view := r.workerView(r.tree1, "planner")
	var capabilities struct {
		OK          []string `json:"ok"`
		Open        []string `json:"open"`
		Incarnation string   `json:"incarnation"`
	}
	_ = json.Unmarshal(view["capabilities"], &capabilities)
	var locator struct {
		Incarnation string `json:"incarnation"`
	}
	_ = json.Unmarshal(view["locator"], &locator)
	if !slices.Equal(slices.Sorted(slices.Values(capabilities.OK)), slices.Sorted(slices.Values(stage4bLiveRows))) || len(capabilities.Open) != 0 ||
		capabilities.Incarnation != locator.Incarnation {
		t.Errorf("tree 1's planner view carries %+v at incarnation %s, want every live row proved by its running process", capabilities, locator.Incarnation)
	}
	if len(r.logged(stage4bReported, map[string]string{"incarnation": locator.Incarnation})) == 0 {
		t.Errorf("the daemon log holds no %q line for tree 1's planner process %s", stage4bReported, locator.Incarnation)
	}
	if opened := r.logs(func(l loggedRecord) bool {
		return stage4bLiveRowOpen.MatchString(l.Message)
	}); len(opened) > 0 {
		t.Errorf("the daemon log holds a live row open: %+v", opened[0])
	}
	r.note("the six live rows read present; tree 1's planner (process %s) carries them proved", locator.Incarnation)
}

// slicesContainsFunc is whether any claim of live satisfies f.
func slicesContainsFunc(live map[claim.Token]api.OperatorClaim, f func(api.OperatorClaim) bool) bool {
	for _, held := range live {
		if f(held) {
			return true
		}
	}
	return false
}

// workerView is the claim of role's worker of issue as GET /legion/v1/state shows it, by field.
func (r *stage4bLive) workerView(issue, role string) map[string]json.RawMessage {
	_, body := r.d.request("GET", "/legion/v1/state", nil, true)
	var state struct {
		Issues map[string]struct {
			Workers map[string]struct {
				Claim map[string]json.RawMessage `json:"claim"`
			} `json:"workers"`
		} `json:"issues"`
	}
	if err := json.Unmarshal(body, &state); err != nil {
		r.t.Fatalf("decode the state: %v", err)
	}
	return state.Issues[issue].Workers[role].Claim
}

// kill-role-resume: one kill, sent from the roles container outside every role's namespaces, of
// every process but role-init in the process group of the role-init of tree 1's planner's
// generation (killRole): the worker-shim, its agent and each process they started in that group.
// It ends that generation alone: its role-init, alive after the kill, reports the shim's exit,
// drains the generation and then leaves the roles container, so the wait below is for that
// leaving and not for the kill; the pod, that container (its id and restart count) and every
// other role's role-init (its role, generation and pid) stay; the claim resumes the same session
// in the same pod; and every other role of the pod keeps its generation and process. The devbox
// script killed the merger's generation, a role tree 1 here never reaches; the planner is one of
// the roles its pod runs.
func (r *stage4bLive) killRoleResume() {
	t := r.t
	planner := r.awaitLive(r.tree1, claim.RolePlanner)
	pod, uid, generation := planner.Locator.Sandbox.Name, planner.Locator.Sandbox.PodUID, planner.Locator.Sandbox.Generation
	before, err := r.pod(pod)
	if err != nil {
		t.Fatal(err)
	}
	peers := r.peers(uid, planner.Token)
	if len(peers) == 0 {
		t.Fatalf("no other role runs in the planner's pod %s, so the kill proves nothing about its peers", pod)
	}
	inits, err := r.roleInits(pod)
	if err != nil {
		t.Fatalf("read the role generations of pod %s: %v", pod, err)
	}
	killed := fmt.Sprintf("%s %d ", claim.RolePlanner, generation)
	peerInits := slices.DeleteFunc(slices.Clone(inits), func(line string) bool { return strings.HasPrefix(line, string(claim.RolePlanner)+" ") })
	if out, err := r.killRole(pod, claim.RolePlanner, generation); err != nil {
		t.Fatalf("kill the planner's generation %d in %s (every process of its role-init's group but role-init): %v %s", generation, pod, err, out)
	}
	var now []string
	r.await(fmt.Sprintf("the end of the planner's generation %d in pod %s to land", generation, pod), 5*time.Minute, kindSlowPoll, func() bool {
		now, err = r.roleInits(pod)
		return err == nil && !slices.ContainsFunc(now, func(line string) bool { return strings.HasPrefix(line, killed) })
	})
	if lost := slices.DeleteFunc(slices.Clone(peerInits), func(line string) bool { return slices.Contains(now, line) }); len(lost) > 0 {
		t.Errorf("the kill of the planner's generation %d ended another role's generation in pod %s: gone %q, now %q", generation, pod, lost, now)
	}
	var resumed api.OperatorClaim
	r.await("the planner to resume after only its generation ended", kindTreeWait, kindPoll, func() bool {
		resumed, _ = r.claimOf(r.tree1, claim.RolePlanner)
		return idleRigWorking(resumed.State) && resumed.Locator != nil && resumed.Locator.Incarnation != planner.Locator.Incarnation
	})
	if resumed.Locator.Sandbox.PodUID != uid || resumed.Session != planner.Session {
		t.Errorf("the planner resumed in pod uid %s with session %s, want %s and %s", resumed.Locator.Sandbox.PodUID, resumed.Session, uid, planner.Session)
	}
	if after, err := r.pod(pod); err != nil || after.rolesContainer() != before.rolesContainer() {
		t.Errorf("the planner's kill and relaunch changed the roles container of %s: %s to %s (%v)", pod, before.rolesContainer(), after.rolesContainer(), err)
	}
	if now := r.peers(uid, planner.Token); !maps.Equal(now, peers) {
		t.Errorf("the planner's kill changed another role's process: before %v, after %v", peers, now)
	}
	r.note("killed the planner's generation in pod %s; it resumed session %s at %s in the same pod, its peers %d unchanged", pod, resumed.Session, resumed.Locator.Incarnation, len(peers))
}

// peers is every live claim but skip in the pod of uid, by token, as its generation and process.
func (r *stage4bLive) peers(uid string, skip claim.Token) map[claim.Token]string {
	peers := map[claim.Token]string{}
	for token, held := range r.liveClaims() {
		if token != skip && held.Locator.Sandbox.PodUID == uid {
			peers[token] = fmt.Sprintf("%d %s", held.Generation, held.Locator.Incarnation)
		}
	}
	return peers
}

// fence: tree 1's pod deleted, the planner resumes the same session in a replacement pod, its boot
// token rotated there, and a hello with the replaced generation's token is refused by the worker
// stream as stale, which the daemon logs.
func (r *stage4bLive) fence() {
	t := r.t
	planner := r.awaitLive(r.tree1, claim.RolePlanner)
	pod, uid := planner.Locator.Sandbox.Name, planner.Locator.Sandbox.PodUID
	bootToken := func(held api.OperatorClaim) (string, error) {
		return r.podExec(held.Locator.Sandbox.Name, "cat", fmt.Sprintf("%s/planner/private/g%d/LEGION_BOOT_TOKEN", sandbox.RolesDir, held.Locator.Sandbox.Generation))
	}
	old, err := bootToken(planner)
	if err != nil || old == "" {
		t.Fatalf("the planner's private generation directory has no LEGION_BOOT_TOKEN: %v", err)
	}
	oldFile := r.work + "/old-boot-token"
	if err := os.WriteFile(oldFile, []byte(old), 0o600); err != nil {
		t.Fatal(err)
	}
	if _, err := r.kubectl("delete", "pod", pod, "--wait=false"); err != nil {
		t.Fatalf("delete pod %s: %v", pod, err)
	}
	var replaced api.OperatorClaim
	r.await("the planner to resume in a replacement pod", kindTreeWait, kindPoll, func() bool {
		replaced, _ = r.claimOf(r.tree1, claim.RolePlanner)
		return idleRigWorking(replaced.State) && replaced.Locator != nil && replaced.Locator.Sandbox != nil && replaced.Locator.Sandbox.PodUID != uid
	})
	if replaced.Session != planner.Session {
		t.Errorf("the replacement planner has session %s, want %s", replaced.Session, planner.Session)
	}
	r.await("the planner's boot token to rotate in its replacement pod", 5*time.Minute, kindSlowPoll, func() bool {
		now, err := bootToken(replaced)
		return err == nil && now != "" && now != old
	})
	refused := len(r.logs(func(l loggedRecord) bool { return l.Message == stage4bStaleHello }))
	out, err := stage4bRun(r.legion, "worker-shim", "--connect", r.stream(), "--boot-token-file", oldFile, "--", "true")
	if err == nil {
		t.Fatalf("the worker stream accepted a hello with the previous generation's boot token: %s", out)
	}
	r.await("the daemon to log the replaced generation's hello as stale", 30*time.Second, kindSlowPoll, func() bool {
		return len(r.logs(func(l loggedRecord) bool { return l.Message == stage4bStaleHello })) > refused
	})
	r.note("the replacement pod is uid %s; the former boot token was refused: %v %s", replaced.Locator.Sandbox.PodUID, err, out)
}

// stage4bRun runs a command for a minute at most and answers what it printed, stdout and stderr
// together and trimmed, and its failure, nil when it exits 0.
func stage4bRun(name string, args ...string) (string, error) {
	ctx, cancel := context.WithTimeout(context.Background(), time.Minute)
	defer cancel()
	out, err := exec.CommandContext(ctx, name, args...).CombinedOutput()
	return strings.TrimSpace(string(out)), err
}

// restart-mid-tree: the daemon stopped and booted again at the same addresses re-adopts every
// live claim as it was: the same session, process, pod and container, no generation relaunched a
// while after, every pod the uid its claim records, and no stale-address replacement logged.
func (r *stage4bLive) restartMidTree() {
	t := r.t
	planner := r.awaitLive(r.tree1, claim.RolePlanner)
	before := r.liveClaims()
	stale := len(r.logs(func(l loggedRecord) bool { return l.Message == stage4bStale }))
	r.restart()
	r.await("the planner to be re-adopted", 5*time.Minute, kindPoll, func() bool {
		held, ok := r.claimOf(r.tree1, claim.RolePlanner)
		return ok && idleRigWorking(held.State)
	})
	after, _ := r.claimOf(r.tree1, claim.RolePlanner)
	if after.Session != planner.Session || after.Locator.Incarnation != planner.Locator.Incarnation || *after.Locator.Sandbox != *planner.Locator.Sandbox {
		t.Errorf("the restart relaunched the planner: %+v to %+v", planner.Locator, after.Locator)
	}
	time.Sleep(75 * time.Second)
	now := r.liveClaims()
	for token, was := range before {
		held, ok := now[token]
		if !ok || held.Generation != was.Generation || held.Locator.Incarnation != was.Locator.Incarnation {
			t.Errorf("the restart at the same addresses relaunched %s: %+v to %+v", token, was.Locator, held.Locator)
			continue
		}
		pod, err := r.pod(held.Locator.Sandbox.Name)
		if err != nil || pod.Metadata.UID != held.Locator.Sandbox.PodUID {
			t.Errorf("%s's pod %s is uid %s, not its recorded %s (%v)", token, held.Locator.Sandbox.Name, pod.Metadata.UID, held.Locator.Sandbox.PodUID, err)
		}
	}
	if n := len(r.logs(func(l loggedRecord) bool { return l.Message == stage4bStale })); n != stale {
		t.Errorf("the restart at the same addresses logged %d stale-address replacements", n-stale)
	}
	r.note("the daemon restarted and re-adopted %d live claims as they were", len(before))
}

// controller: the daemon restarted under `controller: daemon` launches the project controller in
// a pod of its own, which registers; the controller's gh acts as the review App, and its real gh
// with a GH_CONFIG_DIR holding no files answers nobody; its first turn starts from the daemon's
// start message, with nothing typed; and the daemon's `tick on <project>` reaches the controller's
// session, naming as open only secrets, with or without pool-capacity.
func (r *stage4bLive) controllerCheck() {
	t := r.t
	r.controller = true
	since := time.Now()
	r.restart()
	var state kindState
	r.await("the controller's locator in the state", kindTreeWait, kindPoll, func() bool {
		state = r.state()
		return state.ControllerLocator != nil && state.ControllerLocator.SessionID != ""
	})
	var controllerPod string
	for _, held := range r.d.claims() {
		if held.Role == claim.RoleController && held.Locator != nil && held.Locator.Sandbox != nil {
			controllerPod = held.Locator.Sandbox.Name
		}
	}
	if controllerPod == "" {
		t.Fatalf("the daemon's claims hold no controller in a pod")
	}
	// The controller's gh run as its agent runs it: an exec into the container carries none of
	// the agent's gh environment (agentGhEnv), which `legion gh` refuses to run without.
	inController := func(command ...string) (string, error) {
		out, err := r.kubectl(append([]string{"exec", controllerPod, "-c", runtime.ControllerPodContainer, "--"}, command...)...)
		return strings.TrimSpace(out), err
	}
	viewer, err := agentShellIn(inController, "gh api graphql -f query='{viewer{login}}' --jq .data.viewer.login")
	if err != nil || strings.TrimSpace(viewer) != r.review.Slug+"[bot]" {
		t.Errorf("the controller's gh answered viewer %q (%v), want the review App's %s[bot]", viewer, err, r.review.Slug)
	}
	if out, err := inController("sh", "-c", "GH_CONFIG_DIR=/nonexistent GH_TOKEN= GITHUB_TOKEN= GH_HOST= /usr/local/bin/gh api graphql -f query='{viewer{login}}' --jq .data.viewer.login 2>&1"); err == nil {
		t.Errorf("the controller's gh with GH_CONFIG_DIR=/nonexistent answered %q, want gh's own refusal", out)
	}
	r.await("the controller's first turn to start from the daemon's start message", 5*time.Minute, kindSlowPoll, func() bool {
		return len(r.turnsWith(since, "Legion controller start: follow skill://legion-controller")) > 0
	})
	tick := "tick on " + r.cfg.Project
	r.await("'"+tick+"' to reach the controller's session", 5*time.Minute, kindSlowPoll, func() bool { return len(r.model.requests(since, tick)) > 0 })
	// pi-envoy renders a delivery into the session as TOON, where the tick's list reads
	// `openCapabilities[<n>]: <name>,<name>` on one line (envoy-client's renderInbound), which the
	// request body carries inside a JSON string, so the line ends at its escaped newline.
	open := regexp.MustCompile(`openCapabilities\[(\d+)\]: ([^\\"]*)`)
	lists := 0
	for _, seen := range r.model.requests(since, tick) {
		for _, found := range open.FindAllStringSubmatch(seen.body, -1) {
			lists++
			names := strings.Split(found[2], ",")
			sort.Strings(names)
			if found[1] != strconv.Itoa(len(names)) || (!slices.Equal(names, []string{"secrets"}) && !slices.Equal(names, []string{"pool-capacity", "secrets"})) {
				t.Errorf("a tick delivery carries %q, not openCapabilities of secrets with or without pool-capacity", found[0])
			}
		}
	}
	if lists == 0 {
		t.Errorf("no tick delivery the controller's session sent the model carries an openCapabilities line, where the kind deployment always leaves secrets open")
	}
	r.note("the controller (session %s) runs in pod %s as %s and was told %q, with %d openCapabilities lines read", state.ControllerLocator.SessionID, controllerPod, strings.TrimSpace(viewer), tick, lists)
}

// pod-shape: every issue pod the watch recorded ready, deleted ones included, keeps the pod shape
// (stage4bPodShape): the gvisor runtime class; the operator's ServiceAccount, no automounted token
// and the model gateway's one projected token; the one container `roles` and the one init
// container workspace-init; models.yml of the operator route where every role's profile reads it;
// no selector or toleration of the retired Legion pool; every container restricted; its launcher
// dialling the stream the run's file named then; the provisioning Secret in workspace-init alone;
// each role's gh volume of its own role Secret, read-only under its role's directory alone; no
// shared process namespace; workspace-init's clone helper `legion git-credential`; and every
// container, the init container included, reserving the issue pod's reservation as the loader
// settled the run's file, cpu and memory as both request and limit and an ephemeral-storage
// request no greater than its limit, so the pod is Guaranteed, with no affinity. Every pod a live
// claim runs in is among them, and every pod the daemon launched a role in is among the pods the
// watch read, a uid it never read named as missing; no pod's command, args or environment carries
// a value of its project's Secrets; and a recorded pod made to burst, pinned by an affinity or run
// under another runtime class departs from the shape.
func (r *stage4bLive) podShape() {
	t := r.t
	pods, streams := r.watch.recorded()
	for token, held := range r.liveClaims() {
		if held.Role == claim.RoleController {
			continue
		}
		if _, ok := pods[held.Locator.Sandbox.PodUID]; !ok {
			t.Errorf("the pod watch never recorded %s's pod %s (uid %s)", token, held.Locator.Sandbox.Name, held.Locator.Sandbox.PodUID)
		}
	}
	var launched []string
	for _, line := range r.logged(stage4bLaunched, nil) {
		if uid, _, ok := strings.Cut(fmt.Sprint(line.Attrs["incarnation"]), "/"); ok && uid != "" {
			launched = append(launched, uid)
		}
	}
	launched = slices.Compact(slices.Sorted(slices.Values(launched)))
	if missing := r.watch.unseen(launched); len(missing) > 0 {
		t.Errorf("the pod watch never read pods the daemon launched a role in: %v", missing)
	}
	const unread = "00000000-e2e4-4b00-0000-000000000000"
	if missing := r.watch.unseen(append(slices.Clone(launched), unread)); !slices.Equal(missing, []string{unread}) {
		t.Errorf("the pod watch's missing pods read %v once a pod it never read is named beside the %d launched, want that one alone", missing, len(launched))
	}
	var last kindPod
	for uid, pod := range pods {
		for _, departure := range stage4bPodShape(pod, r.shape(streams[uid])) {
			t.Errorf("%s", departure)
		}
		last = pod
	}
	out, err := r.kubectl("get", "secrets", "-o", "json")
	if err != nil {
		t.Fatal(err)
	}
	var secrets struct {
		Items []struct {
			Metadata struct {
				Name string `json:"name"`
			} `json:"metadata"`
			Data map[string]string `json:"data"`
		} `json:"items"`
	}
	if err := json.Unmarshal([]byte(out), &secrets); err != nil {
		t.Fatal(err)
	}
	judged, hostTokens := 0, 0
	for _, secret := range secrets.Items {
		if !strings.Contains(secret.Metadata.Name, r.project) {
			continue
		}
		for key, encoded := range secret.Data {
			value, err := base64.StdEncoding.DecodeString(encoded)
			if err != nil {
				continue
			}
			for _, credential := range stage4bCredentials(key, string(value)) {
				if len(credential) < 8 {
					continue
				}
				judged++
				if _, hosts := sandbox.GitHubHostsDir(key); hosts {
					hostTokens++
				}
				for _, pod := range pods {
					for _, container := range append(slices.Clone(pod.Spec.Containers), pod.Spec.InitContainers...) {
						text := strings.Join(append(append(slices.Clone(container.Command), container.Args...), stage4bEnvValues(container)...), "\n")
						if strings.Contains(text, credential) {
							t.Errorf("pod %s's container %s carries a credential of Secret %s's %s", pod.Metadata.Name, container.Name, secret.Metadata.Name, key)
						}
					}
				}
			}
		}
	}
	// The reader above must find the App tokens, or the check judges nothing it exists for.
	if hostTokens == 0 {
		t.Errorf("no role Secret of %s held an oauth_token in a gh hosts.yml key: the credential check judged %d values and no GitHub token", r.project, judged)
	}
	shape := r.shape(streams[last.Metadata.UID])
	bursting := last
	bursting.Spec.Containers = slices.Clone(last.Spec.Containers)
	for i, container := range bursting.Spec.Containers {
		if container.Name == runtime.IssuePodContainer {
			limits := map[string]string{}
			for k, v := range container.Resources.Limits {
				limits[k] = v
			}
			limits["cpu"] = "4"
			bursting.Spec.Containers[i].Resources.Limits = limits
		}
	}
	bursting.Status.QOSClass = "Burstable"
	if verdict := strings.Join(stage4bPodShape(bursting, shape), "; "); !strings.Contains(verdict, "container roles requests") || !strings.Contains(verdict, "qosClass Burstable") {
		t.Errorf("the pod shape did not refuse a pod whose roles container bursts past its request: %q", verdict)
	}
	pinned := last
	pinned.Spec.Affinity = json.RawMessage(`{"podAffinity":{}}`)
	if verdict := strings.Join(stage4bPodShape(pinned, shape), "; "); !strings.Contains(verdict, "affinity ") {
		t.Errorf("the pod shape did not refuse a pod pinned by an affinity: %q", verdict)
	}
	wrong := last
	wrong.Spec.RuntimeClassName = "runc"
	if len(stage4bPodShape(wrong, shape)) == 0 {
		t.Errorf("the pod shape did not refuse a pod under the runc runtime class")
	}
	r.note("%d issue pods judged from the pod watch's record, deleted ones included, against the issue reservation %+v; %d pods the daemon launched a role in, each read by the watch; %d Secret credentials held to every container, none carried",
		len(pods), r.cfg.Runtime.Kubernetes.Resources.Issue, len(launched), judged)
}

// shape is what this run holds an issue pod to beside the rules every issue pod keeps
// (stage4bShape): stream, the worker stream its launcher was handed, the ServiceAccount and the
// model token's audience the rig gave the operator route's pod block, the route's ConfigMap, and
// the issue reservation as the daemon's loader settled the run's file.
func (r *stage4bLive) shape(stream string) stage4bShape {
	return stage4bShape{stream: stream, account: kindTreeWorkerAccount, audience: kindTreeModelAudience, route: kindTreeRouteConfigMap,
		reservation: r.cfg.Runtime.Kubernetes.Resources.Issue}
}

// stage4bCredentials is what of a claim Secret's key value is a credential, as the devbox proof
// this replaces judged it: each oauth_token of a bundle directory's hosts.yml
// (sandbox.GitHubHostsKey), never the rest of that file, which names the host and the login;
// nothing of its config.yml, of the default owner (sandbox.GitHubDefaultKey) or of the renames
// (sandbox.GitHubPairsKey), which name owners and repositories the init container's arguments
// name too; and every other key's whole value: the launcher, boot, provisioning,
// Dispatch and cache tokens.
func stage4bCredentials(key, value string) []string {
	if _, hosts := sandbox.GitHubHostsDir(key); hosts {
		var tokens []string
		for _, line := range strings.Split(value, "\n") {
			if _, token, ok := strings.Cut(line, "oauth_token: "); ok {
				tokens = append(tokens, strings.TrimSpace(token))
			}
		}
		return tokens
	}
	if strings.HasPrefix(key, sandbox.GitHubConfigKey("")) || key == sandbox.GitHubDefaultKey || key == sandbox.GitHubPairsKey {
		return nil
	}
	return []string{value}
}

// stage4bEnvValues is the literal values of container's environment.
func stage4bEnvValues(container kindContainer) []string {
	var values []string
	for _, env := range container.Env {
		values = append(values, env.Value)
	}
	return values
}
