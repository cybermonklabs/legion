import Cores.Workflow.StartAgentRelease

/-!
# A fact's close leaves no held start whose agent is free (INFRA-6532's held release)

The close of a fact is the engine's settle of each issue the fact touched (`SettleFact`,
`workflow/run_end.go`): the core's `Settle` of the issue, whose carriers write the engine's moves it decides, among
them the start of each task its settle made ready (`runReady` → `StartReady`, `corerun/workflowcore/carry.go`); then
each start the settle handed the core is given (`giveStarts`): the `SettleStart` of its place, then the `Start`, which
the core decides as an `AwaitAgent`; and the hand-on of the agents the fact freed, `AgentAvailable` at the issue's
generation.

At #10082's head 1b239bf6 the hand-on runs between the settle and the hand-offs: `Events.Settle`
(`corerun/workflowcore/events.go:65-81`) applies the settle (`:74`) and then `agent_available` (`:77`), and
`SettleFact` gives the starts the settle made after it (`run_end.go:187` the `Settle`, `:194` `giveStarts("")`). A task
the settle starts stands at its step running, waiting for nothing, until its start is given, so the next load reads its
step among the running steps (`pods/pods.go:390`): the hand-on finds its agent held, and keeps a held start of that
agent waiting. The start, given after it, finds that held start an earlier waiter of its agent and waits behind it
(`awaitAgent`, `core/workflow/agent_wait.go`), which frees the agent; no hand-on follows, so the held start waits for an
agent no running step holds until its own work point (G1On10082's `held_release_test.go:180` on #10082).
`Faults/HeldReleaseEarly.lean` plants that order and refutes it.

This step moves the hand-on after the hand-offs, as main's settle hands agents on after its starts (`handOnAgents`
after `settleAttestations`, `run_end.go:134-140` at main 6ad3bb3e): `closeFact` is the settle, the engine's writes,
each hand-off, then the hand-on. A start handed in the settle still waits behind every held start of its agent
(`startBusy` reads every wait of the current generation that is not stale, `Step.lean`'s `agentBusyUnder`), so it
overtakes none of them.

- `agent_available_none_ready`: an agent-available fact of the state's generation, over an issue that does not linger
  and a state that keeps the loader's contracts (`LoadContract`), leaves no held start that may start (`StartReady`):
  no held start waits for an agent that no running step holds while no earlier held start waits for it.
- `close_releases_held` (`ReleasesHeld closeFact`): at the close of every fact whose hand-offs leave such a record, no
  held start is left that may start.
- `close_starts_earliest`: the close starts the first held start that may start, in the queue of the record the
  hand-offs leave (`Close` `started` among the close's effects).
- `Witness.fixed_releases`, `Witness.fixed_starts_a`: the case of G1On10082's test, closed in this order: `a`'s held
  start for `x` starts, and `u`, which the settle started, waits behind it.

The contracts are the loader's (`corerun/workflowcore/load.go`, `settle_inputs.go`): every event loads the record
afresh, so the hand-on reads a loaded state. `WaitersRunNothing`: the running agents are the running steps that wait
for nothing (`load.go:101-109`, `pods.go:377-390`), so no task that waits for its agent occupies one.
`OneHeldStartPerTask`: of two held starts neither stale, the tasks differ; the loader reads one wait per task row, by
its mark (`settle_inputs.go:105-148`), and every other open start obligation is of a step that no longer waits
(`:149-160`), and the core withdraws a task's earlier waits before it holds a start (`waitAgent`'s `mootAgentTask`).

Ported from LEGION's HeldReleaseFix (216cc20f on #10082's line, `HeldRelease.lean`) onto this copy: a start's merge
cases read the issue's own pull request (`StartFrom`'s `mergedBase`), and the four lemmas this module read from
`LegacyWaits.lean` (`startedClose`, `startFrom_effects`, `startPass_keeps`, `startPass_reaches`), a module this copy
does not hold, are below, word for word but the merge case.
-/

namespace Workflow.HeldRelease

open Workflow StartAgent StartAgentStep StartAgentRelease

set_option linter.unusedSimpArgs false

/-! ## The close of a fact -/

/-- The core's `Settle` of the issue, then `mid`, the engine's writes the next event loads: the starts the settle's
carriers make of the tasks it made ready (`runReady`), and the start of the next change (`changeAfterRunEnds`). -/
def settled (s : State) («at» : Core.Time) (mid : State → State) : State × List Effect :=
  let a := step s (NewSettle «at»)
  (mid a.1, a.2)

/-- One start the fact handed the core, given (`giveStarts`): the settle of its place (`SettleStart`, entry 0 and no
role, `run_end.go:345`), then the start (`Start`, the core's `AwaitAgent`, `:351-352`). -/
def give (o : State × List Effect) («at» : Core.Time) (h : Owe) : State × List Effect :=
  let a := step o.1 (NewSettleStartAgain «at» h.task h.place 0 "")
  let b := step a.1 (NewAwaitAgent «at» h)
  (b.1, o.2 ++ a.2 ++ b.2)

/-- Each start the fact handed the core, given in the order the fact made them. -/
def gives (o : State × List Effect) («at» : Core.Time) : List Owe → State × List Effect
  | [] => o
  | h :: hs => gives (give o «at» h) «at» hs

/-- The hand-on of the agents the fact freed: `AgentAvailable` at the issue's generation as the record holds it. -/
def handOn (o : State × List Effect) («at» : Core.Time) : State × List Effect :=
  let a := step o.1 (NewAgentAvailable «at» o.1.generation)
  (a.1, o.2 ++ a.2)

/-- The record the fact's hand-offs leave: its settle, the engine's writes, then each start it handed, given. -/
def handed (s : State) («at» : Core.Time) (mid : State → State) (hs : List Owe) : State × List Effect :=
  gives (settled s «at» mid) «at» hs

/-- The close of a fact in this step's order: the settle, the engine's writes, each hand-off, then the hand-on. -/
def closeFact (s : State) («at» : Core.Time) (mid : State → State) (hs : List Owe) : State × List Effect :=
  handOn (handed s «at» mid hs) «at»

/-! ## The loader's contracts -/

/-- Of two held starts the state keeps, neither stale, the tasks differ. -/
def OneHeldStartPerTask (s : State) : Prop :=
  s.agentWaiters.Pairwise (fun a b => staleWait s a = "" → staleWait s b = "" → a.task ≠ b.task)

instance (s : State) : Decidable (OneHeldStartPerTask s) := by unfold OneHeldStartPerTask; infer_instance

/-- No running agent is of a task whose step waits for its agent. -/
def WaitersRunNothing (s : State) : Prop :=
  ∀ o ∈ s.runningAgents, (taskWithId s o.task).all (fun t => t.wait != WaitAgent) = true

instance (s : State) : Decidable (WaitersRunNothing s) := by unfold WaitersRunNothing; infer_instance

/-- The loader's contracts the hand-on reads. -/
def LoadContract (s : State) : Prop := OneHeldStartPerTask s ∧ WaitersRunNothing s

instance (s : State) : Decidable (LoadContract s) := by unfold LoadContract; infer_instance

/-- The guarantee over a close: at the close of every fact whose hand-offs leave a record of an issue that does not
linger and that keeps the loader's contracts, no held start is left that may start. -/
def ReleasesHeld (close : State → Core.Time → (State → State) → List Owe → State × List Effect) : Prop :=
  ∀ (s : State) («at» : Core.Time) (mid : State → State) (hs : List Owe),
    (handed s «at» mid hs).1.lingers = false → LoadContract (handed s «at» mid hs).1 →
      ∀ j, ¬ StartReady (close s «at» mid hs).1 j

/-! ## The tasks a start leaves -/

theorem taskWithId_id {s : State} {id : String} {t : Task} (h : taskWithId s id = some t) : t.id = id := by
  unfold taskWithId at h
  have hp := _root_.List.find?_some h
  exact beq_iff_eq.mp hp

theorem tasks_map_id {s s' : State} {x : String} {X : Task} (hf : (taskIndex s.tasks x).2 = true)
    (ht : s'.tasks = s.tasks.set (taskIndex s.tasks x).1 X) (hX : X.id = x) :
    s'.tasks.map (·.id) = s.tasks.map (·.id) := by
  obtain ⟨-, hid⟩ := taskIndex_found_proof hf
  rw [ht]
  exact map_id_set (by rw [hid, hX])

/-- The task put in at the index of the first task of id `x`, of that id, is the task of `x`. -/
theorem taskWithId_set_self {s s' : State} {x : String} {X : Task} (hf : (taskIndex s.tasks x).2 = true)
    (ht : s'.tasks = s.tasks.set (taskIndex s.tasks x).1 X) (hX : X.id = x) : taskWithId s' x = some X := by
  obtain ⟨hlt, -⟩ := taskIndex_found_proof hf
  rw [taskWithId_eq, taskIndex_map (tasks_map_id hf ht hX), hf, ite_eq_left rfl, ht]
  simp [List.getD_eq_getElem?_getD, hlt]

/-- The task of every other id is as it was. -/
theorem taskWithId_set_ne {s s' : State} {x id : String} {X : Task} (hf : (taskIndex s.tasks x).2 = true)
    (ht : s'.tasks = s.tasks.set (taskIndex s.tasks x).1 X) (hX : X.id = x) (hne : id ≠ x) :
    taskWithId s' id = taskWithId s id := by
  obtain ⟨-, hid⟩ := taskIndex_found_proof hf
  rw [taskWithId_eq, taskWithId_eq, taskIndex_map (tasks_map_id hf ht hX)]
  cases hg : (taskIndex s.tasks id).2
  · rfl
  · obtain ⟨-, hid'⟩ := taskIndex_found_proof hg
    have hne' : (taskIndex s.tasks x).1 ≠ (taskIndex s.tasks id).1 := by
      intro he
      rw [he, hid'] at hid
      exact hne hid
    simp only [ite_eq_left rfl, ht, List.getD_eq_getElem?_getD, List.getElem?_set_ne hne']

theorem mem_set_of_ne {l : List Task} {u X : Task} {ti : Nat} (hu : u ∈ l) (hne : u ≠ l.getD ti default) :
    u ∈ l.set ti X := by
  obtain ⟨j, hj, rfl⟩ := List.getElem_of_mem hu
  have hji : ti ≠ j := by
    intro he
    subst he
    exact hne (by simp [List.getD_eq_getElem?_getD, hj])
  exact List.mem_iff_getElem.mpr ⟨j, by simpa using hj, by simp [List.getElem_set_ne hji]⟩

/-! ## What a start reads, beside its own task -/

theorem wantsWait_congr {s s' : State} (ha : s'.ownArchitect = s.ownArchitect) (t : Task) (w : AgentWaiter) :
    WantsWait s' t w = WantsWait s t w := by
  unfold WantsWait claimOf
  rw [ha]

/-- A held start of a task whose step waits for nothing, or which the state does not hold, is stale. -/
theorem keepsWait_of_fresh {s : State} {w : AgentWaiter} {t : Task} (h : staleWait s w = "")
    (ht : taskWithId s w.task = some t) : KeepsWaitAt t w.place := by
  unfold staleWait at h
  rw [ht] at h
  by_cases hg : w.generation ≠ s.generation
  · rw [ite_eq_left hg] at h
    exact absurd h (by decide)
  · rw [ite_eq_right hg] at h
    by_cases hk : KeepsWaitAt t w.place
    · exact hk
    · simp only [hk, not_false_eq_true, ↓reduceIte] at h
      exact absurd h (by decide)

theorem staleWait_congr {s s' : State} {w : AgentWaiter} (hg : s'.generation = s.generation)
    (ht : taskWithId s' w.task = taskWithId s w.task) (ha : s'.ownArchitect = s.ownArchitect) :
    staleWait s' w = staleWait s w := by
  unfold staleWait
  rw [hg, ht]
  cases taskWithId s w.task with
  | none => rfl
  | some t => simp only [wantsWait_congr ha t w]

theorem waitAgentOf_congr {s s' : State} {x : String} {w : AgentWaiter}
    (ht : taskWithId s' w.task = taskWithId s w.task) (hk : s'.runningAgentsKnown = s.runningAgentsKnown)
    (hR : PutAgents s.runningAgents s'.runningAgents x) (hne : w.task ≠ x) : WaitAgentOf s' w = WaitAgentOf s w := by
  unfold WaitAgentOf
  rw [ht]
  cases hw : taskWithId s w.task with
  | none => rfl
  | some t =>
    have hid : t.id = w.task := taskWithId_id hw
    simp only
    unfold startIdentity
    rw [hk, hR.find? (p := fun o => o.task == t.id && o.place == t.«at» && o.claimAgent != "") (fun y hy => by
      simp [hy, hid, Ne.symm hne])]

/-- A start adds a running step and frees none: every task another task runs under before it still runs under it. -/
theorem runsUnder_mono {s s' : State} {x except : String} {a : AgentIdentity} {ti : Nat} {X : Task}
    (hk : s'.runningAgentsKnown = s.runningAgentsKnown) (ha : s'.ownArchitect = s.ownArchitect)
    (ht : s'.tasks = s.tasks.set ti X) (hT : (s.tasks.getD ti default).wait = WaitAgent)
    (hR : PutAgents s.runningAgents s'.runningAgents x) (hfree : ∀ o ∈ s.runningAgents, o.task ≠ x)
    (h : RunsUnder s except a) : RunsUnder s' except a := by
  have hc : ∀ (u : Task) (p : Int64), claimOf s' u p = claimOf s u p := by
    intro u p
    unfold claimOf
    rw [ha]
  unfold RunsUnder at h ⊢
  rw [hk]
  by_cases hkn : s.runningAgentsKnown = true
  · rw [ite_eq_left hkn] at h ⊢
    obtain ⟨o, ho, h1, h2, h3⟩ := h
    exact ⟨o, hR.keep ho (hfree o ho), h1, h2, h3⟩
  · rw [ite_eq_right hkn] at h ⊢
    obtain ⟨u, hu, h1, h2, h3, h4, h5, h6, h7, h8⟩ := h
    refine ⟨u, ?_, h1, h2, h3, h4, h5, h6, h7, by rw [hc]; exact h8⟩
    rw [ht]
    refine mem_set_of_ne hu fun he => ?_
    rw [← he, h4] at hT
    exact absurd hT (by decide)

/-! ## A start keeps every held start before it from starting -/

/-- What a start of the held start `i` of `s` leaves (`StartFrom`): the waits but its own, the issue's generation, its
architect and snapshot flag as they were; the task of `x`, the start's, put in at its index with that id and waiting
for nothing; and the running agents with at most one occupant of `x` put in. -/
structure StartFrame (s s' : State) (i : Nat) (x : String) (X : Task) : Prop where
  gen : s'.generation = s.generation
  arch : s'.ownArchitect = s.ownArchitect
  known : s'.runningAgentsKnown = s.runningAgentsKnown
  waiters : s'.agentWaiters = s.agentWaiters.take i ++ s.agentWaiters.drop (i + 1)
  found : (taskIndex s.tasks x).2 = true
  tasks : s'.tasks = s.tasks.set (taskIndex s.tasks x).1 X
  id : X.id = x
  wait : X.wait = ""
  agents : PutAgents s.runningAgents s'.runningAgents x

theorem ready_lt {s : State} {i : Nat} (h : StartReady s i) : i < s.agentWaiters.length := by
  refine Nat.lt_of_not_le fun hge => h.1 ?_
  rw [List.getD_eq_getElem?_getD, List.getElem?_eq_none hge]
  rfl

theorem ready_found {s : State} {i : Nat} (h : StartReady s i) :
    (taskIndex s.tasks (s.agentWaiters.getD i default).task).2 = true :=
  invalidAgentWait_found ((staleWait_eq _ _).symm.trans h.2.2.1)

set_option maxHeartbeats 4000000 in
/-- Each way a start ends leaves its frame. -/
theorem StartFrom.startFrame {B : Stepping} {i : Nat} {s' : State} {effs : List Effect} (h : StartFrom B i s' effs)
    (hi : StartReady B.s i) : ∃ X, StartFrame B.s s' i (B.s.agentWaiters.getD i default).task X := by
  have hf := ready_found hi
  obtain ⟨-, hid⟩ := taskIndex_found_proof hf
  unfold StartFrom at h
  dsimp only at h
  obtain ⟨h1, h2, h3, h4⟩ := h
  generalize hT : B.s.tasks.getD (taskIndex B.s.tasks (B.s.agentWaiters.getD i default).task).1 default = T
    at h1 h2 h3 h4 hid
  rcases hr : (retroHoldOf B.s { T with wait := "" }).2 with _ | _
  · rcases ht : ((stepAt T T.«at»).1.phase == Merging && takesMergeAtMove B.s
        (if HoldPoint { T with wait := "" } then { T with wait := "", retroHeldTold := [] }
          else { T with wait := "" })) with _ | _
    · rcases hm : ((stepAt T T.«at»).1.phase == Merging && B.s.pullRequest.state == PullRequestMerged &&
          B.s.pullRequest.mergedIntoIssueBase) with _ | _
      · obtain ⟨hs, -⟩ := h4 hr ht hm
        subst hs
        refine ⟨_, rfl, rfl, rfl, rfl, hf, rfl, ?_, ?_, ?_⟩
        · show (if _ then _ else _ : Task).id = _
          split <;> exact hid
        · show (if _ then _ else _ : Task).wait = _
          split <;> rfl
        · rcases startedAgents_cases B.s T (stepAt T T.«at»).1 (B.s.agentWaiters.getD i default).claim with
            he | ⟨v, hv, he⟩
          · exact Or.inl he
          · exact Or.inr ⟨v, hv.trans hid, he⟩
      · obtain ⟨hs, -⟩ := h3 hr ht hm
        subst hs
        refine ⟨_, rfl, rfl, rfl, rfl, hf, rfl, ?_, ?_, Or.inl rfl⟩
        · show (if _ then _ else _ : Task).id = _
          split <;> exact hid
        · show (if _ then _ else _ : Task).wait = _
          split <;> rfl
    · obtain ⟨hs, -⟩ := h2 hr ht
      subst hs
      refine ⟨_, rfl, rfl, rfl, rfl, hf, rfl, ?_, ?_, Or.inl rfl⟩
      · show (if _ then _ else _ : Task).id = _
        split <;> exact hid
      · show (if _ then _ else _ : Task).wait = _
        split <;> rfl
  · obtain ⟨hs, -⟩ := h1 hr
    subst hs
    refine ⟨_, rfl, rfl, rfl, rfl, hf, rfl, hid, rfl, ?_⟩
    rcases heldRetroAgents_cases B.s T with he | ⟨v, hv, he⟩
    · exact Or.inl he
    · exact Or.inr ⟨v, hv.trans hid, he⟩

theorem getD_erase_lt {l : List AgentWaiter} {i k : Nat} (hk : k < i) (hi : i < l.length) :
    (l.take i ++ l.drop (i + 1)).getD k default = l.getD k default := by
  have hlt : k < (l.take i).length := by rw [List.length_take]; omega
  rw [List.getD_eq_getElem?_getD, List.getElem?_append_left hlt, List.getElem?_take_of_lt hk,
    ← List.getD_eq_getElem?_getD]

theorem take_erase_le {l : List AgentWaiter} {i k : Nat} (hk : k ≤ i) (hi : i < l.length) :
    (l.take i ++ l.drop (i + 1)).take k = l.take k := by
  rw [List.take_append_of_le_length (by rw [List.length_take]; omega), List.take_take, Nat.min_eq_left hk]

/-- The task of a ready held start waits for its agent. -/
theorem ready_waits {s : State} {i : Nat} {x : String} (hi : StartReady s i)
    (hx : (s.agentWaiters.getD i default).task = x) :
    taskWithId s x = some (s.tasks.getD (taskIndex s.tasks x).1 default) ∧
      (s.tasks.getD (taskIndex s.tasks x).1 default).wait = WaitAgent := by
  have hf : (taskIndex s.tasks x).2 = true := hx ▸ ready_found hi
  have hT : taskWithId s x = some (s.tasks.getD (taskIndex s.tasks x).1 default) := by
    rw [taskWithId_eq, ite_eq_left hf]
  exact ⟨hT, (keepsWait_of_fresh hi.2.2.1 (by rw [hx]; exact hT)).1⟩

/-- No running agent is of the task a ready held start waits for. -/
theorem free_of_ready {s : State} {i : Nat} {x : String} (hi : StartReady s i)
    (hx : (s.agentWaiters.getD i default).task = x) (hW : WaitersRunNothing s) : ∀ o ∈ s.runningAgents, o.task ≠ x := by
  intro o ho he
  obtain ⟨hT, hw⟩ := ready_waits hi hx
  have := hW o ho
  rw [he, hT] at this
  simp only [Option.all_some] at this
  rw [hw] at this
  exact absurd this (by decide)

/-- A held start of the started task is stale after the start: its task waits for nothing. -/
theorem stale_of_started {s s' : State} {i : Nat} {x : String} {X : Task} (F : StartFrame s s' i x X)
    {e : AgentWaiter} (he : e.task = x) : staleWait s' e ≠ "" := by
  intro hs
  have := (keepsWait_of_fresh hs (by rw [he]; exact taskWithId_set_self F.found F.tasks F.id)).1
  rw [F.wait] at this
  exact absurd this (by decide)

/-- The start of the ready held start `i` leaves every held start before it that could not start unable to start. -/
theorem notReady_before {s s' : State} {i k : Nat} {x : String} {X : Task}
    (hx : (s.agentWaiters.getD i default).task = x) (F : StartFrame s s' i x X) (hi : StartReady s i)
    (hP : OneHeldStartPerTask s) (hW : WaitersRunNothing s) (hk : k < i) (hn : ¬ StartReady s k) :
    ¬ StartReady s' k := by
  intro hr
  apply hn
  have hlen := ready_lt hi
  have hfree := free_of_ready hi hx hW
  have hT := (ready_waits hi hx).2
  have hwk : s'.agentWaiters.getD k default = s.agentWaiters.getD k default := by
    rw [F.waiters]; exact getD_erase_lt hk hlen
  have htask : ∀ id, id ≠ x → taskWithId s' id = taskWithId s id :=
    fun id hne => taskWithId_set_ne F.found F.tasks F.id hne
  obtain ⟨h1, h2, h3, h4, h5, h6, h7⟩ := hr
  rw [hwk] at h1 h2 h3 h4 h5 h6 h7
  have hwx : (s.agentWaiters.getD k default).task ≠ x := fun he => stale_of_started F he h3
  have hst := staleWait_congr F.gen (htask _ hwx) F.arch
  have hag := waitAgentOf_congr (htask _ hwx) F.known F.agents hwx
  refine ⟨h1, h2.trans F.gen, hst.symm.trans h3, ?_, h5, fun hrun => h6 ?_, ?_⟩
  · rw [htask _ hwx] at h4; exact h4
  · rw [hag]
    exact runsUnder_mono F.known F.arch F.tasks hT F.agents hfree hrun
  · intro e he hgen hch hfresh hrun
    have hex : e.task ≠ x := by
      intro hex
      obtain ⟨m, hm, hme⟩ := List.getElem_of_mem he
      have hmk : m < k := by rw [List.length_take] at hm; omega
      have hpair := List.pairwise_iff_getElem.mp hP m i (by omega) hlen (by omega)
      have hle : s.agentWaiters[m]'(by omega) = e := by
        rw [← hme]; simp
      have hwi : s.agentWaiters[i] = s.agentWaiters.getD i default := by
        simp [List.getD_eq_getElem?_getD, hlen]
      rw [hle, hwi] at hpair
      exact hpair hfresh hi.2.2.1 (hex.trans hx.symm)
    have he' : e ∈ s'.agentWaiters.take k := by
      rw [F.waiters, take_erase_le (Nat.le_of_lt hk) hlen]; exact he
    rw [← hag]
    refine h7 e he' (hgen.trans F.gen.symm) hch ?_ ?_
    · rw [staleWait_congr F.gen (htask _ hex) F.arch]; exact hfresh
    · rw [htask _ hex]; exact hrun

/-- A start keeps the loader's contracts. -/
theorem contract_after {s s' : State} {i : Nat} {x : String} {X : Task} (F : StartFrame s s' i x X)
    (hP : OneHeldStartPerTask s) (hW : WaitersRunNothing s) : OneHeldStartPerTask s' ∧ WaitersRunNothing s' := by
  have htask : ∀ id, id ≠ x → taskWithId s' id = taskWithId s id :=
    fun id hne => taskWithId_set_ne F.found F.tasks F.id hne
  have hself : taskWithId s' x = some X := taskWithId_set_self F.found F.tasks F.id
  have hnx : ∀ e : AgentWaiter, staleWait s' e = "" → e.task ≠ x := fun e hs he => stale_of_started F he hs
  constructor
  · unfold OneHeldStartPerTask
    rw [F.waiters, ← List.eraseIdx_eq_take_drop_succ]
    refine (hP.sublist (List.eraseIdx_sublist _ _)).imp_of_mem fun _ _ hab ha hb => ?_
    refine hab ?_ ?_
    · rw [← staleWait_congr F.gen (htask _ (hnx _ ha)) F.arch]; exact ha
    · rw [← staleWait_congr F.gen (htask _ (hnx _ hb)) F.arch]; exact hb
  · intro o ho
    by_cases hox : o.task = x
    · rw [hox, hself]
      simp [F.wait, WaitAgent]
    · rw [htask _ hox]
      exact hW o (F.agents.mem ho hox)

/-- The starting pass of an agent-available fact, from index `i` with `n` passes left, over a queue it reaches the end
of, from a stepping none of whose held starts before `i` may start, leaves no held start that may start. -/
theorem pass_none_ready :
    ∀ (n i : Nat) (B R : Stepping), StartPass none n i B R → B.s.agentWaiters.length ≤ i + n →
      (∀ k < i, ¬ StartReady B.s k) → OneHeldStartPerTask B.s → WaitersRunNothing B.s → ∀ j, ¬ StartReady R.s j
  | 0, i, B, R, h, hlen, hk, _, _ => by
    have hR : R = B := h
    subst hR
    intro j hj
    by_cases hji : j < i
    · exact hk j hji hj
    · exact absurd (ready_lt hj) (by omega)
  | n + 1, i, B, R, h, hlen, hk, hP, hW => by
    have hnames : Names none B.s i := fun _ p => absurd p (by simp)
    by_cases hr : StartReady B.s i
    · obtain ⟨s', effs, hs, hp⟩ := h.1 ⟨hr, hnames⟩
      obtain ⟨X, F⟩ := StartFrom.startFrame hs hr
      have hlt := ready_lt hr
      obtain ⟨hP', hW'⟩ := contract_after F hP hW
      refine pass_none_ready n i { s := s', effects := effs, «at» := B.«at» } R hp ?_
        (fun k hki => notReady_before rfl F hr hP hW hki (hk k hki)) hP' hW'
      show s'.agentWaiters.length ≤ i + n
      rw [F.waiters]
      simp only [List.length_append, List.length_take, List.length_drop]
      omega
    · refine pass_none_ready n (i + 1) B R (h.2 fun h' => hr h'.1) (by omega) ?_ hP hW
      intro k hki
      by_cases hki' : k < i
      · exact hk k hki'
      · have : k = i := by omega
        subst this
        exact hr

/-! ## The started close a pass reaches (from `LegacyWaits.lean` at 216cc20f) -/

/-- The `Close` `started` of the held start at index `j` of `B` that a start from `B` emits first. -/
def startedClose (B : Stepping) (j : Nat) : Effect :=
  { (default : Effect) with
    id := B.s.lastEffect + 1, kind := EffectClose
    close := { kind := "start", subject := agentWaitSubject B.s.issue (B.s.agentWaiters.getD j default),
               episode := (B.s.agentWaiters.getD j default).episode, outcome := Core.Started } }

/-- A start emits, after the effects before it, the `Close` `started` of its held start first. -/
theorem startFrom_effects {B : Stepping} {j : Nat} {s' : State} {effs : List Effect} (h : StartFrom B j s' effs) :
    ∃ rest, effs = B.effects ++ startedClose B j :: rest := by
  unfold StartFrom at h
  dsimp only at h
  obtain ⟨h1, h2, h3, h4⟩ := h
  generalize B.s.tasks.getD (taskIndex B.s.tasks (B.s.agentWaiters.getD j default).task).1 default = T at h1 h2 h3 h4
  rcases hr : (retroHoldOf B.s { T with wait := "" }).2 with _ | _
  · rcases ht : ((stepAt T T.«at»).1.phase == Merging && takesMergeAtMove B.s
        (if HoldPoint { T with wait := "" } then { T with wait := "", retroHeldTold := [] }
          else { T with wait := "" })) with _ | _
    · rcases hm : ((stepAt T T.«at»).1.phase == Merging && B.s.pullRequest.state == PullRequestMerged &&
          B.s.pullRequest.mergedIntoIssueBase) with _ | _
      · obtain ⟨-, he⟩ := h4 hr ht hm
        exact ⟨_, he⟩
      · obtain ⟨-, he⟩ := h3 hr ht hm
        exact ⟨_, he⟩
    · obtain ⟨-, he⟩ := h2 hr ht
      exact ⟨_, he⟩
  · obtain ⟨-, he⟩ := h1 hr
    exact ⟨_, he⟩

/-- A starting pass keeps every effect it starts with. -/
theorem startPass_keeps {p : Option WorkPoint} :
    ∀ (n j : Nat) (B R : Stepping), StartPass p n j B R → ∀ f ∈ B.effects, f ∈ R.effects
  | 0, _, B, R, h, f, hf => by
    have hR : R = B := h
    rw [hR]
    exact hf
  | n + 1, j, B, R, h, f, hf => by
    by_cases hr : StartReady B.s j ∧ Names p B.s j
    · obtain ⟨s', effs, hs, hp⟩ := h.1 hr
      obtain ⟨rest, he⟩ := startFrom_effects hs
      exact startPass_keeps n j _ R hp f (by show f ∈ effs; rw [he]; exact List.mem_append_left _ hf)
    · exact startPass_keeps n (j + 1) B R (h.2 hr) f hf

/-- An agent-available fact's starting pass starts the first held start that may start: its `Close` `started` is among
the pass's effects. -/
theorem startPass_reaches :
    ∀ (n i : Nat) (B R : Stepping) (j : Nat), StartPass none n i B R → i ≤ j → j < i + n →
      (∀ k, i ≤ k → k < j → ¬ StartReady B.s k) → StartReady B.s j → startedClose B j ∈ R.effects
  | 0, i, _, _, j, _, hij, hjn, _, _ => absurd hjn (by omega)
  | n + 1, i, B, R, j, h, hij, hjn, hk, hj => by
    have hnames : ∀ k, Names none B.s k := fun _ p hp => absurd hp (by simp)
    by_cases hji : j = i
    · subst hji
      obtain ⟨s', effs, hs, hp⟩ := h.1 ⟨hj, hnames j⟩
      obtain ⟨rest, he⟩ := startFrom_effects hs
      exact startPass_keeps n j _ R hp _ (by show _ ∈ effs; rw [he]; simp)
    · have hni : ¬ (StartReady B.s i ∧ Names none B.s i) := fun hr => hk i (Nat.le_refl i) (by omega) hr.1
      exact startPass_reaches n (i + 1) B R j (h.2 hni) (by omega) (by omega)
        (fun k hk1 hk2 => hk k (by omega) hk2) hj

/-! ## The guarantee -/

/-- **An agent-available fact leaves no held start that may start.** Of the state's generation, over an issue that does
not linger and a state that keeps the loader's contracts: no held start waits for an agent that no running step
holds while no earlier held start of the generation waits for it. -/
theorem agent_available_none_ready (s : State) («at» : Core.Time) (hl : s.lingers = false) (hC : LoadContract s) :
    ∀ j, ¬ StartReady (step s (NewAgentAvailable «at» s.generation)).1 j := by
  have hp := (agent_available s (NewAgentAvailable «at» s.generation) rfl rfl).2 hl
  obtain ⟨hP, hW⟩ := hC
  refine pass_none_ready _ 0 _ _ hp (by omega) (fun k hk => absurd hk (Nat.not_lt_zero k)) ?_ hW
  exact hP.sublist List.filter_sublist

/-- **At a fact's close no held start is left that may start** (`ReleasesHeld`): the hand-on runs after every
hand-off of the close, over the record they leave. -/
theorem close_releases_held : ReleasesHeld closeFact := fun _ «at» _ _ hl hC =>
  agent_available_none_ready _ «at» hl hC

/-- The close starts the first held start that may start in the queue the hand-on reconciles from the record the
hand-offs leave: its `Close` `started` is among the close's effects. -/
theorem close_starts_earliest (s : State) («at» : Core.Time) (mid : State → State) (hs : List Owe)
    (hl : (handed s «at» mid hs).1.lingers = false) (j : Nat)
    (hj : StartReady (reconciled (handed s «at» mid hs).1 «at»).s j)
    (hfirst : ∀ k < j, ¬ StartReady (reconciled (handed s «at» mid hs).1 «at»).s k) :
    startedClose (reconciled (handed s «at» mid hs).1 «at») j ∈ (closeFact s «at» mid hs).2 := by
  have hp := (agent_available (handed s «at» mid hs).1
    (NewAgentAvailable «at» (handed s «at» mid hs).1.generation) rfl rfl).2 hl
  exact List.mem_append_right _ (startPass_reaches _ 0 _ _ j hp (Nat.zero_le j)
    (by rw [Nat.zero_add]; exact ready_lt hj) (fun k _ hk => hfirst k hk) hj)

/-! ## G1On10082's case, closed in this order -/

namespace Witness

/-- One implementer step, of logical agent `x`, under `claim`. -/
def xLine (claim : String) : List LineStep :=
  [{ (default : LineStep) with phase := Implementing, role := Implementer, claim, implements := true, agent := "x" }]

def xTask (id claim : String) (state : TaskState) («at» : Int64) : Task :=
  { (default : Task) with id, line := xLine claim, «at», state }

/-- The start of task `task`'s implementer step at place 1, under `claim`. -/
def startOf (task claim : String) : Owe :=
  { (default : Owe) with claim, role := Implementer, task, place := 1, phase := Implementing }

/-- `a` and `h` at their steps, `h`'s holding `x` in the loader's snapshot; `u` waits, not started. -/
def hHolds : State :=
  { (default : State) with
    issue := "L-208", tree := "L-208", generation := 3, owner := "L-208/architect", runningAgentsKnown := true,
    tasks := [xTask "a" "ia" TaskRunning 1, xTask "h" "ih" TaskRunning 1, xTask "u" "iu" "waiting" 0],
    runningAgents := [{ task := "h", place := 1, agent := "x", claimAgent := "ih", childrenHeld := false }] }

/-- `a`'s start, found busy at 100 while `h`'s step holds `x`: the core holds it (episode 1). -/
def heldA : State := (step hHolds (NewAwaitAgent 100 (startOf "a" "ia"))).1

/-- `h`'s step has left `x` with no fact of the issue: `h` done, and the snapshot holds no running step. -/
def before : State :=
  { heldA with
    tasks := heldA.tasks.map fun t => if t.id == "h" then { t with state := TaskDone } else t,
    runningAgents := [] }

/-- The start the settle makes of `u` (`runReady` → `StartReady`): `u` at its step, running, waiting for nothing, which
the next load reads among the running steps (`pods.go:390`). Its start is handed to the core (`uStart`). -/
def startU (s : State) : State :=
  { s with
    tasks := s.tasks.map fun t => if t.id == "u" then { t with state := TaskRunning, «at» := 1, wait := "" } else t,
    runningAgents := put s.runningAgents
      { task := "u", place := 1, agent := "x", claimAgent := "iu", childrenHeld := false } byTask }

/-- `u`'s start, as the settle hands it to the core. -/
def uStart : Owe := startOf "u" "iu"

/-- The control's write: `u` at its step waiting for the join of its needs, which the next load reads as no running
step, and which hands no start (`effects_starts.go:137-138`: a step that waits for its join waits before its
hand-off). -/
def joinU (s : State) : State :=
  { s with tasks := s.tasks.map fun t => if t.id == "u" then { t with state := TaskRunning, «at» := 1, wait := WaitJoin } else t }

/-- Whether `effs` close the held start of episode `episode` `started`. -/
def startsEpisode (effs : List Effect) (episode : Int64) : Bool :=
  effs.any fun f => f.kind == EffectClose && f.close.kind == "start" && f.close.episode == episode &&
    f.close.outcome == Core.Started

end Witness

open Witness

/-- The case: `a` holds its start for `x` (episode 1) before the fact; the record the close's hand-off leaves holds
`a`'s and `u`'s held starts, `a` first, no running step, and keeps the loader's contracts. Closed in this order, the
close starts `a` (its `Close` `started`, its owe), and `u` waits behind it. -/
theorem fixed_starts_a :
    before.agentWaiters.map (fun w => (w.task, w.episode)) = [("a", 1)] ∧
    (handed before 300 startU [uStart]).1.agentWaiters.map (·.task) = ["a", "u"] ∧
    (handed before 300 startU [uStart]).1.runningAgents = [] ∧
    (handed before 300 startU [uStart]).1.lingers = false ∧ LoadContract (handed before 300 startU [uStart]).1 ∧
    startsEpisode (closeFact before 300 startU [uStart]).2 1 = true ∧
    ((closeFact before 300 startU [uStart]).2.filter (·.kind == EffectOweTask)).map (·.owe.task) = ["a"] ∧
    (closeFact before 300 startU [uStart]).1.agentWaiters.map (·.task) = ["u"] := by
  decide +kernel

/-- The same case by the theorem: no held start is left that may start. -/
theorem fixed_releases : ∀ j, ¬ StartReady (closeFact before 300 startU [uStart]).1 j :=
  close_releases_held before 300 startU [uStart] (by decide +kernel) (by decide +kernel)

/-! ## The axioms check -/

/-- info: 'Workflow.HeldRelease.agent_available_none_ready' depends on axioms: [propext, Classical.choice, Quot.sound] -/
#guard_msgs in #print axioms agent_available_none_ready
/-- info: 'Workflow.HeldRelease.close_releases_held' depends on axioms: [propext, Classical.choice, Quot.sound] -/
#guard_msgs in #print axioms close_releases_held
/-- info: 'Workflow.HeldRelease.close_starts_earliest' depends on axioms: [propext, Classical.choice, Quot.sound] -/
#guard_msgs in #print axioms close_starts_earliest
/-- info: 'Workflow.HeldRelease.fixed_starts_a' depends on axioms: [propext, Classical.choice, Quot.sound] -/
#guard_msgs in #print axioms fixed_starts_a
/-- info: 'Workflow.HeldRelease.fixed_releases' depends on axioms: [propext, Classical.choice, Quot.sound] -/
#guard_msgs in #print axioms fixed_releases

end Workflow.HeldRelease
