import Cores.Workflow.Rows.ReturnRule
import Cores.Workflow.Rows.StartsExact
import Cores.Workflow.Rows.CapTells

/-!
# Row 5, whole: the return's start exactly, and the cap's tells exactly

The re-check of `ReturnRule` (`Faults/ReviewReturnSol.lean`, `Faults/ReviewReturnRecipientsSol.lean`) built
step functions that meet it while owing a start at the wrong place, role, claim or entry, owing it twice,
changing the cap's roles or text, or telling one more agent. `ReturnWhole` adds to `ReturnRule`:

- the return owes exactly one start of the task and none of any other task;
- that start carries every field the rule names (`specOf`: place, role, claim and phase of the destination's
  step, moved back, the carried report, the move's reason, an `owe_task`'s next entry of the role);
- each `owe_task` or `await_agent` is followed at once by the `open` of its obligation (`OpensAfter`);
- the effects of the cap's kinds it adds are exactly the cap's tells the rule names (`capTells`): where the
  round is counted at the cap, each of them and no other; otherwise none.

`return_whole` proves it of the copy's `returnWork`.
-/

namespace Workflow.Rows.ReturnRule

open Workflow Workflow.Rows Workflow.Rows.FailedFix Workflow.Rows.HeadFailed

set_option linter.unusedSimpArgs false

/-- The round the return counts reaches the cap: the rule counts it, no merge-forward is open for the head,
and the rounds counted less the conflict rounds reach a positive cap. -/
def CapDue (st : Stepping) (T : Task) (rt : Int64) (round : Bool) : Prop :=
  Counts T rt round ∧ openMergeForHead st.s.pullRequest = false ∧
    (st.s.roundCap > 0 && T.rounds + 1 - T.conflictRounds >= st.s.roundCap) = true

/-- What `ReturnRule` leaves free of the start and of the cap's tells. -/
def ReturnExact (rw : ReturnFn) : Prop :=
  ∀ (st : Stepping) (ti : Nat) (rt : Int64) (c : Handoff) (reason : String) (round : Bool) (ended : Notice)
    (worked : StepRecord),
    ti < st.s.tasks.length → (taskIndex st.s.tasks (st.s.tasks.getD ti default).id).1 = ti →
    implements (st.s.tasks.getD ti default) = true →
    (stepAt (st.s.tasks.getD ti default) (st.s.tasks.getD ti default).«at»).2 = true →
    (st.s.tasks.getD ti default).line.length < 2 ^ 62 → ImplementsAtSteps (st.s.tasks.getD ti default) →
    Working (st.s.tasks.getD ti default) (st.s.tasks.getD ti default).«at» →
    (0 < rt → Working (st.s.tasks.getD ti default) rt) →
    let T := st.s.tasks.getD ti default
    let out := rw st ti rt c reason round ended worked
    let d := (out.s.tasks.getD ti default).«at»
    (∀ i, starts i out = starts i st + one T.id i) ∧
    count (wrongStart (specOf st.s { T with «at» := d } c reason)) out =
      count (wrongStart (specOf st.s { T with «at» := d } c reason)) st ∧
    (OpensAfter st.effects → OpensAfter out.effects) ∧
    ((ended.kind == NoticePullRequestBlocked) = false →
      (CapDue st T rt round →
        count isCap out = count isCap st + (capTells st.s { T with wait := "", «at» := d, pass := T.pass + 1 } T.«at»).length ∧
        ∀ e ∈ capTells st.s { T with wait := "", «at» := d, pass := T.pass + 1 } T.«at», ∃ i, { e with id := i } ∈ out.effects) ∧
      (¬ CapDue st T rt round → count isCap out = count isCap st))

/-- Row 5 and R7, whole. -/
def ReturnWhole (rw : ReturnFn) : Prop := ReturnRule rw ∧ ReturnExact rw

/-! ## The tells' loop -/

theorem count_tellsLoop (p : Effect → Bool) (hp : ∀ (e : Effect) (i : Core.EffectID), p { e with id := i } = p e) :
    ∀ (tells : List Effect) (x : Stepping), count p (tellsLoop tells x) = count p x + tells.countP p
  | [], x => by simp [tellsLoop, Id.run]; rfl
  | e :: rest, x => by
    rw [tellsLoop_cons, count_tellsLoop p hp rest, count_emit, hp]
    simp only [List.countP_cons]
    split <;> omega

theorem opensAfter_tellsLoop (tells : List Effect) (hq : Quiet tells) :
    ∀ (x : Stepping), OpensAfter x.effects → OpensAfter (tellsLoop tells x).effects := by
  induction tells with
  | nil => intro x h; exact h
  | cons e rest ih =>
    intro x h
    rw [tellsLoop_cons]
    refine ih (fun f hf => hq f (List.mem_cons_of_mem _ hf)) _ (opensAfter_emit _ _ ?_ h)
    rcases hq e List.mem_cons_self with h1 | h1 | h1 <;>
      simp [h1, EffectPost, EffectNotice, EffectTell, EffectOweTask, EffectAwaitAgent]

theorem isStart_id (i : String) (e : Effect) (k : Core.EffectID) : isStart i { e with id := k } = isStart i e := rfl

theorem wrongStart_id (sp : StartSpec) (e : Effect) (k : Core.EffectID) :
    wrongStart sp { e with id := k } = wrongStart sp e := rfl

theorem isCap_id (e : Effect) (k : Core.EffectID) : isCap { e with id := k } = isCap e := rfl

theorem quiet_wrong (sp : StartSpec) {e : Effect}
    (h : e.kind = EffectPost ∨ e.kind = EffectNotice ∨ e.kind = EffectTell) : wrongStart sp e = false := by
  simp [wrongStart, quiet_start sp.task h]

theorem opensAfter_markFresh (st : Stepping) (owed : Nat) (id : String) (h : OpensAfter st.effects) :
    OpensAfter (markFresh st owed id).effects := by
  obtain ⟨ws, cw, hm⟩ := markFresh_eq st owed id
  rw [hm]
  exact opensAfter_oweFreshFrom _ _ _ h

/-- What a return writes after its entry keeps every owed start followed at once by its obligation. -/
theorem opensAfter_rerunTail (E : Stepping) (owed : Nat) (id : String) (t : Task) (again : Bool)
    (tells : List Effect) (hq : Quiet tells) (h : OpensAfter E.effects) :
    OpensAfter (rerunTail E owed id t again tells).effects := by
  have hQ : Quiet (tells ++ (rerunTells E.s t again).2) := fun e he => by
    rcases List.mem_append.mp he with he | he
    · exact hq e he
    · exact rerunTells_quiet E.s t again e he
  unfold rerunTail
  refine opensAfter_tellsLoop _ hQ _ ?_
  split
  · exact opensAfter_markFresh E owed id h
  · exact h

/-! ## The theorem -/

theorem return_exact : ReturnExact returnWork := by
  intro st ti rt c reason round ended worked hti hfirst himp hok hN hsteps hw hwrt
  simp only []
  generalize hTdef : st.s.tasks.getD ti default = T at himp hok hN hsteps hw hwrt hfirst
  obtain ⟨hspec, hne, -, -, -⟩ := returnPlace_spec T rt hok hN
  have heq := returnWork_eq st ti rt c reason round ended worked (by rw [hTdef]; exact defectOf_implements rt himp)
    (returnAttested_implements c round (by rw [hTdef]; exact himp)) (by rw [hTdef]; exact hne)
  rw [hTdef] at heq
  let P := returnPlace T rt
  let T2 : Task := { T with wait := "", «at» := P.1, pass := T.pass + 1,
                            reruns := if (P.1 == T.«at») = true then T.reruns + 1 else 0 }
  let ct := if (round || P.2) = true then countRound st.s T2 st.s.pullRequest T.«at» else (T2, [])
  let w : StepRecord := { worked with result := ResultFailed, returnedTo := P.1 }
  let st1 : Stepping := { st with s.tasks := putTask st.s.tasks ti ct.1 }
  let E := enter st1 ct.1 true c reason ended
  let R := rerunTells E.s ct.1 (P.1 == T.«at»)
  let M := if R.1 = true then markFresh E st.effects.length ct.1.id else E
  let L := rerunTail E st.effects.length ct.1.id ct.1 (P.1 == T.«at») ct.2
  have hL : L = tellsLoop (ct.2 ++ R.2) M := rfl
  let endE : Effect := { (default : Effect) with kind := EffectEndStep, step := w }
  have hout : returnWork st ti rt c reason round ended worked = (emit L endE).2 := heq
  rw [hout]
  have hct : ct.1.id = T.id ∧ ct.1.«at» = P.1 ∧ ct.1.line = T.line ∧ Quiet ct.2 := by
    by_cases hc : (round || P.2) = true
    · have hk := countRound_key st.s T2 st.s.pullRequest T.«at»
      have hct : ct = countRound st.s T2 st.s.pullRequest T.«at» := by simp only [ct, hc, ↓reduceIte]
      rw [hct]
      exact ⟨hk.1, hk.2.1, hk.2.2.2.2, countRound_tells st.s T2 st.s.pullRequest T.«at»⟩
    · have hct : ct = (T2, []) := by simp only [ct, hc, Bool.false_eq_true, ↓reduceIte]
      rw [hct]
      exact ⟨rfl, rfl, rfl, fun e he => by cases he⟩
  obtain ⟨hcid, hcat, hcline, hq⟩ := hct
  have hwd : Working T P.1 := working_dest T rt P.1 hsteps hN hw hwrt hspec
  have hs : stepAt ct.1 ct.1.«at» = stepAt T P.1 := by
    rw [hcat, stepAt_congr hcline]
  -- the task entered is the one written at its index
  have hids : st1.s.tasks.map (·.id) = st.s.tasks.map (·.id) := ids_put (by rw [hcid, hTdef])
  have hidx : (taskIndex st1.s.tasks ct.1.id).1 = ti := by rw [taskIndex_of_ids _ hids, hcid]; exact hfirst
  have hget : st1.s.tasks.getD ti default = ct.1 := by
    show (putTask st.s.tasks ti ct.1).getD ti default = ct.1
    simp [putTask, List.getD_eq_getElem?_getD, hti]
  have hk : key ct.1 = key (st1.s.tasks.getD (taskIndex st1.s.tasks ct.1.id).1 default) := by rw [hidx, hget]
  have ha : (stepAt ct.1 ct.1.«at»).1.phase ≠ Accepting := by rw [hs]; exact hwd.1
  have hr : (stepAt ct.1 ct.1.«at»).1.phase ≠ Retro := by rw [hs]; exact hwd.2.1
  have hm : (stepAt ct.1 ct.1.«at»).1.phase ≠ Merging := by rw [hs]; exact hwd.2.2
  -- the destination the output names
  have hframe := enter_frame st1 ct.1 true c reason ended hk
  rw [hidx] at hframe
  have hLt : L.s.tasks = E.s.tasks := rerunTail_tasks _ _ _ _ _ _
  have hd : ((emit L endE).2.s.tasks.getD ti default).«at» = P.1 := by
    have := hframe.key_eq ti
    rw [hget] at this
    simp only [key, Prod.mk.injEq] at this
    rw [emit_tasks, hLt]
    exact this.2.1.trans hcat
  rw [hd]
  have hspecEq : specOf st.s { T with «at» := P.1 } c reason = specOf st1.s ct.1 c reason := by
    unfold specOf nextEntry
    rw [hcid, hcat, stepAt_congr (show ct.1.line = ({ T with «at» := P.1 } : Task).line from hcline)]

  rw [hspecEq]
  have hendStart : ∀ i, isStart i { endE with id := L.s.lastEffect + 1 } = false := fun i => by
    simp [isStart, endE, EffectEndStep, EffectOweTask, EffectAwaitAgent, EffectAwaitChildren]
  have hendCap : isCap { endE with id := L.s.lastEffect + 1 } = false := by
    simp [isCap, endE, EffectEndStep, EffectPost, EffectTell, EffectNotice]
  refine ⟨fun i => ?_, ?_, fun ho => ?_, fun hn => ?_⟩
  · -- exactly one start of the task, none of another
    have h1 := starts_enter_exact i st1 ct.1 true c reason ended hk ha hr hm
    have h2 := (rerunTail_spec (isStart i) (fun e h => quiet_start i h) (isStart_fresh i) E st.effects.length ct.1.id
      ct.1 (P.1 == T.«at») ct.2 hq).2
    show count (isStart i) (emit L endE).2 = count (isStart i) st + one T.id i
    rw [count_emit, hendStart, ← hcid]
    simp only [Bool.false_eq_true, ↓reduceIte, Nat.add_zero]
    exact h2.trans h1
  · -- the start carries the spec
    have h1 := wrong_enter st1 ct.1 c reason ended hk ha hr hm
    have h2 := (rerunTail_spec (wrongStart (specOf st1.s ct.1 c reason)) (fun e h => quiet_wrong _ h) (fun _ => rfl) E
      st.effects.length ct.1.id ct.1 (P.1 == T.«at») ct.2 hq).2
    rw [count_emit]
    have hw' : wrongStart (specOf st1.s ct.1 c reason) { endE with id := L.s.lastEffect + 1 } = false := by
      simp [wrongStart, hendStart]
    rw [hw']
    simp only [Bool.false_eq_true, ↓reduceIte, Nat.add_zero]
    exact h2.trans h1
  · -- obligations follow their starts
    refine opensAfter_emit _ _ (by simp [endE, EffectEndStep, EffectOweTask, EffectAwaitAgent])
      (opensAfter_rerunTail E _ _ _ _ ct.2 hq (opensAfter_enter st1 ct.1 true c reason ended ho))
  · -- the cap's tells, exactly
    have hE := cap_enter ended hn st1 ct.1 true c reason
    have hLc := count_tellsLoop isCap isCap_id (ct.2 ++ R.2) M
    have hMc : count isCap M = count isCap E := by
      show count isCap (if R.1 = true then markFresh E st.effects.length ct.1.id else E) = count isCap E
      split
      · exact count_markFresh isCap (fun _ => rfl) E _ _
      · rfl
    have hRc : R.2.countP isCap = 0 := List.countP_eq_zero.mpr fun e he => by
      rw [rerunTells_cap E.s ct.1 (P.1 == T.«at») e he]; decide
    have hcount : count isCap (emit L endE).2 = count isCap st + ct.2.countP isCap := by
      rw [count_emit, hendCap]
      simp only [Bool.false_eq_true, ↓reduceIte, Nat.add_zero]
      rw [hL, hLc, hMc, hE, List.countP_append, hRc, Nat.add_zero]
      rfl
    have hcounts := counts_iff T rt round hok hN
    refine ⟨fun ⟨hC, hmg, hcap⟩ => ?_, fun hnd => ?_⟩
    · have hc : (round || P.2) = true := hcounts.mp hC
      have hct' : ct = countRound st.s T2 st.s.pullRequest T.«at» := by simp only [ct, hc, ↓reduceIte]
      have htells : ct.2 = capTells st.s T2 T.«at» := by
        rw [hct']; exact countRound_tells_exact st.s T2 st.s.pullRequest T.«at» hmg hcap
      have hT2 : capTells st.s T2 T.«at» = capTells st.s { T with wait := "", «at» := P.1, pass := T.pass + 1 } T.«at» :=
        capTells_reruns st.s { T with wait := "", «at» := P.1, pass := T.pass + 1 } T.«at» _
      rw [hT2] at htells
      refine ⟨?_, fun e he => ?_⟩
      · rw [hcount, htells, List.countP_eq_length.mpr (capTells_cap _ _ _)]
      · rw [← htells] at he
        obtain ⟨i, hi⟩ := (tells_loop_mem (ct.2 ++ R.2) M).2 e (List.mem_append_left _ he)
        exact ⟨i, mem_emit_of_mem _ (hL ▸ hi)⟩
    · have hnil : ct.2 = [] := by
        by_cases hc : (round || P.2) = true
        · have hct' : ct = countRound st.s T2 st.s.pullRequest T.«at» := by simp only [ct, hc, ↓reduceIte]
          rw [hct']
          apply countRound_tells_none
          by_cases hmg : openMergeForHead st.s.pullRequest = true
          · exact Or.inl hmg
          · right
            cases hcap : (st.s.roundCap > 0 && T2.rounds + 1 - T2.conflictRounds >= st.s.roundCap)
            · rfl
            · exact absurd ⟨hcounts.mpr hc, by simpa using hmg, hcap⟩ hnd
        · have hct' : ct = (T2, []) := by simp only [ct, hc, Bool.false_eq_true, ↓reduceIte]
          rw [hct']
      rw [hcount, hnil]
      rfl

theorem return_whole : ReturnWhole returnWork := ⟨return_rule, return_exact⟩

/-- info: 'Workflow.Rows.ReturnRule.return_whole' depends on axioms: [propext, Classical.choice, Quot.sound] -/
#guard_msgs in #print axioms return_whole

end Workflow.Rows.ReturnRule
