package supervise

// A Resume the runtime refuses with runtime.ErrResumeDirectoryUnknown — a kept pod on another
// image, made by an earlier release, that cannot show its Oh My Pi takes --resume-in-cwd — was
// never sent: the same try forgets the session and spawns a fresh agent in its place, charged
// nothing, with the cause SessionLossResumeDirectoryUnknown. That Spawn carries
// runtime.SpawnSpec.InPlaceOfResume, so the runtime installs the current plugin pair into the
// kept pod and the fresh agent registers on this daemon's contract: no stale-plugin relaunch,
// which would be another Resume the runtime refuses, follows it, and nothing is charged.

import (
	"context"
	"errors"
	"fmt"
	"testing"

	"github.com/sjawhar/legion/daemon/internal/claim"
	"github.com/sjawhar/legion/daemon/internal/runtime"
	"github.com/sjawhar/legion/daemon/internal/runtime/fake"
)

// keptOldPod stands the rig for a Kubernetes daemon that knows a plugin pair, launching into a kept
// pod that cannot show its Oh My Pi takes --resume-in-cwd. Such a daemon can relaunch a stale
// process onto its plugin (Deps.PluginRelaunchable: internal/daemon's prepare sets it where the
// runtime is tmux or a pair is known, and the spec builder gives the pair only where one is), so a
// registration on an older plugin is refused and relaunched (staleRegistration) rather than kept.
// Every Resume is recorded and answered runtime.ErrResumeDirectoryUnknown, having started nothing,
// as the Sandbox runtime's relaunch answers it (resumeDirectoryUnknown).
func keptOldPod(h *harness) {
	h.deps.PluginRelaunchable = true
	h.rt.OnResume = func(context.Context) error {
		return fmt.Errorf("launch %s: pod uid-pod-old runs image old, not the configured new, and records its maker's contract as \"300\", below 305: %w",
			testToken, runtime.ErrResumeDirectoryUnknown)
	}
}

// wantFreshInPlaceOfResume is what one refused resume comes to, from the runtime's call numbered
// from on: the Resume refused, then one Spawn in the same try that resumes nothing and carries
// InPlaceOfResume, built for a claim that knows its session was forgotten for that cause; the
// workflow told once of that cause; the session forgotten; and the claim's budgets as they were.
// resumed says whether the Resume named the recorded file or the id.
func (r *byIDRig) wantFreshInPlaceOfResume(from int, resumed func(fake.Call) bool, abandoned string, failures int) fake.Call {
	r.t.Helper()
	r.wantNoSpawnWhileRecorded()
	starts := r.starts(from)
	if len(starts) != 2 || !resumed(starts[0]) || starts[1].Method != "Spawn" {
		r.t.Fatalf("the launch made %s; want the refused Resume of the recorded session, then one Spawn", startsText(starts))
	}
	spawned := starts[1].Spec
	if spawned.ResumeSession != "" || spawned.ResumeSessionFile != "" || !spawned.InPlaceOfResume {
		r.t.Errorf("the fresh Spawn names session %q and file %q, InPlaceOfResume %t; want it to resume nothing and carry InPlaceOfResume, so the kept pod gets the current plugin pair",
			spawned.ResumeSession, spawned.ResumeSessionFile, spawned.InPlaceOfResume)
	}
	if built := r.specs.last(r.t); built.SessionLost != SessionLossResumeDirectoryUnknown {
		r.t.Errorf("the fresh Spawn's spec was built with SessionLost %q; want %q, which gives the agent the true sentence and the plugin pair", built.SessionLost, SessionLossResumeDirectoryUnknown)
	}
	r.wantLost(SessionLossResumeDirectoryUnknown)
	if c := r.claim(); c.Abandoned.Session != abandoned || c.Session != "" || c.SessionFile != "" {
		r.t.Errorf("the claim abandoned %q and records session %q and file %q; want %s abandoned and nothing recorded", c.Abandoned.Session, c.Session, c.SessionFile, abandoned)
	}
	r.wantBudgets(Budgets{LaunchFailures: failures})
	r.wantNoFailure()
	return starts[1]
}

// wantNoLoop is what follows the fresh agent's registration on the daemon's own contract: the
// registration is taken, no start of any kind follows it, nothing is charged, and a stale-plugin
// pass afterwards decides nothing.
func (r *byIDRig) wantNoLoop(failures int) {
	r.t.Helper()
	from := len(r.rt.Calls())
	r.connect()
	if err := r.registerAs(newSession, newSessionFile, r.m.deps.PluginContract); err != nil {
		r.t.Fatalf("the fresh agent's registration on the daemon's contract = %v; want it taken", err)
	}
	r.wantState(StateRegistered)
	if c := r.claim(); c.PluginRelaunchFor != 0 || c.Session != newSession {
		r.t.Errorf("the claim records session %q and PluginRelaunchFor %d after the current registration; want %s and none", c.Session, c.PluginRelaunchFor, newSession)
	}
	if err := r.handle(StalePlugin{Claim: r.token, Trigger: "sweep"}); err != nil {
		r.t.Fatalf("a stale-plugin pass after the current registration = %v; want nothing decided", err)
	}
	if starts := r.starts(from); len(starts) != 0 {
		r.t.Errorf("the current registration and the pass after it made %s; want no start: a stale relaunch here is a Resume the runtime refuses again", startsText(starts))
	}
	r.wantBudgets(Budgets{LaunchFailures: failures})
	if len(r.lost) != 1 {
		r.t.Errorf("the workflow was told of %s; want the one forget", lostText(r.lost))
	}
}

// resumedFile is whether call is a Resume of the harness's recorded session file.
func resumedFile(call fake.Call) bool {
	return call.Method == "Resume" && call.Spec.ResumeSessionFile == sessionFile && call.Spec.ResumeSession == ""
}

// The whole route, for a stale-plugin relaunch of a claim on another plugin contract that resumes
// its recorded file, for a claim that records a session and no file (a resume by the id), and for
// a new claim's fresh Spawn into an old pod, whose agent registers on the image's older plugin and
// is relaunched onto the current one: each refused Resume becomes one uncharged Spawn in place of
// it, which installs the current pair, and once that agent registers on the current contract no
// Resume, charge or further forget follows. A regression that dropped the pair from that Spawn
// would register the fresh agent stale, and the stale relaunch's refused Resume would loop, each
// pass charged, until the claim failed.
func TestAResumeRefusedForAnUnknownResumeDirectoryStartsOneFreshAgentAndNoLoop(t *testing.T) {
	t.Parallel()
	t.Run("a stale-plugin relaunch of a claim that records a file", func(t *testing.T) {
		r := newByIDRig(t, queuedClaim(), func(h *harness) { h.deps.PluginRelaunchable = true })
		r.reach(StateIdle)
		// An automatic stale-plugin relaunch replaces an idle process only after its report says no work runs.
		r.reportActivity()
		r.m.deps.PluginContract++ // the daemon now speaks a later contract than the claim's plugin
		keptOldPod(r.harness)
		from := len(r.rt.Calls())

		r.must(StalePlugin{Claim: r.token, Trigger: "sweep"})

		r.wantFreshInPlaceOfResume(from, resumedFile, session, 0)
		r.wantNoLoop(0)
	})

	t.Run("a claim that records a session and no file", func(t *testing.T) {
		const seeded = 2 // one below the harness's limit of three, so a charge would fail the claim
		r := newByIDRig(t, byIDQueued(seeded), keptOldPod)
		from := len(r.rt.Calls())

		r.must(RequestSpawn{Claim: r.token})

		r.wantFreshInPlaceOfResume(from, resumedByID, idSession, seeded)
		r.wantNoLoop(seeded)
	})

	// The fresh agent of a new claim loads the old image's plugin and registers on its older
	// contract. The registration is recorded, refused, and relaunched at once, uncharged
	// (staleRegistration), and that relaunch's Resume of the just-registered session is the one
	// the runtime refuses.
	t.Run("a new claim's fresh Spawn into an old pod", func(t *testing.T) {
		r := newByIDRig(t, queuedClaim(), keptOldPod)
		r.launch()
		r.connect()
		from := len(r.rt.Calls())

		err := r.registerAs(session, sessionFile, r.olderContract())

		var refusal claim.Refusal
		if !errors.As(err, &refusal) || refusal != claim.StalePluginContract(r.olderContract(), r.deps.PluginContract) {
			t.Fatalf("the registration on the image's older plugin = %v; want the stale-plugin refusal of its relaunch", err)
		}
		r.wantFreshInPlaceOfResume(from, resumedFile, session, 0)
		r.wantNoLoop(0)
	})
}
