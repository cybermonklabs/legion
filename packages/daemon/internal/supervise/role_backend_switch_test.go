package supervise

// One key is one claim across the roles of its steps (Machine.Rerole), and `worker_backends` puts
// each role on Oh My Pi or Claude Code, so a claim's next launch can run as another role, or on
// another backend, than the session it records ran. Each launch that starts a process records the
// role and the backend it ran (SessionRun.Role, SessionRun.Backend). A launch on another backend
// than the session's forgets the session and spawns a fresh agent in the same try, charged nothing
// (SessionLossBackendChanged), whether the claim records the session's file or its id alone, since
// neither backend resumes a session the other wrote; so does a Claude Code launch as another role
// than the session's (SessionLossRoleChanged), since a resumed Claude Code session keeps the system
// prompt of its earlier launch whatever `--append-system-prompt-file` names. An Oh My Pi claim
// resumes its session as another role: Oh My Pi reads the prompt file each launch names. A session
// recorded before the role and the backend were names neither, and its launch is judged as before.
//
// The negative controls: start without its branch for a changed backend, under which
// TestALaunchOnAnotherBackendStartsAFreshSession and
// TestASessionRecordedByItsIDOnAnotherBackendStartsAFreshSession find a Resume where they want a
// Spawn and nothing else in this file fails; the backend judged only for a session file, after its
// names are held, under which the second of those does and nothing else in this file fails; and
// start without its branch for a changed role, under which
// TestAClaudeCodeLaunchAsAnotherRoleStartsAFreshSession does, and nothing else in this file fails.

import (
	"context"
	"fmt"
	"maps"
	"testing"

	"github.com/sjawhar/legion/daemon/internal/claim"
	"github.com/sjawhar/legion/daemon/internal/runtime"
)

// setBackend is `worker_backends` changed to put the claim's role on backend, for every launch
// built from here on.
func (s *profileSpecs) setBackend(backend runtime.Backend) {
	s.lock.Lock()
	defer s.lock.Unlock()
	s.backend = backend
}

// newSwitchRig is a profileRig over a queued claim of role whose launches run on backend, all on
// one role profile, so no launch of it changes profile.
func newSwitchRig(t *testing.T, backend runtime.Backend, role claim.Role) *profileRig {
	t.Helper()
	c := queuedClaim()
	c.Role = role
	var profiles *profileSpecs
	r := newByIDRig(t, c, func(h *harness) {
		profiles = &profileSpecs{testSpecs: h.specs, backend: backend, profile: "rebuilt"}
		h.deps.Specs = profiles
	})
	return &profileRig{byIDRig: r, profiles: profiles}
}

// wantSessionRun is the session's own role and backend as the machine holds them and as the store
// holds them.
func (r *profileRig) wantSessionRun(when string, role claim.Role, backend runtime.Backend) {
	r.t.Helper()
	for where, c := range map[string]Claim{"the machine": r.claim(), "the store": r.store.load(r.token)} {
		if c.SessionRun.Role != role || c.SessionRun.Backend != backend {
			r.t.Fatalf("%s: %s records the session's run %+v; want the role %q and the backend %q", when, where, c.SessionRun, role, backend)
		}
	}
}

// unrecordRoleAndBackend makes the stored claim one whose session a release before the role and the
// backend recorded: its run names neither. A restart reads it back so.
func (r *profileRig) unrecordRoleAndBackend() {
	r.t.Helper()
	stored := r.store.load(r.token)
	stored.SessionRun.Role, stored.SessionRun.Backend = "", ""
	if err := r.store.PutClaim(r.ctx, stored); err != nil {
		r.t.Fatal(err)
	}
}

// rerole is the start of a step of role on the claim's key: the daemon suspends the idle claim,
// gives it role (Machine.Rerole) and, after a daemon restart where restart is set, resumes it by
// rule. It answers the number of the runtime's first call the resume made.
func (r *profileRig) rerole(role claim.Role, restart bool, before func()) int {
	r.t.Helper()
	r.must(RequestSuspend{Claim: r.token, By: SuspendedByDaemon})
	r.wantState(StateSuspended)
	if err := r.m.Rerole(stepStands(context.Background()), role); err != nil {
		r.t.Fatalf("give the suspended claim the %s's role: %v", role, err)
	}
	if before != nil {
		before()
	}
	if restart {
		r.restart()
	}
	from := len(r.rt.Calls())
	r.must(RequestRuleResume{Claim: r.token, Reason: "its agent's next step is the " + string(role) + "'s"})
	return from
}

// wantFresh is the launch from the runtime's call numbered from one Spawn of a fresh agent on
// backend as role and nothing else, forgetting the recorded session for cause: the claim abandons
// the session, the spawn is built told of the cause, the workflow is told once, and one line names
// the launch's generation, the session and its file, and the two values the cause compared under
// the keys given. The fresh agent registers a session of its own, which the claim records.
func (r *profileRig) wantFresh(from int, cause SessionLoss, role claim.Role, backend runtime.Backend, charges int, names map[string]string) {
	r.t.Helper()
	starts := r.starts(from)
	if len(starts) != 1 || starts[0].Method != "Spawn" {
		r.t.Fatalf("the launch made %s; want one Spawn and no Resume", startsText(starts))
	}
	spawned := starts[0].Spec
	if spawned.ResumeSessionFile != "" || spawned.ResumeSessionID != "" || spawned.ResumeSession != "" || spawned.ResumeByAgent {
		r.t.Errorf("the spawn names file %q, id %q, session %q and ResumeByAgent %t; want a fresh session that resumes nothing",
			spawned.ResumeSessionFile, spawned.ResumeSessionID, spawned.ResumeSession, spawned.ResumeByAgent)
	}
	if spawned.Role != role || runtime.Of(spawned.Backend) != backend {
		r.t.Errorf("the spawn runs as %s on %q, want as %s on %q", spawned.Role, spawned.Backend, role, backend)
	}
	r.wantNoSpawnWhileRecorded()
	c := r.claim()
	if c.Session != "" || c.SessionFile != "" || c.Abandoned.Session != session || c.Abandoned.SessionFile != sessionFile {
		r.t.Fatalf("the claim records session %q (%s) and abandoned %+v; want no session and %s (%s) abandoned", c.Session, c.SessionFile, c.Abandoned, session, sessionFile)
	}
	if c.Budgets.LaunchFailures != charges {
		r.t.Errorf("the claim records %d launch failures; want %d, the raise's own: the forget charges none", c.Budgets.LaunchFailures, charges)
	}
	if built := r.specs.last(r.t); built.Generation != spawned.Generation || built.SessionLost != cause {
		r.t.Errorf("the last launch was built at generation %d with SessionLost %q; want the spawn's, at %d, with %q", built.Generation, built.SessionLost, spawned.Generation, cause)
	}
	if lost := r.wantLost(cause); lost.claim.Abandoned.Session != session || lost.claim.Role != role {
		r.t.Errorf("the workflow was told of the forget of %q by the %s (%s); want %s, by the %s", lost.claim.Abandoned.Session, lost.claim.Role, lost.detail, session, role)
	}
	for _, other := range []SessionLoss{SessionLossProfileChanged, SessionLossBackendChanged, SessionLossRoleChanged} {
		lines := r.records.of(forgetLine(other))
		if other != cause {
			if len(lines) != 0 {
				r.t.Errorf("the launch logged %d forgets for %s, want none", len(lines), other)
			}
			continue
		}
		if len(lines) != 1 {
			r.t.Fatalf("the launch logged %d forgets for %s, want one", len(lines), cause)
		}
		want := map[string]string{"claim": string(testToken), "generation": fmt.Sprint(spawned.Generation), "session": session, "sessionFile": sessionFile}
		maps.Copy(want, names)
		for key, value := range want {
			if got, ok := lines[0].attr(key); !ok || got.String() != value {
				r.t.Errorf("the forget's line names %s %q (present %t), want %q", key, got.String(), ok, value)
			}
		}
	}
	r.wantSessionRun("after the fresh spawn", role, backend)
	r.registerFresh()
	if c := r.claim(); c.Session != replacingSession || c.SessionFile != replacingSessionFile {
		r.t.Fatalf("the claim records session %q (%s) after the fresh agent registered, want %s (%s)", c.Session, c.SessionFile, replacingSession, replacingSessionFile)
	}
	r.wantSessionRun("after the fresh agent registered", role, backend)
}

// wantResumedAs is the launch from the runtime's call numbered from one Resume of the recorded
// session's file as role and nothing else, the claim keeping its session and telling the workflow
// of no forget.
func (r *profileRig) wantResumedAs(from int, role claim.Role) {
	r.t.Helper()
	starts := r.starts(from)
	if len(starts) != 1 || starts[0].Method != "Resume" || starts[0].Spec.ResumeSessionFile != sessionFile || starts[0].Spec.Role != role {
		r.t.Fatalf("the launch made %s; want one Resume of the recorded file %s as the %s, and no Spawn", startsText(starts), sessionFile, role)
	}
	if c := r.claim(); c.Session != session || c.SessionFile != sessionFile || c.Abandoned.Session != "" {
		r.t.Fatalf("the claim records session %q (%s) and abandoned %q after the resume; want %s kept and nothing abandoned",
			c.Session, c.SessionFile, c.Abandoned.Session, session)
	}
	r.wantNothingLost()
	for _, cause := range []SessionLoss{SessionLossProfileChanged, SessionLossBackendChanged, SessionLossRoleChanged} {
		if lines := r.records.of(forgetLine(cause)); len(lines) != 0 {
			r.t.Errorf("the launch logged %d forgets for %s, want none", len(lines), cause)
		}
	}
}

// A Claude Code claim whose session ran as the tester, given the reviewer's role for its key's next
// step, gets no Resume: its resume forgets the session and spawns a fresh agent as the reviewer in
// the same try, charged nothing, which registers a session of its own. That holds whether the
// daemon restarted between the re-role and the resume or not. The line names both roles.
func TestAClaudeCodeLaunchAsAnotherRoleStartsAFreshSession(t *testing.T) {
	for _, restart := range []bool{false, true} {
		t.Run(fmt.Sprintf("restarted between the re-role and the resume: %t", restart), func(t *testing.T) {
			r := newSwitchRig(t, runtime.BackendClaude, claim.RoleTester)
			r.reach(StateIdle)
			r.wantSessionRun("after the tester's turn", claim.RoleTester, runtime.BackendClaude)

			from := r.rerole(claim.RoleReviewer, restart, nil)

			r.wantFresh(from, SessionLossRoleChanged, claim.RoleReviewer, runtime.BackendClaude, 0,
				map[string]string{"sessionRole": string(claim.RoleTester), "launchRole": string(claim.RoleReviewer)})
		})
	}
}

// An Oh My Pi claim whose session ran as the tester, given the reviewer's role, resumes its session
// as the reviewer, as before: Oh My Pi reads the prompt file each launch names. The launch records
// the role the session runs as now.
func TestAnOhMyPiLaunchAsAnotherRoleResumesItsSession(t *testing.T) {
	for _, restart := range []bool{false, true} {
		t.Run(fmt.Sprintf("restarted between the re-role and the resume: %t", restart), func(t *testing.T) {
			r := newSwitchRig(t, runtime.BackendOmp, claim.RoleTester)
			r.reach(StateIdle)

			r.wantResumedAs(r.rerole(claim.RoleReviewer, restart, nil), claim.RoleReviewer)
			r.wantSessionRun("after the resume as the reviewer", claim.RoleReviewer, runtime.BackendOmp)
		})
	}
}

// A claim whose session ran on one backend, relaunched once `worker_backends` puts its role on the
// other, gets no Resume, in either direction: the relaunch forgets the session and spawns a fresh
// agent on the new backend in the same try, charged nothing, which registers a session of its own.
// That holds for a death's relaunch and for an operator's delivery to a claim suspended across a
// daemon restart. The line names both backends.
func TestALaunchOnAnotherBackendStartsAFreshSession(t *testing.T) {
	for _, relaunch := range []profileRelaunch{diesInATurn, deliveredAfterARestart} {
		for _, tc := range []struct{ from, to runtime.Backend }{
			{runtime.BackendOmp, runtime.BackendClaude},
			{runtime.BackendClaude, runtime.BackendOmp},
		} {
			t.Run(fmt.Sprintf("%s, from %s to %s", relaunch.name, tc.from, tc.to), func(t *testing.T) {
				r := newSwitchRig(t, tc.from, claim.RoleImplementer)
				relaunch.bring(r)
				r.wantSessionRun("before the relaunch", claim.RoleImplementer, tc.from)
				r.profiles.setBackend(tc.to)
				from := len(r.rt.Calls())

				relaunch.raise(r)

				r.wantFresh(from, SessionLossBackendChanged, claim.RoleImplementer, tc.to, relaunch.charges,
					map[string]string{"sessionBackend": string(tc.from), "launchBackend": string(tc.to)})
			})
		}
	}
}

// A session the claim records by its id alone, with no file, whose run names Claude Code, launched
// on Oh My Pi gets no Resume by that id, neither through a pod launcher that can look the id up nor
// through Oh My Pi's own lookup behind one that cannot: the launch forgets the session and spawns a
// fresh agent on Oh My Pi in the same try, charged nothing, as the launch of a session file does.
func TestASessionRecordedByItsIDOnAnotherBackendStartsAFreshSession(t *testing.T) {
	for _, tc := range []struct {
		name     string
		launcher func(h *harness)
	}{
		{"a pod launcher that looks a session up by its id", func(*harness) {}},
		{"a pod launcher older than the lookup", olderLauncher},
	} {
		t.Run(tc.name, func(t *testing.T) {
			c := byIDClaim(StateQueued, 2)
			c.SessionRun.Backend = runtime.BackendClaude
			var profiles *profileSpecs
			rig := newByIDRig(t, c, func(h *harness) {
				tc.launcher(h)
				profiles = &profileSpecs{testSpecs: h.specs, backend: runtime.BackendOmp, profile: "rebuilt"}
				h.deps.Specs = profiles
			})
			r := &profileRig{byIDRig: rig, profiles: profiles}

			r.must(RequestSpawn{Claim: testToken})

			r.wantState(StateLaunching)
			starts := r.starts(0)
			if len(starts) != 1 || starts[0].Method != "Spawn" {
				t.Fatalf("the launch made %s; want one Spawn and no Resume by the id", startsText(starts))
			}
			spawned := starts[0].Spec
			if spawned.ResumeSessionFile != "" || spawned.ResumeSessionID != "" || spawned.ResumeSession != "" || spawned.ResumeByAgent ||
				runtime.Of(spawned.Backend) != runtime.BackendOmp {
				t.Errorf("the spawn runs on %q naming file %q, id %q, session %q and ResumeByAgent %t; want a fresh Oh My Pi session that resumes nothing",
					spawned.Backend, spawned.ResumeSessionFile, spawned.ResumeSessionID, spawned.ResumeSession, spawned.ResumeByAgent)
			}
			r.wantNoSpawnWhileRecorded()
			if built := r.specs.last(t); built.SessionLost != SessionLossBackendChanged {
				t.Errorf("the fresh spawn was built with SessionLost %q; want %q", built.SessionLost, SessionLossBackendChanged)
			}
			if c := r.claim(); c.Abandoned.Session != idSession || c.Session != "" || c.SessionFile != "" {
				t.Errorf("the claim abandoned %q and records session %q and file %q; want %s abandoned and no session", c.Abandoned.Session, c.Session, c.SessionFile, idSession)
			}
			r.wantLost(SessionLossBackendChanged)
			r.wantBudgets(Budgets{})
			lines := r.records.of(forgetLine(SessionLossBackendChanged))
			if len(lines) != 1 {
				t.Fatalf("the launch logged %d forgets for %s, want one", len(lines), SessionLossBackendChanged)
			}
			for key, want := range map[string]string{"session": idSession, "sessionFile": "",
				"sessionBackend": string(runtime.BackendClaude), "launchBackend": string(runtime.BackendOmp)} {
				if got, ok := lines[0].attr(key); !ok || got.String() != want {
					t.Errorf("the forget's line names %s %q (present %t), want %q", key, got.String(), ok, want)
				}
			}
			r.wantSessionRun("after the fresh spawn", claim.RoleImplementer, runtime.BackendOmp)
		})
	}
}

// A session whose run names no role and no backend, as a release before them recorded every
// session, is judged as before: a Claude Code claim given another role and a claim whose role
// moved to the other backend resume it. The launch that resumes it records the role and the
// backend it ran.
func TestASessionWithNoRecordedRoleOrBackendResumesAsBefore(t *testing.T) {
	t.Run("a Claude Code claim given another role", func(t *testing.T) {
		r := newSwitchRig(t, runtime.BackendClaude, claim.RoleTester)
		r.reach(StateIdle)

		from := r.rerole(claim.RoleReviewer, true, r.unrecordRoleAndBackend)

		r.wantResumedAs(from, claim.RoleReviewer)
		r.wantSessionRun("after the resume", claim.RoleReviewer, runtime.BackendClaude)
	})
	for _, tc := range []struct{ from, to runtime.Backend }{
		{runtime.BackendOmp, runtime.BackendClaude},
		{runtime.BackendClaude, runtime.BackendOmp},
	} {
		t.Run(fmt.Sprintf("a claim whose role moved from %s to %s", tc.from, tc.to), func(t *testing.T) {
			r := newSwitchRig(t, tc.from, claim.RoleImplementer)
			deliveredAfterARestart.bring(r)
			r.unrecordRoleAndBackend()
			r.profiles.setBackend(tc.to)
			from := len(r.rt.Calls())

			deliveredAfterARestart.raise(r)

			r.wantResumedAs(from, claim.RoleImplementer)
			r.wantSessionRun("after the resume", claim.RoleImplementer, tc.to)
		})
	}
}

// The write that records a launch's process records the role and the backend the launch ran on
// the session's run, before its agent registers; a spec that names no backend runs on Oh My Pi
// (runtime.Of) and is recorded so. The registration, a finished turn and a daemon restart keep
// them, and the forget of the session clears them with it.
func TestALaunchRecordsTheRoleAndTheBackendItsSessionRuns(t *testing.T) {
	for _, tc := range []struct{ backend, recorded runtime.Backend }{
		{"", runtime.BackendOmp},
		{runtime.BackendOmp, runtime.BackendOmp},
		{runtime.BackendClaude, runtime.BackendClaude},
	} {
		t.Run(fmt.Sprintf("a spec naming the backend %q", tc.backend), func(t *testing.T) {
			r := newSwitchRig(t, tc.backend, claim.RoleTester)
			r.launch()
			written, found := r.launchWrite(r.generation())
			if !found || written.SessionRun.Role != claim.RoleTester || written.SessionRun.Backend != tc.recorded || written.Session != "" {
				t.Fatalf("the launch's write (found %t) records session %q with the run %+v; want no session yet, the tester and %q",
					found, written.Session, written.SessionRun, tc.recorded)
			}
			r.connect()
			r.register()
			r.wantSessionRun("after the registration", claim.RoleTester, tc.recorded)
			r.reach(StateIdle)
			r.wantSessionRun("after a finished turn", claim.RoleTester, tc.recorded)
			r.must(RequestSuspend{Claim: r.token, By: SuspendedByOperator})
			r.restart()
			r.wantSessionRun("after a daemon restart", claim.RoleTester, tc.recorded)

			r.must(RequestForgetSession{Claim: r.token, Session: session, By: SuspendedByOperator})
			r.wantSessionRun("after the forget of the session", "", "")
		})
	}
}
