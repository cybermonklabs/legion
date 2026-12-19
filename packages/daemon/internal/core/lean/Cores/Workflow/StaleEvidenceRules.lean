import Cores.Workflow.SettleAttest
import Cores.Workflow.SettleFixpoint

/-!
# Stale attestation evidence reruns the attester (INFRA-6532, #10082)

LEGION's decision of 2026-12-18 07:39Z (INFRA-3570), model first, which replaced its 06:36Z rule on ProgressProof's
route to a two-task stall (`Faults/StaleEvidenceStalls.lean` ports it): the settle rejoins an attester whose own
evidence for any input it reads, on main or not, is not a current pass at that input's current passed head, or is stale
(missing, or of another source head), so its attesting step runs again: the stale-evidence rerun R13 allows, not a new
step. Coverage (`attesterCovered`, `taskAttested`) is as it was: a task is done only when each step that attests it gave
it a current pass (R7). For an input on main, R7 closes the loop: a failure whose named tasks are all on main is refused
and the step passes ("the failure is main's"), so the rerun ends in a pass of that input.

The copy reads the rule as one predicate, `ownEvidenceStale`, in the two rejoins of the settle's pass (`settlePass`)
and in the rerun of the done attesters (`rerunDone`, LEGION 08:34Z), which runs first in each pass (15:08Z (b)) under
guard (a); the settle repeats the pass until a pass changes nothing (`settleAttestations`, LEGION 01:41Z).

- `ownEvidenceStale_iff`: the predicate is the rule's words (`HoldsStaleEvidence`).
- `pass_rejoins_stale`: one `settlePass` rejoins an attester that implements nothing, whose own work is not on main,
  whose join is ready, that passed or waits for its attestation where its work stands, and that holds stale own evidence
  for an input it reads, its join asked. `rerun_rejoins_done`: one rerun rejoins each done attester it takes.
- `settle_rejoins_stale` (i): the whole settle asks the join of every such attester of its input whose join is ready on
  the state the first pass's rerun leaves, and of every done one the rerun takes. `settle_waits_on_rerun_need` is the
  case the readiness leaves out: ready on the input but not after the rerun, where a need of the attester is a done
  tester the same pass reruns; the settle leaves that need running and waiting for its join and the attester waiting on
  it. Together they are the earlier statement (readiness on the input) on its domain plus LEGION's (b).
- `settle_leaves_no_stale` (i): the settle's result holds no passed or waiting such attester with stale evidence (it
  reads `SettleFixpoint.settle_fixpoint_parts`); `settle_leaves_no_stale_done`: nor a done one, under guard (a).
- `stale_once` (ii), the half that is about the predicate: a current pass of an input at its current passed head is no
  stale row, and stays none while that row and that head stand. The route shows the other half on the copy: the
  rerun's pass is a current pass, and no second rerun follows (`Faults/StaleEvidenceStalls.lean`, `route_open` and
  `route_finished`).
-/

namespace Workflow

namespace StaleEvidence

open SettleAttest SettleFrame DoneOnly SettleRepeat SettleFixpoint RejoinMono SettleWaits

/-! ## The rule's words -/

/-- `t`'s own evidence for the input `id` at the place `p` is missing, of another source head than `id`'s current
passed head, or not a pass. -/
def StaleRow (s : State) (t : Task) (p : Int64) (id : String) : Prop :=
  (evidenceOf s.evidence id t.id p).2 = false ∨
    (evidenceOf s.evidence id t.id p).1.sourceHead ≠ (taskOf s.tasks id).1.passedHead ∨
    (evidenceOf s.evidence id t.id p).1.verdict ≠ VerdictPass

/-- At an attesting place of `t`'s line, `t`'s own evidence for an input its step there reads is stale. -/
def HoldsStaleEvidence (s : State) (t : Task) : Prop :=
  ∃ k < t.line.length, isStepPlace t (Int64.ofNat (k + 1)) = true ∧
    ∃ id ∈ attestedInputs s t (Int64.ofNat (k + 1)), StaleRow s t (Int64.ofNat (k + 1)) id

/-- `t`'s own evidence for `id` at `p` is a pass at `id`'s current passed head. -/
def CurrentPass (s : State) (t : Task) (p : Int64) (id : String) : Prop :=
  (evidenceOf s.evidence id t.id p).2 = true ∧
    (evidenceOf s.evidence id t.id p).1.sourceHead = (taskOf s.tasks id).1.passedHead ∧
    (evidenceOf s.evidence id t.id p).1.verdict = VerdictPass

theorem staleAt_iff (s : State) (t : Task) (p : Int64) (id : String) :
    ownEvidenceStaleAt s t p id = true ↔ StaleRow s t p id := by
  unfold ownEvidenceStaleAt StaleRow
  cases (evidenceOf s.evidence id t.id p).2 <;> simp [bne_iff_ne]

/-- The copy's predicate is the rule's words. -/
theorem ownEvidenceStale_iff (s : State) (t : Task) : ownEvidenceStale s t = true ↔ HoldsStaleEvidence s t := by
  unfold ownEvidenceStale HoldsStaleEvidence
  simp only [List.any_eq_true, List.mem_range, Bool.and_eq_true, staleAt_iff]

/-! ## (i) -/

/-- One pass of the settle rejoins every attester that implements nothing, whose own work is not on main, whose join is
ready, that passed past its first step (a task before it waits for the engine's start, LEGION's decision with CHECK,
2026-12-18 15:28Z) or waits for its attestation where its work stands (`WaitsSettled`), and that holds stale own
evidence for an input it reads (`HoldsStaleEvidence`), at its first attesting place, its join asked (`AsksJoin`). -/
theorem pass_rejoins_stale (st : Stepping) (hN : (st.s.tasks.map (·.id)).Nodup) (ha : st.s.attests = true)
    (hlin : st.s.lingers = false) :
    ∃ m, (settlePass st).effects = st.effects ++ m ∧ ∀ j, j < st.s.tasks.length →
      implements (st.s.tasks.getD j default) = false → onMain (st.s.tasks.getD j default) = false →
      JoinReady st.s (st.s.tasks.getD j default) →
      ((st.s.tasks.getD j default).state = TaskPassed ∧ (st.s.tasks.getD j default).«at» ≠ 0 ∨
        WaitsSettled st.s (st.s.tasks.getD j default)) →
      HoldsStaleEvidence st.s (st.s.tasks.getD j default) →
      (stepAt (st.s.tasks.getD j default) (firstAttesting (st.s.tasks.getD j default))).2 = true →
      (settlePass st).s.tasks.getD j default = Rejoined (st.s.tasks.getD j default) ∧
        AsksJoin (st.s.tasks.getD j default) m := by
  obtain ⟨m, hm, hR⟩ := settle_rule st hN ha hlin
  refine ⟨m, hm, fun j hj hi hmn hjr hs hst hok => ?_⟩
  have hst' := (ownEvidenceStale_iff _ _).mpr hst
  have hA := hR j hj
  unfold AttestRule at hA
  refine hA.2.1 ?_ hok
  rcases hs with ⟨hp, h0⟩ | hw
  · exact Or.inl ⟨hi, hjr, Or.inr ⟨hp, hst'⟩, Or.inl hp, h0⟩
  · exact Or.inr ⟨hi, hw.ready, Or.inr (Or.inr (Or.inr hst'))⟩

/-- The rerun of the done attesters rejoins every done attester `rerunsDone` takes (LEGION 2026-12-18 08:34Z, under
guard (a) of 15:08Z), at its first attesting place, its join asked. -/
theorem rerun_rejoins_done (st : Stepping) (hN : (st.s.tasks.map (·.id)).Nodup) (ha : st.s.attests = true)
    (hlin : st.s.lingers = false) :
    ∃ m, (rerunDone st).effects = st.effects ++ m ∧ ∀ j, j < st.s.tasks.length →
      rerunsDone st.s (st.s.tasks.getD j default) = true →
      (rerunDone st).s.tasks.getD j default = Rejoined (st.s.tasks.getD j default) ∧
        AsksJoin (st.s.tasks.getD j default) m := by
  obtain ⟨ht, -, m, hm, hask⟩ := RerunDone.rerunDone_tasks st hN (by simp [ha, hlin])
  refine ⟨m, hm, fun j hj hr => ⟨?_, hask _ (SettleStill.getD_mem hj) hr⟩⟩
  rw [ht, List.getD_eq_getElem?_getD, List.getElem?_map, List.getD_eq_getElem?_getD]
  simp only [List.getElem?_eq_getElem hj, Option.map_some, Option.getD_some]
  have hj' : st.s.tasks.getD j default = st.s.tasks[j] := by simp [List.getD_eq_getElem?_getD, hj]
  rw [hj'] at hr
  simp [RerunDone.rerunOf, hr]

/-- A rejoined task is neither passed nor waiting for its attestation where its work stands. -/
theorem rejoined_not_settled {s : State} {T : Task} (h : T = Rejoined T)
    (hs : T.state = TaskPassed ∨ WaitsSettled s T) : False := by
  rcases hs with hp | hw
  · have h2 := congrArg Task.state h
    simp only [Rejoined] at h2
    rw [hp] at h2
    exact absurd h2 (by decide)
  · have h2 := congrArg Task.wait h
    simp only [Rejoined] at h2
    rw [hw.2.1] at h2
    exact absurd h2 (by decide)

/-- The passes only add effects. -/
theorem passes_effects : ∀ (k : Nat) (x : Stepping), (x.s.tasks.map (·.id)).Nodup →
    ∃ m, (passes k x).effects = x.effects ++ m
  | 0, x, _ => ⟨[], by simp [passes]⟩
  | k + 1, x, h => by
    obtain ⟨-, -, hid, m1, hm1, -⟩ := settled_passDone x h
    have h' : ((settlePassDone x).s.tasks.map (·.id)).Nodup := by rw [hid]; exact h
    obtain ⟨m2, hm2⟩ := passes_effects k (settlePassDone x) h'
    refine ⟨m1 ++ m2, ?_⟩
    show (passes k (settlePassDone x)).effects = _
    rw [hm2, hm1, List.append_assoc]

/-- The rows a rejoin reads are the rerun's input's. -/
theorem rerun_rows (st : Stepping) : (rerunDone st).s.rows = st.s.rows :=
  rerunDone_inv (fun x => x.s.rows = st.s.rows) (fun x n hx => (rows_rejoin x n).trans hx) st rfl

/-- The join a pass of the settle asks of a task of its input it rejoins: the settle's effects hold it. -/
theorem settle_asks_of_pass (st : Stepping) (hN : (st.s.tasks.map (·.id)).Nodup) (T : Task) (j : Nat)
    (hT : st.s.tasks.getD j default = T)
    (hp : (settlePassDone st).s.tasks.getD j default ≠ T)
    (hm : ∃ m, (settlePassDone st).effects = st.effects ++ m ∧ AsksJoin T m) :
    ∃ m, (settleAttestations st).effects = st.effects ++ m ∧ AsksJoin T m := by
  obtain ⟨k, -, hS, -, hfix⟩ := settle_repeats st hN
  obtain ⟨m1, hm1, ha1⟩ := hm
  cases k with
  | zero =>
    exfalso
    have hfix' : settlePassDone st = st := hfix
    rw [hfix', hT] at hp
    exact hp rfl
  | succ k =>
    obtain ⟨m2, hm2⟩ := passes_effects k (settlePassDone st) (RerunDone.passDone_ids st hN)
    refine ⟨m1 ++ m2, ?_, ?_⟩
    · rw [hS]
      show (passes k (settlePassDone st)).effects = _
      rw [hm2, hm1, List.append_assoc]
    · obtain ⟨f, hf, hf'⟩ := ha1
      exact ⟨f, List.mem_append_left _ hf, hf'⟩

/-- **(i)** The whole settle of the attestations asks the join of every attester of its input that implements nothing,
whose own work is not on main, that holds stale own evidence for an input it reads, and whose first attesting place is
on its line, where either
- it passed past its first step (LEGION's decision with CHECK, 2026-12-18 15:28Z: a task before its first step waits
  for the engine's start) or waits for its attestation where its work stands, and its join is ready on the state the
  first pass's rerun leaves (the pass's `settlePass` reads that state, LEGION 2026-12-18 15:08Z (b)); or
- it is done, its join is ready, its issue is in the workflow and no task of it verifies (the rerun of the done
  attesters, LEGION 08:34Z and 15:08Z (a)), whether or not its own work is on main (LEGION 20:55Z, (a)).
Where the join of a passed or waiting attester was ready on the settle's input but is not after the rerun,
`settle_waits_on_rerun_need` states what the settle does instead. -/
theorem settle_rejoins_stale (st : Stepping) (hN : (st.s.tasks.map (·.id)).Nodup) (ha : st.s.attests = true)
    (hlin : st.s.lingers = false) :
    ∀ j, j < st.s.tasks.length →
      implements (st.s.tasks.getD j default) = false →
      HoldsStaleEvidence st.s (st.s.tasks.getD j default) →
      (stepAt (st.s.tasks.getD j default) (firstAttesting (st.s.tasks.getD j default))).2 = true →
      ((onMain (st.s.tasks.getD j default) = false ∧ JoinReady (rerunDone st).s (st.s.tasks.getD j default) ∧
          ((st.s.tasks.getD j default).state = TaskPassed ∧ (st.s.tasks.getD j default).«at» ≠ 0 ∨
            WaitsSettled st.s (st.s.tasks.getD j default))) ∨
        ((st.s.tasks.getD j default).state = TaskDone ∧ JoinReady st.s (st.s.tasks.getD j default) ∧
          st.s.outOfWorkflow = false ∧ ∀ u ∈ st.s.tasks, u.state ≠ TaskVerifying)) →
      ∃ m, (settleAttestations st).effects = st.effects ++ m ∧ AsksJoin (st.s.tasks.getD j default) m := by
  intro j hj hi hst hok hcase
  have hst' := (ownEvidenceStale_iff _ _).mpr hst
  have hR := RerunDone.rerunDone_rej st hN
  have hNr : ((rerunDone st).s.tasks.map (·.id)).Nodup := by rw [RerunDone.rerunDone_ids]; exact hN
  have har : (rerunDone st).s.attests = true := (RerunDone.rerunDone_attests st).trans ha
  have hlr : (rerunDone st).s.lingers = false := (RerunDone.rerunDone_lingers st).trans hlin
  have hjr : j < (rerunDone st).s.tasks.length := by rw [length_of_ids (RerunDone.rerunDone_ids st)]; exact hj
  rcases hcase with ⟨hmn, hjr', hs⟩ | ⟨hd, hjrd, ho, hv⟩
  · -- the rerun keeps it (it is not done); the pass from the rerun's output rejoins it
    have hkeep : (rerunDone st).s.tasks.getD j default = st.s.tasks.getD j default := by
      rcases RerunDone.rerunDone_task st hN j with h | ⟨hr, -, -⟩
      · exact h
      · exfalso
        have := ((RerunDone.rerunsDone_iff _ _).mp hr).1
        rcases hs with hp | hw
        · rw [hp.1] at this; exact absurd this (by decide)
        · rw [hw.1] at this; exact absurd this (by decide)
    obtain ⟨m2, hm2, hP⟩ := pass_rejoins_stale (rerunDone st) hNr har hlr
    have hs' : (st.s.tasks.getD j default).state = TaskPassed ∧ (st.s.tasks.getD j default).«at» ≠ 0 ∨
        WaitsSettled (rerunDone st).s (st.s.tasks.getD j default) := by
      rcases hs with hp | hw
      · exact Or.inl hp
      · refine Or.inr ⟨hw.1, hw.2.1, hjr', hw.2.2.2.1, ?_⟩
        have := hw.2.2.2.2
        unfold WorkStandsDoc stepRow at this ⊢
        rw [rerun_rows]
        exact this
    have hst'' : HoldsStaleEvidence (rerunDone st).s (st.s.tasks.getD j default) :=
      (ownEvidenceStale_iff _ _).mp (by rw [ownEvidenceStale_rej hR]; exact hst')
    have hP' := hP j hjr (by rw [hkeep]; exact hi) (by rw [hkeep]; exact hmn) (by rw [hkeep]; exact hjr')
      (by rw [hkeep]; exact hs') (by rw [hkeep]; exact hst'') (by rw [hkeep]; exact hok)
    rw [hkeep] at hP'
    obtain ⟨m1, hm1⟩ := rerun_grows st
    refine settle_asks_of_pass st hN _ j rfl ?_ ⟨m1 ++ m2, ?_, ?_⟩
    · show (settlePass (rerunDone st)).s.tasks.getD j default ≠ _
      rw [hP'.1]
      intro h
      exact rejoined_not_settled h.symm (hs.imp (·.1) id)
    · show (settlePass (rerunDone st)).effects = _
      rw [hm2, hm1, List.append_assoc]
    · obtain ⟨f, hf, hf'⟩ := hP'.2
      exact ⟨f, List.mem_append_right _ hf, hf'⟩
  · -- the rerun takes it
    have hr : rerunsDone st.s (st.s.tasks.getD j default) = true :=
      (RerunDone.rerunsDone_iff _ _).mpr ⟨hd, hi, hjrd, hok, hst', ho, by
        cases h : st.s.tasks.any (fun u => u.state == TaskVerifying)
        · rfl
        · obtain ⟨u, hu, hvu⟩ := List.any_eq_true.mp h
          simp only [beq_iff_eq] at hvu
          exact absurd hvu (hv u hu)⟩
    obtain ⟨m1, hm1, hD⟩ := rerun_rejoins_done st hN ha hlin
    obtain ⟨hrj, hask⟩ := hD j hj hr
    obtain ⟨m2, hm2⟩ := ext_pass (rerunDone st) hNr
    refine settle_asks_of_pass st hN _ j rfl ?_ ⟨m1 ++ m2, ?_, ?_⟩
    · show (settlePass (rerunDone st)).s.tasks.getD j default ≠ _
      have hj2 := joins_pass (rerunDone st) hNr j (by rw [hrj]; rfl) (by rw [hrj]; rfl)
      rw [hj2, hrj]
      intro h
      have := congrArg Task.state h
      simp only [Rejoined] at this
      rw [hd] at this
      exact absurd this (by decide)
    · show (settlePass (rerunDone st)).effects = _
      rw [hm2, hm1, List.append_assoc]
    · obtain ⟨f, hf, hf'⟩ := hask
      exact ⟨f, List.mem_append_left _ hf, hf'⟩

/-! ## The case the rerun excludes: a need of the attester reruns -/

theorem joinInputs_congr {a b : List Task} (h : RejoinLe a b) (t : Task)
    (hids : ∀ id ∈ t.needs ++ implementationInputs a t, taskOf b id = taskOf a id) : joinInputs b t = joinInputs a t := by
  have hj : joinIds b t = joinIds a t := by
    unfold joinIds
    rw [implementationInputs_rej h t]
    exact List.filter_congr fun id hid => by rw [hids id hid]
  unfold joinInputs
  rw [hj]
  dsimp only
  congr 2
  apply forIn_congr_mem
  intro id hid r
  rw [hids id (List.mem_filter.mp hid).1]

/-- **The companion of `settle_rejoins_stale`**: the case it leaves out. A task of the settle's input (an attester
that implements nothing and is not on main, passed or waiting for its attestation, holding stale own evidence, as
`settle_rejoins_stale` reads it; or any other, as `OnMainRejoin.rejoin_waits_on_rerun_need` reads a task on main whose
join went stale), whose join is ready on the input but not after the first pass's rerun: some need of it is a done
tester that the same pass reruns (LEGION 2026-12-18 15:08Z (b)), and the settle's result holds that need running and
waiting for its join (a next move); the task's join is not ready there, so the settle leaves it waiting on that need.
Once the need passes again and the task's join is ready after the rerun, `settle_rejoins_stale` asks its join while its
evidence is stale. With `settle_rejoins_stale` this is the old statement on its old domain plus LEGION's (b);
`Faults/RerunNeed.lean` runs the case. The task's state is no hypothesis: the proof reads only its join. -/
theorem settle_waits_on_rerun_need (st : Stepping) (hN : (st.s.tasks.map (·.id)).Nodup) (ha : st.s.attests = true)
    (hlin : st.s.lingers = false) (j : Nat) (_hj : j < st.s.tasks.length)
    (hr : JoinReady st.s (st.s.tasks.getD j default))
    (hnr : ¬ JoinReady (rerunDone st).s (st.s.tasks.getD j default)) :
    ∃ n, n < st.s.tasks.length ∧
      (st.s.tasks.getD n default).id ∈ (st.s.tasks.getD j default).needs ++
        implementationInputs st.s.tasks (st.s.tasks.getD j default) ∧
      rerunsDone st.s (st.s.tasks.getD n default) = true ∧
      (settleAttestations st).s.tasks.getD n default = Rejoined (st.s.tasks.getD n default) ∧
      (Rejoined (st.s.tasks.getD n default)).state = TaskRunning ∧
      (Rejoined (st.s.tasks.getD n default)).wait = WaitJoin ∧
      ¬ JoinReady (settleAttestations st).s (st.s.tasks.getD j default) := by
  have hR := RerunDone.rerunDone_rej st hN
  have hNr : ((rerunDone st).s.tasks.map (·.id)).Nodup := by rw [RerunDone.rerunDone_ids]; exact hN
  -- some task of the attester's join was rerun
  have hex : ∃ n, n < st.s.tasks.length ∧
      (st.s.tasks.getD n default).id ∈ (st.s.tasks.getD j default).needs ++
        implementationInputs st.s.tasks (st.s.tasks.getD j default) ∧
      rerunsDone st.s (st.s.tasks.getD n default) = true := by
    refine Classical.byContradiction fun hno => hnr ?_
    unfold JoinReady at hr ⊢
    rw [joinInputs_congr hR.tasks _ fun id hid => ?_]
    · exact hr
    · unfold taskOf
      rw [taskIndex_ids (RerunDone.rerunDone_ids st) id]
      generalize hti : taskIndex st.s.tasks id = p
      obtain ⟨i, ok⟩ := p
      cases ok
      · rfl
      · dsimp only
        have hok' : (taskIndex st.s.tasks id).2 = true := by rw [hti]
        have hb := SettleFrame.taskIndex_bound hok'
        have hf := SettleFrame.taskIndex_found hok'
        rw [hti] at hb hf
        dsimp only at hb hf
        rcases RerunDone.rerunDone_task st hN i with h | ⟨hri, -, -⟩
        · rw [h]
        · exact (hno ⟨i, hb, by rw [hf]; exact hid, hri⟩).elim
  obtain ⟨n, hn, hid, hrn⟩ := hex
  have hrj : (rerunDone st).s.tasks.getD n default = Rejoined (st.s.tasks.getD n default) :=
    ((rerun_rejoins_done st hN ha hlin).choose_spec.2 n hn hrn).1
  have hp1 : (settlePassDone st).s.tasks.getD n default = Rejoined (st.s.tasks.getD n default) := by
    show (settlePass (rerunDone st)).s.tasks.getD n default = _
    rw [joins_pass (rerunDone st) hNr n (by rw [hrj]; rfl) (by rw [hrj]; rfl), hrj]
  have hset : (settleAttestations st).s.tasks.getD n default = Rejoined (st.s.tasks.getD n default) := by
    obtain ⟨k, -, hS, -, hfix⟩ := settle_repeats st hN
    cases k with
    | zero =>
      exfalso
      have hfix' : settlePassDone st = st := hfix
      rw [hfix'] at hp1
      have hd := ((RerunDone.rerunsDone_iff _ _).mp hrn).1
      have := congrArg Task.state hp1
      simp only [Rejoined] at this
      rw [hd] at this
      exact absurd this (by decide)
    | succ k =>
      rw [hS]
      show (passes k (settlePassDone st)).s.tasks.getD n default = _
      rw [RerunDone.joins_passes k (settlePassDone st) (RerunDone.passDone_ids st hN) n (by rw [hp1]; rfl)
        (by rw [hp1]; rfl), hp1]
  refine ⟨n, hn, hid, hrn, hset, rfl, rfl, fun hready => ?_⟩
  -- the need is in the attester's join, and the settle's result holds it rerun, so the join is not ready there
  have hNs : ((settleAttestations st).s.tasks.map (·.id)).Nodup := by
    rw [(settled_settle st hN).2.2.1]; exact hN
  have hns : n < (settleAttestations st).s.tasks.length := by
    rw [length_of_ids (settled_settle st hN).2.2.1]; exact hn
  have hidS : ((settleAttestations st).s.tasks.getD n default).id = (st.s.tasks.getD n default).id :=
    getD_id (settled_settle st hN).2.2.1 n
  have hpassed := joinInputs_passed _ _ hready ((st.s.tasks.getD n default).id) ?_
  · unfold taskOf at hpassed
    rw [← hidS, taskIndex_nodup hNs hns] at hpassed
    simp only [↓reduceIte] at hpassed
    rw [hset, rejoined_stepsPassed] at hpassed
    exact Bool.noConfusion hpassed
  · rcases List.mem_append.mp hid with h | h
    · exact List.mem_append_left _ h
    · exfalso
      have := mem_implementationInputs_implements h
      have hi := ((RerunDone.rerunsDone_iff _ _).mp hrn).2.1
      unfold taskOf at this
      rw [taskIndex_nodup hN hn] at this
      simp only [↓reduceIte] at this
      rw [hi] at this
      exact Bool.noConfusion this

/-- **(i)** After the settle of the attestations no attester that implements nothing, whose own work is not on main,
whose join is ready, and that passed past its first step or waits for its attestation where its work stands holds
stale own evidence for an input it reads: the settle's result is a fixpoint of its pass (`settle_fixpoint_parts`), and
the pass would rejoin it. -/
theorem settle_leaves_no_stale (st : Stepping) (hN : (st.s.tasks.map (·.id)).Nodup) (ha : st.s.attests = true)
    (hlin : st.s.lingers = false) (j : Nat) (hj : j < (settleAttestations st).s.tasks.length)
    (hi : implements ((settleAttestations st).s.tasks.getD j default) = false)
    (hmn : onMain ((settleAttestations st).s.tasks.getD j default) = false)
    (hjr : JoinReady (settleAttestations st).s ((settleAttestations st).s.tasks.getD j default))
    (hs : ((settleAttestations st).s.tasks.getD j default).state = TaskPassed ∧
        ((settleAttestations st).s.tasks.getD j default).«at» ≠ 0 ∨
      WaitsSettled (settleAttestations st).s ((settleAttestations st).s.tasks.getD j default))
    (hok : (stepAt ((settleAttestations st).s.tasks.getD j default)
      (firstAttesting ((settleAttestations st).s.tasks.getD j default))).2 = true) :
    ¬ HoldsStaleEvidence (settleAttestations st).s ((settleAttestations st).s.tasks.getD j default) := fun hst => by
  obtain ⟨k, -, hS, -, -⟩ := settle_repeats st hN
  have hNA : ((settleAttestations st).s.tasks.map (·.id)).Nodup := by rw [hS]; exact (passes_ids k st hN).1
  have hgA := passes_attests k st
  rw [← hS] at hgA
  obtain ⟨_, -, hR⟩ := pass_rejoins_stale (settleAttestations st) hNA (hgA.1.trans ha) (hgA.2.trans hlin)
  have h1 := (hR j hj hi hmn hjr hs hst hok).1
  rw [(settle_fixpoint_parts st hN).2] at h1
  exact rejoined_not_settled h1 (hs.imp (·.1) id)

/-- **(i), done attesters**: after the settle no done attester that implements nothing, whose join is ready and whose
first attesting place is on its line holds stale own evidence while its issue is in the workflow and no task of it
verifies, whether or not its own work is on main (LEGION 20:55Z, (a)): the settle's result is a fixpoint of the rerun
(`settle_fixpoint_parts`), which would take it. -/
theorem settle_leaves_no_stale_done (st : Stepping) (hN : (st.s.tasks.map (·.id)).Nodup) (ha : st.s.attests = true)
    (hlin : st.s.lingers = false) (j : Nat) (hj : j < (settleAttestations st).s.tasks.length)
    (hd : ((settleAttestations st).s.tasks.getD j default).state = TaskDone)
    (hi : implements ((settleAttestations st).s.tasks.getD j default) = false)
    (hjr : JoinReady (settleAttestations st).s ((settleAttestations st).s.tasks.getD j default))
    (hok : (stepAt ((settleAttestations st).s.tasks.getD j default)
      (firstAttesting ((settleAttestations st).s.tasks.getD j default))).2 = true)
    (ho : (settleAttestations st).s.outOfWorkflow = false)
    (hv : ∀ u ∈ (settleAttestations st).s.tasks, u.state ≠ TaskVerifying) :
    ¬ HoldsStaleEvidence (settleAttestations st).s ((settleAttestations st).s.tasks.getD j default) := fun hst => by
  have hNs : ((settleAttestations st).s.tasks.map (·.id)).Nodup := by
    rw [(settled_settle st hN).2.2.1]; exact hN
  obtain ⟨k, -, hS, -, -⟩ := settle_repeats st hN
  have hgA := passes_attests k st
  rw [← hS] at hgA
  have hr : rerunsDone (settleAttestations st).s ((settleAttestations st).s.tasks.getD j default) = true :=
    (RerunDone.rerunsDone_iff _ _).mpr ⟨hd, hi, hjr, hok, (ownEvidenceStale_iff _ _).mpr hst, ho, by
      cases h : (settleAttestations st).s.tasks.any (fun u => u.state == TaskVerifying)
      · rfl
      · obtain ⟨u, hu, hvu⟩ := List.any_eq_true.mp h
        simp only [beq_iff_eq] at hvu
        exact absurd hvu (hv u hu)⟩
  obtain ⟨_, -, hD⟩ := rerun_rejoins_done (settleAttestations st) hNs (hgA.1.trans ha) (hgA.2.trans hlin)
  have h := (hD j hj hr).1
  rw [(settle_fixpoint_parts st hN).1] at h
  have := congrArg Task.state h
  simp only [Rejoined] at this
  rw [hd] at this
  exact absurd this (by decide)

/-! ## (ii), the half about the predicate -/

/-- **(ii)** A current pass of an input at its current passed head is no stale row, in every state that keeps that row
and that head: the predicate turns true there again only through a new passed head of the input or a new row of the
attester, so the rerun the settle asks for it happens once per input per passed head. -/
theorem stale_once {s : State} {t : Task} {p : Int64} {id : String} (h : CurrentPass s t p id) :
    ∀ s' : State, evidenceOf s'.evidence id t.id p = evidenceOf s.evidence id t.id p →
      (taskOf s'.tasks id).1.passedHead = (taskOf s.tasks id).1.passedHead →
      ownEvidenceStaleAt s' t p id = false := by
  intro s' he hp
  obtain ⟨h1, h2, h3⟩ := h
  unfold ownEvidenceStaleAt
  rw [he, hp, h1, h2, h3]
  simp

/-! ## (b): the gate of a task off main a pass reads never opens on a tester the same pass reruns -/

theorem ids_ne {l : List Task} (hN : (l.map (·.id)).Nodup) {j k : Nat} (hj : j < l.length) (hk : k < l.length)
    (hjk : j ≠ k) : (l.getD k default).id ≠ (l.getD j default).id := fun h => by
  have h1 := taskIndex_nodup hN hj
  have h2 := taskIndex_nodup hN hk
  rw [h] at h2
  rw [h1] at h2
  exact hjk (congrArg Prod.fst h2)

theorem inputDone_rejoined (t : Task) : inputDone (Rejoined t) = false := by
  have h1 : (TaskRunning == TaskVerifying) = false := by decide
  have h2 : (TaskRunning == TaskDone) = false := by decide
  have h3 : (TaskRunning == TaskPassed) = false := by decide
  simp [inputDone, isDone, standsOnMain, stepsPassed, Rejoined, h1, h2, h3]

theorem onMain_doneOrSame {x y : Task} (h : DoneOrSame x y) : onMain y = onMain x := by
  rcases h with rfl | ⟨-, rfl⟩ <;> rfl

/-- **LEGION's (b), 2026-12-18 15:08Z.** In a pass of the settle, the gate of a merge (`GateOpensAt`, read on the stepping
the pass's loop holds when it reaches the merge) whose work is not on main never opens while another task is one the
pass's rerun takes: the rerun runs first (`settlePassDone`), the task it takes runs and waits for its join through the
pass (`joins_settleAt`), and the gate of a task off main needs every other task done or standing on main. A task on main
passes its gate whatever the other tasks (LEGION's decision of 2026-12-18 15:49Z, `mainGate`), so (b) reads the gate of
a task off main. -/
theorem gate_shut_on_rerun (st : Stepping) (hN : (st.s.tasks.map (·.id)).Nodup) (ha : st.s.attests = true)
    (hlin : st.s.lingers = false) (j k : Nat) (hj : j < st.s.tasks.length) (hk : k < st.s.tasks.length)
    (hjk : j ≠ k) (hr : rerunsDone st.s (st.s.tasks.getD k default) = true)
    (hm : onMain (st.s.tasks.getD j default) = false) :
    ¬ GateOpensAt (settleAt (rerunDone st) j) j := by
  have hNr : ((rerunDone st).s.tasks.map (·.id)).Nodup := by rw [RerunDone.rerunDone_ids]; exact hN
  obtain ⟨_, -, hD⟩ := rerun_rejoins_done st hN ha hlin
  have hRk := (hD k hk hr).1
  have hidsF : (finishAttested (rerunDone st)).s.tasks.map (·.id) = st.s.tasks.map (·.id) :=
    (whole_finishAttested _).1.2.2.1.trans (RerunDone.rerunDone_ids st)
  have hlenF : (finishAttested (rerunDone st)).s.tasks.length = st.s.tasks.length := length_of_ids hidsF
  obtain ⟨hInv, hJ⟩ := RerunDone.joins_settleAt (rerunDone st) hNr j (by omega)
  have hk1 : (settleAt (rerunDone st) j).s.tasks.getD k default = Rejoined (st.s.tasks.getD k default) := by
    rw [hJ k (by rw [hRk]; rfl) (by rw [hRk]; rfl), hRk]
  have hk2 : (finishAttested (settleAt (rerunDone st) j)).s.tasks.getD k default =
      Rejoined (st.s.tasks.getD k default) := by
    rw [← hk1]
    exact ((whole_finishAttested _).2 k).of_ne (by rw [hk1]; exact running_ne_passed')
  have hidsA : (finishAttested (settleAt (rerunDone st) j)).s.tasks.map (·.id) = st.s.tasks.map (·.id) :=
    (whole_finishAttested _).1.2.2.1.trans (hInv.1.2.2.1.trans (RerunDone.rerunDone_ids st))
  have hlenA := length_of_ids hidsA
  have hNA : ((finishAttested (settleAt (rerunDone st) j)).s.tasks.map (·.id)).Nodup := by rw [hidsA]; exact hN
  have hmA : onMain ((finishAttested (settleAt (rerunDone st) j)).s.tasks.getD j default) = false := by
    have e1 : onMain ((rerunDone st).s.tasks.getD j default) = onMain (st.s.tasks.getD j default) := by
      rcases RerunDone.rerunDone_task st hN j with h | ⟨-, -, h⟩
      · exact congrArg onMain h
      · exact (congrArg onMain h).trans rfl
    rw [onMain_doneOrSame ((whole_finishAttested (settleAt (rerunDone st) j)).2 j),
      onMain_doneOrSame (hInv.2 j (Nat.le_refl j)), onMain_doneOrSame ((whole_finishAttested (rerunDone st)).2 j), e1,
      hm]
  intro hopen
  unfold GateOpensAt GateOpen at hopen
  rcases hopen with ho | ⟨hall, -⟩
  · rw [hmA] at ho; exact Bool.false_ne_true ho
  have := hall _ (SettleStill.getD_mem (by rw [hlenA]; exact hk)) (ids_ne hNA (by rw [hlenA]; exact hj)
    (by rw [hlenA]; exact hk) hjk)
  rw [hk2, inputDone_rejoined] at this
  exact Bool.noConfusion this

/-! ## The statement before the first-start rule joined it -/

/-- `pass_rejoins_stale` as it read before the merge with LEGION's decision with CHECK of 2026-12-18 15:28Z (a task
before its first step waits for the engine's start): a passed attester at any place. -/
def PassRejoinsStaleAnyPlace : Prop :=
  ∀ st : Stepping, (st.s.tasks.map (·.id)).Nodup → st.s.attests = true → st.s.lingers = false →
    ∀ j, j < st.s.tasks.length →
      implements (st.s.tasks.getD j default) = false → onMain (st.s.tasks.getD j default) = false →
      JoinReady st.s (st.s.tasks.getD j default) →
      ((st.s.tasks.getD j default).state = TaskPassed ∨ WaitsSettled st.s (st.s.tasks.getD j default)) →
      HoldsStaleEvidence st.s (st.s.tasks.getD j default) →
      (stepAt (st.s.tasks.getD j default) (firstAttesting (st.s.tasks.getD j default))).2 = true →
      (settlePass st).s.tasks.getD j default = Rejoined (st.s.tasks.getD j default)

def firstStartImpl : LineStep :=
  { (default : LineStep) with phase := Implementing, role := Implementer, claim := "i", implements := true }
def firstStartTest : LineStep :=
  { (default : LineStep) with phase := Testing, role := Tester, claim := "t", attests := true }

/-- `a` implements, passed at `h1`; its tester `t`, passed at place `at`, its join current at `h1`, holds a pass of `a`
at `h0` (stale). -/
def firstStartCase (at' : Int64) : Stepping :=
  { s := { (default : State) with
      attests := true, runningAgentsKnown := true,
      tasks := [
        { (default : Task) with
          id := "a", line := [firstStartImpl], «at» := 1, state := TaskPassed, passedHead := "h1", joinedHead := "h1" },
        { (default : Task) with
          id := "t", line := [firstStartTest], «at» := at', state := TaskPassed, needs := ["a"], passedHead := "ht",
          joinedHead := "ht", joinedInputs := [{ key := "a", head := "h1" }] }],
      evidence := [{ (default : Attestation) with
        task := "a", attester := "t", position := 1, sourceHead := "h0", readHead := "ht", verdict := VerdictPass }] },
    effects := [], «at» := 300 }

/-- **The old statement is false on the combined copy.** At `firstStartCase 0`, `t` passed before its first step holds
stale evidence, its join ready and current, implementing nothing, off main; the pass leaves it, as LEGION's first-start
rule says. The control: at place 1 the pass rejoins it. -/
theorem first_start_counterexample :
    ¬ PassRejoinsStaleAnyPlace ∧
      (settlePass (firstStartCase 1)).s.tasks.getD 1 default =
        Rejoined ((firstStartCase 1).s.tasks.getD 1 default) := by
  refine ⟨fun h => ?_, by decide +kernel⟩
  have hj := h (firstStartCase 0) (by decide +kernel) rfl rfl 1 (by decide) (by decide +kernel) (by decide +kernel)
    (by unfold JoinReady; decide +kernel) (Or.inl (by decide +kernel))
    ((ownEvidenceStale_iff _ _).mp (by decide +kernel)) (by decide +kernel)
  have hn : (settlePass (firstStartCase 0)).s.tasks.getD 1 default ≠
      Rejoined ((firstStartCase 0).s.tasks.getD 1 default) := by
    decide +kernel
  exact hn hj

/--
info: 'Workflow.StaleEvidence.first_start_counterexample' depends on axioms: [propext, Classical.choice, Quot.sound]
-/
#guard_msgs in #print axioms first_start_counterexample

/-- info: 'Workflow.StaleEvidence.gate_shut_on_rerun' depends on axioms: [propext, Classical.choice, Quot.sound] -/
#guard_msgs in #print axioms gate_shut_on_rerun
/-- info: 'Workflow.StaleEvidence.ownEvidenceStale_iff' depends on axioms: [propext, Classical.choice, Quot.sound] -/
#guard_msgs in #print axioms ownEvidenceStale_iff
/-- info: 'Workflow.StaleEvidence.pass_rejoins_stale' depends on axioms: [propext, Classical.choice, Quot.sound] -/
#guard_msgs in #print axioms pass_rejoins_stale
/-- info: 'Workflow.StaleEvidence.settle_rejoins_stale' depends on axioms: [propext, Classical.choice, Quot.sound] -/
#guard_msgs in #print axioms settle_rejoins_stale
/-- info: 'Workflow.StaleEvidence.settle_leaves_no_stale' depends on axioms: [propext, Classical.choice, Quot.sound] -/
#guard_msgs in #print axioms settle_leaves_no_stale
/-- info: 'Workflow.StaleEvidence.stale_once' depends on axioms: [propext, Classical.choice, Quot.sound] -/
#guard_msgs in #print axioms stale_once
/-- info: 'Workflow.StaleEvidence.rerun_rejoins_done' depends on axioms: [propext, Classical.choice, Quot.sound] -/
#guard_msgs in #print axioms rerun_rejoins_done
/--
info: 'Workflow.StaleEvidence.settle_waits_on_rerun_need' depends on axioms: [propext, Classical.choice, Quot.sound]
-/
#guard_msgs in #print axioms settle_waits_on_rerun_need
/--
info: 'Workflow.StaleEvidence.settle_leaves_no_stale_done' depends on axioms: [propext, Classical.choice, Quot.sound]
-/
#guard_msgs in #print axioms settle_leaves_no_stale_done

end StaleEvidence

end Workflow
