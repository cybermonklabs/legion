package daemon

import (
	"testing"
	"time"

	"github.com/sjawhar/legion/daemon/internal/claim"
	"github.com/sjawhar/legion/daemon/internal/runtime"
)

// On any other day a start of a role the deployment defined after the issue's pod was built, which
// waits on that pod (the outbox's roleWaitsForItsPod), opens the pod's update round at the next
// walk, and so does a claim whose pod the runtime reads as built without its role
// (TestAStartThatWaitsOnThePodOpensARoundAtOnce). While the project release holds the daemon, the
// pod-update scheduler's walk opens no round (walkPodUpdates), so neither opens one: a round would
// ask the pod's roles again and replace a pod the release asks and deletes itself. The walk after
// the mark is clear opens it.
//
// The negative control is the walk without its read of the mark: it opens the round while the
// release holds.
func TestAReleasedDaemonOpensNoRoundForAClaimThatWaitsOnItsPod(t *testing.T) {
	t.Parallel()
	for _, tc := range []struct {
		name  string
		drift func(*podUpdateRig)
	}{
		{name: "a start that waits on the pod", drift: func(r *podUpdateRig) { r.startWaits(checkerRole, checkerWaits, true) }},
		{name: "a claim of a role the pod lacks", drift: func(r *podUpdateRig) {
			r.driftsBy(runtime.DriftReason{Kind: runtime.DriftRoles, Text: "roles implementer, tester, without checker"})
		}},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			rig := podBuiltBeforeChecker(t, readyWorker(claim.RoleImplementer), readyWorker(claim.RoleTester))
			release := releasedMark(t)
			rig.s.plan.release = release
			tc.drift(rig)
			walk := func() {
				rig.tick()
				for role := range rig.tokens {
					rig.awaitPosted(role)
				}
			}
			for i := range 3 {
				if i > 0 {
					rig.clock.advance(time.Minute)
				}
				walk()
			}
			rig.wantNoRound("three walks while the project release holds, " + tc.name)

			release.unmark()
			walk()
			for _, role := range []claim.Role{claim.RoleImplementer, claim.RoleTester} {
				rig.awaitRound(role, podUpdateRound)
			}
		})
	}
}

// The project release holds a round as a fixed hold does: while its mark holds, the scheduler
// decides nothing of a round whose bound has passed, and once the mark clears, the first walk
// decides it at the bound the round always had, with no new grace period and no bound moved by the
// time the mark held, well within two minutes of the clear. Here the round is open over the
// implementer's pod, the implementer has not answered, and the bound passes while the mark holds.
//
// The negative controls: the walk without its read of the mark decides the round while the release
// holds; a walk that moves the bound by the time the mark held, as a pause's hold moves it, decides
// at the first walk after the clear against a later bound than the round's.
func TestAReleasedDaemonDecidesARoundAtItsBoundOnceTheMarkClears(t *testing.T) {
	t.Parallel()
	rig := newPodUpdateRig(t, onRecord(readyWorker(claim.RoleImplementer)))
	rig.settleAll()
	release := releasedMark(t)
	rig.s.plan.release = release
	const decided = "supervise: pod update replacement decided"

	for _, past := range []time.Duration{30 * time.Second, time.Minute} {
		rig.clockAt(podUpdateBound.Add(past))
		rig.tick()
	}
	if lines := loggedLines(t, rig.logs.String(), decided); len(lines) != 0 || len(rig.replacements()) != 0 {
		t.Fatalf("the walk decided %+v and replaced %+v while the project release holds, want neither", lines, rig.replacements())
	}

	release.unmark()
	cleared := rig.clock.Now()
	rig.clockAt(cleared.Add(30 * time.Second))
	rig.tick()
	lines := loggedLines(t, rig.logs.String(), decided)
	if len(lines) != 1 {
		t.Fatalf("the first walk after the mark cleared logged %d decision(s), want one", len(lines))
	}
	if lines[0]["effectiveBound"] != podUpdateBound.Format(time.RFC3339Nano) {
		t.Errorf("the decision names the bound %v, want the round's own %s: the release's hold moves no bound", lines[0]["effectiveBound"], podUpdateBound.Format(time.RFC3339Nano))
	}
	at, err := time.Parse(time.RFC3339Nano, lines[0]["decidedAt"].(string))
	if err != nil || at.After(cleared.Add(2*time.Minute)) {
		t.Errorf("the round was decided at %v (%v), want within two minutes of the clear at %s", lines[0]["decidedAt"], err, cleared)
	}
	if replaced := rig.replacements(); len(replaced) != 1 {
		t.Errorf("the decision replaced %+v, want the round's pod once", replaced)
	}
}
