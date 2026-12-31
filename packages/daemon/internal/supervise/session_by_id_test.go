package supervise

import (
	"context"
	"errors"
	"fmt"
	"path/filepath"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/sjawhar/legion/daemon/internal/claim"
	"github.com/sjawhar/legion/daemon/internal/runtime"
	"github.com/sjawhar/legion/daemon/internal/runtime/fake"
)

const (
	idSession        = "01a1f5de-4835-7667-b005-e99e3e17edd3"
	idSessionFile    = "/home/legion/.omp/profiles/legion/agent/sessions/--legion-workspaces-cybermonklabs-legion-infra-4108--/2026-11-19T22-12-27-829Z_01a1f5de-4835-7667-b005-e99e3e17edd3.jsonl"
	otherSession     = "019a9f3e-2c41-7b5d-8e60-4f1a2b3c4d5e"
	otherSessionFile = "/home/legion/.omp/profiles/legion/agent/sessions/--legion-workspaces-cybermonklabs-legion-infra-4108--/2026-11-20T08-41-03-117Z_019a9f3e-2c41-7b5d-8e60-4f1a2b3c4d5e.jsonl"
	newSession       = "019aa0b1-6d72-7c3e-9f18-2a5b6c7d8e9f"
	newSessionFile   = "/home/legion/.omp/profiles/legion/agent/sessions/--legion-workspaces-cybermonklabs-legion-infra-4108--/2026-11-20T09-05-44-302Z_019aa0b1-6d72-7c3e-9f18-2a5b6c7d8e9f.jsonl"
)

func byIDClaim(state ClaimState, generation uint64) Claim {
	c := queuedClaim()
	c.State, c.Generation, c.Session = state, generation, idSession
	switch state {
	case StateLaunching, StateShimConnected:
		c.Locator = &runtime.Locator{
			Runtime:     runtime.RuntimeTmux,
			Claim:       testToken,
			Incarnation: "4242:77",
			Tmux:        &runtime.TmuxLocator{Window: "@1", Pane: "%1"},
		}
	case StateFailed:
		c.FailureCause, c.Failure, c.FailedAt = CauseLaunchRefused, "launch failures ran out", epoch
		c.Budgets.LaunchFailures = testLimits().LaunchFailures
	}
	return c
}

func unfinishedLaunch(c Claim) Claim {
	c.Locator = nil
	return c
}

func olderLauncher(h *harness) { h.rt.RefuseLookupByID = true }

func noSuchSession() error {
	return fmt.Errorf("resume %s by session %s: %w: the session table holds no such session", testToken, idSession, runtime.ErrSessionFileMissing)
}

type byIDRig struct {
	*harness
	watch *spawnWatch
	lost  []lostReport
}

type lostReport struct {
	claim  Claim
	cause  SessionLoss
	detail string
	spawns int
}

func newByIDRig(t *testing.T, c Claim, deps func(h *harness)) *byIDRig {
	t.Helper()
	h := newBareHarness(t)
	r := &byIDRig{harness: h}
	r.watch = &spawnWatch{Runtime: h.rt, rig: r}
	h.deps.Runtime = r.watch
	h.deps.SessionLost = func(c Claim, cause SessionLoss, detail string) {
		r.lost = append(r.lost, lostReport{claim: c, cause: cause, detail: detail, spawns: len(h.rt.CallsOf("Spawn"))})
	}
	if deps != nil {
		deps(h)
	}
	h.token = c.Token
	if _, err := h.store.PutClaim(h.ctx, c); err != nil {
		t.Fatal(err)
	}
	h.start(c)
	return r
}

type spawnWatch struct {
	*fake.Runtime
	rig      *byIDRig
	sessions []string
}

func (w *spawnWatch) Spawn(ctx context.Context, spec runtime.SpawnSpec) (runtime.Locator, error) {
	w.sessions = append(w.sessions, w.rig.m.claim.Session)
	return w.Runtime.Spawn(ctx, spec)
}

type refusingLaunchWrites struct {
	*memStore
	refuse int
}

func (s *refusingLaunchWrites) PutClaim(ctx context.Context, c Claim) (bool, error) {
	if c.State == StateLaunching && s.refuse > 0 {
		s.refuse--
		return false, errBoom
	}
	return s.memStore.PutClaim(ctx, c)
}

type claudeSpecs struct{ *testSpecs }

func (s claudeSpecs) SpawnSpec(ctx context.Context, c Claim) (runtime.SpawnSpec, error) {
	spec, err := s.testSpecs.SpawnSpec(ctx, c)
	spec.Backend = runtime.BackendClaude
	return spec, err
}

type agentClaudeSpecs struct{ claudeSpecs }

func (s agentClaudeSpecs) SpawnSpec(ctx context.Context, c Claim) (runtime.SpawnSpec, error) {
	spec, err := s.claudeSpecs.SpawnSpec(ctx, c)
	spec.AgentProgram = "claude-code"
	return spec, err
}

func TestAClaudeAgentRunResumesTheRegisteredConversationWithoutATranscript(t *testing.T) {
	t.Parallel()
	r := newByIDRig(t, byIDClaim(StateQueued, 2), func(h *harness) {
		h.deps.Specs = agentClaudeSpecs{claudeSpecs{h.specs}}
	})
	r.must(RequestSpawn{Claim: testToken})
	starts := r.starts(0)
	if len(starts) != 1 || starts[0].Method != "Resume" || starts[0].Spec.ResumeSession != idSession {
		t.Fatalf("registered conversation starts = %s, want one Resume of %s", startsText(starts), idSession)
	}
	if c := r.claim(); c.Session != idSession || c.Abandoned.Session != "" {
		t.Fatalf("the registered conversation was forgotten: session %q, abandoned %q", c.Session, c.Abandoned.Session)
	}
}

type codexSpecs struct {
	*testSpecs
	program string
}

func (s codexSpecs) SpawnSpec(ctx context.Context, c Claim) (runtime.SpawnSpec, error) {
	spec, err := s.testSpecs.SpawnSpec(ctx, c)
	spec.Backend, spec.AgentProgram = runtime.BackendCodex, s.program
	return spec, err
}

func codexClaim(file string, saved SavedConversation) Claim {
	c := byIDClaim(StateQueued, 2)
	c.SessionRun.Backend, c.SessionRun.Saved, c.SessionFile = runtime.BackendCodex, saved, file
	return c
}

func newCodexRig(t *testing.T, program string, c Claim) *byIDRig {
	t.Helper()
	return newByIDRig(t, c, func(h *harness) { h.deps.Specs = codexSpecs{h.specs, program} })
}

func savedByTheLauncher() SavedConversation {
	return SavedConversation{Program: "codex", Namespace: string(testToken), Session: idSession}
}

func TestACodexConversationIsResumedByItsIDOnlyWhereTheClaimRecordsThatTheLauncherSavedIt(t *testing.T) {
	t.Parallel()
	with := func(change func(*SavedConversation)) SavedConversation {
		saved := savedByTheLauncher()
		change(&saved)
		return saved
	}
	for name, tc := range map[string]struct {
		saved  SavedConversation
		resume bool
	}{
		"the launcher saved it":                      {savedByTheLauncher(), true},
		"nothing is recorded":                        {SavedConversation{}, false},
		"the launcher's agent named no conversation": {with(func(s *SavedConversation) { s.Session = "" }), false},
		"the launcher saved another conversation":    {with(func(s *SavedConversation) { s.Session = otherSession }), false},
		"the launcher saved it for another claim":    {with(func(s *SavedConversation) { s.Namespace = string(testerToken) }), false},
		"another program saved it":                   {with(func(s *SavedConversation) { s.Program = "claude-code" }), false},
	} {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			r := newCodexRig(t, "codex", codexClaim("", tc.saved))
			err := r.handle(RequestSpawn{Claim: testToken})
			if c := r.claim(); c.Session != idSession || c.Abandoned.Session != "" {
				t.Fatalf("the start left the session %q and forgot %q, want %s kept", c.Session, c.Abandoned.Session, idSession)
			}
			if tc.resume {
				if starts := r.starts(0); err != nil || len(starts) != 1 || !resumedByID(starts[0]) {
					t.Fatalf("the start = %v and made %s, want one Resume of %s by its ID", err, startsText(starts), idSession)
				}
				return
			}
			if err == nil || !strings.Contains(err.Error(), "native transcript") ||
				!strings.Contains(err.Error(), "legion claims retry --claim "+string(testToken)+" --fresh-session") {
				t.Fatalf("the start = %v, want a refusal that says how to start without the conversation", err)
			}
			if starts := r.starts(0); len(starts) != 0 {
				t.Fatalf("the refused start made %s, want nothing", startsText(starts))
			}
		})
	}
}

func TestACodexConversationOfTheOldWayIsKeptUntilSomeoneAsksForAFreshSession(t *testing.T) {
	t.Parallel()
	const file = "/claim/2/sessions/rollout-" + idSession + ".jsonl"
	for name, recorded := range map[string]string{"with its transcript": file, "without a transcript": ""} {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			r := newCodexRig(t, "codex", codexClaim(recorded, SavedConversation{}))
			r.rt.ScriptResume(slices.Repeat([]fake.SpawnResult{{Err: noSuchSession()}}, 10)...)
			_ = r.handle(RequestSpawn{Claim: testToken})
			for range 10 {
				if r.state() == StateFailed {
					break
				}
				r.advance(time.Hour)
			}
			r.wantState(StateFailed)
			starts := r.starts(0)
			for _, start := range starts {
				if start.Method != "Resume" || start.Spec.ResumeSessionFile != file || start.Spec.ResumeSessionID != idSession {
					t.Fatalf("the starts are %s, want only a Resume of %s at %s", startsText(starts), idSession, file)
				}
			}
			if (len(starts) != 0) != (recorded != "") {
				t.Fatalf("the starts are %s with the transcript %q", startsText(starts), recorded)
			}
			if c := r.claim(); c.Session != idSession || c.Abandoned.Session != "" {
				t.Fatalf("the failed claim records %q and left %q, want %s kept", c.Session, c.Abandoned.Session, idSession)
			}
			r.wantNothingLost()

			from := len(r.rt.Calls())
			r.must(RequestAskedRetry{Claim: testToken, FreshSession: true, By: AskedByOperator})
			if starts := r.starts(from); len(starts) != 1 || starts[0].Method != "Spawn" || starts[0].Spec.AgentProgram != "codex" {
				t.Fatalf("the retry in a fresh session made %s, want one Spawn of the program", startsText(starts))
			}
		})
	}
}

// codexSpecsInTurn gives each launch the next of its programs.
type codexSpecsInTurn struct {
	*testSpecs
	programs []string
}

func (s *codexSpecsInTurn) SpawnSpec(ctx context.Context, c Claim) (runtime.SpawnSpec, error) {
	spec, err := codexSpecs{s.testSpecs, s.programs[0]}.SpawnSpec(ctx, c)
	s.programs = s.programs[1:]
	return spec, err
}

func TestASavedCodexConversationThatIsGoneGivesWayToANewOne(t *testing.T) {
	t.Parallel()
	for name, tc := range map[string]struct {
		program string // of the new conversation
		saved   SavedConversation
	}{
		"in the launcher":           {"codex", SavedConversation{Program: "codex", Namespace: string(testToken)}},
		"in the old way since then": {"", SavedConversation{}},
	} {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			r := newByIDRig(t, codexClaim("", savedByTheLauncher()), func(h *harness) {
				h.deps.Specs = &codexSpecsInTurn{h.specs, []string{"codex", tc.program}}
			})
			r.rt.ScriptResume(fake.SpawnResult{Err: noSuchSession()})
			r.must(RequestSpawn{Claim: testToken})
			if starts := r.starts(0); len(starts) != 2 || !resumedByID(starts[0]) || starts[1].Method != "Spawn" {
				t.Fatalf("the start made %s, want a Resume by the ID and then a Spawn", startsText(starts))
			}
			if c := r.claim(); c.Session != "" || c.Abandoned.Session != idSession || c.SessionRun.Saved != tc.saved {
				t.Errorf("the claim records the session %q, the saved %+v and left %q, want none, %+v and %s", c.Session, c.SessionRun.Saved, c.Abandoned.Session, tc.saved, idSession)
			}
			r.wantLost(SessionLossGone)
		})
	}
}

func TestADaemonThatRestartsKnowsWhichCodexConversationTheLauncherSaved(t *testing.T) {
	t.Parallel()
	for name, tc := range map[string]struct {
		program, file string
		task          bool
		want          SavedConversation
	}{
		"an agent that the launcher runs":             {"codex", "", false, savedByTheLauncher()},
		"an agent that the launcher runs, for a task": {"codex", "", true, savedByTheLauncher()},
		"an agent of the old way":                     {"", "/claim/3/sessions/rollout-" + idSession + ".jsonl", false, SavedConversation{}},
	} {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			r := newCodexRig(t, tc.program, queuedClaim())
			if tc.task {
				if err := r.m.StartTaskProcess(r.ctx, "", nil); err != nil {
					t.Fatal(err)
				}
			} else {
				r.must(RequestSpawn{Claim: testToken})
			}
			opened := tc.want
			opened.Session = ""
			if saved := r.claim().SessionRun.Saved; saved != opened {
				t.Fatalf("the start recorded %+v, want %+v", saved, opened)
			}
			r.restart()
			if err := r.registerAs(idSession, tc.file, r.deps.PluginContract); err != nil {
				t.Fatal(err)
			}
			r.readyAs(idSession)
			r.restart()
			if saved := r.claim().SessionRun.Saved; saved != tc.want {
				t.Fatalf("after the registration and a restart of the daemon the claim records %+v, want %+v", saved, tc.want)
			}
			from := len(r.rt.Calls())
			r.observe(runtime.Gone)
			starts := r.starts(from)
			if len(starts) != 1 || starts[0].Method != "Resume" || starts[0].Spec.ResumeSessionFile != tc.file || resumedByID(starts[0]) != (tc.file == "") {
				t.Fatalf("the next start made %s, want one Resume of the conversation in its own way", startsText(starts))
			}
		})
	}
}

func TestACodexBehindItsBridgeKeepsAConversationItCannotResume(t *testing.T) {
	t.Parallel()
	for _, file := range []string{"", "/claim/2/sessions/rollout-" + idSession + ".jsonl"} {
		r := newCodexRig(t, "", codexClaim(file, SavedConversation{}))
		r.rt.ScriptResume(fake.SpawnResult{Err: noSuchSession()}, fake.SpawnResult{Err: noSuchSession()}, fake.SpawnResult{Err: noSuchSession()})
		if err := r.handle(RequestSpawn{Claim: testToken}); err == nil {
			t.Errorf("a start with the transcript %q was taken, want it refused", file)
		}
		if c := r.claim(); len(r.rt.CallsOf("Spawn")) != 0 || c.Session != idSession {
			t.Errorf("a start with the transcript %q made %s and left the session %q, want no Spawn and %s kept", file, startsText(r.starts(0)), c.Session, idSession)
		}
	}
}

func TestAFreshSessionOfAClaudeAgentRunOpensANewConversation(t *testing.T) {
	t.Parallel()
	r := newByIDRig(t, byIDClaim(StateQueued, 2), func(h *harness) {
		h.deps.Specs = agentClaudeSpecs{claudeSpecs{h.specs}}
	})
	r.must(RequestSpawn{Claim: testToken})
	if err := r.registerAs(idSession, "", r.deps.PluginContract); err != nil {
		t.Fatal(err)
	}
	r.readyAs(idSession)
	before, from := r.generation(), len(r.rt.Calls())
	r.must(RequestFreshSession{Claim: testToken, By: AskedByController})
	starts := r.starts(from)
	if len(starts) != 1 || starts[0].Method != "Spawn" || starts[0].Spec.Generation <= before || starts[0].Spec.AgentProgram == "" {
		t.Fatalf("the fresh session made %s after generation %d, want one Spawn of the agent program in a later generation", startsText(starts), before)
	}
	if c := r.claim(); c.Session != "" || c.Abandoned.Session != idSession {
		t.Fatalf("the claim records the conversation %q and left %q, want none, and %q left behind", c.Session, c.Abandoned.Session, idSession)
	}
}

func (r *byIDRig) starts(from int) []fake.Call {
	var starts []fake.Call
	for _, call := range r.rt.Calls()[from:] {
		if call.Method == "Spawn" || call.Method == "Resume" {
			starts = append(starts, call)
		}
	}
	return starts
}

func (r *byIDRig) builds() []Claim {
	r.specs.mu.Lock()
	defer r.specs.mu.Unlock()
	return slices.Clone(r.specs.claims)
}

func (r *byIDRig) slept() []time.Duration {
	r.clock.mu.Lock()
	defer r.clock.mu.Unlock()
	return slices.Clone(r.clock.slept)
}

func (r *byIDRig) launchWrite(generation uint64) (Claim, bool) {
	for _, c := range r.store.history() {
		if c.Generation == generation && c.Locator != nil {
			return c, true
		}
	}
	return Claim{}, false
}

func resumedByID(call fake.Call) bool {
	return call.Method == "Resume" && call.Spec.ResumeSession == idSession && call.Spec.ResumeSessionFile == "" && !call.Spec.ResumeByAgent
}

func resumedByAgent(call fake.Call) bool {
	return call.Method == "Resume" && call.Spec.ResumeSession == idSession && call.Spec.ResumeSessionFile == "" && call.Spec.ResumeByAgent
}

func startsText(calls []fake.Call) string {
	if len(calls) == 0 {
		return "no start call"
	}
	parts := make([]string, len(calls))
	for i, call := range calls {
		if call.Method != "Resume" {
			parts[i] = fmt.Sprintf("%s at generation %d", call.Method, call.Spec.Generation)
			continue
		}
		parts[i] = fmt.Sprintf("Resume at generation %d of session %q, file %q, ResumeByAgent %t",
			call.Spec.Generation, call.Spec.ResumeSession, call.Spec.ResumeSessionFile, call.Spec.ResumeByAgent)
	}
	return strings.Join(parts, "; ")
}

func lostText(reports []lostReport) string {
	if len(reports) == 0 {
		return "no forget"
	}
	parts := make([]string, len(reports))
	for i, l := range reports {
		parts[i] = fmt.Sprintf("a forget of cause %q (%s)", l.cause, l.detail)
	}
	return strings.Join(parts, "; ")
}

func (r *byIDRig) wantFirstStartResumesByID(from int) {
	r.t.Helper()
	starts := r.starts(from)
	if len(starts) == 0 || !resumedByID(starts[0]) {
		r.t.Fatalf("the launch made %s (every call of the case: %v); want its first start call a Resume of session %s by its id, with no file and no ResumeByAgent",
			startsText(starts), r.rt.Methods(), idSession)
	}
}

func (r *byIDRig) wantNoSpawnWhileRecorded() {
	r.t.Helper()
	for i, recorded := range r.watch.sessions {
		if recorded != "" {
			r.t.Errorf("Spawn %d ran while the claim recorded session %q; want no Spawn before the claim forgets its session", i+1, recorded)
		}
	}
}

func (r *byIDRig) wantLost(cause SessionLoss) lostReport {
	r.t.Helper()
	if len(r.lost) != 1 || r.lost[0].cause != cause {
		r.t.Fatalf("the workflow was told of %s; want one forget of cause %q", lostText(r.lost), cause)
	}
	return r.lost[0]
}

func (r *byIDRig) wantNothingLost() {
	r.t.Helper()
	if len(r.lost) != 0 {
		r.t.Errorf("the workflow was told of %s; want no forget", lostText(r.lost))
	}
}

func (r *byIDRig) registerAs(session, file string, contract int) error {
	return r.handle(RequestRegister{
		Claim: r.token, Generation: r.generation(), Session: session, SessionFile: file,
		CapabilityHash: []byte("capability"), PluginContract: contract,
	})
}

func (r *byIDRig) readyAs(session string) {
	r.t.Helper()
	r.must(RequestReady{Claim: r.token, Generation: r.generation(), Session: session})
}

func (r *byIDRig) olderContract() int { return r.deps.PluginContract - 1 }

func TestEveryLaunchOfAClaimWithASessionAndNoFileNamesItsSession(t *testing.T) {
	t.Parallel()
	storeDown := fmt.Errorf("resume %s: %w: dial tcp: connection refused", testToken, runtime.ErrSessionStore)
	type path struct {
		name    string
		claim   Claim
		deps    func(h *harness)
		before  func(r *byIDRig)
		trigger func(r *byIDRig)
	}
	suspendedByDaemon := byIDClaim(StateQueued, 3)
	spawn := func(r *byIDRig) { r.must(RequestSpawn{Claim: testToken}) }
	run := func(t *testing.T, p path) {
		r := newByIDRig(t, p.claim, p.deps)
		if p.before != nil {
			p.before(r)
		}
		from := len(r.rt.Calls())

		p.trigger(r)

		r.wantNoSpawnWhileRecorded()
		r.wantFirstStartResumesByID(from)
	}
	for _, row := range []struct {
		name  string
		paths []path
	}{
		{"the operator's retry of a failed claim", []path{{
			claim:   byIDClaim(StateFailed, 3),
			trigger: func(r *byIDRig) { r.must(RequestAskedRetry{Claim: testToken, By: AskedByOperator}) },
		}}},
		{"the resume of a suspended claim", []path{
			{
				name:    "the operator's resume",
				claim:   byIDClaim(StateQueued, 3),
				trigger: func(r *byIDRig) { r.must(RequestSpawn{Claim: testToken, Exempt: true}) },
			},
			{
				name:  "the resume by rule",
				claim: suspendedByDaemon,
				trigger: func(r *byIDRig) {
					r.must(RequestSpawn{Claim: testToken})
				},
			},
		}},
		{"the start of an ended claim holding a delivered task", []path{{
			claim: byIDClaim(StateQueued, 3),
			trigger: func(r *byIDRig) {
				r.must(RequestDeliver{Claim: testToken, Task: "the next task"})
				r.must(RequestSpawn{Claim: testToken})
			},
		}}},
		{"the spawn of a queued claim", []path{
			{
				name:  "an unfinished launch released to queued",
				claim: unfinishedLaunch(byIDClaim(StateLaunching, 2)),
				before: func(r *byIDRig) {
					if released, err := r.m.ReleaseUnfinishedLaunch(r.ctx); err != nil || !released {
						r.t.Fatalf("release = %t, %v; want the unfinished launch released to queued", released, err)
					}
				},
				trigger: spawn,
			},
		}},
		{"the death of an adopted process that never registered", []path{{
			claim:   byIDClaim(StateLaunching, 3),
			trigger: func(r *byIDRig) { r.observe(runtime.Gone) },
		}}},
		{"the registration deadline of an adopted process that never registered", []path{{
			claim:   byIDClaim(StateLaunching, 3),
			trigger: func(r *byIDRig) { r.advance(deadline) },
		}}},
		{"the timer relaunch of a launch that waits", []path{
			{
				name:  "after a start the session store could not answer",
				claim: byIDClaim(StateQueued, 2),
				before: func(r *byIDRig) {
					r.rt.ScriptResume(fake.SpawnResult{Err: storeDown})
					r.rt.ScriptSpawn(fake.SpawnResult{Err: storeDown})
					_ = r.handle(RequestSpawn{Claim: testToken})
				},
				trigger: func(r *byIDRig) { r.advance(sessionStoreRetry) },
			},
			{
				name:  "after a launch whose write failed",
				claim: byIDClaim(StateQueued, 2),
				deps:  func(h *harness) { h.deps.Store = &refusingLaunchWrites{memStore: h.store, refuse: 1} },
				before: func(r *byIDRig) {
					_ = r.handle(RequestSpawn{Claim: testToken})
				},
				trigger: func(r *byIDRig) { r.advance(testProbe) },
			},
			{
				name:  "after a hold the store did not answer",
				claim: byIDClaim(StateQueued, 2),
				before: func(r *byIDRig) {
					r.store.fail("HoldSessions", errBoom)
					_ = r.handle(RequestSpawn{Claim: testToken})
					r.store.fail("HoldSessions", nil)
				},
				trigger: func(r *byIDRig) { r.advance(testProbe) },
			},
		}},
		{"the relaunch of a process whose addresses went stale before it registered", []path{{
			claim:   byIDClaim(StateLaunching, 3),
			trigger: func(r *byIDRig) { r.observe(runtime.StaleAddress) },
		}}},
		{"the relaunch of a process displaced before it registered", []path{{
			claim:   byIDClaim(StateLaunching, 3),
			trigger: func(r *byIDRig) { r.observeDisplaced(runtime.Gone) },
		}}},
	} {
		t.Run(row.name, func(t *testing.T) {
			for _, p := range row.paths {
				if p.name == "" {
					run(t, p)
					continue
				}
				t.Run(p.name, func(t *testing.T) { run(t, p) })
			}
		})
	}
}

func TestAClaimWithASessionAndNoFileResumesTheSessionItsStoreHolds(t *testing.T) {
	t.Parallel()
	r := newByIDRig(t, byIDClaim(StateQueued, 3), nil)

	r.must(RequestRetry{Claim: testToken})

	r.wantState(StateLaunching)
	r.wantNoSpawnWhileRecorded()
	if starts := r.starts(0); len(starts) != 1 || !resumedByID(starts[0]) {
		t.Fatalf("the reopened claim's launch made %s; want one Resume of session %s by its id, with no file, and no Spawn", startsText(starts), idSession)
	}
	r.wantNothingLost()
	r.wantBudgets(Budgets{})

	r.connect()
	if err := r.registerAs(idSession, idSessionFile, r.deps.PluginContract); err != nil {
		t.Fatalf("the resumed agent's registration as %s on %s = %v; want it accepted", idSession, idSessionFile, err)
	}

	r.wantState(StateRegistered)
	if c := r.claim(); c.Session != idSession || c.SessionFile != idSessionFile {
		t.Errorf("the claim records session %q and file %q; want %s and %s", c.Session, c.SessionFile, idSession, idSessionFile)
	}
	if stored := r.store.load(testToken); stored.Session != idSession || stored.SessionFile != idSessionFile {
		t.Errorf("the store holds session %q and file %q; want %s and %s", stored.Session, stored.SessionFile, idSession, idSessionFile)
	}
	for _, h := range []Hold{
		{Kind: HoldSessionID, Name: idSession},
		{Kind: HoldFileName, Name: filepath.Base(idSessionFile)},
		{Kind: HoldFileID, Name: idSession},
	} {
		if holder, held := r.store.holdOf(h); !held || holder != testToken {
			t.Errorf("the hold table holds the %s name %q for %q (held %t); want it held for %s", h.Kind, h.Name, holder, held, testToken)
		}
	}
	r.wantNothingLost()
	r.wantBudgets(Budgets{})
}

func TestAClaimWithASessionAndNoFileWhoseStoreHoldsNoneForgetsItOnce(t *testing.T) {
	t.Parallel()
	r := newByIDRig(t, byIDClaim(StateQueued, 3), nil)
	r.rt.ScriptResume(fake.SpawnResult{Err: noSuchSession()})

	r.must(RequestRetry{Claim: testToken})

	r.wantState(StateLaunching)
	r.wantNoSpawnWhileRecorded()
	starts := r.starts(0)
	if len(starts) != 2 || !resumedByID(starts[0]) || starts[1].Method != "Spawn" {
		t.Fatalf("the launch made %s; want a Resume of session %s by its id, then one Spawn", startsText(starts), idSession)
	}
	if spawned := starts[1].Spec; spawned.ResumeSession != "" || spawned.ResumeSessionFile != "" || spawned.ResumeByAgent {
		t.Errorf("the fresh spawn names session %q, file %q and ResumeByAgent %t; want it to resume nothing", spawned.ResumeSession, spawned.ResumeSessionFile, spawned.ResumeByAgent)
	}
	if built := r.specs.last(t); built.SessionLost != SessionLossGone || built.Session != "" {
		t.Errorf("the fresh spawn was built for a claim recording session %q with SessionLost %q; want no session and %q", built.Session, built.SessionLost, SessionLossGone)
	}
	if c := r.claim(); c.Abandoned.Session != idSession || c.Session != "" || c.SessionFile != "" {
		t.Errorf("the claim abandoned %q and records session %q and file %q; want %s abandoned and no session", c.Abandoned.Session, c.Session, c.SessionFile, idSession)
	}
	if lost := r.wantLost(SessionLossGone); !strings.Contains(lost.detail, idSession) {
		t.Errorf("the workflow was told %q; want the forget to name session %s", lost.detail, idSession)
	}
	r.wantBudgets(Budgets{})

	r.connect()
	if err := r.registerAs(newSession, newSessionFile, r.deps.PluginContract); err != nil {
		t.Fatalf("the fresh agent's registration as %s = %v; want it accepted", newSession, err)
	}

	r.wantState(StateRegistered)
	if c := r.claim(); c.Session != newSession || c.SessionFile != newSessionFile {
		t.Errorf("the claim records session %q and file %q; want the fresh agent's %s and %s", c.Session, c.SessionFile, newSession, newSessionFile)
	}
	r.wantLost(SessionLossGone)
	r.wantBudgets(Budgets{})
}

func TestAForgottenSessionIsReportedOnceWhenTheFirstFreshSpawnFails(t *testing.T) {
	t.Parallel()
	r := newByIDRig(t, byIDClaim(StateQueued, 2), nil)
	r.rt.ScriptResume(fake.SpawnResult{Err: noSuchSession()})
	r.rt.ScriptSpawn(fake.SpawnResult{Err: errBoom})

	r.must(RequestSpawn{Claim: testToken})

	r.wantState(StateLaunching)
	r.wantNoSpawnWhileRecorded()
	starts := r.starts(0)
	if len(starts) != 3 || !resumedByID(starts[0]) || starts[1].Method != "Spawn" || starts[2].Method != "Spawn" {
		t.Fatalf("the launch made %s; want a Resume of session %s by its id, the fresh Spawn the runtime refused, and its retry", startsText(starts), idSession)
	}
	if lost := r.wantLost(SessionLossGone); lost.spawns != 1 {
		t.Errorf("the forget was told after %d Spawns; want it told at the retry's launching write, after the fresh Spawn the runtime refused and before its retry", lost.spawns)
	}
	built := r.specs.last(t)
	if built.Generation != starts[2].Spec.Generation {
		t.Fatalf("the last spec was built at generation %d; want the retry's, at %d", built.Generation, starts[2].Spec.Generation)
	}
	if built.SessionLost != SessionLossGone {
		t.Errorf("the retry's spawn was built with SessionLost %q; want %q, so the agent that starts is told", built.SessionLost, SessionLossGone)
	}
	r.wantBudgets(Budgets{LaunchFailures: 1})
}

func TestAnOperatorForgetBeforeTheFreshAgentIsReadyClearsTheForgetsCause(t *testing.T) {
	t.Parallel()
	r := newByIDRig(t, byIDClaim(StateQueued, 3), nil)
	r.rt.ScriptResume(fake.SpawnResult{Err: noSuchSession()})
	r.must(RequestRetry{Claim: testToken})
	if built := r.specs.last(t); built.SessionLost != SessionLossGone {
		t.Fatalf("the fresh spawn after the forget was built with SessionLost %q; want %q", built.SessionLost, SessionLossGone)
	}
	r.connect()
	if err := r.registerAs(newSession, newSessionFile, r.deps.PluginContract); err != nil {
		t.Fatalf("the fresh agent's registration as %s = %v; want it accepted", newSession, err)
	}
	r.wantState(StateRegistered)

	r.must(RequestEnd{Claim: testToken})
	from := len(r.rt.Calls())
	r.must(RequestFreshSession{Claim: testToken, By: AskedByOperator})
	if c := r.claim(); c.Abandoned.Session != newSession || c.Session != "" || c.SessionFile != "" {
		t.Fatalf("the claim abandoned %q and records session %q and file %q after the operator's forget; want %s abandoned and no session",
			c.Abandoned.Session, c.Session, c.SessionFile, newSession)
	}

	starts := r.starts(from)
	if len(starts) != 1 || starts[0].Method != "Spawn" {
		t.Fatalf("the resume after the operator's forget made %s; want one Spawn", startsText(starts))
	}
	if built := r.specs.last(t); built.Generation != starts[0].Spec.Generation || built.SessionLost != "" {
		t.Errorf("the spawn after the operator's forget was built at generation %d with SessionLost %q; want the spawn's, at %d, with no cause",
			built.Generation, built.SessionLost, starts[0].Spec.Generation)
	}
	r.wantLost(SessionLossGone)
}

func TestAFreshSessionRetryBeforeTheFreshAgentRegistersKeepsTheForgetsCause(t *testing.T) {
	t.Parallel()
	r := newByIDRig(t, byIDClaim(StateQueued, 3), nil)
	r.rt.ScriptResume(fake.SpawnResult{Err: noSuchSession()})
	r.rt.ScriptSpawn(fake.SpawnResult{Err: errBoom}, fake.SpawnResult{Err: errBoom}, fake.SpawnResult{Err: errBoom})
	if err := r.handle(RequestRetry{Claim: testToken}); !errors.Is(err, errBoom) {
		t.Fatalf("the retry whose fresh spawns the runtime refused = %v; want the runtime's last refusal", err)
	}
	r.wantState(StateFailed)
	if c := r.claim(); c.Abandoned.Session != idSession || c.Session != "" || c.SessionFile != "" {
		t.Fatalf("the failed claim abandoned %q and records session %q and file %q; want %s abandoned and no session",
			c.Abandoned.Session, c.Session, c.SessionFile, idSession)
	}
	from := len(r.rt.Calls())

	r.must(RequestAskedRetry{Claim: testToken, FreshSession: true, By: AskedByOperator})

	starts := r.starts(from)
	if len(starts) != 1 || starts[0].Method != "Spawn" {
		t.Fatalf("the retry in a new session made %s; want one Spawn", startsText(starts))
	}
	if built := r.specs.last(t); built.Generation != starts[0].Spec.Generation || built.SessionLost != SessionLossGone {
		t.Errorf("the spawn of the retry in a new session was built at generation %d with SessionLost %q; want the spawn's, at %d, with the forget's cause %q",
			built.Generation, built.SessionLost, starts[0].Spec.Generation, SessionLossGone)
	}
	if c := r.claim(); c.Abandoned.Session != idSession {
		t.Errorf("the claim abandoned %q after the retry in a new session; want %s still", c.Abandoned.Session, idSession)
	}
	r.wantLost(SessionLossGone)
}

func TestAClaudeCodeClaimWithASessionAndNoFileForgetsItWithoutALookup(t *testing.T) {
	t.Parallel()
	r := newByIDRig(t, byIDClaim(StateQueued, 2), func(h *harness) { h.deps.Specs = claudeSpecs{h.specs} })

	r.must(RequestSpawn{Claim: testToken})

	r.wantState(StateLaunching)
	r.wantNoSpawnWhileRecorded()
	starts := r.starts(0)
	if len(starts) != 1 || starts[0].Method != "Spawn" {
		t.Fatalf("the Claude Code claim's launch made %s; want one Spawn and no Resume", startsText(starts))
	}
	if spawned := starts[0].Spec; runtime.Of(spawned.Backend) != runtime.BackendClaude || spawned.ResumeSession != "" || spawned.ResumeSessionFile != "" {
		t.Errorf("the spawn is on %q, naming session %q and file %q; want a fresh Claude Code spawn that resumes nothing", spawned.Backend, spawned.ResumeSession, spawned.ResumeSessionFile)
	}
	if built := r.specs.last(t); built.SessionLost != SessionLossClaudeNoFile {
		t.Errorf("the fresh spawn was built with SessionLost %q; want %q", built.SessionLost, SessionLossClaudeNoFile)
	}
	if c := r.claim(); c.Abandoned.Session != idSession || c.Session != "" {
		t.Errorf("the claim abandoned %q and records session %q; want %s abandoned and no session", c.Abandoned.Session, c.Session, idSession)
	}
	r.wantLost(SessionLossClaudeNoFile)
	r.wantBudgets(Budgets{})
}

func TestAResumeByIDHoldsTheSessionAndItsFileID(t *testing.T) {
	t.Parallel()
	const other = claim.Token("legion-legion-LEGION-209-tester")
	records := []struct{ name, file string }{
		{"a claim that records the session's file", idSessionFile},
		{"a claim that records the session's id alone", ""},
	}
	t.Run("the launch", func(t *testing.T) {
		for _, rec := range records {
			t.Run(rec.name, func(t *testing.T) {
				c := byIDClaim(StateQueued, 2)
				c.SessionFile = rec.file
				r := newByIDRig(t, c, nil)
				r.store.setHold(Hold{Kind: HoldFileID, Name: idSession}, other)

				err := r.handle(RequestSpawn{Claim: testToken})
				wantRefusedResume(t, r.harness, err)

				if starts := r.starts(0); len(starts) != 0 {
					t.Fatalf("the runtime was asked for %s; want no start under a name %s holds", startsText(starts), other)
				}
				if c := r.claim(); c.State != StateQueued || c.Budgets.LaunchFailures != 0 {
					t.Fatalf("the claim is %s with %d launch failures; want it queued with none: the start is refused before it launches",
						c.State, c.Budgets.LaunchFailures)
				}
			})
		}
	})
	t.Run("the operator's resume", func(t *testing.T) {
		for _, rec := range records {
			t.Run(rec.name, func(t *testing.T) {
				c := byIDClaim(StateQueued, 3)
				c.SessionFile = rec.file
				r := newByIDRig(t, c, nil)
				r.store.setHold(Hold{Kind: HoldFileID, Name: idSession}, other)

				err := r.handle(RequestSpawn{Claim: testToken, Exempt: true})

				wantRefusedResume(t, r.harness, err)
				if want := "ask a fresh session of the agent"; !strings.Contains(err.Error(), want) {
					t.Errorf("the refusal %q does not name %q", err, want)
				}
				if starts := r.starts(0); len(starts) != 0 {
					t.Errorf("the runtime was asked for %s; want nothing started", startsText(starts))
				}
			})
		}
	})
}
