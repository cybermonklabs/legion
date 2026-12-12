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
// the release before recorded names neither, and its launch is judged on what that release's
// record shows: the backend its file shows (Claim.sessionBackend) and the role its claim held then
// (Claim.sessionRole).
//
// The negative controls: start without its branch for a changed backend, under which
// TestALaunchOnAnotherBackendStartsAFreshSession,
// TestASessionRecordedByItsIDOnAnotherBackendStartsAFreshSession and the two cases of
// TestASessionTheReleaseBeforeRecordedRunsOnTheBackendItsFileShows on the other backend find a
// Resume where they want a Spawn and nothing else in this file fails; the backend judged only for a
// session file, after its names are held, under which the second of those does and nothing else in
// this file fails; and start without its branch for a changed role, under which
// TestAClaudeCodeLaunchAsAnotherRoleStartsAFreshSession and the case of
// TestASessionTheReleaseBeforeRecordedRunsAsTheRoleItsClaimHeld re-roled once do, and nothing else
// in this file fails. For a session whose run names neither: no backend read off its file, under
// which the two cases on the other backend find a Resume and nothing else in the package fails;
// every such session judged to have run on another backend, under which the cases of the two tests
// of such a session that resume it find a Spawn, the case re-roled once is forgotten for its
// backend rather than its role, and the package's other tests that resume a claim stored with a
// session and no backend fail too; the role read off the claim alone, under which the case re-roled
// once finds a Resume and nothing else in the package fails; and every such Claude Code session
// judged to have run as another role, under which the two role cases that resume it and the
// transcript launched on Claude Code find a Spawn and nothing else in the package fails.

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

// recordedSession is a session a claim records: its id and its file.
type recordedSession struct{ id, file string }

// harnessSession is the session the harness's agent registers (harness.register), on a file of
// neither backend's shape.
var harnessSession = recordedSession{session, sessionFile}

// ompSession is a real Oh My Pi session and the file Oh My Pi stores it in,
// `<timestamp>_<id>.jsonl` (idSession, idSessionFile). claudeSession is a session Claude Code
// chose the id of (internal/claudebridge/testdata/api-error-429.jsonl) and the transcript Claude
// Code writes it to in an issue pod, `<CLAUDE_CONFIG_DIR>/projects/<cwd>/<session>.jsonl`: the
// role's Claude Code directory on the issue's volume (sandbox's claudeConfigDir) and the
// workspace as Claude Code names a directory under projects.
var (
	ompSession    = recordedSession{idSession, idSessionFile}
	claudeSession = recordedSession{"7e61602e-c2c7-4381-ac7e-04fa5b74b101",
		"/legion/scratch/state/implementer/claude/projects/-legion-workspaces-cybermonklabs-legion-infra-4108/7e61602e-c2c7-4381-ac7e-04fa5b74b101.jsonl"}
)

// upAs brings the queued claim up to ready on the backend its launches run on, its agent
// registering as rec.
func (r *profileRig) upAs(rec recordedSession) {
	r.t.Helper()
	r.launch()
	r.connect()
	if err := r.registerAs(rec.id, rec.file, r.deps.PluginContract); err != nil {
		r.t.Fatalf("register the agent as %s on %s: %v", rec.id, rec.file, err)
	}
	r.readyAs(rec.id)
	r.wantState(StateReady)
}

// rerole is the start of a step of role on the claim's key: the daemon suspends the idle claim,
// gives it role (Machine.Rerole) and, after a daemon restart where restart is set, resumes it by
// rule. It answers the number of the runtime's first call the resume made.
func (r *profileRig) rerole(role claim.Role, restart bool, before func()) int {
	r.t.Helper()
	return r.reroleThrough([]claim.Role{role}, restart, before)
}

// reroleThrough is the start of a step of each of roles in turn on the claim's key, with no launch
// between them: the daemon suspends the claim, gives it each role in turn (Machine.Rerole) and,
// after a daemon restart where restart is set, resumes it by rule as the role it holds then. No
// roles is a suspension and a resume by rule with no re-role. It answers the number of the
// runtime's first call the resume made.
func (r *profileRig) reroleThrough(roles []claim.Role, restart bool, before func()) int {
	r.t.Helper()
	r.must(RequestSuspend{Claim: r.token, By: SuspendedByDaemon})
	r.wantState(StateSuspended)
	for _, role := range roles {
		if err := r.m.Rerole(stepStands(context.Background()), role); err != nil {
			r.t.Fatalf("give the suspended claim the %s's role: %v", role, err)
		}
	}
	if before != nil {
		before()
	}
	if restart {
		r.restart()
	}
	from := len(r.rt.Calls())
	r.must(RequestRuleResume{Claim: r.token, Reason: "its agent's next step is the " + string(r.claim().Role) + "'s"})
	return from
}

// wantFresh is the launch from the runtime's call numbered from one Spawn of a fresh agent on
// backend as role and nothing else, forgetting the recorded session rec for cause: the claim
// abandons the session, the spawn is built told of the cause, the workflow is told once, and one
// line names the launch's generation, the session and its file, and the two values the cause
// compared under the keys given. The fresh agent registers a session of its own, which the claim
// records.
func (r *profileRig) wantFresh(from int, rec recordedSession, cause SessionLoss, role claim.Role, backend runtime.Backend, charges int, names map[string]string) {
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
	if c.Session != "" || c.SessionFile != "" || c.Abandoned.Session != rec.id || c.Abandoned.SessionFile != rec.file {
		r.t.Fatalf("the claim records session %q (%s) and abandoned %+v; want no session and %s (%s) abandoned", c.Session, c.SessionFile, c.Abandoned, rec.id, rec.file)
	}
	if c.Budgets.LaunchFailures != charges {
		r.t.Errorf("the claim records %d launch failures; want %d, the raise's own: the forget charges none", c.Budgets.LaunchFailures, charges)
	}
	if built := r.specs.last(r.t); built.Generation != spawned.Generation || built.SessionLost != cause {
		r.t.Errorf("the last launch was built at generation %d with SessionLost %q; want the spawn's, at %d, with %q", built.Generation, built.SessionLost, spawned.Generation, cause)
	}
	if lost := r.wantLost(cause); lost.claim.Abandoned.Session != rec.id || lost.claim.Role != role {
		r.t.Errorf("the workflow was told of the forget of %q by the %s (%s); want %s, by the %s", lost.claim.Abandoned.Session, lost.claim.Role, lost.detail, rec.id, role)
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
		want := map[string]string{"claim": string(testToken), "generation": fmt.Sprint(spawned.Generation), "session": rec.id, "sessionFile": rec.file}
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
// session rec's file as role and nothing else, the claim keeping its session and telling the
// workflow of no forget.
func (r *profileRig) wantResumedAs(from int, rec recordedSession, role claim.Role) {
	r.t.Helper()
	starts := r.starts(from)
	if len(starts) != 1 || starts[0].Method != "Resume" || starts[0].Spec.ResumeSessionFile != rec.file || starts[0].Spec.Role != role {
		r.t.Fatalf("the launch made %s; want one Resume of the recorded file %s as the %s, and no Spawn", startsText(starts), rec.file, role)
	}
	if c := r.claim(); c.Session != rec.id || c.SessionFile != rec.file || c.Abandoned.Session != "" {
		r.t.Fatalf("the claim records session %q (%s) and abandoned %q after the resume; want %s kept and nothing abandoned",
			c.Session, c.SessionFile, c.Abandoned.Session, rec.id)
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
// daemon restarted between the re-role and the resume or not. The line names both roles, and
// that the session's was recorded.
func TestAClaudeCodeLaunchAsAnotherRoleStartsAFreshSession(t *testing.T) {
	for _, restart := range []bool{false, true} {
		t.Run(fmt.Sprintf("restarted between the re-role and the resume: %t", restart), func(t *testing.T) {
			r := newSwitchRig(t, runtime.BackendClaude, claim.RoleTester)
			r.reach(StateIdle)
			r.wantSessionRun("after the tester's turn", claim.RoleTester, runtime.BackendClaude)

			from := r.rerole(claim.RoleReviewer, restart, nil)

			r.wantFresh(from, harnessSession, SessionLossRoleChanged, claim.RoleReviewer, runtime.BackendClaude, 0,
				map[string]string{"sessionRole": string(claim.RoleTester), "launchRole": string(claim.RoleReviewer), "roleFrom": "recorded"})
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

			r.wantResumedAs(r.rerole(claim.RoleReviewer, restart, nil), harnessSession, claim.RoleReviewer)
			r.wantSessionRun("after the resume as the reviewer", claim.RoleReviewer, runtime.BackendOmp)
		})
	}
}

// A claim whose session ran on one backend, relaunched once `worker_backends` puts its role on the
// other, gets no Resume, in either direction: the relaunch forgets the session and spawns a fresh
// agent on the new backend in the same try, charged nothing, which registers a session of its own.
// That holds for a death's relaunch and for an operator's delivery to a claim suspended across a
// daemon restart. The line names both backends, and that the session's was recorded.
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

				r.wantFresh(from, harnessSession, SessionLossBackendChanged, claim.RoleImplementer, tc.to, relaunch.charges,
					map[string]string{"sessionBackend": string(tc.from), "launchBackend": string(tc.to), "backendFrom": "recorded"})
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
			for key, want := range map[string]string{"session": idSession, "sessionFile": "", "sessionBackend": string(runtime.BackendClaude),
				"launchBackend": string(runtime.BackendOmp), "backendFrom": "recorded"} {
				if got, ok := lines[0].attr(key); !ok || got.String() != want {
					t.Errorf("the forget's line names %s %q (present %t), want %q", key, got.String(), ok, want)
				}
			}
			r.wantSessionRun("after the fresh spawn", claim.RoleImplementer, runtime.BackendOmp)
		})
	}
}

// A session the release before recorded, whose run names no backend, ran on the backend its file
// shows: an Oh My Pi file, `<timestamp>_<id>.jsonl`, on Oh My Pi, and a Claude Code transcript,
// `<CLAUDE_CONFIG_DIR>/projects/<cwd>/<session>.jsonl`, on Claude Code. The claim's launch after
// the upgrade, an operator's delivery to the claim suspended across the daemon's restart, resumes
// the session on that backend, as the same role on the same profile, and records the role and the
// backend it ran; on the other backend it forgets the session and spawns a fresh agent in the same
// try, charged nothing, whose line names both backends and that the session's was read off its
// file.
func TestASessionTheReleaseBeforeRecordedRunsOnTheBackendItsFileShows(t *testing.T) {
	for _, tc := range []struct {
		name        string
		session     recordedSession
		ran, launch runtime.Backend
		fresh       bool
	}{
		{"an Oh My Pi session file launched on Oh My Pi", ompSession, runtime.BackendOmp, runtime.BackendOmp, false},
		{"an Oh My Pi session file launched on Claude Code", ompSession, runtime.BackendOmp, runtime.BackendClaude, true},
		{"a Claude Code transcript launched on Claude Code", claudeSession, runtime.BackendClaude, runtime.BackendClaude, false},
		{"a Claude Code transcript launched on Oh My Pi", claudeSession, runtime.BackendClaude, runtime.BackendOmp, true},
	} {
		t.Run(tc.name, func(t *testing.T) {
			r := newSwitchRig(t, tc.ran, claim.RoleImplementer)
			r.upAs(tc.session)
			r.must(RequestSuspend{Claim: r.token, By: SuspendedByOperator})
			r.wantState(StateSuspended)
			r.unrecordRoleAndBackend()
			r.profiles.setBackend(tc.launch)
			from := len(r.rt.Calls())

			deliveredAfterARestart.raise(r)

			if tc.fresh {
				r.wantFresh(from, tc.session, SessionLossBackendChanged, claim.RoleImplementer, tc.launch, 0,
					map[string]string{"sessionBackend": string(tc.ran), "launchBackend": string(tc.launch), "backendFrom": "file"})
				return
			}
			r.wantResumedAs(from, tc.session, claim.RoleImplementer)
			r.wantSessionRun("after the resume", claim.RoleImplementer, tc.launch)
		})
	}
}

// A Claude Code session the release before recorded, whose run names no role, ran as the role its
// claim held then, which a re-role since keeps as the role before its change until the agent is
// told of the change (RoleChange.From). Launched on Claude Code after the upgrade and a daemon
// restart, the claim resumes the session where it holds that role: with no re-role since, and
// after a second re-role before any launch gave it back the role it held. A claim re-roled once,
// from the tester to the reviewer, forgets the session and spawns a fresh agent as the reviewer in
// the same try, charged nothing, whose line names both roles and that the session's was read off
// the record of the change.
func TestASessionTheReleaseBeforeRecordedRunsAsTheRoleItsClaimHeld(t *testing.T) {
	for _, tc := range []struct {
		name  string
		roles []claim.Role
		fresh bool
	}{
		{"no re-role since", nil, false},
		{"re-roled once, from the tester to the reviewer", []claim.Role{claim.RoleReviewer}, true},
		{"re-roled twice before any launch, from the tester to the reviewer and back", []claim.Role{claim.RoleReviewer, claim.RoleTester}, false},
	} {
		t.Run(tc.name, func(t *testing.T) {
			r := newSwitchRig(t, runtime.BackendClaude, claim.RoleTester)
			r.upAs(claudeSession)

			from := r.reroleThrough(tc.roles, true, r.unrecordRoleAndBackend)

			if tc.fresh {
				r.wantFresh(from, claudeSession, SessionLossRoleChanged, claim.RoleReviewer, runtime.BackendClaude, 0,
					map[string]string{"sessionRole": string(claim.RoleTester), "launchRole": string(claim.RoleReviewer), "roleFrom": "roleChange"})
				return
			}
			r.wantResumedAs(from, claudeSession, claim.RoleTester)
			r.wantSessionRun("after the resume", claim.RoleTester, runtime.BackendClaude)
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
