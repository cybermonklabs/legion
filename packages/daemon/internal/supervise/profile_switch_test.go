package supervise

// A project's role_profile selects the role catalog its launches run, legacy or rebuilt, and it can
// change between two launches of one claim: an operator changes the setting and restarts the
// daemon. Every launch is told the profile it runs (runtime.RoleProfileVariable) and records it
// (Claim.LaunchProfile). A Claude Code session resumed with `--resume` keeps the system prompt of
// its earlier launch, whatever `--append-system-prompt-file` names (SessionLossProfileChanged), so a
// Claude Code claim whose last launch ran another profile than this launch forgets its session and
// spawns a fresh agent in the same try, charged nothing, as a claim whose session is gone does
// (startFresh): a spawn names no session, so either runtime starts Claude Code under a new session
// id (`--session-id`), the fresh agent is sent the task the relaunch owes behind the sentence that
// names the session it replaced, and it registers a session of its own. A Claude Code claim on the
// same profile, and an Oh My Pi claim on either, resumes its session as before: Oh My Pi reads the
// prompt file each launch names.
//
// The negative controls (the pull request records the runs): start without its branch for a
// changed profile, under which TestAClaudeCodeRelaunchOnAnotherRoleProfileStartsAFreshSession finds
// a Resume of the recorded file where it wants a Spawn; and start reading Claim.LaunchProfile in
// place of Machine.launchedProfile, under which
// TestAClaudeCodeRelaunchAfterAnUnansweredHoldStillStartsAFreshSession finds that Resume after the
// retry.

import (
	"context"
	"errors"
	"fmt"
	"strings"
	"sync"
	"testing"

	"github.com/sjawhar/legion/daemon/internal/runtime"
)

// proofTask is the task the role-profile proof delivers to each suspended claim it relaunches
// (internal/daemon's roleProfileLeg.deliver).
const proofTask = "Role profile proof: end your turn."

// profileSpecs builds every launch as testSpecs does, on backend, telling it profile as the
// daemon's spec builder tells every launch the project's setting (runtime.RoleProfileVariable). A
// case changes the profile between two launches (set), as an operator changes the setting.
type profileSpecs struct {
	*testSpecs
	backend runtime.Backend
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
	spec.Backend = s.backend
	spec.Env[runtime.RoleProfileVariable] = s.profile
	return spec, nil
}

// set is the project's setting changed to profile, for every launch built from here on.
func (s *profileSpecs) set(profile string) {
	s.lock.Lock()
	defer s.lock.Unlock()
	s.profile = profile
}

// profileRig is a byIDRig over a queued claim whose launches profiles builds: the rig's record of
// each start call, of the session the claim recorded at each Spawn and of each forget the machine
// told the workflow of.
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

// profileRelaunch is one relaunch of a claim brought up on one profile, raised once the setting
// has changed: bring brings the claim up and leaves it where the relaunch is raised, and raise
// raises it. Each owes the role task, which the relaunched agent is sent at its ready. charges is
// the launch failures the raise itself charges: a death's one (died), and none for a delivery.
type profileRelaunch struct {
	name    string
	task    string
	bring   func(r *profileRig)
	raise   func(r *profileRig)
	charges int
}

var (
	// diesInATurn is a death in the turn of the claim's task, which the relaunch sends again.
	diesInATurn = profileRelaunch{
		name: "a death in the turn of its task", task: "implement the plan", charges: 1,
		bring: func(r *profileRig) { r.reach(StateWorking) },
		raise: func(r *profileRig) { r.dies() },
	}
	// deliveredAfterARestart is the role-profile proof's relaunch: the operator suspends the claim,
	// the daemon restarts on the new setting and reads the claim back, and the operator's delivery
	// to the suspended claim revives it (deliverResuming).
	deliveredAfterARestart = profileRelaunch{
		name: "an operator's delivery to a claim suspended across a daemon restart", task: proofTask,
		bring: func(r *profileRig) {
			r.reach(StateReady)
			r.must(RequestSuspend{Claim: r.token, By: SuspendedByOperator})
			r.wantState(StateSuspended)
		},
		raise: func(r *profileRig) {
			r.restart()
			r.must(RequestDeliver{Claim: r.token, Task: proofTask})
		},
	}
)

// profileCase is one relaunch, on the profile now, of a claim whose first launch ran last.
// unrecorded is a claim the store reads back with no profile recorded for that launch, as a
// claim_launches row of a release before the profile names none; it reads as legacy, the roles
// that release ran, and only a relaunch after a restart reads the store.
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

// run brings the claim up on tc.last, changes the setting to tc.now and raises the relaunch. It
// answers the number of the runtime's first call the relaunch made.
func (r *profileRig) run(tc profileCase) int {
	r.t.Helper()
	tc.relaunch.bring(r)
	if got := r.claim().LaunchProfile; got != tc.last {
		r.t.Fatalf("the claim's first launch recorded the profile %q, want %q", got, tc.last)
	}
	if tc.unrecorded {
		stored := r.store.load(r.token)
		stored.LaunchProfile = ""
		if err := r.store.PutClaim(r.ctx, stored); err != nil {
			r.t.Fatal(err)
		}
	}
	r.profiles.set(tc.now)
	from := len(r.rt.Calls())
	tc.relaunch.raise(r)
	return from
}

// wantResumed is the relaunch from the runtime's call numbered from a Resume of the recorded
// session's file on tc.now and nothing else, the claim keeping its session and telling the workflow
// of no forget, and the resumed agent sent the task the relaunch owes, which names no abandoned
// session.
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

// A Claude Code claim whose last launch ran another role profile than its relaunch gets no Resume:
// the relaunch forgets the recorded session and spawns a fresh agent in the same try, on the new
// profile, naming no session and no file, so the runtime starts Claude Code under a session id of
// its own. That holds for a death's relaunch and for the role-profile proof's relaunch of a claim
// read back after a restart, for either direction of the change, and for a claim whose launch
// recorded no profile, which a release before the profile ran on legacy. The forget is the one
// startFresh makes of a lost session, charged nothing: the claim keeps the session it left behind
// and why, the fresh spawn is built told of the forget's cause, the workflow is told once, and one
// line names the claim, the launch's generation and both profiles. The fresh agent registers a
// session of its own, which the claim records, and is sent the task the relaunch owes behind the
// sentence that names the session it replaced.
func TestAClaudeCodeRelaunchOnAnotherRoleProfileStartsAFreshSession(t *testing.T) {
	for _, tc := range []profileCase{
		{relaunch: diesInATurn, last: "rebuilt", now: "legacy"},
		{relaunch: deliveredAfterARestart, last: "rebuilt", now: "legacy"},
		{relaunch: deliveredAfterARestart, last: "legacy", now: "rebuilt"},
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
			if c.Session != "" || c.SessionFile != "" || c.Abandoned.Session != session || c.Abandoned.SessionFile != sessionFile ||
				!strings.Contains(c.Abandoned.Why, "role profile changed") {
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
			if lost := r.wantLost(SessionLossProfileChanged); lost.claim.Abandoned.Session != session || !strings.Contains(lost.detail, "role profile changed") {
				t.Errorf("the workflow was told of the forget of %q (%s); want %s, left behind because the role profile changed", lost.claim.Abandoned.Session, lost.detail, session)
			}
			lines := r.records.of(forgetLine(SessionLossProfileChanged))
			if len(lines) != 1 {
				t.Fatalf("the relaunch logged %d forgets for a changed profile, want one", len(lines))
			}
			for key, want := range map[string]string{
				"claim": string(testToken), "generation": fmt.Sprint(spawned.Generation), "lastLaunchProfile": tc.last, "launchProfile": tc.now,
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

// A Claude Code claim relaunched on the profile its last launch ran resumes its recorded session,
// as before: a death's relaunch and the proof's relaunch after a restart, and a claim whose launch
// recorded no profile relaunched on legacy, which that launch ran.
func TestAClaudeCodeRelaunchOnTheSameRoleProfileResumesItsSession(t *testing.T) {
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

// An Oh My Pi claim relaunched on another role profile than its last launch ran resumes its
// recorded session all the same: Oh My Pi reads the system prompt file each launch names, so the
// resumed session runs the new profile's prompt.
func TestAnOhMyPiRelaunchOnAnotherRoleProfileStillResumesItsSession(t *testing.T) {
	for _, tc := range []profileCase{
		{relaunch: diesInATurn, last: "rebuilt", now: "legacy"},
		{relaunch: deliveredAfterARestart, last: "rebuilt", now: "legacy"},
		{relaunch: deliveredAfterARestart, last: "legacy", now: "rebuilt"},
	} {
		t.Run(tc.name(), func(t *testing.T) {
			r := newProfileRig(t, runtime.BackendOmp, tc.last)
			r.wantResumed(r.run(tc), tc)
		})
	}
}

// The last launch's profile is that of the claim's last launch that started a process
// (Machine.launchedProfile), never the profile a try's build last named: a try of the relaunch
// whose session hold the store did not answer starts nothing (errHoldUnanswered) after its build
// named the new profile on the claim, and its retry at the probe interval still finds the profile
// changed, so it spawns a fresh session rather than resume the one the other profile's launch ran.
func TestAClaudeCodeRelaunchAfterAnUnansweredHoldStillStartsAFreshSession(t *testing.T) {
	r := newProfileRig(t, runtime.BackendClaude, "rebuilt")
	deliveredAfterARestart.bring(r)
	r.profiles.set("legacy")
	r.restart()
	r.store.fail("HoldSessions", errors.New("connection refused"))
	from := len(r.rt.Calls())

	if err := r.handle(RequestResume{Claim: r.token, By: SuspendedByOperator}); !errors.Is(err, errHoldUnanswered) {
		t.Fatalf("the resume with the store not answering the hold = %v, want errHoldUnanswered", err)
	}
	if starts := r.starts(from); len(starts) != 0 {
		t.Fatalf("the try whose hold the store did not answer made %s; want no start", startsText(starts))
	}
	if got := r.claim().LaunchProfile; got != "legacy" {
		t.Fatalf("the try left the claim's launch profile %q, want legacy: the case is a try whose build named the new profile", got)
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
	r.wantLost(SessionLossProfileChanged)
}
