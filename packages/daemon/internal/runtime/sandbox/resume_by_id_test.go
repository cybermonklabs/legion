package sandbox

import (
	"context"
	"errors"
	"slices"
	"testing"

	"github.com/sjawhar/legion/daemon/internal/claim"
	"github.com/sjawhar/legion/daemon/internal/claudelaunch"
	"github.com/sjawhar/legion/daemon/internal/runtime"
	"github.com/sjawhar/legion/daemon/internal/runtime/rolestart"
	"github.com/sjawhar/legion/daemon/internal/shimwire"
)

const resumeSessionID = "01a1f5de-4835-7667-b005-e99e3e17edd3"

func startsSent(g *rig, token claim.Token, from int) []shimwire.LauncherStart {
	var starts []shimwire.LauncherStart
	for _, frame := range g.sent(token)[from:] {
		if start, ok := frame.(shimwire.LauncherStart); ok {
			starts = append(starts, start)
		}
	}
	return starts
}

func byIDSpec(t *testing.T) runtime.SpawnSpec {
	spec := workerSpec(t)
	spec.Generation, spec.BootToken, spec.ResumeSession = 2, "boot-tester-g2", resumeSessionID
	return spec
}

func TestAResumeByARecordedFileGoesOnWithTheSessionOfTheClaim(t *testing.T) {
	t.Parallel()
	g := newRig(t, nil)
	for id, want := range map[string]string{resumeSessionID: resumeSessionID, "": sessionOf(resumeSession)} {
		start := launcherCommand(launchOf(t, g.r, resumeAt(workerSpec(t), resumeSession, id)), g.r)
		if want == "" || start.Agent.Conversation != want {
			t.Errorf("the start of a claim that records %s and the session %q goes on with %q, want %q", resumeSession, id, start.Agent.Conversation, want)
		}
	}

	transcript := claudeTranscript(claim.RoleTester)
	start := launcherCommand(launchOf(t, g.r, resumeAt(claudeWorkerSpec(t), transcript, claudeTranscriptID)), g.r)
	if start.Agent.Conversation != claudeTranscriptID {
		t.Errorf("the start of a Claude Code claim goes on with %q, want the session %s of %s", start.Agent.Conversation, claudeTranscriptID, transcript)
	}
}

func TestAResumeByIDGoesOnWithTheSessionThroughEachLauncher(t *testing.T) {
	t.Parallel()
	for _, tc := range []struct {
		name    string
		options []rigOption
		byAgent bool
	}{
		{"a launcher that looks a session up by its id", []rigOption{withResumesBySession()}, false},
		{"a launcher that does not", nil, false},
		{"the agent's own lookup", nil, true},
	} {
		t.Run(tc.name, func(t *testing.T) {
			g := newRig(t, nil, tc.options...)
			first := g.spawn(workerSpec(t))
			before := len(g.sent(workerToken))
			spec := byIDSpec(t)
			spec.ResumeByAgent = tc.byAgent
			if _, err := g.r.Resume(g.ctx, &first, spec); err != nil {
				t.Fatalf("Resume of session %s by its id: %v", resumeSessionID, err)
			}
			starts := startsSent(g, workerToken, before)
			if len(starts) != 1 {
				t.Fatalf("the Resume sent %d start commands, want one", len(starts))
			}
			if start := starts[0]; start.Generation != 2 || start.Agent.Conversation != resumeSessionID {
				t.Errorf("the start command is generation %d going on with %q, want generation 2 and session %s",
					start.Generation, start.Agent.Conversation, resumeSessionID)
			}
			wantHeldToItsSession(t, starts[0])
			if err := starts[0].Validate(); err != nil {
				t.Errorf("the launcher refuses the start command: %v", err)
			}
		})
	}

	t.Run("a session the launcher does not find", func(t *testing.T) {
		g := newRig(t, nil, withResumesBySession())
		first := g.spawn(workerSpec(t))
		g.scriptedStartLauncher(workerToken, 1, func(start shimwire.LauncherStart) *shimwire.LauncherStartResult {
			return &shimwire.LauncherStartResult{ID: start.ID, Error: "resume session " + start.Agent.Conversation + ": the session table holds no such session",
				Session: shimwire.SessionGone}
		})
		if _, err := g.r.Resume(g.ctx, &first, byIDSpec(t)); !errors.Is(err, runtime.ErrSessionFileMissing) {
			t.Errorf("Resume of session %s, which the launcher's table does not hold = %v, want runtime.ErrSessionFileMissing", resumeSessionID, err)
		}
	})
}

func TestNativeTaskResumeAndFreshStartHaveDistinctLauncherRequestIDs(t *testing.T) {
	t.Parallel()
	g := newRig(t, nil)
	spec := byIDSpec(t)
	spec.PrepareTaskPodStart = func(context.Context, runtime.Locator) error { return nil }
	resume := launcherCommand(launchOf(t, g.r, spec), g.r)
	spec.ResumeSession = ""
	fresh := launcherCommand(launchOf(t, g.r, spec), g.r)
	if resume.Generation != fresh.Generation || resume.Agent.Conversation != resumeSessionID || fresh.Agent.Conversation != "" {
		t.Fatalf("want a saved-session resume and a fresh start for one generation, got generation %d and %d with sessions %q and %q",
			resume.Generation, fresh.Generation, resume.Agent.Conversation, fresh.Agent.Conversation)
	}
	if resume.ID == fresh.ID {
		t.Fatalf("the native resume and fresh start reuse launcher request %q with different payloads", resume.ID)
	}
}

func TestNativeTaskCanStartFreshAfterTheLauncherRefusesItsSavedSession(t *testing.T) {
	t.Parallel()
	g := newRig(t, nil, withResumesBySession())
	original := g.spawn(workerSpec(t))
	refused := ""
	launcher := g.scriptedStartLauncher(workerToken, 1, func(start shimwire.LauncherStart) *shimwire.LauncherStartResult {
		result := &shimwire.LauncherStartResult{ID: start.ID}
		switch {
		case start.Agent.Conversation != "":
			refused = start.ID
			result.Session = shimwire.SessionGone
			result.Disposition = shimwire.StartNotStarted
			result.Error = "the session table holds no such session"
		case start.ID == refused:
			result.Error = "launcher_start reused an id with a different payload"
		default:
			result.OK, result.RunningGeneration = true, start.Generation
		}
		return result
	})
	spec := byIDSpec(t)
	spec.PrepareTaskPodStart = func(context.Context, runtime.Locator) error { return nil }
	if _, err := g.r.Resume(g.ctx, &original, spec); !errors.Is(err, runtime.ErrSessionFileMissing) {
		t.Fatalf("resume without the original session: %v", err)
	}
	resume := launcher.start(t, spec.Generation)
	spec.ResumeSession = ""
	fresh, err := g.r.Spawn(g.ctx, spec)
	if err != nil {
		t.Fatalf("fresh start after the launcher refused the saved session: %v", err)
	}
	start := launcher.start(t, spec.Generation)
	if resume.ID == start.ID || start.Agent.Conversation != "" || fresh.Sandbox == nil ||
		fresh.Sandbox.PodUID != original.Sandbox.PodUID || fresh.Sandbox.Generation != spec.Generation {
		t.Fatalf("fresh start lost its prepared pod or reused its saved session request: resume ID %q, fresh ID %q, fresh session %q, locator %+v",
			resume.ID, start.ID, start.Agent.Conversation, fresh.Sandbox)
	}
}

func wantHeldToItsSession(t *testing.T, start shimwire.LauncherStart) {
	t.Helper()
	if held := runtime.SessionExclusiveVariable + "=" + runtime.SessionExclusiveValue; !slices.Contains(start.Env, held) {
		t.Errorf("the start command's environment holds no %s; a resume of a recorded session by its id is held to it", held)
	}
}

func TestSandboxSpawnRefusesAResumeSession(t *testing.T) {
	t.Parallel()
	spawn := func(g *rig, _ runtime.Locator, spec runtime.SpawnSpec) error {
		_, err := g.r.Spawn(g.ctx, spec)
		return err
	}
	resume := func(g *rig, prev runtime.Locator, spec runtime.SpawnSpec) error {
		_, err := g.r.Resume(g.ctx, &prev, spec)
		return err
	}
	for name, tc := range map[string]struct {
		change func(*runtime.SpawnSpec)
		launch func(*rig, runtime.Locator, runtime.SpawnSpec) error
	}{
		"Spawn naming a session by its id":            {func(s *runtime.SpawnSpec) { s.ResumeSession = resumeSessionID }, spawn},
		"Spawn asking the agent to resolve a session": {func(s *runtime.SpawnSpec) { s.ResumeByAgent = true }, spawn},
		"Resume asking the agent to resolve an id it does not name": {
			func(s *runtime.SpawnSpec) { s.ResumeSessionFile, s.ResumeByAgent = resumeSession, true }, resume,
		},
		"Resume naming both a file and an id": {
			func(s *runtime.SpawnSpec) { s.ResumeSessionFile, s.ResumeSession = resumeSession, resumeSessionID }, resume,
		},
	} {
		t.Run(name, func(t *testing.T) {
			g := newRig(t, nil)
			first := g.spawn(workerSpec(t))
			spec := workerSpec(t)
			spec.Generation, spec.BootToken = 2, "boot-tester-g2"
			tc.change(&spec)
			before := len(g.sent(workerToken))
			g.clearActions()
			if err := tc.launch(g, first, spec); err == nil {
				t.Fatalf("the %s was not refused: it started generation 2", name)
			}
			if requests := g.requests(); len(requests) != 0 {
				t.Errorf("the refused launch made the requests %v, want none", requests)
			}
			if sent := g.sent(workerToken)[before:]; len(sent) != 0 {
				t.Errorf("the refused launch sent its launcher %#v, want nothing", sent)
			}
			if recorded, found := g.r.recorded(workerToken); !found || recorded.Incarnation != first.Incarnation {
				t.Errorf("after the refusal the runtime records %q (found %t), want generation 1's %s", recorded.Incarnation, found, first.Incarnation)
			}
		})
	}
}

func TestAClaudeCodeResumeByTheAgentsOwnLookupGoesOnWithTheSession(t *testing.T) {
	t.Parallel()
	r, err := configure(goldenOptions())
	if err != nil {
		t.Fatal(err)
	}
	spec := claudeWorkerSpec(t)
	spec.Generation, spec.BootToken, spec.ResumeSession, spec.ResumeByAgent = 2, "boot-g2", claudeTranscriptID, true
	if order := launcherCommand(launchOf(t, r, spec), r).Agent; order.Conversation != claudeTranscriptID {
		t.Errorf("the order of a Claude Code claim that asks its agent to look session %s up by its id goes on with %q", claudeTranscriptID, order.Conversation)
	}
}

func claudeByIDSpec(t *testing.T) runtime.SpawnSpec {
	spec := claudeWorkerSpec(t)
	spec.Generation, spec.BootToken, spec.ResumeSession = 2, "boot-tester-g2", claudeTranscriptID
	return spec
}

func TestAClaudeCodeResumeByIDGoesOnWithTheSession(t *testing.T) {
	t.Parallel()
	g := newRig(t, nil)
	start := launcherCommand(launchOf(t, g.r, claudeByIDSpec(t)), g.r)
	if start.Agent.Conversation != claudeTranscriptID {
		t.Errorf("the start of a Claude Code claim that records session %s alone goes on with %q", claudeTranscriptID, start.Agent.Conversation)
	}
	if session := shimwire.EnvValue(start.Env, claudelaunch.SessionVariable); session != claudeTranscriptID {
		t.Errorf("the start names the Claude Code session %q, want %s", session, claudeTranscriptID)
	}
	if err := start.Validate(); err != nil {
		t.Errorf("the launcher refuses the start command: %v", err)
	}
}

func TestAClaudeCodeResumeByIDTellsWhyTheLauncherDidNotStartIt(t *testing.T) {
	t.Parallel()
	for _, tc := range []struct {
		name    string
		refusal shimwire.SessionRefusal
		want    error
	}{
		{"a transcript in no store", shimwire.SessionGone, runtime.ErrSessionFileMissing},
		{"a store that cannot be asked", shimwire.SessionStoreUnreachable, runtime.ErrSessionStore},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			g := newRig(t, nil)
			first := g.spawn(claudeWorkerSpec(t))
			launcher := g.scriptedStartLauncher(workerToken, 1, func(start shimwire.LauncherStart) *shimwire.LauncherStartResult {
				return &shimwire.LauncherStartResult{ID: start.ID, Error: "resume session " + start.Agent.Conversation + ": " + tc.refusal.Error(), Session: tc.refusal}
			})
			if _, err := g.r.Resume(g.ctx, &first, claudeByIDSpec(t)); !errors.Is(err, tc.want) {
				t.Fatalf("Resume of Claude Code session %s whose launcher answered %q = %v, want %v", claudeTranscriptID, tc.refusal, err, tc.want)
			}
			if start := launcher.start(t, 2); start.Agent.Conversation != claudeTranscriptID {
				t.Errorf("the start goes on with %q, want %s", start.Agent.Conversation, claudeTranscriptID)
			}
		})
	}
}

func claudeConfigOf(t *testing.T, token claim.Token) string {
	t.Helper()
	slot, ok := token.Slot()
	if !ok {
		t.Fatalf("the claim %s names no role slot", token)
	}
	return rolestart.ClaudeConfigDir(slot)
}
