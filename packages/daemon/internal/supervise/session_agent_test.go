package supervise

import (
	"errors"
	"slices"
	"strconv"
	"strings"
	"testing"
	"time"

	"github.com/cybermonklabs/legion/packages/daemon/internal/plan"
	"github.com/cybermonklabs/legion/packages/daemon/internal/runtime"
	"github.com/cybermonklabs/legion/packages/daemon/internal/runtime/fake"
	"github.com/cybermonklabs/legion/packages/daemon/internal/treelifecycle"
)

const (
	stepAgentA plan.AgentID = "step:1:a"
	keyAgentB  plan.AgentID = "key:b"
)

func TestASpawnForAStepsAgentRecordsTheAgentOfTheSession(t *testing.T) {
	t.Parallel()
	h := newHarness(t)

	h.must(RequestSpawn{Claim: h.token, Start: StartWork{Agent: stepAgentA}})

	if got := h.claim().SessionAgent; got != stepAgentA {
		t.Fatalf("the claim spawned for %s records the agent %q, want %q", stepAgentA, got, stepAgentA)
	}
	if got := h.store.load(h.token).SessionAgent; got != stepAgentA {
		t.Fatalf("the store holds the agent %q, want %q", got, stepAgentA)
	}
	if got := h.store.load(h.token).Start; got.Agent != "" {
		t.Fatalf("the store holds the start %+v, want its phase and run alone: the agent is the record of the session's", got)
	}
}

func TestAStartForAnotherAgentLeavesTheClaimsSessionBehind(t *testing.T) {
	t.Parallel()
	for _, bring := range []struct {
		name  string
		stop  func(h *harness)
		start func(agent plan.AgentID) Event
	}{
		{
			name: "the rule's resume of a suspended claim",
			stop: func(h *harness) {
				h.must(RequestEnd{Claim: h.token, Reason: "its task was stopped"})
				h.wantState(StateQueued)
			},
			start: func(agent plan.AgentID) Event {
				return RequestSpawn{Claim: testToken, Start: StartWork{Agent: agent}}
			},
		},
		{
			name: "the retry of a retired claim",
			stop: func(h *harness) {
				h.must(RequestStop{Claim: h.token, By: AskedByOperator})
				h.wantState(StateQueued)
			},
			start: func(agent plan.AgentID) Event { return RequestRetry{Claim: testToken, Start: StartWork{Agent: agent}} },
		},
	} {
		for _, tc := range []struct {
			name             string
			recorded, agent  plan.AgentID
			fresh            bool
			recordsAfterward plan.AgentID
		}{
			{name: "a start for another agent", recorded: stepAgentA, agent: keyAgentB, fresh: true, recordsAfterward: keyAgentB},
			{name: "control: a start for the agent of the session", recorded: keyAgentB, agent: keyAgentB, recordsAfterward: keyAgentB},
			{name: "control: a start that names no agent", recorded: stepAgentA, recordsAfterward: stepAgentA},
			{name: "a claim that records no agent", agent: keyAgentB, recordsAfterward: keyAgentB},
		} {
			t.Run(bring.name+"/"+tc.name, func(t *testing.T) {
				c := queuedClaim()
				c.SessionAgent = tc.recorded
				h := newHarnessOf(t, c)
				h.reach(StateIdle)
				bring.stop(h)
				resumes, spawns := h.startsSoFar()

				h.must(bring.start(tc.agent))

				got := h.claim()
				if tc.fresh {
					spawned, resumed := len(h.calls("Spawn"))-spawns, len(h.calls("Resume"))-resumes
					if spawned != 1 || resumed != 0 || got.Session != "" {
						t.Fatalf("the start for %s of a claim whose session is %s's made %d spawns and %d resumes, the claim recording session %q; want one spawn of a new session",
							tc.agent, tc.recorded, spawned, resumed, got.Session)
					}
					if got.Abandoned.Session != session {
						t.Fatalf("the claim records the abandoned session %+v, want %q left behind", got.Abandoned, session)
					}
				} else {
					h.wantResumedSince(resumes, spawns, session)
				}
				if got.SessionAgent != tc.recordsAfterward {
					t.Fatalf("the claim records the agent %q of its session, want %q", got.SessionAgent, tc.recordsAfterward)
				}
				if stored := h.store.load(h.token).SessionAgent; stored != tc.recordsAfterward {
					t.Fatalf("the store holds the agent %q of the claim's session, want %q", stored, tc.recordsAfterward)
				}
			})
		}
	}
}

func TestCodexReplacementAgentKeepsItsNewHomeAcrossSupervisorRestart(t *testing.T) {
	t.Parallel()
	const priorThread = "01991617-91b2-7000-8000-000000000007"
	h := newBareHarness(t)
	h.deps.Specs = codexFreshLaunchSpecs{}
	c := queuedClaim()
	c.Generation, c.SessionAgent = 7, stepAgentA
	c.Session = priorThread
	c.SessionFile = "/claim/7/sessions/rollout-" + priorThread + ".jsonl"
	c.SessionRun.Backend = runtime.BackendCodex
	c.SessionRun.CodexFreshGeneration, c.SessionRun.CodexHomeGeneration = 7, 7
	if _, err := h.store.PutClaim(h.ctx, c); err != nil {
		t.Fatal(err)
	}
	h.start(c)

	h.must(RequestSpawn{Claim: c.Token, Start: StartWork{Agent: keyAgentB}})
	first := h.wantCalls("Spawn", 1)[0].Spec
	h.wantCalls("Resume", 0)
	h.restart()
	held := h.claim()
	if held.SessionAgent != keyAgentB || held.Session != "" || held.Abandoned.Session != priorThread {
		t.Fatalf("the rebuilt supervisor holds agent %q in thread %q and abandoned %+v", held.SessionAgent, held.Session, held.Abandoned)
	}
	h.observe(runtime.Gone)
	retry := h.wantCalls("Spawn", 2)[1].Spec
	h.wantCalls("Resume", 0)

	for i, spec := range []runtime.SpawnSpec{first, retry} {
		if want := uint64(8 + i); spec.Generation != want {
			t.Fatalf("launch generation = %d, want %d", spec.Generation, want)
		}
		home, err := runtime.CodexHome("/claim", spec)
		if err != nil || home != "/claim/8" {
			t.Fatalf("launch generation %d selected home %q (%v), want /claim/8", spec.Generation, home, err)
		}
		env := (runtime.CodexInstall{}).Environment(home, "/prompt", spec)
		for _, want := range []string{
			"LEGION_CODEX_FRESH_GENERATION=8",
			"LEGION_CODEX_RESUME_MARKER=",
			"LEGION_CODEX_THREAD_FILE=/claim/8/thread-" + strconv.FormatUint(spec.Generation, 10) + ".json",
		} {
			if !slices.Contains(env, want) {
				t.Fatalf("launch generation %d omitted %q", spec.Generation, want)
			}
		}
	}
}

func TestTheFirstTaskOfANewAgentOnAHeldNameSaysItIsNewOnTheStep(t *testing.T) {
	t.Parallel()
	for _, tc := range []struct {
		name    string
		leave   func(h *harness)
		another bool
	}{
		{name: "another agent's session", another: true, leave: func(h *harness) {
			h.must(RequestEnd{Claim: h.token, Reason: "its task was stopped"})
			h.must(RequestSpawn{Claim: testToken, Start: StartWork{Agent: keyAgentB}})
		}},
		{name: "control: the operator's fresh session", leave: func(h *harness) {
			h.must(RequestStop{Claim: h.token, By: AskedByOperator})
			h.must(RequestRetry{Claim: testToken, FreshSession: true})
		}},
	} {
		t.Run(tc.name, func(t *testing.T) {
			c := queuedClaim()
			c.SessionAgent = stepAgentA
			h := newHarnessOf(t, c)
			h.reach(StateIdle)
			tc.leave(h)
			if got := h.claim(); got.Abandoned.Session != session || got.Abandoned.Agent != stepAgentA || got.Abandoned.OfAnotherAgent(got.SessionAgent) != tc.another {
				t.Fatalf("the claim of agent %q records the abandoned session %+v, want %q left behind as %s's, another agent's = %v",
					got.SessionAgent, got.Abandoned, session, stepAgentA, tc.another)
			}
			h.registerFresh()
			base := len(h.prompts())

			h.must(RequestDeliver{Claim: h.token, Task: "Continue Workflow. Issue: LEGION-209. Phase: implementing."})

			first := h.wantPrompts(base + 1)[base].Message
			if !strings.HasSuffix(first, "Continue Workflow. Issue: LEGION-209. Phase: implementing.") {
				t.Errorf("the first task is %q, want it to end with the task itself", first)
			}
			if tc.another {
				for _, want := range []string{"You are a new agent on this step", strconv.Quote(session), "legion/LEGION-209", "dispatch handoff-read --issue LEGION-209 --phase", handoffWordsClause()} {
					if !strings.Contains(first, want) {
						t.Errorf("the first task of the new agent does not name %q:\n%s", want, first)
					}
				}
			} else {
				if !strings.Contains(first, "was abandoned where it stood") {
					t.Errorf("the first task of the control does not say its own session was abandoned where it stood:\n%s", first)
				}
				if strings.Contains(first, "new agent") {
					t.Errorf("the first task of the control calls it a new agent, want the own-session sentence:\n%s", first)
				}
			}
		})
	}
}

func TestANewAgentIsNotToldAnotherAgentsLostSessionAsItsOwn(t *testing.T) {
	t.Parallel()
	c := byIDClaim(StateQueued, 3)
	c.SessionAgent = stepAgentA
	r := newByIDRig(t, c, nil)
	r.rt.ScriptResume(fake.SpawnResult{Err: noSuchSession()})
	r.rt.ScriptSpawn(fake.SpawnResult{Err: errBoom}, fake.SpawnResult{Err: errBoom}, fake.SpawnResult{Err: errBoom})
	if err := r.handle(RequestRetry{Claim: testToken, Start: StartWork{Agent: stepAgentA}}); !errors.Is(err, errBoom) {
		t.Fatalf("the retry of %s whose fresh spawns the runtime refused = %v; want the runtime's last refusal", stepAgentA, err)
	}
	r.wantState(StateExhausted)
	if got := r.claim(); got.Abandoned.Session != idSession || got.Session != "" || got.SessionAgent != stepAgentA {
		t.Fatalf("the exhausted claim abandoned %q, records session %q of agent %q; want %s abandoned, no session, and %s's",
			got.Abandoned.Session, got.Session, got.SessionAgent, idSession, stepAgentA)
	}
	r.advance(time.Hour)
	from := len(r.rt.Calls())

	r.must(RequestRetry{Claim: testToken, Start: StartWork{Agent: keyAgentB}})

	starts := r.starts(from)
	if len(starts) != 1 || starts[0].Method != "Spawn" {
		t.Fatalf("the retry for %s made %s; want one Spawn", keyAgentB, startsText(starts))
	}
	if built := r.specs.last(t); built.Generation != starts[0].Spec.Generation || built.SessionLost != "" {
		t.Errorf("the spawn for %s was built at generation %d with SessionLost %q; want the spawn's, at %d, with no cause: the session lost was %s's",
			keyAgentB, built.Generation, built.SessionLost, starts[0].Spec.Generation, stepAgentA)
	}
	if got := r.claim(); got.SessionAgent != keyAgentB || got.Abandoned.Agent != stepAgentA || !got.Abandoned.OfAnotherAgent(got.SessionAgent) {
		t.Fatalf("the claim records the agent %q of its session and the lost session %+v; want %s's, and %s lost as %s's, another agent's",
			got.SessionAgent, got.Abandoned, keyAgentB, idSession, stepAgentA)
	}
	r.registerFresh()
	base := len(r.prompts())

	r.must(RequestDeliver{Claim: testToken, Task: "Continue Workflow. Issue: LEGION-209. Phase: implementing."})

	first := r.wantPrompts(base + 1)[base].Message
	if !strings.Contains(first, strconv.Quote(idSession)) {
		t.Errorf("the first task of %s does not name %s, the session of the agent before:\n%s", keyAgentB, idSession, first)
	}
	if !strings.Contains(first, "You are a new agent on this step") {
		t.Errorf("the first task of %s does not say it is a new agent on this step:\n%s", keyAgentB, first)
	}
}

func TestARefusedAdmissionLeavesTheClaimsSessionWhereItWas(t *testing.T) {
	t.Parallel()
	for _, tc := range []struct {
		name  string
		stop  func(h *harness)
		start Event
	}{
		{
			name: "the rule's resume for another agent",
			stop: func(h *harness) {
				h.must(RequestEnd{Claim: h.token, Reason: "its task was stopped"})
			},
			start: RequestSpawn{Claim: testToken, Start: StartWork{Agent: keyAgentB}},
		},
		{
			name:  "the retry for another agent",
			stop:  func(h *harness) { h.must(RequestStop{Claim: h.token, By: AskedByOperator}) },
			start: RequestRetry{Claim: testToken, Start: StartWork{Agent: keyAgentB}},
		},
		{
			name:  "the retry that asks for a new session",
			stop:  func(h *harness) { h.must(RequestStop{Claim: h.token, By: AskedByOperator}) },
			start: RequestRetry{Claim: testToken, FreshSession: true},
		},
	} {
		t.Run(tc.name, func(t *testing.T) {
			store := &epochStore{epoch: 1}
			c := queuedClaim()
			c.SessionAgent = stepAgentA
			h := lifecycleHarness(t, store, c)
			h.reach(StateIdle)
			tc.stop(h)
			stopped := h.claim().State
			store.reserved = true

			if err := h.handle(tc.start); !errors.Is(err, treelifecycle.ErrCleanupReserved) {
				t.Fatalf("the start while the tree's cleanup is reserved = %v, want the reservation's refusal", err)
			}
			for _, got := range []struct {
				where string
				claim Claim
			}{{"the machine", h.claim()}, {"the store", h.store.load(h.token)}} {
				if got.claim.State != stopped || got.claim.Session != session || got.claim.SessionAgent != stepAgentA || got.claim.Abandoned != (AbandonedSession{}) {
					t.Fatalf("after the refused start %s holds the claim %s in session %q of agent %q, abandoned %+v; want it %s in session %q of agent %q, nothing abandoned",
						got.where, got.claim.State, got.claim.Session, got.claim.SessionAgent, got.claim.Abandoned, stopped, session, stepAgentA)
				}
			}

			store.reserved = false
			spawns, resumes := len(h.calls("Spawn")), len(h.calls("Resume"))
			// A stop by a person or the controller holds against a spawn, a queued start (spec R36), so the
			// agent's own start after the cleanup is then a retry asked after the stop, which lifts it.
			var own Event = RequestRetry{Claim: testToken, Start: StartWork{Agent: stepAgentA}}
			if stopped == StateQueued && !h.claim().StopHolds() {
				own = RequestSpawn{Claim: testToken, Start: StartWork{Agent: stepAgentA}}
			}
			h.must(own)
			if spawned, resumed := len(h.calls("Spawn"))-spawns, len(h.calls("Resume"))-resumes; spawned != 0 || resumed != 1 || h.claim().Session != session {
				t.Fatalf("the agent's own start after the cleanup made %d spawns and %d resumes in session %q, want its session %q resumed",
					spawned, resumed, h.claim().Session, session)
			}
		})
	}
}

func TestReviveLeavesAnotherAgentsSessionWhoeverCallsIt(t *testing.T) {
	t.Parallel()
	for _, tc := range []struct {
		name  string
		agent plan.AgentID
		fresh bool
	}{
		{name: "a start for another agent", agent: keyAgentB, fresh: true},
		{name: "control: a start for the agent of the session", agent: stepAgentA},
	} {
		t.Run(tc.name, func(t *testing.T) {
			c := queuedClaim()
			c.SessionAgent = stepAgentA
			h := newHarnessOf(t, c)
			h.reach(StateIdle)
			h.must(RequestEnd{Claim: h.token, Reason: "its task was stopped"})
			h.wantState(StateQueued)
			spawns, resumes := len(h.calls("Spawn")), len(h.calls("Resume"))

			if err := h.insideDecision(h.m, func() error {
				return h.m.revive(h.ctx, "a decision that runs nothing at the admission", false, true, nil, StartWork{Agent: tc.agent}, reviveSession{}, nil)
			}); err != nil {
				t.Fatalf("revive for %s = %v, want the claim brought back", tc.agent, err)
			}

			got := h.claim()
			spawned, resumed := len(h.calls("Spawn"))-spawns, len(h.calls("Resume"))-resumes
			if tc.fresh {
				if spawned != 1 || resumed != 0 || got.Session != "" || got.Abandoned.Session != session {
					t.Fatalf("revive for %s of a claim whose session is %s's made %d spawns and %d resumes, the claim recording session %q and abandoned %q; want one spawn of a new session and %q left behind",
						tc.agent, stepAgentA, spawned, resumed, got.Session, got.Abandoned.Session, session)
				}
			} else if spawned != 0 || resumed != 1 || got.Session != session {
				t.Fatalf("revive for %s of a claim whose session is its own made %d spawns and %d resumes, the claim recording session %q; want the session %q resumed",
					tc.agent, spawned, resumed, got.Session, session)
			}
			if got.SessionAgent != tc.agent {
				t.Fatalf("the claim records the agent %q of its session, want %q", got.SessionAgent, tc.agent)
			}
		})
	}
}

func TestTheHandOverForAnotherAgentIsWrittenAtTheAdmission(t *testing.T) {
	t.Parallel()
	releasedOfA := func() Claim {
		c := queuedClaim()
		c.State, c.Generation = StateQueued, 1
		c.Session, c.SessionFile, c.SessionAgent = session, sessionFile, stepAgentA
		return c
	}
	endedTells := EndedWork{Cause: "a turn the operator's stop cut off", Generation: 1, Turn: true, TaskTurn: true}
	refusedRun := []TurnOutcome{{Generation: 1, Sequence: 1, Refused: true, Message: "overloaded"}}
	bootRelaunch := func(t *testing.T, h *harness, s *refusingStore) {
		s.refuseWhere(nil)
		fresh, quiet := h.rowMachine()
		defer quiet()
		if err := fresh.Handle(h.ctx, RequestSpawn{Claim: h.token, Unfinished: true}); err != nil {
			t.Fatalf("the boot's relaunch of the released launch = %v, want it launched", err)
		}
	}
	startForB := func(h *harness) Event { return RequestSpawn{Claim: h.token, Start: StartWork{Agent: keyAgentB}} }
	probeRelaunch := func(t *testing.T, h *harness, s *refusingStore) {
		s.refuseWhere(nil)
		h.advance(testProbe)
		if err := h.handle(startForB(h)); err != nil {
			t.Fatalf("the start asked again after the refused write = %v, want it launched", err)
		}
	}
	wantHandOverToB := func(t *testing.T, s Claim) {
		if s.Session != "" || s.SessionAgent != keyAgentB || s.Abandoned.Session != session || s.Abandoned.Agent != stepAgentA {
			t.Fatalf("the row records session %q of agent %q, abandoned %+v; want no session, agent %s, and %q left behind as %s's",
				s.Session, s.SessionAgent, s.Abandoned, keyAgentB, session, stepAgentA)
		}
	}
	for _, tc := range []struct {
		name     string
		claim    func() Claim
		request  func(h *harness) Event
		relaunch func(t *testing.T, h *harness, s *refusingStore)
		wantRow  func(t *testing.T, s Claim)
	}{
		{
			name:     "a start for another agent, relaunched after a refused launching write",
			claim:    releasedOfA,
			request:  startForB,
			relaunch: probeRelaunch,
			wantRow:  wantHandOverToB,
		},
		{
			name:     "a start for another agent, relaunched by the daemon's boot",
			claim:    releasedOfA,
			request:  startForB,
			relaunch: bootRelaunch,
			wantRow:  wantHandOverToB,
		},
		{
			name: "a start for another agent carries the ended work, the refused-turn run and the resume mark whole",
			claim: func() Claim {
				c := releasedOfA()
				c.EndedWork, c.ProviderErrorRun, c.TurnOutcomes, c.SessionRun = endedTells, 4, refusedRun, SessionRun{Ends: 1}
				c.AgentResumeGeneration = 5
				return c
			},
			request:  startForB,
			relaunch: probeRelaunch,
			wantRow: func(t *testing.T, s Claim) {
				if !s.EndedWork.Told || s.ProviderErrorRun != 0 || len(s.TurnOutcomes) != 0 || s.SessionRun.Ends != 0 || s.AgentResumeGeneration != 0 {
					t.Fatalf("the row tells %t, keeps %d provider errors, %d turns, a session run ending %d launches and resume mark %d; want %s told nothing of %s's work and its session's records cleared",
						s.EndedWork.Told, s.ProviderErrorRun, len(s.TurnOutcomes), s.SessionRun.Ends, s.AgentResumeGeneration, keyAgentB, stepAgentA)
				}
			},
		},
		{
			name: "a fresh-session retry through a refused launching write",
			claim: func() Claim {
				c := releasedOfA()
				c.State, c.Generation, c.Budgets.LaunchFailures = StateQueued, 3, 2
				c.EndedWork = endedTells
				return c
			},
			request: func(h *harness) Event {
				return RequestAskedRetry{Claim: h.token, FreshSession: true, By: AskedByOperator}
			},
			wantRow: func(t *testing.T, s Claim) {
				if s.Session != "" || !s.EndedWork.Told || s.Abandoned.Session != session {
					t.Fatalf("the row of the fresh-session retry records session %q, tells %t, abandoned %q; want no session, the ended work told, and %q left behind",
						s.Session, s.EndedWork.Told, s.Abandoned.Session, session)
				}
			},
		},
		{
			name:    "a never-launched claim records the agent its start names",
			claim:   queuedClaim,
			request: startForB,
			wantRow: func(t *testing.T, s Claim) {
				if s.SessionAgent != keyAgentB || s.Session != "" || s.Abandoned.Session != "" {
					t.Fatalf("the never-launched claim's row records agent %q, session %q, abandoned %q; want agent %s, no session, none abandoned",
						s.SessionAgent, s.Session, s.Abandoned.Session, keyAgentB)
				}
			},
		},
	} {
		t.Run(tc.name, func(t *testing.T) {
			h, s := refusingHarness(t, tc.claim())
			resumes, spawns := h.startsSoFar()
			s.refuseWhere(func(method string, c Claim) bool { return method == "PutClaim" && c.State == StateLaunching })

			if err := h.handle(tc.request(h)); !errors.Is(err, s.err) {
				t.Fatalf("the request whose launching write the store refused = %v, want the store's refusal", err)
			}
			tc.wantRow(t, h.store.load(h.token))

			if tc.relaunch != nil {
				tc.relaunch(t, h, s)
				if gotSpawns, gotResumes := len(h.calls("Spawn"))-spawns, len(h.calls("Resume"))-resumes; gotSpawns != 1 || gotResumes != 0 {
					t.Fatalf("the relaunch made %d spawns and %d resumes, want one spawn of a session of its own and no resume of a session left behind", gotSpawns, gotResumes)
				}
			}
		})
	}
}

func TestAnotherAgentsReasonForLeavingASessionWinsOverANewSessions(t *testing.T) {
	t.Parallel()
	c := queuedClaim()
	c.SessionAgent = stepAgentA
	h := newHarnessOf(t, c)
	h.reach(StateIdle)
	h.must(RequestStop{Claim: h.token, By: AskedByOperator})
	h.wantState(StateQueued)

	h.must(RequestRetry{Claim: h.token, FreshSession: true, Start: StartWork{Agent: keyAgentB}})

	if why := h.claim().Abandoned.Why; !strings.Contains(why, string(keyAgentB)) || !strings.Contains(why, string(stepAgentA)) {
		t.Fatalf("the abandoned session is recorded under %q, want the reason that %s was started for %s's session", why, keyAgentB, stepAgentA)
	}
}
