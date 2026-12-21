import Cores.Workflow.C5Frames
import Cores.Workflow.C5Queue
import Cores.Workflow.HandGroupFacts

namespace Workflow

namespace AwaitAgentRepeat

set_option linter.unusedSimpArgs false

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

private theorem insertRun_find_self (r : Run) :
    ∀ (l : List Run), (insertRun r l).find? (fun v => runKeyCmp v r == .eq) = some r
  | [] => by simp [insertRun, List.find?_cons, Std.ReflCmp.compare_self]
  | v :: vs => by
    unfold insertRun
    split <;> rename_i h
    · simp [List.find?_cons, h, insertRun_find_self r vs]
    · simp [List.find?_cons, Std.ReflCmp.compare_self]
    · simp [List.find?_cons, Std.ReflCmp.compare_self]

private theorem runKeyCmp_place {v r : Run} (h : runKeyCmp v r = .eq) : v.place = r.place := by
  change ((compare v.task r.task).then ((compare v.place r.place).then
    ((compare v.role r.role).then (compare v.entry r.entry)))) = .eq at h
  exact Std.LawfulEqOrd.eq_of_compare (Ordering.then_eq_eq.1 (Ordering.then_eq_eq.1 h).2).1

private theorem insertRun_find_other {r v : Run} (hne : v.place ≠ r.place) (l : List Run) :
    (insertRun v l).find? (fun x => runKeyCmp x r == .eq) = l.find? (fun x => runKeyCmp x r == .eq) := by
  have hk : runKeyCmp v r ≠ .eq := fun h => hne (runKeyCmp_place h)
  induction l with
  | nil => simp [insertRun, List.find?_cons, hk]
  | cons x xs ih =>
    unfold insertRun
    split <;> rename_i h
    · simp [List.find?_cons, ih]
    · have he := Std.TransCmp.congr_left (c := r) h
      simp [List.find?_cons, he, hk]
    · simp [List.find?_cons, hk]

private theorem insertRun_id {r : Run} :
    ∀ l, RunsOrdered l → l.find? (fun x => runKeyCmp x r == .eq) = some r → insertRun r l = l
  | [], _, h => by simp at h
  | x :: xs, hs, h => by
    unfold insertRun
    split <;> rename_i hc
    · have ht : xs.find? (fun y => runKeyCmp y r == .eq) = some r := by simpa [List.find?_cons, hc] using h
      rw [insertRun_id xs (List.pairwise_cons.1 hs).2 ht]
    · have he : x = r := by simpa [List.find?_cons, hc] using h
      rw [he]
    · have ht : xs.find? (fun y => runKeyCmp y r == .eq) = some r := by simpa [List.find?_cons, hc] using h
      have hn := (List.pairwise_cons.1 hs).1 r (List.mem_of_find?_eq_some ht)
      simp [hc] at hn

private theorem tell_default (q : Stepping) : tellEnded q default = q := by unfold tellEnded; rfl

private def acceptanceRun (s : State) (t : Task) (p : Int64) : Run :=
  { (default : Run) with task := t.id, place := p, role := (stepAt t p).1.role, claim := claimOf s (memberView t p) p }

private def findRun (l : List Run) (r : Run) : Option Run :=
  l.find? (fun x => runKeyCmp x r == .eq)

private theorem enterMember_runFrame (q : Stepping) (t : Task) (p : Int64) (start : Owe)
    (hp : isStepPlace t p = true) :
    let X := enterMember q t p start.movedBack start.report start.reason default true start.failed
    X.s.ownArchitect = q.s.ownArchitect ∧
      (X.s.runs = q.s.runs ∨ ∃ r, r.place = p ∧ X.s.runs = putRun q.s.runs r) := by
  dsimp only
  rw [Rows.EnterExact.enterMember_cases]
  split
  · rw [tell_default]
    exact ⟨by trivial, Or.inr ⟨acceptanceRun q.s t p, rfl, rfl⟩⟩
  · split
    · unfold Rows.EnterExact.memberBusyBlock
      dsimp only
      obtain ⟨_, hr⟩ := Rows.EnterExact.rowsIf_eq q (memberView t p) (stepAt t p).1
      simp only [tell_default, waitMember, Id.run_bind, Id.run_pure, Rows.EnterExact.mootAgentMember_spec,
        mootOwed_eq, hr, emit_eq]
      exact ⟨by trivial, Or.inl (by trivial)⟩
    · rw [HandGroup.enterReady_split _ _ _ _ _ _ _ _ _ _ (isStepPlace_eq_true hp).2.2]
      generalize hx : mootOwed (HandGroup.readyHead q (memberView t p) (stepAt t p).1 true)
        (fun o => o.task == (memberView t p).id && o.place == (memberView t p).«at» &&
          o.role == (stepAt t p).1.role) Core.EntrySuperseded = X
      have hX : X.s.ownArchitect = q.s.ownArchitect ∧ X.s.runs = q.s.runs := by
        rw [← hx]
        simp only [mootOwed_eq, HandGroup.readyHead]
        exact ⟨by trivial, by trivial⟩
      let ln := (stepAt t p).1
      let r : Run := { (default : Run) with
        task := t.id, place := p, role := ln.role, claim := claimOf q.s (memberView t p) p,
        entry := max (highestEntry X.s.runs ln.role) (roleEntry X.s.entries ln.role) + 1,
        movedBack := start.movedBack, given := true,
        startHead := if grouped (memberView t p) then start.report.head else "" }
      have hr : ∀ z t ln cl, (rememberRunningAgent z t ln cl).s.ownArchitect = z.s.ownArchitect ∧
          (rememberRunningAgent z t ln cl).s.runs = z.s.runs := by
        intro z t ln cl
        obtain ⟨_, he⟩ := Rows.EnterExact.remember_eq z t ln cl
        rw [he]
        exact ⟨rfl, rfl⟩
      unfold HandGroup.readyRest
      dsimp only
      simp only [tell_default, (hr _ _ _ _).1, (hr _ _ _ _).2, owe_eq]
      split <;> refine ⟨hX.1, Or.inr ⟨r, rfl, ?_⟩⟩ <;>
        exact congrArg (fun rs => putRun rs r) hX.2

private theorem handMembers_runFrame (ti : Nat) (start : Owe) :
    ∀ (ps : List Int64) (q : Stepping), (∀ p ∈ ps, isStepPlace (q.s.tasks.getD ti default) p = true) →
      RunsOrdered q.s.runs →
      let X := handMembers ti start ps q
      X.s.ownArchitect = q.s.ownArchitect ∧ RunsOrdered X.s.runs ∧
        ∀ r : Run, r.place ∉ ps → findRun X.s.runs r = findRun q.s.runs r
  | [], _, _, h => ⟨rfl, h, fun _ _ => rfl⟩
  | p :: ps, q, hs, ho => by
    let t := q.s.tasks.getD ti default
    have hsp := hs p List.mem_cons_self
    dsimp only
    simp only [handMembers]
    by_cases hstarted : memberStarted q.s t p = true
    · rw [if_pos hstarted]
      obtain ⟨ha, ho', hf⟩ := handMembers_runFrame ti start ps q (fun r hr => hs r (List.mem_cons_of_mem _ hr)) ho
      exact ⟨ha, ho', fun r h => hf r (fun hr => h (List.mem_cons_of_mem _ hr))⟩
    · rw [if_neg hstarted]
      let X := enterMember q t p start.movedBack start.report start.reason default true start.failed
      have ht : X.s.tasks = q.s.tasks := Rows.enterMember_tasks _ _ _ _ _ _ _ _ _ hsp
      obtain ⟨haX, hruns⟩ := enterMember_runFrame q t p start hsp
      have hsX : RunsOrdered X.s.runs := by
        rcases hruns with he | ⟨r, -, he⟩
        · rw [he]; exact ho
        · rw [he]; exact putRun_ordered ho r
      obtain ⟨ha, ho', hf⟩ := handMembers_runFrame ti start ps X
        (by rw [ht]; exact fun r hr => hs r (List.mem_cons_of_mem _ hr)) hsX
      refine ⟨ha.trans haX, ho', fun r h => (hf r fun hr => h (List.mem_cons_of_mem _ hr)).trans ?_⟩
      rcases hruns with he | ⟨v, hp, he⟩
      · rw [he]
      · rw [he, putRun_insert ho]
        exact insertRun_find_other (r := r) (v := v) (fun he => h (List.mem_cons.2 (Or.inl (he.symm.trans hp)))) _

private theorem handMembers_acceptance (ti : Nat) (start : Owe) :
    ∀ (ps : List Int64) (q : Stepping), ps.Nodup → (∀ p ∈ ps, isStepPlace (q.s.tasks.getD ti default) p = true) →
      RunsOrdered q.s.runs →
      ∀ p ∈ ps, memberStarted q.s (q.s.tasks.getD ti default) p = false →
        (stepAt (q.s.tasks.getD ti default) p).1.phase = Accepting →
        findRun (handMembers ti start ps q).s.runs (acceptanceRun q.s (q.s.tasks.getD ti default) p) =
          some (acceptanceRun q.s (q.s.tasks.getD ti default) p)
  | [], _, _, _, _, _, hp, _, _ => absurd hp List.not_mem_nil
  | p :: ps, q, hd, hs, ho, r, hr, hstart, haccept => by
    let t := q.s.tasks.getD ti default
    have hsp := hs p List.mem_cons_self
    have hsTail : ∀ u ∈ ps, isStepPlace t u = true := fun u hu => hs u (List.mem_cons_of_mem _ hu)
    have ⟨hpTail, hdTail⟩ := List.nodup_cons.1 hd
    simp only [handMembers]
    by_cases hstarted : memberStarted q.s t p = true
    · rw [if_pos hstarted]
      have hne : r ≠ p := fun h => Bool.noConfusion (hstarted.symm.trans (h ▸ hstart))
      exact handMembers_acceptance ti start ps q hdTail hsTail ho r ((List.mem_cons.1 hr).resolve_left hne) hstart haccept
    · rw [if_neg hstarted]
      let X := enterMember q t p start.movedBack start.report start.reason default true start.failed
      have hframe : HandGroup.Adds q X t.id (· = p) :=
        HandGroup.enterMember_adds _ _ _ _ _ _ _ _ _ hsp
      have ht : X.s.tasks.getD ti default = t := by rw [hframe.1]
      obtain ⟨haX, hruns⟩ := enterMember_runFrame q t p start hsp
      have hsX : RunsOrdered X.s.runs := by
        rcases hruns with he | ⟨v, -, he⟩
        · rw [he]; exact ho
        · rw [he]; exact putRun_ordered ho v
      have hsTail' : ∀ u ∈ ps, isStepPlace (X.s.tasks.getD ti default) u = true := by rw [ht]; exact hsTail
      by_cases he : r = p
      · subst r
        obtain ⟨-, -, hfind⟩ := handMembers_runFrame ti start ps X hsTail' hsX
        rw [hfind (acceptanceRun q.s t p) hpTail]
        have hrun : X.s.runs = putRun q.s.runs (acceptanceRun q.s t p) := by
          unfold X
          rw [HandGroup.enterMember_accepting _ _ _ _ _ _ _ _ _ haccept, tell_default]
          rfl
        rw [hrun, putRun_insert ho]
        exact insertRun_find_self _ _
      · have h := handMembers_acceptance ti start ps X hdTail hsTail' hsX r
          ((List.mem_cons.1 hr).resolve_left he) (by rw [ht]; exact hframe.memberStarted rfl he hstart)
          (by rw [ht]; exact haccept)
        have hr' : acceptanceRun X.s (X.s.tasks.getD ti default) r = acceptanceRun q.s t r := by
          unfold acceptanceRun claimOf
          rw [ht, haX]
        rw [hr'] at h
        exact h

private theorem replay_members (ti : Nat) (start : Owe) :
    ∀ (ps : List Int64) (q : Stepping), RunsOrdered q.s.runs →
      (∀ p ∈ ps, memberStarted q.s (q.s.tasks.getD ti default) p = true ∨
        (stepAt (q.s.tasks.getD ti default) p).1.phase = Accepting ∧
          findRun q.s.runs (acceptanceRun q.s (q.s.tasks.getD ti default) p) =
            some (acceptanceRun q.s (q.s.tasks.getD ti default) p)) →
      handMembers ti start ps q = q
  | [], _, _, _ => rfl
  | p :: ps, q, ho, h => by
    simp only [handMembers]
    by_cases hstarted : memberStarted q.s (q.s.tasks.getD ti default) p = true
    · rw [if_pos hstarted]
      exact replay_members ti start ps q ho fun r hr => h r (List.mem_cons_of_mem _ hr)
    · rw [if_neg hstarted]
      obtain ⟨ha, hf⟩ := (h p List.mem_cons_self).resolve_left hstarted
      rw [HandGroup.enterMember_accepting _ _ _ _ _ _ _ _ _ ha, tell_default]
      change handMembers ti start ps { q with s.runs := putRun q.s.runs (acceptanceRun q.s (q.s.tasks.getD ti default) p) } = q
      rw [putRun_insert ho, insertRun_id _ ho hf]
      exact replay_members ti start ps q ho fun r hr => h r (List.mem_cons_of_mem _ hr)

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
    if (stepAt t p).1.phase = Accepting then out.effects = q.effects
    else ∃ g o, out.effects = q.effects ++ [g, o] ∧ MemberAnswer t p g o ∧
      (memberBusyFor q.s t p = true ↔ g.kind = EffectAwaitAgent) ∧
      (g.kind = EffectAwaitAgent → out.s.owed = q.s.owed ∧
        ∀ w ∈ out.s.agentWaiters, w.task = t.id → w.place = p → w.episode = g.id) := by
  have hs := memberStarted_false hn
  have hm := (isStepPlace_eq_true hp).2.2
  dsimp only
  rw [Rows.EnterExact.enterMember_cases]
  by_cases ha : (stepAt t p).1.phase = Accepting
  · rw [if_pos ha, if_pos (beq_iff_eq.2 ha), tell_default]
  rw [if_neg ha, if_neg (fun h => ha (beq_iff_eq.1 h))]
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
        (enterMember_runFrame q t p start hp).1

private theorem handMembers_answers (ti : Nat) (start : Owe) :
    ∀ (ps : List Int64) (q : Stepping), (∀ p ∈ ps, isStepPlace (q.s.tasks.getD ti default) p = true) →
      ps.Nodup →
      ∃ xs : List (Int64 × Effect × Effect),
        (handMembers ti start ps q).effects = q.effects ++ xs.flatMap (fun a => [a.2.1, a.2.2]) ∧
        (xs.map Prod.fst).Sublist ps ∧
        (∀ a ∈ xs, (stepAt (q.s.tasks.getD ti default) a.1).1.phase ≠ Accepting ∧
          MemberAnswer (q.s.tasks.getD ti default) a.1 a.2.1 a.2.2 ∧
          (memberBusyAt q ti start ps (q.s.tasks.getD ti default) a.1 = true ↔ a.2.1.kind = EffectAwaitAgent)) ∧
        ∀ p ∈ ps, memberStarted q.s (q.s.tasks.getD ti default) p = false →
          (stepAt (q.s.tasks.getD ti default) p).1.phase ≠ Accepting → ∃ a ∈ xs, a.1 = p
  | [], q, _, _ => ⟨[], (List.append_nil _).symm, List.Sublist.slnil, by simp, by simp⟩
  | p :: ps, q, hs, hd => by
    obtain ⟨hnot, hnd⟩ := List.nodup_cons.1 hd
    let t := q.s.tasks.getD ti default
    have hsp := hs p List.mem_cons_self
    have hrest : ∀ r ∈ ps, isStepPlace t r = true := fun r hr => hs r (List.mem_cons_of_mem _ hr)
    simp only [handMembers]
    by_cases hstarted : memberStarted q.s t p = true
    · rw [if_pos hstarted]
      obtain ⟨xs, he, hsub, hval, hit⟩ := handMembers_answers ti start ps q hrest hnd
      refine ⟨xs, he, hsub.cons _, ?_, ?_⟩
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
      obtain ⟨xs, he, hsub, hval, hit⟩ := handMembers_answers ti start ps X (by rw [ht]; exact hrest) hnd
      rw [ht] at hval hit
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
        refine ⟨xs, he.trans (congrArg (· ++ xs.flatMap (fun a => [a.2.1, a.2.2])) hE),
          hsub.cons _, valTail, ?_⟩
        intro r hr hr0 har
        have hne : r ≠ p := fun h => har (by rw [h]; exact ha)
        exact hitTail r ((List.mem_cons.1 hr).resolve_left hne) hne hr0 har
      · rw [if_neg ha] at hE
        obtain ⟨g, o, hE, hag, hbusy, -⟩ := hE
        refine ⟨(p, g, o) :: xs, ?_, hsub.cons_cons _, ?_, ?_⟩
        · rw [he, hE, List.flatMap_cons, List.append_assoc]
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

/-- A group hand-off's effects are pairs in member order. A pending non-acceptance member answers with a pair;
an acceptance enters without an obligation. -/
theorem handGroup_answers (s : State) (at_ : Core.Time) (ti : Nat) (start : Owe)
    (hg : grouped (s.tasks.getD ti default) = true) :
    ∃ xs : List (Int64 × Effect × Effect),
      (handGroup { s, effects := [], «at» := at_ } ti start).effects = xs.flatMap (fun a => [a.2.1, a.2.2]) ∧
      (xs.map Prod.fst).Sublist (groupOf (s.tasks.getD ti default)) ∧
      (∀ a ∈ xs, (stepAt (s.tasks.getD ti default) a.1).1.phase ≠ Accepting ∧
        MemberAnswer (s.tasks.getD ti default) a.1 a.2.1 a.2.2 ∧
        (handoffMemberBusy s at_ ti start a.1 = true ↔ a.2.1.kind = EffectAwaitAgent)) ∧
      ∀ p ∈ groupOf (s.tasks.getD ti default), memberStarted s (s.tasks.getD ti default) p = false →
        (stepAt (s.tasks.getD ti default) p).1.phase ≠ Accepting → ∃ a ∈ xs, a.1 = p := by
  let start' := HandGroup.handStart s ti start
  obtain ⟨xs, he, hsub, hval, hit⟩ := handMembers_answers ti start' (groupOf (s.tasks.getD ti default))
    { s, effects := [], «at» := at_, carry := start'.groupReports }
    (fun p hp => mem_groupOf_isStepPlace (isStepPlace_of_grouped hg) hp)
    (groupOf_nodup _)
  exact ⟨xs, he, hsub, hval, hit⟩

private theorem length_answerPairs (xs : List (Int64 × Effect × Effect)) :
    (xs.flatMap (fun a => [a.2.1, a.2.2])).length = 2 * xs.length := by
  induction xs with
  | nil => rfl
  | cons a xs ih => simp only [List.flatMap_cons, List.length_append, List.length_cons, List.length_nil, ih]; omega

/-- Each member mints either nothing or the two ids for its answer and open. A pending member has no owed or held
episode at its place to moot. -/
theorem handGroup_mint_bound (s : State) (at_ : Core.Time) (ti : Nat) (start : Owe)
    (hg : grouped (s.tasks.getD ti default) = true) :
    (handGroup { s, effects := [], «at» := at_ } ti start).effects.length ≤
      2 * (groupOf (s.tasks.getD ti default)).length := by
  obtain ⟨xs, he, hsub, -, -⟩ := handGroup_answers s at_ ti start hg
  have hn := hsub.length_le
  rw [List.length_map] at hn
  rw [he, length_answerPairs]
  omega


end AwaitAgentRepeat

/-- info: 'Workflow.AwaitAgentRepeat.putRun_ordered' depends on axioms: [propext, Classical.choice, Quot.sound] -/

#guard_msgs in #print axioms AwaitAgentRepeat.putRun_ordered

/-- info: 'Workflow.AwaitAgentRepeat.handGroup_answers' depends on axioms: [propext, Classical.choice, Quot.sound] -/

#guard_msgs in #print axioms AwaitAgentRepeat.handGroup_answers

/-- info: 'Workflow.AwaitAgentRepeat.handGroup_mint_bound' depends on axioms: [propext, Classical.choice, Quot.sound] -/

#guard_msgs in #print axioms AwaitAgentRepeat.handGroup_mint_bound

end Workflow
