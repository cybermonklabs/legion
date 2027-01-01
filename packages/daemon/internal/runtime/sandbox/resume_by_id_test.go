package sandbox

import (
	"context"
	"errors"
	"slices"
	"strings"
	"testing"

	"github.com/sjawhar/legion/daemon/internal/claim"
	"github.com/sjawhar/legion/daemon/internal/runtime"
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

func resumesIn(argv []string) []string {
	var resumes []string
	for _, arg := range argv {
		if arg == "--resume" || strings.HasPrefix(arg, "--resume=") {
			resumes = append(resumes, arg)
		}
	}
	return resumes
}

func byIDSpec(t *testing.T) runtime.SpawnSpec {
	spec := workerSpec(t)
	spec.Generation, spec.BootToken, spec.ResumeSession = 2, "boot-tester-g2", resumeSessionID
	return spec
}

func TestAResumeByARecordedFileNamesTheClaimsSessionBesideIt(t *testing.T) {
	t.Parallel()
	const file = ompSessionsDir + "/--legion--/current.jsonl"
	g := newRig(t, nil)
	for _, id := range []string{resumeSessionID, ""} {
		start := launcherCommand(launchOf(t, g.r, resumeAt(workerSpec(t), file, id)), g.r)
		if start.ResumeFile != file || start.ResumeSessionID != id || start.ResumeSession != "" {
			t.Errorf("the start of a claim that records %s and the session %q names the file %q, its session %q and the session to look up %q; want the file and its session alone",
				file, id, start.ResumeFile, start.ResumeSessionID, start.ResumeSession)
		}
		if resumes := resumesIn(start.Argv); !slices.Equal(resumes, []string{"--resume=" + file}) || slices.ContainsFunc(start.Argv, func(arg string) bool { return strings.HasPrefix(arg, "--resumed-session") }) {
			t.Errorf("the command is %q; want --resume=%s and no --resumed-session, which a pod's older shim refuses", start.Argv, file)
		}
	}

	transcript := claudeTranscript(claim.RoleTester)
	start := launcherCommand(launchOf(t, g.r, resumeAt(claudeWorkerSpec(t), transcript, resumeSessionID)), g.r)
	if start.ResumeFile != transcript || start.ResumeSessionID != "" {
		t.Errorf("the start of a Claude Code claim names the file %q and the session %q beside it; want %s and no session, since its command holds the id of the transcript",
			start.ResumeFile, start.ResumeSessionID, transcript)
	}
}

func TestAResumeByIDNamesTheSessionToALauncherThatCanLookItUp(t *testing.T) {
	t.Parallel()
	t.Run("a session the launcher finds", func(t *testing.T) {
		g := newRig(t, nil, withResumesBySession())
		first := g.spawn(workerSpec(t))
		before := len(g.sent(workerToken))
		if _, err := g.r.Resume(g.ctx, &first, byIDSpec(t)); err != nil {
			t.Fatalf("Resume of session %s by its id: %v", resumeSessionID, err)
		}
		starts := startsSent(g, workerToken, before)
		if len(starts) != 1 {
			t.Fatalf("the Resume sent %d start commands, want one", len(starts))
		}
		start := starts[0]
		if start.Generation != 2 || start.ResumeSession != resumeSessionID || start.ResumeFile != "" {
			t.Errorf("the start command is generation %d resuming session %q and file %q, want generation 2 resuming session %s and no file",
				start.Generation, start.ResumeSession, start.ResumeFile, resumeSessionID)
		}
		if resumes := resumesIn(start.Argv); !slices.Equal(resumes, []string{"--resume=" + resumeSessionID}) {
			t.Errorf("the agent command resumes %q, want --resume=%s once", resumes, resumeSessionID)
		}
		wantHeldToItsSession(t, start)
		if err := start.Validate(); err != nil {
			t.Errorf("the launcher refuses the start command: %v", err)
		}
	})

	t.Run("a session the launcher's table does not hold", func(t *testing.T) {
		g := newRig(t, nil, withResumesBySession())
		first := g.spawn(workerSpec(t))
		refusing := g.scriptedStartLauncher(workerToken, 1, func(start shimwire.LauncherStart) *shimwire.LauncherStartResult {
			return &shimwire.LauncherStartResult{ID: start.ID, Error: "resume session " + start.ResumeSession + ": the session table holds no such session",
				Session: shimwire.SessionGone}
		})
		if _, err := g.r.Resume(g.ctx, &first, byIDSpec(t)); !errors.Is(err, runtime.ErrSessionFileMissing) {
			t.Errorf("Resume of session %s, which the launcher's table does not hold = %v, want runtime.ErrSessionFileMissing", resumeSessionID, err)
		}
		if start := refusing.start(t, 2); start.ResumeSession != resumeSessionID {
			t.Errorf("the start command resumes session %q, want %s", start.ResumeSession, resumeSessionID)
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
	if resume.Generation != fresh.Generation || resume.ResumeSession != resumeSessionID || fresh.ResumeSession != "" {
		t.Fatalf("want a saved-session resume and a fresh start for one generation, got generation %d and %d with sessions %q and %q",
			resume.Generation, fresh.Generation, resume.ResumeSession, fresh.ResumeSession)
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
		case start.ResumeSession != "":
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
	if resume.ID == start.ID || start.ResumeSession != "" || fresh.Sandbox == nil ||
		fresh.Sandbox.PodUID != original.Sandbox.PodUID || fresh.Sandbox.Generation != spec.Generation {
		t.Fatalf("fresh start lost its prepared pod or reused its saved session request: resume ID %q, fresh ID %q, fresh session %q, locator %+v",
			resume.ID, start.ID, start.ResumeSession, fresh.Sandbox)
	}
}

func TestAResumeByIDThroughALauncherWithoutTheLookupStartsOhMyPiWithTheSessionID(t *testing.T) {
	t.Parallel()
	g := newRig(t, nil)
	first := g.spawn(workerSpec(t))
	before := len(g.sent(workerToken))
	spec := byIDSpec(t)
	_, err := g.r.Resume(g.ctx, &first, spec)
	if !errors.Is(err, runtime.ErrSessionLookupUnavailable) {
		t.Fatalf("Resume of session %s by its id through a launcher that cannot look it up = %v, want runtime.ErrSessionLookupUnavailable",
			resumeSessionID, err)
	}
	for what, named := range map[string]string{
		"claim": string(workerToken), "Sandbox": "sandbox " + first.Sandbox.Name, "pod": first.Sandbox.PodUID,
	} {
		if !strings.Contains(strings.ToLower(err.Error()), named) {
			t.Errorf("the refusal %q does not name its %s, %s", err, what, named)
		}
	}
	if sent := g.sent(workerToken)[before:]; len(sent) != 0 {
		t.Fatalf("the refused Resume sent its launcher %#v, want nothing: no generation starts, and generation 1 runs on", sent)
	}

	spec.ResumeByAgent = true
	if _, err := g.r.Resume(g.ctx, &first, spec); err != nil {
		t.Fatalf("Resume of session %s by the agent's own lookup: %v", resumeSessionID, err)
	}
	starts := startsSent(g, workerToken, before)
	if len(starts) != 1 {
		t.Fatalf("the two Resumes sent %d start commands, want one", len(starts))
	}
	start := starts[0]
	if start.Generation != 2 || start.ResumeSession != "" || start.ResumeFile != "" {
		t.Errorf("the start command is generation %d resuming session %q and file %q, want generation 2 naming neither",
			start.Generation, start.ResumeSession, start.ResumeFile)
	}
	if resumes := resumesIn(start.Argv); !slices.Equal(resumes, []string{"--resume=" + resumeSessionID}) {
		t.Errorf("the agent command resumes %q, want --resume=%s once", resumes, resumeSessionID)
	}
	wantHeldToItsSession(t, start)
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

func TestSandboxPrepareRefusesAClaudeCodeResumeByID(t *testing.T) {
	t.Parallel()
	r, err := configure(goldenOptions())
	if err != nil {
		t.Fatal(err)
	}
	for name, byAgent := range map[string]bool{"by the launcher's lookup": false, "by the agent's own lookup": true} {
		t.Run(name, func(t *testing.T) {
			spec := claudeWorkerSpec(t)
			spec.Generation, spec.BootToken, spec.ResumeSession, spec.ResumeByAgent = 2, "boot-g2", claudeTranscriptID, byAgent
			if _, err := r.prepare(spec); err == nil {
				t.Errorf("prepare of a Claude Code claim resuming session %s by its id was not refused", claudeTranscriptID)
			}
		})
	}
}
