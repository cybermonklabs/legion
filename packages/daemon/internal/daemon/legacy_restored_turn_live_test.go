//go:build e2e

package daemon

import (
	"context"
	"encoding/json"
	"fmt"
	"net/http"
	"os"
	"os/exec"
	"path/filepath"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/sjawhar/legion/daemon/internal/api"
	"github.com/sjawhar/legion/daemon/internal/claim"
	"github.com/sjawhar/legion/daemon/internal/fixtureenv"
	"github.com/sjawhar/legion/daemon/internal/runtime"
	"github.com/sjawhar/legion/daemon/internal/supervise"
	"github.com/sjawhar/legion/daemon/internal/testbin"
	"github.com/sjawhar/legion/daemon/internal/testnats"
	"github.com/sjawhar/legion/daemon/internal/testwait"
)

const (
	restoredTurnSubject         = "e0f6bb13302cb283641a363a45556da125cb462c"
	restoredTurnSubjectTree     = "8546c11ac5a5b7f0e3ef4f1c4d89c801ed6bc840"
	restoredTurnEarlier         = "a6bfe1c402ae4e3474a984d247d9d17bb4d236e4"
	restoredTurnEarlierTree     = "7c56e7865d1f41dda706545d83cc09431da89448"
	restoredTurnTargetContract  = 456
	restoredTurnEarlierContract = 435
)

//nolint:paralleltest // The installed profiles and the Bazel fixture use the test environment.
func TestAnInstalledLegacyRoleRelaunchesAfterTheRestoredTurnEnds(t *testing.T) {
	fixtureenv.Live(t)
	if os.Getenv("TWO_BUILDS_PREVIOUS") != restoredTurnEarlier {
		t.Fatal("the managed previous-build pin is not the published earlier consumer")
	}
	carrier := verifyRestoredTurnSource(t)
	t.Setenv(liveOmpPathEnv, testbin.OMP(t))
	t.Setenv(liveNATSURLEnv, testnats.URL(t))
	runfiles := os.Getenv("TEST_SRCDIR")
	if runfiles == "" {
		t.Fatal("run the restored-turn case through its Bazel target")
	}
	root := filepath.Join(runfiles, "_main")
	t.Setenv(proofCheckoutEnv, root)
	bin := t.TempDir()
	for _, name := range []string{"legion", "legiond"} {
		restoredTurnLink(t, bin, name, "LEGION_TEST_RESTORED_TURN_"+strings.ToUpper(name))
	}
	t.Setenv(proofLegionEnv, filepath.Join(bin, "legion"))
	earlierBin := t.TempDir()
	restoredTurnLink(t, earlierBin, "legion", "LEGION_TEST_RESTORED_TURN_EARLIER_CLI")
	restoredTurnLink(t, earlierBin, "legiond", "LEGION_TEST_RESTORED_TURN_EARLIER_DAEMON")
	earlierPlugins := t.TempDir()
	restoredTurnLink(t, earlierPlugins, "pi-legion.tgz", "LEGION_TEST_RESTORED_TURN_EARLIER_PI_LEGION")
	restoredTurnLink(t, earlierPlugins, "pi-envoy.tgz", "LEGION_TEST_RESTORED_TURN_EARLIER_PI_ENVOY")
	current := restoredTurnBuild(t, root, restoredTurnSubject, restoredTurnSubjectTree, restoredTurnTargetContract,
		os.Getenv(proofLegionEnv), proofPluginsDir())
	old := restoredTurnBuild(t, root, restoredTurnEarlier, restoredTurnEarlierTree, restoredTurnEarlierContract,
		filepath.Join(earlierBin, "legion"), earlierPlugins)
	fmt.Printf("restored-turn inputs carrier=%s subject=%s earlier=%s daemon=%s shim=%s pi-legion=%s pi-envoy=%s\n",
		carrier, restoredTurnSubject, restoredTurnEarlier, current.Digests["legiond"], current.Digests["legion"],
		twoTreeDigest(t, filepath.Join(current.pluginArchives, "pi-legion.tgz")),
		twoTreeDigest(t, filepath.Join(current.pluginArchives, "pi-envoy.tgz")))
	version := strings.Fields(strings.SplitN(twoTreeCommandOutput(t, old.Legion, "version"), "\n", 2)[0])
	if len(version) != 4 || version[2] != "commit" || version[3] != restoredTurnEarlier {
		t.Fatal("the earlier release executable does not name its pinned commit")
	}
	inputs := &twoTreeInputs{Server: current, Client: current, Old: &old, coldStart: true}
	r := newLateCompletionLive(t, runtime.BackendOmp, inputs, "restored-turn", "")
	h := r.twoTree
	role := claim.RoleImplementer
	token := r.token(role)
	marker := "LEGACY-RESTORED-TURN"
	hold := r.panes[token].arm(marker, map[string]any{"op": "read_build"}, true)
	t.Cleanup(hold.release)
	status, _ := r.d.request(http.MethodPost, "/legion/v1/operator/claims", api.SpawnRequest{
		Tree: r.key, Issue: r.key, Role: role, Task: marker,
	}, true)
	if status != http.StatusCreated {
		t.Fatalf("the earlier daemon did not start the unconverted implementer: HTTP %d", status)
	}
	hold.awaitReached(t, 30*time.Second)
	opened := restoredTurnRead(t, r, token)
	if _, open := supervise.OpenTurnOf(opened.start, opened.end); !open || opened.state != supervise.StateWorking || opened.contract != restoredTurnEarlierContract {
		t.Fatal("the earlier installed implementer did not persist an open turn")
	}
	before := h.pane(token)
	if before.PluginCommit != restoredTurnEarlier || before.Packages["pi-legion"].Version != "35.26.1" ||
		before.Packages["pi-envoy"].Version != "33.25.1" || before.ShimDigest != old.Digests["legion"] {
		t.Fatal("the open turn did not run the earlier published pair and released shim")
	}
	oldDaemonPID := h.process.Process.Pid
	acks := restoredTurnReconnects(t, h, before.Claim.Locator.Tmux.Pane)
	h.stop()
	stopped := restoredTurnRead(t, r, token)
	if stopped != opened {
		t.Fatal("the daemon stop did not preserve the open turn in the claim store")
	}
	r.d = h.boot(current, current, nil)
	h.await("the same shim to acknowledge reconnect", func() bool {
		return restoredTurnReconnects(t, h, before.Claim.Locator.Tmux.Pane) > acks
	})
	h.await("the historical daemon to hold the replacement behind the restored turn", func() bool {
		for _, line := range daemonMessages(t, h.logs.String(), "supervise: the process speaks another plugin contract; its relaunch waits for the agent's turn to end") {
			if line["claim"] == string(token) && line["incarnation"] == before.Claim.Locator.Incarnation {
				return true
			}
		}
		return false
	})
	retained := h.pane(token)
	if restored := restoredTurnRead(t, r, token); restored != opened {
		t.Fatal("reconnect changed the durable turn before the old process had completed it")
	}
	if retained.Claim.Generation != before.Claim.Generation || retained.Session != before.Session || retained.HostPID != before.HostPID ||
		retained.HostStart != before.HostStart || retained.ShimPID != before.ShimPID || !retained.Claim.InTurn {
		t.Fatal("the historical daemon replaced the earlier consumer before its open turn ended")
	}
	hold.release()
	result := hold.awaitResult(t, 30*time.Second)
	if result.isError {
		t.Fatal("the released provider request did not complete its old role's read_build call")
	}
	h.await("one replacement to register on the historical candidate after the real turn's end", func() bool {
		for _, c := range r.d.claims() {
			if c.Token == token && c.Generation > before.Claim.Generation+1 {
				t.Fatal("more than one replacement followed the turn end")
			}
			if c.Token == token && c.Generation == before.Claim.Generation+1 && c.PluginContract == current.Contract && c.Session != "" &&
				(twoTreeClaimHeldIn(c, supervise.StateReady) || twoTreeClaimHeldIn(c, supervise.StateIdle)) {
				return true
			}
		}
		return false
	})
	restoredTurnEndBeforeReplacement(t, h, before, result.receivedAt)
	after := h.pane(token)
	if after.ShimPID == before.ShimPID || after.HostPID == before.HostPID && after.HostStart == before.HostStart ||
		after.Session != before.Session || after.PluginCommit != restoredTurnSubject || after.ShimDigest != current.Digests["legion"] {
		t.Fatal("the persisted claim did not resume its own session with one new shim and host on the historical candidate")
	}
	if _, err := os.Stat(fmt.Sprintf("/proc/%d", before.ShimPID)); !os.IsNotExist(err) {
		t.Fatal("the original shim still exists after replacement")
	}
	fmt.Printf("restored-turn installed subject=%s earlier=%s role=%s transport=unix-worker-stream daemon=%d/%d shim=%d/%d host=%d/%d generation=%d/%d\n",
		restoredTurnSubject, restoredTurnEarlier, role, oldDaemonPID, h.process.Process.Pid, before.ShimPID, after.ShimPID,
		before.HostPID, after.HostPID, before.Claim.Generation, after.Claim.Generation)
}

func verifyRestoredTurnSource(t *testing.T) string {
	t.Helper()
	subject := os.Getenv("RT_SECOND_ROOT")
	if !filepath.IsAbs(subject) {
		t.Fatal("the managed runner must mount the exact historical subject with --second-ref")
	}
	carrier := filepath.Join(filepath.Dir(subject), "src")
	git := func(root string, args ...string) string {
		t.Helper()
		full := append([]string{"--no-optional-locks", "-C", root}, args...)
		return strings.TrimSpace(twoTreeCommandOutput(t, "git", full...))
	}
	if git(subject, "rev-parse", "HEAD") != restoredTurnSubject ||
		git(subject, "rev-parse", "HEAD^{tree}") != restoredTurnSubjectTree ||
		git(carrier, "show", "-s", "--format=%P", "HEAD") != restoredTurnSubject {
		t.Fatal("the mounted historical subject or the carrier's sole parent does not match the approved source")
	}
	for _, root := range []string{subject, carrier} {
		git(root, "diff", "--quiet", "HEAD", "--")
	}
	allowed := []string{
		"MODULE.bazel",
		"packages/daemon/internal/daemon/late_completion_live_test.go",
		"packages/daemon/internal/daemon/legacy_restored_turn_live_test.go",
		"packages/daemon/internal/daemon/live_agent_proof_test.go",
		"packages/daemon/internal/daemon/test_parts.bzl",
		"packages/daemon/internal/daemon/two_tree_live_test.go",
		"packages/daemon/internal/daemon/two_tree_profile_live_test.go",
		"packages/daemon/internal/supervise/BUILD.bazel",
		"packages/daemon/internal/supervise/stale_contract_test.go",
		"packages/envoy/scripts/BUILD.bazel",
		"packages/envoy/scripts/require-one-go-test-pass.sh",
	}
	paths := strings.Split(git(carrier, "diff", "--name-only", "--no-renames", restoredTurnSubject, "HEAD", "--"), "\n")
	if !slices.Equal(paths, allowed) {
		t.Fatal("the carrier is not the reviewed test-only delta from the separately mounted historical subject")
	}
	return git(carrier, "rev-parse", "HEAD")
}

func restoredTurnEndBeforeReplacement(t *testing.T, h *twoTreeHarness, before twoTreePane, receivedAt time.Time) {
	t.Helper()
	var ended, restarted int
	for _, line := range daemonMessages(t, h.logs.String(), "supervise: ") {
		if line["claim"] != string(before.Claim.Token) {
			continue
		}
		switch line["msg"] {
		case "supervise: the turn of the working row is over; the agent of a shim that numbers no turn end is in no prompt":
			t.Fatal("the restored turn was inferred idle instead of ending on the old shim's stream")
		case "supervise: a turn ended":
			_, providerOutcome := line["sequence"]
			if line["generation"] != float64(before.Claim.Generation) || line["endRead"] == false || providerOutcome {
				continue
			}
			raw, _ := line["time"].(string)
			at, err := time.Parse(time.RFC3339Nano, raw)
			if err != nil || at.Before(receivedAt) {
				t.Fatal("the old shim's observed end did not follow its marked tool result at the provider")
			}
			ended++
		case "supervise: the process speaks another plugin contract; relaunching it onto the current plugin":
			if ended == 0 || line["incarnation"] != before.Claim.Locator.Incarnation {
				t.Fatal("the old generation did not report its turn end before the replacement decision")
			}
			restarted++
		}
	}
	if ended != 1 || restarted != 1 {
		t.Fatalf("the old generation recorded %d ends and %d replacement decisions, want one each", ended, restarted)
	}
	fmt.Println("restored-turn order: persisted open turn; same shim reconnected; held tool result returned; old shim ended turn; one replacement decision")
}

func restoredTurnLink(t *testing.T, dir, name, variable string) {
	t.Helper()
	rel := os.Getenv(variable)
	if rel == "" {
		t.Fatalf("the restored-turn target did not provide %s", variable)
	}
	src := filepath.Join(os.Getenv("TEST_SRCDIR"), rel)
	if err := os.Symlink(src, filepath.Join(dir, name)); err != nil {
		t.Fatalf("stage the pinned input %s: %v", variable, err)
	}
}

func restoredTurnBuild(t *testing.T, root, commit, tree string, contract int, legion, pluginArchives string) twoTreeBuild {
	t.Helper()
	if legion == "" || pluginArchives == "" {
		t.Fatal("the restored-turn target must provide both daemon binaries and the two plugin archives")
	}
	if got := twoTreeCommandOutput(t, legion, "version", "--contracts"); !strings.HasPrefix(got, fmt.Sprintf("contract %d\n", contract)) {
		t.Fatal("the executable does not speak the source-derived contract")
	}
	source := filepath.Join(t.TempDir(), "source.json")
	body, err := json.Marshal(map[string]string{"commit": commit, "tree": tree})
	if err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(source, body, 0600); err != nil {
		t.Fatal(err)
	}
	return twoTreeBuild{Ref: commit, Commit: commit, Tree: tree, Root: root, Legion: legion, Contract: contract,
		SourceContract: contract, SourceEvidence: source, pluginArchives: pluginArchives, Digests: map[string]string{
			"legion": twoTreeDigest(t, legion), "legiond": twoTreeDigest(t, filepath.Join(filepath.Dir(legion), "legiond")),
			"source-contracts": twoTreeDigest(t, source),
		}}
}

type restoredTurnRow struct {
	generation uint64
	state      supervise.ClaimState
	contract   int
	start, end time.Time
}

func restoredTurnRead(t *testing.T, r *lateCompletionLive, token claim.Token) restoredTurnRow {
	t.Helper()
	var row restoredTurnRow
	if err := r.st.Pool().QueryRow(context.Background(), `
		select generation, state, plugin_contract, coalesce(last_turn_start, 'epoch'), coalesce(last_turn_end, 'epoch')
		from claims where token = $1`, token).Scan(&row.generation, &row.state, &row.contract, &row.start, &row.end); err != nil {
		t.Fatal("cannot read the real claim before and after daemon stop")
	}
	return row
}

func restoredTurnReconnects(t *testing.T, h *twoTreeHarness, pane string) int {
	t.Helper()
	cmd := exec.CommandContext(testwait.Context(t), h.tmuxPath, "-L", "legion-"+strings.ToLower(h.cfg.Project), "capture-pane", "-pJ", "-S", "-", "-t", pane)
	cmd.Env = append(fixtureenv.Isolated(h.home), "TMUX_TMPDIR="+h.cfg.StateDir)
	out, err := cmd.Output()
	if err != nil {
		t.Fatal("cannot observe the owned pane's worker-stream acknowledgments")
	}
	count := 0
	for _, line := range strings.Split(string(out), "\n") {
		if strings.Contains(line, "[worker-shim] daemon stream ") && strings.Contains(line, " connected after ") {
			count++
		}
	}
	return count
}
