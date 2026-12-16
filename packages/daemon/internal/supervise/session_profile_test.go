package supervise

import (
	"context"
	"testing"

	"github.com/sjawhar/legion/daemon/internal/runtime"
)

// The transcript's profile lasts for the session, not just its current turn. It survives both a
// finished turn and a restart, and the same durable forget that clears the transcript clears it.
func TestASessionsProfileSurvivesATurnAndClearsWithItsForget(t *testing.T) {
	t.Parallel()
	r := newProfileRig(t, runtime.BackendClaude, "rebuilt")
	r.reach(StateIdle)
	for where, c := range map[string]Claim{"the machine": r.claim(), "the store": r.store.load(r.token)} {
		if c.SessionRun.Profile != "rebuilt" || !c.SessionRun.TurnFinished {
			t.Fatalf("after the finished turn %s holds session run %+v; want its rebuilt profile and a finished turn", where, c.SessionRun)
		}
	}
	r.must(RequestSuspend{Claim: r.token, By: SuspendedByOperator})
	r.restart()
	if c := r.claim(); c.SessionRun.Profile != "rebuilt" || c.Session != session || c.SessionFile != sessionFile {
		t.Fatalf("after restart the claim records session %q (%s) on profile %q; want the same rebuilt transcript", c.Session, c.SessionFile, c.SessionRun.Profile)
	}
	r.must(RequestForgetSession{Claim: r.token, Session: session, By: SuspendedByOperator})
	for where, c := range map[string]Claim{"the machine": r.claim(), "the store": r.store.load(r.token)} {
		if c.Session != "" || c.SessionFile != "" || c.SessionRun.Profile != "" {
			t.Errorf("after the forget %s records session %q (%s) on profile %q; want the transcript and its profile cleared together", where, c.Session, c.SessionFile, c.SessionRun.Profile)
		}
	}
}

// A session recorded before SessionRun carried its profile is pinned in writeTry's existing
// transaction, before Runtime.Resume can emit any launch row. It still resumes on its own profile.
func TestAnOlderClaudeCodeSessionPinsItsProfileBeforeResume(t *testing.T) {
	t.Parallel()
	r := newProfileRig(t, runtime.BackendClaude, "rebuilt")
	deliveredAfterARestart.bring(r)
	stored := r.store.load(r.token)
	stored.SessionRun.Profile = ""
	if err := r.store.PutClaim(r.ctx, stored); err != nil {
		t.Fatal(err)
	}
	r.restart()
	var atResume Claim
	r.rt.OnResume = func(context.Context) error {
		atResume = r.store.load(r.token)
		return nil
	}
	from := len(r.rt.Calls())
	r.must(RequestResume{Claim: r.token, By: SuspendedByOperator})
	starts := r.starts(from)
	if len(starts) != 1 || starts[0].Method != "Resume" || starts[0].Spec.ResumeSessionFile != sessionFile {
		t.Fatalf("the older same-profile session made %s; want its usual Resume", startsText(starts))
	}
	if atResume.Session != session || atResume.SessionFile != sessionFile || atResume.SessionRun.Profile != "rebuilt" {
		t.Fatalf("at Resume the store holds session %q (%s) on profile %q; want the transcript's rebuilt profile pinned before the runtime starts", atResume.Session, atResume.SessionFile, atResume.SessionRun.Profile)
	}
}

// A final from before restart can add an immutable row with no profile. That makes the public
// last-actual profile unknown, not legacy, and it says nothing new about the recorded transcript.
func TestAClaudeCodeSessionWithAnUnknownLatestLaunchUsesItsOwnProfile(t *testing.T) {
	t.Parallel()
	r := newProfileRig(t, runtime.BackendClaude, "rebuilt")
	r.reach(StateIdle)
	r.must(RequestSuspend{Claim: r.token, By: SuspendedByOperator})
	stored := r.store.load(r.token)
	// memStore represents claimSelect's latest launch-row result in this field. The real
	// KeepFinal insert and its unchanged transcript metadata are covered by the store test.
	stored.LaunchProfile = ""
	if err := r.store.PutClaim(r.ctx, stored); err != nil {
		t.Fatal(err)
	}
	r.profiles.set("legacy")
	r.restart()
	if c := r.claim(); c.LaunchProfile != "" || c.SessionRun.Profile != "rebuilt" || c.SessionFile != sessionFile {
		t.Fatalf("after the unknown launch row the claim holds public profile %q and transcript %q on %q; want an unknown public profile and the same rebuilt transcript", c.LaunchProfile, c.SessionFile, c.SessionRun.Profile)
	}
	from := len(r.rt.Calls())
	r.must(RequestResume{Claim: r.token, By: SuspendedByOperator})
	starts := r.starts(from)
	if len(starts) != 1 || starts[0].Method != "Spawn" || starts[0].Spec.ResumeSessionFile != "" || starts[0].Spec.RoleProfile() != "legacy" {
		t.Fatalf("the legacy relaunch after an unknown launch row made %s; want a fresh Spawn, never a Resume of the rebuilt transcript", startsText(starts))
	}
	if c := r.store.load(r.token); c.Session != "" || c.SessionFile != "" || c.SessionRun.Profile != "" || c.Abandoned.Session != session {
		t.Fatalf("the fresh launch records session %q (%s), transcript profile %q and abandoned %+v; want the old transcript durably forgotten", c.Session, c.SessionFile, c.SessionRun.Profile, c.Abandoned)
	}
	r.registerFresh()
	if c := r.store.load(r.token); c.Session != replacingSession || c.SessionRun.Profile != "legacy" {
		t.Fatalf("the new registration records session %q on transcript profile %q; want the fresh session on legacy", c.Session, c.SessionRun.Profile)
	}
}
