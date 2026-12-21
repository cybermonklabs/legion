// Each launch's role profile on the daemon's records and answers: the claim_launches row of the
// launch, the daemon's answers about the claim — the operator's claims route, which reads the
// claim's machine (supervise.Machine.View), and the state route's claim view, which reads the
// store — and the record of each run of the step the claim's agent works, as Dispatch holds it.
//
// Each row walks one issue on the whole daemon over the real Dispatch (stepRecordsRig), its
// planner playing the agent. New launches always record rebuilt; old stored rows stay readable.
package daemon

import (
	"context"
	"errors"
	"fmt"
	"slices"
	"strconv"
	"sync"
	"testing"
	"time"

	"github.com/jackc/pgx/v5"

	"github.com/sjawhar/legion/daemon/internal/api"
	"github.com/sjawhar/legion/daemon/internal/capabilities/capabilitiestest"
	"github.com/sjawhar/legion/daemon/internal/claim"
	"github.com/sjawhar/legion/daemon/internal/phase"
	"github.com/sjawhar/legion/daemon/internal/record"
	"github.com/sjawhar/legion/daemon/internal/runtime"
	"github.com/sjawhar/legion/daemon/internal/runtime/fake"
	"github.com/sjawhar/legion/daemon/internal/shimwire"
	"github.com/sjawhar/legion/daemon/internal/store"
	"github.com/sjawhar/legion/daemon/internal/stream"
	"github.com/sjawhar/legion/daemon/internal/testwait"
)

// Every new process records rebuilt, while held or refused tries add no launch row.
// Relaunches on the same catalog keep one step run. Old launch rows and Claude Code transcripts
// retain their historical profile, and a legacy Claude Code transcript is never resumed.
func TestLaunchProfileTracksActualRuns(t *testing.T) {
	t.Parallel()
	t.Run("a launch with no setting", func(t *testing.T) {
		r := newProfileRig(t, nil)
		planner, first := r.plannerTakes()
		r.wantProfileAnswers("the planner's launch", profileAnswers{operator: "rebuilt", state: "rebuilt", architect: "rebuilt"})
		r.wantLaunchRows(planner.token, launchAt(first, "rebuilt"))
		r.finish(planner, "plan", plannedRound, phase.Implementing)
		r.waitPlanningRuns(planningRun{attempt: 1, result: "passed", profile: "rebuilt", calls: 1})
	})
	t.Run("a relaunch keeps its session and run", func(t *testing.T) {
		r := newProfileRig(t, nil)
		planner, first := r.plannerTakes()
		r.restart()
		planner.exit(true)
		relaunch := r.wantResumedOn(planner)
		r.relaunchTakes(planner)
		r.wantProfileAnswers("the relaunch", profileAnswers{operator: "rebuilt", state: "rebuilt", architect: "rebuilt"})
		r.wantLaunchRows(planner.token, launchAt(first, "rebuilt"), launchAt(relaunch, "rebuilt"))
		r.finish(planner, "plan", plannedRound, phase.Implementing)
		r.waitPlanningRuns(planningRun{attempt: 1, result: "passed", profile: "rebuilt", calls: 2})
	})
	for _, refused := range []int{0, 1} {
		t.Run(fmt.Sprintf("%d refused tries before a held launch", refused), func(t *testing.T) {
			r := newProfileRig(t, nil)
			planner, first := r.plannerTakes()
			release := r.holdResumes(refused)
			planner.exit(true)
			started := r.awaitResumePast(planner.token, first)
			if refused > 0 {
				started = r.awaitResumePast(planner.token, started)
				if failures := r.d.claim(planner.token).Budgets.LaunchFailures; failures < 1 {
					t.Fatalf("the claim records %d launch failures, want the refused try charged", failures)
				}
			}
			r.wantResumedOn(planner)
			r.wantProfileAnswers("the held try", profileAnswers{operator: "rebuilt", state: "rebuilt", architect: "rebuilt"})
			r.wantLaunchRows(planner.token, launchAt(first, "rebuilt"))
			release()
			r.relaunchTakes(planner)
			r.wantLaunchRows(planner.token, launchAt(first, "rebuilt"), launchAt(started, "rebuilt"))
			r.finish(planner, "plan", plannedRound, phase.Implementing)
			r.waitPlanningRuns(planningRun{attempt: 1, result: "passed", profile: "rebuilt", calls: 2})
		})
	}
	t.Run("a legacy Claude Code transcript starts a fresh rebuilt session", func(t *testing.T) {
		r := newProfileRig(t, map[claim.Role]runtime.Backend{claim.RolePlanner: runtime.BackendClaude})
		planner, first := r.plannerTakes()
		oldSession := planner.session
		r.restartWith(func() { r.asLegacyTranscript(planner.token, first) })
		r.wantProfileAnswers("the historical transcript", profileAnswers{operator: "legacy", state: "legacy", architect: "rebuilt"})
		planner.exit(true)
		fresh := lastLaunch(t, r.rt, planner.token)
		if call := r.launchCallOf(planner.token, fresh.Generation); call.Method != "Spawn" ||
			fresh.ResumeSessionFile != "" || fresh.ResumeSession != "" || fresh.Backend != runtime.BackendClaude || fresh.RoleProfile() != "rebuilt" {
			t.Fatalf("the migration made a %s naming file %q and session %q on %q; want a fresh rebuilt Claude Code Spawn",
				call.Method, fresh.ResumeSessionFile, fresh.ResumeSession, fresh.RoleProfile())
		}
		r.relaunchTakes(planner)
		if planner.session == oldSession {
			t.Fatalf("the rebuilt launch resumed the legacy session %s", oldSession)
		}
		r.wantLaunchRows(planner.token, launchAt(first, "legacy"), launchAt(fresh.Generation, "rebuilt"))
		r.finish(planner, "plan", plannedRound, phase.Implementing)
	})
	// A relaunch on another role profile ends the planner's run at its launch fact (workflow's
	// splitAtProfile), which waits for no write of the ended launch's final totals. Here that write
	// is held until the split has ended planning attempt 1 not knowing its calls. Once it lands, the
	// daemon counts it into that record (supervision.countLateFinal).
	t.Run("a profile split counts the ended launch's final totals kept after it", func(t *testing.T) {
		r := newProfileRig(t, map[claim.Role]runtime.Backend{claim.RolePlanner: runtime.BackendClaude})
		planner, first := r.plannerTakes()
		kept := make(chan struct{})
		keep := sync.OnceFunc(func() { close(kept) })
		t.Cleanup(keep)
		tune := r.tune
		r.tune = func(o *overrides) {
			tune(o)
			o.beforeKeepFinal = func(stream.FinalTotals) { <-kept }
		}
		// The restart boots the daemon with that seam; the planner's first launch now reads as an
		// earlier release's legacy launch, so its relaunch on rebuilt changes the profile.
		r.restartWith(func() { r.asLegacyTranscript(planner.token, first) })
		planner.exit(true)
		r.relaunchTakes(planner)
		split := func(answers *[]stepAnswerRead) func(read stepRecordsRead) error {
			return func(read stepRecordsRead) error {
				got := read.find("step", 1, 1)
				switch {
				case got.ID == "" || read.find("step", 1, 2).ID == "":
					return errors.New("no profile split: planning has not run twice")
				case got.EndedAt == nil || got.Result != "stopped":
					return fmt.Errorf("planning attempt 1 ended %v with result %q, want it stopped at the split", got.EndedAt, got.Result)
				case !sameAnswers(got.Answers, answers):
					return fmt.Errorf("planning attempt 1 names the answers %s, want %s", answersText(got.Answers), answersText(answers))
				}
				return nil
			}
		}
		r.waitSteps("planning attempt 1 ended at the split, not knowing its calls", split(nil))
		keep()
		r.waitSteps("planning attempt 1 counting the ended launch's final totals", split(answerList(answerOf(stepRecordsModel, 1))))
		r.finish(planner, "plan", plannedRound, phase.Implementing)
	})
	t.Run("a Claude Code migration survives a crash before its locator write", func(t *testing.T) {
		r := newProfileRig(t, map[claim.Role]runtime.Backend{claim.RolePlanner: runtime.BackendClaude})
		planner, first := r.plannerTakes()
		oldSession := planner.session
		r.restartWith(func() { r.asLegacyTranscript(planner.token, first) })
		release := r.holdSpawns()
		planner.exit(true)
		started := lastLaunch(t, r.rt, planner.token)
		if call := r.launchCallOf(planner.token, started.Generation); call.Method != "Spawn" {
			t.Fatalf("the migration made a %s, want a fresh Spawn", call.Method)
		}
		r.exitsAtOnce(planner, started)
		stored, found, err := r.st.ReadClaim(context.Background(), planner.token)
		if err != nil || !found {
			t.Fatalf("read the claim before the locator write: found %t, %v", found, err)
		}
		if stored.LaunchProfile != "rebuilt" || stored.Session != "" || stored.SessionFile != "" ||
			stored.Abandoned.Session != oldSession || stored.Locator != nil {
			t.Fatalf("before the locator write, the claim is %+v; want rebuilt beside the durable forget and no locator", stored)
		}
		r.restartWith(release)
		var next runtime.SpawnSpec
		testwait.WithinPolling(t, stepRecordsWait, 20*time.Millisecond, "the migrated Claude Code launch after restart", func() bool {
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
			t.Fatalf("the recovered launch made a %s of file %q on %q; want a fresh rebuilt Claude Code Spawn",
				call.Method, next.ResumeSessionFile, next.RoleProfile())
		}
		r.relaunchTakes(planner)
		if planner.session == oldSession {
			t.Fatalf("the recovered launch resumed the legacy session %s", oldSession)
		}
		r.wantLaunchRows(planner.token, launchAt(first, "legacy"), launchAt(started.Generation, "rebuilt"), launchAt(next.Generation, "rebuilt"))
		r.finish(planner, "plan", plannedRound, phase.Implementing)
	})
	t.Run("an unknown final preserves a rebuilt Claude Code transcript", func(t *testing.T) {
		r := newProfileRig(t, map[claim.Role]runtime.Backend{claim.RolePlanner: runtime.BackendClaude})
		planner, first := r.plannerTakes()
		session := planner.session
		release := r.holdResumes(0)
		planner.exit(true)
		started := lastLaunch(t, r.rt, planner.token)
		r.restartWith(func() {
			release()
			final := record.LaunchRead{Totals: shimwire.Totals{Read: 1, SetModel: stepRecordsModel, Counts: []shimwire.ModelCount{}}, At: time.Now().UTC()}
			if err := store.Transact(context.Background(), r.st.Pool(), func(ctx context.Context, tx pgx.Tx) error {
				return r.records.KeepFinal(ctx, tx, record.LaunchKey{Claim: planner.token, Generation: started.Generation}, final, "")
			}); err != nil {
				t.Fatal(err)
			}
			stored, found, err := r.st.ReadClaim(context.Background(), planner.token)
			if err != nil || !found || stored.LaunchProfile != "" || stored.SessionRun.Profile != "rebuilt" || stored.Session != session {
				t.Fatalf("the unknown final left claim %+v, found %t, %v; want the rebuilt transcript retained", stored, found, err)
			}
		})
		relaunch := r.awaitResumePast(planner.token, started.Generation)
		r.wantResumedOn(planner)
		r.relaunchTakes(planner)
		if planner.session != session {
			t.Fatalf("the rebuilt relaunch replaced session %s with %s", session, planner.session)
		}
		r.wantLaunchRows(planner.token, launchAt(first, "rebuilt"), launchAt(started.Generation, ""), launchAt(relaunch, "rebuilt"))
		r.finish(planner, "plan", plannedRound, phase.Implementing)
	})
	t.Run("a process dies before registration or ready", func(t *testing.T) {
		r := newProfileRig(t, nil)
		planner, first := r.plannerTakes()
		planner.exit(true)
		started := r.wantResumedOn(planner)
		actual := r.awaitActualLaunch(planner.token, started)
		r.wantLaunchRows(planner.token, launchAt(first, "rebuilt"), launchAt(started, "rebuilt"))
		r.rt.Emit(runtime.Observation{Locator: actual, Kind: runtime.Gone, At: time.Now()})
		after := r.awaitResumePast(planner.token, started)
		r.relaunchTakes(planner)
		r.wantLaunchRows(planner.token, launchAt(first, "rebuilt"), launchAt(started, "rebuilt"), launchAt(after, "rebuilt"))
		r.finish(planner, "plan", plannedRound, phase.Implementing)
		r.waitPlanningRuns(planningRun{attempt: 1, result: "passed", profile: "rebuilt", unknown: true})
	})
	t.Run("a launch's final totals before its locator write", func(t *testing.T) {
		r := newProfileRig(t, nil)
		planner, first := r.plannerTakes()
		release := r.holdResumes(0)
		planner.exit(true)
		held := r.wantResumedOn(planner)
		r.exitsAtOnce(planner, lastLaunch(t, r.rt, planner.token))
		r.wantLaunchRows(planner.token, launchAt(first, "rebuilt"), launchAt(held, "rebuilt"))
		release()
		actual := r.awaitActualLaunch(planner.token, held)
		r.rt.Emit(runtime.Observation{Locator: actual, Kind: runtime.Gone, At: time.Now()})
		after := r.awaitResumePast(planner.token, held)
		r.relaunchTakes(planner)
		r.wantLaunchRows(planner.token, launchAt(first, "rebuilt"), launchAt(held, "rebuilt"), launchAt(after, "rebuilt"))
		r.finish(planner, "plan", plannedRound, phase.Implementing)
		r.waitPlanningRuns(planningRun{attempt: 1, result: "passed", profile: "rebuilt", calls: 2})
	})
	t.Run("a stored launch from before profile recording stays unknown", func(t *testing.T) {
		r := newProfileRig(t, nil)
		planner, first := r.plannerTakes()
		r.restartWith(func() { r.asTheReleaseBefore(planner.token, first) })
		r.wantProfileAnswers("the historical launch", profileAnswers{operator: "", state: "", architect: "rebuilt"})
		r.wantLaunchRows(planner.token, launchAt(first, ""))
		planner.exit(true)
		relaunch := r.wantResumedOn(planner)
		r.relaunchTakes(planner)
		r.wantProfileAnswers("the relaunch", profileAnswers{operator: "rebuilt", state: "rebuilt", architect: "rebuilt"})
		r.wantLaunchRows(planner.token, launchAt(first, ""), launchAt(relaunch, "rebuilt"))
		r.finish(planner, "plan", plannedRound, phase.Implementing)
	})
}

// newProfileRig walks one issue on the whole daemon, with every launch on the current catalog.
// Claude backends use boot-resolution stand-ins; the fake runtime starts none of them. Their
// daemon environment is the launcher-first one every tmux boot here reads (tmuxBootEnviron),
// with the stand-ins after it.
func newProfileRig(t *testing.T, backends map[claim.Role]runtime.Backend) *stepRecordsRig {
	t.Helper()
	proof := newLiveProofOn(t, workflowNATS(t))
	proof.cfg.WorkerBackends = backends
	var environ []string
	if slices.Contains(proof.cfg.Backends(), runtime.BackendClaude) {
		tools := t.TempDir()
		environ = tmuxBootEnviron(proof.cfg.StateDir, toolEnv("claude")+"="+executable(t, tools, "claude"), toolEnv("bun")+"="+executable(t, tools, "bun"),
			claudePluginDirEnv+"="+capabilitiestest.ClaudeRoot(t, strconv.Itoa(api.DaemonAPIVersion())))
	}
	return newStepRecordsRigOn(t, proof, startScratchDispatchOn(t, scratchDispatchOptions{}), 1, environ, func(r *stepRecordsRig) {
		// After a restart, a worker may wait for an architect's turn-end activity report.
		// The adoption deadline must still fire when that architect sends no report.
		r.tune = func(o *overrides) { o.clock = nil }
	})
}

// asLegacyTranscript leaves a stopped daemon's claim and launch as an earlier legacy release
// recorded them, without asking this daemon to launch a legacy catalog.
func (r *stepRecordsRig) asLegacyTranscript(token claim.Token, generation uint64) {
	r.t.Helper()
	ctx := context.Background()
	c, found, err := r.st.ReadClaim(ctx, token)
	if err != nil || !found {
		r.t.Fatalf("read historical claim: found %t, %v", found, err)
	}
	c.LaunchProfile, c.SessionRun.Profile = "legacy", "legacy"
	if err := r.st.PutClaim(ctx, c); err != nil {
		r.t.Fatal(err)
	}
	if _, err := r.st.Pool().Exec(ctx, "update claim_launches set role_profile = 'legacy' where claim = $1 and generation = $2", string(token), int64(generation)); err != nil {
		r.t.Fatal(err)
	}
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

// wantResumedOn is the latest launch, a Resume of the recorded session on rebuilt.
func (r *stepRecordsRig) wantResumedOn(c *stepClaimant) uint64 {
	r.t.Helper()
	spec := lastLaunch(r.t, r.rt, c.token)
	if call := r.launchCallOf(c.token, spec.Generation); call.Method != "Resume" || spec.ResumeSessionFile != sessionFile(c.session) || spec.RoleProfile() != "rebuilt" {
		r.t.Fatalf("the relaunch of %s was a %s of file %q on %q; want a rebuilt Resume of %s",
			c.token, call.Method, spec.ResumeSessionFile, spec.RoleProfile(), sessionFile(c.session))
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
