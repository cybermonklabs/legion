import Cores.Workflow.LegacyWaits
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

Since S3, the hand-on's start of a stale step at its own place (`rerunWaits`) puts its task's occupant in place of the
one the task held, and that task waits for nothing at its merge, so it may hold an agent: the start frees that agent
after the pass went past an earlier held start waiting for it. LEGION's ruling of 2026-12-19 11:23:24Z runs the pass
again while a pass freed an agent and started a held start (`startPasses`), and `Faults/StartPassOnce.lean` plants the
single pass and refutes it. The proof walks each pass (`pass_none_ready`): a pass whose starts free no agent leaves no
held start that may start, as before; a pass that freed one runs again (`passes_none_ready`), with fewer held starts,
so the fuel, the queue's length and one, is never spent. Along the passes it keeps two readings of the contracts the
reconciling pass leaves (`OneLiveStartPerTask`, `EpisodesFresh`) and `WaitersRunNothing`.
-/

namespace Workflow.HeldRelease

open Workflow StartAgent StartAgentStep StartAgentRelease LegacyWaits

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

/-- A start that frees no running agent (`hkeep`) keeps every task another task runs under: the started task, at index
`ti`, waited for its agent, so it ran no step, or it stands as it stood (a stale step's start at its own place, S3). -/
theorem runsUnder_mono {s s' : State} {except : String} {a : AgentIdentity} {ti : Nat} {X : Task}
    (hk : s'.runningAgentsKnown = s.runningAgentsKnown) (ha : s'.ownArchitect = s.ownArchitect)
    (ht : s'.tasks = s.tasks.set ti X)
    (hT : (s.tasks.getD ti default).wait = WaitAgent ∨ X = s.tasks.getD ti default)
    (hkeep : ∀ o ∈ s.runningAgents, o ∈ s'.runningAgents)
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
    exact ⟨o, hkeep o ho, h1, h2, h3⟩
  · rw [ite_eq_right hkn] at h ⊢
    obtain ⟨u, hu, h1, h2, h3, h4, h5, h6, h7, h8⟩ := h
    refine ⟨u, ?_, h1, h2, h3, h4, h5, h6, h7, by rw [hc]; exact h8⟩
    rw [ht]
    rcases hT with hT | hX
    · refine mem_set_of_ne hu fun he => ?_
      rw [← he, h4] at hT
      exact absurd hT (by decide)
    · rw [hX, C5Frames.set_getD_self]
      exact hu

/-! ## A start keeps every held start before it from starting -/

/-- What a start of the held start `i` of `s` leaves (`StartFrom`): the waits but its own, the issue's generation, its
architect and snapshot flag as they were; the task of `x`, the start's, put in at its index with that id and waiting
for nothing, where the task waited for its agent or stands as it stood (`same`: a stale step's start at its own place,
S3); and the running agents with at most one occupant of `x` put in. -/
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
  same : (s.tasks.getD (taskIndex s.tasks x).1 default).wait = WaitAgent ∨
    X = s.tasks.getD (taskIndex s.tasks x).1 default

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
  have hK : KeepsWaitAt (B.s.tasks.getD (taskIndex B.s.tasks (B.s.agentWaiters.getD i default).task).1 default)
      (B.s.agentWaiters.getD i default).place :=
    keepsWait_of_fresh hi.2.2.1 (by rw [taskWithId_eq, ite_eq_left hf])
  unfold StartFrom at h
  dsimp only at h
  obtain ⟨h1, h2, h3, h4, h5, h6, h7⟩ := h
  generalize hT : B.s.tasks.getD (taskIndex B.s.tasks (B.s.agentWaiters.getD i default).task).1 default = T
    at h1 h2 h3 h4 h5 h6 h7 hid hK
  by_cases hrw : RerunWaitsAt T (B.s.agentWaiters.getD i default).place
  · -- A stale step's held start, started at its own place (S3, R2): every task stays as it stood, and its task, at its
    -- merge, waits for nothing.
    have hset : B.s.tasks = B.s.tasks.set (taskIndex B.s.tasks (B.s.agentWaiters.getD i default).task).1 T := by
      rw [← hT, C5Frames.set_getD_self]
    rcases hv : ((stepAt T (B.s.agentWaiters.getD i default).place).1.phase == Merging &&
        takesMergeNow B.s { T with «at» := (B.s.agentWaiters.getD i default).place }) with _ | _
    · rcases hb : ((stepAt T (B.s.agentWaiters.getD i default).place).1.phase == Merging &&
          ({ T with «at» := (B.s.agentWaiters.getD i default).place } : Task).pullState == PullRequestMerged &&
          ({ T with «at» := (B.s.agentWaiters.getD i default).place } : Task).pullMergedIntoIssueBase) with _ | _
      · obtain ⟨hs, -⟩ := h7 hrw hv hb
        subst hs
        refine ⟨T, rfl, rfl, rfl, rfl, hf, hset, hid, hrw.2.1, ?_, Or.inr hT.symm⟩
        rcases startedAgents_cases B.s { T with «at» := (B.s.agentWaiters.getD i default).place }
            (stepAt T (B.s.agentWaiters.getD i default).place).1 (B.s.agentWaiters.getD i default).claim with
          he | ⟨v, hv, he⟩
        · exact Or.inl he
        · exact Or.inr ⟨v, hv.trans hid, he⟩
      · obtain ⟨hs, -⟩ := h6 hrw hv hb
        subst hs
        exact ⟨T, rfl, rfl, rfl, rfl, hf, hset, hid, hrw.2.1, Or.inl rfl, Or.inr hT.symm⟩
    · obtain ⟨hs, -⟩ := h5 hrw hv
      subst hs
      exact ⟨T, rfl, rfl, rfl, rfl, hf, hset, hid, hrw.2.1, Or.inl rfl, Or.inr hT.symm⟩
  -- Any other held start is of a task that waits for its agent at the start's place (`KeepsWaitAt`).
  have hwa : T.wait = WaitAgent := (hK.1.resolve_right hrw).1
  rcases hr : (retroHoldOf B.s { T with wait := "" }).2 with _ | _
  · rcases ht : ((stepAt T T.«at»).1.phase == Merging && takesMergeNow B.s
        (if HoldPoint { T with wait := "" } then { T with wait := "", retroHeldTold := [] }
          else { T with wait := "" })) with _ | _
    · rcases hm : ((stepAt T T.«at»).1.phase == Merging &&
          (if HoldPoint { T with wait := "" } then { T with wait := "", retroHeldTold := [] }
            else { T with wait := "" }).pullState == PullRequestMerged &&
          (if HoldPoint { T with wait := "" } then { T with wait := "", retroHeldTold := [] }
            else { T with wait := "" }).pullMergedIntoIssueBase) with _ | _
      · obtain ⟨hs, -⟩ := h4 hrw hr ht hm
        subst hs
        refine ⟨_, rfl, rfl, rfl, rfl, hf, rfl, ?_, ?_, ?_, Or.inl (by rw [hT]; exact hwa)⟩
        · show (if _ then _ else _ : Task).id = _
          split <;> exact hid
        · show (if _ then _ else _ : Task).wait = _
          split <;> rfl
        · rcases startedAgents_cases B.s T (stepAt T T.«at»).1 (B.s.agentWaiters.getD i default).claim with
            he | ⟨v, hv, he⟩
          · exact Or.inl he
          · exact Or.inr ⟨v, hv.trans hid, he⟩
      · obtain ⟨hs, -⟩ := h3 hrw hr ht hm
        subst hs
        refine ⟨_, rfl, rfl, rfl, rfl, hf, rfl, ?_, ?_, Or.inl rfl, Or.inl (by rw [hT]; exact hwa)⟩
        · show (if _ then _ else _ : Task).id = _
          split <;> exact hid
        · show (if _ then _ else _ : Task).wait = _
          split <;> rfl
    · obtain ⟨hs, -⟩ := h2 hrw hr ht
      subst hs
      refine ⟨_, rfl, rfl, rfl, rfl, hf, rfl, ?_, ?_, Or.inl rfl, Or.inl (by rw [hT]; exact hwa)⟩
      · show (if _ then _ else _ : Task).id = _
        split <;> exact hid
      · show (if _ then _ else _ : Task).wait = _
        split <;> rfl
  · obtain ⟨hs, -⟩ := h1 hrw hr
    subst hs
    refine ⟨_, rfl, rfl, rfl, rfl, hf, rfl, hid, rfl, ?_, Or.inl (by rw [hT]; exact hwa)⟩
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

theorem getD_waiter_mem {l : List AgentWaiter} {k : Nat} (h : k < l.length) : l.getD k default ∈ l := by
  rw [List.getD_eq_getElem?_getD, List.getElem?_eq_getElem h, Option.getD_some]
  exact List.getElem_mem h

theorem mem_of_erase {l : List AgentWaiter} {i : Nat} {e : AgentWaiter} (h : e ∈ l.take i ++ l.drop (i + 1)) :
    e ∈ l := by
  rcases List.mem_append.1 h with h | h
  · exact List.mem_of_mem_take h
  · exact List.mem_of_mem_drop h

/-! ## The passes' invariant

The loader's contracts hold of the state the fact loads; along its passes the hand-on keeps two of their readings:
`OneLiveStartPerTask`, `OneHeldStartPerTask` for the pairs one of whose held starts has an episode, and
`EpisodesFresh`, which the reconciling pass leaves: every held start of an episode is not stale. A start of a stale
step at its own place (S3) leaves its task waiting there for nothing (`RerunWaitsAt`), so a held start of an episode
0 may come back from stale; none of an episode does. -/

/-- Of two held starts neither stale, one of them of an episode, the tasks differ. -/
def OneLiveStartPerTask (s : State) : Prop :=
  s.agentWaiters.Pairwise (fun a b =>
    (a.episode ≠ 0 ∨ b.episode ≠ 0) → staleWait s a = "" → staleWait s b = "" → a.task ≠ b.task)

/-- Every held start of an episode is not stale. -/
def EpisodesFresh (s : State) : Prop :=
  ∀ w ∈ s.agentWaiters, w.episode ≠ 0 → staleWait s w = ""

/-- Every held start other than the ready one `i` that is not stale is of another task. -/
theorem erase_fresh_ne {s : State} {i : Nat} {x : String} (hi : StartReady s i)
    (hx : (s.agentWaiters.getD i default).task = x) (hP : OneLiveStartPerTask s) {e : AgentWaiter}
    (he : e ∈ s.agentWaiters.take i ++ s.agentWaiters.drop (i + 1)) (hs : staleWait s e = "") : e.task ≠ x := by
  have hlen := ready_lt hi
  have hl : s.agentWaiters =
      s.agentWaiters.take i ++ s.agentWaiters.getD i default :: s.agentWaiters.drop (i + 1) := by
    rw [List.getD_eq_getElem?_getD, List.getElem?_eq_getElem hlen, Option.getD_some,
      ← List.drop_eq_getElem_cons hlen, List.take_append_drop]
  have hP' := hP
  unfold OneLiveStartPerTask at hP'
  rw [hl] at hP'
  obtain ⟨-, hc, hcross⟩ := List.pairwise_append.1 hP'
  intro hex
  rcases List.mem_append.1 he with hm | hm
  · exact hcross e hm _ (by simp) (Or.inr hi.1) hs hi.2.2.1 (hex.trans hx.symm)
  · exact (List.pairwise_cons.1 hc).1 e hm (Or.inl hi.1) hi.2.2.1 hs (hx.trans hex.symm)

/-- The start of the ready held start `i` leaves every held start before it that could not start unable to start,
where it frees no running agent (`hkeep`). -/
theorem notReady_before {s s' : State} {i k : Nat} {x : String} {X : Task}
    (hx : (s.agentWaiters.getD i default).task = x) (F : StartFrame s s' i x X) (hi : StartReady s i)
    (hP : OneLiveStartPerTask s) (hA : EpisodesFresh s) (hkeep : ∀ o ∈ s.runningAgents, o ∈ s'.runningAgents)
    (hk : k < i) (hn : ¬ StartReady s k) : ¬ StartReady s' k := by
  intro hr
  apply hn
  have hlen := ready_lt hi
  have hwk : s'.agentWaiters.getD k default = s.agentWaiters.getD k default := by
    rw [F.waiters]; exact getD_erase_lt hk hlen
  have htask : ∀ id, id ≠ x → taskWithId s' id = taskWithId s id :=
    fun id hne => taskWithId_set_ne F.found F.tasks F.id hne
  have herase : ∀ e ∈ s.agentWaiters.take k, e ∈ s.agentWaiters.take i ++ s.agentWaiters.drop (i + 1) :=
    fun e he => List.mem_of_mem_take
      (show e ∈ (s.agentWaiters.take i ++ s.agentWaiters.drop (i + 1)).take k by
        rw [take_erase_le (Nat.le_of_lt hk) hlen]; exact he)
  have hwkm : s.agentWaiters.getD k default ∈ s.agentWaiters.take i ++ s.agentWaiters.drop (i + 1) := by
    rw [← getD_erase_lt hk hlen]
    exact getD_waiter_mem (by simp only [List.length_append, List.length_take, List.length_drop]; omega)
  obtain ⟨h1, h2, h3, h4, h5, h6, h7⟩ := hr
  rw [hwk] at h1 h2 h3 h4 h5 h6 h7
  have hwx : (s.agentWaiters.getD k default).task ≠ x :=
    erase_fresh_ne hi hx hP hwkm (hA _ (mem_of_erase hwkm) h1)
  have hst := staleWait_congr F.gen (htask _ hwx) F.arch
  have hag := waitAgentOf_congr (htask _ hwx) F.known F.agents hwx
  refine ⟨h1, h2.trans F.gen, hst.symm.trans h3, ?_, h5, fun hrun => h6 ?_, ?_⟩
  · rw [htask _ hwx] at h4; exact h4
  · rw [hag]
    exact runsUnder_mono F.known F.arch F.tasks F.same hkeep hrun
  · intro e he hgen hch hfresh hrun
    have hex : e.task ≠ x := erase_fresh_ne hi hx hP (herase e he) hfresh
    have he' : e ∈ s'.agentWaiters.take k := by
      rw [F.waiters, take_erase_le (Nat.le_of_lt hk) hlen]; exact he
    rw [← hag]
    refine h7 e he' (hgen.trans F.gen.symm) hch ?_ ?_
    · rw [staleWait_congr F.gen (htask _ hex) F.arch]; exact hfresh
    · rw [htask _ hex]; exact hrun

/-- A start keeps the passes' invariant and `WaitersRunNothing`. -/
theorem contract_after {s s' : State} {i : Nat} {x : String} {X : Task} (F : StartFrame s s' i x X)
    (hi : StartReady s i) (hx : (s.agentWaiters.getD i default).task = x) (hP : OneLiveStartPerTask s)
    (hW : WaitersRunNothing s) (hA : EpisodesFresh s) :
    OneLiveStartPerTask s' ∧ WaitersRunNothing s' ∧ EpisodesFresh s' := by
  have htask : ∀ id, id ≠ x → taskWithId s' id = taskWithId s id :=
    fun id hne => taskWithId_set_ne F.found F.tasks F.id hne
  have hself : taskWithId s' x = some X := taskWithId_set_self F.found F.tasks F.id
  have hmem : ∀ e ∈ s'.agentWaiters, e ∈ s.agentWaiters.take i ++ s.agentWaiters.drop (i + 1) := fun e he => by
    rw [← F.waiters]; exact he
  have hep : ∀ e ∈ s.agentWaiters.take i ++ s.agentWaiters.drop (i + 1), e.episode ≠ 0 → e.task ≠ x :=
    fun e he h0 => erase_fresh_ne hi hx hP he (hA e (mem_of_erase he) h0)
  refine ⟨?_, ?_, ?_⟩
  · unfold OneLiveStartPerTask
    rw [F.waiters, ← List.eraseIdx_eq_take_drop_succ]
    refine (hP.sublist (List.eraseIdx_sublist _ _)).imp_of_mem fun {a b} hma hmb hab h0 hsa hsb => ?_
    rw [List.eraseIdx_eq_take_drop_succ] at hma hmb
    by_cases hax : a.task = x
    · by_cases hbx : b.task = x
      · exfalso
        rcases h0 with h0 | h0
        · exact hep a hma h0 hax
        · exact hep b hmb h0 hbx
      · exact fun h => hbx (h.symm.trans hax)
    · by_cases hbx : b.task = x
      · exact fun h => hax (h.trans hbx)
      · refine hab h0 ?_ ?_
        · rw [← staleWait_congr F.gen (htask _ hax) F.arch]; exact hsa
        · rw [← staleWait_congr F.gen (htask _ hbx) F.arch]; exact hsb
  · intro o ho
    by_cases hox : o.task = x
    · rw [hox, hself]
      simp [F.wait, WaitAgent]
    · rw [htask _ hox]
      exact hW o (F.agents.mem ho hox)
  · intro e he h0
    rw [staleWait_congr F.gen (htask _ (hep e (hmem e he) h0)) F.arch]
    exact hA e (mem_of_erase (hmem e he)) h0

/-- A starting pass keeps the passes' invariant and `WaitersRunNothing`, and leaves no more held starts. -/
theorem pass_contract :
    ∀ (n i : Nat) (B R : Stepping), StartPass none n i B R → OneLiveStartPerTask B.s → WaitersRunNothing B.s →
      EpisodesFresh B.s →
      (OneLiveStartPerTask R.s ∧ WaitersRunNothing R.s ∧ EpisodesFresh R.s) ∧
        R.s.agentWaiters.length ≤ B.s.agentWaiters.length
  | 0, _, B, R, h, hP, hW, hA => by
    have hR : R = B := h
    subst hR
    exact ⟨⟨hP, hW, hA⟩, Nat.le_refl _⟩
  | n + 1, i, B, R, h, hP, hW, hA => by
    have hnames : Names none B.s i := fun _ p => absurd p (by simp)
    by_cases hr : StartReady B.s i
    · obtain ⟨s', effs, hs, hp⟩ := h.1 ⟨hr, hnames⟩
      obtain ⟨X, F⟩ := StartFrom.startFrame hs hr
      have hlt := ready_lt hr
      obtain ⟨hP', hW', hA'⟩ := contract_after F hr rfl hP hW hA
      obtain ⟨hc, hl⟩ := pass_contract n i { s := s', effects := effs, «at» := B.«at» } R hp hP' hW' hA'
      refine ⟨hc, Nat.le_trans hl ?_⟩
      show s'.agentWaiters.length ≤ B.s.agentWaiters.length
      rw [F.waiters]
      simp only [List.length_append, List.length_take, List.length_drop]
      omega
    · exact pass_contract n (i + 1) B R (h.2 fun h' => hr h'.1) hP hW hA

/-- A starting pass that starts no held start of an episode of task `x` changes no running agent of `x`. -/
theorem pass_keeps_task (x : String) :
    ∀ (n i : Nat) (B R : Stepping), StartPass none n i B R →
      (∀ e ∈ B.s.agentWaiters, e.episode ≠ 0 → e.task ≠ x) →
      ∀ o : AgentOccupant, o.task = x → (o ∈ R.s.runningAgents ↔ o ∈ B.s.runningAgents)
  | 0, _, B, R, h, _, _, _ => by
    have hR : R = B := h
    rw [hR]
  | n + 1, i, B, R, h, hno, o, ho => by
    have hnames : Names none B.s i := fun _ p => absurd p (by simp)
    by_cases hr : StartReady B.s i
    · obtain ⟨s', effs, hs, hp⟩ := h.1 ⟨hr, hnames⟩
      obtain ⟨X, F⟩ := StartFrom.startFrame hs hr
      have hz : (B.s.agentWaiters.getD i default).task ≠ x := hno _ (getD_waiter_mem (ready_lt hr)) hr.1
      have hno' : ∀ e ∈ s'.agentWaiters, e.episode ≠ 0 → e.task ≠ x := fun e he h0 => by
        rw [F.waiters] at he
        exact hno e (mem_of_erase he) h0
      have hox : o.task ≠ (B.s.agentWaiters.getD i default).task := fun h => hz (h.symm.trans ho)
      exact (pass_keeps_task x n i { s := s', effects := effs, «at» := B.«at» } R hp hno' o ho).trans
        ⟨fun hm => F.agents.mem hm hox, fun hm => F.agents.keep hm hox⟩
    · exact pass_keeps_task x n (i + 1) B R (h.2 fun h' => hr h'.1) hno o ho

/-- The starting pass of an agent-available fact, from index `i` with `n` passes left, over a queue it reaches the end
of, from a stepping none of whose held starts before `i` may start, leaves no held start that may start, or frees a
running agent the stepping held and starts a held start. A start frees an agent only where its task held one: a stale
step's start at its own place (S3), whose task waits for nothing. -/
theorem pass_none_ready :
    ∀ (n i : Nat) (B R : Stepping), StartPass none n i B R → B.s.agentWaiters.length ≤ i + n →
      (∀ k < i, ¬ StartReady B.s k) → OneLiveStartPerTask B.s → WaitersRunNothing B.s → EpisodesFresh B.s →
      (∀ j, ¬ StartReady R.s j) ∨
        ((∃ o ∈ B.s.runningAgents, o ∉ R.s.runningAgents) ∧
          R.s.agentWaiters.length < B.s.agentWaiters.length)
  | 0, i, B, R, h, hlen, hk, _, _, _ => by
    have hR : R = B := h
    subst hR
    refine Or.inl fun j hj => ?_
    by_cases hji : j < i
    · exact hk j hji hj
    · exact absurd (ready_lt hj) (by omega)
  | n + 1, i, B, R, h, hlen, hk, hP, hW, hA => by
    have hnames : Names none B.s i := fun _ p => absurd p (by simp)
    by_cases hr : StartReady B.s i
    · obtain ⟨s', effs, hs, hp⟩ := h.1 ⟨hr, hnames⟩
      obtain ⟨X, F⟩ := StartFrom.startFrame hs hr
      have hlt := ready_lt hr
      obtain ⟨hP', hW', hA'⟩ := contract_after F hr rfl hP hW hA
      have hshort : s'.agentWaiters.length < B.s.agentWaiters.length := by
        rw [F.waiters]
        simp only [List.length_append, List.length_take, List.length_drop]
        omega
      have hRle := (pass_contract n i { s := s', effects := effs, «at» := B.«at» } R hp hP' hW' hA').2
      have hno' : ∀ e ∈ s'.agentWaiters, e.episode ≠ 0 → e.task ≠ (B.s.agentWaiters.getD i default).task :=
        fun e he h0 => by
          rw [F.waiters] at he
          exact erase_fresh_ne hr rfl hP he (hA e (mem_of_erase he) h0)
      have hkt := pass_keeps_task _ n i { s := s', effects := effs, «at» := B.«at» } R hp hno'
      by_cases hfr : ∀ o ∈ B.s.runningAgents, o ∈ s'.runningAgents
      · have ih := pass_none_ready n i { s := s', effects := effs, «at» := B.«at» } R hp
          (by
            show s'.agentWaiters.length ≤ i + n
            rw [F.waiters]
            simp only [List.length_append, List.length_take, List.length_drop]
            omega)
          (fun k hki => notReady_before rfl F hr hP hA hfr hki (hk k hki)) hP' hW' hA'
        rcases ih with ih | ⟨⟨o, ho, hno⟩, hl⟩
        · exact Or.inl ih
        · refine Or.inr ⟨?_, Nat.lt_trans hl hshort⟩
          by_cases hob : o ∈ B.s.runningAgents
          · exact ⟨o, hob, hno⟩
          · by_cases hox : o.task = (B.s.agentWaiters.getD i default).task
            · exact absurd ((hkt o hox).2 ho) hno
            · exact absurd (F.agents.mem ho hox) hob
      · have hex : ∃ o ∈ B.s.runningAgents, o ∉ s'.runningAgents :=
          Classical.byContradiction fun hne =>
            hfr fun o ho => Classical.byContradiction fun hno => hne ⟨o, ho, hno⟩
        obtain ⟨o, ho, hno⟩ := hex
        by_cases hox : o.task = (B.s.agentWaiters.getD i default).task
        · exact Or.inr ⟨⟨o, ho, fun hm => hno ((hkt o hox).1 hm)⟩, Nat.lt_of_le_of_lt hRle hshort⟩
        · exact absurd (F.agents.keep ho hox) hno
    · refine pass_none_ready n (i + 1) B R (h.2 fun h' => hr h'.1) (by omega) ?_ hP hW hA
      intro k hki
      by_cases hki' : k < i
      · exact hk k hki'
      · have : k = i := by omega
        subst this
        exact hr

/-- The passes of an agent-available fact (`startPasses`, LEGION's ruling of 2026-12-19 11:23:24Z), with more fuel than
held starts, leave no held start that may start: the last pass frees no agent the pass before it held, or starts
nothing (`pass_none_ready`), and each pass that runs again leaves fewer held starts, so the fuel is never spent. -/
theorem passes_none_ready (g : Int64) :
    ∀ (fuel : Nat) (B : Stepping), B.s.generation = g → B.s.agentWaiters.length < fuel →
      OneLiveStartPerTask B.s → WaitersRunNothing B.s → EpisodesFresh B.s →
      ∀ j, ¬ StartReady (startPasses g none fuel B).s j
  | 0, _, _, hlt, _, _, _ => absurd hlt (Nat.not_lt_zero _)
  | fuel + 1, B, hg, hlt, hP, hW, hA => by
    have hsp := startPass_spec B g none hg
    have hres := pass_none_ready _ 0 _ _ hsp (by omega) (fun k hk => absurd hk (Nat.not_lt_zero k)) hP hW hA
    obtain ⟨⟨hP', hW', hA'⟩, -⟩ := pass_contract _ _ _ _ hsp hP hW hA
    have hg' : (startPass B g none).s.generation = g := (startPass_generation _ _ _ _ hsp).trans hg
    rw [StartPasses.startPasses_succ]
    split
    · next hc =>
      simp only [Bool.and_eq_true, decide_eq_true_eq] at hc
      exact passes_none_ready g fuel _ hg' (by omega) hP' hW' hA'
    · next hc =>
      simp only [Bool.and_eq_true, decide_eq_true_eq] at hc
      rcases hres with h | ⟨⟨o, ho, hno⟩, hl⟩
      · exact h
      · refine absurd ⟨?_, hl⟩ hc
        unfold freesAgent
        exact List.any_eq_true.2 ⟨o, ho, by simpa using hno⟩

/-! ## The guarantee -/

/-- **An agent-available fact leaves no held start that may start.** Of the state's generation, over an issue that does
not linger and a state that keeps the loader's contracts: no held start waits for an agent that no running step
holds while no earlier held start of the generation waits for it. -/
theorem agent_available_none_ready (s : State) («at» : Core.Time) (hl : s.lingers = false) (hC : LoadContract s) :
    ∀ j, ¬ StartReady (step s (NewAgentAvailable «at» s.generation)).1 j := by
  have hp := (agent_available s (NewAgentAvailable «at» s.generation) rfl rfl).2 hl
  obtain ⟨hP, hW⟩ := hC
  rw [hp]
  refine passes_none_ready _ _ _ rfl (Nat.lt_succ_self _) ?_ hW ?_
  · refine (hP.sublist List.filter_sublist).imp ?_
    intro a b h _ hsa hsb
    exact h hsa hsb
  · intro w hw h0
    have hk := (List.mem_filter.1 hw).2
    simp only [Bool.or_eq_true, beq_iff_eq] at hk
    exact hk.resolve_left h0

/-- **At a fact's close no held start is left that may start** (`ReleasesHeld`): the hand-on runs after every
hand-off of the close, over the record they leave. -/
theorem close_releases_held : ReleasesHeld closeFact := fun _ «at» _ _ hl hC =>
  agent_available_none_ready _ «at» hl hC

/-- The close starts the first held start that may start in the queue the hand-on reconciles from the record the
hand-offs leave: its `Close` `started` is among the close's effects (the first pass's, which the passes keep). -/
theorem close_starts_earliest (s : State) («at» : Core.Time) (mid : State → State) (hs : List Owe)
    (hl : (handed s «at» mid hs).1.lingers = false) (j : Nat)
    (hj : StartReady (reconciled (handed s «at» mid hs).1 «at»).s j)
    (hfirst : ∀ k < j, ¬ StartReady (reconciled (handed s «at» mid hs).1 «at»).s k) :
    startedClose (reconciled (handed s «at» mid hs).1 «at») j ∈ (closeFact s «at» mid hs).2 := by
  have hp := (agent_available (handed s «at» mid hs).1
    (NewAgentAvailable «at» (handed s «at» mid hs).1.generation) rfl rfl).2 hl
  refine List.mem_append_right _ ?_
  rw [hp]
  have hc := startPass_starts_first (reconciled (handed s «at» mid hs).1 «at»)
    (NewAgentAvailable «at» (handed s «at» mid hs).1.generation).agentGeneration rfl j (ready_lt hj)
    (fun k hk => hfirst k hk) hj
  exact startPasses_first _ _ rfl hc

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
