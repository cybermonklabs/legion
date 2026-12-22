import Cores.Workflow.Rows.ReturnWhole
import Cores.Workflow.Rows.Fixtures

/-!
# The re-check's mutants of row 5 that meet `ReturnRule`

The re-check of row 5 built step functions that meet `ReturnRule` while getting the start wrong: `wrongReturnStarts`
owes the start at another place, role, claim and entry, its open dropped; `duplicateReturnStarts` owes every start
twice. `Faults/ReviewReturnRefused.lean` refuses each by `ReturnWhole`. `fixing` is the fixture they run on: task `b`
of `LEG-7` at its fixer's step 2, after its coder's step 1, both of the type implementation, before its implementer.
-/

namespace Workflow.Faults.ReviewReturnSol

open Workflow Workflow.Rows Workflow.Rows.Fixtures Workflow.Rows.ReturnRule

/-- The coder's passed row of step 1 of task `b`. -/
def coded : Row :=
  { (default : Row) with
    task := "b", place := 1, role := "coder", claim := "LEG-7/coder", commit := "h1", verdict := VerdictPass,
    summary := "coded", completed := 100 }

/-- Task `b` at its fixer's step 2, the coder's step 1 passed. -/
def fixing : Stepping :=
  { s := { issue [task "b" [coder, fixer, implementer] 2] [run "b" 1 "coder" 1, run "b" 2 "fixer" 1] with
            rows := [coded] },
    effects := [], «at» := 200 }

/-- Mutate only the own-return suffix. Listed-input effects and the held branch are real. -/
def withOwnAdded (f : Stepping → Task → List Effect → List Effect) : ReturnFn :=
  fun st ti rt c reason ended worked =>
    let pre := returnAttested st ti c
    let out := returnWork st ti rt c reason ended worked
    if pre.1 then out else
      { out with effects := pre.2.effects ++ f pre.2 (pre.2.s.tasks.getD ti default)
        (out.effects.drop pre.2.effects.length) }

theorem withOwnAdded_meets_rule (f : List Effect → List Effect)
    (hCount : ∀ id l, l.countP (isStart id) ≤ (f l).countP (isStart id))
    (hEnds : ∀ l d, EndsFailed l d → EndsFailed (f l) d)
    (hNotice : ∀ l e, e ∈ l → ∃ e' ∈ f l, e'.kind = e.kind ∧ e'.notice = e.notice) :
    ReturnRule (withOwnAdded fun _ _ => f) := by
  intro st ti rt c reason ended worked hti hfirst himp hok hN hsteps hw hwrt
  have hR := return_rule st ti rt c reason ended worked hti hfirst himp hok hN hsteps hw hwrt
  have hX := return_exact st ti rt c reason ended worked hti hfirst himp hok hN hsteps hw hwrt
  simp only [withOwnAdded]
  dsimp only at hR hX ⊢
  by_cases held : (returnAttested st ti c).1 = true
  · simpa only [held, ↓reduceIte] using hR
  simp only [held, ↓reduceIte] at hR hX ⊢
  let pre := (returnAttested st ti c).2
  generalize hOut : returnWork st ti rt c reason ended worked = out at hR hX ⊢
  obtain ⟨hDest, hPass, hStart, hOther, ⟨e, hLast, hKind, hResult, hPlace⟩, hTold⟩ := hR
  obtain ⟨m, hsuffix⟩ := hX.2.2.1
  have he : out.effects = pre.effects ++ m := hsuffix.symm
  have hDrop : out.effects.drop pre.effects.length = m := by rw [he, List.drop_left]
  rw [hDrop]
  have hn : m ≠ [] := by
    intro hNil
    simp only [starts, count, he, hNil, List.append_nil] at hStart
    exact (Nat.lt_irrefl _) hStart
  have hEndsOrig : EndsFailed m (out.s.tasks.getD ti default).«at» := by
    rw [he, List.getLast?_append] at hLast
    cases hM : m.getLast? with
    | none => exact (hn (List.getLast?_eq_none_iff.mp hM)).elim
    | some last =>
      rw [hM] at hLast
      change some last = some e at hLast
      exact ⟨e, (Option.some.inj hLast) ▸ hM, hKind, hResult, hPlace⟩
  refine ⟨hDest, hPass, ?_, hOther, ?_, ?_⟩
  · have hs := hCount (pre.s.tasks.getD ti default).id m
    simp only [starts, count, he, List.countP_append] at hStart ⊢
    omega
  · obtain ⟨q, hq, hk, hr, hp⟩ := hEnds m _ hEndsOrig
    exact ⟨q, by simp [List.getLast?_append, hq], hk, hr, hp⟩
  · intro hk
    obtain ⟨q, hq, hKind, hNoticeq⟩ := hTold hk
    rw [he] at hq
    rcases List.mem_append.mp hq with hq | hq
    · exact ⟨q, List.mem_append_left _ hq, hKind, hNoticeq⟩
    · obtain ⟨q', hq', hKind', hNotice'⟩ := hNotice m q hq
      exact ⟨q', List.mem_append_right _ hq', hKind'.trans hKind, hNotice'.symm ▸ hNoticeq⟩

/-- Keep the kind and the task the rule reads; corrupt the rest of the start and drop its open's payload. -/
def wrongPayload (e : Effect) : Effect :=
  { e with owe := { e.owe with place := 99, role := "wrong-role", claim := "wrong-claim", entry := 99,
                                movedBack := false, failed := default },
           «open» := default }

def wrongReturnStarts : ReturnFn := withOwnAdded fun _ _ l => l.map wrongPayload

theorem wrong_count (id : String) (l : List Effect) :
    (l.map wrongPayload).countP (isStart id) = l.countP (isStart id) := by
  simp only [List.countP_map]; rfl

theorem wrong_ends {l : List Effect} {d : Int64} (h : EndsFailed l d) : EndsFailed (l.map wrongPayload) d := by
  obtain ⟨e, he, hk, hr, hd⟩ := h
  exact ⟨wrongPayload e, by simp only [List.getLast?_map, he, Option.map_some], hk, hr, hd⟩

theorem wrong_starts_satisfy_return_rule : ReturnRule wrongReturnStarts := by
  refine withOwnAdded_meets_rule (·.map wrongPayload) (fun i l => (wrong_count i l).symm.le)
    (fun _ _ => wrong_ends) ?_
  intro l e he
  exact ⟨wrongPayload e, List.mem_map.mpr ⟨e, he, rfl⟩, rfl, rfl⟩

theorem wrong_start_payloads :
    let out := wrongReturnStarts fixing 0 0 default "" default default
    out.effects.any (fun e => isStart "b" e && e.owe.place == 99 && e.owe.role == "wrong-role" &&
      e.owe.entry == 99 && e.owe.claim == "wrong-claim") = true ∧
    out.effects.any (fun e => isStart "b" e && e.owe.place == 1) = false := by
  decide

/-- Every start owed twice, every other effect kept. -/
def duplicateStarts : List Effect → List Effect
  | [] => []
  | e :: es =>
      if isStart e.owe.task e then e :: e :: duplicateStarts es else e :: duplicateStarts es

theorem duplicate_count (id : String) (l : List Effect) :
    (duplicateStarts l).countP (isStart id) = 2 * l.countP (isStart id) := by
  induction l with
  | nil => simp [duplicateStarts]
  | cons e es ih =>
    have hn : isStart e.owe.task e = false → isStart id e = false := by
      simp only [isStart, beq_self_eq_true, Bool.and_true]
      intro h
      rw [h, Bool.false_and]
    by_cases h : isStart e.owe.task e = true
    · simp only [duplicateStarts, h, ↓reduceIte, List.countP_cons, ih]
      split <;> omega
    · have hf : isStart e.owe.task e = false := by simpa using h
      simp only [duplicateStarts, hf, Bool.false_eq_true, ↓reduceIte, List.countP_cons, hn hf, ih]
      omega

theorem duplicate_keeps (l : List Effect) : ∀ e ∈ l, e ∈ duplicateStarts l := by
  induction l with
  | nil => simp
  | cons a l ih =>
    intro e he
    rcases List.mem_cons.mp he with rfl | he
    · simp [duplicateStarts]; split <;> simp
    · have := ih e he
      simp only [duplicateStarts]
      split <;> simp [this]

theorem duplicate_last {l : List Effect} {e : Effect} (hl : l.getLast? = some e) (hk : e.kind = EffectEndStep) :
    (duplicateStarts l).getLast? = some e := by
  induction l with
  | nil => cases hl
  | cons a l ih =>
    by_cases hnil : l = []
    · subst l
      simp only [List.getLast?_singleton, Option.some.injEq] at hl
      subst e
      simp [duplicateStarts, isStart, hk, EffectEndStep, EffectOweTask, EffectAwaitAgent, EffectAwaitChildren]
    · have htail : l.getLast? = some e := by simpa only [List.getLast?_cons_of_ne_nil hnil] using hl
      have hi := ih htail
      have hne : duplicateStarts l ≠ [] := by
        intro hz
        rw [hz] at hi
        cases hi
      rw [duplicateStarts]
      split
      · rw [List.getLast?_cons_cons, List.getLast?_cons_of_ne_nil hne]
        exact hi
      · rw [List.getLast?_cons_of_ne_nil hne]
        exact hi

def duplicateReturnStarts : ReturnFn := withOwnAdded fun _ _ => duplicateStarts

theorem duplicate_starts_satisfy_return_rule : ReturnRule duplicateReturnStarts := by
  refine withOwnAdded_meets_rule duplicateStarts ?_ ?_ ?_
  · intro i l
    rw [duplicate_count]
    omega
  · intro l d h
    obtain ⟨e, hl, hk, hr, hd⟩ := h
    exact ⟨e, duplicate_last hl hk, hk, hr, hd⟩
  · intro l e he
    exact ⟨e, duplicate_keeps l e he, rfl, rfl⟩

theorem two_return_starts :
    (returnWork fixing 0 0 default "" default default).effects.countP (isStart "b") = 1 ∧
    (duplicateReturnStarts fixing 0 0 default "" default default).effects.countP (isStart "b") = 2 := by
  decide

/--
info: 'Workflow.Faults.ReviewReturnSol.wrong_starts_satisfy_return_rule' depends on axioms: [propext,
 Classical.choice,
 Quot.sound]
-/
#guard_msgs in #print axioms wrong_starts_satisfy_return_rule
/-- info: 'Workflow.Faults.ReviewReturnSol.wrong_start_payloads' depends on axioms: [propext, Classical.choice, Quot.sound] -/
#guard_msgs in #print axioms wrong_start_payloads
/--
info: 'Workflow.Faults.ReviewReturnSol.duplicate_starts_satisfy_return_rule' depends on axioms: [propext,
 Classical.choice,
 Quot.sound]
-/
#guard_msgs in #print axioms duplicate_starts_satisfy_return_rule
/-- info: 'Workflow.Faults.ReviewReturnSol.two_return_starts' depends on axioms: [propext, Classical.choice, Quot.sound] -/
#guard_msgs in #print axioms two_return_starts

end Workflow.Faults.ReviewReturnSol
