import Cores.ProgressLine.Workflow.ProgressSelfCoveredStep8
import Cores.ProgressLine.Workflow.Progress

namespace ProgressLine
open _root_.Workflow

/-!
# The inductive form of `SelfCovered`: every engine write, act list, fact and run (INFRA-6532)

`write_selfFrame`: every engine write (`EngineWrite`, `Fact.lean`) keeps `SelfFrame`, where the state after it meets
the loader's contracts (`Contract`, `LoaderFrame`). `ActsOKN` is `ActsOK` with the report's contracts on each report
event and `LoaderFrame` after each write, and implies it (`ActsOKN.toActsOK`, `FactActsN.toFactActs`,
`FactsOKN.toFactsOK`). Then `factOf_selfFrame` and `runFacts_selfFrame`: every fact and every run of facts keeps
`SelfCoveredInd`.
-/

namespace Workflow

namespace Progress

open SelfCovStep

/-- **Loader contracts the walk reads after each write**, kept by the Go at every load: each attesting step implements
nothing and is a tester's testing step, a reviewer's reviewing step or a step of a role that is not Legion's
(`AttestingShape`, `ProgressSelfCovered.lean`, the same text); the evidence in key order (`EvidenceSorted`, the same
text: `record.Attestations` reads `order by task, attester, position`, `record/attestations.go:300-303`); the joined
inputs in key order (`JoinedSorted`: the loader reads them from the task's map of joined heads,
`corerun/workflowcore/load.go:239`, `inputsOf` `corerun/workflowcore/report.go:35-43`); the step places of each line
first (`StepsFirst`: the retro and the merge end a line, `corerun/workflowcore/line.go:10-16, 30-46`,
`record.Line` `record/plan.go:731-741` at 1f57adef, `plan.Line` `plan/plan.go:657-675, 687-688`). -/
def LoaderFrame (s : State) : Prop :=
  (∀ t ∈ s.tasks, ∀ step ∈ t.line, step.attests = true → step.implements = false ∧
    (step.phase = Testing ∧ step.role = Tester ∨ step.phase = Reviewing ∧ step.role = Reviewer ∨
      step.phase = StepPhase ∧ isLegionRole step.role = false)) ∧
  EvSorted s.evidence ∧ JoinedSorted s ∧ ∀ t ∈ s.tasks, StepsFirst t

/-- `ActsOK` (`Progress.lean`) with the report's contracts on each report event and the loader's frame after each
write. -/
def ActsOKN (stepFn : State → Event → State × List Effect) (guard : State → Act → Prop) (final : State → Prop) :
    State → List (String × Int64) → List Act → Prop
  | s, P, [] => P = [] ∧ final s
  | s, P, .event e :: acts => guard s (.event e) ∧ EventOK s e ∧ (e.kind = EventReport → ReportOK s e.report) ∧
      IdsPositive (stepFn s e).2 ∧ ActsOKN stepFn guard final (stepFn s e).1 (pendAfter P e) acts
  | s, P, .write s' :: acts => guard s (.write s') ∧
    (∃ Q R, EngineWrite s s' Q R ∧ Contract s' ∧ NoHolds s' ∧ Occupants s' ∧ LoaderFrame s' ∧
      ActsOKN stepFn guard final s' ((P ++ Q).filter fun p => p ∉ R) acts)

/-- `CloseOK` (`Progress.lean`) over `ActsOKN`: the acts before the `AgentAvailable` and the acts after it
(`AvailAct`). -/
def CloseOKN (stepFn : State → Event → State × List Effect) («at» : Core.Time) (mid post : List Act) (s : State) :
    Prop :=
  IdsPositive (stepFn s (NewSettle «at»)).2 ∧
    ActsOKN stepFn CloseAct
      (fun x => IdsPositive (stepFn x (NewAgentAvailable «at» (stepFn s (NewSettle «at»)).1.generation)).2 ∧
        ActsOKN stepFn AvailAct (fun _ => True)
          (stepFn x (NewAgentAvailable «at» (stepFn s (NewSettle «at»)).1.generation)).1 [] post)
      (stepFn s (NewSettle «at»)).1 [] mid

/-- `FactActs` (`Progress.lean`) over `ActsOKN`. -/
def FactActsN (stepFn : State → Event → State × List Effect) («at» : Core.Time) (mid post : List Act) :
    State → List (String × Int64) → List Act → Prop :=
  ActsOKN stepFn (fun _ _ => True) (CloseOKN stepFn «at» mid post)

/-- `FactsOK` (`Progress.lean`) over `FactActsN`. -/
def FactsOKN (stepFn : State → Event → State × List Effect) :
    State → List (List Act × Core.Time × List Act × List Act) → Prop
  | _, [] => True
  | s, (acts, «at», mid, post) :: facts =>
    FactActsN stepFn «at» mid post s [] acts ∧ FactsOKN stepFn (factOf stepFn s acts «at» mid post) facts

theorem ActsOKN.toActsOK {stepFn : State → Event → State × List Effect} {guard : State → Act → Prop}
    {final final' : State → Prop} (hf : ∀ x, final x → final' x) :
    ∀ (acts : List Act) (s : State) (P : List (String × Int64)), ActsOKN stepFn guard final s P acts →
      ActsOK stepFn guard final' s P acts
  | [], _, _, h => ⟨h.1, hf _ h.2⟩
  | .event e :: acts, s, P, h => by
    obtain ⟨h1, h2, -, h4, h5⟩ := h
    exact ⟨h1, h2, h4, ActsOKN.toActsOK hf acts _ _ h5⟩
  | .write s' :: acts, s, P, h => by
    obtain ⟨h1, Q, R, hw, h2, h3, h4, -, h5⟩ := h
    exact ⟨h1, Q, R, hw, h2, h3, h4, ActsOKN.toActsOK hf acts _ _ h5⟩

theorem CloseOKN.toCloseOK {stepFn : State → Event → State × List Effect} {«at» : Core.Time} {mid post : List Act}
    {s : State} (h : CloseOKN stepFn «at» mid post s) : CloseOK stepFn «at» mid post s :=
  ⟨h.1, ActsOKN.toActsOK (fun _ hx => ⟨hx.1, ActsOKN.toActsOK (fun _ hy => hy) post _ [] hx.2⟩) mid _ [] h.2⟩

theorem FactActsN.toFactActs {stepFn : State → Event → State × List Effect} {«at» : Core.Time}
    {mid post : List Act} {s : State} {P : List (String × Int64)} {acts : List Act}
    (h : FactActsN stepFn «at» mid post s P acts) : FactActs stepFn «at» mid post s P acts :=
  ActsOKN.toActsOK (fun _ hx => CloseOKN.toCloseOK hx) acts s P h

theorem FactsOKN.toFactsOK {stepFn : State → Event → State × List Effect} :
    ∀ (facts : List (List Act × Core.Time × List Act × List Act)) (s : State), FactsOKN stepFn s facts →
      FactsOK stepFn s facts
  | [], _, _ => trivial
  | (_acts, _at, _mid, _post) :: facts, _s, ⟨h1, h2⟩ => ⟨h1.toFactActs, FactsOKN.toFactsOK facts _ h2⟩

end Progress

namespace SelfCovStep

open Progress DoneOnly

set_option linter.unusedSimpArgs false


theorem clause_of_getD {s : State} (hI : SelfCoveredInd s) (i : Nat) :
    SelfClause s.evidence s.attests (s.tasks.getD i default) := by
  rcases getD_cases s.tasks i with h | h
  · exact hI _ h
  · rw [h]; exact clause_default

theorem ind_set {s : State} {i : Nat} {T : Task} (hI : SelfCoveredInd s) (hT : SelfClause s.evidence s.attests T) :
    SelfCoveredInd { s with tasks := s.tasks.set i T } := by
  intro u hu
  rcases List.mem_or_eq_of_mem_set hu with hu | rfl
  · exact hI u hu
  · exact hT

theorem ind_pointwise {ev : List Attestation} {att : Bool} {old tasks : List Task}
    (hI : ∀ u ∈ old, SelfClause ev att u)
    (h : ∀ k, k < tasks.length → SelfClause ev att (old.getD k default) →
      SelfClause ev att (tasks.getD k default)) :
    ∀ u ∈ tasks, SelfClause ev att u := by
  intro u hu
  obtain ⟨k, hk, rfl⟩ := List.getElem_of_mem hu
  have hold : SelfClause ev att (old.getD k default) := by
    rcases getD_cases old k with hm | hm
    · exact hI _ hm
    · rw [hm]; exact clause_default
  have := h k hk hold
  rwa [List.getD_eq_getElem?_getD, List.getElem?_eq_getElem hk, Option.getD_some] at this

/-- A task running at place 0 waiting for nothing holds the clause: no place of its line is behind it. -/
theorem clause_unstarted {ev : List Attestation} {att : Bool} {T : Task} (hN : T.line.length < 2 ^ 62)
    (hu : Unstarted T) : SelfClause ev att T := by
  obtain ⟨hst, hw, hat⟩ := hu
  intro _
  refine ⟨fun k hk _ hB => ?_, fun hs => by rw [hst] at hs; exact absurd hs (by decide)⟩
  exfalso
  rcases hB with hB | hB | ⟨hB, -⟩
  · rw [hst] at hB; exact absurd hB (by decide)
  · rw [hat, Int64.lt_iff_toInt_lt, toInt_ofNat' (by omega)] at hB
    simp at hB
    omega
  · rw [hw] at hB; exact absurd hB (by decide)

/-- **The engine's own move keeps the clause** under its narrowing: it writes the place, the state (no pass) and the
wait (none), and goes back, stays, or moves past a step that attests nothing. -/
theorem clause_move {ev : List Attestation} {att : Bool} {old t : Task} (hc : SelfClause ev att old)
    (hN : old.line.length < 2 ^ 62)
    (hf : t = { old with «at» := t.«at», state := t.state, wait := "", joinUnqueued := false })
    (hst : t.state ≠ TaskPassed)
    (ha : t.«at» ≤ old.«at» ∨ t.«at» = old.«at» + 1 ∧ (stepAt old old.«at»).1.attests = false) :
    SelfClause ev att t := by
  have hl : t.line = old.line := by rw [hf]
  have hid : t.id = old.id := by rw [hf]
  have hp : t.passedHead = old.passedHead := by rw [hf]
  have hw : t.wait = "" := by rw [hf]
  intro himp
  rw [implements_line hl] at himp
  obtain ⟨h1, -⟩ := hc himp
  refine ⟨fun k hk hat hB => ?_, fun hs => absurd hs hst⟩
  rw [hl] at hk
  rw [att_line hl] at hat
  rw [own_eq hid hp]
  rcases hB with hB | hB | ⟨hB, -⟩
  · exact absurd hB hst
  · rcases ha with ha | ⟨ha, hna⟩
    · exact h1 k hk hat (Or.inr (Or.inl (Int64.lt_of_lt_of_le hB ha)))
    · rw [ha] at hB
      rcases lt_succ_cases (by omega) hB with h2 | h2
      · exact h1 k hk hat (Or.inr (Or.inl h2))
      · rw [h2] at hat
        exact absurd (hat.2.2.1.symm.trans hna) (by decide)
  · rw [hw] at hB; exact absurd hB (by decide)

/-- The frame of a state after a write, from the invariant and the loader's contracts it meets. -/
theorem frame_of_loader {s' : State} (hC : Contract s') (hL : LoaderFrame s') (hI : SelfCoveredInd s') :
    SelfFrame s' :=
  ⟨hC.1.1, fun t ht => ⟨hC.1.2.2 t ht, hL.1 t ht⟩, hL.2.1, hL.2.2.1, hI, hL.2.2.2⟩

theorem getD_mem_gen {α : Type} [Inhabited α] {l : List α} {i : Nat} (h : i < l.length) : l.getD i default ∈ l := by
  rw [List.getD_eq_getElem?_getD, List.getElem?_eq_getElem h, Option.getD_some]
  exact List.getElem_mem h

theorem le_of_le {a b : Nat} (hb : b < 2 ^ 62) (h : a ≤ b) : Int64.ofNat a ≤ Int64.ofNat b :=
  ofNat_le_ofNat (by omega) h

theorem lt_of_le_lt {a b c : Int64} (h1 : a ≤ b) (h2 : b < c) : a < c := by
  rw [Int64.le_iff_toInt_le] at h1
  rw [Int64.lt_iff_toInt_lt] at h2 ⊢
  omega

theorem lt_of_lt_le {a b c : Int64} (h1 : a < b) (h2 : b ≤ c) : a < c := by
  rw [Int64.lt_iff_toInt_lt] at h1 ⊢
  rw [Int64.le_iff_toInt_le] at h2
  omega

theorem lt_or_eq_of_place {a b : Int64} (h : a ≤ b) : a < b ∨ a = b := le_cases h

/-- The invariant reads a state's tasks, its evidence and its plan, and nothing else. -/
theorem ind_congr {s s' : State} (h : SelfCoveredInd s) (ht : s'.tasks = s.tasks) (he : s'.evidence = s.evidence)
    (ha : s'.attests = s.attests) : SelfCoveredInd s' := by
  intro u hu
  rw [he, ha]
  exact h u (by rw [← ht]; exact hu)

theorem taskAt_eq (s : State) (i : Nat) : taskAt s i = s.tasks.getD i default := rfl

/-- The handoff's clear writes the rows and the linked pull requests, and no task, evidence or plan. -/
theorem clearHandoff_fields (s : State) (i : Nat) :
    (clearHandoff s i).tasks = s.tasks ∧ (clearHandoff s i).evidence = s.evidence ∧
      (clearHandoff s i).attests = s.attests := by
  unfold clearHandoff
  dsimp only
  repeat' split
  all_goals exact ⟨rfl, rfl, rfl⟩

/-- The engine's move writes the task at `i`, the merger it owes and the rows its handoff clears: no evidence and no
plan. -/
theorem moveWrite_fields (s : State) (i : Nat) (t : Task) (merger : Bool) :
    (moveWrite s i t merger).tasks = s.tasks.set i t ∧ (moveWrite s i t merger).evidence = s.evidence ∧
      (moveWrite s i t merger).attests = s.attests := by
  unfold moveWrite
  dsimp only
  split
  · obtain ⟨h1, h2, h3⟩ := clearHandoff_fields
      (if t.state = TaskVerifying then { withTask s i t with mergerOwed := merger } else withTask s i t) i
    refine ⟨?_, ?_, ?_⟩
    · rw [h1]; split <;> rfl
    · rw [h2]; split <;> rfl
    · rw [h3]; split <;> rfl
  · split <;> exact ⟨rfl, rfl, rfl⟩

/-! ### The lines a write leaves -/

/-- `lastAux` over the first `n` steps reversed answers no place below an implementing one. -/
theorem lastAux_max (line : List LineStep) (hN : line.length < 2 ^ 62) :
    ∀ n, n ≤ line.length → ∀ j, j < n → (line.getD j default).implements = true →
      Int64.ofNat (j + 1) ≤ Rows.lastAux (line.take n).reverse (Int64.ofNat n)
  | 0, _, _, hj, _ => absurd hj (Nat.not_lt_zero _)
  | n + 1, hn, j, hj, himp => by
    have hlt : n < line.length := by omega
    have htake : (line.take (n + 1)).reverse = line.getD n default :: (line.take n).reverse := by
      rw [List.take_add_one, List.reverse_append]
      simp [List.getD_eq_getElem?_getD, hlt]
    rw [htake]
    by_cases hn' : (line.getD n default).implements = true
    · simp only [Rows.lastAux, hn', ↓reduceIte]
      exact ofNat_le_ofNat (by omega) (by omega)
    · simp only [Rows.lastAux, hn', Bool.false_eq_true, ↓reduceIte, Rows.ofNat_succ_sub]
      have hjn : j ≠ n := fun h => hn' (h ▸ himp)
      exact lastAux_max line hN n (by omega) j (by omega) himp

/-- **No implementing place stands above a task's last implementation.** -/
theorem impl_le_last {t : Task} (hN : t.line.length < 2 ^ 62) {j : Nat} (hj : j < t.line.length)
    (himp : (t.line.getD j default).implements = true) : Int64.ofNat (j + 1) ≤ lastImplementation t := by
  rw [Rows.lastImplementation_eq]
  have h := lastAux_max t.line hN t.line.length (Nat.le_refl _) j hj himp
  rwa [List.take_length] at h

/-- The step a task's line holds at a place of a prefix of another's is that other's step there. -/
theorem stepAt_pre {t T : Task} (hpre : t.line <+: T.line) (hNT : T.line.length < 2 ^ 62) {j : Nat}
    (hj : j < t.line.length) : stepAt T (Int64.ofNat (j + 1)) = stepAt t (Int64.ofNat (j + 1)) := by
  have hle : t.line.length ≤ T.line.length := hpre.length_le
  obtain ⟨tail, ht⟩ := hpre
  have hget : T.line.getD j default = t.line.getD j default := by
    rw [← ht]
    simp only [List.getD_eq_getElem?_getD, List.getElem?_append_left hj]
  rw [Rows.stepAt_place T (by omega) hNT, Rows.stepAt_place t hj (by omega), hget]

/-- **An attesting place stands past a task's own place where it stands at its last implementation**: the step there
implements, and an attesting step implements nothing. -/
theorem att_after_last {att : Bool} {t : Task} (hN : t.line.length < 2 ^ 62)
    (hA : ∀ step ∈ t.line, step.attests = true → step.implements = false ∧
      (step.phase = Testing ∧ step.role = Tester ∨ step.phase = Reviewing ∧ step.role = Reviewer ∨
        step.phase = StepPhase ∧ isLegionRole step.role = false))
    (hlast : t.«at» = lastImplementation t) (himp : implements t = true) {p : Int64} (ha : AttAt att t p) :
    t.«at» < p := by
  have hge : t.«at» ≤ p := by
    rw [hlast]
    exact Int64.not_lt.mp ha.2.2.2
  rcases le_cases hge with h | h
  · exact h
  · exfalso
    have h0 : lastImplementation t ≠ 0 := (Rows.lastImplementation_spec t hN).2 himp
    have hs := ((Rows.lastImplementation_spec t hN).1 h0).2
    rw [← hlast, h] at hs
    have := (hA _ (stepAt_mem_of_attests ha.2.2.1) ha.2.2.1).1
    rw [hs] at this
    exact absurd this (by decide)

/-- A task written with its passed head at its last implementation, running and waiting for no attestation, keeps the
clause: no place its attestation reads is behind it. -/
theorem clause_headWrite {ev : List Attestation} {att : Bool} {t T : Task} (hN : t.line.length < 2 ^ 62)
    (hA : ∀ step ∈ t.line, step.attests = true → step.implements = false ∧
      (step.phase = Testing ∧ step.role = Tester ∨ step.phase = Reviewing ∧ step.role = Reviewer ∨
        step.phase = StepPhase ∧ isLegionRole step.role = false))
    (hT : T = { t with joinedHead := T.joinedHead, passedHead := T.passedHead })
    (hst : t.state = TaskRunning) (hw : t.wait ≠ WaitAttestation)
    (hlast : t.«at» = lastImplementation t ∨ implements t = false) : SelfClause ev att T := by
  have hl : T.line = t.line := by rw [hT]
  have hat : T.«at» = t.«at» := by rw [hT]
  have hstT : T.state = t.state := by rw [hT]
  have hwT : T.wait = t.wait := by rw [hT]
  rcases hlast with hlast | hnone
  · intro himp
    have himp' : implements t = true := by rw [← implements_line hl]; exact himp
    refine ⟨fun k hk ha hB => ?_, fun hs => ?_⟩
    · exfalso
      rw [att_line hl] at ha
      have hgt := att_after_last hN hA hlast himp' ha
      rcases hB with hB | hB | ⟨hB, -⟩
      · rw [hstT, hst] at hB; exact absurd hB (by decide)
      · rw [hat] at hB; exact Int64.lt_irrefl (Int64.lt_trans hgt hB)
      · rw [hwT] at hB; exact hw hB
    · rw [hstT, hst] at hs; exact absurd hs (by decide)
  · exact clause_nonImpl (by rw [implements_line hl]; exact hnone)

/-- A task that waits for its attestation at a step whose place it holds its own current pass at, past which no place
its attestation reads stands, keeps the clause. -/
theorem clause_waitAtt {ev : List Attestation} {att : Bool} {t : Task} (hc : SelfClause ev att t)
    (hst : t.state = TaskRunning)
    (hown : implements t = true → AttAt att t t.«at» → OwnAt ev t t.«at»)
    (hafter : implements t = true → ∀ p, t.«at» < p → ¬ AttAt att t p) :
    SelfClause ev att { t with wait := WaitAttestation } := by
  intro himp
  have himp' : implements t = true := himp
  refine ⟨fun k hk ha hB => ?_, fun hs => by rw [hst] at hs; exact absurd hs (by decide)⟩
  rcases hB with hB | hB | ⟨-, hB⟩
  · rw [hst] at hB; exact absurd hB (by decide)
  · exact (hc himp').1 k hk ha (Or.inr (Or.inl hB))
  · rcases le_cases hB with hlt | heq
    · exact absurd ha (hafter himp' _ hlt)
    · rw [← heq] at ha ⊢
      exact hown himp' ha

/-- A task at place 1 keeps the clause: no place of its line is before it, and it has not passed. -/
theorem clause_atOne {ev : List Attestation} {att : Bool} {T : Task} (hN : T.line.length < 2 ^ 62)
    (hat : T.«at» = 1) (hst : T.state = TaskRunning) (hw : T.wait ≠ WaitAttestation) : SelfClause ev att T := by
  intro _
  refine ⟨fun k hk ha hB => ?_, fun hs => by rw [hst] at hs; exact absurd hs (by decide)⟩
  exfalso
  rcases hB with hB | hB | ⟨hB, -⟩
  · rw [hst] at hB; exact absurd hB (by decide)
  · rw [hat, Int64.lt_iff_toInt_lt, toInt_ofNat' (show k + 1 < 2 ^ 63 by have := hk; omega)] at hB
    simp only [Int64.toInt_one] at hB
    omega
  · exact hw hB

/-- A task the engine ends where it stands (`endTasks`: done, or verifying where it merges on an ended change, its
wait ended) keeps the clause: it is not passed, so no place is behind it that was not behind it before, and its
passed clause is vacuous. -/
theorem clause_endTask {ev : List Attestation} {att : Bool} {t : Task} (leave : Bool) (hc : SelfClause ev att t) :
    SelfClause ev att
      { t with state := (if leave = false ∧ merges t = true then TaskVerifying else TaskDone), wait := "" } := by
  refine clause_shrink hc rfl rfl rfl (fun p hB => ?_) (fun himp hs => ?_)
  · rcases hB with hB | hB | ⟨hB, -⟩
    · dsimp only at hB
      split at hB <;> exact absurd hB (by decide)
    · exact Or.inr (Or.inl hB)
    · exact absurd hB (by dsimp only; decide)
  · dsimp only at hs
    split at hs <;> exact absurd hs (by decide)

/-- **The engine's own move keeps the clause** under its narrowing: it writes the place, the state, the wait and the
heads, goes back, stays, or moves past a step that attests nothing, writes a head only at the last implementation, and
passes only where it holds its own current pass at the place it passes at. -/
theorem clause_moveB {ev : List Attestation} {att : Bool} {old t : Task} (hc : SelfClause ev att old)
    (hN : old.line.length < 2 ^ 62)
    (hA : ∀ step ∈ old.line, step.attests = true → step.implements = false ∧
      (step.phase = Testing ∧ step.role = Tester ∨ step.phase = Reviewing ∧ step.role = Reviewer ∨
        step.phase = StepPhase ∧ isLegionRole step.role = false))
    (hf : t = { old with
      «at» := t.«at», state := t.state, wait := t.wait, pass := t.pass,
      passedHead := t.passedHead, joinedHead := t.joinedHead, joinUnqueued := false })
    (hhead : t.passedHead = old.passedHead ∨ t.passedHead ≠ "" ∧
      (old.«at» = lastImplementation old ∨ implements old = false))
    (hahead : t.«at» ≤ old.«at» ∨ t.«at» = old.«at» + 1 ∧ (stepAt old old.«at»).1.attests = false)
    (hown : t.state = TaskPassed → AttAt att t t.«at» → implements t = true → OwnAt ev t t.«at»)
    (hcase : t.state ≠ TaskPassed ∧ t.wait = "" ∨
      t.state = TaskPassed ∧ t.wait = "" ∧ 0 < t.line.length ∧ t.«at» = Int64.ofNat t.line.length) :
    SelfClause ev att t := by
  have hl : t.line = old.line := by rw [hf]
  have hid : t.id = old.id := by rw [hf]
  have hw : t.wait = "" := by rcases hcase with ⟨-, h⟩ | ⟨-, h, -⟩ <;> exact h
  have hNt : t.line.length < 2 ^ 62 := by rw [hl]; exact hN
  intro himp
  have himpO : implements old = true := by rw [← implements_line hl]; exact himp
  have hbound : t.state = TaskPassed → Int64.ofNat t.line.length < t.«at» + 1 := by
    intro hs
    rcases hcase with ⟨hne, -⟩ | ⟨-, -, hpos, hat⟩
    · exact absurd hs hne
    · rw [hat]
      rw [Int64.lt_iff_toInt_lt, toInt_succ, toInt_ofNat' (by omega)]
      split <;> omega
  refine ⟨fun k hk ha hB => ?_, hbound⟩
  rw [hl] at hk
  have haO : AttAt att old (Int64.ofNat (k + 1)) := (att_line hl _).1 ha
  -- a place behind `t` below its own is behind `old`
  have hbelow : Int64.ofNat (k + 1) < t.«at» → OwnAt ev t (Int64.ofNat (k + 1)) := by
    intro hlt
    have hO : Behind old (Int64.ofNat (k + 1)) := by
      rcases hahead with hle | ⟨hsucc, hna⟩
      · exact Or.inr (Or.inl (lt_of_lt_le hlt hle))
      · rw [hsucc] at hlt
        rcases lt_succ_cases (show k + 1 < 2 ^ 63 by omega) hlt with h | h
        · exact Or.inr (Or.inl h)
        · exfalso
          rw [h] at haO
          exact absurd (haO.2.2.1.symm.trans hna) (by decide)
    have hhd : t.passedHead = old.passedHead := by
      rcases hhead with h | ⟨-, hlast | hnone⟩
      · exact h
      · exfalso
        have hgt := att_after_last hN hA hlast himpO haO
        rcases hahead with hle | ⟨hsucc, -⟩
        · exact Int64.lt_irrefl (Int64.lt_trans hgt (lt_of_lt_le hlt hle))
        · rw [hsucc] at hlt
          rcases lt_succ_cases (show k + 1 < 2 ^ 63 by omega) hlt with h | h
          · exact Int64.lt_irrefl (Int64.lt_trans hgt h)
          · rw [h] at hgt; exact Int64.lt_irrefl hgt
      · rw [hnone] at himpO; exact absurd himpO (by decide)
    rw [own_eq hid hhd]
    exact (hc himpO).1 k hk haO hO
  rcases hB with hB | hB | ⟨hB, -⟩
  · -- the task passed: every place of its line is behind it, and it passes at its own
    have hle' : Int64.ofNat (k + 1) ≤ t.«at» := by
      rcases hcase with ⟨hne, -⟩ | ⟨-, -, -, hat⟩
      · exact absurd hB hne
      · rw [hat]
        have hlen : t.line.length = old.line.length := by rw [hl]
        exact ofNat_le_ofNat (by omega) (by omega)
    rcases lt_or_eq_of_place hle' with hlt | heq
    · exact hbelow hlt
    · rw [heq] at ha ⊢
      exact hown hB ha himp
  · exact hbelow hB
  · rw [hw] at hB; exact absurd hB (by decide)

/-- A task whose line is the other's, cut or kept, on a plan that attests nothing keeps the clause: no place its
attestation reads stands, and a passed task still stands at its line's end. -/
theorem clause_lineCut {ev : List Attestation} {att : Bool} {t T : Task} (hc : SelfClause ev att t)
    (hatt : att = false) (hT : T = { t with line := T.line }) (hlen : T.line.length ≤ t.line.length)
    (hsub : implements T = true → implements t = true) (hN : t.line.length < 2 ^ 62) : SelfClause ev att T := by
  have hst : T.state = t.state := by rw [hT]
  have hat : T.«at» = t.«at» := by rw [hT]
  intro himp
  refine ⟨fun k hk ha hB => absurd ha.1 (by rw [hatt]; decide), fun hs => ?_⟩
  have hb := (hc (hsub himp)).2 (by rw [← hst]; exact hs)
  rw [hat]
  exact lt_of_le_lt (le_of_le hN hlen) hb

/-- **A task whose line grew by steps that attest nothing keeps the clause**: every place its attestation reads is a
place of the prefix, where the step and the last implementation are the other's. -/
theorem clause_prefix {ev : List Attestation} {att : Bool} {t T : Task} (hc : SelfClause ev att t)
    (hNT : T.line.length < 2 ^ 62) (hT : T = { t with line := T.line }) (hpre : t.line <+: T.line)
    (htail : ∀ step ∈ T.line.drop t.line.length, step.phase = Retro ∨ step.phase = Merging)
    (hchg : T.line ≠ t.line → t.state ≠ TaskPassed)
    (hA : ∀ step ∈ T.line, step.attests = true → step.implements = false ∧
      (step.phase = Testing ∧ step.role = Tester ∨ step.phase = Reviewing ∧ step.role = Reviewer ∨
        step.phase = StepPhase ∧ isLegionRole step.role = false)) : SelfClause ev att T := by
  have hid : T.id = t.id := by rw [hT]
  have hst : T.state = t.state := by rw [hT]
  have hat : T.«at» = t.«at» := by rw [hT]
  have hw : T.wait = t.wait := by rw [hT]
  have hph : T.passedHead = t.passedHead := by rw [hT]
  have hlele : t.line.length ≤ T.line.length := hpre.length_le
  have hNt : t.line.length < 2 ^ 62 := by omega
  have hgetpre : ∀ j, j < t.line.length → T.line.getD j default = t.line.getD j default := by
    intro j hj
    obtain ⟨tail, hap⟩ := hpre
    rw [← hap]
    simp only [List.getD_eq_getElem?_getD, List.getElem?_append_left hj]
  intro himp
  refine ⟨fun k hk ha hB => ?_, fun hs => ?_⟩
  · -- the step its attestation reads is a step of the prefix
    have hstepT : stepAt T (Int64.ofNat (k + 1)) = (T.line.getD k default, true) := Rows.stepAt_place T hk hNT
    have hattk : (T.line.getD k default).attests = true := by
      have := ha.2.2.1
      rw [hstepT] at this
      exact this
    have hmemT : T.line.getD k default ∈ T.line := getD_mem_gen hk
    have hkp : k < t.line.length := Classical.byContradiction fun hge => by
      have hge' : t.line.length ≤ k := Nat.le_of_not_lt hge
      have hmem : T.line.getD k default ∈ T.line.drop t.line.length := by
        have hd : (T.line.drop t.line.length).getD (k - t.line.length) default = T.line.getD k default := by
          simp only [List.getD_eq_getElem?_getD, List.getElem?_drop]
          congr 2
          omega
        rw [← hd]
        exact getD_mem_gen (by simp only [List.length_drop]; omega)
      rcases (hA _ hmemT hattk).2 with ⟨h1, -⟩ | ⟨h1, -⟩ | ⟨h1, -⟩ <;>
        rcases htail _ hmem with h2 | h2 <;> rw [h1] at h2 <;> exact absurd h2 (by decide)
    have hstept : stepAt T (Int64.ofNat (k + 1)) = stepAt t (Int64.ofNat (k + 1)) := stepAt_pre hpre hNT hkp
    -- the task implements where `T` does: an implementing step past the prefix is past every attesting place
    have himpt : implements t = true := Classical.byContradiction fun hnone => by
      have hnone' : implements t = false := by simpa using hnone
      exfalso
      obtain ⟨st, hstmem, hsti⟩ := List.any_eq_true.mp (himp : T.line.any (fun step => step.implements) = true)
      obtain ⟨j, hj, hjeq⟩ := List.getElem_of_mem hstmem
      have hgetj : (T.line.getD j default).implements = true := by
        rw [List.getD_eq_getElem?_getD, List.getElem?_eq_getElem hj, Option.getD_some, hjeq]
        exact hsti
      have hjp : t.line.length ≤ j := Classical.byContradiction fun hjl => by
        have hjl' : j < t.line.length := Nat.lt_of_not_le hjl
        have himpt' : implements t = true := by
          unfold implements
          rw [List.any_eq_true]
          refine ⟨t.line.getD j default, getD_mem_gen hjl', ?_⟩
          rw [← hgetpre j hjl']
          exact hgetj
        rw [hnone'] at himpt'
        exact absurd himpt' (by decide)
      have hle := impl_le_last hNT hj hgetj
      exact ha.2.2.2 (lt_of_lt_le (ofNat_lt_ofNat (by omega) (by omega)) hle)
    have hatt : AttAt att t (Int64.ofNat (k + 1)) := by
      refine ⟨ha.1, by rw [← hstept]; exact ha.2.1, by rw [← hstept]; exact ha.2.2.1, fun hlt => ?_⟩
      have h0 : lastImplementation t ≠ 0 := (Rows.lastImplementation_spec t hNt).2 himpt
      obtain ⟨hok, himpl⟩ := (Rows.lastImplementation_spec t hNt).1 h0
      obtain ⟨j, hj, hjeq⟩ := place_of_ok hNt hok
      have hgetj : (t.line.getD j default).implements = true := by
        rw [hjeq, Rows.stepAt_place t hj hNt] at himpl
        exact himpl
      have hgetT : (T.line.getD j default).implements = true := by rw [hgetpre j hj]; exact hgetj
      have hle := impl_le_last hNT (by omega) hgetT
      rw [hjeq] at hlt
      exact ha.2.2.2 (lt_of_lt_le hlt hle)
    have hBt : Behind t (Int64.ofNat (k + 1)) := by
      rcases hB with hB | hB | ⟨hB, hB'⟩
      · exact Or.inl (hst ▸ hB)
      · exact Or.inr (Or.inl (hat ▸ hB))
      · exact Or.inr (Or.inr ⟨hw ▸ hB, hat ▸ hB'⟩)
    rw [own_eq hid hph]
    exact (hc himpt).1 k hkp hatt hBt
  · by_cases hline : T.line = t.line
    · have himpt : implements t = true := by rw [← implements_line hline]; exact himp
      rw [hline, hat]
      exact (hc himpt).2 (hst ▸ hs)
    · exact absurd (hst ▸ hs) (hchg hline)

/-- The round's freshness, as `Fact.lean` states it, gives the walk's (`RoundFreshAt` of the task's index). -/
theorem roundFresh_of {s : State} {task : String} (h : Progress.RoundFresh s task) :
    RoundFresh s task := by
  intro himp ha hfound
  exact h ha.1 ha.2.2.1 ha.2.2.2 himp hfound

/-- A write that leaves the tasks, the evidence and the plan keeps the frame. -/
theorem frame_same {s s' : State} (hF : SelfFrame s) (ht : s'.tasks = s.tasks) (he : s'.evidence = s.evidence)
    (ha : s'.attests = s.attests) : SelfFrame s' := frame_congr hF ht he ha

/-- **Every engine write keeps the frame** (`EngineWrite`, `Fact.lean`), where the state after it meets the loader's
contracts. Most writes write no field the clause reads, or write each task from `s`'s with its line, place, state,
wait and passed head (`ind_pointwise`): the read's answer and the join's, the join asked again and unqueued, the run's
start and end, GitHub's state, the running steps, the ancestry read, the move time, the close hold, a told mark, the
rows and sign-offs, the retro's opening, a new generation (whose plan does not attest), an orphan's re-admission (which
carries each task where it stood), a member's clear, the owner, the tree, the tree's wait, the children's wait and
the default plan at the close. The plan's version keeps a started task's line as a prefix (`clause_prefix`), and the
run's start finds every task unstarted or at its first place (`clause_unstarted`, `clause_atOne`), as does the ready
task's join. The end of the tasks where they stand (`endTasks`: done, or verifying at an ended change's merge) passes
none and only shrinks what is behind each (`clause_endTask`).
The rest move a task: the engine's own move (`engineMove`, under its narrowing and its own pass at the place it passes
at), the wait for an attestation (`waitAttest`, at the merge's gate with its own pass there), the pass's head
(`passHead`, written only at the last implementation or for a task that implements nothing) and the review writes
(`reviewHandler`, `roundSettle`, under `RoundFresh`). -/
theorem write_selfFrame {s s' : State} {Q R : List (String × Int64)} (hw : EngineWrite s s' Q R)
    (hF : SelfFrame s) (hC : Contract s') (hL : LoaderFrame s') : SelfFrame s' := by
  cases hw with
  | readAnswer i inputs hi ha hA hr hok =>
    exact frame_of_loader hC hL (ind_set hF.ind (clause_congr (clause_of_getD hF.ind i) rfl rfl rfl rfl rfl rfl))
  | joinAnswer i head inputs blocked hw _hat =>
    refine frame_of_loader hC hL (ind_set hF.ind ?_)
    refine clause_shrink (clause_of_getD hF.ind i) rfl rfl rfl (fun p hB => ?_) (fun himp hs => ?_)
    · rcases hB with hB | hB | ⟨hB, -⟩
      · exact Or.inl hB
      · exact Or.inr (Or.inl hB)
      · exact absurd hB (by dsimp only; decide)
    · exact (clause_of_getD hF.ind i himp).2 hs
  | joinAgain i hi ha hr hw hc =>
    exact frame_of_loader hC hL (ind_set hF.ind (clause_congr (clause_of_getD hF.ind i) rfl rfl rfl rfl rfl rfl))
  | joinUnqueue i hi hr hw =>
    exact frame_of_loader hC hL (ind_set hF.ind (clause_congr (clause_of_getD hF.ind i) rfl rfl rfl rfl rfl rfl))
  | readyJoin i hr =>
    refine frame_of_loader hC hL ?_
    obtain ⟨hct, hce, hca⟩ := clearHandoff_fields (withTask s i { taskAt s i with
      «at» := 1, wait := WaitJoin, joinAttempt := (taskAt s i).joinAttempt + 1, joinUnqueued := false }) i
    refine ind_congr (ind_set hF.ind ?_) hct hce hca
    exact clause_atOne (hF.lines _ (getD_mem' hr.1)).1 rfl hr.2.1.1 (by dsimp only; decide)
  | startRun r run rows h1 h2 => exact frame_same hF rfl rfl rfl
  | retroStart r run => exact frame_same hF rfl rfl rfl
  | retroRestart r run => exact frame_same hF rfl rfl rfl
  | runEnd r h1 h2 => exact frame_same hF rfl rfl rfl
  | snapshot ra h1 => exact frame_same hF rfl rfl rfl
  | moved m h1 => exact frame_same hF rfl rfl rfl
  | closeHeldWrite held => exact frame_same hF rfl rfl rfl
  | tell m h1 h2 => exact frame_same hF rfl rfl rfl
  | signedOff i c h1 h2 h3 h4 => exact frame_same hF rfl rfl rfl
  | signOffTaken i h1 h2 => exact frame_same hF rfl rfl rfl
  | retroOpens g b rs h1 h2 => exact frame_same hF rfl rfl rfl
  | rowWrite rows h1 => exact frame_same hF rfl rfl rfl
  | owner o => exact frame_same hF rfl rfl rfl
  | tree tr o => exact frame_same hF rfl rfl rfl
  | treeWaits b => exact frame_same hF rfl rfl rfl
  | childrenWaitEnd h1 => exact frame_same hF rfl rfl rfl
  | wanted => exact frame_same hF rfl rfl rfl
  | gitHub s' hkeep hg =>
    refine frame_of_loader hC hL ?_
    obtain ⟨-, -, hlen, hT, he⟩ := hg
    have hev : s'.evidence = s.evidence := by rw [he]
    have hat : s'.attests = s.attests := by rw [he]
    intro u hu
    rw [hev, hat]
    refine ind_pointwise (old := s.tasks) hF.ind (fun k hk hc => ?_) u hu
    have he' := hT k (by omega)
    rw [taskAt_eq, taskAt_eq] at he'
    rw [he'.1]
    exact clause_congr hc rfl rfl rfl rfl rfl rfl
  | ancestry tasks ha =>
    refine frame_of_loader hC hL ?_
    show ∀ u ∈ tasks, SelfClause _ _ u
    refine ind_pointwise (old := s.tasks) hF.ind fun k hk hc => ?_
    have he := (ha.2 k hk).1
    rw [he]
    exact clause_congr hc rfl rfl rfl rfl rfl rfl
  | readmitCarried s' rs hli hgen hlen hT hrows hrs hmv he =>
    refine frame_of_loader hC hL ?_
    have hev : s'.evidence = s.evidence := by rw [he]
    have hat : s'.attests = s.attests := by rw [he]
    intro u hu
    rw [hev, hat]
    refine ind_pointwise (old := s.tasks) hF.ind (fun k hk hc => ?_) u hu
    have he' := hT k (by omega)
    rw [taskAt_eq, taskAt_eq] at he'
    rw [he']
    refine clause_shrink hc rfl rfl rfl (fun p hB => ?_) (fun himp hs => (hc himp).2 hs)
    rcases hB with hB | hB | ⟨hB, hB'⟩
    · exact Or.inl hB
    · exact Or.inr (Or.inl hB)
    · refine Or.inr (Or.inr ⟨?_, hB'⟩)
      revert hB
      dsimp only
      split
      · intro h
        exact absurd h (by decide)
      · exact fun h => h
  | treeClear s' hrows hpulls hgiven hrlen hruns hlen hT he =>
    refine frame_of_loader hC hL ?_
    have hev : s'.evidence = s.evidence := by rw [he]
    have hat : s'.attests = s.attests := by rw [he]
    intro u hu
    rw [hev, hat]
    refine ind_pointwise (old := s.tasks) hF.ind (fun k hk hc => ?_) u hu
    have he' := hT k (by omega)
    rw [taskAt_eq, taskAt_eq] at he'
    rcases he' with h1 | ⟨-, h1⟩ <;> rw [h1] <;> exact clause_congr hc rfl rfl rfl rfl rfl rfl
  | newRun s' st at' line rs hgen htasks hstate hrows hpulls hrs hmv _himp _hII _hAS he =>
    refine frame_of_loader hC hL ?_
    have hat : s'.attests = false := by rw [he]
    intro u hu himp
    refine ⟨fun k hk ha hB => absurd ha.1 (by rw [hat]; decide), fun hs => ?_⟩
    rw [htasks, List.mem_singleton] at hu
    rw [hu] at hs
    unfold noPlanTask at hs
    dsimp only at hs
    rcases hstate with ⟨hr, -, -⟩ | ⟨hd, -⟩
    · rw [hr] at hs; exact absurd hs (by decide)
    · rw [hd] at hs; exact absurd hs (by decide)
  | endTasks ts leave hlen hT =>
    refine frame_of_loader hC hL ?_
    show ∀ u ∈ ts, SelfClause s.evidence s.attests u
    refine ind_pointwise (old := s.tasks) hF.ind fun k hk hc => ?_
    rw [hT k (by omega), taskAt_eq]
    exact clause_endTask leave hc
  | defaultPlanAtClose st at' old line hout htasks hdone =>
    refine frame_of_loader hC hL ?_
    intro u hu
    have hN := hC.1.2.2 _ hu
    rw [List.mem_singleton.mp hu] at hN ⊢
    exact clause_unstarted hN ⟨rfl, rfl, rfl⟩
  | runStarted tasks hatt hlen hT hplace =>
    refine frame_of_loader hC hL ?_
    show ∀ u ∈ tasks, SelfClause _ _ u
    intro u hu
    obtain ⟨k, hk, hkeq⟩ := List.getElem_of_mem hu
    have hget : tasks.getD k default = u := by
      rw [List.getD_eq_getElem?_getD, List.getElem?_eq_getElem hk, Option.getD_some, hkeq]
    obtain ⟨hf, hline⟩ := hT k (by omega)
    have hNold := (hF.lines _ (getD_mem' (show k < s.tasks.length by omega))).1
    have hNnew : (tasks.getD k default).line.length < 2 ^ 62 := by
      rcases hline with h | h
      · rw [h]; exact hNold
      · rw [h]
        unfold besideMerge
        split
        · exact Nat.lt_of_le_of_lt (List.length_filter_le _ _) hNold
        · exact hNold
    rw [← hget, hf]
    rcases hplace _ (getD_mem' (show k < s.tasks.length by omega)) with hun | ⟨hat1, hst, hw, -, -⟩
    · exact clause_unstarted hNnew hun
    · exact clause_atOne hNnew hat1 hst hw
  | replan tasks rows planRoles hli _hover hstarted hfresh hnodup hrows =>
    refine frame_of_loader hC hL ?_
    show ∀ u ∈ tasks, SelfClause _ _ u
    intro u hu
    rcases Classical.em (∀ t ∈ s.tasks, t.id = u.id → Unstarted t) with hun | hun
    · exact clause_unstarted (hC.1.2.2 _ hu) (hfresh u hu hun)
    · obtain ⟨t, ht, hid, hstart⟩ : ∃ t, t ∈ s.tasks ∧ t.id = u.id ∧ ¬ Unstarted t :=
        Classical.byContradiction fun hno => hun fun t ht hid =>
          Classical.byContradiction fun hns => hno ⟨t, ht, hid, hns⟩
      obtain ⟨t', ht', hfields, hpre, htail, hchg⟩ := hstarted t ht hstart
      have hidt : t'.id = u.id := by rw [hfields]; exact hid
      have : t' = u := eq_of_id hnodup ht' hu hidt
      subst this
      exact clause_prefix (hF.ind t ht) (hC.1.2.2 _ hu) hfields hpre
        (fun step hs => htail step hs) hchg (hL.1 _ hu)
  | versionChange v hli hout hver hadd hfin hkeep hnd =>
    refine frame_of_loader hC hL ?_
    intro u hu
    obtain ⟨t, ht, rfl⟩ := List.mem_map.mp hu
    rcases written_mem_or_unstarted ht with hx | hs
    · have hc := hF.ind t hx
      by_cases hv : t.state = TaskVerifying
      · refine clause_congr (clause_endTask true hc) rfl rfl ?_ rfl (hfin t hx).2 rfl
        dsimp only
        simp [hv]
      · refine clause_congr hc rfl rfl ?_ rfl rfl rfl
        dsimp only
        have h' : (t.state == TaskVerifying) = false := by simpa using hv
        simp only [h', Bool.false_eq_true, ↓reduceIte]
    · exact clause_unstarted (hC.1.2.2 _ hu) (carriedOf_unstarted hs)
  | versionKept v _ _ _ hfin _ _ =>
    refine frame_of_loader hC hL ?_
    intro u hu
    rcases written_mem_or_unstarted hu with hx | hs
    · exact hF.ind u hx
    · exact clause_unstarted (hC.1.2.2 _ hu) hs
  | keptChange _ _ _ _ hfin =>
    refine frame_of_loader hC hL ?_
    intro u hu
    obtain ⟨t, ht, rfl⟩ := List.mem_map.mp hu
    rcases (hfin t ht).1 with hp | hd | hs
    · have hc := hF.ind t ht
      refine clause_congr hc rfl rfl ?_ rfl rfl rfl
      dsimp only
      have h' : (t.state == TaskVerifying) = false := by rw [hp]; decide
      simp only [h', Bool.false_eq_true, ↓reduceIte]
    · have hc := hF.ind t ht
      by_cases hv : t.state = TaskVerifying
      · refine clause_congr (clause_endTask true hc) rfl rfl ?_ rfl (hfin t ht).2 rfl
        dsimp only
        simp [hv]
      · refine clause_congr hc rfl rfl ?_ rfl rfl rfl
        dsimp only
        have h' : (t.state == TaskVerifying) = false := by simpa using hv
        simp only [h', Bool.false_eq_true, ↓reduceIte]
    · exact clause_unstarted (hC.1.2.2 _ hu) (carriedOf_unstarted hs)
  | engineMove i t merger ra hi hfields hpass hhead hahead hrec hown _hstart _hready _hfin hcase hmerger hsnap =>
    obtain ⟨ht1, ht2, ht3⟩ := moveWrite_fields s i t merger
    refine frame_of_loader hC hL (ind_congr (ind_set hF.ind ?_) ht1 ht2 ht3)
    have hN := (hF.lines _ (getD_mem' hi)).1
    have hA := (hF.lines _ (getD_mem' hi)).2
    refine clause_moveB (clause_of_getD hF.ind i) hN hA hfields (hhead.imp id fun h => ⟨h.1, h.2.1⟩) hahead ?_ ?_
    · intro hs ha himp
      exact hown hs ha.2.2.1 ha.2.2.2 himp
    · rcases hcase with ⟨hd, hw⟩ | ⟨hr, hw, hok⟩ | ⟨hp, hw, hatt, hm, hpos, hat⟩
      · refine Or.inl ⟨?_, hw⟩
        intro hp
        unfold isDone at hd
        rw [hp] at hd
        exact absurd hd (by decide)
      · exact Or.inl ⟨by rw [hr]; decide, hw⟩
      · exact Or.inr ⟨hp, hw, hpos, hat⟩
  | waitAttest i ra hi hatt hrun hwait hstep hmerges hls hhead hown hsnap =>
    refine frame_of_loader hC hL (ind_congr (ind_set hF.ind ?_) rfl rfl rfl)
    have hN := (hF.lines _ (getD_mem' hi)).1
    have hA := (hF.lines _ (getD_mem' hi)).2
    refine clause_waitAtt (clause_of_getD hF.ind i) hrun ?_ ?_
    · intro himp ha
      exact hown ha.2.2.1 ha.2.2.2 himp
    · intro himp p hlt ha
      have h1 : isStepPlace (taskAt s i) (taskAt s i).«at» = true := ((Bool.and_eq_true _ _).mp hls).1
      have h2 : isStepPlace (taskAt s i) ((taskAt s i).«at» + 1) = false := by
        have h := ((Bool.and_eq_true _ _).mp hls).2
        cases hv : isStepPlace (taskAt s i) ((taskAt s i).«at» + 1) with
        | false => rfl
        | true => rw [hv] at h; exact absurd h (by decide)
      have := no_step_after hN (hF.steps _ (getD_mem' hi)) h1 h2 p hlt
      rw [att_step hA ha] at this
      exact absurd this (by decide)
  | passHead i head passed hi hatt hrun hwait hstep hne hwhere =>
    refine frame_of_loader hC hL (ind_set hF.ind ?_)
    have hN := (hF.lines _ (getD_mem' hi)).1
    have hA := (hF.lines _ (getD_mem' hi)).2
    cases passed with
    | false =>
      exact clause_congr (clause_of_getD hF.ind i) rfl rfl rfl rfl rfl rfl
    | true =>
      exact clause_headWrite hN hA rfl hrun hwait (hwhere rfl)
  | reviewHandler at' v hl hfr => exact reviewHandler_frame _ at' v hF (roundFresh_of hfr)
  | roundSettle at' task before said answered hl hfr =>
    exact roundSettle_frame _ at' task before said answered hF (roundFresh_of hfr)


/-! ## Every act list, fact and run -/

/-- Every act list `ActsOKN` admits keeps the frame, and ends where `final` holds. -/
theorem actsN_selfFrame {guard : State → Act → Prop} {final : State → Prop} :
    ∀ (acts : List Act) (s : State) (P : List (String × Int64)), SelfFrame s →
      ActsOKN step guard final s P acts → SelfFrame (runActs step s acts) ∧ final (runActs step s acts)
  | [], _, _, h, hF => ⟨h, hF.2⟩
  | .event e :: acts, s, P, h, hF => by
    obtain ⟨-, -, hR, -, hF⟩ := hF
    exact actsN_selfFrame acts (step s e).1 (pendAfter P e) (step_selfFrame s e h hR) hF
  | .write s' :: acts, s, P, h, hF => by
    obtain ⟨-, Q, R, hw, hC, -, -, hL, hF⟩ := hF
    exact actsN_selfFrame acts s' _ (write_selfFrame hw h hC hL) hF

theorem newSettle_kind (at' : Core.Time) : (NewSettle at').kind = EventReport → False := by
  unfold NewSettle EventSettle EventReport
  intro h
  simp at h

theorem newAgentAvailable_kind (at' : Core.Time) (g : Int64) :
    (NewAgentAvailable at' g).kind = EventReport → False := by
  unfold NewAgentAvailable EventAgentAvailable EventReport
  intro h
  simp at h

/-- The close of a fact keeps the frame: its `Settle`, the engine's acts inside it, its `AgentAvailable`, and the acts
after it. -/
theorem close_selfFrame (s : State) («at» : Core.Time) (mid post : List Act) (h : SelfFrame s)
    (hC : CloseOKN step «at» mid post s) : SelfFrame (closeFact step s «at» mid post) := by
  obtain ⟨-, hM⟩ := hC
  obtain ⟨h2, -, hpost⟩ := actsN_selfFrame mid _ []
    (step_selfFrame s (NewSettle «at») h fun hk => (newSettle_kind «at» hk).elim) hM
  have h3 := step_selfFrame _ (NewAgentAvailable «at» (step s (NewSettle «at»)).1.generation) h2
    fun hk => (newAgentAvailable_kind _ _ hk).elim
  exact (actsN_selfFrame post _ [] h3 hpost).1

/-- **Every fact keeps `SelfFrame`, so `SelfCoveredInd`.** -/
theorem factOf_selfFrame {s : State} {acts : List Act} {«at» : Core.Time} {mid post : List Act} (h : SelfFrame s)
    (hF : FactActsN step «at» mid post s [] acts) : SelfFrame (factOf step s acts «at» mid post) := by
  obtain ⟨h1, hc⟩ := actsN_selfFrame acts s [] h hF
  exact close_selfFrame _ «at» mid post h1 hc

theorem factOf_selfCoveredInd {s : State} {acts : List Act} {«at» : Core.Time} {mid post : List Act}
    (h : SelfFrame s) (hF : FactActsN step «at» mid post s [] acts) :
    SelfCoveredInd (factOf step s acts «at» mid post) :=
  (factOf_selfFrame h hF).ind

/-- **Every run of facts keeps `SelfFrame`, so `SelfCoveredInd`.** -/
theorem runFacts_selfFrame :
    ∀ (facts : List (List Act × Core.Time × List Act × List Act)) (s : State), SelfFrame s →
      FactsOKN step s facts → SelfFrame (runFacts step s facts)
  | [], _, h, _ => h
  | (acts, «at», mid, post) :: facts, s, h, hok => by
    have hok' : FactActsN step «at» mid post s [] acts ∧ FactsOKN step (factOf step s acts «at» mid post) facts := hok
    rw [runFacts]
    exact runFacts_selfFrame facts _ (factOf_selfFrame h hok'.1) hok'.2

theorem runFacts_selfCoveredInd (facts : List (List Act × Core.Time × List Act × List Act)) (s : State)
    (h : SelfFrame s)
    (hok : FactsOKN step s facts) : SelfCoveredInd (runFacts step s facts) :=
  (runFacts_selfFrame facts s h hok).ind

end SelfCovStep

end Workflow

/-- info: 'ProgressLine.Workflow.SelfCovStep.write_selfFrame' depends on axioms: [propext, Classical.choice, Quot.sound] -/
#guard_msgs in #print axioms _root_.ProgressLine.Workflow.SelfCovStep.write_selfFrame
/-- info: 'ProgressLine.Workflow.SelfCovStep.actsN_selfFrame' depends on axioms: [propext, Classical.choice, Quot.sound] -/
#guard_msgs in #print axioms _root_.ProgressLine.Workflow.SelfCovStep.actsN_selfFrame
/-- info: 'ProgressLine.Workflow.SelfCovStep.factOf_selfFrame' depends on axioms: [propext, Classical.choice, Quot.sound] -/
#guard_msgs in #print axioms _root_.ProgressLine.Workflow.SelfCovStep.factOf_selfFrame
/-- info: 'ProgressLine.Workflow.SelfCovStep.runFacts_selfFrame' depends on axioms: [propext, Classical.choice, Quot.sound] -/
#guard_msgs in #print axioms _root_.ProgressLine.Workflow.SelfCovStep.runFacts_selfFrame
/-- info: 'ProgressLine.Workflow.SelfCovStep.factOf_selfCoveredInd' depends on axioms: [propext, Classical.choice, Quot.sound] -/
#guard_msgs in #print axioms _root_.ProgressLine.Workflow.SelfCovStep.factOf_selfCoveredInd
/-- info: 'ProgressLine.Workflow.SelfCovStep.runFacts_selfCoveredInd' depends on axioms: [propext, Classical.choice, Quot.sound] -/
#guard_msgs in #print axioms _root_.ProgressLine.Workflow.SelfCovStep.runFacts_selfCoveredInd
/-- info: 'ProgressLine.Workflow.Progress.FactsOKN.toFactsOK' depends on axioms: [propext, Classical.choice, Quot.sound] -/
#guard_msgs in #print axioms _root_.ProgressLine.Workflow.Progress.FactsOKN.toFactsOK

end ProgressLine
