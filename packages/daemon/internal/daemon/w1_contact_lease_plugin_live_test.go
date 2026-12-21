//go:build e2e

package daemon

import (
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"fmt"
	"os"
	"os/exec"
	"path/filepath"
	"strconv"
	"strings"
	"testing"
	"time"

	"github.com/sjawhar/legion/daemon/internal/claim"
	"github.com/sjawhar/legion/daemon/internal/execfile"
	"github.com/sjawhar/legion/daemon/internal/runtime"
	"github.com/sjawhar/legion/daemon/internal/supervise"
)

func TestR1LeasePluginRemindersLive(t *testing.T) {
	// Not parallel: it gives the process back the operator's own environment, as t.Setenv does (fixtureenv.Live, which startRig calls first).
	mode := w1LeaseSelection(t, false)
	marker := "W1-LEASE-STARTUP-" + randomSuffix(t)
	x := w1LeaseNew(t, mode, "scripts/e2e/daemon-wait-lease-plugin-1.sh", marker+": reply WAITING: the daemon is still starting. Call no tool.", false)
	model := newCompletionStandin(t, rigModelProvider, runtime.BackendOmp)
	writeProofFile(t, filepath.Join(x.home, ".omp", "profiles", x.profile, "agent", "models.yml"), "providers:\n"+standinProviderEntry(rigModelProvider, model.url, true))
	x.rt.claimEnvironment = func(claim.Token) []string {
		return []string{"LEGION_STALL_WAITING_MS=" + w1LeaseMilliseconds(5*time.Minute)}
	}
	register := x.bootReporters()
	queued := x.snapshot("daemon-task-queued-before-target-ready")
	if queued.Pending == nil || !strings.Contains(queued.Pending.Task, marker) || queued.LastReady != nil {
		t.Fatal("the real daemon task was not queued before the third ready")
	}
	origin := x.firstReady(register, true)
	pod := x.rt.podUIDFor(x.target)
	x.apiProxy.set(pod, w1LeaseReadyRoute, w1APIDropAnswer)
	x.policy(pod, "*", w1APIForward)
	replacement := x.apiProxy.armClaim(x.target, pod, w1LeaseRegisterRoute, w1APIRequest, w1APIRefuse)
	t.Cleanup(replacement.resume)
	x.await("a real OMP turn released while ready still retries", 2*time.Minute, func() bool {
		return w1LeaseModelSawPrompt(model.modelStandin, marker) && x.claim(x.target).LastTurnStart != nil
	})
	turned := x.snapshot("startup-handler-released-real-daemon-task")
	registered := x.records(x.target, w1LeaseRegisterRoute, time.Time{}, origin)
	if len(registered) == 0 || turned.LastTurnStart == nil {
		t.Fatal("the startup-handler/turn timeline is absent")
	}
	if turned.LastTurnStart.Sub(registered[0].RequestedAt) < 25*time.Second {
		t.Fatalf("the held startup task ran before the real 30-second session_start wait: register=%s turn=%s", registered[0].RequestedAt, turned.LastTurnStart)
	}
	x.event("real-startup-handler-release", map[string]any{"register_request": registered[0].RequestedAt, "first_ready": origin, "turn_start": turned.LastTurnStart, "task": marker})
	if mode.smoke {
		x.until(time.Now().Add(15*time.Second), "short-unanswered-ready-turn", x.liveCheck)
		x.apiProxy.set(pod, w1LeaseReadyRoute, w1APIForward)
		x.smokeFinish(time.Now())
	} else if mode.control {
		x.until(origin.Add(70*time.Minute), "every-owed-renews-first-process-at-70m", x.liveCheck)
		x.assertReminderReads(origin, true)
		x.event("specified-mutant-observed", "unmarked reminders renewed the first process through 70m while ready still retried")
	} else {
		x.lapse(origin)
		x.assertReminderReads(origin, false)
		x.noCharge(x.reporters...)
	}
	if x.episodeCount("start") != 0 {
		t.Fatal("the reminder row manufactured a shared outage despite healthy witnesses")
	}
	x.finish("real-plugin-reminders-complete")
}

func w1LeaseModelSawPrompt(model *modelStandin, marker string) bool {
	model.mu.Lock()
	defer model.mu.Unlock()
	for _, body := range model.requests {
		seen := readStandinRequest([]byte(body), time.Time{}, "W1-NO-SUBAGENT-MARKER")
		if promptCarrying(marker)(seen) {
			return true
		}
	}
	return false
}

func (x *w1LeaseRun) assertReminderReads(origin time.Time, renewingMutant bool) {
	x.t.Helper()
	until := time.Now()
	reads := x.reads(x.target, false, origin, until)
	if len(reads) < 10 {
		x.t.Fatalf("the five-minute reminder run supplied only %d actual unmarked owed reads", len(reads))
	}
	for _, request := range x.records(x.target, w1LeaseOwedRoute, origin, until) {
		if request.Lease {
			x.t.Fatalf("the boot whose ready never returned sent a marked owed request: %+v", request)
		}
	}
	for _, request := range x.records(x.target, w1LeaseReadyRoute, origin, until) {
		if request.Answer == "written" {
			x.t.Fatalf("ready returned during the unanswered-boot reminder proof: %+v", request)
		}
	}
	attempts := x.records(x.target, w1LeaseReadyRoute, until.Add(-6*time.Minute), until)
	if len(attempts) == 0 {
		x.t.Fatal("ready stopped retrying before the lease observation")
	}
	previous := origin
	for _, read := range reads {
		if read.RequestedAt.Sub(previous) > 6*time.Minute {
			x.t.Fatalf("five-minute reminder cadence has a %s gap", read.RequestedAt.Sub(previous))
		}
		previous = read.RequestedAt
	}
	if until.Sub(previous) > 6*time.Minute {
		x.t.Fatal("reminders stopped before the observation ended")
	}
	renewals := x.logs(func(record loggedRecord) bool {
		return record.Message == supervise.ContactLeaseLine && record.Attrs["claim"] == string(x.target) && record.Attrs["action"] == "renew" && !record.at.Before(origin)
	})
	if renewingMutant {
		if len(renewals) < 10 {
			x.t.Fatal("the every-owed control has no actual daemon renewals from its unmarked reads")
		}
	} else if len(renewals) != 0 {
		x.t.Fatalf("unmarked reminders renewed the normal lease: %+v", renewals)
	}
	x.event("reminder-evidence", map[string]any{"reads": reads, "renewals": renewals, "ready_attempts": attempts})
}

func TestR1LeasePluginToolCompactionLive(t *testing.T) {
	// Not parallel: it gives the process back the operator's own environment, as t.Setenv does (fixtureenv.Live, which startRig calls first).
	mode := w1LeaseSelection(t, false)
	marker := "W1-LEASE-LONG-TOOL-" + randomSuffix(t)
	x := w1LeaseNew(t, mode, "scripts/e2e/daemon-wait-lease-plugin-2.sh", marker+": run w1_lease_foreground_process once, then reply ANSWERED.", true)
	model := newScriptedStandin(t, rigModelProvider, "W1-NO-SUBAGENT-MARKER")
	writeProofFile(t, filepath.Join(x.home, ".omp", "profiles", x.profile, "agent", "models.yml"), "providers:\n"+standinProviderEntry(rigModelProvider, model.url, true))
	operator := filepath.Join(t.TempDir(), "compaction.yml")
	writeProofFile(t, operator, "compaction:\n  keepRecentTokens: 1\n")
	priorOverlays := x.rt.overlays
	x.rt.overlays = func(token claim.Token) []string { return append([]string{operator}, priorOverlays(token)...) }
	toolLog := filepath.Join(x.evidence, "lease-real-tool.jsonl")
	w1LeaseInstallForegroundTool(t, x, toolLog)
	if mode.control {
		x.installHealthyWitnesses()
	}
	length := x.interval(2*time.Hour, 70*time.Second)
	model.callTool(promptCarrying(marker), "w1_lease_foreground_process", map[string]any{"seconds": int(length / time.Second)})
	register := x.bootReporters()
	origin := x.firstReady(register, false)
	x.await("the first turn's actual foreground child process", paneReady, func() bool { return len(w1LeaseToolEvents(t, toolLog, "start")) > 0 })
	started := w1LeaseToolEvents(t, toolLog, "start")[0]
	toolStart := time.UnixMilli(started.At)
	toolTicks, live, err := startTicks(started.PID)
	if err != nil || !live || started.Seconds != int(length/time.Second) {
		t.Fatalf("the long tool did not launch its real child: %+v live=%v err=%v", started, live, err)
	}
	command, err := os.ReadFile("/proc/" + strconv.Itoa(started.PID) + "/cmdline")
	if err != nil {
		t.Fatal(err)
	}
	argv := strings.Split(string(command), "\x00")
	if len(argv) < 2 || filepath.Base(argv[0]) != "sleep" || argv[1] != strconv.Itoa(started.Seconds) {
		t.Fatalf("the actual tool child is not its requested foreground command: %q", argv)
	}
	x.event("real-tool-command", map[string]any{"pid": started.PID, "argv": argv})
	x.event("real-tool-start", map[string]any{"tool": started, "pid_start_ticks": toolTicks, "first_ready": origin, "ordinary_role": "implementer", "ordinary_allowance": "4h"})
	if mode.control && !mode.smoke {
		replacement := x.apiProxy.armClaim(x.target, x.rt.podUIDFor(x.target), w1LeaseRegisterRoute, w1APIRequest, w1APIRefuse)
		t.Cleanup(replacement.resume)
		lapse := x.lapse(origin)
		if !lapse.Before(toolStart.Add(2 * time.Hour)) {
			t.Fatal("the turn-end control did not lapse inside the real two-hour tool")
		}
		for _, token := range x.reporters {
			x.cadence(token, toolStart, lapse)
			x.noCharge(token)
		}
		if x.episodeCount("start") != 0 {
			t.Fatal("the turn-end mutation broke the healthy witnesses and manufactured shared-outage credit")
		}
		x.event("specified-mutant-observed", map[string]any{"lease_lapse": lapse, "tool_start": toolStart, "tool_would_end": toolStart.Add(2 * time.Hour), "healthy_reporter_pods": x.reporters})
		x.finish("turn-end-only-control-complete")
		return
	}
	x.until(toolStart.Add(length), "real-foreground-tool", func() {
		x.liveCheck()
		nowTicks, live, err := startTicks(started.PID)
		if time.Now().Before(toolStart.Add(length-time.Second)) && (err != nil || !live || nowTicks != toolTicks) {
			t.Fatalf("the actual foreground child stopped before its required duration: pid=%d ticks=%d live=%v err=%v", started.PID, nowTicks, live, err)
		}
	})
	x.await("the real tool's completed child and result", time.Minute, func() bool {
		return len(w1LeaseToolEvents(t, toolLog, "end")) > 0 && w1LeaseModelSawResult(model, "W1-LEASE-TOOL-COMPLETED")
	})
	ended := w1LeaseToolEvents(t, toolLog, "end")[0]
	toolEnd := time.UnixMilli(ended.At)
	if ended.PID != started.PID || ended.Code != 0 || toolEnd.Sub(toolStart) < length {
		t.Fatalf("the actual tool ended early or failed: start=%+v end=%+v", started, ended)
	}
	x.await("the tool turn to finish before compaction", paneReady, func() bool { return x.claim(x.target).State == string(supervise.StateIdle) })
	if !mode.control {
		x.cadence(x.target, toolStart, toolEnd)
	}
	for _, token := range x.reporters {
		x.cadence(token, toolStart, toolEnd)
	}
	session := x.claim(x.target).SessionFile
	before := len(readCompactionEntries(t, session))
	model.paneStandin.mu.Lock()
	model.paneStandin.summary, model.paneStandin.held = summaryHolds, 70*time.Second
	model.paneStandin.mu.Unlock()
	result := make(chan w1LeaseCommandResult, 1)
	go func() {
		out, err := x.legionClaimsTry("compact", "--claim", string(x.target), "--wait", "2m")
		result <- w1LeaseCommandResult{out: out, err: err}
	}()
	x.await("the real claim to enter actual compaction", time.Minute, func() bool { return x.claim(x.target).Compacting })
	compactStart := time.Now()
	x.snapshot("actual-compaction-started")
	x.until(compactStart.Add(65*time.Second), "actual-compaction-with-marked-reads", x.liveCheck)
	select {
	case answer := <-result:
		if answer.err != nil {
			t.Fatalf("actual claims compact: %v\n%s", answer.err, answer.out)
		}
		x.event("claims-compact-command", answer.out)
	case <-time.After(2 * time.Minute):
		t.Fatal("actual claims compact never finished")
	}
	compactEnd := time.Now()
	entries := readCompactionEntries(t, session)
	if len(entries) <= before || strings.TrimSpace(entries[len(entries)-1].Summary) == "" || entries[len(entries)-1].Method != compactHandoffMethod {
		t.Fatalf("the real compaction produced no persisted handoff summary: %+v", entries)
	}
	if !mode.control {
		x.cadence(x.target, compactStart, compactEnd)
	}
	for _, token := range x.reporters {
		x.cadence(token, compactStart, compactEnd)
	}
	x.liveCheck()
	if x.episodeCount("start") != 0 {
		t.Fatal("healthy tool/compaction fleet opened a shared outage")
	}
	x.event("actual-compaction-completed", map[string]any{"start": compactStart, "end": compactEnd, "entry": entries[len(entries)-1], "session_file": session})
	x.finish("real-two-hour-tool-and-compaction-complete")
}

type w1LeaseCommandResult struct {
	out string
	err error
}

type w1LeaseToolEvent struct {
	Event   string `json:"event"`
	At      int64  `json:"at"`
	PID     int    `json:"pid"`
	Seconds int    `json:"seconds"`
	Code    int    `json:"code"`
	Call    string `json:"call"`
}

func w1LeaseToolEvents(t *testing.T, path, event string) []w1LeaseToolEvent {
	t.Helper()
	body, err := os.ReadFile(path)
	if os.IsNotExist(err) {
		return nil
	}
	if err != nil {
		t.Fatal(err)
	}
	var events []w1LeaseToolEvent
	for _, line := range strings.Split(string(body), "\n") {
		if strings.TrimSpace(line) == "" {
			continue
		}
		var read w1LeaseToolEvent
		if json.Unmarshal([]byte(line), &read) != nil {
			continue
		}
		if read.Event == event {
			events = append(events, read)
		}
	}
	return events
}

func w1LeaseModelSawResult(model *scriptedStandin, text string) bool {
	model.mu.Lock()
	defer model.mu.Unlock()
	for _, seen := range model.seen {
		if !seen.prompt && !seen.side && strings.Contains(seen.last, text) {
			return true
		}
	}
	return false
}

func w1LeaseInstallForegroundTool(t *testing.T, x *w1LeaseRun, log string) {
	t.Helper()
	plugin := t.TempDir()
	writeProofFile(t, filepath.Join(plugin, "package.json"), `{"name":"w1-lease-live-tool","version":"0.0.0","type":"module","omp":{"extensions":["extension.js"]}}`)
	writeProofFile(t, filepath.Join(plugin, "extension.js"), `import { spawn } from "node:child_process";
import { appendFileSync } from "node:fs";
export default function (pi) {
  pi.registerTool({
    name: "w1_lease_foreground_process", label: "Foreground lease proof process",
    description: "Run a real foreground child for the requested number of seconds.",
    parameters: pi.zod.object({ i: pi.zod.string().optional(), seconds: pi.zod.number().int().positive() }),
    async execute(call, input, signal) {
      if (!Number.isInteger(input.seconds) || input.seconds < 1) throw new Error("seconds must be a positive integer");
      const began = Date.now();
      const child = spawn("sleep", [String(input.seconds)], { stdio: "ignore" });
      const record = (event, code = 0) => appendFileSync(`+strconv.Quote(log)+`, JSON.stringify({ event, at: event === "start" ? began : Date.now(), pid: child.pid, seconds: input.seconds, code, call }) + "\n");
      const abort = () => child.kill("SIGTERM");
      signal?.addEventListener("abort", abort, { once: true });
      try {
        const code = await new Promise((resolve, reject) => {
          child.once("error", reject);
          child.once("spawn", () => { record("start"); if (signal?.aborted) abort(); });
          child.once("exit", (code) => resolve(code ?? -1));
        });
        record("end", code);
        if (signal?.aborted || code !== 0) throw new Error("foreground process did not complete");
        return { content: [{ type: "text", text: "W1-LEASE-TOOL-COMPLETED" }], details: { pid: child.pid, seconds: input.seconds } };
      } finally { signal?.removeEventListener("abort", abort); }
    }
  });
}
`)
	source, err := os.ReadFile(filepath.Join(plugin, "extension.js"))
	if err != nil {
		t.Fatal(err)
	}
	writeProofFile(t, filepath.Join(x.evidence, "lease-tool-extension.js"), string(source))
	cmd := exec.Command(x.omp, "plugin", "install", plugin)
	cmd.Dir = plugin
	cmd.Env = []string{"PATH=" + os.Getenv("PATH"), "HOME=" + x.home, "OMP_PROFILE=" + x.profile, "TMPDIR=" + os.Getenv("TMPDIR")}
	if out, err := cmd.CombinedOutput(); err != nil {
		t.Fatalf("install real foreground tool: %v\n%s", err, out)
	}
	x.event("foreground-tool-installed", map[string]any{"plugin": plugin, "evidence": log, "tool": "w1_lease_foreground_process", "declared_deadline": "none", "call_allowance": "4h"})
}

func (x *w1LeaseRun) installHealthyWitnesses() {
	x.t.Helper()
	root := os.Getenv("LEGION_E2E_R1_WITNESS_ROOT")
	if root == "" || filepath.Clean(root) == filepath.Clean(proofCheckoutRoot(x.t)) {
		x.t.Fatal("turn-end control needs LEGION_E2E_R1_WITNESS_ROOT: a separate unmutated checkout of the identical head")
	}
	if _, err := os.Stat(filepath.Join(root, "go.work")); err != nil {
		x.t.Fatalf("unmutated witness checkout: %v", err)
	}
	work := x.t.TempDir()
	home, profile := filepath.Join(work, "healthy-witness-home"), x.profile+"-healthy"
	x.witnessHome, x.witnessProfile = x.home, profile
	installProofPlugins(x.t, root, work, home, profile, x.omp)
	agent := filepath.Join(home, ".omp", "profiles", profile, "agent")
	if err := os.MkdirAll(agent, 0o700); err != nil {
		x.t.Fatal(err)
	}
	for _, name := range []string{"models.yml", "config.yml"} {
		body, err := os.ReadFile(filepath.Join(x.home, ".omp", "profiles", x.profile, "agent", name))
		if err != nil {
			x.t.Fatal(err)
		}
		writeProofFile(x.t, filepath.Join(agent, name), string(body))
	}
	cmd := exec.Command(x.omp, "config", "list")
	cmd.Dir = work
	cmd.Env = []string{"PATH=" + os.Getenv("PATH"), "HOME=" + home, "OMP_PROFILE=" + profile, "TMPDIR=" + os.Getenv("TMPDIR")}
	if out, err := cmd.CombinedOutput(); err != nil {
		x.t.Fatalf("initialize healthy witness profile: %v\n%s", err, out)
	}
	// The staging home's cleanup precedes the rig's session capture; the live profile must share the rig home's longer lifetime.
	w1LeaseCopyProfile(x.t, filepath.Join(home, ".omp", "profiles", profile), filepath.Join(x.home, ".omp", "profiles", profile))
	x.rt.claimEnvironment = func(token claim.Token) []string {
		if token == x.target {
			return nil
		}
		return []string{"HOME=" + x.home, "OMP_PROFILE=" + profile}
	}
	for _, entry := range []struct{ packageName, bundle string }{{"pi-envoy", "envoy.js"}, {"pi-legion", "legion.js"}} {
		for _, selected := range []struct{ directory, kind, profile string }{{work, "unmutated-witness-bundle", profile}, {filepath.Dir(x.home), "mutated-target-bundle", x.profile}} {
			body, err := os.ReadFile(filepath.Join(selected.directory, entry.packageName, "dist", entry.bundle))
			if err != nil {
				x.t.Fatalf("read selected plugin bundle: %v", err)
			}
			sum := sha256.Sum256(body)
			sourceRoot, claims := root, x.reporters
			if selected.kind == "mutated-target-bundle" {
				sourceRoot, claims = proofCheckoutRoot(x.t), []claim.Token{x.target}
			}
			x.event(selected.kind, map[string]any{"root": sourceRoot, "profile": selected.profile, "package": entry.packageName, "sha256": hex.EncodeToString(sum[:]), "claims": claims})
		}
	}
}

func w1LeaseCopyProfile(t *testing.T, source, destination string) {
	t.Helper()
	err := filepath.WalkDir(source, func(path string, entry os.DirEntry, err error) error {
		if err != nil {
			return err
		}
		relative, err := filepath.Rel(source, path)
		if err != nil {
			return err
		}
		to := filepath.Join(destination, relative)
		info, err := entry.Info()
		if err != nil {
			return err
		}
		switch {
		case entry.IsDir():
			return os.MkdirAll(to, info.Mode().Perm())
		case info.Mode()&os.ModeSymlink != 0:
			target, err := os.Readlink(path)
			if err != nil {
				return err
			}
			return os.Symlink(target, to)
		case info.Mode().IsRegular():
			body, err := os.ReadFile(path)
			if err != nil {
				return err
			}
			return execfile.Write(to, body, info.Mode().Perm())
		default:
			return fmt.Errorf("profile path %s is not a directory, symlink or regular file", path)
		}
	})
	if err != nil {
		t.Fatalf("copy healthy witness profile without changing the rig home's cleanup lifetime: %v", err)
	}
}
