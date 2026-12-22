import Cores.Workflow.StartRunFrame
import Cores.Workflow.Rows.StartsExact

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
  role once its owe is carried; it opens at most one run, at the start's task, place and role.
- `settle_start_clears`: the settle before a start leaves no open run at its place, so in the Go's order (settle,
  then the start) the core never holds two runs of a place. The cost falls on the settle: `settle_start_ends_none`,
  under the contract the settle ends no run of the issue's generation at that place, and `handoff_one_run` puts the
  Go's order together: one start, one run.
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
  simp only [Id.run_bind, Id.run_pure, id_pure, id_run, id_bind, count_emit, count_mk, count_tellEnded]
  stray_kinds

set_option maxHeartbeats 4000000 in
/-- An entry owes no start but its task's at its place and role. -/
theorem stray_enterReady (st : Stepping) (t : Task) (step : LineStep) (claim : String) (mb : Bool) (c : Handoff)
    (reason : String) (ended : Notice) (fromAgent : Bool) (failed : FailedInput) :
    count (stray t.id t.«at» step.role) (enterReady st t step claim mb c reason ended fromAgent failed fresh) =
      count (stray t.id t.«at» step.role) st := by
  have htm := fun x => stray_takeMerge t.id t.«at» step.role x t step claim ended
  have hmo := fun x m b => count_mootOwed (stray t.id t.«at» step.role) (stray_moot _ _ _) x m b
  have hma := fun x k b => count_mootAgentTask (stray t.id t.«at» step.role) (stray_moot _ _ _) x k b
  cases fromAgent
  all_goals
    unfold enterReady
    simp only [Id.run_bind, Id.run_pure, id_pure, id_run, id_bind, count_ite_emit', count_ite_emit_id', count_ite,
      count_ite', count_emit, count_tellEnded, count_forget, count_remember, count_rememberHeld, hmo, hma,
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

/-- The runs a step left open beside at most one run its owes open, which no run of the generation left open shares
a task and place with, are apart where the runs left open are. -/
theorem apart_owed {s : State} {out : State × List Effect} (hap : OpenRunsApart out.1)
    (hlen : (owedRuns s out.2).length ≤ 1) (hg : out.1.generation = s.generation)
    (hx : ∀ a ∈ out.1.openRuns, ∀ b ∈ owedRuns s out.2, a.generation = s.generation →
      ¬ (a.task = b.task ∧ a.place = b.place)) :
    OpenRunsApart (withOwedRuns s out) := by
  unfold OpenRunsApart at hap ⊢
  show ((out.1.openRuns ++ owedRuns s out.2).filter _).Pairwise _
  rw [List.filter_append, List.pairwise_append]
  refine ⟨hap, pairwise_of_length_le_one (Nat.le_trans (List.length_filter_le _ _) hlen), ?_⟩
  intro a ha b hb hab
  have ha' := List.mem_filter.1 ha
  have hgen : a.generation = s.generation := by
    have h2 := ha'.2
    simp only [Bool.and_eq_true, beq_iff_eq] at h2
    rw [← hg]
    exact h2.1
  exact hx a ha'.1 b (List.mem_filter.1 hb).1 hgen ⟨hab.1, hab.2.1⟩

end RunOnce

open RunOnce Rows

/-- A hand-off from a state with at most one open run per task, place and role, whose handed start has no run of the
issue's generation open at its task and place (`HandOffUnopened`), leaves at most one run per task, place and role
once its owe is carried: it opens at most one run, at the start's task, place and role. -/
theorem handoff_opens_one_run (s : State) (e : Event) (he : e.kind = EventAwaitAgent) (hap : OpenRunsApart s)
    (hu : HandOffUnopened s e.agentStart) :
    OpenRunsApart (withOwedRuns s (step s e)) ∧ (owedRuns s (step s e).2).length ≤ 1 ∧
      ∀ r ∈ owedRuns s (step s e).2,
        r.generation = s.generation ∧ r.task = e.agentStart.task ∧ r.place = e.agentStart.place ∧
          r.role = e.agentStart.role := by
  rw [step_awaitAgent_eq he]
  have h0 : Rf s.openRuns s.generation { s, effects := [], «at» := e.«at» } := rf_init s e.«at»
  rcases AwaitAgentRepeat.awaitAgent_cases s e.«at» e.agentStart with h | ⟨ti, -, -, -, -, h⟩ | ⟨ti, stp, hT, -, -, h⟩ |
      ⟨ti, stp, since, -, -, h⟩ <;> rw [h]
  · refine ⟨?_, by simp [owedRuns], by simp [owedRuns]⟩
    simpa [withOwedRuns, owedRuns] using hap
  · -- the owed start: only the task's wait ends
    refine ⟨?_, by simp [owedRuns], by simp [owedRuns]⟩
    show OpenRunsApart { AwaitAgentRepeat.endWait s ti with openRuns := s.openRuns ++ owedRuns s [] }
    simpa [owedRuns, OpenRunsApart] using hap
  · -- the free start: one owe, at the start's task, place and role
    have hid : (s.tasks.getD ti default).id = e.agentStart.task := by
      have hf := C5Frames.taskIndex_found (show (taskIndex s.tasks e.agentStart.task).2 = true by rw [hT.1])
      rw [hT.1] at hf
      exact hf.2.2
    have hat : (s.tasks.getD ti default).«at» = e.agentStart.place := hT.2.2.1
    have hrole : stp.role = e.agentStart.role := hT.2.2.2.2.1
    have hrf : Rf s.openRuns s.generation (AwaitAgentRepeat.owes s e.«at» e.agentStart ti stp) :=
      Rf.enterReady (st := { s := AwaitAgentRepeat.endWait s ti, effects := [], «at» := e.«at» })
        ⟨List.Sublist.refl _, rfl⟩
    have hstray : count (stray (s.tasks.getD ti default).id (s.tasks.getD ti default).«at» stp.role)
        (AwaitAgentRepeat.owes s e.«at» e.agentStart ti stp) = 0 := by
      unfold AwaitAgentRepeat.owes
      show count (stray ({ s.tasks.getD ti default with wait := "" } : Task).id
        ({ s.tasks.getD ti default with wait := "" } : Task).«at» stp.role) _ = 0
      rw [stray_enterReady]
      rfl
    have hstarts : (out0 : Stepping) → out0 = AwaitAgentRepeat.owes s e.«at» e.agentStart ti stp →
        (out0.effects.countP (Rows.isStart (s.tasks.getD ti default).id)) ≤ 1 := by
      intro out0 h
      subst h
      unfold AwaitAgentRepeat.owes
      have := Rows.starts_enterReady_le (s.tasks.getD ti default).id
        { s := AwaitAgentRepeat.endWait s ti, effects := [], «at» := e.«at» }
        { s.tasks.getD ti default with wait := "" } stp e.agentStart.claim e.agentStart.movedBack e.agentStart.report
        e.agentStart.reason default true e.agentStart.failed
      simpa [Rows.one, Rows.starts, Rows.count] using this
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
    refine ⟨apart_owed (out := (out.s, out.effects)) (hap.sublist hrf.1 hrf.2) hlen hrf.2 ?_, hlen, hmem⟩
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
settle of the place before its run): the core holds at most one run per task, place and role once its owe is carried
and opens at most one; under the hand-off's contract the first settle ends no run of the issue's generation at the
place; and the carrier's settle ends no run there at all. One start, one run. -/
theorem handoff_one_run (s : State) (at_ : Core.Time) (start : Owe) (hap : OpenRunsApart s) :
    let settled := settleStart s at_ { task := start.task, place := start.place }
    let out := step settled.1 (NewAwaitAgent at_ start)
    OpenRunsApart (withOwedRuns settled.1 out) ∧ (owedRuns settled.1 out.2).length ≤ 1 ∧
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
  let h := handoff_opens_one_run unopened handOff rfl unopened_holds.1 unopened_holds.2.1
  ⟨h.1, h.2.1⟩

end CallerRunFault

/-- info: 'Workflow.handoff_opens_one_run' depends on axioms: [propext, Classical.choice, Quot.sound] -/
#guard_msgs in #print axioms handoff_opens_one_run
/-- info: 'Workflow.settle_start_clears' depends on axioms: [propext, Classical.choice, Quot.sound] -/
#guard_msgs in #print axioms settle_start_clears
/-- info: 'Workflow.settle_start_ends_none' depends on axioms: [propext, Classical.choice, Quot.sound] -/
#guard_msgs in #print axioms settle_start_ends_none
/-- info: 'Workflow.handoff_one_run' depends on axioms: [propext, Classical.choice, Quot.sound] -/
#guard_msgs in #print axioms handoff_one_run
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
