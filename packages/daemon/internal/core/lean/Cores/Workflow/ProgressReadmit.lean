import Cores.Workflow.ProgressEntry
import Cores.Workflow.Readmitted
import Cores.Workflow.LegacyWaits

/-!
# The opening of a generation in guarantee 1 (PR-9)

INFRA-6532, the re-admission as a workflow-core event. The core's opening (`readmitted`, Go's `readmitted`,
`core/workflow/settle.go`) carries each owe of a generation the issue left whose task the new generation holds running
at the owe's place, and withdraws every other as run end; a carried re-admission's write moves each open run the
carried plan holds at its place to the new generation (`Readmitted`, `record.Store.CarryOpenRuns`), and the write applies
the opening (`EngineWrite.readmit`).

- `eventKeeps_readmitted`: the opening keeps the invariant within a fact. An idle task's owed start at its place is
  one whose task the state holds running there, so the opening carries it, and the task keeps its next move (M1).
- **The carried generation** (`readmit_owesApart`): after a carried re-admission's write, every owe stands beside the
  open run of its task, role and entry at its place, in the issue's generation (`OwesApart`), from the owes and open
  runs apart before it: an owe the opening keeps is one whose task the new generation holds running at its place, and
  the open run of that task, role and entry stood at that place in the generation left, so the write carried it too.
  `readmit_carries_owe`: an owe of a task the carried plan holds running at its place stays owed after the write, its
  episode kept. Planted fault: `Faults/ReadmitOwesApart.lean` (the write without `CarryOpenRuns`).
- **The held starts** (INV-F16, `readmit_keeps_held_starts`): the write and its opening keep the held starts the load
  read, each of a generation the issue left (`WaitersReadAgain`); the next `agent_available` withdraws each one the
  core owns as run end and keeps none of them (`readmit_available_withdraws_held`). Planted fault:
  `Faults/ReadmittedDropsWaiters.lean`.
-/

namespace Workflow
namespace ProgressReadmit

open Workflow Progress ProgressEntry

theorem step_readmitted {s : State} {e : Event} (hk : e.kind = EventReadmitted) : step s e = readmitted s e.«at» := by
  simp [step, hk, EventReport, EventDelivered, EventPullRequest, EventAgentAvailable, EventAwaitAgent, EventSettle,
    EventSettleStart, EventWorkPoint, EventReadmitted]

/-- With distinct task ids, the state holds each running task at its own place (`carries`). -/
theorem carries_of_mem {s : State} (hN : (s.tasks.map (·.id)).Nodup) {t : Task} (ht : t ∈ s.tasks)
    (hr : t.state = TaskRunning) : carries s t.id t.«at» = true := by
  obtain ⟨n, hn, rfl⟩ := List.mem_iff_getElem.mp ht
  have hg : s.tasks.getD n default = s.tasks[n] := getD_of_lt hn
  have hti := SettleFrame.taskIndex_nodup hN hn
  rw [hg] at hti
  unfold carries
  rw [hti]
  simp only [Bool.true_and, Bool.and_eq_true, beq_iff_eq]
  rw [hg]
  exact ⟨rfl, hr⟩

/-- The opening keeps the invariant within a fact, wherever its loader's contract holds: the owes it withdraws are of
tasks the state does not hold running at their place, so no idle task's owed start is among them. -/
theorem keeps_readmitted {P : List (String × Int64)} {st : Stepping} (h : ProgressEntry.Keeps P st) :
    ProgressEntry.Keeps P
      { s := { st.s with owed := st.s.owed.filter (fun o => carries st.s o.task o.place),
                         lastEffect := lastAfter st.s.lastEffect st.s.owed },
        effects := st.effects ++ emitted (readmitOf st.s) st.s.lastEffect st.s.owed, «at» := st.«at» } := by
  refine h.step ⟨(emitted (readmitOf st.s) st.s.lastEffect st.s.owed).map (·.id), by simp,
    lastAfter_mem _ _ _⟩ fun hi => Or.inr ?_
  have hc := (invAt_iff.mp hi).1
  refine core_owed hc (by same_rfl) (fun o ho => Or.inl (List.mem_filter.mp ho).1) ?_
  intro t ht hidle _ ⟨o, ho, h1, h2⟩
  refine Or.inl ⟨o, List.mem_filter.mpr ⟨ho, ?_⟩, h1, h2⟩
  rw [h1, h2]
  exact carries_of_mem hc.1.1.1 ht hidle.1

/-- **The opening keeps the invariant within a fact.** -/
theorem eventKeeps_readmitted : EventKeeps step EventReadmitted := by
  intro e s P hk h _ hid
  rw [step_readmitted hk] at hid ⊢
  have hpend : pendAfter P e = P := by simp [pendAfter, hk, EventAwaitAgent, EventSettleStart, EventReadmitted]
  rw [hpend]
  have hK := keeps_readmitted (ProgressEntry.Keeps.start (st := { s, effects := [], «at» := e.«at» }) h)
  rw [readmitted_eq] at hid ⊢
  exact hK.invAt fun f hf => hid f (by simpa using hf)

/-! ## The carried generation -/

/-- **The carried generation: no owe stands apart from its run.** After a carried re-admission's write and its opening,
every owe and every open run of the same task, role and positive entry stand at the same place, in the issue's
generation (`OwesApart`), where they did before it. -/
theorem readmit_owesApart {s s1 : State} {at_ : Core.Time} (h : Readmitted s s1) (ha : OwesApart s) :
    OwesApart (readmitted s1 at_).1 := by
  obtain ⟨-, -, -, -, hruns, -, -, hs1⟩ := h
  rw [readmitted_state]
  intro o ho r hr hto hro heo hpos
  obtain ⟨ho, hc⟩ := List.mem_filter.mp ho
  have hos : o ∈ s.owed := by rw [hs1] at ho; exact ho
  rw [hruns] at hr
  obtain ⟨r0, hr0, rfl⟩ := List.mem_map.mp hr
  unfold carryRun at hto hro heo hpos ⊢
  by_cases hcr : (r0.generation == s.generation && carries s1 r0.task r0.place) = true
  · rw [if_pos hcr] at hto hro heo hpos ⊢
    exact ⟨(ha o hos r0 hr0 hto hro heo hpos).1, rfl⟩
  · rw [if_neg hcr] at hto hro heo hpos ⊢
    obtain ⟨hpl, hg⟩ := ha o hos r0 hr0 hto hro heo hpos
    exact absurd (by rw [hto, hpl, hg]; simpa using hc) hcr

/-- **The carried generation: a carried owe stays owed.** An owe of the generation left whose task the carried plan
holds running at the owe's place is owed after the write and its opening, its episode, and so its deadline and its
points, kept; the opening emits its `carry_owe`. -/
theorem readmit_carries_owe {s s1 : State} {at_ : Core.Time} (h : Readmitted s s1) {o : Owed} (ho : o ∈ s.owed)
    (hc : carries s1 o.task o.place = true) :
    o ∈ (readmitted s1 at_).1.owed ∧ ∃ f ∈ (readmitted s1 at_).2, f.kind = EffectCarryOwe ∧ f.owe.task = o.task ∧
      f.owe.place = o.place ∧ f.owe.role = o.role ∧ f.owe.entry = o.entry := by
  obtain ⟨-, -, -, -, -, -, -, hs1⟩ := h
  have ho1 : o ∈ s1.owed := by rw [hs1]; exact ho
  refine ⟨(readmitted_owed_iff s1 at_ o).2 ⟨ho1, hc⟩, ?_⟩
  obtain ⟨f, hf, hfe⟩ := readmitted_effect_of (at_ := at_) ho1
  refine ⟨f, hf, ?_⟩
  rw [hfe]
  unfold readmitOf
  rw [if_pos hc]
  exact ⟨rfl, rfl, rfl, rfl, rfl⟩

/-- **The carried generation: every other owe is withdrawn.** An owe of the generation left whose task the carried
plan does not hold running at its place is owed no more after the write and its opening, which emits its moot by run
end. -/
theorem readmit_withdraws_owe {s s1 : State} {at_ : Core.Time} (h : Readmitted s s1) {o : Owed} (ho : o ∈ s.owed)
    (hc : carries s1 o.task o.place = false) :
    o ∉ (readmitted s1 at_).1.owed ∧ ∃ f ∈ (readmitted s1 at_).2, f.kind = EffectMoot ∧ f.moot.by_ = Core.RunEnd ∧
      f.moot.episode = o.effect ∧ f.moot.subject = subjectOf s1.issue o.task o.place o.role o.entry := by
  obtain ⟨-, -, -, -, -, -, -, hs1⟩ := h
  have ho1 : o ∈ s1.owed := by rw [hs1]; exact ho
  refine ⟨fun hm => (by rw [((readmitted_owed_iff s1 at_ o).1 hm).2] at hc; cases hc), ?_⟩
  obtain ⟨f, hf, hfe⟩ := readmitted_effect_of (at_ := at_) ho1
  refine ⟨f, hf, ?_⟩
  rw [hfe]
  unfold readmitOf
  rw [if_neg (by rw [hc]; decide)]
  exact ⟨rfl, rfl, rfl, rfl⟩

/-! ## The held starts (INV-F16) -/

/-- **The held starts are kept through the write and its opening** (INV-F16): the opening reads and writes no held
start, so the state the write leaves holds the held starts the load read after the carry, each of a generation the
issue left (`WaitersReadAgain`); the next `agent_available` withdraws each as run end (`invalidAgentWait`,
`readmit_available_withdraws_held`). -/
theorem readmit_keeps_held_starts {s s1 : State} {at_ : Core.Time} (h : Readmitted s s1) :
    (readmitted s1 at_).1.agentWaiters = s1.agentWaiters ∧
      ∀ w ∈ (readmitted s1 at_).1.agentWaiters, w.generation ≠ (readmitted s1 at_).1.generation := by
  obtain ⟨-, -, -, hw, -⟩ := h
  rw [readmitted_state]
  exact ⟨rfl, fun w hm => (hw w hm).1⟩

/-- Each held start of `l` with an episode that is stale in `s` has its withdrawal among the reconciling pass's
(`staleWithdrawals`, `Proofs.lean`), by the word it is stale by. -/
theorem mem_staleWithdrawals {s : State} {w : AgentWaiter} (hc : (w.episode != 0 && staleWait s w != "") = true) :
    ∀ {last : Core.EffectID} {l : List AgentWaiter}, w ∈ l →
      ∃ f ∈ staleWithdrawals s last l, f.kind = EffectMoot ∧ f.moot.kind = "start" ∧
        f.moot.subject = agentWaitSubject s.issue w ∧ f.moot.episode = w.episode ∧ f.moot.by_ = staleWait s w
  | _, [], h => absurd h List.not_mem_nil
  | last, y :: l, h => by
    unfold staleWithdrawals
    rcases List.mem_cons.mp h with h | h
    · subst h
      rw [if_pos hc]
      exact ⟨_, List.mem_cons_self, rfl, rfl, rfl, rfl, rfl⟩
    · split
      · obtain ⟨f, hf, hr⟩ := mem_staleWithdrawals hc (last := last + 1) h
        exact ⟨f, List.mem_cons_of_mem _ hf, hr⟩
      · exact mem_staleWithdrawals hc h

/-- A starting pass leaves no held start it did not start from: each start withdraws its own (`StartFrom.frame`). -/
theorem startPass_waiters {p : Option WorkPoint} :
    ∀ (n j : Nat) (B R : Stepping), StartPass p n j B R → ∀ w ∈ R.s.agentWaiters, w ∈ B.s.agentWaiters
  | 0, _, B, R, h, w, hw => by
    have hR : R = B := h
    rw [hR] at hw
    exact hw
  | n + 1, j, B, R, h, w, hw => by
    by_cases hr : StartReady B.s j ∧ Names p B.s j
    · obtain ⟨s', effs, hs, hp⟩ := h.1 hr
      have hw' : w ∈ s'.agentWaiters := startPass_waiters n j _ R hp w hw
      rw [(Workflow.StartFrom.frame hs).1] at hw'
      rcases List.mem_append.mp hw' with hw' | hw'
      · exact List.mem_of_mem_take hw'
      · exact List.mem_of_mem_drop hw'
    · exact startPass_waiters n (j + 1) B R (h.2 hr) w hw

/-- **`agent_available` withdraws each held start of another generation.** At the state's generation, its reconciling
pass (`reconciled`, `Proofs.lean`) withdraws a held start with an episode of another generation as run end
(`invalidAgentWait`'s first word), and its starting pass after it adds no held start (`startPass_waiters`). -/
theorem available_withdraws_other {x : State} {at_ : Core.Time} {w : AgentWaiter} (hw : w ∈ x.agentWaiters)
    (he : w.episode ≠ 0) (hg : w.generation ≠ x.generation) :
    w ∉ (step x (NewAgentAvailable at_ x.generation)).1.agentWaiters ∧
      ∃ f ∈ (step x (NewAgentAvailable at_ x.generation)).2, f.kind = EffectMoot ∧ f.moot.kind = "start" ∧
        f.moot.subject = agentWaitSubject x.issue w ∧ f.moot.episode = w.episode ∧ f.moot.by_ = Core.RunEnd := by
  have hst : staleWait x w = Core.RunEnd := by
    unfold staleWait
    exact if_pos hg
  have hr : (Core.RunEnd != "") = true := by decide
  have hc : (w.episode != 0 && staleWait x w != "") = true := by
    rw [hst, hr, Bool.and_true, bne_iff_ne]
    exact he
  have hgone : w ∉ (Workflow.reconciled x at_).s.agentWaiters := by
    intro hm
    simp only [Workflow.reconciled, List.mem_filter] at hm
    have h1 : (w.episode == 0) = false := by simp [he]
    have h2 : (Core.RunEnd == "") = false := by decide
    rw [hst, h1, h2] at hm
    exact absurd hm.2 (by decide)
  obtain ⟨f, hf, hk, hmk, hsub, hep, hby⟩ := mem_staleWithdrawals hc (last := x.lastEffect) hw
  have hf' : f ∈ (Workflow.reconciled x at_).effects := hf
  rw [hst] at hby
  have hA := Workflow.agent_available x (NewAgentAvailable at_ x.generation) rfl rfl
  cases hl : x.lingers
  · have hp := hA.2 hl
    exact ⟨fun hm => hgone (startPass_waiters _ 0 _ _ hp w hm),
      f, LegacyWaits.startPass_keeps _ 0 _ _ hp f hf', hk, hmk, hsub, hep, hby⟩
  · rw [hA.1 hl]
    exact ⟨hgone, f, hf', hk, hmk, hsub, hep, hby⟩

/-- **The held starts are withdrawn at the next `agent_available`** (INV-F16): after a carried re-admission's write and
its opening, the next `agent_available`, at the issue's generation, withdraws as run end each held start the load read
that the core owns (an episode), each of a generation the issue left (`readmit_keeps_held_starts`), and keeps none of
them. -/
theorem readmit_available_withdraws_held {s s1 : State} {at_ at' : Core.Time} (h : Readmitted s s1)
    {w : AgentWaiter} (hw : w ∈ s1.agentWaiters) (he : w.episode ≠ 0) :
    w ∉ (step (readmitted s1 at_).1 (NewAgentAvailable at' s1.generation)).1.agentWaiters ∧
      ∃ f ∈ (step (readmitted s1 at_).1 (NewAgentAvailable at' s1.generation)).2, f.kind = EffectMoot ∧
        f.moot.kind = "start" ∧ f.moot.subject = agentWaitSubject s1.issue w ∧ f.moot.episode = w.episode ∧
        f.moot.by_ = Core.RunEnd := by
  obtain ⟨hk, hg⟩ := readmit_keeps_held_starts (at_ := at_) h
  have hw' : w ∈ (readmitted s1 at_).1.agentWaiters := by rw [hk]; exact hw
  have hs : (readmitted s1 at_).1.generation = s1.generation ∧ (readmitted s1 at_).1.issue = s1.issue := by
    rw [readmitted_state]; exact ⟨rfl, rfl⟩
  have hav := available_withdraws_other (at_ := at') hw' he (hg w hw')
  rw [hs.1, hs.2] at hav
  exact hav

end ProgressReadmit
end Workflow

/-- info: 'Workflow.ProgressReadmit.eventKeeps_readmitted' depends on axioms: [propext, Classical.choice, Quot.sound] -/
#guard_msgs in #print axioms Workflow.ProgressReadmit.eventKeeps_readmitted
/-- info: 'Workflow.ProgressReadmit.readmit_owesApart' depends on axioms: [propext, Classical.choice, Quot.sound] -/
#guard_msgs in #print axioms Workflow.ProgressReadmit.readmit_owesApart
/-- info: 'Workflow.ProgressReadmit.readmit_carries_owe' depends on axioms: [propext, Classical.choice, Quot.sound] -/
#guard_msgs in #print axioms Workflow.ProgressReadmit.readmit_carries_owe
/-- info: 'Workflow.ProgressReadmit.readmit_withdraws_owe' depends on axioms: [propext, Classical.choice, Quot.sound] -/
#guard_msgs in #print axioms Workflow.ProgressReadmit.readmit_withdraws_owe
/--
info: 'Workflow.ProgressReadmit.readmit_keeps_held_starts' depends on axioms: [propext, Classical.choice, Quot.sound]
-/
#guard_msgs in #print axioms Workflow.ProgressReadmit.readmit_keeps_held_starts
/--
info: 'Workflow.ProgressReadmit.available_withdraws_other' depends on axioms: [propext, Classical.choice, Quot.sound]
-/
#guard_msgs in #print axioms Workflow.ProgressReadmit.available_withdraws_other
/--
info: 'Workflow.ProgressReadmit.readmit_available_withdraws_held' depends on axioms: [propext, Classical.choice, Quot.sound]
-/
#guard_msgs in #print axioms Workflow.ProgressReadmit.readmit_available_withdraws_held
