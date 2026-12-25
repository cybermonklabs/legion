package sandbox

import (
	"context"
	"errors"
	"testing"

	"github.com/sjawhar/legion/daemon/internal/runtime"
	"github.com/sjawhar/legion/daemon/internal/shimwire"
)

type admitSeen struct {
	calls     int
	connected bool
	sent      int
}

func (g *rig) admitting(spec *runtime.SpawnSpec, seen *admitSeen, answer error) {
	spec.Admit = func(context.Context) error {
		seen.calls++
		if pod := g.pod(SandboxName(spec.Claim)); pod != nil {
			_, seen.connected = g.r.launchers.state(spec.Claim, string(pod.UID))
		}
		seen.sent = len(startsSent(g, spec.Claim, 0))
		return answer
	}
}

// A launch reads its admission once, after its pod is made and its role launcher is connected,
// and before the launcher is sent the start: a refused admission sends no start, answers the
// refusal, and suspends the Sandbox the launch made; an admitted one starts the role.
func TestALaunchAsksItsAdmissionRightBeforeTheLauncherIsSentTheStart(t *testing.T) {
	t.Parallel()
	t.Run("refused on a pod the launch made", func(t *testing.T) {
		t.Parallel()
		refusal := errors.New("the claim moved since its try was written")
		g := newRig(t, nil)
		g.launcher(workerToken)
		spec := workerSpec(t)
		var seen admitSeen
		g.admitting(&spec, &seen, refusal)
		if _, err := g.r.Spawn(g.ctx, spec); !errors.Is(err, refusal) {
			t.Fatalf("the spawn whose admission refused answered %v, want the refusal", err)
		}
		if seen.calls != 1 || !seen.connected {
			t.Errorf("the admission ran %d times, with the role launcher connected %t; want once, after it connected", seen.calls, seen.connected)
		}
		if starts := startsSent(g, workerToken, 0); len(starts) != 0 {
			t.Errorf("the refused spawn sent %d start commands, want none", len(starts))
		}
		if s := g.sandbox(SandboxName(workerToken)); s == nil || s.mode() != modeSuspended {
			t.Errorf("after the refused spawn the Sandbox is %+v, want it Suspended", s)
		}
	})

	t.Run("refused on a live pod the launch keeps", func(t *testing.T) {
		t.Parallel()
		refusal := errors.New("the issue left the workflow")
		g := newRig(t, nil)
		first := g.spawn(workerSpec(t))
		before := len(g.sent(workerToken))
		spec := nextGeneration(workerSpec(t), 2)
		spec.ResumeSessionFile = resumeSession
		var seen admitSeen
		g.admitting(&spec, &seen, refusal)
		if _, err := g.r.Resume(g.ctx, &first, spec); !errors.Is(err, refusal) {
			t.Fatalf("the resume whose admission refused answered %v, want the refusal", err)
		}
		if seen.calls != 1 {
			t.Errorf("the admission ran %d times, want once", seen.calls)
		}
		if starts := startsSent(g, workerToken, before); len(starts) != 0 {
			t.Errorf("the refused resume sent %d start commands, want none", len(starts))
		}
		if s := g.sandbox(first.Sandbox.Name); s == nil || s.mode() == modeSuspended {
			t.Errorf("after the refused resume on the kept pod the Sandbox is %+v, want it running", s)
		}
		if pod := g.pod(first.Sandbox.Name); pod == nil || string(pod.UID) != first.Sandbox.PodUID {
			t.Errorf("after the refused resume on the kept pod its pod is %v, want %s", pod, first.Sandbox.PodUID)
		}
	})

	t.Run("admitted", func(t *testing.T) {
		t.Parallel()
		g := newRig(t, nil)
		g.launcher(workerToken)
		spec := workerSpec(t)
		var seen admitSeen
		g.admitting(&spec, &seen, nil)
		if _, err := g.r.Spawn(g.ctx, spec); err != nil {
			t.Fatalf("the spawn whose admission answered nil: %v", err)
		}
		if seen.calls != 1 || !seen.connected || seen.sent != 0 {
			t.Errorf("the admission ran %d times, with the launcher connected %t and %d starts sent before it; want once, connected, before any start",
				seen.calls, seen.connected, seen.sent)
		}
		if starts := startsSent(g, workerToken, 0); len(starts) != 1 {
			t.Errorf("the admitted spawn sent %d start commands, want one", len(starts))
		}
	})
}

// A resume by id through a launcher that cannot look a session up refuses before its admission
// is read, and a session the launcher answers gone is answered after it: the supervisor's fallback
// from the one reads no claim, and its fallback from the other reuses the admission it was given.
func TestAResumeRefusedForItsSessionReadsItsAdmissionOnlyOnceTheStartIsSent(t *testing.T) {
	t.Parallel()
	t.Run("a launcher without the lookup by id", func(t *testing.T) {
		t.Parallel()
		g := newRig(t, nil)
		first := g.spawn(workerSpec(t))
		spec := byIDSpec(t)
		var seen admitSeen
		g.admitting(&spec, &seen, nil)
		if _, err := g.r.Resume(g.ctx, &first, spec); !errors.Is(err, runtime.ErrSessionLookupUnavailable) {
			t.Fatalf("the resume by id through a launcher without the lookup answered %v, want runtime.ErrSessionLookupUnavailable", err)
		}
		if seen.calls != 0 {
			t.Errorf("the admission ran %d times, want none: the refusal comes before it", seen.calls)
		}
	})

	t.Run("a session the launcher answers gone", func(t *testing.T) {
		t.Parallel()
		g := newRig(t, nil, withResumesBySession())
		first := g.spawn(workerSpec(t))
		g.scriptedStartLauncher(workerToken, 1, func(start shimwire.LauncherStart) *shimwire.LauncherStartResult {
			return &shimwire.LauncherStartResult{ID: start.ID, Error: "resume session " + start.ResumeSession + ": the session table holds no such session",
				Session: shimwire.SessionGone}
		})
		spec := byIDSpec(t)
		var seen admitSeen
		g.admitting(&spec, &seen, nil)
		if _, err := g.r.Resume(g.ctx, &first, spec); !errors.Is(err, runtime.ErrSessionFileMissing) {
			t.Fatalf("the resume of a session the launcher answers gone answered %v, want runtime.ErrSessionFileMissing", err)
		}
		if seen.calls != 1 {
			t.Errorf("the admission ran %d times, want once, before the start the launcher refused", seen.calls)
		}
	})
}
