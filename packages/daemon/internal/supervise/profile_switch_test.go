package supervise

import (
	"context"
	"errors"
	"fmt"
	"strings"
	"sync"
	"testing"

	"github.com/cybermonklabs/legion/packages/daemon/internal/runtime"
)

const proofTask = "Role profile proof: end your turn."

type profileSpecs struct {
	*testSpecs
	backend runtime.Backend
	program string
	lock    sync.Mutex
	profile string
}

func (s *profileSpecs) SpawnSpec(ctx context.Context, c Claim) (runtime.SpawnSpec, error) {
	spec, err := s.testSpecs.SpawnSpec(ctx, c)
	if err != nil {
		return spec, err
	}
	s.lock.Lock()
	defer s.lock.Unlock()
	spec.Backend, spec.AgentProgram = s.backend, s.program
	spec.Env[runtime.RoleProfileVariable] = s.profile
	return spec, nil
}

func (s *profileSpecs) set(profile string) {
	s.lock.Lock()
	defer s.lock.Unlock()
	s.profile = profile
}

type profileRig struct {
	*byIDRig
	profiles *profileSpecs
}

func newProfileRig(t *testing.T, backend runtime.Backend, profile string) *profileRig {
	t.Helper()
	var profiles *profileSpecs
	r := newByIDRig(t, queuedClaim(), func(h *harness) {
		profiles = &profileSpecs{testSpecs: h.specs, backend: backend, profile: profile}
		h.deps.Specs = profiles
	})
	return &profileRig{byIDRig: r, profiles: profiles}
}

func TestARegisteredBackendRoundTripStartsCodexInANewHome(t *testing.T) {
	t.Parallel()
	for _, intermediate := range []runtime.Backend{runtime.BackendOmp, runtime.BackendClaude} {
		t.Run(string(intermediate), func(t *testing.T) {
			const priorThread = "01991617-91b2-7000-8000-000000000007"
			h := newBareHarness(t)
			profiles := &profileSpecs{testSpecs: h.specs, backend: intermediate, profile: runtime.LegacyRoleProfile}
			h.deps.Specs = profiles
			c := queuedClaim()
			c.Generation, c.SessionAgent = 7, stepAgentA
			c.Session = priorThread
			c.SessionFile = "/claim/7/sessions/rollout-" + priorThread + ".jsonl"
			c.SessionRun.Backend = runtime.BackendCodex
			c.SessionRun.CodexFreshGeneration, c.SessionRun.CodexHomeGeneration = 7, 7
			if _, err := h.store.PutClaim(h.ctx, c); err != nil {
				t.Fatal(err)
			}
			h.start(c)

			h.must(RequestSpawn{Claim: c.Token, Start: StartWork{Agent: stepAgentA}})
			if spec := h.wantCalls("Spawn", 1)[0].Spec; spec.Backend != intermediate || spec.Generation != 8 {
				t.Fatalf("the first replacement is generation %d on %q, want generation 8 on %q", spec.Generation, spec.Backend, intermediate)
			}
			h.relaunched()
			stored := h.store.load(c.Token)
			if stored.Session != session || stored.RecordedSessionBackend() != intermediate {
				t.Fatalf("the intermediate registration is %q on %q, want %q on %q", stored.Session, stored.RecordedSessionBackend(), session, intermediate)
			}
			h.must(RequestEnd{Claim: c.Token})
			h.wantState(StateQueued)
			profiles.lock.Lock()
			profiles.backend = runtime.BackendCodex
			profiles.lock.Unlock()
			h.restart()

			h.must(RequestSpawn{Claim: c.Token, Start: StartWork{Agent: stepAgentA}})
			h.wantCalls("Resume", 0)
			spec := h.wantCalls("Spawn", 2)[1].Spec
			home, err := runtime.CodexHome("/claim", spec)
			if err != nil || home != "/claim/9" || spec.CodexFreshGeneration != 9 || spec.ResumeSessionID != "" || spec.ResumeSessionFile != "" {
				t.Fatalf("the returning Codex launch uses generation %d, scope %d, home %q (%v), resume %q at %q; want a fresh launch in /claim/9",
					spec.Generation, spec.CodexFreshGeneration, home, err, spec.ResumeSessionID, spec.ResumeSessionFile)
			}
			if run := stored.SessionRun; run.CodexFreshGeneration != 8 || run.CodexHomeGeneration != 0 {
				t.Fatalf("switching away from Codex stored scope %d and home generation %d, want scope 8 with the old home retired",
					run.CodexFreshGeneration, run.CodexHomeGeneration)
			}
		})
	}
}

type profileRelaunch struct {
	name    string
	task    string
	bring   func(r *profileRig)
	raise   func(r *profileRig)
	charges int
}

var (
	diesInATurn = profileRelaunch{
		name: "a death in the turn of its task", task: "implement the plan", charges: 1,
		bring: func(r *profileRig) { r.reach(StateWorking) },
		raise: func(r *profileRig) { r.dies() },
	}
	deliveredAfterARestart = profileRelaunch{
		name: "an operator's delivery to a claim ended across a daemon restart, then its start", task: proofTask,
		bring: func(r *profileRig) {
			r.reach(StateReady)
			r.must(RequestEnd{Claim: r.token})
			r.wantState(StateQueued)
		},
		raise: func(r *profileRig) {
			r.restart()
			r.must(RequestDeliver{Claim: r.token, Task: proofTask})
			r.must(RequestSpawn{Claim: r.token})
		},
	}
)

type profileCase struct {
	relaunch   profileRelaunch
	last, now  string
	unrecorded bool
}

func (tc profileCase) name() string {
	last := tc.last
	if tc.unrecorded {
		last = "no recorded profile"
	}
	return fmt.Sprintf("%s, from %s to %s", tc.relaunch.name, last, tc.now)
}

func (r *profileRig) run(tc profileCase) int {
	r.t.Helper()
	tc.relaunch.bring(r)
	if got := r.claim().LaunchProfile; got != tc.last {
		r.t.Fatalf("the claim's first launch recorded the profile %q, want %q", got, tc.last)
	}
	if tc.unrecorded {
		stored := r.store.load(r.token)
		stored.LaunchProfile = ""
		if _, err := r.store.PutClaim(r.ctx, stored); err != nil {
			r.t.Fatal(err)
		}
	}
	r.profiles.set(tc.now)
	from := len(r.rt.Calls())
	tc.relaunch.raise(r)
	return from
}

func (r *profileRig) wantResumed(from int, tc profileCase) {
	r.t.Helper()
	starts := r.starts(from)
	if len(starts) != 1 || starts[0].Method != "Resume" || starts[0].Spec.ResumeSessionFile != sessionFile {
		r.t.Fatalf("the relaunch made %s; want one Resume of the recorded file %s and no Spawn", startsText(starts), sessionFile)
	}
	if got := starts[0].Spec.RoleProfile(); got != tc.now {
		r.t.Errorf("the resume runs the profile %q, want %q", got, tc.now)
	}
	if c := r.claim(); c.Session != session || c.SessionFile != sessionFile || c.Abandoned.Session != "" {
		r.t.Fatalf("the claim records session %q (%s) and abandoned %q after the resume; want %s kept and nothing abandoned",
			c.Session, c.SessionFile, c.Abandoned.Session, session)
	}
	r.wantNothingLost()
	if lines := r.records.of(forgetLine(SessionLossProfileChanged)); len(lines) != 0 {
		r.t.Errorf("the relaunch logged %d forgets for a changed profile, want none", len(lines))
	}
	base := len(r.prompts())
	r.relaunched()
	first := r.wantPrompts(base + 1)[base].Message
	if !strings.HasSuffix(first, tc.relaunch.task) || strings.Contains(first, "abandoned") {
		r.t.Errorf("the resumed agent's first prompt is %q, want the task %q, naming no abandoned session", first, tc.relaunch.task)
	}
}

func TestAClaudeCodeRelaunchOnAnotherRoleProfileStartsAFreshSession(t *testing.T) {
	t.Parallel()
	for _, tc := range []profileCase{
		{relaunch: diesInATurn, last: "rebuilt", now: "legacy"},
		{relaunch: deliveredAfterARestart, last: "rebuilt", now: "legacy"},
		{relaunch: deliveredAfterARestart, last: "legacy", now: "rebuilt", unrecorded: true},
	} {
		t.Run(tc.name(), func(t *testing.T) {
			r := newProfileRig(t, runtime.BackendClaude, tc.last)

			from := r.run(tc)

			starts := r.starts(from)
			if len(starts) != 1 || starts[0].Method != "Spawn" {
				t.Fatalf("the relaunch made %s; want one Spawn and no Resume", startsText(starts))
			}
			spawned := starts[0].Spec
			if spawned.ResumeSessionFile != "" || spawned.ResumeSessionID != "" || spawned.ResumeSession != "" || spawned.ResumeByAgent {
				t.Errorf("the spawn names file %q, id %q, session %q and ResumeByAgent %t; want a fresh session that resumes nothing",
					spawned.ResumeSessionFile, spawned.ResumeSessionID, spawned.ResumeSession, spawned.ResumeByAgent)
			}
			if runtime.Of(spawned.Backend) != runtime.BackendClaude || spawned.RoleProfile() != tc.now {
				t.Errorf("the spawn runs %q on the profile %q, want Claude Code on %q", spawned.Backend, spawned.RoleProfile(), tc.now)
			}
			r.wantNoSpawnWhileRecorded()
			c := r.claim()
			if c.Session != "" || c.SessionFile != "" || c.Abandoned.Session != session || c.Abandoned.SessionFile != sessionFile {
				t.Fatalf("the claim records session %q (%s) and abandoned %+v; want no session and %s (%s) abandoned because the role profile changed",
					c.Session, c.SessionFile, c.Abandoned, session, sessionFile)
			}
			if c.LaunchProfile != tc.now || c.Budgets.LaunchFailures != tc.relaunch.charges {
				t.Errorf("the claim records the launch profile %q and %d launch failures; want %q and %d, the raise's own: the forget charges none",
					c.LaunchProfile, c.Budgets.LaunchFailures, tc.now, tc.relaunch.charges)
			}
			if built := r.specs.last(t); built.Generation != spawned.Generation || built.SessionLost != SessionLossProfileChanged {
				t.Errorf("the last launch was built at generation %d with SessionLost %q; want the spawn's, at %d, with %q",
					built.Generation, built.SessionLost, spawned.Generation, SessionLossProfileChanged)
			}
			if lost := r.wantLost(SessionLossProfileChanged); lost.claim.Abandoned.Session != session {
				t.Errorf("the workflow was told of the forget of %q (%s); want %s, left behind because the role profile changed", lost.claim.Abandoned.Session, lost.detail, session)
			}
			lines := r.records.of(forgetLine(SessionLossProfileChanged))
			if len(lines) != 1 {
				t.Fatalf("the relaunch logged %d forgets for a changed profile, want one", len(lines))
			}
			for key, want := range map[string]string{
				"claim": string(testToken), "generation": fmt.Sprint(spawned.Generation), "sessionProfile": tc.last, "launchProfile": tc.now,
				"session": session, "sessionFile": sessionFile,
			} {
				if got, ok := lines[0].attr(key); !ok || got.String() != want {
					t.Errorf("the forget's line names %s %q (present %t), want %q", key, got.String(), ok, want)
				}
			}

			base := len(r.prompts())
			r.registerFresh()
			if c := r.claim(); c.Session != replacingSession || c.SessionFile != replacingSessionFile {
				t.Fatalf("the claim records session %q (%s) after the fresh agent registered, want %s (%s)", c.Session, c.SessionFile, replacingSession, replacingSessionFile)
			}
			first := r.wantPrompts(base + 1)[base].Message
			if want := abandonedTask(r.claim(), nil, true) + tc.relaunch.task; first != want {
				t.Errorf("the fresh agent's first prompt is %q, want %q: the abandoned session's sentence in front of the task the relaunch owes", first, want)
			}
		})
	}
}

func TestAClaudeCodeRelaunchOnTheSameRoleProfileResumesItsSession(t *testing.T) {
	t.Parallel()
	for _, tc := range []profileCase{
		{relaunch: diesInATurn, last: "rebuilt", now: "rebuilt"},
		{relaunch: deliveredAfterARestart, last: "rebuilt", now: "rebuilt"},
		{relaunch: deliveredAfterARestart, last: "legacy", now: "legacy"},
		{relaunch: deliveredAfterARestart, last: "legacy", now: "legacy", unrecorded: true},
	} {
		t.Run(tc.name(), func(t *testing.T) {
			r := newProfileRig(t, runtime.BackendClaude, tc.last)
			r.wantResumed(r.run(tc), tc)
		})
	}
}

func TestAnOhMyPiRelaunchOnAnotherRoleProfileStillResumesItsSession(t *testing.T) {
	t.Parallel()
	for _, tc := range []profileCase{
		{relaunch: diesInATurn, last: "rebuilt", now: "legacy"},
		{relaunch: deliveredAfterARestart, last: "rebuilt", now: "legacy"},
	} {
		t.Run(tc.name(), func(t *testing.T) {
			r := newProfileRig(t, runtime.BackendOmp, tc.last)
			r.wantResumed(r.run(tc), tc)
		})
	}
}

func TestAClaudeCodeRelaunchAfterAnUnansweredHoldStillStartsAFreshSession(t *testing.T) {
	t.Parallel()
	r := newProfileRig(t, runtime.BackendClaude, "rebuilt")
	deliveredAfterARestart.bring(r)
	r.profiles.set("legacy")
	r.restart()
	r.store.fail("HoldSessions", errors.New("connection refused"))
	from := len(r.rt.Calls())

	if err := r.handle(RequestSpawn{Claim: r.token, Exempt: true}); !errors.Is(err, errHoldUnanswered) {
		t.Fatalf("the resume with the store not answering the hold = %v, want errHoldUnanswered", err)
	}
	if starts := r.starts(from); len(starts) != 0 {
		t.Fatalf("the try whose hold the store did not answer made %s; want no start", startsText(starts))
	}
	if built := r.specs.last(t); built.Generation != r.claim().Generation {
		t.Fatalf("the last build was at generation %d, want the try's, %d: the case is a try whose build named the new profile", built.Generation, r.claim().Generation)
	}
	if held, published, stored := r.claim().LaunchProfile, r.m.View().LaunchProfile, r.store.load(r.token).LaunchProfile; held != "rebuilt" || published != "rebuilt" || stored != "rebuilt" {
		t.Fatalf("after the try that started nothing the claim names the launch profile %q, its published view %q and its stored write %q; want rebuilt, its last started launch's, in all three",
			held, published, stored)
	}

	r.store.fail("HoldSessions", nil)
	r.advance(testProbe)

	starts := r.starts(from)
	if len(starts) != 1 || starts[0].Method != "Spawn" || starts[0].Spec.ResumeSessionFile != "" {
		t.Fatalf("the retry at the probe interval made %s; want one Spawn of a fresh session and no Resume", startsText(starts))
	}
	if c := r.claim(); c.Abandoned.Session != session || c.Session != "" {
		t.Errorf("the claim records session %q and abandoned %q; want no session and %s abandoned", c.Session, c.Abandoned.Session, session)
	}
	if held, stored := r.claim().LaunchProfile, r.store.load(r.token).LaunchProfile; held != "legacy" || stored != "legacy" {
		t.Errorf("after the fresh spawn the claim names the launch profile %q and its stored write %q; want legacy, the spawn's", held, stored)
	}
	r.wantLost(SessionLossProfileChanged)
}

func TestAClaudeCodeProfileSwitchKeepsItsForgetAcrossAnEarlyLaunchRow(t *testing.T) {
	t.Parallel()
	for _, tc := range []struct {
		name    string
		err     error
		refused bool
	}{
		{name: "a crash before the locator write", err: errors.New("the locator write did not answer")},
		{name: "a rebuild after a refused locator write", err: checkRefusal(), refused: true},
	} {
		t.Run(tc.name, func(t *testing.T) {
			r := newProfileRig(t, runtime.BackendClaude, "rebuilt")
			deliveredAfterARestart.bring(r)
			r.profiles.set("legacy")
			r.restart()
			var atSpawn Claim
			r.rt.OnSpawn = func(context.Context) error {
				atSpawn = r.store.load(r.token)
				r.store.mu.Lock()
				stored := r.store.claims[r.token]
				stored.LaunchProfile = "legacy"
				r.store.claims[r.token] = stored
				r.store.mu.Unlock()
				r.store.fail("PutClaim", tc.err)
				return nil
			}
			if err := r.handle(RequestSpawn{Claim: r.token, Exempt: true}); !errors.Is(err, tc.err) {
				t.Fatalf("the locator write = %v, want %v", err, tc.err)
			}
			if atSpawn.Session != "" || atSpawn.SessionFile != "" || atSpawn.Abandoned.Session != session ||
				atSpawn.Abandoned.SessionFile != sessionFile || atSpawn.LaunchProfile != "rebuilt" {
				t.Errorf("at Spawn the store holds session %q (%s), abandoned %+v and profile %q; want the old transcript durably forgotten and the last actual profile still rebuilt",
					atSpawn.Session, atSpawn.SessionFile, atSpawn.Abandoned, atSpawn.LaunchProfile)
			}
			stored := r.store.load(r.token)
			if stored.Session != "" || stored.SessionFile != "" || stored.LaunchProfile != "legacy" {
				t.Errorf("after the early launch row the store holds session %q (%s) and profile %q; want no transcript beside the new actual profile legacy",
					stored.Session, stored.SessionFile, stored.LaunchProfile)
			}
			r.rt.OnSpawn = nil
			r.store.fail("PutClaim", nil)
			from := len(r.rt.Calls())
			if tc.refused {
				r.advance(testProbe)
			} else {
				if !stored.UnfinishedLaunch() {
					t.Fatalf("the crash left %+v, want an unfinished launch", stored)
				}
				stored.State = StateLaunching
				NormalizeClaim(&stored)
				if _, err := r.store.PutClaim(r.ctx, StoredClaim(stored)); err != nil {
					t.Fatal(err)
				}
				r.restart()
				if released, err := r.m.ReleaseUnfinishedLaunch(r.ctx); err != nil || !released {
					t.Fatalf("release after the crash = %t, %v; want the unfinished launch released", released, err)
				}
				r.must(RequestSpawn{Claim: r.token})
			}
			starts := r.starts(from)
			if len(starts) != 1 || starts[0].Method != "Spawn" {
				t.Fatalf("the recovered launch made %s; want one fresh Spawn and no Resume of the old transcript", startsText(starts))
			}
			spec := starts[0].Spec
			if spec.RoleProfile() != "legacy" || runtime.Of(spec.Backend) != runtime.BackendClaude ||
				spec.ResumeSessionFile != "" || spec.ResumeSessionID != "" || spec.ResumeSession != "" || spec.ResumeByAgent {
				t.Fatalf("the recovered spawn = %+v; want a fresh Claude Code session on legacy", spec)
			}
			r.registerFresh()
			if c := r.claim(); c.Session != replacingSession || c.SessionFile != replacingSessionFile || c.Abandoned.Session != session {
				t.Errorf("the recovered claim records %q (%s) and abandoned %+v; want the fresh session and the old transcript still abandoned",
					c.Session, c.SessionFile, c.Abandoned)
			}
			r.wantLost(SessionLossProfileChanged)
		})
	}
}

func TestAClaudeCodeProfileSwitchWaitsForItsForgetWrite(t *testing.T) {
	t.Parallel()
	for _, tc := range []struct {
		name string
		err  error
	}{
		{name: "an unanswered forget", err: errors.New("the forget write did not answer")},
		{name: "a refused forget", err: checkRefusal()},
	} {
		t.Run(tc.name, func(t *testing.T) {
			r := newProfileRig(t, runtime.BackendClaude, "rebuilt")
			deliveredAfterARestart.bring(r)
			r.profiles.set("legacy")
			store := &refusingStore{memStore: r.store, err: tc.err}
			store.refuseWhere(func(_ string, c Claim) bool {
				return c.Session == "" && c.Abandoned.Session == session && c.Locator == nil
			})
			r.deps.Store = store
			r.restart()
			from := len(r.rt.Calls())
			if err := r.handle(RequestSpawn{Claim: r.token, Exempt: true}); !errors.Is(err, tc.err) {
				t.Fatalf("the forget write = %v, want %v", err, tc.err)
			}
			if starts := r.starts(from); len(starts) != 0 {
				t.Fatalf("the unwritten forget made %s; want no process before the forget is durable", startsText(starts))
			}
			if c := r.claim(); c.LaunchProfile != "rebuilt" || c.Budgets.LaunchFailures != 0 {
				t.Errorf("the unwritten forget records profile %q and %d launch failures; want rebuilt and no charge",
					c.LaunchProfile, c.Budgets.LaunchFailures)
			}
			if stored := r.store.load(r.token); stored.Session != session || stored.SessionFile != sessionFile || stored.LaunchProfile != "rebuilt" {
				t.Errorf("the unwritten forget changed the stored session to %q (%s) and profile to %q; want the earlier session and profile kept",
					stored.Session, stored.SessionFile, stored.LaunchProfile)
			}
			store.refuseWhere(nil)
			r.advance(testProbe)
			starts := r.starts(from)
			if len(starts) != 1 || starts[0].Method != "Spawn" || starts[0].Spec.ResumeSessionFile != "" {
				t.Fatalf("the retry after the forget write made %s; want one fresh Spawn", startsText(starts))
			}
			if stored := r.store.load(r.token); stored.Session != "" || stored.SessionFile != "" || stored.LaunchProfile != "legacy" {
				t.Errorf("the written forget and successful spawn record session %q (%s) and profile %q; want no transcript and legacy",
					stored.Session, stored.SessionFile, stored.LaunchProfile)
			}
			r.wantLost(SessionLossProfileChanged)
		})
	}
}
