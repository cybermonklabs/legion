// Each launch's role profile on the daemon's records and answers: the claim_launches row of the
// launch, the daemon's answers about the claim — the operator's claims route, which reads the
// claim's machine (supervise.Machine.View), and the state route's claim view, which reads the
// store — and the record of each run of the step the claim's agent works, as Dispatch holds it.
//
// Each row walks one issue on the whole daemon over the real Dispatch (stepRecordsRig), its
// planner playing the agent, and states all three. A project's role_profile changes as an
// operator changes it: the setting, then a restart, the planner's pane outliving the daemon, then
// a relaunch of the planner.
package daemon

import (
	"context"
	"fmt"
	"os"
	"slices"
	"strconv"
	"testing"
	"time"

	"github.com/jackc/pgx/v5"

	"github.com/sjawhar/legion/daemon/internal/api"
	"github.com/sjawhar/legion/daemon/internal/capabilities/capabilitiestest"
	"github.com/sjawhar/legion/daemon/internal/claim"
	"github.com/sjawhar/legion/daemon/internal/config"
	"github.com/sjawhar/legion/daemon/internal/phase"
	"github.com/sjawhar/legion/daemon/internal/record"
	"github.com/sjawhar/legion/daemon/internal/runtime"
	"github.com/sjawhar/legion/daemon/internal/runtime/fake"
	"github.com/sjawhar/legion/daemon/internal/shimwire"
	"github.com/sjawhar/legion/daemon/internal/store"
	"github.com/sjawhar/legion/daemon/internal/testwait"
)

// The state table. A launch names the profile it ran, on its row and in every answer of the
// claim, from the moment its process started, and the profile of no try that started nothing: a
// try the runtime held or refused leaves every answer naming the last launch that started. The
// root architect, launched once at the first boot, keeps naming its own launch's profile after the
// setting changes. A relaunch whose profile differs from the first launch of the run its agent
// works ends that run stopped, naming its own launches' profile, and the step runs again under the
// relaunch, naming the new one; a relaunch on the same profile stays in its run, which counts the
// calls of both launches. A Claude Code agent relaunched after the switch starts a fresh session
// and splits its run the same way. The final totals of a launch that reach the store before the
// write that records its process add its row with that launch's profile, which the write then
// leaves. A row of a launch of the release before, which a read added with no profile, stays
// unknown: the claim and its run name none, never the setting.
//
// The negative control on the release before this change, which the pull request records: the
// failed try's row, under which the operator's answer names rebuilt, the profile of a try that
// started no process, while the store's names legacy.
func TestLaunchProfileTracksActualRuns(t *testing.T) {
	t.Parallel()
	t.Run("a launch with no setting", func(t *testing.T) {
		r := newProfileRig(t, "", nil)
		planner, first := r.plannerTakes()
		r.wantProfileAnswers("the planner's launch", profileAnswers{operator: "legacy", state: "legacy", architect: "legacy"})
		r.wantLaunchRows(planner.token, launchAt(first, "legacy"))
		r.finish(planner, "plan", plannedRound, phase.Implementing)
		r.waitPlanningRuns(planningRun{attempt: 1, result: "passed", profile: "legacy", calls: 1})
	})
	t.Run("a launch with rebuilt", func(t *testing.T) {
		r := newProfileRig(t, config.RoleProfileRebuilt, nil)
		planner, first := r.plannerTakes()
		r.wantProfileAnswers("the planner's launch", profileAnswers{operator: "rebuilt", state: "rebuilt", architect: "rebuilt"})
		r.wantLaunchRows(planner.token, launchAt(first, "rebuilt"))
		r.finish(planner, "plan", plannedRound, phase.Implementing)
		r.waitPlanningRuns(planningRun{attempt: 1, result: "passed", profile: "rebuilt", calls: 1})
	})
	t.Run("a relaunch in its session after a switch", func(t *testing.T) {
		r := newProfileRig(t, "", nil)
		planner, first := r.plannerTakes()
		r.switchTo(config.RoleProfileRebuilt)
		r.wantProfileAnswers("the switch, before any relaunch", profileAnswers{operator: "legacy", state: "legacy", architect: "legacy"})
		planner.exit(true)
		relaunch := r.wantResumedOn(planner, config.RoleProfileRebuilt)
		r.relaunchTakes(planner)
		r.wantProfileAnswers("the relaunch", profileAnswers{operator: "rebuilt", state: "rebuilt", architect: "legacy"})
		r.wantLaunchRows(planner.token, launchAt(first, "legacy"), launchAt(relaunch, "rebuilt"))
		r.finish(planner, "plan", plannedRound, phase.Implementing)
		r.waitPlanningRuns(planningRun{attempt: 1, result: "stopped", profile: "legacy", calls: 1},
			planningRun{attempt: 2, result: "passed", profile: "rebuilt", calls: 1})
	})
	t.Run("a held try, then the launch", func(t *testing.T) {
		r := newProfileRig(t, "", nil)
		planner, first := r.plannerTakes()
		r.switchTo(config.RoleProfileRebuilt)
		release := r.holdResumes(0)
		planner.exit(true)
		held := r.wantResumedOn(planner, config.RoleProfileRebuilt)
		r.wantProfileAnswers("the try the runtime holds", profileAnswers{operator: "legacy", state: "legacy", architect: "legacy"})
		r.wantLaunchRows(planner.token, launchAt(first, "legacy"))
		release()
		r.relaunchTakes(planner)
		r.wantProfileAnswers("the held try's launch", profileAnswers{operator: "rebuilt", state: "rebuilt", architect: "legacy"})
		r.wantLaunchRows(planner.token, launchAt(first, "legacy"), launchAt(held, "rebuilt"))
		r.finish(planner, "plan", plannedRound, phase.Implementing)
		r.waitPlanningRuns(planningRun{attempt: 1, result: "stopped", profile: "legacy", calls: 1},
			planningRun{attempt: 2, result: "passed", profile: "rebuilt", calls: 1})
	})
	t.Run("a failed try, then the launch", func(t *testing.T) {
		r := newProfileRig(t, "", nil)
		planner, first := r.plannerTakes()
		r.switchTo(config.RoleProfileRebuilt)
		release := r.holdResumes(1)
		planner.exit(true)
		// The refused try is charged, and the next try is written and published before its Resume,
		// which the runtime holds.
		refused := r.awaitResumePast(planner.token, first)
		next := r.awaitResumePast(planner.token, refused)
		r.wantResumedOn(planner, config.RoleProfileRebuilt)
		if failures := r.d.claim(planner.token).Budgets.LaunchFailures; failures < 1 {
			t.Fatalf("the claim records %d launch failures after the refused try, want it charged", failures)
		}
		r.wantProfileAnswers("the refused try and the held one after it", profileAnswers{operator: "legacy", state: "legacy", architect: "legacy"})
		r.wantLaunchRows(planner.token, launchAt(first, "legacy"))
		release()
		r.relaunchTakes(planner)
		r.wantProfileAnswers("the launch after the refused try", profileAnswers{operator: "rebuilt", state: "rebuilt", architect: "legacy"})
		r.wantLaunchRows(planner.token, launchAt(first, "legacy"), launchAt(next, "rebuilt"))
		r.finish(planner, "plan", plannedRound, phase.Implementing)
		r.waitPlanningRuns(planningRun{attempt: 1, result: "stopped", profile: "legacy", calls: 1},
			planningRun{attempt: 2, result: "passed", profile: "rebuilt", calls: 1})
	})
	t.Run("a relaunch with no switch", func(t *testing.T) {
		r := newProfileRig(t, "", nil)
		planner, first := r.plannerTakes()
		planner.exit(true)
		relaunch := r.wantResumedOn(planner, config.RoleProfileLegacy)
		r.relaunchTakes(planner)
		r.wantProfileAnswers("the relaunch", profileAnswers{operator: "legacy", state: "legacy", architect: "legacy"})
		r.wantLaunchRows(planner.token, launchAt(first, "legacy"), launchAt(relaunch, "legacy"))
		r.finish(planner, "plan", plannedRound, phase.Implementing)
		r.waitPlanningRuns(planningRun{attempt: 1, result: "passed", profile: "legacy", calls: 2})
	})
	t.Run("a fresh Claude Code session after a switch", func(t *testing.T) {
		r := newProfileRig(t, "", map[claim.Role]runtime.Backend{claim.RolePlanner: runtime.BackendClaude})
		planner, first := r.plannerTakes()
		session := planner.session
		r.switchTo(config.RoleProfileRebuilt)
		planner.exit(true)
		fresh := lastLaunch(t, r.rt, planner.token)
		if call := r.launchCallOf(planner.token, fresh.Generation); call.Method != "Spawn" || fresh.ResumeSessionFile != "" || fresh.ResumeSession != "" ||
			fresh.Backend != runtime.BackendClaude || fresh.RoleProfile() != config.RoleProfileRebuilt.Word() {
			t.Fatalf("the relaunch after the switch was a %s naming file %q and session %q on %q; want a Spawn of a fresh session on rebuilt",
				call.Method, fresh.ResumeSessionFile, fresh.ResumeSession, fresh.RoleProfile())
		}
		r.relaunchTakes(planner)
		if planner.session == session {
			t.Fatalf("the relaunched Claude Code agent registered %s again, want a session of its own", session)
		}
		r.wantProfileAnswers("the fresh session", profileAnswers{operator: "rebuilt", state: "rebuilt", architect: "legacy"})
		r.wantLaunchRows(planner.token, launchAt(first, "legacy"), launchAt(fresh.Generation, "rebuilt"))
		r.finish(planner, "plan", plannedRound, phase.Implementing)
		r.waitPlanningRuns(planningRun{attempt: 1, result: "stopped", profile: "legacy", calls: 1},
			planningRun{attempt: 2, result: "passed", profile: "rebuilt", calls: 1})
	})
	t.Run("a Claude Code profile switch survives a crash before its locator write", func(t *testing.T) {
		r := newProfileRig(t, "", map[claim.Role]runtime.Backend{claim.RolePlanner: runtime.BackendClaude})
		planner, first := r.plannerTakes()
		oldSession := planner.session
		r.switchTo(config.RoleProfileRebuilt)
		release := r.holdSpawns()
		planner.exit(true)
		started := lastLaunch(t, r.rt, planner.token)
		if call := r.launchCallOf(planner.token, started.Generation); call.Method != "Spawn" {
			t.Fatalf("the changed-profile launch made a %s, want a fresh Spawn", call.Method)
		}
		// The final frame proves the new process ran, while the start result and locator write
		// are still held. The real store now reads its profile beside the session columns.
		r.exitsAtOnce(planner, started)
		stored, found, err := r.st.ReadClaim(context.Background(), planner.token)
		if err != nil || !found {
			t.Fatalf("read the claim before the locator write: found %t, %v", found, err)
		}
		if stored.LaunchProfile != "rebuilt" || stored.Session != "" || stored.SessionFile != "" ||
			stored.Abandoned.Session != oldSession || stored.Locator != nil {
			t.Fatalf("before the locator write, the store holds profile %q, session %q (%s), abandoned %+v and locator %+v; want rebuilt beside the durable forget and no locator",
				stored.LaunchProfile, stored.Session, stored.SessionFile, stored.Abandoned, stored.Locator)
		}
		r.wantLaunchRows(planner.token, launchAt(first, "legacy"), launchAt(started.Generation, "rebuilt"))
		// Stopping cancels the held start before it can write its locator. Boot repairs that
		// unfinished launch and replays its actual launch row before launching the claim again.
		r.restartWith(release)
		var next runtime.SpawnSpec
		testwait.WithinPolling(t, stepRecordsWait, 20*time.Millisecond, "the Claude Code launch after the interrupted locator write", func() bool {
			for _, call := range r.rt.Calls() {
				if (call.Method == "Spawn" || call.Method == "Resume") && call.Spec.Claim == planner.token && call.Spec.Generation > started.Generation {
					next = call.Spec
					return true
				}
			}
			return false
		})
		if call := r.launchCallOf(planner.token, next.Generation); call.Method != "Spawn" ||
			next.ResumeSessionFile != "" || next.ResumeSessionID != "" || next.ResumeSession != "" ||
			next.ResumeByAgent || next.Backend != runtime.BackendClaude || next.RoleProfile() != "rebuilt" {
			t.Fatalf("after the interrupted locator write the launch made a %s of file %q and session %q on %q; want a fresh Claude Code Spawn on rebuilt",
				call.Method, next.ResumeSessionFile, next.ResumeSession, next.RoleProfile())
		}
		r.relaunchTakes(planner)
		if planner.session == oldSession {
			t.Fatalf("the recovered Claude Code agent registered the old session %s again", oldSession)
		}
		r.wantProfileAnswers("the recovered fresh session", profileAnswers{operator: "rebuilt", state: "rebuilt", architect: "legacy"})
		r.wantLaunchRows(planner.token, launchAt(first, "legacy"), launchAt(started.Generation, "rebuilt"), launchAt(next.Generation, "rebuilt"))
		r.finish(planner, "plan", plannedRound, phase.Implementing)
		r.waitPlanningRuns(planningRun{attempt: 1, result: "stopped", profile: "legacy", calls: 1},
			planningRun{attempt: 2, result: "passed", profile: "rebuilt", calls: 1})
	})
	t.Run("a post-restart unknown final keeps the Claude Code transcript profile", func(t *testing.T) {
		r := newProfileRig(t, config.RoleProfileRebuilt, map[claim.Role]runtime.Backend{claim.RolePlanner: runtime.BackendClaude})
		planner, first := r.plannerTakes()
		oldSession := planner.session
		release := r.holdResumes(0)
		planner.exit(true)
		started := lastLaunch(t, r.rt, planner.token)
		if call := r.launchCallOf(planner.token, started.Generation); call.Method != "Resume" {
			t.Fatalf("the same-profile relaunch made a %s; want a Resume of the rebuilt transcript", call.Method)
		}
		r.restartWith(func() {
			release()
			r.cfg.Projects[r.cfg.Project] = config.Project{RoleProfile: config.RoleProfileLegacy}
			// The earlier daemon's private generation facts are gone. Keep its late final
			// through the real store with the unknown profile a new daemon would supply.
			final := record.LaunchRead{Totals: shimwire.Totals{Read: 1, SetModel: stepRecordsModel, Counts: []shimwire.ModelCount{}}, At: time.Now().UTC()}
			if err := store.Transact(context.Background(), r.st.Pool(), func(ctx context.Context, tx pgx.Tx) error {
				return r.records.KeepFinal(ctx, tx, record.LaunchKey{Claim: planner.token, Generation: started.Generation}, final, "")
			}); err != nil {
				t.Fatal(err)
			}
			stored, found, err := r.st.ReadClaim(context.Background(), planner.token)
			if err != nil || !found {
				t.Fatalf("read the claim after the unknown final: found %t, %v", found, err)
			}
			if stored.LaunchProfile != "" || stored.SessionRun.Profile != "rebuilt" || stored.Session != oldSession || stored.SessionFile != planner.sessionFile() {
				t.Fatalf("the unknown final left public profile %q and transcript %q (%s) on %q; want an unknown last-actual profile and the unchanged rebuilt transcript",
					stored.LaunchProfile, stored.Session, stored.SessionFile, stored.SessionRun.Profile)
			}
		})
		var next runtime.SpawnSpec
		testwait.WithinPolling(t, stepRecordsWait, 20*time.Millisecond, "the Claude Code launch after the unknown final", func() bool {
			for _, call := range r.rt.Calls() {
				if (call.Method == "Spawn" || call.Method == "Resume") && call.Spec.Claim == planner.token && call.Spec.Generation > started.Generation {
					next = call.Spec
					return true
				}
			}
			return false
		})
		if call := r.launchCallOf(planner.token, next.Generation); call.Method != "Spawn" ||
			next.ResumeSessionFile != "" || next.ResumeSessionID != "" || next.ResumeSession != "" ||
			next.ResumeByAgent || next.Backend != runtime.BackendClaude || next.RoleProfile() != "legacy" {
			t.Fatalf("after the unknown final the launch made a %s of file %q on %q; want a fresh Claude Code Spawn on legacy, never the rebuilt transcript",
				call.Method, next.ResumeSessionFile, next.RoleProfile())
		}
		r.relaunchTakes(planner)
		if planner.session == oldSession {
			t.Fatalf("the legacy launch registered the rebuilt session %s again", oldSession)
		}
		r.wantProfileAnswers("the fresh session after the unknown final", profileAnswers{operator: "legacy", state: "legacy", architect: "rebuilt"})
		r.wantLaunchRows(planner.token, launchAt(first, "rebuilt"), launchAt(started.Generation, ""), launchAt(next.Generation, "legacy"))
		r.finish(planner, "plan", plannedRound, phase.Implementing)
		r.waitPlanningRuns(planningRun{attempt: 1, result: "stopped", profile: "rebuilt", calls: 1},
			planningRun{attempt: 2, result: "passed", profile: "", calls: 1})
	})
	t.Run("a changed-profile process dies before registration or ready", func(t *testing.T) {
		r := newProfileRig(t, "", nil)
		planner, first := r.plannerTakes()
		r.switchTo(config.RoleProfileRebuilt)
		planner.exit(true)
		started := r.wantResumedOn(planner, config.RoleProfileRebuilt)
		actual := r.awaitActualLaunch(planner.token, started)
		r.wantProfileAnswers("the actual launch before ready", profileAnswers{operator: "rebuilt", state: "rebuilt", architect: "legacy"})
		r.wantLaunchRows(planner.token, launchAt(first, "legacy"), launchAt(started, "rebuilt"))
		r.waitSteps("the profile boundary before any registration or ready", func(read stepRecordsRead) error {
			old, next := read.find("step", 1, 1), read.find("step", 1, 2)
			if old.EndedAt == nil || old.Result != "stopped" || old.Profile != "legacy" ||
				next.ID == "" || next.ID == old.ID || next.EndedAt != nil || next.Agent != string(planner.token) {
				return fmt.Errorf("before ready, planning records are %+v and %+v", old, next)
			}
			return nil
		})
		// Emit the actual locator's death, rather than putting a verdict in a per-claim queue
		// that a later generation's probe could consume. This launch never registers.
		r.rt.Emit(runtime.Observation{Locator: actual, Kind: runtime.Gone, At: time.Now()})
		after := r.awaitResumePast(planner.token, started)
		r.relaunchTakes(planner)
		r.wantLaunchRows(planner.token, launchAt(first, "legacy"), launchAt(started, "rebuilt"), launchAt(after, "rebuilt"))
		r.finish(planner, "plan", plannedRound, phase.Implementing)
		r.waitPlanningRuns(planningRun{attempt: 1, result: "stopped", profile: "legacy", calls: 1},
			planningRun{attempt: 2, result: "passed", profile: "rebuilt", unknown: true})
	})
	t.Run("a launch's final totals before its write", func(t *testing.T) {
		r := newProfileRig(t, "", nil)
		planner, first := r.plannerTakes()
		r.switchTo(config.RoleProfileRebuilt)
		release := r.holdResumes(0)
		planner.exit(true)
		held := r.wantResumedOn(planner, config.RoleProfileRebuilt)
		r.exitsAtOnce(planner, lastLaunch(t, r.rt, planner.token))
		// The launch's row stands before the claim write that records its process, with the profile
		// of the try the machine built: the state route, which reads the store's latest row, names
		// it, and the claim's machine, which the claims route reads, names it only once that write
		// is made.
		r.wantLaunchRows(planner.token, launchAt(first, "legacy"), launchAt(held, "rebuilt"))
		r.wantProfileAnswers("the final totals of the held launch", profileAnswers{operator: "legacy", state: "rebuilt", architect: "legacy"})
		release()
		// The launch exited at once. Report its exact process only once its locator is written.
		actual := r.awaitActualLaunch(planner.token, held)
		r.rt.Emit(runtime.Observation{Locator: actual, Kind: runtime.Gone, At: time.Now()})
		after := r.awaitResumePast(planner.token, held)
		r.relaunchTakes(planner)
		r.wantProfileAnswers("the launch after the one that exited", profileAnswers{operator: "rebuilt", state: "rebuilt", architect: "legacy"})
		r.wantLaunchRows(planner.token, launchAt(first, "legacy"), launchAt(held, "rebuilt"), launchAt(after, "rebuilt"))
		r.finish(planner, "plan", plannedRound, phase.Implementing)
		r.waitPlanningRuns(planningRun{attempt: 1, result: "stopped", profile: "legacy", calls: 1},
			planningRun{attempt: 2, result: "passed", profile: "rebuilt", calls: 1})
	})
	t.Run("a read's row of a launch of the release before", func(t *testing.T) {
		r := newProfileRig(t, "", nil)
		planner, first := r.plannerTakes()
		r.restartWith(func() { r.asTheReleaseBefore(planner.token, first) })
		r.wantProfileAnswers("the launch of the release before", profileAnswers{operator: "", state: "", architect: "legacy"})
		r.wantLaunchRows(planner.token, launchAt(first, ""))
		planner.exit(true)
		relaunch := r.wantResumedOn(planner, config.RoleProfileLegacy)
		r.relaunchTakes(planner)
		r.wantProfileAnswers("the relaunch", profileAnswers{operator: "legacy", state: "legacy", architect: "legacy"})
		r.wantLaunchRows(planner.token, launchAt(first, ""), launchAt(relaunch, "legacy"))
		r.finish(planner, "plan", plannedRound, phase.Implementing)
		r.waitPlanningRuns(planningRun{attempt: 1, result: "passed", profile: "", calls: 2})
	})
}

// newProfileRig is the walk of one issue on the whole daemon over the real Dispatch, its project's
// role_profile setting ("" for none) and its phase workers' backends (nil for Oh My Pi alone).
// Where a backend is claude, every boot's daemon reads the test process's environment with
// stand-ins for what boot resolves Claude Code from (resolveClaude): a `claude` and a `bun` that
// are empty scripts, and a scratch claude-envoy root that holds every file a launch loads. The
// fake runtime starts none of them.
func newProfileRig(t *testing.T, setting config.RoleProfile, backends map[claim.Role]runtime.Backend) *stepRecordsRig {
	t.Helper()
	proof := newLiveProofOn(t, workflowNATS(t))
	proof.cfg.WorkerBackends = backends
	var environ []string
	if slices.Contains(proof.cfg.Backends(), runtime.BackendClaude) {
		tools := t.TempDir()
		environ = append(os.Environ(), toolEnv("claude")+"="+executable(t, tools, "claude"), toolEnv("bun")+"="+executable(t, tools, "bun"),
			claudePluginDirEnv+"="+capabilitiestest.ClaudeRoot(t, strconv.Itoa(api.DaemonAPIVersion())))
	}
	return newStepRecordsRigOn(t, proof, startScratchDispatchOn(t, scratchDispatchOptions{}), 1, config.Project{RoleProfile: setting}, environ)
}

// plannerTakes is the planner's launch taking its task, its model answering once, and the
// generation of that launch.
func (r *stepRecordsRig) plannerTakes() (*stepClaimant, uint64) {
	r.t.Helper()
	planner := r.worker(claim.RolePlanner)
	first := lastLaunch(r.t, r.rt, planner.token).Generation
	planner.take()
	return planner, first
}

// relaunchTakes is c's pane coming up in its claim's latest launch (relaunched) and taking the task
// the daemon sends it again there, its model answering once.
func (r *stepRecordsRig) relaunchTakes(c *stepClaimant) {
	r.t.Helper()
	c.relaunched()
	c.take()
}

// switchTo is the operator changing the project's role_profile to setting: the daemon stops, the
// setting changes and the daemon boots again, each pane outliving it.
func (r *stepRecordsRig) switchTo(setting config.RoleProfile) {
	r.t.Helper()
	r.restartWith(func() { r.cfg.Projects[r.cfg.Project] = config.Project{RoleProfile: setting} })
}

// launchCallOf is the runtime's call that launched token's claim at generation, the zero call where
// it made none.
func (r *stepRecordsRig) launchCallOf(token claim.Token, generation uint64) fake.Call {
	r.t.Helper()
	for _, call := range r.rt.Calls() {
		if (call.Method == "Spawn" || call.Method == "Resume") && call.Spec.Claim == token && call.Spec.Generation == generation {
			return call
		}
	}
	return fake.Call{}
}

// wantResumedOn is c's claim's latest launch, which must be a Resume of the session c's pane
// registered, on setting's profile, the relaunch of an Oh My Pi claim in its session. It answers
// that launch's generation.
func (r *stepRecordsRig) wantResumedOn(c *stepClaimant, setting config.RoleProfile) uint64 {
	r.t.Helper()
	spec := lastLaunch(r.t, r.rt, c.token)
	if call := r.launchCallOf(c.token, spec.Generation); call.Method != "Resume" || spec.ResumeSessionFile != c.sessionFile() || spec.RoleProfile() != setting.Word() {
		r.t.Fatalf("the relaunch of %s was a %s of file %q on %q; want a Resume of its session's file %s on %s",
			c.token, call.Method, spec.ResumeSessionFile, spec.RoleProfile(), c.sessionFile(), setting.Word())
	}
	return spec.Generation
}

// awaitResumePast waits for a Resume of token's claim past generation, and answers its generation.
func (r *stepRecordsRig) awaitResumePast(token claim.Token, generation uint64) uint64 {
	r.t.Helper()
	var next uint64
	testwait.WithinPolling(r.t, stepRecordsWait, 50*time.Millisecond, fmt.Sprintf("a Resume of %s past generation %d", token, generation), func() bool {
		for _, call := range r.rt.Calls() {
			if call.Method == "Resume" && call.Spec.Claim == token && call.Spec.Generation > generation {
				next = call.Spec.Generation
				return true
			}
		}
		return false
	})
	return next
}

// awaitActualLaunch waits for the runtime result and locator write, not merely the recorded call.
func (r *stepRecordsRig) awaitActualLaunch(token claim.Token, generation uint64) runtime.Locator {
	r.t.Helper()
	var loc runtime.Locator
	testwait.WithinPolling(r.t, stepRecordsWait, 20*time.Millisecond, fmt.Sprintf("the actual locator of %s/%d", token, generation), func() bool {
		c, found, err := r.st.ReadClaim(context.Background(), token)
		if err != nil {
			r.t.Fatal(err)
		}
		if !found || c.Generation != generation || c.Locator == nil {
			return false
		}
		loc = *c.Locator
		return true
	})
	return loc
}

// exitsAtOnce sends an authenticated final frame while the runtime still holds its start result.
// It waits for that frame's first insert, then closes the shim. The caller releases the start,
// waits for the exact locator write, and emits that process's death without a scripted probe.
func (r *stepRecordsRig) exitsAtOnce(c *stepClaimant, launch runtime.SpawnSpec) {
	r.t.Helper()
	r.built.mu.Lock()
	address := r.built.address
	r.built.mu.Unlock()
	sh := dialCountingShim(r.t, address, launch.BootToken)
	sh.send(shimwire.ModelTotalsFinal{Totals: shimwire.Totals{Read: 1, SetModel: c.setModel, Counts: []shimwire.ModelCount{}}})
	testwait.WithinPolling(r.t, stepRecordsWait, 20*time.Millisecond, fmt.Sprintf("the row of %s's launch %d from its final totals", c.token, launch.Generation), func() bool {
		return slices.ContainsFunc(r.launchRows(c.token), func(row string) bool { return row == launchAt(launch.Generation, "rebuilt") })
	})
	_ = sh.conn.Close()
}

// asTheReleaseBefore leaves token's launch at generation as the release before the profile left
// it, which a read of its totals recorded: the launch's row added by that read alone, naming no
// profile. It runs with no daemon up.
func (r *stepRecordsRig) asTheReleaseBefore(token claim.Token, generation uint64) {
	r.t.Helper()
	ctx := context.Background()
	read := record.LaunchRead{Totals: shimwire.Totals{Read: 1, SetModel: stepRecordsModel, Counts: []shimwire.ModelCount{}}, At: time.Now().UTC()}
	if err := store.Transact(ctx, r.st.Pool(), func(ctx context.Context, tx pgx.Tx) error {
		if _, err := tx.Exec(ctx, `delete from claim_launches where claim = $1`, string(token)); err != nil {
			return err
		}
		return r.records.KeepRead(ctx, tx, record.LaunchKey{Claim: token, Generation: generation}, read)
	}); err != nil {
		r.t.Fatalf("leave the launch of %s as the release before left it: %v", token, err)
	}
}

// launchAt is one claim_launches row as launchRows spells it: its generation and the profile it
// names, `-` for none ("").
func launchAt(generation uint64, profile string) string {
	if profile == "" {
		profile = "-"
	}
	return strconv.FormatUint(generation, 10) + ":" + profile
}

// launchRows is each claim_launches row of token, by generation, as launchAt spells it.
func (r *stepRecordsRig) launchRows(token claim.Token) []string {
	r.t.Helper()
	rows, err := r.st.Pool().Query(context.Background(), `select generation, coalesce(role_profile, '') from claim_launches where claim = $1 order by generation`, string(token))
	if err != nil {
		r.t.Fatalf("read the launch rows of %s: %v", token, err)
	}
	defer rows.Close()
	var launches []string
	for rows.Next() {
		var generation int64
		var profile string
		if err := rows.Scan(&generation, &profile); err != nil {
			r.t.Fatalf("read a launch row of %s: %v", token, err)
		}
		launches = append(launches, launchAt(uint64(generation), profile))
	}
	if err := rows.Err(); err != nil {
		r.t.Fatalf("read the launch rows of %s: %v", token, err)
	}
	return launches
}

// wantLaunchRows fails unless token's claim_launches rows are want, each launchAt's.
func (r *stepRecordsRig) wantLaunchRows(token claim.Token, want ...string) {
	r.t.Helper()
	if got := r.launchRows(token); !slices.Equal(got, want) {
		r.t.Fatalf("the launch rows of %s are %v, want %v", token, got, want)
	}
}

// profileAnswers is what the daemon answers of a launch's profile: the planner's claim on the
// operator's claims route (OperatorClaim.LaunchProfile, from the claim's machine) and on the state
// route (ClaimView.LaunchProfile, from the store), and the walk's root architect's claim on the
// state route. "" is an answer that names none.
type profileAnswers struct {
	operator, state, architect string
}

// wantProfileAnswers waits for the daemon to answer want of the planner and the root architect,
// once what the walk did last has reached both of its routes, and fails naming what it answered
// last, after when.
func (r *stepRecordsRig) wantProfileAnswers(when string, want profileAnswers) {
	r.t.Helper()
	var got profileAnswers
	if !testwait.Holds(stepRecordsWait, 50*time.Millisecond, func() bool {
		issue := r.d.state().Issues[r.key]
		got = profileAnswers{operator: r.d.claim(r.token(claim.RolePlanner)).LaunchProfile, state: issue.Workers[claim.RolePlanner].Claim.LaunchProfile}
		if issue.Architect != nil {
			got.architect = issue.Architect.LaunchProfile
		}
		return got == want
	}) {
		r.t.Fatalf("after %s the daemon answers the planner's launch profile %q on its claims route and %q on its state route, and the root architect's %q; want %q, %q and %q",
			when, got.operator, got.state, got.architect, want.operator, want.state, want.architect)
	}
}

// planningRun is what one record of the walk's planning must say: its attempt, its result, the
// role profile it names ("" for none) and the calls its one model answered.
type planningRun struct {
	attempt         int
	result, profile string
	calls           int64
	unknown         bool
}

// waitPlanningRuns waits for Dispatch to hold exactly the records of the walk's planning that want
// gives, each ended, and fails naming the first difference.
func (r *stepRecordsRig) waitPlanningRuns(want ...planningRun) {
	r.t.Helper()
	r.waitSteps("the records of planning", func(read stepRecordsRead) error {
		var planning []stepRecordRead
		for _, got := range read.records() {
			if got.Kind == "step" && got.Step == 1 {
				planning = append(planning, got)
			}
		}
		if len(planning) != len(want) {
			return fmt.Errorf("the read holds %d records of planning, want %d", len(planning), len(want))
		}
		for _, w := range want {
			got := read.find("step", 1, w.attempt)
			switch {
			case got.ID == "":
				return fmt.Errorf("the read holds no record of planning attempt %d", w.attempt)
			case got.EndedAt == nil || got.Result != w.result || got.Profile != w.profile:
				return fmt.Errorf("planning attempt %d ended %v with result %q naming profile %q; want it ended %s naming %q",
					w.attempt, got.EndedAt, got.Result, got.Profile, w.result, w.profile)
			case w.unknown && got.Answers != nil:
				return fmt.Errorf("planning attempt %d names known answers %s after a launch with no final totals", w.attempt, answersText(got.Answers))
			case !w.unknown && !sameAnswers(got.Answers, answerList(answerOf(stepRecordsModel, w.calls))):
				return fmt.Errorf("planning attempt %d names the answers %s, want %d calls of %s", w.attempt, answersText(got.Answers), w.calls, stepRecordsModel)
			}
		}
		return nil
	})
}
