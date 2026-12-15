import Cores.Workflow.Rows.Return

/-!
# The agents the round cap prompts, read from doc.go

doc.go, "To count a review round" (lines 759-762): where CapTold changed, the round tells "of the cap's
prompt to each agent of T's steps of the type planning, implementation, testing or review the owner does not
work, by the claim of the step's run of the highest entry, else its step's, one agent per claim."
`docCapAgents` writes those agents from the words: the prompted steps of `T`'s line in order (`promptedFrom`),
each with the claim it prompts by (`promptClaim`, from the step's run of the highest entry, `highestRun`), and one
agent per claim (`claimAgent`). `capAgents_doc` proves the copy's `capAgents` names exactly them, for a line of
fewer than `2 ^ 62` steps, as the other rows assume. `highestRun_spec` says which run is the highest: of equal
entries, the first in the runs, as the copy keeps it. `docCapAgents_claim`, `docCapAgents_nodup` and
`docCapAgents_complete` read the list back: each agent's claim is the claim of a prompted step, no claim stands
twice, and each prompted step with a claim has its agent, which holds its type.
-/

namespace Workflow.Rows

open Workflow

set_option linter.unusedSimpArgs false

/-! ## The words -/

/-- doc.go: the four types whose steps the cap prompts. -/
def CapType (type : String) : Prop :=
  type = "planning" ∨ type = "implementation" ∨ type = "testing" ∨ type = "review"

/-- doc.go: a step of a task's line the cap prompts. It is a step, so its place is a step place, whose phase
is neither retro nor merging (doc.go line 90); its type is one of the four; and the owner does not work it. -/
def Prompted (step : LineStep) : Prop :=
  step.phase ≠ Retro ∧ step.phase ≠ Merging ∧ CapType step.type ∧ step.owner = false

instance (step : LineStep) : Decidable (Prompted step) := by
  unfold Prompted CapType; infer_instance

/-- The run of task `id` at place `p` of the highest entry in `runs`, none where no run of `id` stands at
`p`. Of runs of equal entries it is the first in `runs`, as the copy keeps it (`highestRun_spec`). -/
def highestRun (id : String) (p : Int64) : List Run → Option Run
  | [] => none
  | r :: rs =>
    if r.task = id ∧ r.place = p then
      match highestRun id p rs with
      | some r' => if r.entry < r'.entry then some r' else some r
      | none => some r
    else highestRun id p rs

/-- doc.go: the claim the step `step` at place `p` of `T` prompts by: the claim of the step's run of the
highest entry, else the step's own. -/
def promptClaim (s : State) (T : Task) (p : Int64) (step : LineStep) : String :=
  match highestRun T.id p s.runs with
  | some r => r.claim
  | none => step.claim

/-- The prompted steps of `T` from step `j` on, `l` being its line from there (step `j` stands at place
`j + 1`), each with the claim it prompts by, in line order. A step whose claim is empty prompts no one. -/
def promptedFrom (s : State) (T : Task) : Nat → List LineStep → List (String × LineStep)
  | _, [] => []
  | j, step :: rest =>
    if Prompted step ∧ promptClaim s T (Int64.ofNat (j + 1)) step ≠ "" then
      (promptClaim s T (Int64.ofNat (j + 1)) step, step) :: promptedFrom s T (j + 1) rest
    else promptedFrom s T (j + 1) rest

/-- `kept` with `x` added at its end where `x` is not in it yet. -/
def keepNew (kept : List String) (x : String) : List String :=
  if x ∈ kept then kept else kept ++ [x]

/-- `l` in order without repeats: each element where it first stands. -/
def distinct (l : List String) : List String :=
  l.foldl keepNew []

/-- The agent of claim `c` among the prompted steps `P`: its role is that of the first step with claim `c`,
its types the types of the steps with claim `c`, in order without repeats. -/
def claimAgent (P : List (String × LineStep)) (c : String) : CapAgent :=
  { claim := c, role := ((P.filter (·.1 == c)).headD default).2.role,
    types := distinct ((P.filter (·.1 == c)).map (·.2.type)) }

/-- One agent per claim of the prompted steps `P`, in the order of the first step with that claim. -/
def agentsOf (P : List (String × LineStep)) : List CapAgent :=
  (distinct (P.map (·.1))).map (claimAgent P)

/-- doc.go: the agents the cap prompts, one per claim of `T`'s prompted steps. -/
def docCapAgents (s : State) (T : Task) : List CapAgent :=
  agentsOf (promptedFrom s T 0 T.line)

/-! ## The highest run -/

theorem highestRun_none (id : String) (p : Int64) :
    ∀ runs, highestRun id p runs = none ↔ ∀ r ∈ runs, ¬ (r.task = id ∧ r.place = p)
  | [] => by simp [highestRun]
  | r :: rs => by
    have ih := highestRun_none id p rs
    unfold highestRun
    by_cases hm : r.task = id ∧ r.place = p
    · simp only [hm, and_self, ↓reduceIte, List.mem_cons, forall_eq_or_imp, not_true_eq_false, false_and,
        iff_false]
      split <;> (try split) <;> simp
    · simp only [hm, ↓reduceIte, List.mem_cons, forall_eq_or_imp, not_false_eq_true, true_and]
      exact ih

/-- The highest run is a run of `id` at `p`, no such run has a higher entry, and every such run before it in
`runs` has a lower entry: of equal entries the first is kept. -/
theorem highestRun_spec (id : String) (p : Int64) :
    ∀ runs r, highestRun id p runs = some r →
      r.task = id ∧ r.place = p ∧ (∀ r' ∈ runs, r'.task = id → r'.place = p → r'.entry ≤ r.entry) ∧
      ∃ pre post, runs = pre ++ r :: post ∧ ∀ r' ∈ pre, r'.task = id → r'.place = p → r'.entry < r.entry
  | [], _, h => by simp [highestRun] at h
  | x :: rs, r, h => by
    unfold highestRun at h
    by_cases hm : x.task = id ∧ x.place = p
    · simp only [hm, and_self, ↓reduceIte] at h
      cases hh : highestRun id p rs with
      | none =>
        rw [hh] at h
        obtain rfl := Option.some.inj h
        have hn := (highestRun_none id p rs).1 hh
        refine ⟨hm.1, hm.2, ?_, [], rs, rfl, by simp⟩
        intro r' hr' h1 h2
        rcases List.mem_cons.1 hr' with rfl | hr'
        · exact Int64.le_refl _
        · exact absurd ⟨h1, h2⟩ (hn r' hr')
      | some y =>
        rw [hh] at h
        obtain ⟨hy1, hy2, hymax, pre, post, hrs, hpre⟩ := highestRun_spec id p rs y hh
        by_cases hl : x.entry < y.entry
        · simp only [hl, ↓reduceIte, Option.some.injEq] at h
          subst h
          refine ⟨hy1, hy2, ?_, x :: pre, post, by rw [hrs]; rfl, ?_⟩
          · intro r' hr' h1 h2
            rcases List.mem_cons.1 hr' with rfl | hr'
            · exact Int64.le_of_lt hl
            · exact hymax r' hr' h1 h2
          · intro r' hr' h1 h2
            rcases List.mem_cons.1 hr' with rfl | hr'
            · exact hl
            · exact hpre r' hr' h1 h2
        · simp only [hl, ↓reduceIte, Option.some.injEq] at h
          subst h
          refine ⟨hm.1, hm.2, ?_, [], rs, rfl, by simp⟩
          intro r' hr' h1 h2
          rcases List.mem_cons.1 hr' with rfl | hr'
          · exact Int64.le_refl _
          · have := hymax r' hr' h1 h2
            rw [Int64.le_iff_toInt_le] at this ⊢
            rw [Int64.lt_iff_toInt_lt] at hl
            omega
    · simp only [hm, ↓reduceIte] at h
      obtain ⟨h1, h2, hmax, pre, post, hrs, hpre⟩ := highestRun_spec id p rs r h
      refine ⟨h1, h2, ?_, x :: pre, post, by rw [hrs]; rfl, ?_⟩
      · intro r' hr' h1 h2
        rcases List.mem_cons.1 hr' with rfl | hr'
        · exact absurd ⟨h1, h2⟩ hm
        · exact hmax r' hr' h1 h2
      · intro r' hr' h1 h2
        rcases List.mem_cons.1 hr' with rfl | hr'
        · exact absurd ⟨h1, h2⟩ hm
        · exact hpre r' hr' h1 h2

/-- info: 'Workflow.Rows.highestRun_spec' depends on axioms: [propext, Quot.sound] -/
#guard_msgs in #print axioms highestRun_spec

/-! ## The copy's loops -/

/-- What the copy's loop over the runs hands back from `(l, b)`, `b` saying a run is kept, given the highest
run of the rest. -/
def keptRun (l : Run) (b : Bool) : Option Run → Run × Bool
  | none => (l, b)
  | some r => if b = true ∧ ¬ l.entry < r.entry then (l, b) else (r, true)

theorem highestRun_cons_of {id : String} {p : Int64} {r : Run} (rs : List Run) (hm : r.task = id ∧ r.place = p) :
    highestRun id p (r :: rs) =
      match highestRun id p rs with
      | some r' => if r.entry < r'.entry then some r' else some r
      | none => some r := by
  simp only [highestRun, hm, and_self, ↓reduceIte]

theorem highestRun_cons_not {id : String} {p : Int64} {r : Run} (rs : List Run) (hm : ¬ (r.task = id ∧ r.place = p)) :
    highestRun id p (r :: rs) = highestRun id p rs := by
  simp only [highestRun, hm, ↓reduceIte]

/-- The copy's loop over the runs, whose pass `f` is the one `capAgents` runs, hands back the highest run of
the task at the place. -/
theorem runsLoop (id : String) (p : Int64) (f : Run → Run × Bool → Id (ForInStep (Run × Bool)))
    (hf : ∀ r l b, f r (l, b) =
      if (r.task == id && r.place == p && (!b || decide (r.entry > l.entry))) = true then pure (.yield (r, true))
      else pure (.yield (l, b))) :
    ∀ (runs : List Run) (l : Run) (b : Bool), forIn runs (l, b) f = pure (keptRun l b (highestRun id p runs))
  | [], l, b => rfl
  | r :: rs, l, b => by
    rw [List.forIn_cons, hf]
    have ih := runsLoop id p f hf rs
    by_cases hm : r.task = id ∧ r.place = p
    · rw [highestRun_cons_of rs hm]
      by_cases hk : (!b || decide (r.entry > l.entry)) = true
      · have hc : (r.task == id && r.place == p && (!b || decide (r.entry > l.entry))) = true := by
          simp only [hm.1, hm.2, beq_self_eq_true, hk, Bool.and_self]
        simp only [hc, ↓reduceIte]
        show forIn rs (r, true) f = _
        rw [ih]
        have hk' : b = false ∨ l.entry < r.entry := by
          cases b <;> simp_all
        cases highestRun id p rs with
        | none =>
          rcases hk' with rfl | hk'
          · simp [keptRun]
          · simp [keptRun, hk']
        | some y =>
          by_cases hl : r.entry < y.entry
          · rcases hk' with rfl | hk'
            · simp [keptRun, hl]
            · have : l.entry < y.entry := by
                rw [Int64.lt_iff_toInt_lt] at hl hk' ⊢; omega
              simp [keptRun, hl, this]
          · rcases hk' with rfl | hk'
            · simp [keptRun, hl]
            · simp [keptRun, hl, hk']
      · have hc : (r.task == id && r.place == p && (!b || decide (r.entry > l.entry))) = false := by
          rw [show (r.task == id && r.place == p) = true by simp [hm.1, hm.2], Bool.true_and]
          simpa using hk
        simp only [hc, Bool.false_eq_true, ↓reduceIte]
        show forIn rs (l, b) f = _
        rw [ih]
        have hb : b = true := by cases b <;> simp_all
        have hle : ¬ l.entry < r.entry := by simpa [hb] using hk
        subst hb
        cases highestRun id p rs with
        | none => simp [keptRun, hle]
        | some y =>
          by_cases hl : r.entry < y.entry
          · simp [keptRun, hl]
          · have : ¬ l.entry < y.entry := by
              rw [Int64.lt_iff_toInt_lt] at hl hle ⊢; omega
            simp [keptRun, hl, hle, this]
    · have hc : (r.task == id && r.place == p && (!b || decide (r.entry > l.entry))) = false := by
        simp only [Bool.and_eq_false_iff, beq_eq_false_iff_ne, ne_eq]
        exact Or.inl (by
          by_cases h1 : r.task = id
          · exact Or.inr fun h2 => hm ⟨h1, h2⟩
          · exact Or.inl h1)
      simp only [hc, Bool.false_eq_true, ↓reduceIte]
      show forIn rs (l, b) f = _
      rw [ih, highestRun_cons_not rs hm]

/-- The copy's search of the agents for one of claim `c`, whose pass `f` is the one `capAgents` runs, finds the
first. -/
theorem indexLoop (c : String) (f : CapAgent → Option Nat × Nat → Id (ForInStep (Option Nat × Nat)))
    (hf : ∀ a idx i, f a (idx, i) =
      if (idx.isNone && a.claim == c) = true then pure (.yield (some i, i + 1)) else pure (.yield (idx, i + 1))) :
    ∀ (agents : List CapAgent) (idx : Option Nat) (i : Nat),
      forIn agents (idx, i) f =
        pure ((match idx with
          | some k => some k
          | none => (agents.findIdx? (·.claim == c)).map (· + i)), i + agents.length)
  | [], idx, i => by cases idx <;> rfl
  | a :: rest, idx, i => by
    rw [List.forIn_cons, hf, List.length_cons, show i + (rest.length + 1) = i + 1 + rest.length by omega]
    cases idx with
    | some k =>
      simp only [Option.isNone_some, Bool.false_and, Bool.false_eq_true, ↓reduceIte]
      exact indexLoop c f hf rest (some k) (i + 1)
    | none =>
      by_cases ha : a.claim = c
      · simp only [Option.isNone_none, ha, beq_self_eq_true, Bool.and_self, ↓reduceIte]
        show forIn rest (some i, i + 1) f = _
        rw [indexLoop c f hf rest (some i) (i + 1)]
        simp [List.findIdx?_cons, ha]
      · have hb : (a.claim == c) = false := by simpa using ha
        simp only [Option.isNone_none, hb, Bool.and_false, Bool.false_eq_true, ↓reduceIte]
        show forIn rest (none, i + 1) f = _
        rw [indexLoop c f hf rest none (i + 1), List.findIdx?_cons]
        simp only [hb, Bool.false_eq_true, ↓reduceIte, Option.map_map]
        congr 3
        funext n
        simp only [Function.comp_apply]
        omega

/-! ## In order without repeats -/

theorem foldl_keepNew_mem (x : String) : ∀ (l acc : List String), x ∈ l.foldl keepNew acc ↔ x ∈ acc ∨ x ∈ l
  | [], acc => by simp
  | y :: ys, acc => by
    rw [List.foldl_cons, foldl_keepNew_mem x ys]
    unfold keepNew
    split
    · rename_i hy
      constructor
      · rintro (h | h)
        · exact Or.inl h
        · exact Or.inr (List.mem_cons_of_mem _ h)
      · rintro (h | h)
        · exact Or.inl h
        · rcases List.mem_cons.1 h with rfl | h
          · exact Or.inl hy
          · exact Or.inr h
    · simp only [List.mem_append, List.mem_cons, List.not_mem_nil, or_false, or_assoc]

theorem foldl_keepNew_nodup : ∀ (l acc : List String), acc.Nodup → (l.foldl keepNew acc).Nodup
  | [], acc, h => h
  | y :: ys, acc, h => by
    rw [List.foldl_cons]
    refine foldl_keepNew_nodup ys _ ?_
    unfold keepNew
    split
    · exact h
    · rename_i hy
      refine List.nodup_append.2 ⟨h, List.nodup_cons.2 ⟨List.not_mem_nil, List.nodup_nil⟩, fun a ha b hb => ?_⟩
      rw [List.mem_singleton.1 hb]
      exact fun hay => hy (hay ▸ ha)

theorem mem_distinct (x : String) (l : List String) : x ∈ distinct l ↔ x ∈ l := by
  unfold distinct
  rw [foldl_keepNew_mem]
  simp

theorem nodup_distinct (l : List String) : (distinct l).Nodup :=
  foldl_keepNew_nodup l [] List.nodup_nil

theorem distinct_append_single (l : List String) (x : String) :
    distinct (l ++ [x]) = keepNew (distinct l) x := by
  unfold distinct
  rw [List.foldl_append]
  rfl

/-! ## The copy's agents, one prompted step at a time -/

/-- One pass of the copy's agent loop over the prompted step `x` (its claim, its step): the agent of its claim
gains its type where it has not that type yet, and a claim no agent has gives a new agent. -/
def addAgent (agents : List CapAgent) (x : String × LineStep) : List CapAgent :=
  match agents.findIdx? (·.claim == x.1) with
  | some k =>
    let a := agents.getD k default
    if (!a.types.contains x.2.type) = true then
      agents.set k { claim := a.claim, role := a.role, types := a.types ++ [x.2.type] }
    else agents
  | none => agents ++ [{ claim := x.1, role := x.2.role, types := [x.2.type] }]

/-- The search for an agent of claim `c` among agents one per claim of `L`, and the write of the one it finds. -/
theorem find_claim (f : String → CapAgent) (hf : ∀ d, (f d).claim = d) (c : String) (v : CapAgent) :
    ∀ L : List String, L.Nodup →
      (c ∉ L → (L.map f).findIdx? (·.claim == c) = none) ∧
      (c ∈ L → ∃ k, (L.map f).findIdx? (·.claim == c) = some k ∧ (L.map f).getD k default = f c ∧
        (L.map f).set k v = L.map (fun d => if d = c then v else f d))
  | [], _ => ⟨fun _ => rfl, fun h => absurd h List.not_mem_nil⟩
  | d :: L, hnd => by
    obtain ⟨hdL, hL⟩ := List.nodup_cons.1 hnd
    obtain ⟨ih1, ih2⟩ := find_claim f hf c v L hL
    simp only [List.map_cons, List.findIdx?_cons, hf]
    by_cases hdc : d = c
    · subst hdc
      refine ⟨fun h => absurd List.mem_cons_self h, fun _ => ⟨0, by simp, rfl, ?_⟩⟩
      simp only [List.set_cons_zero, ↓reduceIte, List.cons.injEq, true_and]
      refine List.map_congr_left fun x hx => ?_
      have : x ≠ d := fun h => hdL (h ▸ hx)
      simp [this]
    · have hb : (d == c) = false := by simpa using hdc
      simp only [hb, Bool.false_eq_true, ↓reduceIte]
      refine ⟨fun h => by rw [ih1 (fun h' => h (List.mem_cons_of_mem _ h'))]; rfl, fun h => ?_⟩
      obtain ⟨k, hk, hg, hs⟩ := ih2 ((List.mem_cons.1 h).resolve_left (Ne.symm hdc))
      refine ⟨k + 1, by rw [hk]; rfl, by simpa using hg, ?_⟩
      simp only [List.set_cons_succ, hs, hdc, ↓reduceIte]

theorem headD_append_of_ne {α : Type} [Inhabited α] {l : List α} (x : α) (h : l ≠ []) :
    (l ++ [x]).headD default = l.headD default := by
  cases l with
  | nil => exact absurd rfl h
  | cons a l => rfl

/-- A pass of the copy's agent loop takes the agents of `P` to the agents of `P` and one more prompted step. -/
theorem addAgent_agentsOf (P : List (String × LineStep)) (x : String × LineStep) :
    addAgent (agentsOf P) x = agentsOf (P ++ [x]) := by
  obtain ⟨c, step⟩ := x
  have hnd := nodup_distinct (P.map (·.1))
  have hfilt : ∀ d, d ≠ c → (P ++ [(c, step)]).filter (·.1 == d) = P.filter (·.1 == d) := by
    intro d hd
    have : (c == d) = false := by simpa using Ne.symm hd
    simp [List.filter_append, this]
  have hsame : ∀ d, d ≠ c → claimAgent (P ++ [(c, step)]) d = claimAgent P d := by
    intro d hd
    unfold claimAgent
    rw [hfilt d hd]
  have hc_filt : (P ++ [(c, step)]).filter (·.1 == c) = P.filter (·.1 == c) ++ [(c, step)] := by
    simp [List.filter_append]
  unfold agentsOf
  rw [List.map_append, List.map_singleton, distinct_append_single]
  unfold keepNew
  by_cases hc : c ∈ distinct (P.map (·.1))
  · have hne : P.filter (·.1 == c) ≠ [] := by
      obtain ⟨y, hy, hyc⟩ := List.mem_map.1 ((mem_distinct c _).1 hc)
      exact List.ne_nil_of_mem (List.mem_filter.2 ⟨hy, by simpa using hyc⟩)
    obtain ⟨k, hk, hg, hs⟩ := (find_claim (claimAgent P) (fun _ => rfl) c
      { claim := (claimAgent P c).claim, role := (claimAgent P c).role,
        types := (claimAgent P c).types ++ [step.type] } _ hnd).2 hc
    simp only [hc, ↓reduceIte]
    unfold addAgent
    simp only [hk, hg]
    by_cases ht : (claimAgent P c).types.contains step.type = true
    · simp only [ht, Bool.not_true, Bool.false_eq_true, ↓reduceIte]
      refine List.map_congr_left fun d _ => ?_
      by_cases hdc : d = c
      · subst hdc
        unfold claimAgent
        rw [hc_filt, headD_append_of_ne _ hne, List.map_append, List.map_singleton, distinct_append_single]
        unfold keepNew
        have : step.type ∈ distinct ((P.filter (·.1 == d)).map (·.2.type)) := by
          simpa [claimAgent] using ht
        simp [this]
      · exact (hsame d hdc).symm
    · simp only [ht, Bool.not_false, ↓reduceIte, hs]
      refine List.map_congr_left fun d _ => ?_
      by_cases hdc : d = c
      · subst hdc
        simp only [↓reduceIte]
        unfold claimAgent
        rw [hc_filt, headD_append_of_ne _ hne, List.map_append, List.map_singleton, distinct_append_single]
        unfold keepNew
        have : step.type ∉ distinct ((P.filter (·.1 == d)).map (·.2.type)) := by
          simpa [claimAgent] using ht
        simp [this, claimAgent]
      · simp only [hdc, ↓reduceIte]
        exact (hsame d hdc).symm
  · have hnone := (find_claim (claimAgent P) (fun _ => rfl) c default _ hnd).1 hc
    simp only [hc, ↓reduceIte, List.map_append, List.map_singleton]
    unfold addAgent
    simp only [hnone]
    have hP : P.filter (·.1 == c) = [] := by
      refine List.filter_eq_nil_iff.2 fun y hy hyc => hc ((mem_distinct c _).2 (List.mem_map.2 ⟨y, hy, ?_⟩))
      simpa using hyc
    congr 1
    · refine List.map_congr_left fun d hd => (hsame d fun h => hc (h ▸ hd)).symm
    · unfold claimAgent
      rw [hc_filt, hP]
      rfl

theorem foldl_addAgent : ∀ (P Q : List (String × LineStep)), P.foldl addAgent (agentsOf Q) = agentsOf (Q ++ P)
  | [], Q => by simp
  | x :: P, Q => by
    rw [List.foldl_cons, addAgent_agentsOf, foldl_addAgent P (Q ++ [x])]
    simp

theorem promptedFrom_cons (s : State) (T : Task) (j : Nat) (step : LineStep) (rest : List LineStep) :
    promptedFrom s T j (step :: rest) = promptedFrom s T j [step] ++ promptedFrom s T (j + 1) rest := by
  simp only [promptedFrom]
  split <;> simp

/-- The copy's loop over `T`'s line, from step `j` on, where each pass adds the step's agent as `addAgent` does. -/
theorem capLoop (s : State) (T : Task) (F : LineStep → List CapAgent × Int64 → Id (ForInStep (List CapAgent × Int64)))
    (hF : ∀ j acc, j < T.line.length → F (T.line.getD j default) (acc, Int64.ofNat (j + 1)) =
      pure (.yield ((promptedFrom s T j [T.line.getD j default]).foldl addAgent acc, Int64.ofNat (j + 1) + 1))) :
    ∀ k j acc, T.line.length = j + k →
      (Id.run (forIn (T.line.drop j) (acc, Int64.ofNat (j + 1)) F)).1 =
        (promptedFrom s T j (T.line.drop j)).foldl addAgent acc
  | 0, j, acc, h => by
    rw [List.drop_of_length_le (by omega)]
    rfl
  | k + 1, j, acc, h => by
    have hj : j < T.line.length := by omega
    have hd : T.line.drop j = T.line.getD j default :: T.line.drop (j + 1) := by
      rw [List.drop_eq_getElem_cons hj]
      simp [List.getD_eq_getElem?_getD, hj]
    rw [hd, List.forIn_cons, hF j acc hj]
    show (Id.run (forIn (T.line.drop (j + 1))
      ((promptedFrom s T j [T.line.getD j default]).foldl addAgent acc, Int64.ofNat (j + 1) + 1) F)).1 = _
    rw [ofNat_succ, capLoop s T F hF k (j + 1) _ (by omega), ← List.foldl_append, ← promptedFrom_cons]

/-- The copy's `capAgents` names the agents doc.go's words give, for a line of fewer than `2 ^ 62` steps (so
each step has its place). -/
theorem capAgents_doc (s : State) (T : Task) (hN : T.line.length < 2 ^ 62) : capAgents s T = docCapAgents s T := by
  have key : ∀ F, (∀ j acc, j < T.line.length → F (T.line.getD j default) (acc, Int64.ofNat (j + 1)) =
      pure (.yield ((promptedFrom s T j [T.line.getD j default]).foldl addAgent acc, Int64.ofNat (j + 1) + 1))) →
      (Id.run (forIn T.line (([] : List CapAgent), (1 : Int64)) F)).1 = docCapAgents s T := by
    intro F hF
    have h := capLoop s T F hF T.line.length 0 [] (by omega)
    simp only [List.drop_zero, Nat.zero_add] at h
    have h1 : Int64.ofNat 1 = 1 := rfl
    rw [h1] at h
    rw [h]
    have := foldl_addAgent (promptedFrom s T 0 T.line) []
    rw [List.nil_append] at this
    exact this
  unfold capAgents
  refine key _ ?_
  intro j acc hj
  have hst := stepAt_place T hj (by omega)
  have hsp : isStepPlace T (Int64.ofNat (j + 1)) =
      ((T.line.getD j default).phase != Retro && (T.line.getD j default).phase != Merging) := by
    unfold isStepPlace
    rw [hst]
    simp
  generalize T.line.getD j default = step at hsp ⊢
  dsimp only
  rw [hsp]
  by_cases hp : Prompted step
  · have hrhs : promptedFrom s T j [step] =
        if promptClaim s T (Int64.ofNat (j + 1)) step ≠ "" then [(promptClaim s T (Int64.ofNat (j + 1)) step, step)]
        else [] := by
      simp [promptedFrom, hp]
    obtain ⟨h1, h2, h3, h4⟩ := hp
    have hc : (!(step.phase != Retro && step.phase != Merging) || !capPromptTypes.contains step.type || step.owner) =
        false := by
      simp only [capPromptTypes, TypePlanning, TypeImplementation, TypeTesting, TypeReview, List.contains_cons,
        List.contains_nil, Bool.or_false, h4]
      unfold CapType at h3
      rcases h3 with h3 | h3 | h3 | h3 <;> simp [h1, h2, h3]
    simp only [hc, Bool.false_eq_true, ↓reduceIte]
    rw [runsLoop T.id (Int64.ofNat (j + 1)) _ (fun _ _ _ => rfl), hrhs]
    unfold promptClaim
    simp only [pure_bind]
    cases highestRun T.id (Int64.ofNat (j + 1)) s.runs
    case' none =>
      simp only [keptRun, Bool.false_eq_true, ↓reduceIte]
      generalize step.claim = c
    case' some r =>
      simp only [keptRun, Bool.false_eq_true, false_and, ↓reduceIte]
      generalize r.claim = c
    all_goals
      by_cases hce : c = ""
      · subst hce
        simp
      · have hb : (c == "") = false := by simpa using hce
        simp only [hb, Bool.false_eq_true, ↓reduceIte, ne_eq, hce, not_false_eq_true, List.foldl_cons,
          List.foldl_nil]
        rw [indexLoop c _ (fun _ _ _ => rfl)]
        simp only [pure_bind, Nat.add_zero, Option.map_id']
        unfold addAgent
        cases List.findIdx? (fun x => x.claim == c) acc with
        | none => rfl
        | some k =>
          dsimp only
          by_cases hx : (!(acc.getD k default).types.contains step.type) = true
          · simp only [hx, ↓reduceIte]
          · simp only [hx, Bool.false_eq_true, ↓reduceIte]
  · have hc : (!(step.phase != Retro && step.phase != Merging) || !capPromptTypes.contains step.type || step.owner) =
        true := by
      by_cases e1 : step.phase = Retro
      · simp [e1]
      by_cases e2 : step.phase = Merging
      · simp [e2]
      by_cases e4 : step.owner = true
      · simp [e4]
      have e3 : ¬ CapType step.type := fun h => hp ⟨e1, e2, h, by simpa using e4⟩
      unfold CapType at e3
      simp only [not_or] at e3
      simp [e1, e2, e4, capPromptTypes, TypePlanning, TypeImplementation, TypeTesting, TypeReview, e3.1, e3.2.1,
        e3.2.2.1, e3.2.2.2]
    have hrhs : promptedFrom s T j [step] = [] := by simp [promptedFrom, hp]
    simp only [hc, ↓reduceIte, hrhs, List.foldl_nil]

/-- info: 'Workflow.Rows.capAgents_doc' depends on axioms: [propext, Classical.choice, Quot.sound] -/
#guard_msgs in #print axioms capAgents_doc

/-! ## The agents, read back -/

theorem mem_promptedFrom (s : State) (T : Task) : ∀ (l : List LineStep) (j : Nat) (x : String × LineStep),
    x ∈ promptedFrom s T j l ↔ ∃ i, i < l.length ∧ Prompted (l.getD i default) ∧
      promptClaim s T (Int64.ofNat (j + i + 1)) (l.getD i default) ≠ "" ∧
      x = (promptClaim s T (Int64.ofNat (j + i + 1)) (l.getD i default), l.getD i default)
  | [], j, x => by simp [promptedFrom]
  | step :: rest, j, x => by
    rw [promptedFrom_cons, List.mem_append, mem_promptedFrom s T rest (j + 1) x]
    constructor
    · rintro (h | ⟨i, hi, h1, h2, h3⟩)
      · simp only [promptedFrom] at h
        split at h
        · rename_i hc
          simp only [List.mem_singleton] at h
          exact ⟨0, by simp, by simpa using hc.1, by simpa using hc.2, by simpa using h⟩
        · simp at h
      · refine ⟨i + 1, by simpa using hi, ?_⟩
        rw [List.getD_cons_succ, show j + (i + 1) + 1 = j + 1 + i + 1 by omega]
        exact ⟨h1, h2, h3⟩
    · rintro ⟨i, hi, h1, h2, h3⟩
      cases i with
      | zero =>
        left
        simp only [List.getD_cons_zero, Nat.add_zero] at h1 h2 h3
        simpa only [promptedFrom, h1, ne_eq, h2, not_false_eq_true, and_self, ↓reduceIte, List.mem_singleton]
          using h3
      | succ i =>
        right
        refine ⟨i, by simpa using hi, ?_⟩
        rw [List.getD_cons_succ] at h1 h2 h3
        rw [show j + 1 + i + 1 = j + (i + 1) + 1 by omega]
        exact ⟨h1, h2, h3⟩

/-- doc.go: each agent the cap prompts is of the claim of a prompted step of `T`, a claim that is not empty. -/
theorem docCapAgents_claim (s : State) (T : Task) : ∀ a ∈ docCapAgents s T, a.claim ≠ "" ∧
    ∃ j, j < T.line.length ∧ Prompted (T.line.getD j default) ∧
      promptClaim s T (Int64.ofNat (j + 1)) (T.line.getD j default) = a.claim := by
  intro a ha
  obtain ⟨c, hc, rfl⟩ := List.mem_map.1 ha
  obtain ⟨x, hx, rfl⟩ := List.mem_map.1 ((mem_distinct _ _).1 hc)
  obtain ⟨i, hi, h1, h2, rfl⟩ := (mem_promptedFrom s T T.line 0 x).1 hx
  simp only [Nat.zero_add] at h2 ⊢
  exact ⟨h2, i, hi, h1, rfl⟩

/-- info: 'Workflow.Rows.docCapAgents_claim' depends on axioms: [propext, Quot.sound] -/
#guard_msgs in #print axioms docCapAgents_claim

/-- doc.go: one agent per claim. -/
theorem docCapAgents_nodup (s : State) (T : Task) : ((docCapAgents s T).map (·.claim)).Nodup := by
  unfold docCapAgents agentsOf
  rw [List.map_map]
  exact (show (fun a : CapAgent => a.claim) ∘ claimAgent (promptedFrom s T 0 T.line) = id from rfl) ▸
    (List.map_id _).symm ▸ nodup_distinct _

/-- info: 'Workflow.Rows.docCapAgents_nodup' depends on axioms: [propext, Quot.sound] -/
#guard_msgs in #print axioms docCapAgents_nodup

/-- doc.go: each prompted step of `T` whose claim is not empty prompts the agent of its claim, which holds the
step's type. -/
theorem docCapAgents_complete (s : State) (T : Task) (j : Nat) (hj : j < T.line.length)
    (hp : Prompted (T.line.getD j default))
    (hc : promptClaim s T (Int64.ofNat (j + 1)) (T.line.getD j default) ≠ "") :
    ∃ a ∈ docCapAgents s T, a.claim = promptClaim s T (Int64.ofNat (j + 1)) (T.line.getD j default) ∧
      (T.line.getD j default).type ∈ a.types := by
  have hx := (mem_promptedFrom s T T.line 0
    (promptClaim s T (Int64.ofNat (j + 1)) (T.line.getD j default), T.line.getD j default)).2
    ⟨j, hj, hp, by rw [Nat.zero_add]; exact hc, by rw [Nat.zero_add]⟩
  refine ⟨_, List.mem_map.2 ⟨_, (mem_distinct _ _).2 (List.mem_map.2 ⟨_, hx, rfl⟩), rfl⟩, rfl, ?_⟩
  show _ ∈ distinct _
  rw [mem_distinct]
  exact List.mem_map.2 ⟨_, List.mem_filter.2 ⟨hx, by simp⟩, rfl⟩

/-- info: 'Workflow.Rows.docCapAgents_complete' depends on axioms: [propext, Classical.choice, Quot.sound] -/
#guard_msgs in #print axioms docCapAgents_complete

end Workflow.Rows
