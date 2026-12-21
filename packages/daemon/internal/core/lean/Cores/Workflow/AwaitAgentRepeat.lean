import Cores.Workflow.C5Frames
import Cores.Workflow.C5Queue
import Cores.Workflow.HandGroupFacts

namespace Workflow

namespace AwaitAgentRepeat

set_option linter.unusedSimpArgs false

def Takes (s : State) (start : Owe) (ti : Nat) (step : LineStep) : Prop :=
  taskIndex s.tasks start.task = (ti, true) ∧ stepAt (s.tasks.getD ti default) start.place = (step, true) ∧
  (s.tasks.getD ti default).«at» = start.place ∧ (s.tasks.getD ti default).state = TaskRunning ∧
  step.role = start.role ∧ step.phase = start.phase ∧ claimOf s (s.tasks.getD ti default) start.place = start.claim

abbrev pass (s : State) (t : Task) (w : AgentWaiter) (p : Option (State × List Effect) × Core.Time) :
    Id (ForInStep (Option (State × List Effect) × Core.Time)) :=
  if (w.generation != s.generation || w.task != t.id || w.place != t.«at») = true then pure (ForInStep.yield (none, p.2))
  else if (w.episode != 0 && invalidAgentWait s w == "") = true then pure (ForInStep.done (some (s, []), p.2))
  else if (w.episode == 0) = true then pure (ForInStep.yield (none, w.since))
  else pure (ForInStep.yield (none, p.2))


theorem pass_none_or (s : State) (t : Task) (l : List AgentWaiter) (b0 : Core.Time) :
    (forIn l ((none : Option (State × List Effect)), b0) (pass s t)).1 = none ∨
      (forIn l ((none : Option (State × List Effect)), b0) (pass s t)).1 = some (s, []) := by
  induction l generalizing b0 with
  | nil => exact Or.inl rfl
  | cons w l ih =>
    rw [List.forIn_cons]
    unfold pass
    repeat' split
    all_goals first | exact Or.inr rfl | exact ih _

theorem pass_none (s : State) (t : Task) :
    ∀ (l : List AgentWaiter) (b0 : Core.Time),
      (∀ w ∈ l, w.generation = s.generation → w.task = t.id → w.place = t.«at» → w.episode ≠ 0 →
        invalidAgentWait s w ≠ "") →
      (forIn l ((none : Option (State × List Effect)), b0) (pass s t)).1 = none
  | [], _, _ => rfl
  | w :: l, b0, h => by
    rw [List.forIn_cons]
    have hl := pass_none s t l
    have hw := h w List.mem_cons_self
    have hr : ∀ x ∈ l, x.generation = s.generation → x.task = t.id → x.place = t.«at» → x.episode ≠ 0 →
        invalidAgentWait s x ≠ "" := fun x hx => h x (List.mem_cons_of_mem _ hx)
    unfold pass
    by_cases h1 : (w.generation != s.generation || w.task != t.id || w.place != t.«at») = true
    · simp only [h1, ↓reduceIte]; exact hl _ hr
    · simp only [Bool.or_eq_true, bne_iff_ne, ne_eq, not_or, Decidable.not_not] at h1
      obtain ⟨⟨hg, ht⟩, hp⟩ := h1
      have h2 : (w.episode != 0 && invalidAgentWait s w == "") = false := by
        by_cases he : w.episode = 0
        · simp [he]
        · simp [hw hg ht hp he]
      simp only [hg, ht, hp, bne_self_eq_false, Bool.or_false, Bool.false_eq_true, ↓reduceIte, h2]
      split <;> exact hl _ hr

theorem pass_some (s : State) (t : Task) :
    ∀ (l : List AgentWaiter) (b0 : Core.Time),
      (∃ w ∈ l, w.generation = s.generation ∧ w.task = t.id ∧ w.place = t.«at» ∧ w.episode ≠ 0 ∧
        invalidAgentWait s w = "") →
      (forIn l ((none : Option (State × List Effect)), b0) (pass s t)).1 = some (s, [])
  | [], _, ⟨_, hw, _⟩ => absurd hw List.not_mem_nil
  | w :: l, b0, ⟨x, hx, hg, ht, hp, he, hv⟩ => by
    rw [List.forIn_cons]
    have hl := pass_some s t l
    unfold pass
    by_cases h1 : (w.generation != s.generation || w.task != t.id || w.place != t.«at») = true
    · simp only [h1, ↓reduceIte]
      rcases List.mem_cons.1 hx with rfl | hx'
      · simp [hg, ht, hp] at h1
      · exact hl _ ⟨x, hx', hg, ht, hp, he, hv⟩
    · simp only [Bool.or_eq_true, bne_iff_ne, ne_eq, not_or, Decidable.not_not] at h1
      obtain ⟨⟨hg', ht'⟩, hp'⟩ := h1
      by_cases h2 : (w.episode != 0 && invalidAgentWait s w == "") = true
      · simp only [hg', ht', hp', bne_self_eq_false, Bool.or_false, Bool.false_eq_true, ↓reduceIte, h2]
        rfl
      · simp only [hg', ht', hp', bne_self_eq_false, Bool.or_false, Bool.false_eq_true, ↓reduceIte, h2]
        rcases List.mem_cons.1 hx with rfl | hx'
        · simp [he, hv] at h2
        · split <;> exact hl _ ⟨x, hx', hg, ht, hp, he, hv⟩

theorem awaitAgent_held_valid (s : State) (at_ : Core.Time) (start : Owe) (ti : Nat) (step : LineStep)
    (hT : Takes s start ti step)
    (hv : ∃ w ∈ s.agentWaiters, w.generation = s.generation ∧ w.task = (s.tasks.getD ti default).id ∧
      w.place = (s.tasks.getD ti default).«at» ∧ w.episode ≠ 0 ∧ invalidAgentWait s w = "") :
    awaitAgent s at_ start = (s, []) := by
  obtain ⟨hti, hst, -, -, -, -, -⟩ := hT
  unfold awaitAgent
  dsimp only [Id.run, pure, bind]
  rw [hti]
  dsimp only
  split
  · rfl
  rw [hst]
  dsimp only
  split
  · rfl
  have hP := pass_some s (s.tasks.getD ti default) s.agentWaiters at_ hv
  generalize hL : (forIn s.agentWaiters ((none : Option (State × List Effect)), at_) _ :
    Id (Option (State × List Effect) × Core.Time)) = L
  have hL' : L = forIn s.agentWaiters ((none : Option (State × List Effect)), at_) (pass s (s.tasks.getD ti default)) :=
    hL.symm
  rw [← hL'] at hP
  rw [hP]

/-- The grouped hand-off is reached only after the guard and the held-start check. -/
theorem awaitAgent_group (s : State) (at_ : Core.Time) (start : Owe) (ti : Nat) (step : LineStep)
    (hT : Takes s start ti step) (hg : grouped (s.tasks.getD ti default) = true)
    (hn : ∀ w ∈ s.agentWaiters, w.generation = s.generation → w.task = (s.tasks.getD ti default).id →
      w.place = (s.tasks.getD ti default).«at» → w.episode ≠ 0 → invalidAgentWait s w ≠ "") :
    awaitAgent s at_ start = (handGroup { s, effects := [], «at» := at_ } ti start).out := by
  obtain ⟨hti, hst, hat, hrun, hrole, hph, hcl⟩ := hT
  unfold awaitAgent
  dsimp only [Id.run, pure, bind]
  rw [hti]
  dsimp only
  split
  · rename_i h; simp at h
  rw [hst]
  dsimp only
  split
  · rename_i h
    simp only [hat, hrun, hrole, hph, hcl, bne_self_eq_false, Bool.not_true, Bool.or_false, Bool.false_eq_true] at h
  have hp := pass_none s (s.tasks.getD ti default) s.agentWaiters at_ hn
  generalize hL : (forIn s.agentWaiters ((none : Option (State × List Effect)), at_) _ :
    Id (Option (State × List Effect) × Core.Time)) = L
  have hL' : L = forIn s.agentWaiters ((none : Option (State × List Effect)), at_) (pass s (s.tasks.getD ti default)) :=
    hL.symm
  rw [← hL'] at hp
  rw [hp] <;> simp only [hg, ↓reduceIte]

private theorem Takes.frame {s S : State} {start : Owe} {ti : Nat} {stp : LineStep}
    (h : Takes s start ti stp) (ht : S.tasks = s.tasks) (ha : S.ownArchitect = s.ownArchitect) :
    Takes S start ti stp := by
  unfold Takes at h ⊢
  simpa only [ht, claimOf, ha] using h

theorem handGroup_tasks (s : State) (at_ : Core.Time) (ti : Nat) (start : Owe)
    (hg : grouped (s.tasks.getD ti default) = true) :
    (handGroup { s, effects := [], «at» := at_ } ti start).s.tasks = s.tasks := by
  unfold handGroup
  dsimp only
  exact Rows.handMembers_tasks ti _ _ _ fun p hp =>
    mem_groupOf_isStepPlace (isStepPlace_of_grouped hg) hp

/-! ## Runs in the loader's order -/

private def runKeyCmp : Run → Run → Ordering :=
  compareLex (compareOn (·.task)) (compareLex (compareOn (·.place))
    (compareLex (compareOn (·.role)) (compareOn (·.entry))))

private instance : Std.TransCmp runKeyCmp :=
  inferInstanceAs (Std.TransCmp (compareLex (compareOn fun r : Run => r.task)
    (compareLex (compareOn fun r : Run => r.place) (compareLex (compareOn fun r : Run => r.role)
      (compareOn fun r : Run => r.entry)))))

/-- Runs are ordered by task, place, role and entry, the loader's order (`workflowcore/load.go`, `Core.runs`). -/
def RunsOrdered (runs : List Run) : Prop := runs.Pairwise (fun a b => (runKeyCmp a b).isLE)

instance (runs : List Run) : Decidable (RunsOrdered runs) := by unfold RunsOrdered; infer_instance

private def insertRun (v : Run) : List Run → List Run
  | [] => [v]
  | r :: rs => match runKeyCmp r v with
    | .lt => r :: insertRun v rs
    | .eq => v :: rs
    | .gt => v :: r :: rs

private theorem insertRun_at (v : Run) :
    ∀ (i : Nat) (l : List Run), i ≤ l.length →
      (∀ j, j < i → runKeyCmp (l.getD j default) v = .lt) →
      (i < l.length → runKeyCmp (l.getD i default) v ≠ .lt) →
      insertRun v l =
        if (decide (i < l.length) && runKeyCmp (l.getD i default) v == .eq) = true
        then l.set i v else l.take i ++ v :: l.drop i
  | 0, [], _, _, _ => rfl
  | 0, r :: rs, _, _, hn => by
    cases h : runKeyCmp r v
    · exact (hn (by simp) h).elim
    · simp [insertRun, h]
    · simp [insertRun, h]
  | i + 1, [], hi, _, _ => by simp at hi
  | i + 1, r :: rs, hi, hlo, hhi => by
    have h : runKeyCmp r v = .lt := hlo 0 (by omega)
    simp only [List.length_cons] at hi hhi
    have ih := insertRun_at v i rs (by omega)
      (fun j hj => hlo (j + 1) (by omega))
      (fun hi => hhi (by omega))
    simpa only [insertRun, h, List.length_cons, Nat.succ_lt_succ_iff, List.getD_cons_succ,
      List.take_succ_cons, List.drop_succ_cons, List.set_cons_succ, List.cons_append, apply_ite (List.cons r)]
      using congrArg (List.cons r) ih

private theorem putRun_insert {l : List Run} (hl : RunsOrdered l) (v : Run) :
    putRun l v = insertRun v l := by
  have hmono : ∀ q r, q ≤ r → r < l.length → runKeyCmp (l.getD r default) v = .lt →
      runKeyCmp (l.getD q default) v = .lt := by
    intro q r hqr hr h
    rcases Nat.lt_or_eq_of_le hqr with hqr | rfl
    · have hq : q < l.length := by omega
      have hbefore := List.pairwise_iff_getElem.1 hl q r hq hr hqr
      rw [List.getD_eq_getElem?_getD, List.getElem?_eq_getElem hq, Option.getD_some]
      rw [List.getD_eq_getElem?_getD, List.getElem?_eq_getElem hr, Option.getD_some] at h
      exact Std.TransCmp.lt_of_isLE_of_lt hbefore h
    · exact h
  obtain ⟨hi, hlo, hhi, hf⟩ := Queue.spec l v runKeyCmp hmono
  change put l v runKeyCmp = _
  unfold put
  generalize binarySearchFunc l v runKeyCmp = result at hi hlo hhi hf ⊢
  obtain ⟨i, found⟩ := result
  dsimp only at hi hlo hhi hf ⊢
  rw [hf]
  exact (insertRun_at v _ l hi hlo (hhi _ (Nat.le_refl _))).symm

private theorem mem_insertRun (v : Run) :
    ∀ l y, y ∈ insertRun v l → y ∈ l ∨ y = v
  | [], y, hy => Or.inr (by simpa [insertRun] using hy)
  | r :: rs, y, hy => by
    unfold insertRun at hy
    split at hy
    · rcases List.mem_cons.1 hy with rfl | hm
      · exact Or.inl List.mem_cons_self
      · exact (mem_insertRun v rs y hm).imp (List.mem_cons_of_mem _) id
    · exact (List.mem_cons.1 hy).elim Or.inr (fun h => Or.inl (List.mem_cons_of_mem _ h))
    · exact (List.mem_cons.1 hy).elim Or.inr Or.inl

/-- A run insertion uses the same comparator as the loader and keeps its order. -/
theorem putRun_ordered {l : List Run} (hl : RunsOrdered l) (v : Run) : RunsOrdered (putRun l v) := by
  rw [putRun_insert hl]
  induction l with
  | nil => simp [RunsOrdered, insertRun]
  | cons r rs ih =>
    obtain ⟨hr, hrs⟩ := List.pairwise_cons.1 hl
    unfold insertRun
    split
    · rename_i h
      apply List.pairwise_cons.2
      refine ⟨fun y hy => ?_, ih hrs⟩
      rcases mem_insertRun v rs y hy with hY | rfl
      · exact hr y hY
      · exact Ordering.isLE_of_eq_lt h
    · rename_i h
      exact List.pairwise_cons.2 ⟨fun y hy => by rw [← Std.TransCmp.congr_left (c := y) h]; exact hr y hy, hrs⟩
    · rename_i h
      have hv : (runKeyCmp v r).isLE := Ordering.isLE_of_eq_lt (Std.OrientedCmp.lt_of_gt h)
      exact List.pairwise_cons.2 ⟨fun y hy => (List.mem_cons.1 hy).elim
        (fun he => he.symm ▸ hv) (fun hm => Std.TransCmp.isLE_trans hv (hr y hm)), hl⟩

private theorem tell_default (q : Stepping) : tellEnded q default = q := by unfold tellEnded; rfl

private def acceptanceRun (s : State) (t : Task) (p : Int64) : Run :=
  { (default : Run) with task := t.id, place := p, role := (stepAt t p).1.role, claim := claimOf s (memberView t p) p }

private def ownerStartNotice (s : State) (t : Task) (p : Int64) (reason : String) : Notice :=
  { (default : Notice) with
    to := s.owner, kind := "owner-step-start", task := t.id, place := p, role := (stepAt t p).1.role,
    phase := (stepAt t p).1.phase, why := reason }

/-- An accepting owner starts by notice, not through an engine obligation. -/
def isOwnerNotice (f : Effect) : Bool := f.kind == EffectNotice && f.notice.kind == "owner-step-start"

private def MemberNotices (t : Task) (ps : List Int64) (effects : List Effect) : Prop :=
  ∀ f ∈ effects, isOwnerNotice f = true →
    ∃ p ∈ ps, (stepAt t p).1.phase = Accepting ∧ f.notice.task = t.id ∧ f.notice.place = p

private theorem MemberNotices.consPlace {t : Task} {p : Int64} {ps : List Int64} {xs : List Effect}
    (h : MemberNotices t ps xs) : MemberNotices t (p :: ps) xs := by
  intro f hf hn
  obtain ⟨r, hr, ha, ht, hp⟩ := h f hf hn
  exact ⟨r, List.mem_cons_of_mem _ hr, ha, ht, hp⟩

private theorem accepting_from_agent (q : Stepping) (t : Task) (p : Int64) (start : Owe)
    (ha : (stepAt t p).1.phase = Accepting) :
    enterMember q t p start.movedBack start.report start.reason default true start.failed =
      if acceptanceRun q.s t p ∈ q.s.runs then q
      else (emit { q with s.runs := putRun q.s.runs (acceptanceRun q.s t p) }
        { (default : Effect) with kind := EffectNotice, notice := ownerStartNotice q.s t p start.reason }).2 := by
  rw [Rows.EnterExact.enterMember_cases, if_pos (beq_iff_eq.2 ha)]
  dsimp only
  by_cases hr : acceptanceRun q.s t p ∈ q.s.runs
  · rw [if_pos hr]
    have hd := decide_eq_true hr
    unfold acceptanceRun at hd
    simp only [Bool.true_and, hd, ↓reduceIte, tell_default]
  · rw [if_neg hr]
    have hd := decide_eq_false hr
    unfold acceptanceRun at hd
    simp only [Bool.true_and, hd, Bool.false_eq_true, ↓reduceIte, tell_default, acceptanceRun, ownerStartNotice]

private theorem enterMember_architect (q : Stepping) (t : Task) (p : Int64) (start : Owe)
    (hp : isStepPlace t p = true) :
    (enterMember q t p start.movedBack start.report start.reason default true start.failed).s.ownArchitect =
      q.s.ownArchitect := by
  by_cases ha : (stepAt t p).1.phase = Accepting
  · rw [accepting_from_agent q t p start ha]
    split <;> rfl
  · rw [Rows.EnterExact.enterMember_cases, if_neg (fun h => ha (beq_iff_eq.1 h))]
    split
    · unfold Rows.EnterExact.memberBusyBlock
      dsimp only
      obtain ⟨_, hr⟩ := Rows.EnterExact.rowsIf_eq q (memberView t p) (stepAt t p).1
      simp only [tell_default, waitMember, Id.run_bind, Id.run_pure, Rows.EnterExact.mootAgentMember_spec,
        mootOwed_eq, hr, emit_eq]
    · rw [HandGroup.enterReady_split _ _ _ _ _ _ _ _ _ _ (isStepPlace_eq_true hp).2.2]
      generalize hx : mootOwed (HandGroup.readyHead q (memberView t p) (stepAt t p).1 true)
        (fun o => o.task == (memberView t p).id && o.place == (memberView t p).«at» &&
          o.role == (stepAt t p).1.role) Core.EntrySuperseded = X
      have hX : X.s.ownArchitect = q.s.ownArchitect := by
        rw [← hx]
        simp only [mootOwed_eq, HandGroup.readyHead]
      have hr : ∀ z t ln cl, (rememberRunningAgent z t ln cl).s.ownArchitect = z.s.ownArchitect := by
        intro z t ln cl
        obtain ⟨_, he⟩ := Rows.EnterExact.remember_eq z t ln cl
        rw [he] <;> rfl
      unfold HandGroup.readyRest
      dsimp only
      simp only [tell_default, hr, owe_eq]
      split <;> exact hX

private theorem handMembers_acceptance (ti : Nat) (start : Owe) :
    ∀ (ps : List Int64) (q : Stepping), ps.Nodup → (∀ p ∈ ps, isStepPlace (q.s.tasks.getD ti default) p = true) →
      ∀ p ∈ ps, memberStarted q.s (q.s.tasks.getD ti default) p = false →
        (stepAt (q.s.tasks.getD ti default) p).1.phase = Accepting →
        acceptanceRun q.s (q.s.tasks.getD ti default) p ∈ (handMembers ti start ps q).s.runs
  | [], _, _, _, _, hp, _, _ => absurd hp List.not_mem_nil
  | p :: ps, q, hd, hs, r, hr, hstart, haccept => by
    let t := q.s.tasks.getD ti default
    have hsp := hs p List.mem_cons_self
    have hsTail : ∀ u ∈ ps, isStepPlace t u = true := fun u hu => hs u (List.mem_cons_of_mem _ hu)
    have ⟨hpTail, hdTail⟩ := List.nodup_cons.1 hd
    simp only [handMembers]
    by_cases hstarted : memberStarted q.s t p = true
    · rw [if_pos hstarted]
      have hne : r ≠ p := fun h => Bool.noConfusion (hstarted.symm.trans (h ▸ hstart))
      exact handMembers_acceptance ti start ps q hdTail hsTail r ((List.mem_cons.1 hr).resolve_left hne) hstart haccept
    · rw [if_neg hstarted]
      let X := enterMember q t p start.movedBack start.report start.reason default true start.failed
      have hframe : HandGroup.Adds q X t.id (· = p) :=
        HandGroup.enterMember_adds _ _ _ _ _ _ _ _ _ hsp
      have ht : X.s.tasks.getD ti default = t := by rw [hframe.1]
      have haX := enterMember_architect q t p start hsp
      have hsTail' : ∀ u ∈ ps, isStepPlace (X.s.tasks.getD ti default) u = true := by rw [ht]; exact hsTail
      by_cases he : r = p
      · subst r
        have hrun : acceptanceRun q.s t p ∈ X.s.runs := by
          unfold X
          rw [accepting_from_agent q t p start haccept]
          by_cases hm : acceptanceRun q.s t p ∈ q.s.runs
          · rw [if_pos hm]; exact hm
          · rw [if_neg hm, emit_eq]
            show acceptanceRun q.s t p ∈ putRun q.s.runs (acceptanceRun q.s t p)
            unfold putRun
            exact (Rows.EnterExact.mem_put _ _ _).1
        exact (HandGroup.handMembers_adds ti start ps X hsTail').2.2.2.2.2 _ hrun (fun h => hpTail h.2)
      · have h := handMembers_acceptance ti start ps X hdTail hsTail' r
          ((List.mem_cons.1 hr).resolve_left he) (by rw [ht]; exact hframe.memberStarted rfl he hstart)
          (by rw [ht]; exact haccept)
        have hr' : acceptanceRun X.s (X.s.tasks.getD ti default) r = acceptanceRun q.s t r := by
          unfold acceptanceRun claimOf
          rw [ht, haX]
        rw [hr'] at h
        exact h

private theorem replay_members (ti : Nat) (start : Owe) :
    ∀ (ps : List Int64) (q : Stepping),
      (∀ p ∈ ps, memberStarted q.s (q.s.tasks.getD ti default) p = true ∨
        (stepAt (q.s.tasks.getD ti default) p).1.phase = Accepting ∧
          acceptanceRun q.s (q.s.tasks.getD ti default) p ∈ q.s.runs) →
      handMembers ti start ps q = q
  | [], _, _ => rfl
  | p :: ps, q, h => by
    simp only [handMembers]
    by_cases hstarted : memberStarted q.s (q.s.tasks.getD ti default) p = true
    · rw [if_pos hstarted]
      exact replay_members ti start ps q fun r hr => h r (List.mem_cons_of_mem _ hr)
    · rw [if_neg hstarted]
      obtain ⟨ha, hf⟩ := (h p List.mem_cons_self).resolve_left hstarted
      rw [accepting_from_agent q _ p start ha, if_pos hf]
      exact replay_members ti start ps q fun r hr => h r (List.mem_cons_of_mem _ hr)

/-! ## The effects of entering one pending member -/

private theorem memberStarted_false {s : State} {t : Task} {p : Int64}
    (h : memberStarted s t p = false) :
    (tookReport t p = false) ∧
      (∀ o ∈ s.owed, ¬ (o.task = t.id ∧ o.place = p)) ∧
      (∀ w ∈ s.agentWaiters, w.task = t.id → w.place = p → w.episode = 0) ∧
      (s.openRuns.any fun u => u.task == t.id && u.place == p && u.generation == s.generation) = false := by
  unfold memberStarted at h
  split at h
  · contradiction
  · rename_i ho
    split at h
    · contradiction
    · rename_i hw
      have ht : tookReport t p = false := by
        cases hh : tookReport t p <;> simp_all
      refine ⟨ht, ?_, ?_, h⟩
      · rintro o hm ⟨hot, hop⟩
        have hAny : (s.owed.any fun x => x.task == t.id && x.place == p) = true :=
          List.any_eq_true.2 ⟨o, hm, by simp [hot, hop]⟩
        exact ho (by simp [hAny])
      · intro w hm hwt hwp
        by_cases hz : w.episode = 0
        · exact hz
        · exact (hw (List.any_eq_true.2 ⟨w, hm, by simp [hwt, hwp, hz]⟩)).elim

private theorem pending_mootOwed (q : Stepping) (t : Task) (p : Int64) (role : String)
    (h : ∀ o ∈ q.s.owed, ¬ (o.task = t.id ∧ o.place = p)) :
    mootOwed q (fun o => o.task == t.id && o.place == p && o.role == role) Core.EntrySuperseded = q := by
  let m : Owed → Bool := fun o => o.task == t.id && o.place == p && o.role == role
  have hmiss : ∀ o ∈ q.s.owed, m o = false := by
    intro o ho
    cases hm : m o
    · rfl
    · simp only [m, Bool.and_eq_true, beq_iff_eq] at hm
      exact (h o ho hm.1).elim
  have hnil : q.s.owed.filter m = [] := List.filter_eq_nil_iff.2 fun o ho => by simp [hmiss o ho]
  have hkeep : q.s.owed.filter (fun o => !m o) = q.s.owed :=
    List.filter_eq_self.2 fun o ho => by rw [hmiss o ho]; rfl
  change mootOwed q m Core.EntrySuperseded = q
  rw [mootOwed_eq, hnil, hkeep]
  simp only [lastAfter, emitted, List.append_nil]

private theorem waitWithdrawals_empty (issue : String) (gen : Int64) (m : AgentWaiter → Bool)
    (why : Core.Withdrawal) :
    ∀ (ws : List AgentWaiter) (last : Int64), (∀ w ∈ ws, m w = true → w.episode = 0) →
      Rows.EnterExact.waitWithdrawals issue gen m why last ws = []
  | [], _, _ => rfl
  | w :: ws, last, h => by
    by_cases hw : m w = true
    · simp only [Rows.EnterExact.waitWithdrawals, hw, h w List.mem_cons_self hw, bne_self_eq_false, Bool.and_false,
        Bool.false_eq_true, ↓reduceIte]
      exact waitWithdrawals_empty issue gen m why ws last fun w hw => h w (List.mem_cons_of_mem _ hw)
    · have hf : m w = false := Bool.eq_false_iff.2 hw
      simp only [Rows.EnterExact.waitWithdrawals, hf, Bool.false_and, Bool.false_eq_true, ↓reduceIte]
      exact waitWithdrawals_empty issue gen m why ws last fun w hw => h w (List.mem_cons_of_mem _ hw)

/-- One member's answer, followed by its obligation open. The adjacent answer identifies the member even where
effect ids wrap: an Open itself has no task or place fields. -/
def MemberAnswer (t : Task) (p : Int64) (g o : Effect) : Prop :=
  g.owe.task = t.id ∧ g.owe.place = p ∧ g.owe.role = (stepAt t p).1.role ∧
    g.owe.phase = (stepAt t p).1.phase ∧ o.kind = EffectOpen ∧ o.«open».episode = g.id ∧
    ((g.kind = EffectOweTask ∧ o.«open».kind = ObligationStep) ∨
      (g.kind = EffectAwaitAgent ∧ o.«open».kind = "start"))

private def memberBusyFor (s : State) (t : Task) (p : Int64) : Bool :=
  memberBusy s (memberView t p) (stepAt t p).1 (claimOf s (memberView t p) p)

private def memberBusyAt (q : Stepping) (ti : Nat) (start : Owe) (ps : List Int64) (t : Task) (p : Int64) : Bool :=
  memberBusyFor (handMembers ti start (ps.takeWhile (· != p)) q).s t p

/-- An earlier member's start can make the agent busy at this member's turn. -/
def handoffMemberBusy (s : State) (at_ : Core.Time) (ti : Nat) (start : Owe) (p : Int64) : Bool :=
  let t := s.tasks.getD ti default
  let start' := HandGroup.handStart s ti start
  memberBusyAt { s, effects := [], «at» := at_, carry := start'.groupReports } ti start' (groupOf t) t p

private theorem memberBusyAt_head (q : Stepping) (ti : Nat) (start : Owe) (ps : List Int64) (t : Task) (p : Int64) :
    memberBusyAt q ti start (p :: ps) t p = memberBusyFor q.s t p := by
  simp [memberBusyAt, List.takeWhile_cons, handMembers]

private theorem memberBusyAt_tail (q : Stepping) (ti : Nat) (start : Owe) (ps : List Int64) (t : Task)
    (p r : Int64) (hne : p ≠ r) :
    memberBusyAt q ti start (p :: ps) t r = memberBusyAt
      (if memberStarted q.s (q.s.tasks.getD ti default) p = true then q
       else enterMember q (q.s.tasks.getD ti default) p start.movedBack start.report start.reason default true start.failed)
      ti start ps t r := by
  unfold memberBusyAt
  rw [List.takeWhile_cons_of_pos (p := fun x : Int64 => x != r) (a := p) (l := ps) (bne_iff_ne.2 hne)]
  by_cases h : memberStarted q.s (q.s.tasks.getD ti default) p = true
  · simp only [handMembers, if_pos h]
  · simp only [handMembers, if_neg h]

private theorem enter_pending_effects (q : Stepping) (t : Task) (p : Int64) (start : Owe)
    (hp : isStepPlace t p = true) (hn : memberStarted q.s t p = false) :
    let out := enterMember q t p start.movedBack start.report start.reason default true start.failed
    if (stepAt t p).1.phase = Accepting then
      if acceptanceRun q.s t p ∈ q.s.runs then out.effects = q.effects
      else ∃ n, out.effects = q.effects ++ [n] ∧ n.kind = EffectNotice ∧ n.notice = ownerStartNotice q.s t p start.reason
    else ∃ g o, out.effects = q.effects ++ [g, o] ∧ MemberAnswer t p g o ∧
      (memberBusyFor q.s t p = true ↔ g.kind = EffectAwaitAgent) ∧
      (g.kind = EffectAwaitAgent → out.s.owed = q.s.owed ∧
        ∀ w ∈ out.s.agentWaiters, w.task = t.id → w.place = p → w.episode = g.id) := by
  have hs := memberStarted_false hn
  have hm := (isStepPlace_eq_true hp).2.2
  dsimp only
  by_cases ha : (stepAt t p).1.phase = Accepting
  · rw [accepting_from_agent q t p start ha, if_pos ha]
    split
    · rfl
    · exact ⟨_, rfl, rfl, rfl⟩
  rw [Rows.EnterExact.enterMember_cases, if_neg ha, if_neg (fun h => ha (beq_iff_eq.1 h))]
  by_cases hb : memberBusy q.s (memberView t p) (stepAt t p).1 (claimOf q.s (memberView t p) p) = true
  · rw [if_pos hb]
    unfold Rows.EnterExact.memberBusyBlock
    dsimp only
    let X := Rows.EnterExact.rowsIf q (memberView t p) (stepAt t p).1
    obtain ⟨r, hr⟩ := Rows.EnterExact.rowsIf_eq q (memberView t p) (stepAt t p).1
    have hXo : X.s.owed = q.s.owed := by dsimp only [X]; rw [hr]
    have hXw : X.s.agentWaiters = q.s.agentWaiters := HandGroup.rowsIf_waiters _ _ _
    have hXe : X.effects = q.effects := by dsimp only [X]; rw [hr]
    rw [tell_default, pending_mootOwed X t p _ (by rw [hXo]; exact hs.2.1)]
    have hz : Rows.EnterExact.waitWithdrawals X.s.issue X.s.generation
        (fun w => w.task == t.id && w.place == p) Core.EntrySuperseded X.s.lastEffect X.s.agentWaiters = [] := by
      apply waitWithdrawals_empty
      intro w hw hm
      rw [hXw] at hw
      simp only [Bool.and_eq_true, beq_iff_eq] at hm
      exact hs.2.2.1 w hw hm.1 hm.2
    let g := HandGroup.memberAwaitEffect X t p (stepAt t p).1
      (Rows.EnterExact.memberWaitOwe q t p start.movedBack start.report start.reason start.failed X.carry) X.«at»
    let opened : Core.Open :=
      { kind := "start", subject := agentWaitSubject X.s.issue (waiterOfAwait g), episode := g.id,
        owner := X.s.owner, workLimit := Core.StartBound, «until» := 0 }
    let o : Effect := { (default : Effect) with id := g.id + 1, kind := EffectOpen, «open» := opened }
    unfold waitMember
    simp only [Id.run_bind, Id.run_pure, Rows.EnterExact.mootAgentMember_spec, hz, List.length_nil,
      List.append_nil, show Int64.ofNat 0 = 0 from rfl, Int64.add_zero, emit_eq, List.append_assoc,
      List.singleton_append]
    rw [hXe]
    refine ⟨g, o, rfl, ⟨rfl, rfl, rfl, rfl, rfl, rfl, Or.inr ⟨rfl, rfl⟩⟩, ⟨fun _ => rfl, fun _ => hb⟩, ?_⟩
    intro _
    refine ⟨hXo, ?_⟩
    intro w hw hwt hwp
    rcases (Rows.EnterExact.mem_put _ _ _).2 w hw with hm | rfl
    · have h := (List.mem_filter.1 hm).2
      simp [hwt, hwp] at h
    · rfl
  · rw [if_neg hb, HandGroup.enterReady_split _ _ _ _ _ _ _ _ _ _ hm]
    have hmo := pending_mootOwed (HandGroup.readyHead q (memberView t p) (stepAt t p).1 true)
      (memberView t p) (memberView t p).«at» (stepAt t p).1.role hs.2.1
    rw [hmo]
    have hrem : ∀ X t stp c, (rememberRunningAgent X t stp c).effects = X.effects := by
      intro X t stp c
      obtain ⟨_, he⟩ := Rows.EnterExact.remember_eq X t stp c
      rw [he]
    unfold HandGroup.readyRest
    simp only [tell_default, hrem, HandGroup.readyHead, owe_eq, owedEffects]
    have hk : EffectOweTask ≠ EffectAwaitAgent := by decide
    split <;> exact ⟨_, _, rfl, ⟨rfl, rfl, rfl, rfl, rfl, rfl, Or.inl ⟨rfl, rfl⟩⟩,
      ⟨fun h => (hb h).elim, fun h => (hk h).elim⟩, fun h => (hk h).elim⟩

private theorem handMembers_architect (ti : Nat) (start : Owe) :
    ∀ (ps : List Int64) (q : Stepping), (∀ p ∈ ps, isStepPlace (q.s.tasks.getD ti default) p = true) →
      (handMembers ti start ps q).s.ownArchitect = q.s.ownArchitect
  | [], _, _ => rfl
  | p :: ps, q, hs => by
    simp only [handMembers]
    split
    · exact handMembers_architect ti start ps q fun r hr => hs r (List.mem_cons_of_mem _ hr)
    · let t := q.s.tasks.getD ti default
      let X := enterMember q t p start.movedBack start.report start.reason default true start.failed
      have hp := hs p List.mem_cons_self
      have ht : X.s.tasks = q.s.tasks := Rows.enterMember_tasks _ _ _ _ _ _ _ _ _ hp
      exact (handMembers_architect ti start ps X (by rw [ht]; exact fun r hr => hs r (List.mem_cons_of_mem _ hr))).trans
        (enterMember_architect q t p start hp)

private theorem MemberAnswer.notOwner {t : Task} {p : Int64} {g o : Effect} (h : MemberAnswer t p g o) :
    isOwnerNotice g = false ∧ isOwnerNotice o = false := by
  obtain ⟨-, -, -, -, ho, -, hg⟩ := h
  rcases hg with hg | hg <;>
    simp [isOwnerNotice, hg.1, ho, EffectNotice, EffectOweTask, EffectAwaitAgent, EffectOpen]

private theorem handMembers_answers (ti : Nat) (start : Owe) :
    ∀ (ps : List Int64) (q : Stepping), (∀ p ∈ ps, isStepPlace (q.s.tasks.getD ti default) p = true) →
      ps.Nodup →
      ∃ (tail : List Effect) (xs : List (Int64 × Effect × Effect)),
        (handMembers ti start ps q).effects = q.effects ++ tail ∧
        tail.filter (fun f => !isOwnerNotice f) = xs.flatMap (fun a => [a.2.1, a.2.2]) ∧
        MemberNotices (q.s.tasks.getD ti default) ps tail ∧ tail.length ≤ 2 * ps.length ∧
        (xs.map Prod.fst).Sublist ps ∧
        (∀ a ∈ xs, (stepAt (q.s.tasks.getD ti default) a.1).1.phase ≠ Accepting ∧
          MemberAnswer (q.s.tasks.getD ti default) a.1 a.2.1 a.2.2 ∧
          (memberBusyAt q ti start ps (q.s.tasks.getD ti default) a.1 = true ↔ a.2.1.kind = EffectAwaitAgent)) ∧
        ∀ p ∈ ps, memberStarted q.s (q.s.tasks.getD ti default) p = false →
          (stepAt (q.s.tasks.getD ti default) p).1.phase ≠ Accepting → ∃ a ∈ xs, a.1 = p
  | [], q, _, _ =>
    ⟨[], [], by simp [handMembers], rfl, by simp [MemberNotices], by simp, List.Sublist.slnil, by simp, by simp⟩
  | p :: ps, q, hs, hd => by
    obtain ⟨hnot, hnd⟩ := List.nodup_cons.1 hd
    let t := q.s.tasks.getD ti default
    have hsp := hs p List.mem_cons_self
    have hrest : ∀ r ∈ ps, isStepPlace t r = true := fun r hr => hs r (List.mem_cons_of_mem _ hr)
    simp only [handMembers]
    by_cases hstarted : memberStarted q.s t p = true
    · rw [if_pos hstarted]
      obtain ⟨tail, xs, he, hFilt, hNotice, hLen, hsub, hval, hit⟩ := handMembers_answers ti start ps q hrest hnd
      refine ⟨tail, xs, he, hFilt, hNotice.consPlace, by simp only [List.length_cons]; omega, hsub.cons _, ?_, ?_⟩
      · intro a ha
        have hne : p ≠ a.1 := fun he => hnot (by rw [he]; exact hsub.subset (List.mem_map.2 ⟨a, ha, rfl⟩))
        obtain ⟨hA, hP, hB⟩ := hval a ha
        refine ⟨hA, hP, ?_⟩
        rw [memberBusyAt_tail _ _ _ _ _ _ _ hne, if_pos hstarted]
        exact hB
      · intro r hr hf ha
        exact hit r ((List.mem_cons.1 hr).resolve_left
          (fun h => Bool.noConfusion (hstarted.symm.trans (h ▸ hf)))) hf ha
    · rw [if_neg hstarted]
      have hf := Bool.eq_false_iff.2 hstarted
      let X := enterMember q t p start.movedBack start.report start.reason default true start.failed
      have hframe : HandGroup.Adds q X t.id (· = p) :=
        HandGroup.enterMember_adds _ _ _ _ _ _ _ _ _ hsp
      have ht : X.s.tasks.getD ti default = t := by rw [hframe.1]
      obtain ⟨tail, xs, he, hFilt, hNotice, hLen, hsub, hval, hit⟩ :=
        handMembers_answers ti start ps X (by rw [ht]; exact hrest) hnd
      rw [ht] at hval hit hNotice
      have valTail : ∀ a ∈ xs, (stepAt t a.1).1.phase ≠ Accepting ∧ MemberAnswer t a.1 a.2.1 a.2.2 ∧
          (memberBusyAt q ti start (p :: ps) t a.1 = true ↔ a.2.1.kind = EffectAwaitAgent) := by
        intro a ha
        have hne : p ≠ a.1 := fun he => hnot (by rw [he]; exact hsub.subset (List.mem_map.2 ⟨a, ha, rfl⟩))
        obtain ⟨hA, hP, hB⟩ := hval a ha
        refine ⟨hA, hP, ?_⟩
        rw [memberBusyAt_tail _ _ _ _ _ _ _ hne, if_neg hstarted]
        exact hB
      have hitTail : ∀ r ∈ ps, r ≠ p → memberStarted q.s t r = false →
          (stepAt t r).1.phase ≠ Accepting → ∃ a ∈ xs, a.1 = r :=
        fun r hr hne hr0 ha => hit r hr (hframe.memberStarted rfl hne hr0) ha
      have hE := enter_pending_effects q t p start hsp hf
      by_cases ha : (stepAt t p).1.phase = Accepting
      · rw [if_pos ha] at hE
        have hit' : ∀ r ∈ p :: ps, memberStarted q.s t r = false →
            (stepAt t r).1.phase ≠ Accepting → ∃ a ∈ xs, a.1 = r := by
          intro r hr hr0 har
          have hne : r ≠ p := fun h => har (by rw [h]; exact ha)
          exact hitTail r ((List.mem_cons.1 hr).resolve_left hne) hne hr0 har
        by_cases hm : acceptanceRun q.s t p ∈ q.s.runs
        · rw [if_pos hm] at hE
          refine ⟨tail, xs, ?_, hFilt, hNotice.consPlace, by simp only [List.length_cons]; omega,
            hsub.cons _, valTail, hit'⟩
          rw [he, hE]
        · rw [if_neg hm] at hE
          obtain ⟨n, hen, hk, hn⟩ := hE
          have hIs : isOwnerNotice n = true := by rw [isOwnerNotice, hk, hn]; rfl
          refine ⟨n :: tail, xs, ?_, ?_, ?_, by simp only [List.length_cons]; omega, hsub.cons _, valTail, hit'⟩
          · rw [he, hen, List.append_assoc, List.singleton_append]
          · simp only [List.filter_cons, hIs, Bool.not_true, Bool.false_eq_true, ↓reduceIte, hFilt]
          · intro f hf hNotice'
            rcases List.mem_cons.1 hf with rfl | hf
            · exact ⟨p, List.mem_cons_self, ha, by rw [hn]; rfl, by rw [hn]; rfl⟩
            · exact hNotice.consPlace f hf hNotice'
      · rw [if_neg ha] at hE
        obtain ⟨g, o, hE, hag, hbusy, -⟩ := hE
        refine ⟨g :: o :: tail, (p, g, o) :: xs, ?_, ?_, ?_, by simp only [List.length_cons]; omega,
          hsub.cons_cons _, ?_, ?_⟩
        · rw [he, hE, List.append_assoc] <;> rfl
        · simp only [List.filter_cons, hag.notOwner.1, hag.notOwner.2, Bool.not_false, ↓reduceIte, hFilt,
            List.flatMap_cons, List.cons_append, List.nil_append]
        · intro f hf hNotice'
          rcases List.mem_cons.1 hf with rfl | hf
          · exact Bool.noConfusion (hag.notOwner.1.symm.trans hNotice')
          · rcases List.mem_cons.1 hf with rfl | hf
            · exact Bool.noConfusion (hag.notOwner.2.symm.trans hNotice')
            · exact hNotice.consPlace f hf hNotice'
        · intro a hm
          rcases List.mem_cons.1 hm with rfl | hm
          · exact ⟨ha, hag, by rw [memberBusyAt_head]; exact hbusy⟩
          · exact valTail a hm
        · intro r hr hr0 har
          rcases List.mem_cons.1 hr with rfl | hr
          · exact ⟨_, List.mem_cons_self, rfl⟩
          · by_cases hne : r = p
            · exact ⟨_, List.mem_cons_self, hne.symm⟩
            · obtain ⟨a, hm, hp⟩ := hitTail r hr hne hr0 har
              exact ⟨a, List.mem_cons_of_mem _ hm, hp⟩

/-- The two effects of each worker's start stay adjacent when acceptance notices are set aside. -/
theorem handGroup_answers (s : State) (at_ : Core.Time) (ti : Nat) (start : Owe)
    (hg : grouped (s.tasks.getD ti default) = true) :
    ∃ xs : List (Int64 × Effect × Effect),
      ((handGroup { s, effects := [], «at» := at_ } ti start).effects.filter (fun f => !isOwnerNotice f)) =
        xs.flatMap (fun a => [a.2.1, a.2.2]) ∧
      (∀ f ∈ (handGroup { s, effects := [], «at» := at_ } ti start).effects, isOwnerNotice f = true →
        ∃ p ∈ groupOf (s.tasks.getD ti default), (stepAt (s.tasks.getD ti default) p).1.phase = Accepting ∧
          f.notice.task = (s.tasks.getD ti default).id ∧ f.notice.place = p) ∧
      (xs.map Prod.fst).Sublist (groupOf (s.tasks.getD ti default)) ∧
      (∀ a ∈ xs, (stepAt (s.tasks.getD ti default) a.1).1.phase ≠ Accepting ∧
        MemberAnswer (s.tasks.getD ti default) a.1 a.2.1 a.2.2 ∧
        (handoffMemberBusy s at_ ti start a.1 = true ↔ a.2.1.kind = EffectAwaitAgent)) ∧
      ∀ p ∈ groupOf (s.tasks.getD ti default), memberStarted s (s.tasks.getD ti default) p = false →
        (stepAt (s.tasks.getD ti default) p).1.phase ≠ Accepting → ∃ a ∈ xs, a.1 = p := by
  let start' := HandGroup.handStart s ti start
  obtain ⟨tail, xs, he, hFilt, hNotice, -, hsub, hval, hit⟩ :=
    handMembers_answers ti start' (groupOf (s.tasks.getD ti default))
    { s, effects := [], «at» := at_, carry := start'.groupReports }
    (fun p hp => mem_groupOf_isStepPlace (isStepPlace_of_grouped hg) hp)
    (groupOf_nodup _)
  rw [show (handGroup { s, effects := [], «at» := at_ } ti start).effects = tail from he]
  exact ⟨xs, hFilt, hNotice, hsub, hval, hit⟩

/-- A pending worker mints two ids (answer and Open); an acceptance mints at most its one notice. -/
theorem handGroup_mint_bound (s : State) (at_ : Core.Time) (ti : Nat) (start : Owe)
    (hg : grouped (s.tasks.getD ti default) = true) :
    (handGroup { s, effects := [], «at» := at_ } ti start).effects.length ≤
      2 * (groupOf (s.tasks.getD ti default)).length := by
  let start' := HandGroup.handStart s ti start
  obtain ⟨tail, -, he, -, -, hLen, -, -, -⟩ :=
    handMembers_answers ti start' (groupOf (s.tasks.getD ti default))
      { s, effects := [], «at» := at_, carry := start'.groupReports }
      (fun p hp => mem_groupOf_isStepPlace (isStepPlace_of_grouped hg) hp) (groupOf_nodup _)
  rw [show (handGroup { s, effects := [], «at» := at_ } ti start).effects = tail from he]
  exact hLen


theorem step_awaitAgent_eq {s : State} {e : Event} (he : e.kind = EventAwaitAgent) :
    step s e = awaitAgent s e.«at» e.agentStart := by
  simp [step, he, EventReport, EventDelivered, EventPullRequest, EventAgentAvailable, EventAwaitAgent]

theorem repeat_group_probe (s : State) (e : Event) (ti : Nat) (stp : LineStep)
    (hT : Takes s e.agentStart ti stp) (hg : grouped (s.tasks.getD ti default) = true)
    (h : awaitAgent s e.«at» e.agentStart = (handGroup {s, effects := [], «at» := e.«at»} ti e.agentStart).out)
    (hId : 0 ≤ s.lastEffect.toInt ∧ s.lastEffect.toInt + s.owed.length + s.agentWaiters.length +
        2 * (groupOf (s.tasks.getD (taskIndex s.tasks e.agentStart.task).1 default)).length < 2 ^ 63 - 1 ∧
      (∀ w ∈ s.agentWaiters, w.task = e.agentStart.task → w.episode ≤ s.lastEffect)) :
    awaitAgent (awaitAgent s e.«at» e.agentStart).1 e.«at» e.agentStart =
      ((awaitAgent s e.«at» e.agentStart).1, []) := by
  rw [h]
  let t := s.tasks.getD ti default
  let q : Stepping := { s, effects := [], «at» := e.«at» }
  let a := handGroup q ti e.agentStart
  let start' := HandGroup.handStart s ti e.agentStart
  let q' := { q with carry := start'.groupReports }
  have hidx := hT.1
  have hid : t.id = e.agentStart.task := by
    obtain ⟨_, _, ht⟩ := C5Frames.taskIndex_found
      (show (taskIndex s.tasks e.agentStart.task).2 = true by rw [hidx])
    rwa [hidx] at ht
  have hsp := isStepPlace_of_grouped hg
  have hs : ∀ p ∈ groupOf t, isStepPlace t p = true :=
    fun _ hp => mem_groupOf_isStepPlace hsp hp
  obtain ⟨h0, hB, hIds⟩ := hId
  have hB' : s.lastEffect.toInt + s.owed.length + s.agentWaiters.length + 2 * (groupOf t).length <
      2 ^ 63 - 1 := by rwa [hidx] at hB
  have hbound := handGroup_mint_bound s e.«at» ti e.agentStart hg
  have hr : q'.s.lastEffect.toInt +
      (((handMembers ti start' (groupOf t) q').effects.length - q'.effects.length : Nat) : Int) ≤
      2 ^ 63 - 1 := by
    change s.lastEffect.toInt + (a.effects.length : Int) ≤ 2 ^ 63 - 1
    change a.effects.length ≤ 2 * (groupOf t).length at hbound
    omega
  have hi : Rows.IdsBelowOf q' t.id := fun w hw ht => hIds w hw (ht.trans hid)
  have ha : a.s = (handMembers ti start' (groupOf t) q').s := rfl
  have ht : a.s.tasks = s.tasks := handGroup_tasks s e.«at» ti e.agentStart hg
  have hArch : a.s.ownArchitect = s.ownArchitect := handMembers_architect ti start' (groupOf t) q' hs
  have hTA : Takes a.s e.agentStart ti stp := hT.frame ht hArch
  have hg' : grouped (a.s.tasks.getD ti default) = true := by rw [ht]; exact hg
  change awaitAgent a.s e.«at» e.agentStart = (a.s, [])
  by_cases hv : ∃ w ∈ a.s.agentWaiters, w.generation = a.s.generation ∧
      w.task = (a.s.tasks.getD ti default).id ∧ w.place = (a.s.tasks.getD ti default).«at» ∧
      w.episode ≠ 0 ∧ invalidAgentWait a.s w = ""
  · exact awaitAgent_held_valid a.s e.«at» e.agentStart ti stp hTA hv
  · rw [awaitAgent_group a.s e.«at» e.agentStart ti stp hTA hg'
      (fun w hw hg hwt hwp hwe hW => hv ⟨w, hw, hg, hwt, hwp, hwe, hW⟩), HandGroup.handGroup_out]
    let next := HandGroup.handStart a.s ti e.agentStart
    let qNext : Stepping := { s := a.s, effects := [], «at» := e.«at», carry := next.groupReports }
    let places := groupOf (a.s.tasks.getD ti default)
    have hReplay : handMembers ti next places qNext = qNext := by
      apply replay_members
      intro p hp
      change p ∈ groupOf (a.s.tasks.getD ti default) at hp
      change memberStarted a.s (a.s.tasks.getD ti default) p = true ∨
        (stepAt (a.s.tasks.getD ti default) p).1.phase = Accepting ∧
          acceptanceRun a.s (a.s.tasks.getD ti default) p ∈ a.s.runs
      rw [ht] at hp ⊢
      by_cases hstarted : memberStarted a.s t p = true
      · exact Or.inl hstarted
      · have hpA : (stepAt t p).1.phase = Accepting := by
          by_cases he : (stepAt t p).1.phase = Accepting
          · exact he
          · exact (hstarted (HandGroup.handMembers_started ti start' (groupOf t) q' hs hi h0 hr p hp he)).elim
        have hp0 : memberStarted s t p = false := by
          apply Bool.eq_false_iff.2
          exact fun hp0 => hstarted (HandGroup.handMembers_keeps ti start' (groupOf t) q' hs hi h0 hr p hp0)
        have hf := handMembers_acceptance ti start' (groupOf t) q' (groupOf_nodup t) hs p hp hp0 hpA
        have hKey : acceptanceRun a.s t p = acceptanceRun s t p := by
          unfold acceptanceRun claimOf
          rw [show a.s.ownArchitect = s.ownArchitect from hArch]
        exact Or.inr ⟨hpA, by rw [hKey, ha]; exact hf⟩
    change (handMembers ti next places qNext).out = qNext.out
    rw [hReplay]

theorem repeat_group_episode_zero_probe (s : State) (e : Event) (ti : Nat) (stp : LineStep)
    (he : e.kind = EventAwaitAgent) (hT : Takes s e.agentStart ti stp) (hg : grouped (s.tasks.getD ti default) = true)
    (h : awaitAgent s e.«at» e.agentStart = (handGroup {s, effects := [], «at» := e.«at»} ti e.agentStart).out)
    (h0 : ∃ f ∈ (awaitAgent s e.«at» e.agentStart).2, f.kind = EffectAwaitAgent ∧ f.id = 0 ∧
      f.owe.task = e.agentStart.task ∧ f.owe.place = e.agentStart.place) :
    ∃ f ∈ (step (awaitAgent s e.«at» e.agentStart).1 e).2, f.kind = EffectAwaitAgent ∨ f.kind = EffectOweTask := by
  let t := s.tasks.getD ti default
  let q : Stepping := { s, effects := [], «at» := e.«at» }
  let a := HandGroup.handStart s ti e.agentStart
  let q' := { q with carry := a.groupReports }
  let ps := groupAfter t t.«at»
  let X := if memberStarted q'.s t t.«at» = true then q'
    else enterMember q' t t.«at» a.movedBack a.report a.reason default true a.failed
  let Y := handMembers ti a ps X
  have hsp := isStepPlace_of_grouped hg
  have hga : groupOf t = t.«at» :: ps := HandGroup.groupOf_eq_cons hsp
  have hne : t.«at» ∉ ps := HandGroup.at_not_mem_groupAfter t
  have hhand : (handGroup q ti e.agentStart).out = (Y.s, Y.effects) := by
    rw [HandGroup.handGroup_out]
    change (handMembers ti a (groupOf t) q').out = _
    rw [hga]
    unfold Y X
    simp only [handMembers]
    split <;> rfl
  rw [h, hhand] at h0 ⊢
  obtain ⟨f, hf, hfk, hfi, -, hfp⟩ := h0
  have hfPlace : f.owe.place = t.«at» := hfp.trans hT.2.2.1.symm
  have hX : HandGroup.Adds q' X t.id (· = t.«at») := by
    unfold X
    split
    · exact HandGroup.Adds.refl _ _ _
    · exact HandGroup.enterMember_adds _ _ _ _ _ _ _ _ _ hsp
  have hTail : ∀ p ∈ ps, isStepPlace (X.s.tasks.getD ti default) p = true := by
    rw [hX.1]
    intro p hp
    exact mem_groupOf_isStepPlace hsp (by rw [hga]; exact List.mem_cons_of_mem _ hp)
  have hnd : ps.Nodup := by
    have hnl := groupOf_nodup t
    rw [hga] at hnl
    exact (List.nodup_cons.1 hnl).2
  obtain ⟨tail, xs, hEff, hFilt, -, -, hSub, hPairs, -⟩ := handMembers_answers ti a ps X hTail hnd
  have hfX : f ∈ X.effects := by
    change f ∈ Y.effects at hf
    rw [hEff] at hf
    rcases List.mem_append.1 hf with h | ht
    · exact h
    · have hfFilt : f ∈ tail.filter (fun x => !isOwnerNotice x) := by
        exact List.mem_filter.2 ⟨ht, by simp [isOwnerNotice, hfk, EffectAwaitAgent, EffectNotice]⟩
      rw [hFilt] at hfFilt
      obtain ⟨x, hx, hxf⟩ := List.mem_flatMap.1 hfFilt
      have hxr : x.1 ∈ ps := hSub.subset (List.mem_map.2 ⟨x, hx, rfl⟩)
      have hPair := (hPairs x hx).2.1
      simp only [List.mem_cons, List.mem_nil_iff, or_false] at hxf
      rcases hxf with rfl | rfl
      · exact (hne ((hPair.2.1.symm.trans hfPlace) ▸ hxr)).elim
      · exact ((show EffectOpen ≠ EffectAwaitAgent by decide) (hPair.2.2.2.2.1.symm.trans hfk)).elim
  have hNot : memberStarted s t t.«at» = false := by
    apply Bool.eq_false_iff.2
    intro hyes
    have he : X = q' := if_pos hyes
    rw [he] at hfX
    exact List.not_mem_nil hfX
  have hEntry : X = enterMember q' t t.«at» a.movedBack a.report a.reason default true a.failed :=
    if_neg (by rw [hNot]; decide)
  have hE := enter_pending_effects q' t t.«at» a hsp hNot
  have hAcc : (stepAt t t.«at»).1.phase ≠ Accepting := by
    intro hacc
    rw [if_pos hacc, ← hEntry] at hE
    by_cases hm : acceptanceRun q'.s t t.«at» ∈ q'.s.runs
    · rw [if_pos hm] at hE
      rw [hE] at hfX
      exact List.not_mem_nil hfX
    · rw [if_neg hm] at hE
      obtain ⟨n, hN, hk, -⟩ := hE
      rw [hN] at hfX
      change f ∈ [n] at hfX
      exact (show EffectNotice ≠ EffectAwaitAgent by decide) (hk.symm.trans (List.mem_singleton.1 hfX ▸ hfk))
  rw [if_neg hAcc, ← hEntry] at hE
  obtain ⟨g, o, hEO, hPair, -, hWait⟩ := hE
  have hgf : f = g := by
    rw [hEO] at hfX
    change f ∈ [g, o] at hfX
    rcases List.mem_cons.1 hfX with hfg | hfo
    · exact hfg
    · have hfo := List.mem_singleton.1 hfo
      exact ((show EffectOpen ≠ EffectAwaitAgent by decide) (hPair.2.2.2.2.1.symm.trans (hfo ▸ hfk))).elim
  obtain ⟨ho, hw⟩ := hWait (hgf ▸ hfk)
  have hz : g.id = 0 := hgf ▸ hfi
  obtain ⟨hnReport, hnOwe, -, hnRun⟩ := memberStarted_false hNot
  have hoAny : (X.s.owed.any fun o => o.task == t.id && o.place == t.«at») = false := by
    apply Bool.eq_false_iff.2
    intro hAny
    obtain ⟨o, hm, hh⟩ := List.any_eq_true.1 hAny
    rw [ho] at hm
    exact hnOwe o hm (by simpa only [Bool.and_eq_true, beq_iff_eq] using hh)
  have hwAny : (X.s.agentWaiters.any fun w => w.task == t.id && w.place == t.«at» && w.episode != 0) = false := by
    apply Bool.eq_false_iff.2
    intro hAny
    obtain ⟨w, hm, hh⟩ := List.any_eq_true.1 hAny
    simp only [Bool.and_eq_true, beq_iff_eq, bne_iff_ne] at hh
    exact hh.2 ((hw w hm hh.1.1 hh.1.2).trans hz)
  have hNotX : memberStarted X.s t t.«at» = false := by
    unfold memberStarted
    rw [hnReport, hoAny, hwAny, hX.2.1, hX.2.2.2.2.1]
    exact hnRun
  have hY := HandGroup.handMembers_adds ti a ps X hTail
  have htX : X.s.tasks.getD ti default = t := by rw [hX.1]
  have htY : Y.s.tasks = s.tasks := hY.1.trans hX.1
  rw [htX] at hY
  have hNotY := hY.memberStarted rfl hne hNotX
  have haX : X.s.ownArchitect = s.ownArchitect := by rw [hEntry]; exact enterMember_architect q' t t.«at» a hsp
  have haY : Y.s.ownArchitect = s.ownArchitect := (handMembers_architect ti a ps X hTail).trans haX
  have htY' : Y.s.tasks.getD ti default = t := by rw [htY]
  have hT' := hT.frame htY haY
  have hg' : grouped (Y.s.tasks.getD ti default) = true := by rw [htY']; exact hg
  have hn : ∀ w ∈ Y.s.agentWaiters, w.generation = Y.s.generation → w.task = (Y.s.tasks.getD ti default).id →
      w.place = (Y.s.tasks.getD ti default).«at» → w.episode ≠ 0 → invalidAgentWait Y.s w ≠ "" := by
    rw [htY']
    intro w hw _ hwt hwp hne _
    exact hne ((memberStarted_false hNotY).2.2.1 w hw hwt hwp)
  rw [step_awaitAgent_eq he, awaitAgent_group Y.s e.«at» e.agentStart ti stp hT' hg' hn]
  obtain ⟨xs, hE, -, _, hM, hit⟩ := handGroup_answers Y.s e.«at» ti e.agentStart hg'
  rw [htY'] at hM hit
  obtain ⟨x, hx, -⟩ := hit t.«at» (by rw [hga]; exact List.mem_cons_self) hNotY hAcc
  refine ⟨x.2.1, ?_, ?_⟩
  · have hx' : x.2.1 ∈ ((handGroup { s := Y.s, effects := [], «at» := e.«at» } ti e.agentStart).effects.filter
        fun f => !isOwnerNotice f) := by
      rw [hE]
      exact List.mem_flatMap.2 ⟨x, hx, List.mem_cons_self⟩
    exact (List.mem_filter.1 hx').1
  · exact ((hM x hx).2.1.2.2.2.2.2.2).elim (fun h => Or.inr h.1) (fun h => Or.inl h.1)

/-- info: 'Workflow.AwaitAgentRepeat.repeat_group_probe' depends on axioms: [propext, Classical.choice, Quot.sound] -/
#guard_msgs in #print axioms repeat_group_probe

/-- info: 'Workflow.AwaitAgentRepeat.repeat_group_episode_zero_probe' depends on axioms: [propext, Classical.choice, Quot.sound] -/
#guard_msgs in #print axioms repeat_group_episode_zero_probe

end AwaitAgentRepeat

/-- info: 'Workflow.AwaitAgentRepeat.putRun_ordered' depends on axioms: [propext, Classical.choice, Quot.sound] -/

#guard_msgs in #print axioms AwaitAgentRepeat.putRun_ordered

/-- info: 'Workflow.AwaitAgentRepeat.handGroup_answers' depends on axioms: [propext, Classical.choice, Quot.sound] -/

#guard_msgs in #print axioms AwaitAgentRepeat.handGroup_answers

/-- info: 'Workflow.AwaitAgentRepeat.handGroup_mint_bound' depends on axioms: [propext, Classical.choice, Quot.sound] -/

#guard_msgs in #print axioms AwaitAgentRepeat.handGroup_mint_bound

end Workflow
