package sandbox

import (
	"context"
	"errors"
	"slices"
	"strings"
	"testing"

	"github.com/cybermonklabs/legion/packages/daemon/internal/claim"
	"github.com/cybermonklabs/legion/packages/daemon/internal/claudelaunch"
	"github.com/cybermonklabs/legion/packages/daemon/internal/runtime"
	"github.com/cybermonklabs/legion/packages/daemon/internal/runtime/rolestart"
	"github.com/cybermonklabs/legion/packages/daemon/internal/shimwire"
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
	start := launcherCommand(launchOf(t, g.r, resumeAt(claudeWorkerSpec(t), transcript, claudeTranscriptID)), g.r)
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

func TestSandboxPrepareRefusesAClaudeCodeResumeByTheAgentsOwnLookup(t *testing.T) {
	t.Parallel()
	r, err := configure(goldenOptions())
	if err != nil {
		t.Fatal(err)
	}
	spec := claudeWorkerSpec(t)
	spec.Generation, spec.BootToken, spec.ResumeSession, spec.ResumeByAgent = 2, "boot-g2", claudeTranscriptID, true
	if _, err := r.prepare(spec); err == nil {
		t.Errorf("prepare of a Claude Code claim that asks its agent to look session %s up by its id was not refused", claudeTranscriptID)
	}
}

func claudeByIDSpec(t *testing.T) runtime.SpawnSpec {
	spec := claudeWorkerSpec(t)
	spec.Generation, spec.BootToken, spec.ResumeSession = 2, "boot-tester-g2", claudeTranscriptID
	return spec
}

func TestAClaudeCodeResumeByIDNamesTheTranscriptOfItsWorkspace(t *testing.T) {
	t.Parallel()
	g := newRig(t, nil)
	transcript := claudeConfigOf(t, workerToken) + "/projects/-legion-workspaces-sjawhar-legion-smoke-legion-208/" + claudeTranscriptID + ".jsonl"
	start := launcherCommand(launchOf(t, g.r, claudeByIDSpec(t)), g.r)
	if start.ResumeFile != transcript || start.ResumeSession != "" || start.ResumeSessionID != "" {
		t.Errorf("the start of a Claude Code claim that records session %s alone names the file %q, the session %q to look up and %q beside the file; want %s alone",
			claudeTranscriptID, start.ResumeFile, start.ResumeSession, start.ResumeSessionID, transcript)
	}
	if at := slices.Index(start.Argv, "--resume"); at < 0 || at+1 == len(start.Argv) || start.Argv[at+1] != claudeTranscriptID || slices.Contains(start.Argv, "--session-id") {
		t.Errorf("the command is %q; want --resume %s and no --session-id", start.Argv, claudeTranscriptID)
	}
	if session := shimwire.EnvValue(start.Env, claudelaunch.SessionVariable); session != claudeTranscriptID {
		t.Errorf("the start names the Claude Code session %q, want %s", session, claudeTranscriptID)
	}
	if err := start.Validate(); err != nil {
		t.Errorf("the launcher refuses the start command: %v", err)
	}
}

func TestAClaudeCodeResumeByIDGoesToALauncherThatCannotLookASessionUp(t *testing.T) {
	t.Parallel()
	t.Run("a transcript the launcher finds", func(t *testing.T) {
		t.Parallel()
		g := newRig(t, nil)
		first := g.spawn(claudeWorkerSpec(t))
		before := len(g.sent(workerToken))
		if _, err := g.r.Resume(g.ctx, &first, claudeByIDSpec(t)); err != nil {
			t.Fatalf("Resume of Claude Code session %s by its id through a launcher without the lookup = %v, want it started", claudeTranscriptID, err)
		}
		starts := startsSent(g, workerToken, before)
		if want := claudeTranscriptPath(t); len(starts) != 1 || starts[0].ResumeFile != want || starts[0].ResumeSession != "" {
			t.Fatalf("the Resume sent the starts %#v, want one that resumes %s alone", starts, want)
		}
	})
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
				return &shimwire.LauncherStartResult{ID: start.ID, Error: "resume session " + start.ResumeFile + ": " + tc.refusal.Error(), Session: tc.refusal}
			})
			if _, err := g.r.Resume(g.ctx, &first, claudeByIDSpec(t)); !errors.Is(err, tc.want) {
				t.Fatalf("Resume of Claude Code session %s whose launcher answered %q = %v, want %v", claudeTranscriptID, tc.refusal, err, tc.want)
			}
			if start, want := launcher.start(t, 2), claudeTranscriptPath(t); start.ResumeFile != want || start.ResumeSession != "" {
				t.Errorf("the start resumes the file %q and the session %q, want the file %s alone", start.ResumeFile, start.ResumeSession, want)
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

func claudeTranscriptPath(t *testing.T) string {
	t.Helper()
	return claudelaunch.TranscriptPath(claudeConfigOf(t, workerToken), "/legion/workspaces/sjawhar/legion-smoke/legion-208", claudeTranscriptID)
}

func TestAClaudeCodeRoleThatRanUnderTheLauncherStartsTheOldWayInItsPodAndKeepsItsConversation(t *testing.T) {
	t.Parallel()
	g := newRig(t, nil, func(g *rig, _ *Options) { g.agentPrograms = []string{shimwire.AgentProgramClaudeCode} })
	g.r.launchers.AgentRuns = orderedTaskAgentRuns{}
	first := g.spawn(agentOrderSpec(t))
	spec := nextGeneration(childSpec(t), 2)
	spec.Backend, spec.ResumeSession = runtime.BackendClaude, claudeTranscriptID
	before := len(g.sent(childToken))
	next, err := g.r.Resume(g.ctx, &first, spec)
	if err != nil {
		t.Fatalf("the old way's start of the conversation %s that the launcher ran = %v", claudeTranscriptID, err)
	}
	if next.Sandbox == nil || next.Sandbox.PodUID != first.Sandbox.PodUID {
		t.Errorf("the old way's start runs in %+v, want the pod %s of the launcher's run", next.Sandbox, first.Sandbox.PodUID)
	}
	want := claudelaunch.TranscriptPath(claudeConfigOf(t, childToken), "/legion/workspaces/sjawhar/legion-smoke/legion-209", claudeTranscriptID)
	starts := startsSent(g, childToken, before)
	if len(starts) != 1 || starts[0].Agent != nil || starts[0].ResumeFile != want || starts[0].ResumeSession != "" {
		t.Fatalf("the old way's start sent the starts %#v, want one with no agent order that resumes %s alone", starts, want)
	}
	if at := slices.Index(starts[0].Argv, "--resume"); at < 0 || at+1 == len(starts[0].Argv) || starts[0].Argv[at+1] != claudeTranscriptID {
		t.Errorf("the command is %q; want --resume %s", starts[0].Argv, claudeTranscriptID)
	}
}
