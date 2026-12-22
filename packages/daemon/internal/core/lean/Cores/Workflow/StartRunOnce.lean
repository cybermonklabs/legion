import Cores.Workflow.StartRunFrame
import Cores.Workflow.Rows.StartsExact
import Cores.Workflow.StartMemberNotLost

/-!
# One run for each start handed to the core: the promotion's start (INFRA-3570 S2)

Admission's promotion of a mid-phase member hands its phase worker's start to the core (`StartPromotedWorker` →
`handOff`), and the fact's settle gives it (`giveStarts`): a `SettleStart` of the place, then the `Start`
(`AwaitAgent`), whose `owe_task` the carrier makes (`StartHandedStep` → `startOne` → `enter` → `startStep`, which
settles the place again and then inserts the run). The core's entry opens the run of that start. Today's admission
also opens a run of that place in the same fact, before the settle (`StartStepRecord`, `admit.go:4766`); the copy then
ends it as over at the settle, stopped, and owes its own start: two runs of one start, the double run of
`TestAHandedOverIssueEndsItsOldRun`.

The decision (option (a)): the caller opens no run of a start it hands the core; the core's entry opens it. Here:

- `owedRuns` and `withOwedRuns`: the run each `owe_task` of a step opens once carried (Go's `enter` → `startStep`),
  and the state with those runs beside the ones the step left open.
- `HandOffUnopened`: the input contract on runs at a hand-off: no run of the issue's generation is open at the handed
  start's task and place. Option (a) is what makes the loader hold it for a promotion: the re-admission raised the
  generation, so nothing of it ran at the place, and admission opens none.
- `handoff_opens_one_run`: a hand-off from a state with at most one open run per task, place and role
  (`OpenRunsApart`, the store's `step_starts_open_run`) and that contract leaves at most one run per task, place and
  role once its owes are carried; it opens at most one run at each place, of the start's task: at the start's place
  and role, or, at a task in a group of joined steps, at the place of each member it starts, with that member's role
  (CHECK, 2026-12-21 03:56Z). `handoff_opens_one_run_ungrouped` is its statement before groups, at a task in no group:
  one run in total, at the start's place and role. `HandOffWitness` is the group's hand-off that opens two runs, beside
  its control at a task in no group.
- `settle_start_clears`: the settle before a start leaves no open run at its place, so in the Go's order (settle,
  then the start) the core never holds two runs of a place. The cost falls on the settle: `settle_start_ends_none`,
  under the contract the settle ends no run of the issue's generation at that place, and `handoff_one_run` puts the
  Go's order together: one start, one run at each place (`handoff_one_run_ungrouped`: one run, at a task in no group).
- `CallerRunFault`: the state the contract excludes, today's engine (the caller's run open at the place, generation
  and role): the hand-off alone leaves two runs at that place, and in the Go's order the settle ends the caller's run
  stopped and the core owes a second start. `handoff_needs_the_contract` is the statement without the contract,
  refuted there; its control is the same promotion with no run open (`unopened_holds`, `unopened_by_theorem`).
- `PromotionStart.starts_once`: the table case of the promotion's start under (a): the member admitted again with its
  old generation's run still open; the settle ends that run alone (generation 2), the hand-off owes the implementer's
  start at the role's next entry, and the carrier's settle ends nothing.
-/

namespace Workflow

/-! ## The runs a step's owes open -/

/-- The run the carrier of `g`, an `owe_task`, opens at generation `G`: its task, place, role, claim and entry
(`enter` → `startStep`, with `record.RunEntry{Entry: entry}`). -/
def runOfOwe (G : Int64) (g : Effect) : OpenRun :=
  { generation := G, task := g.owe.task, place := g.owe.place, role := g.owe.role, claim := g.owe.claim,
    entry := g.owe.entry, retroOpen := false }

/-- An owe whose carrier opens a run: an `owe_task` that is not a resend. -/
def opensRun (g : Effect) : Bool := g.kind == EffectOweTask && !g.owe.resent

/-- The runs the owes of `effs` open, at `s`'s generation. -/
def owedRuns (s : State) (effs : List Effect) : List OpenRun := (effs.filter opensRun).map (runOfOwe s.generation)

/-- The state a step leaves once its owes are carried: the runs it left open and the run of each start it owes. -/
def withOwedRuns (s : State) (out : State × List Effect) : State :=
  { out.1 with openRuns := out.1.openRuns ++ owedRuns s out.2 }

/-- The input contract on runs at a hand-off: no run of the issue's generation is open at the handed start's task and
place. The run of a start the engine hands the core is the core's entry's to open, never its caller's. -/
def HandOffUnopened (s : State) (start : Owe) : Prop :=
  ∀ r ∈ s.openRuns, r.generation = s.generation → r.task = start.task → r.place = start.place → False

instance (s : State) (start : Owe) : Decidable (HandOffUnopened s start) := by
  unfold HandOffUnopened; infer_instance

namespace RunOnce

open Rows

set_option linter.unusedSimpArgs false

/-- An `owe_task` of another task, place or role than `id`, `place` and `role`. -/
def stray (id : String) (place : Int64) (role : String) (g : Effect) : Bool :=
  g.kind == EffectOweTask && !(g.owe.task == id && g.owe.place == place && g.owe.role == role)

theorem stray_moot (id : String) (place : Int64) (role : String) :
    ∀ e : Effect, e.kind = EffectMoot → stray id place role e = false := by
  intro e h; simp [stray, h, EffectMoot, EffectOweTask]

theorem opensRun_moot : ∀ e : Effect, e.kind = EffectMoot → opensRun e = false := by
  intro e h; simp [opensRun, h, EffectMoot, EffectOweTask]

/-- Reads `stray` and `opensRun` of a literal effect field by field. -/
macro "stray_kinds" : tactic =>
  `(tactic| simp (config := { decide := true }) only [stray, opensRun, EffectNotice, EffectMoot, EffectOpen,
    EffectOweTask, EffectAwaitAgent, EffectAwaitChildren, EffectTakeMerge, EffectTellCloseHolds, EffectEndStep,
    EffectClose, String.reduceBEq, String.reduceBNe, count_mk, beq_self_eq_true, Bool.or_true, Bool.true_or,
    Bool.and_true, Bool.or_false, Bool.false_or, Bool.and_false, Bool.false_and, Bool.true_and, Bool.false_eq_true,
    Bool.not_true, Bool.not_false, ↓reduceIte, Nat.add_zero, and_false, false_and, and_true, true_and, ite_self])

theorem stray_owe (id : String) (place : Int64) (role : String) (st : Stepping) (kind : EffectKind) (o : Owe) :
    count (stray id place role) (owe st kind o) =
      count (stray id place role) st + (if stray id place role { (default : Effect) with kind, owe := o } then 1 else 0) := by
  simp only [count, owe, emit, List.countP_append, List.countP_singleton]
  stray_kinds
  rfl

theorem stray_takeMerge (id : String) (place : Int64) (role : String) (st : Stepping) (t : Task) (step : LineStep)
    (claim : String) (ended : Notice) :
    count (stray id place role) (takeMerge st t step claim ended) = count (stray id place role) st := by
  unfold takeMerge
  simp only [Id.run_bind, Id.run_pure, id_pure, id_run, id_bind, count_emit, count_forget, count_mk, count_tellEnded]
  stray_kinds

set_option maxHeartbeats 4000000 in
/-- An entry owes no start but its task's at its place and role. -/
theorem stray_enterReady (st : Stepping) (t : Task) (step : LineStep) (claim : String) (mb : Bool) (c : Handoff)
    (reason : String) (ended : Notice) (fromAgent : Bool) (failed : FailedInput) :
    count (stray t.id t.«at» step.role) (enterReady st t step claim mb c reason ended fromAgent failed) =
      count (stray t.id t.«at» step.role) st := by
  have htm := fun x => stray_takeMerge t.id t.«at» step.role x t step claim ended
  have hmo := fun x m b => count_mootOwed (stray t.id t.«at» step.role) (stray_moot _ _ _) x m b
  have hma := fun x k b => count_mootAgentTask (stray t.id t.«at» step.role) (stray_moot _ _ _) x k b
  have hmm := fun x k p b => count_mootAgentMember (stray t.id t.«at» step.role) (stray_moot _ _ _) x k p b
  cases fromAgent
  all_goals
    unfold enterReady
    simp only [Id.run_bind, Id.run_pure, id_pure, id_run, id_bind, count_ite_emit', count_ite_emit_id', count_ite,
      count_ite', count_emit, count_tellEnded, count_forget, count_remember, count_rememberHeld, hmo, hma, hmm,
      stray_owe, count_mk, htm, Bool.not_false, Bool.not_true, Bool.false_eq_true, ↓reduceIte]
    stray_kinds
    repeat' split
    all_goals first | rfl | omega | simp_all

/-- A held start's wait owes nothing: no effect of it opens a run. -/
theorem opens_held (s : State) (at_ : Core.Time) (start : Owe) (ti : Nat) (step : LineStep) (since : Core.Time) :
    count opensRun (AwaitAgentRepeat.held s at_ start ti step since) = 0 := by
  have hma := fun x k b => count_mootAgentTask opensRun opensRun_moot x k b
  have hmo := fun x m b => count_mootOwed opensRun opensRun_moot x m b
  unfold AwaitAgentRepeat.held waitAgent
  simp only [Id.run_bind, Id.run_pure, id_pure, id_run, id_bind, count_emit, count_mk, hma, count_forget, hmo]
  stray_kinds
  rfl

theorem pairwise_of_length_le_one {α : Type} {R : α → α → Prop} : ∀ {l : List α}, l.length ≤ 1 → l.Pairwise R
  | [], _ => List.Pairwise.nil
  | [_], _ => List.pairwise_singleton _ _
  | _ :: _ :: _, h => by simp at h

/-- The runs a step left open beside the runs its owes open, apart from one another and from every run of the
generation left open at their task and place, are apart where the runs left open are. -/
theorem apart_owed {s : State} {out : State × List Effect} (hap : OpenRunsApart out.1)
    (hpw : (owedRuns s out.2).Pairwise (fun a b => ¬ (a.task = b.task ∧ a.place = b.place ∧ a.role = b.role)))
    (hg : out.1.generation = s.generation)
    (hx : ∀ a ∈ out.1.openRuns, ∀ b ∈ owedRuns s out.2, a.generation = s.generation →
      ¬ (a.task = b.task ∧ a.place = b.place)) :
    OpenRunsApart (withOwedRuns s out) := by
  unfold OpenRunsApart at hap ⊢
  show ((out.1.openRuns ++ owedRuns s out.2).filter _).Pairwise _
  rw [List.filter_append, List.pairwise_append]
  refine ⟨hap, hpw.filter _, ?_⟩
  intro a ha b hb hab
  have ha' := List.mem_filter.1 ha
  have hgen : a.generation = s.generation := by
    have h2 := ha'.2
    simp only [Bool.and_eq_true, beq_iff_eq] at h2
    rw [← hg]
    exact h2.1
  exact hx a ha'.1 b (List.mem_filter.1 hb).1 hgen ⟨hab.1, hab.2.1⟩

/-- Runs at most one at each place are apart. -/
theorem pairwise_apart_of_place : ∀ (l : List OpenRun), (∀ p, (l.filter (·.place == p)).length ≤ 1) →
    l.Pairwise (fun a b => ¬ (a.task = b.task ∧ a.place = b.place ∧ a.role = b.role))
  | [], _ => List.Pairwise.nil
  | a :: l, h => by
    refine List.Pairwise.cons (fun b hb hab => ?_) (pairwise_apart_of_place l fun p => Nat.le_trans ?_ (h p))
    · have h1 := h a.place
      rw [List.filter_cons] at h1
      simp only [beq_self_eq_true, ↓reduceIte, List.length_cons] at h1
      have h2 := List.length_pos_of_mem (List.mem_filter.2 ⟨hb, by simp [hab.2.1]⟩ :
        b ∈ l.filter (·.place == a.place))
      omega
    · rw [List.filter_cons]
      split <;> simp

/-- The runs a step's owes open at a place, where each `owe_task` that opens a run is of task `id`: at most its
starts of `id` at that place. -/
theorem owedRuns_place_le (s : State) (id : String) (p : Int64) :
    ∀ effs : List Effect, (∀ g ∈ effs, opensRun g = true → g.owe.task = id) →
      ((owedRuns s effs).filter (·.place == p)).length ≤ effs.countP (startAt (id, p))
  | [], _ => by simp [owedRuns]
  | g :: l, h => by
    have ih := owedRuns_place_le s id p l fun x hx => h x (List.mem_cons_of_mem _ hx)
    have hg := h g List.mem_cons_self
    have hc : l.countP (startAt (id, p)) ≤ (g :: l).countP (startAt (id, p)) := by
      rw [List.countP_cons]
      split <;> omega
    unfold owedRuns at ih ⊢
    by_cases ho : opensRun g = true
    · by_cases hp : g.owe.place = p
      · have hk : g.kind = EffectOweTask := by
          simp only [opensRun, Bool.and_eq_true, beq_iff_eq] at ho
          exact ho.1
        have hs : startAt (id, p) g = true := by simp [startAt, hk, hg ho, hp]
        have hcount : (g :: l).countP (startAt (id, p)) = l.countP (startAt (id, p)) + 1 := by
          rw [List.countP_cons]
          simp [hs]
        have hq : ((runOfOwe s.generation g).place == p) = true := by simp [runOfOwe, hp]
        simp only [List.filter_cons, ho, ↓reduceIte, List.map_cons, hq, List.length_cons, hcount]
        omega
      · have hq : ((runOfOwe s.generation g).place == p) = false := by simp [runOfOwe, hp]
        simp only [List.filter_cons, ho, ↓reduceIte, List.map_cons, hq, Bool.false_eq_true]
        omega
    · have ho' : opensRun g = false := by simpa using ho
      simp only [List.filter_cons, ho', Bool.false_eq_true, ↓reduceIte]
      omega

/-! ## A group's hand-off: the owes of its members -/

/-- A member with a run of the generation open at its place is started (`memberStarted`). -/
theorem memberStarted_of_open {s : State} {t : Task} {p : Int64}
    (h : ∃ u ∈ s.openRuns, u.task = t.id ∧ u.place = p ∧ u.generation = s.generation) :
    memberStarted s t p = true := by
  obtain ⟨u, hu, ht, hp, hg⟩ := h
  have hw : (s.openRuns.any fun u => u.task == t.id && u.place == p && u.generation == s.generation) = true :=
    List.any_eq_true.2 ⟨u, hu, by simp [ht, hp, hg]⟩
  simp [memberStarted, memberHasOtherStart, hw]

/-- The member pass keeps a run that survived retirement. It owes or holds no second start at that place. -/
theorem handMembers_open_count (ti : Nat) (start : Owe) (p : Int64) :
    ∀ (ps : List Int64) (st : Stepping), (∀ q ∈ ps, isStepPlace (st.s.tasks.getD ti default) q = true) →
      (∃ u ∈ st.s.openRuns, u.task = (st.s.tasks.getD ti default).id ∧ u.place = p ∧
        u.generation = st.s.generation) →
      Rows.count (startAt ((st.s.tasks.getD ti default).id, p)) (handMembers ti start ps st) ≤
        Rows.count (startAt ((st.s.tasks.getD ti default).id, p)) st
  | [], _, _, _ => Nat.le_refl _
  | q :: ps, st, hsp, hu => by
    have hsp' : ∀ x ∈ ps, isStepPlace (st.s.tasks.getD ti default) x = true :=
      fun x hx => hsp x (List.mem_cons_of_mem _ hx)
    have hstarted : memberStarted st.s (st.s.tasks.getD ti default) p = true := memberStarted_of_open hu
    simp only [handMembers]
    split
    · exact handMembers_open_count ti start p ps st hsp' hu
    · rename_i hq
      have hqp : q ≠ p := fun h => hq (by rw [h]; exact hstarted)
      have hm := Rows.enterMember_tasks st (st.s.tasks.getD ti default) q start.movedBack start.report start.reason
        default true start.failed (hsp q List.mem_cons_self)
      have hA := HandGroup.enterMember_adds st (st.s.tasks.getD ti default) q start.movedBack start.report
        start.reason default true start.failed (hsp q List.mem_cons_self)
      have hu' : ∃ u ∈ (enterMember st (st.s.tasks.getD ti default) q start.movedBack start.report start.reason
            default true start.failed).s.openRuns,
          u.task = ((enterMember st (st.s.tasks.getD ti default) q start.movedBack start.report start.reason
            default true start.failed).s.tasks.getD ti default).id ∧ u.place = p ∧
          u.generation = (enterMember st (st.s.tasks.getD ti default) q start.movedBack start.report start.reason
            default true start.failed).s.generation := by
        rw [hm, hA.2.1, hA.2.2.2.2.1]
        exact hu
      have ih := handMembers_open_count ti start p ps (enterMember st (st.s.tasks.getD ti default) q start.movedBack
        start.report start.reason default true start.failed) (by rw [hm]; exact hsp') hu'
      rw [hm] at ih
      have he := count_startAt_enterMember ((st.s.tasks.getD ti default).id, p) st (st.s.tasks.getD ti default) q
        start.movedBack start.report start.reason default true start.failed
      have hb : ((st.s.tasks.getD ti default).id == ((st.s.tasks.getD ti default).id, p).1 &&
          q == ((st.s.tasks.getD ti default).id, p).2) = false := by
        simp [hqp]
      exact Nat.le_trans ih (le_of_ind_false he hb)

/-- An `owe_task` whose role is not the role of `T`'s step at its place. -/
def badRole (T : Task) (f : Effect) : Bool :=
  f.kind == EffectOweTask && f.owe.role != (stepAt T f.owe.place).1.role

theorem badRole_moot (T : Task) : ∀ f : Effect, f.kind = EffectMoot → badRole T f = false := by
  intro f h; simp [badRole, h, EffectMoot, EffectOweTask]

theorem count_badRole_owe (T : Task) (st : Stepping) (o : Owe) :
    Rows.count (badRole T) (owe st EffectOweTask o) =
      Rows.count (badRole T) st + (if (o.role != (stepAt T o.place).1.role) = true then 1 else 0) := by
  simp only [Rows.count, owe, emit, List.countP_append, List.countP_singleton, badRole]
  simp (config := { decide := true }) [EffectOpen, EffectOweTask]

theorem count_badRole_waitMember (T : Task) (st : Stepping) (t : Task) (place : Int64) (step : LineStep)
    (start : Owe) (since : Core.Time) :
    Rows.count (badRole T) (waitMember st t place step start since) = Rows.count (badRole T) st := by
  have := Rows.count_mootAgentMember (badRole T) (badRole_moot T) st t.id place Core.EntrySuperseded
  unfold waitMember
  simp only [Id.run_bind, Id.run_pure, id_pure, id_run, Rows.count, emit, List.countP_append,
    List.countP_singleton, badRole]
  simp only [Rows.count] at this
  simp (config := { decide := true }) [EffectOpen, EffectOweTask, EffectAwaitAgent, this]

set_option maxHeartbeats 2000000 in
/-- A member's entry at a step that is no merge owes its start with the role of the step at its place. -/
theorem count_badRole_enterReady (T : Task) (q : Int64) (st : Stepping) (claim : String) (mb : Bool) (c : Handoff)
    (reason : String) (ended : Notice) (fromAgent : Bool) (failed : FailedInput)
    (hm : (stepAt T q).1.phase ≠ Merging) :
    Rows.count (badRole T) (enterReady st (memberView T q) (stepAt T q).1 claim mb c reason ended fromAgent failed) =
      Rows.count (badRole T) st := by
  have hm' : ((stepAt T q).1.phase == Merging) = false := by simpa using hm
  have hmo := badRole_moot T
  unfold enterReady
  simp only [Id.run_bind, Id.run_pure, id_pure, id_run, id_bind, hm', Bool.false_and, Bool.false_eq_true,
    ↓reduceIte, Rows.count_ite, Rows.count_ite', Rows.count_emit, Rows.count_tellEnded, Rows.count_forget,
    Rows.count_remember, Rows.count_rememberHeld, Rows.count_mootOwed _ hmo, Rows.count_mootAgentTask _ hmo,
    Rows.count_mootAgentMember _ hmo, Rows.count_mk, count_badRole_owe, ite_self]
  simp (config := { decide := true }) only [badRole, memberView, bne_self_eq_false, EffectNotice, EffectOweTask,
    String.reduceBEq, Bool.false_and, Bool.and_false, Bool.false_eq_true, ↓reduceIte, Nat.add_zero, ite_self]
  repeat' split
  all_goals first | omega | rfl | (simp_all; done)

theorem count_badRole_enterMember (st : Stepping) (T : Task) (q : Int64) (mb : Bool) (c : Handoff)
    (reason : String) (told : Notice) (fa : Bool) (fd : FailedInput) (hm : (stepAt T q).1.phase ≠ Merging) :
    Rows.count (badRole T) (enterMember st T q mb c reason told fa fd) = Rows.count (badRole T) st := by
  have hr : ∀ (x : Stepping) (claim : String),
      Rows.count (badRole T) (enterReady x (memberView T q) (stepAt T q).1 claim mb c reason told fa fd) =
        Rows.count (badRole T) x := fun x claim =>
    count_badRole_enterReady T q x claim mb c reason told fa fd hm
  have hmo := fun x m b => Rows.count_mootOwed (badRole T) (badRole_moot T) x m b
  have hwm := fun x step start since => count_badRole_waitMember T x T q step start since
  unfold enterMember
  simp only [Id.run_bind, Id.run_pure, id_pure, id_run]
  simp only [Rows.count_ite, Rows.count_ite', Rows.count_emit, Rows.count_tellEnded, Rows.count_mk, hmo, hwm, hr,
    Rows.count_mootAgentMember _ (badRole_moot T)]
  simp (config := { decide := true }) only [badRole, EffectNotice, EffectOweTask, String.reduceBEq, Bool.false_and,
    Bool.false_eq_true, and_false, ↓reduceIte, Nat.add_zero]
  repeat' split
  all_goals first | omega | rfl | (simp_all; done)

theorem count_badRole_handMembers (ti : Nat) (start : Owe) :
    ∀ (ps : List Int64) (st : Stepping), (∀ q ∈ ps, isStepPlace (st.s.tasks.getD ti default) q = true) →
      Rows.count (badRole (st.s.tasks.getD ti default)) (handMembers ti start ps st) =
        Rows.count (badRole (st.s.tasks.getD ti default)) st
  | [], _, _ => rfl
  | q :: ps, st, hsp => by
    have hsp' : ∀ x ∈ ps, isStepPlace (st.s.tasks.getD ti default) x = true :=
      fun x hx => hsp x (List.mem_cons_of_mem _ hx)
    simp only [handMembers]
    split
    · exact count_badRole_handMembers ti start ps st hsp'
    · have hm := Rows.enterMember_tasks st (st.s.tasks.getD ti default) q start.movedBack start.report start.reason
        default true start.failed (hsp q List.mem_cons_self)
      have ih := count_badRole_handMembers ti start ps (enterMember st (st.s.tasks.getD ti default) q start.movedBack
        start.report start.reason default true start.failed) (by rw [hm]; exact hsp')
      rw [hm] at ih
      rw [ih]
      exact count_badRole_enterMember st _ q _ _ _ _ _ _ (isStepPlace_eq_true (hsp q List.mem_cons_self)).2.2

/-- A group's hand-off from a stepping that emitted nothing makes no start of a task and place that is not one of
its task's members. -/
theorem handGroup_count_other (s : State) (at_ : Core.Time) (ti : Nat) (start : Owe) (k : String × Int64)
    (hsp : ∀ q ∈ groupOf (s.tasks.getD ti default), isStepPlace (s.tasks.getD ti default) q = true)
    (hk : ¬ ((s.tasks.getD ti default).id = k.1 ∧ k.2 ∈ groupOf (s.tasks.getD ti default))) :
    Rows.count (startAt k) (handGroup { s, effects := [], «at» := at_ } ti start) = 0 := by
  let st : Stepping := { s, effects := [], «at» := at_ }
  let t := s.tasks.getD ti default
  let places := groupOf t
  let pre := handGroupPreflight st t places
  have hpre := HandGroup.handGroupPreflight_retires st t places
  have ht : pre.s.tasks = s.tasks := by simpa only using congrArg State.tasks hpre.state
  have hc : Rows.count (startAt k) pre = 0 := hpre.count _ (startAt_moot k)
    (fun f h => by simp [startAt, h, EffectEndStep, EffectAwaitAgent, EffectOweTask])
  have key : ∀ (start' : Owe) (cy : List GroupReport),
      Rows.count (startAt k) (handMembers ti start' places { pre with carry := cy }) = 0 := by
    intro start' cy
    let launch := { pre with carry := cy }
    have ht' : launch.s.tasks = s.tasks := ht
    have h := (count_startAt_handMembers k ti start' places launch (groupOf_nodup t)
      (by rw [ht']; exact hsp)).1 (by rw [ht']; exact hk)
    change _ ≤ Rows.count (startAt k) pre at h
    rw [hc] at h
    exact Nat.le_zero.mp h
  simp only [handGroup, Rows.count, HandGroup.clearOwedHandOffWait_effects]
  exact key _ _

/-- A member whose current run survives the hand-off does not get a second start at that place. -/
theorem handGroup_count_open (s : State) (at_ : Core.Time) (ti : Nat) (start : Owe) (p : Int64)
    (hsp : ∀ q ∈ groupOf (s.tasks.getD ti default), isStepPlace (s.tasks.getD ti default) q = true)
    (hu : ∃ u ∈ (handGroup { s, effects := [], «at» := at_ } ti start).s.openRuns,
      u.task = (s.tasks.getD ti default).id ∧ u.place = p ∧ u.generation = s.generation) :
    Rows.count (startAt ((s.tasks.getD ti default).id, p)) (handGroup { s, effects := [], «at» := at_ } ti start) =
      0 := by
  let st : Stepping := { s, effects := [], «at» := at_ }
  let t := s.tasks.getD ti default
  let places := groupOf t
  let pre := handGroupPreflight st t places
  let start' := if start.report == default && start.groupReports.isEmpty then
    { start with report := completedWork pre.s t } else start
  let launch := { pre with carry := start'.groupReports }
  let members := handMembers ti start' places launch
  let out := clearOwedHandOffWait { members with carry := [] } ti pre.effects.length
  have hpre := HandGroup.handGroupPreflight_retires st t places
  have ht : launch.s.tasks = s.tasks := by simpa only using congrArg State.tasks hpre.state
  have hg : launch.s.generation = s.generation := by simpa only using congrArg State.generation hpre.state
  have hsp' : ∀ q ∈ places, isStepPlace (launch.s.tasks.getD ti default) q = true := by
    rw [ht]
    exact hsp
  have hout : (handGroup st ti start).out = out.out := HandGroup.handGroup_out st ti start
  have hstate : (handGroup st ti start).s = out.s := congrArg Prod.fst hout
  have hr : out.s.openRuns = launch.s.openRuns := by
    change (clearOwedHandOffWait { members with carry := [] } ti pre.effects.length).s.openRuns = _
    have hm : members.s.openRuns = launch.s.openRuns :=
      (HandGroup.handMembers_adds ti start' places launch hsp').2.1
    unfold clearOwedHandOffWait
    dsimp only
    split <;> exact hm
  have hu' : ∃ u ∈ launch.s.openRuns, u.task = (launch.s.tasks.getD ti default).id ∧
      u.place = p ∧ u.generation = launch.s.generation := by
    obtain ⟨u, hmem, hut, hup, hug⟩ := hu
    change u ∈ (handGroup st ti start).s.openRuns at hmem
    rw [hstate, hr] at hmem
    exact ⟨u, hmem, by rw [ht]; exact hut, hup, hug.trans hg.symm⟩
  have hc : Rows.count (startAt (t.id, p)) launch = 0 := by
    change Rows.count (startAt (t.id, p)) pre = 0
    exact hpre.count _ (startAt_moot _) (fun f h => by
      simp [startAt, h, EffectEndStep, EffectAwaitAgent, EffectOweTask])
  have hm := handMembers_open_count ti start' p places launch hsp' hu'
  rw [ht] at hm
  have he : (handGroup st ti start).effects = members.effects :=
    (congrArg Prod.snd hout).trans (HandGroup.clearOwedHandOffWait_effects _ _ _)
  change ((handGroup st ti start).effects.countP (startAt (t.id, p))) = 0
  rw [he]
  exact Nat.le_zero.mp (hm.trans hc.le)

/-- A group's hand-off from a stepping that emitted nothing owes each start with the role of the step at its place. -/
theorem handGroup_badRole (s : State) (at_ : Core.Time) (ti : Nat) (start : Owe)
    (hsp : ∀ q ∈ groupOf (s.tasks.getD ti default), isStepPlace (s.tasks.getD ti default) q = true) :
    Rows.count (badRole (s.tasks.getD ti default)) (handGroup { s, effects := [], «at» := at_ } ti start) = 0 := by
  let st : Stepping := { s, effects := [], «at» := at_ }
  let t := s.tasks.getD ti default
  let places := groupOf t
  let pre := handGroupPreflight st t places
  have hpre := HandGroup.handGroupPreflight_retires st t places
  have ht : pre.s.tasks = s.tasks := by simpa only using congrArg State.tasks hpre.state
  have hc : Rows.count (badRole t) pre = 0 := hpre.count _ (badRole_moot t)
    (fun f h => by simp [badRole, h, EffectEndStep, EffectOweTask])
  have key : ∀ (start' : Owe) (cy : List GroupReport),
      Rows.count (badRole t) (handMembers ti start' places { pre with carry := cy }) = 0 := by
    intro start' cy
    let launch := { pre with carry := cy }
    have ht' : launch.s.tasks = s.tasks := ht
    have h := count_badRole_handMembers ti start' places launch (by rw [ht']; exact hsp)
    rw [ht'] at h
    exact h.trans hc
  simp only [handGroup, Rows.count, HandGroup.clearOwedHandOffWait_effects]
  exact key _ _

/-- Each `owe_task` is of the handed task at a member's place and role. No run of that generation survives at the
place of the owe, and there is at most one start per place. -/
theorem handGroup_owes (s : State) (at_ : Core.Time) (ti : Nat) (start : Owe)
    (hsp : ∀ q ∈ groupOf (s.tasks.getD ti default), isStepPlace (s.tasks.getD ti default) q = true) :
    (∀ g ∈ (handGroup { s, effects := [], «at» := at_ } ti start).effects, g.kind = EffectOweTask →
      g.owe.task = (s.tasks.getD ti default).id ∧ g.owe.place ∈ groupOf (s.tasks.getD ti default) ∧
      g.owe.role = (stepAt (s.tasks.getD ti default) g.owe.place).1.role ∧
      ∀ u ∈ (handGroup { s, effects := [], «at» := at_ } ti start).s.openRuns,
        u.generation = s.generation → ¬ (u.task = g.owe.task ∧ u.place = g.owe.place)) ∧
    ∀ p, (handGroup { s, effects := [], «at» := at_ } ti start).effects.countP
      (startAt ((s.tasks.getD ti default).id, p)) ≤ 1 := by
  refine ⟨fun g hg hk => ?_, fun p => count_startAt_handGroup _ _ ti start (by rfl)⟩
  have hs : startAt (g.owe.task, g.owe.place) g = true := by simp [startAt, hk]
  have hpos : 0 < (handGroup { s, effects := [], «at» := at_ } ti start).effects.countP
      (startAt (g.owe.task, g.owe.place)) := by
    first | exact List.countP_pos_iff.2 ⟨g, hg, hs⟩ | exact List.countP_pos.2 ⟨g, hg, hs⟩
  have hin : (s.tasks.getD ti default).id = g.owe.task ∧ g.owe.place ∈ groupOf (s.tasks.getD ti default) := by
    by_cases hn : (s.tasks.getD ti default).id = g.owe.task ∧ g.owe.place ∈ groupOf (s.tasks.getD ti default)
    · exact hn
    · exact absurd (handGroup_count_other s at_ ti start (g.owe.task, g.owe.place) hsp hn)
        (Nat.pos_iff_ne_zero.1 hpos)
  refine ⟨hin.1.symm, hin.2, ?_, fun u hu hgen hut => ?_⟩
  · have h0 := List.countP_eq_zero.1 (handGroup_badRole s at_ ti start hsp) g hg
    simpa [badRole, hk] using h0
  · rw [← hin.1] at hpos
    exact absurd (handGroup_count_open s at_ ti start g.owe.place hsp
      ⟨u, hu, hut.1.trans hin.1.symm, hut.2, hgen⟩) (Nat.pos_iff_ne_zero.1 hpos)

end RunOnce

open RunOnce Rows

/-- A hand-off from a state with at most one open run per task, place and role, whose handed start has no run of the
issue's generation open at its task and place (`HandOffUnopened`), leaves at most one run per task, place and role
once its owes are carried: it opens at most one run at each place, of the start's task, at the start's place and
role, or, at a task in a group of joined steps, at the place of each member it starts, with that member's role. -/
theorem handoff_opens_one_run (s : State) (e : Event) (he : e.kind = EventAwaitAgent) (hap : OpenRunsApart s)
    (hu : HandOffUnopened s e.agentStart) :
    OpenRunsApart (withOwedRuns s (step s e)) ∧
      (∀ p, ((owedRuns s (step s e).2).filter (·.place == p)).length ≤ 1) ∧
      ∀ r ∈ owedRuns s (step s e).2,
        r.generation = s.generation ∧ r.task = e.agentStart.task ∧
          (r.place = e.agentStart.place ∧ r.role = e.agentStart.role ∨
            grouped (s.tasks.getD (taskIndex s.tasks e.agentStart.task).1 default) = true ∧
              r.place ∈ groupOf (s.tasks.getD (taskIndex s.tasks e.agentStart.task).1 default) ∧
              r.role = (stepAt (s.tasks.getD (taskIndex s.tasks e.agentStart.task).1 default) r.place).1.role) := by
  rw [step_awaitAgent_eq he]
  have h0 : Rf s.openRuns s.generation { s, effects := [], «at» := e.«at» } := rf_init s e.«at»
  rcases AwaitAgentRepeat.awaitAgent_cases s e.«at» e.agentStart with h | ⟨ti, stp, hT, -, -, -, h⟩ |
      ⟨ti, stp, since, -, -, -, h⟩ | ⟨ti, stp, hT, hg, h⟩ <;> rw [h]
  · refine ⟨?_, by simp [owedRuns], by simp [owedRuns]⟩
    simpa [withOwedRuns, owedRuns] using hap
  · -- the free start: one owe, at the start's task, place and role
    have hid : (s.tasks.getD ti default).id = e.agentStart.task := by
      have hf := C5Frames.taskIndex_found (show (taskIndex s.tasks e.agentStart.task).2 = true by rw [hT.1])
      rw [hT.1] at hf
      exact hf.2.2
    have hat : (s.tasks.getD ti default).«at» = e.agentStart.place := hT.2.2.1
    have hrole : stp.role = e.agentStart.role := hT.2.2.2.2.1
    have hrf : Rf s.openRuns s.generation (AwaitAgentRepeat.owes s e.«at» e.agentStart ti stp) :=
      Rf.clearOwedHandOffWait
        (rf_update (Rf.enterReady (st := { s, effects := [], «at» := e.«at», carry := e.agentStart.groupReports }) h0))
    have hstray : count (stray (s.tasks.getD ti default).id (s.tasks.getD ti default).«at» stp.role)
        (AwaitAgentRepeat.owes s e.«at» e.agentStart ti stp) = 0 := by
      have hc := stray_enterReady { s, effects := [], «at» := e.«at», carry := e.agentStart.groupReports }
        (s.tasks.getD ti default) stp e.agentStart.claim e.agentStart.movedBack e.agentStart.report
        e.agentStart.reason default true e.agentStart.failed
      simpa only [AwaitAgentRepeat.owes, count, HandGroup.clearOwedHandOffWait_effects, List.countP_nil] using hc
    have hstarts : (out0 : Stepping) → out0 = AwaitAgentRepeat.owes s e.«at» e.agentStart ti stp →
        (out0.effects.countP (Rows.isStart (s.tasks.getD ti default).id)) ≤ 1 := by
      intro out0 h
      subst h
      unfold AwaitAgentRepeat.owes
      have := Rows.starts_enterReady_le (s.tasks.getD ti default).id
        { s, effects := [], «at» := e.«at», carry := e.agentStart.groupReports }
        (s.tasks.getD ti default) stp e.agentStart.claim e.agentStart.movedBack e.agentStart.report e.agentStart.reason
        default true e.agentStart.failed
      simpa only [Rows.one, Rows.starts, Rows.count, HandGroup.clearOwedHandOffWait_effects] using this
    have hstarts := hstarts _ rfl
    generalize AwaitAgentRepeat.owes s e.«at» e.agentStart ti stp = out at hrf hstray hstarts ⊢
    have hfields : ∀ g ∈ out.effects, opensRun g = true →
        g.owe.task = e.agentStart.task ∧ g.owe.place = e.agentStart.place ∧ g.owe.role = e.agentStart.role := by
      intro g hg ho
      have hz := (List.countP_eq_zero.1 hstray) g hg
      simp only [opensRun, Bool.and_eq_true, beq_iff_eq] at ho
      have hz' : (g.owe.task = (s.tasks.getD ti default).id ∧ g.owe.place = (s.tasks.getD ti default).«at») ∧
          g.owe.role = stp.role := by
        simpa [stray, ho.1] using hz
      exact ⟨hz'.1.1.trans hid, hz'.1.2.trans hat, hz'.2.trans hrole⟩
    have hlen : (owedRuns s out.effects).length ≤ 1 := by
      unfold owedRuns
      rw [List.length_map, ← List.countP_eq_length_filter]
      refine Nat.le_trans (List.countP_mono_left fun g hg ho => ?_) hstarts
      have hf := hfields g hg ho
      simp only [opensRun, Bool.and_eq_true, beq_iff_eq] at ho
      unfold Rows.isStart
      rw [ho.1, hf.1, hid]
      simp [EffectOweTask]
    have hmem : ∀ r ∈ owedRuns s out.effects, r.generation = s.generation ∧ r.task = e.agentStart.task ∧
        r.place = e.agentStart.place ∧ r.role = e.agentStart.role := by
      intro r hr
      obtain ⟨g, hg, rfl⟩ := List.mem_map.1 hr
      have hg' := List.mem_filter.1 hg
      obtain ⟨h1, h2, h3⟩ := hfields g hg'.1 hg'.2
      exact ⟨rfl, h1, h2, h3⟩
    refine ⟨apart_owed (out := (out.s, out.effects)) (hap.sublist hrf.1 hrf.2) (pairwise_of_length_le_one hlen)
      hrf.2 ?_, fun p => Nat.le_trans (List.length_filter_le _ _) hlen,
      fun r hr => ⟨(hmem r hr).1, (hmem r hr).2.1, Or.inl (hmem r hr).2.2⟩⟩
    intro a ha b hb hga hab
    obtain ⟨-, hbt, hbp, -⟩ := hmem b hb
    exact hu a (hrf.1.subset ha) hga (hab.1.trans hbt) (hab.2.trans hbp)
  · -- the busy start: a wait, no owe
    have hrf : Rf s.openRuns s.generation (AwaitAgentRepeat.held s e.«at» e.agentStart ti stp since) :=
      Rf.waitAgent (Rf.forgetRunningAgent (Rf.mootOwed h0))
    have hheld := opens_held s e.«at» e.agentStart ti stp since
    generalize AwaitAgentRepeat.held s e.«at» e.agentStart ti stp since = out at hrf hheld ⊢
    have hnone : owedRuns s out.effects = [] := by
      unfold owedRuns
      rw [List.map_eq_nil_iff, List.filter_eq_nil_iff]
      intro g hg
      have := (List.countP_eq_zero.1 hheld) g hg
      simpa using this
    refine ⟨?_, by rw [hnone]; simp, by rw [hnone]; simp⟩
    show OpenRunsApart { out.s with openRuns := out.s.openRuns ++ owedRuns s out.effects }
    rw [hnone, List.append_nil]
    exact hap.sublist hrf.1 hrf.2
  · -- a group's hand-off: an owe at each member it starts, of its step's role, where no run of it is open
    have hid : (s.tasks.getD ti default).id = e.agentStart.task := by
      have hf := C5Frames.taskIndex_found (show (taskIndex s.tasks e.agentStart.task).2 = true by rw [hT.1])
      rw [hT.1] at hf
      exact hf.2.2
    have hidx : (taskIndex s.tasks e.agentStart.task).1 = ti := by rw [hT.1]
    have hsp : ∀ q ∈ groupOf (s.tasks.getD ti default), isStepPlace (s.tasks.getD ti default) q = true :=
      fun q hq => mem_groupOf_isStepPlace (isStepPlace_of_grouped hg) hq
    obtain ⟨hown, hplace⟩ := handGroup_owes s e.«at» ti e.agentStart hsp
    have hrf : Rf s.openRuns s.generation (handGroup { s, effects := [], «at» := e.«at» } ti e.agentStart) :=
      Rf.handGroup h0
    generalize handGroup { s, effects := [], «at» := e.«at» } ti e.agentStart = out at hown hplace hrf ⊢
    have hkind : ∀ g, opensRun g = true → g.kind = EffectOweTask := fun g ho => by
      simp only [opensRun, Bool.and_eq_true, beq_iff_eq] at ho
      exact ho.1
    have hfields : ∀ r ∈ owedRuns s out.effects, r.generation = s.generation ∧
        r.task = (s.tasks.getD ti default).id ∧ r.place ∈ groupOf (s.tasks.getD ti default) ∧
        r.role = (stepAt (s.tasks.getD ti default) r.place).1.role ∧
        ∀ u ∈ out.s.openRuns, u.generation = s.generation → ¬ (u.task = r.task ∧ u.place = r.place) := by
      intro r hr
      obtain ⟨g, hg, rfl⟩ := List.mem_map.1 hr
      have hg' := List.mem_filter.1 hg
      obtain ⟨h1, h2, h3, h4⟩ := hown g hg'.1 (hkind g hg'.2)
      exact ⟨rfl, h1, h2, h3, h4⟩
    have hpl : ∀ p, ((owedRuns s out.effects).filter (·.place == p)).length ≤ 1 := fun p =>
      Nat.le_trans (owedRuns_place_le s _ p out.effects fun g hg ho => (hown g hg (hkind g ho)).1) (hplace p)
    refine ⟨apart_owed (out := (out.s, out.effects)) (hap.sublist hrf.1 hrf.2) (pairwise_apart_of_place _ hpl)
      hrf.2 ?_, hpl, fun r hr => ?_⟩
    · intro a ha b hb hga hab
      exact (hfields b hb).2.2.2.2 a ha hga hab
    · obtain ⟨h1, h2, h3, h4, -⟩ := hfields r hr
      refine ⟨h1, h2.trans hid, Or.inr ?_⟩
      rw [hidx]
      exact ⟨hg, h3, h4⟩

/-- The hand-off at a task in no group of joined steps, as `handoff_opens_one_run` was stated before groups: it opens
at most one run, at the start's task, place and role. -/
theorem handoff_opens_one_run_ungrouped (s : State) (e : Event) (he : e.kind = EventAwaitAgent)
    (hap : OpenRunsApart s) (hu : HandOffUnopened s e.agentStart)
    (hg : grouped (s.tasks.getD (taskIndex s.tasks e.agentStart.task).1 default) = false) :
    OpenRunsApart (withOwedRuns s (step s e)) ∧ (owedRuns s (step s e).2).length ≤ 1 ∧
      ∀ r ∈ owedRuns s (step s e).2,
        r.generation = s.generation ∧ r.task = e.agentStart.task ∧ r.place = e.agentStart.place ∧
          r.role = e.agentStart.role := by
  obtain ⟨h1, h2, h3⟩ := handoff_opens_one_run s e he hap hu
  have h3' : ∀ r ∈ owedRuns s (step s e).2, r.generation = s.generation ∧ r.task = e.agentStart.task ∧
      r.place = e.agentStart.place ∧ r.role = e.agentStart.role := fun r hr => by
    obtain ⟨a, b, c | ⟨c, -⟩⟩ := h3 r hr
    · exact ⟨a, b, c⟩
    · rw [hg] at c
      exact absurd c (by decide)
  refine ⟨h1, ?_, h3'⟩
  have hf : (owedRuns s (step s e).2).filter (·.place == e.agentStart.place) = owedRuns s (step s e).2 :=
    List.filter_eq_self.2 fun r hr => by simp [(h3' r hr).2.2.1]
  rw [← hf]
  exact h2 _

/-- The settle before a start of `p` leaves no open run at `p`'s task and place, of any generation: every run there
is over (`Restarts`). -/
theorem settle_start_clears (s : State) (at_ : Core.Time) (p : StartPlace) :
    ∀ r ∈ (settleStart s at_ p).1.openRuns, ¬ (r.task = p.task ∧ r.place = p.place) := by
  obtain ⟨B, hB, hS⟩ := settle_start_runs_end s at_ p
  rw [hS]
  unfold SettleRules.RunsEnded at hB
  rw [hB]
  intro r hr hrp
  have := (List.mem_filter.1 hr).2
  simp only [Bool.not_eq_true', decide_eq_false_iff_not] at this
  exact this (Or.inl hrp)

namespace RunOnce

/-- Each `end_step` of the run end over `l`, runs of `s`, names a run of `s`'s open runs: its task, place and
generation. -/
theorem runEnds_names (s : State) (before : List Effect) (starting : Option StartPlace) :
    ∀ (l : List OpenRun) (acc : List Effect × List Owed × Core.EffectID), (∀ r ∈ l, r ∈ s.openRuns) →
      (∀ g ∈ acc.1, g.kind = EffectEndStep → ∃ r ∈ s.openRuns, g.step.task = r.task ∧ g.step.place = r.place ∧
        g.step.generation = r.generation) →
      ∀ g ∈ (l.foldl (SettleRules.stepRun s before starting) acc).1, g.kind = EffectEndStep →
        ∃ r ∈ s.openRuns, g.step.task = r.task ∧ g.step.place = r.place ∧ g.step.generation = r.generation
  | [], _, _, hacc => hacc
  | r :: l, acc, hl, hacc => by
    rw [List.foldl_cons]
    refine runEnds_names s before starting l _ (fun x hx => hl x (List.mem_cons_of_mem _ hx)) ?_
    unfold SettleRules.stepRun
    split
    · split
      · intro g hg hk
        unfold SettleRules.restartRun at hg
        simp only [List.mem_append, List.mem_singleton] at hg
        rcases hg with hg | rfl
        · exact hacc g hg hk
        · exact ⟨r, hl r List.mem_cons_self, rfl, rfl, rfl⟩
      · intro g hg hk
        unfold SettleRules.endRun at hg
        simp only [List.mem_append, List.mem_singleton] at hg
        rcases hg with (hg | hg) | rfl
        · exact hacc g hg hk
        · exact absurd ((mem_emitted_moot hg).1.symm.trans hk) (by decide)
        · exact ⟨r, hl r List.mem_cons_self, rfl, rfl, rfl⟩
    · exact hacc

end RunOnce

/-- Under the hand-off's contract the settle before it ends no run of the issue's generation at the start's task and
place: each `end_step` of that task and place is of another generation. -/
theorem settle_start_ends_none (s : State) (at_ : Core.Time) (start : Owe) (hu : HandOffUnopened s start) :
    ∀ g ∈ (settleStart s at_ { task := start.task, place := start.place }).2, g.kind = EffectEndStep →
      g.step.task = start.task →
      g.step.place = start.place → g.step.generation ≠ s.generation := by
  obtain ⟨B, hB, hS⟩ := settle_start_runs_end s at_ { task := start.task, place := start.place }
  rw [hS]
  unfold SettleRules.RunsEnded at hB
  rw [hB]
  intro g hg hk ht hp hgen
  simp only [List.nil_append] at hg
  obtain ⟨r, hr, hrt, hrp, hrg⟩ := RunOnce.runEnds_names s [] (some { task := start.task, place := start.place })
    s.openRuns
    ([], s.owed, s.lastEffect) (fun _ h => h) (by simp) g hg hk
  exact hu r hr (hrg ▸ hgen) (hrt ▸ ht) (hrp ▸ hp)

/-- The hand-off in the Go's order (`giveStarts`: the settle of the place, then the start, then the carrier's own
settle of the place before its run): the core holds at most one run per task, place and role once its owes are carried
and opens at most one at each place; under the hand-off's contract the first settle ends no run of the issue's
generation at the place; and the carrier's settle ends no run there at all. One start, one run at each place. -/
theorem handoff_one_run (s : State) (at_ : Core.Time) (start : Owe) (hap : OpenRunsApart s) :
    let settled := settleStart s at_ { task := start.task, place := start.place }
    let out := step settled.1 (NewAwaitAgent at_ start)
    OpenRunsApart (withOwedRuns settled.1 out) ∧
      (∀ p, ((owedRuns settled.1 out.2).filter (·.place == p)).length ≤ 1) ∧
      (∀ g ∈ (settleStart out.1 at_ { task := start.task, place := start.place }).2, g.kind = EffectEndStep →
        ¬ (g.step.task = start.task ∧ g.step.place = start.place)) ∧
      (HandOffUnopened s start → ∀ g ∈ settled.2, g.kind = EffectEndStep → g.step.task = start.task →
        g.step.place = start.place → g.step.generation ≠ s.generation) := by
  intro settled out
  have hk1 := settleStart_runsKept s at_ { task := start.task, place := start.place }
  have hap1 : OpenRunsApart settled.1 := hap.sublist hk1.1 hk1.2
  have hclear := settle_start_clears s at_ { task := start.task, place := start.place }
  have hu1 : HandOffUnopened settled.1 start := fun r hr _ ht hp => hclear r hr ⟨ht, hp⟩
  obtain ⟨h1, h2, -⟩ := handoff_opens_one_run settled.1 (NewAwaitAgent at_ start) rfl hap1 hu1
  refine ⟨h1, h2, ?_, settle_start_ends_none s at_ start⟩
  intro g hg hk hgp
  obtain ⟨B, hB, hS⟩ := settle_start_runs_end out.1 at_ { task := start.task, place := start.place }
  rw [hS] at hg
  unfold SettleRules.RunsEnded at hB
  rw [hB] at hg
  simp only [List.nil_append] at hg
  obtain ⟨r, hr, hrt, hrp, -⟩ := RunOnce.runEnds_names out.1 [] (some { task := start.task, place := start.place })
    out.1.openRuns
    ([], out.1.owed, out.1.lastEffect) (fun _ h => h) (by simp) g hg hk
  have hk2 := step_runs_sublist settled.1 (NewAwaitAgent at_ start)
  exact hclear r (hk2.1.subset hr) ⟨hrt ▸ hgp.1, hrp ▸ hgp.2⟩

/-- The settle before a start writes no task. -/
theorem settleStart_tasks (s : State) (at_ : Core.Time) (p : StartPlace) : (settleStart s at_ p).1.tasks = s.tasks :=
  endOverRuns_tasks { s, effects := [], «at» := at_ } (some p)

/-- The hand-off in the Go's order at a task in no group of joined steps, as `handoff_one_run` was stated before
groups: the core opens at most one run. -/
theorem handoff_one_run_ungrouped (s : State) (at_ : Core.Time) (start : Owe) (hap : OpenRunsApart s)
    (hg : grouped (s.tasks.getD (taskIndex s.tasks start.task).1 default) = false) :
    let settled := settleStart s at_ { task := start.task, place := start.place }
    let out := step settled.1 (NewAwaitAgent at_ start)
    OpenRunsApart (withOwedRuns settled.1 out) ∧ (owedRuns settled.1 out.2).length ≤ 1 ∧
      (∀ g ∈ (settleStart out.1 at_ { task := start.task, place := start.place }).2, g.kind = EffectEndStep →
        ¬ (g.step.task = start.task ∧ g.step.place = start.place)) ∧
      (HandOffUnopened s start → ∀ g ∈ settled.2, g.kind = EffectEndStep → g.step.task = start.task →
        g.step.place = start.place → g.step.generation ≠ s.generation) := by
  intro settled out
  obtain ⟨h1, -, h3, h4⟩ := handoff_one_run s at_ start hap
  have hk1 := settleStart_runsKept s at_ { task := start.task, place := start.place }
  have hap1 : OpenRunsApart settled.1 := hap.sublist hk1.1 hk1.2
  have hclear := settle_start_clears s at_ { task := start.task, place := start.place }
  have hu1 : HandOffUnopened settled.1 start := fun r hr _ ht hp => hclear r hr ⟨ht, hp⟩
  have hg1 : grouped (settled.1.tasks.getD (taskIndex settled.1.tasks start.task).1 default) = false := by
    rw [show settled.1.tasks = s.tasks from settleStart_tasks s at_ _]
    exact hg
  exact ⟨h1, (handoff_opens_one_run_ungrouped settled.1 (NewAwaitAgent at_ start) rfl hap1 hu1 hg1).2.1, h3, h4⟩

/-! ## The promotion's start: the table case under (a), and the state the contract excludes -/

namespace PromotionStart

open Workflow.Witness

/-- The start the promotion hands the core: task `a`'s implementer step at place 2, on claim `i`. -/
def handed : Owe :=
  { (default : Owe) with claim := "i", role := Implementer, task := "a", place := 2, phase := Implementing }

def handOff : Event := NewAwaitAgent 300 handed

/-- Task `a`'s place 2, a start of no entry run again. -/
def a2 : StartPlace := { task := "a", place := 2 }

/-- Member `L-7` admitted again: generation 3, no run of it (`runs := []`), its implementer's entries raised up to 4
(`entries`), task `a` running at its implementer step (place 2) and listed in the running snapshot. -/
def promoted : State :=
  { at_ 2 with
    runs := []
    entries := [{ role := Implementer, entry := 4 }]
    runningAgentsKnown := true
    runningAgents := [{ task := "a", place := 2, agent := "", claimAgent := "i", childrenHeld := false }]
    lastEffect := 20 }

/-- The old generation's run of place 2, still open: generation 2, entry 4. -/
def oldRun : OpenRun :=
  { generation := 2, task := "a", place := 2, role := Implementer, claim := "i", entry := 4, retroOpen := false }

/-- Under (a): the promotion with its old generation's run still open and nothing of generation 3 opened. -/
def handedOver : State := { promoted with openRuns := [oldRun] }

/-- The run the promotion's owe opens: generation 3, `a`'s implementer place, entry 5. -/
def promotedRun : OpenRun :=
  { generation := 3, task := "a", place := 2, role := Implementer, claim := "i", entry := 5, retroOpen := false }

/-- The promotion's start under (a), in the Go's order: the settle ends the old generation's run alone (stopped,
generation 2); the hand-off owes the implementer's start at once at the role's next entry (5), marked as from the
agent's wait; the carrier's settle ends nothing; and the one run the owe opens is the only run of the place. -/
theorem starts_once :
    HandOffUnopened handedOver handed ∧ OpenRunsApart handedOver ∧
    (settleStart handedOver 300 a2).2.map (fun g => (g.kind, g.step.task, g.step.place, g.step.result,
      g.step.generation, g.step.entry)) = [(EffectEndStep, "a", 2, ResultStopped, 2, 4)] ∧
    (step (settleStart handedOver 300 a2).1 handOff).2.map (·.kind) = [EffectOweTask, EffectOpen] ∧
    (((step (settleStart handedOver 300 a2).1 handOff).2.headD default).owe.entry,
      ((step (settleStart handedOver 300 a2).1 handOff).2.headD default).owe.fromAgentWait) = (5, true) ∧
    (settleStart (step (settleStart handedOver 300 a2).1 handOff).1 300 a2).2 = [] ∧
    (withOwedRuns (settleStart handedOver 300 a2).1
      (step (settleStart handedOver 300 a2).1 handOff)).openRuns = [promotedRun] := by
  decide +kernel

end PromotionStart

/-! ### The case the contract excludes: the caller's run open at the place

Today's engine: admission's `StartStepRecord` opened a run of task `a`'s implementer step (place 2, generation 3, no
entry) in the fact that hands the core its start. Every hypothesis of `handoff_opens_one_run` holds there but
`HandOffUnopened`, and the hand-off leaves two runs at that task, place and role: the caller's, still open, and the one
the core's owe opens (`caller_run_breaks`). In the Go's order the settle first ends the caller's run, stopped, at
generation 3, and the core owes its own start: two runs of one start, the "4 rows, want 2" of
`TestAHandedOverIssueEndsItsOldRun`. -/

namespace CallerRunFault

open PromotionStart

/-- The run admission's `StartStepRecord` opens behind the core: generation 3, place 2, role implementer, claim `i`,
entry 0 (`record.RunEntry{}`). -/
def callerRun : OpenRun :=
  { generation := 3, task := "a", place := 2, role := Implementer, claim := "i", entry := 0, retroOpen := false }

def withCallerRun : State := { promoted with openRuns := [callerRun] }

/-- The control: the same promotion with no run open at the place. -/
def unopened : State := promoted

/-- The fault: the contract fails; the hand-off alone leaves two runs at `a`'s implementer place; and in the Go's
order the settle ends the caller's run (stopped, generation 3, entry 0) before the core owes its own start (entry
5): one start, two runs. -/
theorem caller_run_breaks :
    OpenRunsApart withCallerRun ∧ ¬ HandOffUnopened withCallerRun handed ∧
    (step withCallerRun handOff).2.map (·.kind) = [EffectOweTask, EffectOpen] ∧
    ¬ OpenRunsApart (withOwedRuns withCallerRun (step withCallerRun handOff)) ∧
    (settleStart withCallerRun 300 a2).2.map (fun g => (g.kind, g.step.result, g.step.generation, g.step.entry)) =
      [(EffectEndStep, ResultStopped, 3, 0)] ∧
    ((step (settleStart withCallerRun 300 a2).1 handOff).2.headD default).owe.entry = 5 := by
  decide +kernel

/-- The statement without the contract: a hand-off from a state with at most one open run per task, place and role
keeps that once its owe is carried. False: `withCallerRun` refutes it. -/
def HandOffKeepsRunsApart : Prop :=
  ∀ (s : State) (e : Event), e.kind = EventAwaitAgent → OpenRunsApart s → OpenRunsApart (withOwedRuns s (step s e))

theorem handoff_needs_the_contract : ¬ HandOffKeepsRunsApart := fun h =>
  caller_run_breaks.2.2.2.1 (h withCallerRun handOff rfl caller_run_breaks.1)

/-- The control: with no run open at the place the contract holds, the settle ends nothing, the hand-off owes the
start at entry 5, and one run stands at the place once it is carried. -/
theorem unopened_holds :
    OpenRunsApart unopened ∧ HandOffUnopened unopened handed ∧ (settleStart unopened 300 a2).2 = [] ∧
    (step unopened handOff).2.map (·.kind) = [EffectOweTask, EffectOpen] ∧
    ((step unopened handOff).2.headD default).owe.entry = 5 ∧
    OpenRunsApart (withOwedRuns unopened (step unopened handOff)) := by
  decide +kernel

/-- The theorem's hypotheses are met by the control, so it is not vacuous: one run, at `a`'s implementer place. -/
theorem unopened_by_theorem :
    OpenRunsApart (withOwedRuns unopened (step unopened handOff)) ∧
      (owedRuns unopened (step unopened handOff).2).length ≤ 1 :=
  let h := handoff_opens_one_run_ungrouped unopened handOff rfl unopened_holds.1 unopened_holds.2.1
    (by decide +kernel)
  ⟨h.1, h.2.1⟩

end CallerRunFault

/-! ### A group's hand-off opens a run at each member it starts -/

namespace HandOffWitness

open C5Witness S2Witness

/-- `handoff_opens_one_run` as stated before groups. -/
def OldHandOffOpensOneRun : Prop :=
  ∀ (s : State) (e : Event), e.kind = EventAwaitAgent → OpenRunsApart s → HandOffUnopened s e.agentStart →
    OpenRunsApart (withOwedRuns s (step s e)) ∧ (owedRuns s (step s e).2).length ≤ 1 ∧
      ∀ r ∈ owedRuns s (step s e).2,
        r.generation = s.generation ∧ r.task = e.agentStart.task ∧ r.place = e.agentStart.place ∧
          r.role = e.agentStart.role

/-- The group's hand-off (`S2Witness.groupFree`, both members free) opens two runs, one at each member's place with
its step's role; no run was open, so the contract holds. -/
theorem two_runs_witness :
    grouped (groupFree.tasks.getD 0 default) = true ∧ HandOffUnopened groupFree memberStart2 ∧
    (owedRuns groupFree (step groupFree handOff).2).map (fun r => (r.place, r.role)) =
      [(2, Tester), (3, "checker")] := by
  decide +kernel

/-- The control: the same hand-off at a task in no group opens one run, at the start's place and role. -/
theorem one_run_control :
    grouped (soloFree.tasks.getD 0 default) = false ∧
    (owedRuns soloFree (step soloFree handOff).2).map (fun r => (r.place, r.role)) = [(2, Tester)] := by
  decide +kernel

theorem old_handoff_opens_one_run_refuted : ¬ OldHandOffOpensOneRun := fun h => by
  have h1 := (h groupFree handOff rfl (by unfold OpenRunsApart; decide +kernel) two_runs_witness.2.1).2.1
  have h2 : (owedRuns groupFree (step groupFree handOff).2).length = 2 := by decide +kernel
  omega

/-- Settling the handed place before the grouped hand-off does not reduce its two owed runs to one. -/
theorem two_runs_after_settle_witness :
    OpenRunsApart groupFree ∧
    (let settled := settleStart groupFree handOff.«at» { task := memberStart2.task, place := memberStart2.place }
     (owedRuns settled.1 (step settled.1 handOff).2).length = 2) := by
  unfold OpenRunsApart
  decide +kernel

/-- The same settle and hand-off at a task in no group owes one run. -/
theorem one_run_after_settle_control :
    OpenRunsApart soloFree ∧
    (let settled := settleStart soloFree handOff.«at» { task := memberStart2.task, place := memberStart2.place }
     (owedRuns settled.1 (step settled.1 handOff).2).length = 1) := by
  unfold OpenRunsApart
  decide +kernel

end HandOffWitness

/-- info: 'Workflow.handoff_opens_one_run' depends on axioms: [propext, Classical.choice, Quot.sound] -/
#guard_msgs in #print axioms handoff_opens_one_run
/-- info: 'Workflow.settle_start_clears' depends on axioms: [propext, Classical.choice, Quot.sound] -/
#guard_msgs in #print axioms settle_start_clears
/-- info: 'Workflow.settle_start_ends_none' depends on axioms: [propext, Classical.choice, Quot.sound] -/
#guard_msgs in #print axioms settle_start_ends_none
/-- info: 'Workflow.handoff_one_run' depends on axioms: [propext, Classical.choice, Quot.sound] -/
#guard_msgs in #print axioms handoff_one_run
/-- info: 'Workflow.handoff_opens_one_run_ungrouped' depends on axioms: [propext, Classical.choice, Quot.sound] -/
#guard_msgs in #print axioms handoff_opens_one_run_ungrouped
/-- info: 'Workflow.handoff_one_run_ungrouped' depends on axioms: [propext, Classical.choice, Quot.sound] -/
#guard_msgs in #print axioms handoff_one_run_ungrouped
/-- info: 'Workflow.HandOffWitness.two_runs_witness' depends on axioms: [propext, Classical.choice, Quot.sound] -/
#guard_msgs in #print axioms HandOffWitness.two_runs_witness
/-- info: 'Workflow.HandOffWitness.one_run_control' depends on axioms: [propext, Classical.choice, Quot.sound] -/
#guard_msgs in #print axioms HandOffWitness.one_run_control
/--
info: 'Workflow.HandOffWitness.old_handoff_opens_one_run_refuted' depends on axioms: [propext, Classical.choice, Quot.sound]
-/
#guard_msgs in #print axioms HandOffWitness.old_handoff_opens_one_run_refuted
/-- info: 'Workflow.HandOffWitness.two_runs_after_settle_witness' depends on axioms: [propext, Classical.choice, Quot.sound] -/
#guard_msgs in #print axioms HandOffWitness.two_runs_after_settle_witness
/-- info: 'Workflow.HandOffWitness.one_run_after_settle_control' depends on axioms: [propext, Classical.choice, Quot.sound] -/
#guard_msgs in #print axioms HandOffWitness.one_run_after_settle_control
/-- info: 'Workflow.PromotionStart.starts_once' depends on axioms: [propext, Classical.choice, Quot.sound] -/
#guard_msgs in #print axioms PromotionStart.starts_once
/-- info: 'Workflow.CallerRunFault.caller_run_breaks' depends on axioms: [propext, Classical.choice, Quot.sound] -/
#guard_msgs in #print axioms CallerRunFault.caller_run_breaks
/-- info: 'Workflow.CallerRunFault.handoff_needs_the_contract' depends on axioms: [propext, Classical.choice, Quot.sound] -/
#guard_msgs in #print axioms CallerRunFault.handoff_needs_the_contract
/-- info: 'Workflow.CallerRunFault.unopened_holds' depends on axioms: [propext, Classical.choice, Quot.sound] -/
#guard_msgs in #print axioms CallerRunFault.unopened_holds
/-- info: 'Workflow.CallerRunFault.unopened_by_theorem' depends on axioms: [propext, Classical.choice, Quot.sound] -/
#guard_msgs in #print axioms CallerRunFault.unopened_by_theorem

end Workflow
