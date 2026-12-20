import Cores.Workflow.ProofsSettle
import Cores.Workflow.C5Reach

/-!
# The sign-off pass's re-settle (INFRA-6532 S4)

Go's `settleSignOffs` (`core/workflow/settle.go`, 5d279d34) runs, after its loop and on a plan that attests, the
attestation settle again (`settleAttestationOf`) for each task the loop moved, on the state the loop left. The copy's
`settleSignOffs` (Step.lean) is its loop (`signOffLoop`), the ids of the tasks the loop moved (`signOffMoved`, the same
loop keeping each moved task's id) and that re-settle (`resettleMoved`).

Every proof that a property survives the pass reads it here, once:

- `settleAttestationOf_cases`: one re-settle leaves the stepping, rejoins the task at its index, or moves the task,
  which, as the settled state holds it, runs, waits for its attestation and stands at a step.
- `signOffMoved_nodup`: the ids the loop moved are distinct, where the tasks' ids are.
- `resettleMoved_induct`: a property a rejoin keeps at an index of the list, and a move keeps of the task at its index,
  running and waiting for its attestation at a step, survives the re-settle: the task each re-settle reads is the
  settled one, the one at its index, since each
  earlier re-settle wrote only its own task but for tasks it made done from passed (`SettleFrame.rejoin_frame`,
  `SettleFrame.moveOn_frame`).
- `settleSignOffs_induct`: a property the loop keeps, and the re-settle keeps, survives the pass.
-/

namespace Workflow.SignOffResettle

open SettleFrame

theorem taskIndex_ids {l l' : List Task} (h : l.map (·.id) = l'.map (·.id)) (id : String) :
    taskIndex l id = taskIndex l' id := by
  have e : ∀ m : List Task, m.findIdx? (fun t => t.id == id) = (m.map (·.id)).findIdx? (· == id) := by
    intro m
    rw [List.findIdx?_map]
    rfl
  rw [taskIndex_eq, taskIndex_eq, e l, e l', h]

/-- `SettleFrame.forIn_pos` read through a conclusion `Q`, so that the loop's body is the goal's. -/
theorem forIn_pos_of {α β : Type} [Inhabited α] (l : List α) (init : β) (f : α → β → Id (ForInStep β))
    (P : Nat → β → Prop) (Q : β → Prop) (h0 : P 0 init)
    (hs : ∀ n, n < l.length → ∀ b, P n b →
      ∃ b', f (l.getD n default) b = pure (ForInStep.yield b') ∧ P (n + 1) b')
    (hQ : ∀ b, P l.length b → Q b) : Q (forIn l init f).run :=
  hQ _ (forIn_pos l init f P h0 hs)

theorem getD_range' {s k step n : Nat} (hn : n < (List.range' s k step).length) :
    (List.range' s k step).getD n default = s + step * n := by
  rw [List.getD_eq_getElem?_getD, List.getElem?_eq_getElem hn, Option.getD_some, List.getElem_range']

/-- An entry leaves the entered task waiting as it entered, or for its agent: an entry never waits for an
attestation. -/
theorem entry_wait {B : Stepping} {i : Nat} {T' : Task} {mb : Bool} {c : Handoff} {reason : String}
    {ended : Notice} {suffix : List Effect} {s' : State} {effs : List Effect} (hi : i < B.s.tasks.length)
    (h : Entry B i T' mb c reason ended suffix s' effs) :
    (s'.tasks.getD i default).wait = T'.wait ∨ (s'.tasks.getD i default).wait = WaitAgent := by
  have hout : ∀ {next : State} {last : Core.EffectID} {ra : List AgentOccupant} {pre suf : List Effect} (X : Task),
      EntryOutput next last ra pre suf s' effs → next.tasks = B.s.tasks.set i X →
        (X.wait = T'.wait ∨ X.wait = WaitAgent) →
        ((s'.tasks.getD i default).wait = T'.wait ∨ (s'.tasks.getD i default).wait = WaitAgent) :=
    fun {next _ _ _ _} X ho ht hX => by
      rw [ho.1]
      show ((next.tasks.getD i default).wait = T'.wait ∨ (next.tasks.getD i default).wait = WaitAgent)
      rw [ht, getD_set_self hi]
      exact hX
  unfold Entry at h
  dsimp only at h
  obtain ⟨h1, h2, h3, h4, h5, h6, h7⟩ := h
  cases hh : (retroHoldOf B.s T').2
  · cases hc : childrenHold B T' ended.phase
    · by_cases ha : (stepAt T' T'.«at»).1.phase = Accepting
      · exact hout _ (h3 hh hc ha) rfl (Or.inl rfl)
      · refine by_prop (h4 hh hc ha)
          (fun hb => And.intro (h5 hh hc ha hb) (And.intro (h6 hh hc ha hb) (h7 hh hc ha hb)))
          (fun ho => hout _ ho rfl (by
            first
              | exact Or.inr rfl
              | exact Or.inl (by first | rfl | (split <;> rfl) | (dsimp only; split <;> rfl)))) (fun hr => ?_)
        obtain ⟨i5, i6, i7⟩ := hr
        refine by_bool i5 (fun ht => And.intro (i6 ht) (i7 ht))
          (fun ho => hout _ ho rfl (Or.inl (by first | rfl | (split <;> rfl) | (dsimp only; split <;> rfl))))
          (fun hr => ?_)
        obtain ⟨j6, j7⟩ := hr
        exact by_bool j6 j7
          (fun ho => hout _ ho rfl (Or.inl (by first | rfl | (split <;> rfl) | (dsimp only; split <;> rfl))))
          (fun ho => hout _ ho rfl (Or.inl (by first | rfl | (split <;> rfl) | (dsimp only; split <;> rfl))))
    · exact hout _ (h2 hh hc) rfl (Or.inl rfl)
  · exact hout _ (h1 hh) rfl (Or.inl rfl)

/-- A move the gate holds writes the task's wait and heads alone: it keeps its place. -/
theorem moveOn_held_at {x : Stepping} {j : Nat} {c : Handoff} {n : Notice} {w : StepRecord}
    (hp : (passAttested x j).1 = true) :
    ((moveOn x j c n w).s.tasks.getD j default).«at» = ((passAttested x j).2.s.tasks.getD j default).«at» := by
  unfold moveOn
  dsimp only [Id.run, pure, bind]
  generalize hq : passAttested x j = q at hp
  obtain ⟨held, st1⟩ := q
  dsimp only at hp ⊢
  subst hp
  simp only [↓reduceIte]
  split
  · rw [emit_eq]
  · rfl

/-- A move the gate holds keeps the task's line. -/
theorem moveOn_held_line {x : Stepping} {j : Nat} {c : Handoff} {n : Notice} {w : StepRecord}
    (hp : (passAttested x j).1 = true) :
    ((moveOn x j c n w).s.tasks.getD j default).line = ((passAttested x j).2.s.tasks.getD j default).line := by
  unfold moveOn
  dsimp only [Id.run, pure, bind]
  generalize hq : passAttested x j = q at hp
  obtain ⟨held, st1⟩ := q
  dsimp only at hp ⊢
  subst hp
  simp only [↓reduceIte]
  split
  · rw [emit_eq]
  · rfl

/-- **A move on leaves a task with no wait waiting for its attestation only where the merge's gate held it**, and then
at the place it stood at, with its line kept: the gate's hold is the one write of `WaitAttestation`, since the entry a
move makes leaves the entered task's wait as it was or waiting for its agent (`entry_wait`). -/
theorem moveOn_wait {x : Stepping} {j : Nat} {c : Handoff} {n : Notice} {w : StepRecord}
    (hj : j < x.s.tasks.length) (hN : (x.s.tasks.map (·.id)).Nodup) (hw0 : (x.s.tasks.getD j default).wait = "")
    (hw : ((moveOn x j c n w).s.tasks.getD j default).wait = WaitAttestation) :
    (passAttested x j).1 = true ∧
      ((moveOn x j c n w).s.tasks.getD j default).«at» = (x.s.tasks.getD j default).«at» ∧
      ((moveOn x j c n w).s.tasks.getD j default).line = (x.s.tasks.getD j default).line := by
  have hF := (passAttested_frame x j).1
  have hlt : j < (passAttested x j).2.s.tasks.length := by rw [hF.1.length]; exact hj
  have hNp : ((passAttested x j).2.s.tasks.map (·.id)).Nodup := by rw [hF.1.2.2.1]; exact hN
  cases hp : (passAttested x j).1
  · exfalso
    have hwp : ((passAttested x j).2.s.tasks.getD j default).wait = "" := by
      rw [(passAttested_through hj hp).2.1]
    revert hw
    unfold moveOn
    dsimp only [Id.run, pure, bind]
    generalize hq : passAttested x j = q at hp hwp hlt hNp hF
    obtain ⟨held, st1⟩ := q
    dsimp only at hp hwp hlt hNp ⊢
    subst hp
    simp only [Bool.false_eq_true, ↓reduceIte]
    generalize hT : st1.s.tasks.getD j default = T at hwp
    have hM := same_mootOwed st1 (fun o => o.task == T.id && o.place == T.«at») Core.NoLongerWanted
    generalize mootOwed st1 (fun o => o.task == T.id && o.place == T.«at») Core.NoLongerWanted = st2 at hM
    have hT2 : st2.s.tasks.getD j default = T := by rw [hM.1, hT]
    have hl2 : j < st2.s.tasks.length := by rw [hM.1]; exact hlt
    have hN2 : (st2.s.tasks.map (·.id)).Nodup := by rw [hM.1]; exact hNp
    split
    · intro hw
      rw [emit_eq] at hw
      dsimp only at hw
      rw [(same_tellEnded _ n).1, (same_forgetRunningAgent _ _).1] at hw
      show False
      rw [show (putTask st2.s.tasks j { T with state := doneState st2.s T }).getD j default =
        { T with state := doneState st2.s T } from by rw [putTask, getD_set_self hl2]] at hw
      rw [show ({ T with state := doneState st2.s T } : Task).wait = T.wait from rfl, hwp] at hw
      exact absurd hw (by decide)
    · intro hw
      rw [emit_eq] at hw
      dsimp only at hw
      show False
      have hidB : (st2.s.tasks.getD j default).id = ({ T with «at» := T.«at» + 1 } : Task).id := by rw [hT2]
      have hti : (taskIndex st2.s.tasks ({ T with «at» := T.«at» + 1 } : Task).id).1 = j := by
        rw [show ({ T with «at» := T.«at» + 1 } : Task).id = (st2.s.tasks.getD j default).id from hidB.symm,
          taskIndex_nodup hN2 hl2]
      obtain ⟨-, -, -, hE⟩ := enters (B := st2) hidB hti hl2 false c "" n
      have hset : ({ st2 with s.tasks := putTask st2.s.tasks j { T with «at» := T.«at» + 1 } } : Stepping) =
          { st2 with s.tasks := st2.s.tasks.set j { T with «at» := T.«at» + 1 } } := rfl
      rw [hset] at hw
      rcases entry_wait hl2 hE with he | he <;> rw [he] at hw
      · rw [show ({ T with «at» := T.«at» + 1 } : Task).wait = T.wait from rfl, hwp] at hw
        exact absurd hw (by decide)
      · exact absurd hw (by decide)
  · refine ⟨rfl, ?_, ?_⟩
    · rw [moveOn_held_at hp, C5Reach.passAttested_at x j hj]
    · rw [moveOn_held_line hp, C5Reach.passAttested_line x j hj]

/-- What one re-settle does: nothing, a rejoin at the task's index, or a move of the task, which, as `settled` holds
it, runs, waits for its attestation and stands at a step. -/
theorem settleAttestationOf_cases (settled : State) (t : Task) (st : Stepping) :
    settleAttestationOf settled t st = st ∨
    settleAttestationOf settled t st = rejoinAttester st (taskIndex st.s.tasks t.id).1 ∨
    t.state = TaskRunning ∧ t.wait = WaitAttestation ∧ (stepAt t t.«at»).2 = true ∧
      ∃ (p : Phase) (c : Handoff) (e : Notice) (w : StepRecord), p = (stepAt t t.«at»).1.phase ∧
        settleAttestationOf settled t st =
          acceptedMove p t st.effects.length (moveOn st (taskIndex st.s.tasks t.id).1 c e w) := by
  unfold settleAttestationOf
  simp only [Id.run_bind, bind, pure]
  repeat' split
  all_goals first
    | exact Or.inl rfl
    | exact Or.inr (Or.inl rfl)
    | (refine Or.inr (Or.inr ⟨?_, ?_, ?_, _, _, _, _, ?_, rfl⟩) <;> simp_all)

/-- The ids the sign-off pass's loop moved are distinct, where the tasks' ids are: each is the id of a task at its own
index of the loop, in task order. -/
theorem signOffMoved_nodup (st : Stepping) (hN : (st.s.tasks.map (·.id)).Nodup) : (signOffMoved st).Nodup := by
  unfold signOffMoved
  dsimp only [Id.run, pure, bind]
  split
  · exact List.nodup_nil
  rw [Std.Legacy.Range.forIn_eq_forIn_range']
  have hr : (List.range' [0:st.s.tasks.length].start [0:st.s.tasks.length].size [0:st.s.tasks.length].step).length = st.s.tasks.length := by
    simp [Std.Legacy.Range.size]
  refine forIn_pos_of (List.range' [0:st.s.tasks.length].start [0:st.s.tasks.length].size [0:st.s.tasks.length].step) ((st, []) : Stepping × List String) _
    (fun n (r : Stepping × List String) =>
      r.1.s.tasks.map (·.id) = st.s.tasks.map (·.id) ∧ r.2.Sublist ((st.s.tasks.map (·.id)).take n))
    (fun r => r.2.Nodup) ⟨rfl, List.nil_sublist _⟩ ?_ ?_
  · 
      intro n hn r ⟨hI, hS⟩
      have hn' : n < st.s.tasks.length := by rw [← hr]; exact hn
      have hel : (List.range' [0:st.s.tasks.length].start [0:st.s.tasks.length].size [0:st.s.tasks.length].step).getD n default = n := by
        rw [getD_range' hn]
        simp
      rw [hel]
      have hlt : n < r.1.s.tasks.length := by rw [length_of_ids hI]; exact hn'
      have hNr : (r.1.s.tasks.map (·.id)).Nodup := by rw [hI]; exact hN
      have hid : (r.1.s.tasks.getD n default).id = (st.s.tasks.map (·.id)).getD n default := by
        rw [getD_id hI n]
        simp [List.getD_eq_getElem?_getD, hn']
      have htake : (st.s.tasks.map (·.id)).take (n + 1) =
          (st.s.tasks.map (·.id)).take n ++ [(st.s.tasks.map (·.id)).getD n default] := by
        rw [List.take_add_one]
        simp [List.getD_eq_getElem?_getD, hn']
      try dsimp only
      split
      · exact ⟨_, rfl, hI, hS.trans (List.take_sublist_take_left (Nat.le_succ n))⟩
      · refine ⟨_, rfl, ?_, ?_⟩
        · rw [acceptedMove_s]
          exact (moveOn_frame r.1 n _ _ _ hlt hNr).1.1.2.2.1.trans hI
        · rw [htake, hid]
          exact hS.append (List.Sublist.refl _)
  · rintro r ⟨-, h2⟩
    rw [hr, List.take_of_length_le (by simp)] at h2
    exact hN.sublist h2

/-- **The re-settle keeps every property a rejoin keeps at an index of the list, and a move keeps of a running task
waiting for its attestation at a step**, from the stepping `st` whose state the re-settle reads, its tasks' ids
distinct, over distinct ids. -/
theorem resettleMoved_induct (K : Stepping → Prop)
    (hRej : ∀ st ti, K st → ti < st.s.tasks.length → K (rejoinAttester st ti))
    (hMove : ∀ (st : Stepping) (ti : Nat) (c : Handoff) (n : Notice) (w : StepRecord) (t : Task),
      K st → ti < st.s.tasks.length → (st.s.tasks.map (·.id)).Nodup → st.s.tasks.getD ti default = t →
      t.state = TaskRunning → t.wait = WaitAttestation → (stepAt t t.«at»).2 = true →
      K (acceptedMove (stepAt t t.«at»).1.phase t st.effects.length (moveOn st ti c n w)))
    (st : Stepping) (moved : List String) (hN : (st.s.tasks.map (·.id)).Nodup) (hM : moved.Nodup) (h : K st) :
    K (resettleMoved st.s moved st) := by
  unfold resettleMoved
  dsimp only [Id.run, pure, bind]
  refine forIn_pos_of moved st _
    (fun n b => K b ∧ b.s.tasks.map (·.id) = st.s.tasks.map (·.id) ∧
      ∀ i, (st.s.tasks.getD i default).id ∈ moved.drop n →
        DoneOrSame (st.s.tasks.getD i default) (b.s.tasks.getD i default))
    K ⟨h, rfl, fun _ _ => DoneOrSame.refl _⟩ ?_ (fun _ hb => hb.1)
  · 
      intro n hn b ⟨hK, hI, hD⟩
      have hdrop : moved.drop n = moved.getD n default :: moved.drop (n + 1) := by
        rw [List.getD_eq_getElem?_getD, List.getElem?_eq_getElem hn, Option.getD_some]
        exact List.drop_eq_getElem_cons hn
      have hnot : moved.getD n default ∉ moved.drop (n + 1) := by
        have := hM.sublist (List.drop_sublist n moved)
        rw [hdrop] at this
        exact (List.nodup_cons.mp this).1
      have hsub : ∀ x, x ∈ moved.drop (n + 1) → x ∈ moved.drop n := fun x hx => by
        rw [hdrop]; exact List.mem_cons_of_mem _ hx
      have hNb : (b.s.tasks.map (·.id)).Nodup := by rw [hI]; exact hN
      -- after a write at `ti` that frames the rest, the invariant holds at `n + 1`
      have frame_next : ∀ (b' : Stepping) (ti : Nat), Frame ti b b' →
          (b.s.tasks.getD ti default).id = moved.getD n default →
          (b'.s.tasks.map (·.id) = st.s.tasks.map (·.id) ∧
            ∀ i, (st.s.tasks.getD i default).id ∈ moved.drop (n + 1) →
              DoneOrSame (st.s.tasks.getD i default) (b'.s.tasks.getD i default)) := by
        intro b' ti hfr hti
        refine ⟨hfr.1.2.2.1.trans hI, fun i hi => ?_⟩
        have hne : i ≠ ti := by
          rintro rfl
          rw [← getD_id hI i, hti] at hi
          exact hnot hi
        exact (hD i (hsub _ hi)).trans (hfr.2 i hne)
      try dsimp only
      generalize hto : taskOf st.s.tasks (moved.getD n default) = q
      obtain ⟨t, ok⟩ := q
      cases ok
      · simp only [Bool.false_eq_true, ↓reduceIte]
        exact ⟨_, rfl, hK, hI, fun i hi => hD i (hsub _ hi)⟩
      · -- the task the re-settle reads: the settled one, found by its id
        have hfound : (taskIndex st.s.tasks (moved.getD n default)).2 = true := by
          unfold taskOf at hto
          dsimp only at hto
          split at hto
          · assumption
          · simp at hto
        have ht : t = st.s.tasks.getD (taskIndex st.s.tasks (moved.getD n default)).1 default := by
          unfold taskOf at hto
          dsimp only at hto
          rw [if_pos hfound] at hto
          exact (Prod.mk.inj hto).1.symm
        have htid : t.id = moved.getD n default := by rw [ht]; exact taskIndex_found hfound
        have hix : taskIndex b.s.tasks t.id = taskIndex st.s.tasks (moved.getD n default) := by
          rw [htid]; exact taskIndex_ids hI _
        have hti_st : (taskIndex st.s.tasks (moved.getD n default)).1 < st.s.tasks.length :=
          taskIndex_bound hfound
        have hti : (taskIndex b.s.tasks t.id).1 < b.s.tasks.length := by
          rw [hix, length_of_ids hI]; exact hti_st
        have hbid : (b.s.tasks.getD (taskIndex b.s.tasks t.id).1 default).id = moved.getD n default := by
          rw [hix, getD_id hI]; exact taskIndex_found hfound
        simp only [↓reduceIte]
        rcases settleAttestationOf_cases st.s t b with he | he | ⟨hr, hw, hok, p, c, e, w, hp, he⟩ <;> rw [he]
        · exact ⟨_, rfl, hK, hI, fun i hi => hD i (hsub _ hi)⟩
        · exact ⟨_, rfl, hRej _ _ hK hti, frame_next _ _ (rejoin_frame b _).1 hbid⟩
        · -- the current task at its index is the settled task, which runs
          have hcur : b.s.tasks.getD (taskIndex b.s.tasks t.id).1 default = t := by
            rw [hix]
            have hd := hD (taskIndex st.s.tasks (moved.getD n default)).1 (by
              rw [taskIndex_found hfound, hdrop]; exact List.mem_cons_self)
            rw [← ht] at hd
            exact hd.of_ne (by rw [hr]; exact running_ne_passed)
          subst hp
          refine ⟨_, rfl, hMove _ _ c e w t hK hti hNb hcur hr hw hok, ?_⟩
          exact frame_next _ _ ((moveOn_frame b _ c e w hti hNb).1.acceptedMove (Nat.le_refl _) _ t) hbid

/-- The re-settle keeps every property a rejoin and a move keep at any index, from any stepping. -/
theorem resettleMoved_of (K : Stepping → Prop) (hRej : ∀ st ti, K st → K (rejoinAttester st ti))
    (hMove : ∀ (st : Stepping) (ti : Nat) (c : Handoff) (n : Notice) (w : StepRecord) (p : Phase) (t : Task) (k : Nat),
      K st → K (acceptedMove p t k (moveOn st ti c n w)))
    (settled : State) (moved : List String) (st : Stepping) (h : K st) : K (resettleMoved settled moved st) := by
  unfold resettleMoved
  dsimp only [Id.run, pure, bind]
  refine forIn_pos_of moved st _ (fun _ b => K b) K h ?_ (fun _ hb => hb)
  intro n _ b hb
  try dsimp only
  generalize taskOf settled.tasks (moved.getD n default) = q
  obtain ⟨t, ok⟩ := q
  cases ok
  · simp only [Bool.false_eq_true, ↓reduceIte]
    exact ⟨_, rfl, hb⟩
  · simp only [↓reduceIte]
    rcases settleAttestationOf_cases settled t b with he | he | ⟨-, -, -, p, c, e, w, -, he⟩ <;> rw [he]
    · exact ⟨_, rfl, hb⟩
    · exact ⟨_, rfl, hRej _ _ hb⟩
    · exact ⟨_, rfl, hMove _ _ c e w p t _ hb⟩

/-- The sign-off pass keeps every property its loop keeps and every re-settle of the loop's output keeps. -/
theorem settleSignOffs_of (K : Stepping → Prop) (st : Stepping) (hLoop : K (signOffLoop st))
    (hRes : ∀ moved, K (resettleMoved (signOffLoop st).s moved (signOffLoop st))) : K (settleSignOffs st) := by
  unfold settleSignOffs
  dsimp only
  split
  · exact hLoop
  · exact hRes _

/-- The sign-off pass's loop keeps every task's id, where the ids are distinct. -/
theorem signOffLoop_ids (st : Stepping) (hN : (st.s.tasks.map (·.id)).Nodup) :
    (signOffLoop st).s.tasks.map (·.id) = st.s.tasks.map (·.id) := by
  unfold signOffLoop
  dsimp only [Id.run, pure, bind]
  split
  · rfl
  rw [Std.Legacy.Range.forIn_eq_forIn_range']
  have hr : (List.range' [0:st.s.tasks.length].start [0:st.s.tasks.length].size [0:st.s.tasks.length].step).length = st.s.tasks.length := by
    simp [Std.Legacy.Range.size]
  refine forIn_pos_of (List.range' [0:st.s.tasks.length].start [0:st.s.tasks.length].size [0:st.s.tasks.length].step) st _
    (fun _ (r : Stepping) => r.s.tasks.map (·.id) = st.s.tasks.map (·.id))
    (fun r => r.s.tasks.map (·.id) = st.s.tasks.map (·.id)) rfl ?_ (fun _ h => h)
  · 
      intro n hn r hI
      have hn' : n < st.s.tasks.length := by rw [← hr]; exact hn
      have hel : (List.range' [0:st.s.tasks.length].start [0:st.s.tasks.length].size [0:st.s.tasks.length].step).getD n default = n := by
        rw [getD_range' hn]
        simp
      rw [hel]
      have hlt : n < r.s.tasks.length := by rw [length_of_ids hI]; exact hn'
      have hNr : (r.s.tasks.map (·.id)).Nodup := by rw [hI]; exact hN
      try dsimp only
      split
      · exact ⟨_, rfl, hI⟩
      · refine ⟨_, rfl, ?_⟩
        rw [acceptedMove_s]
        exact (moveOn_frame r n _ _ _ hlt hNr).1.1.2.2.1.trans hI

/-- **The sign-off pass keeps every property its loop keeps and the re-settle keeps**: the pass is the loop, then, on a
plan that attests where the loop moved a task, the re-settle of the moved ids, which are distinct, on the state the loop
left, whose tasks' ids are distinct. -/
theorem settleSignOffs_induct (K : Stepping → Prop) (st : Stepping) (hN : (st.s.tasks.map (·.id)).Nodup)
    (hLoop : K (signOffLoop st))
    (hRes : (signOffLoop st).s.attests = true → ((signOffLoop st).s.tasks.map (·.id)).Nodup →
      (signOffMoved st).Nodup → K (resettleMoved (signOffLoop st).s (signOffMoved st) (signOffLoop st))) :
    K (settleSignOffs st) := by
  unfold settleSignOffs
  dsimp only
  split
  · exact hLoop
  · rename_i hc
    simp only [Bool.or_eq_true, Bool.not_eq_true', not_or, Bool.not_eq_false] at hc
    exact hRes (by simpa using hc.1) (by rw [signOffLoop_ids st hN]; exact hN) (signOffMoved_nodup st hN)

/--
info: 'Workflow.SignOffResettle.settleAttestationOf_cases' depends on axioms: [propext, Classical.choice, Quot.sound]
-/
#guard_msgs in #print axioms settleAttestationOf_cases
/--
info: 'Workflow.SignOffResettle.signOffMoved_nodup' depends on axioms: [propext, Classical.choice, Quot.sound]
-/
#guard_msgs in #print axioms signOffMoved_nodup
/--
info: 'Workflow.SignOffResettle.signOffLoop_ids' depends on axioms: [propext, Classical.choice, Quot.sound]
-/
#guard_msgs in #print axioms signOffLoop_ids
/--
info: 'Workflow.SignOffResettle.resettleMoved_induct' depends on axioms: [propext, Classical.choice, Quot.sound]
-/
#guard_msgs in #print axioms resettleMoved_induct
/--
info: 'Workflow.SignOffResettle.settleSignOffs_induct' depends on axioms: [propext, Classical.choice, Quot.sound]
-/
#guard_msgs in #print axioms settleSignOffs_induct
/--
info: 'Workflow.SignOffResettle.resettleMoved_of' depends on axioms: [propext, Classical.choice, Quot.sound]
-/
#guard_msgs in #print axioms resettleMoved_of
/--
info: 'Workflow.SignOffResettle.settleSignOffs_of' depends on axioms: [propext, Classical.choice, Quot.sound]
-/
#guard_msgs in #print axioms settleSignOffs_of

end Workflow.SignOffResettle
