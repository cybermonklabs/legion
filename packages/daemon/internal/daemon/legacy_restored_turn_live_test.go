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
	for _, build := range []twoTreeBuild{old, current} {
		fmt.Printf("restored-turn inputs source=%s tree=%s contract=%d daemon=%s shim=%s pi-legion=%s pi-envoy=%s\n",
			build.Commit, build.Tree, build.Contract, build.Digests["legiond"], build.Digests["legion"],
			build.Digests["pi-legion.tgz"], build.Digests["pi-envoy.tgz"])
	}
	version := strings.Fields(strings.SplitN(twoTreeCommandOutput(t, old.Legion, "version"), "\n", 2)[0])
	if len(version) != 4 || version[2] != "commit" || version[3] != restoredTurnEarlier {
		t.Fatal("the earlier release executable does not name its pinned commit")
	}
	rpcEvidence := filepath.Join(t.TempDir(), "legacy-rpc-counts")
	inputs := &twoTreeInputs{Server: current, Client: current, Old: &old, coldStart: true, oldOmpRPC: rpcEvidence}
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
	initialRPC := restoredTurnRPCCounts(t, rpcEvidence)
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
	h.await("the legacy get_state request and streaming answer", func() bool {
		got := restoredTurnRPCCounts(t, rpcEvidence).since(initialRPC)
		return got.requests > 0 && got.streaming > 0
	})
	rpc := restoredTurnRPCCounts(t, rpcEvidence).since(initialRPC)
	if rpc.requests < 1 || rpc.streaming != 1 || rpc.other != 0 || rpc.ends != 0 {
		t.Fatalf("held legacy turn at reconnect: get_state requests=%d, streaming=%d, other=%d, ends=%d; want a streaming answer and no idle answer or end",
			rpc.requests, rpc.streaming, rpc.other, rpc.ends)
	}
	fmt.Printf("restored-turn legacy get_state: requests=%d streaming=%d other=%d absent=%d before releasing the turn\n",
		rpc.requests, rpc.streaming, rpc.other, rpc.requests-rpc.streaming-rpc.other)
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
	if got := restoredTurnRPCCounts(t, rpcEvidence).since(initialRPC).ends; got != 1 {
		t.Fatalf("the original Oh My Pi process emitted %d agent_end frames after reconnect, want one", got)
	}
	after := h.pane(token)
	if after.ShimPID == before.ShimPID || after.HostPID == before.HostPID && after.HostStart == before.HostStart ||
		after.Session != before.Session || after.PluginCommit != restoredTurnSubject || after.ShimDigest != current.Digests["legion"] {
		t.Fatal("the persisted claim did not resume its own session with one new shim and host on the historical candidate")
	}
	if after.Packages["pi-legion"].Version != "18.14.1" || after.Packages["pi-envoy"].Version != "16.12.1" {
		t.Fatal("the replacement did not load the historical subject's built plugin pair")
	}
	if _, err := os.Stat(fmt.Sprintf("/proc/%d", before.ShimPID)); !os.IsNotExist(err) {
		t.Fatal("the original shim still exists after replacement")
	}
	fmt.Printf("restored-turn installed subject=%s earlier=%s role=%s transport=unix-worker-stream daemon=%d/%d shim=%d/%d host=%d/%d generation=%d/%d\n",
		restoredTurnSubject, restoredTurnEarlier, role, oldDaemonPID, h.process.Process.Pid, before.ShimPID, after.ShimPID,
		before.HostPID, after.HostPID, before.Claim.Generation, after.Claim.Generation)
}

type restoredTurnRPC struct {
	requests, streaming, other, ends int
}

func (r restoredTurnRPC) since(before restoredTurnRPC) restoredTurnRPC {
	return restoredTurnRPC{r.requests - before.requests, r.streaming - before.streaming, r.other - before.other, r.ends - before.ends}
}

func restoredTurnRPCCounts(t *testing.T, path string) restoredTurnRPC {
	t.Helper()
	body, err := os.ReadFile(path)
	if os.IsNotExist(err) {
		return restoredTurnRPC{}
	}
	if err != nil {
		t.Fatal("cannot read the legacy shim's test-owned RPC counters")
	}
	var r restoredTurnRPC
	for _, row := range strings.Fields(string(body)) {
		switch row {
		case "request":
			r.requests++
		case "streaming":
			r.streaming++
		case "other":
			r.other++
		case "end":
			r.ends++
		default:
			t.Fatal("unexpected record in legacy RPC counters")
		}
	}
	return r
}

const restoredTurnRPCDriver = `import { appendFileSync } from "node:fs";
import { spawn } from "node:child_process";
import { createInterface } from "node:readline";

const [evidence, profile, executable, ...args] = process.argv.slice(2);
const agent = spawn(executable, args, {
  env: { ...process.env, OMP_PROFILE: profile },
  stdio: ["pipe", "pipe", "inherit"],
});
const requests = new Set();
const record = (name) => appendFileSync(evidence, name + "\n");
const parse = (line) => { try { return JSON.parse(line); } catch { return null; } };

for (const signal of ["SIGTERM", "SIGINT", "SIGHUP"]) {
  process.on(signal, () => agent.kill(signal));
}
void (async () => {
  for await (const line of createInterface({ input: process.stdin, crlfDelay: Infinity })) {
    const frame = parse(line);
    if (frame?.type === "get_state" && typeof frame.id === "string" && !frame.id.startsWith("legion-shim-")) {
      requests.add(frame.id);
      record("request");
    }
    agent.stdin.write(line + "\n");
  }
  agent.stdin.end();
})();
void (async () => {
  for await (const line of createInterface({ input: agent.stdout, crlfDelay: Infinity })) {
    const frame = parse(line);
    if (frame?.type === "response" && requests.delete(frame.id)) {
      record(frame.success === true && frame.data?.isStreaming === true ? "streaming" : "other");
    } else if (frame?.type === "agent_end") {
      record("end");
    }
    process.stdout.write(line + "\n");
  }
})();
agent.on("close", (code) => {
  process.stdin.destroy();
  process.exitCode = code ?? 1;
});
`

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
			"pi-legion.tgz":    twoTreeDigest(t, filepath.Join(pluginArchives, "pi-legion.tgz")),
			"pi-envoy.tgz":     twoTreeDigest(t, filepath.Join(pluginArchives, "pi-envoy.tgz")),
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
