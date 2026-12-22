import Cores.Workflow.ProgressEntryMoves
import Cores.Workflow.SettleKeeps
import Cores.Workflow.ProofsReturn
import Cores.Workflow.Rows.LastImpl

/-!
# A `SettleStart` and a `Settle` keep the invariant within a fact

INFRA-6532. `endOverRuns` (`Step.lean:841-860`) ends the open runs that are over and withdraws the owes of each run it
ends, by task, role and entry; `SettleRules.runsEnded_endOverRuns` gives its whole output. It keeps the invariant: an
open run of an idle task at its place in the generation is not over (the task stands there and the tree does not
linger, `NoHolds`), unless a `SettleStart` names that place, whose start the fact then owes (`pendAfter`); and an owe
it withdraws is the owe of a run of its task, role and entry, so of a run at the owe's place in the generation
(`OwesApart`), which that run's own end covers. The stale step a task idle at its merge runs again stays carried: its
open run of the generation is not over (the task runs it again in place, `RerunsAt`) unless a `SettleStart` names its
place, whose start the fact then owes, so the ledger exempts that step there (`CarriedEx`); and its owe stays too. So
`EventSettleStart` keeps the invariant (`eventKeeps_settleStart`). `SettleStartExemptCx` gives a state where that
exemption is needed and the control that it hides no stall.

A `Settle` (`settle`, `Step.lean:960-963`) runs the settle of the attestations (`ProgressReport`), the run end, the
release of a retro held for children (`releaseHeldRetro`, which moves no task where none is held, `NoHolds`), the join
of the carried joins (`joinCarried`, which writes only a task's `joinUnqueued` and emits,
`SettleKeeps.joinedAgain_joinCarried`) and the last pass (`returnLacking`, a return or a rejoin of each task it reads);
`eventKeeps_settle_of` reduces it to what those moves keep.
-/

namespace Workflow.ProgressSettle

open Workflow Progress ProgressEntry SettleRules

set_option linter.unusedSimpArgs false

/-! ## Facts of the state the invariant reads -/

/-- With distinct ids, the task of a task's id is that task. -/
theorem taskWithId_self {s : State} (hN : (s.tasks.map (·.id)).Nodup) {t : Task} (ht : t ∈ s.tasks) :
    taskWithId s t.id = some t := by
  obtain ⟨n, hn, rfl⟩ := List.mem_iff_getElem.mp ht
  rw [taskWithId_eq, ← getD_of_lt hn, C5Frames.taskIndex_nodup hN hn]
  rfl

/-- A held start reads the waits, the generation, the owner's architect and the tasks' views. -/
theorem heldStart_of {a b : State} (hw : b.agentWaiters = a.agentWaiters) (hg : b.generation = a.generation)
    (ho : b.ownArchitect = a.ownArchitect) (ht : b.tasks.map view = a.tasks.map view) (t : Task) :
    (∃ i, HeldStart b t i) ↔ (∃ i, HeldStart a t i) := by
  rw [heldStart_iff, heldStart_iff, hw]
  unfold HeldW
  simp only [hg, invalidAgentWait_view hg ho ht]

/-- A task carries in `b` what it carried in `a`, where `b` agrees with `a` on what `Carried` reads but the owed starts
and the open runs, and the task, if idle, keeps what it carries between facts, and, at its merge, the stale step it
runs again there whose start is not in progress (`CarriedEx`). -/
theorem carried_of {P : List (String × Int64)} {a b : State} {t : Task} (h : CarriedEx P a t)
    (hheld : (∃ i, HeldStart a t i) → ∃ i, HeldStart b t i)
    (hatt : b.attests = a.attests) (hch : b.closeHeld = a.closeHeld)
    (hidle : Idle t → IdleCarried a t → IdleCarried b t)
    (hrr : ∀ p, MergeRerunAt t p → (t.id, p) ∉ P → MergeRerunCarried a t p → MergeRerunCarried b t p) :
    CarriedEx P b t := by
  obtain ⟨c1, c2, c3, c4, c5, c6, c7, c8, c9, c10⟩ := h
  refine ⟨c1, c2, c3, by rw [hatt]; exact c4, c5, c6, ?_, fun hi => hidle hi (c8 hi), fun hs hwa => hheld (c9 hs hwa),
    fun p hp hq => hrr p hp hq (c10 p hp hq)⟩
  rw [hch]; exact c7

/-- The invariant but its counter, where `b` agrees with `a` on every field the invariant reads but the owed starts and
the open runs, which shrink, and each idle task outside the exemptions `Q` keeps what it carries between facts, and, at
its merge, the stale step it runs again there outside the exemptions. -/
theorem core_shrink {P Q : List (String × Int64)} {a b : State} (h : InvAt P a) (hPQ : ∀ x ∈ P, x ∈ Q)
    (ht : b.tasks = a.tasks) (hk : b.runningAgentsKnown = a.runningAgentsKnown) (hw : b.agentWaiters = a.agentWaiters)
    (hg : b.generation = a.generation) (hu : b.runs = a.runs) (he : b.entries = a.entries)
    (hra : b.runningAgents = a.runningAgents) (hl : b.lingers = a.lingers) (hb : b.beneath = a.beneath)
    (hres : b.resting = a.resting) (hc : b.openChildren = a.openChildren) (harch : b.ownArchitect = a.ownArchitect)
    (hatt : b.attests = a.attests) (hch : b.closeHeld = a.closeHeld)
    (ho : ∀ o ∈ b.owed, o ∈ a.owed) (hr : ∀ r ∈ b.openRuns, r ∈ a.openRuns)
    (hidle : ∀ t ∈ a.tasks, (t.«at» = t.«at» → (t.id, t.«at») ∉ Q) → Idle t → IdleCarried a t → IdleCarried b t)
    (hrr : ∀ t ∈ a.tasks, (t.id, t.«at») ∉ Q → ∀ p, MergeRerunAt t p → (t.id, p) ∉ Q → MergeRerunCarried a t p →
      MergeRerunCarried b t p) :
    Core Q b := by
  obtain ⟨⟨c1, c2, -, c4, c5, c6, c7, c8, ⟨c9, c11⟩, c10⟩, hN, hL, hO⟩ := h
  have htv : b.tasks.map view = a.tasks.map view := by rw [ht]
  refine ⟨?_, noHolds_tasks htv hw hl hb hres hc hN, ?_, occupants_tasks htv hra hw hg harch hO⟩
  · unfold Contract0 Contract
    dsimp only
    refine ⟨by rw [ht]; exact c1, by rw [hk]; exact c2, Int64.le_refl 0, by rw [ht]; exact c4, by rw [ht]; exact c5,
      by rw [hw]; exact c6, ?_, ?_, ⟨?_, noMergeWaits_sub c11 fun w hm => by rw [← hw]; exact hm⟩,
      by rw [ht]; exact c10⟩
    · intro o hom r hrm h1 h2 h3 h4
      rw [hg]
      exact c7 o (ho o hom) r (hr r hrm) h1 h2 h3 h4
    · refine ⟨fun r hrm hp => ?_, fun o hom => ?_⟩
      · rw [hu, he]; exact c8.1 r (hr r hrm) hp
      · rw [hu, he]; exact c8.2 o (ho o hom)
    · intro r hrm u hum h1 h2 h3 h4
      rw [hg]
      exact c9 r (hr r hrm) u (by rw [← hu]; exact hum) h1 h2 h3 h4
  · intro t htm
    rw [ht] at htm
    refine ⟨(hL t htm).1, fun hr hwa => (heldStart_of hw hg harch htv t).mpr ((hL t htm).2.1 hr hwa), fun hq => ?_⟩
    exact carried_of (((hL t htm).2.2 fun hp => hq (hPQ _ hp)).mono fun p hp => hPQ _ hp)
      (heldStart_of hw hg harch htv t).mpr hatt hch (hidle t htm fun _ => hq) (hrr t htm hq)

/-! ## The run end -/

/-- What the run end's fold keeps: each owe it keeps is an owe of the state, an owe that no run it ends withdraws stays,
and its counter is the state's or an id it minted. -/
def FoldOK (s : State) (before : List Effect) (starting : Option StartPlace)
    (acc : List Effect × List Owed × Core.EffectID) : Prop :=
  (∀ o ∈ acc.2.1, o ∈ s.owed) ∧
  (∀ o ∈ s.owed, (∀ r ∈ s.openRuns, RunOver s starting r → ¬ MoveEnded s before r → ¬ RestartsEntry starting r →
      OwedFor r o = false) → o ∈ acc.2.1) ∧
  (acc.2.2 = s.lastEffect ∨ acc.2.2 ∈ acc.1.map (·.id))

theorem foldOK_step {s : State} {before : List Effect} {starting : Option StartPlace}
    {acc : List Effect × List Owed × Core.EffectID} {r : OpenRun} (hr : r ∈ s.openRuns)
    (h : FoldOK s before starting acc) : FoldOK s before starting (stepRun s before starting acc r) := by
  obtain ⟨h1, h2, h3⟩ := h
  unfold stepRun
  split
  · rename_i hov
    split
    · rename_i hrs
      refine ⟨h1, h2, Or.inr ?_⟩
      simp [restartRun]
    · rename_i hrs
      refine ⟨fun o ho => h1 o (List.mem_filter.mp ho).1, fun o ho hg => ?_, Or.inr ?_⟩
      · refine List.mem_filter.mpr ⟨h2 o ho hg, ?_⟩
        rw [hg r hr hov.1 hov.2 hrs]
        rfl
      · simp [endRun]
  · exact ⟨h1, h2, h3⟩

theorem foldOK_foldl {s : State} {before : List Effect} {starting : Option StartPlace} :
    ∀ (l : List OpenRun) (acc : List Effect × List Owed × Core.EffectID), (∀ r ∈ l, r ∈ s.openRuns) →
      FoldOK s before starting acc → FoldOK s before starting (l.foldl (stepRun s before starting) acc)
  | [], _, _, h => h
  | r :: l, acc, hl, h => by
    rw [List.foldl_cons]
    exact foldOK_foldl l _ (fun x hx => hl x (List.mem_cons_of_mem _ hx))
      (foldOK_step (hl r List.mem_cons_self) h)

theorem foldOK_runEnds (s : State) (before : List Effect) (starting : Option StartPlace) :
    FoldOK s before starting (runEnds s before starting) :=
  foldOK_foldl s.openRuns _ (fun _ h => h) ⟨fun _ h => h, fun _ h _ => h, Or.inl rfl⟩

/-- The run end's whole output (`SettleRules.runsEnded_endOverRuns`). -/
theorem endOverRuns_eq (A : Stepping) (starting : Option StartPlace) :
    endOverRuns A starting =
      { s := { A.s with
          openRuns := A.s.openRuns.filter (fun r => !decide (RunOver A.s starting r)),
          owed := (runEnds A.s A.effects starting).2.1,
          lastEffect := (runEnds A.s A.effects starting).2.2 },
        effects := A.effects ++ (runEnds A.s A.effects starting).1,
        «at» := A.«at» } :=
  runsEnded_endOverRuns A starting

theorem endOverRuns_grows (A : Stepping) (starting : Option StartPlace) : ProgressEntry.Grows A (endOverRuns A starting) := by
  rw [endOverRuns_eq]
  refine ProgressEntry.grows_append (runEnds A.s A.effects starting).1 (by simp) ?_
  exact (foldOK_runEnds A.s A.effects starting).2.2

/-- An open run of an idle task at its place in the generation is over only where the `SettleStart` names that place. -/
theorem not_runOver {P : List (String × Int64)} {s : State} {starting : Option StartPlace} (h : InvAt P s)
    {t : Task} (ht : t ∈ s.tasks) (hst : (stepAt t t.«at»).2 = true) (hi : Idle t) {r : OpenRun} (hrt : r.task = t.id)
    (hrp : r.place = t.«at») (hrg : r.generation = s.generation)
    (hs : ∀ p, starting = some p → (p.task, p.place) ≠ (t.id, t.«at»)) : ¬ RunOver s starting r := by
  rintro (hR | ⟨-, hg | hL⟩)
  · cases starting with
    | none => exact hR
    | some p =>
      obtain ⟨h1, h2⟩ := hR
      exact hs p rfl (by rw [← h1, ← h2, hrt, hrp])
  · exact hg hrg
  · unfold LeftItsStep at hL
    rw [hrt, taskWithId_self h.1.1.1 ht] at hL
    dsimp only at hL
    rcases hL with hL | ⟨hl, -⟩
    · exact hL (Or.inl ⟨Or.inl hi.1, hi.2, hrp.symm, by rw [hrp]; exact hst⟩)
    · rw [h.2.1.1] at hl
      exact absurd hl (by decide)

/-- A task whose step is a merge stands at a step of its line. -/
theorem step_of_merging {t : Task} (h : phaseAt t = Merging) : (stepAt t t.«at»).2 = true := by
  unfold phaseAt stepAt at h
  unfold stepAt
  split
  · rename_i hc
    simp only [hc, ↓reduceIte] at h
    exact absurd h (by decide)
  · rfl

/-- A run of the task `id` at `p` is no run a `SettleStart` restarts where each place it names is exempt (`Q`) and
`(id, p)` is not. -/
theorem not_restarts {Q : List (String × Int64)} {starting : Option StartPlace} {r : OpenRun} {id : String}
    {p : Int64} (hs : ∀ sp, starting = some sp → (sp.task, sp.place) ∈ Q) (hq : (id, p) ∉ Q) (hrt : r.task = id)
    (hrp : r.place = p) : ¬ Restarts starting r := by
  cases starting with
  | none => exact fun hR => hR
  | some sp =>
    intro hR
    dsimp only [Restarts] at hR
    have hm := hs sp rfl
    rw [← hR.1, ← hR.2, hrt, hrp] at hm
    exact hq hm

/-- An open run of the generation of the stale step a task idle at its merge runs again is over only where the
`SettleStart` names its place: the task runs that step again in place there (`RerunsAt`), and the tree does not linger
(`NoHolds`). -/
theorem not_runOver_rerun {P : List (String × Int64)} {s : State} {starting : Option StartPlace} (h : InvAt P s)
    {t : Task} (ht : t ∈ s.tasks) {p : Int64} (hra : MergeRerunAt t p) {r : OpenRun} (hrt : r.task = t.id)
    (hrp : r.place = p) (hrg : r.generation = s.generation) (hs : ¬ Restarts starting r) :
    ¬ RunOver s starting r := by
  rintro (hR | ⟨-, hg | hL⟩)
  · exact hs hR
  · exact hg hrg
  · unfold LeftItsStep at hL
    rw [hrt, taskWithId_self h.1.1.1 ht] at hL
    dsimp only at hL
    rcases hL with hL | ⟨hl, -⟩
    · exact hL (Or.inr ⟨⟨Or.inl hra.1.1, hra.1.2, rfl, step_of_merging hra.2.1⟩, hra.2.1, by rw [hrp]; exact hra.2.2⟩)
    · rw [h.2.1.1] at hl
      exact absurd hl (by decide)

/-- **The run end keeps the invariant**, the place a `SettleStart` names exempt. The stale step a task idle at its
merge runs again stays carried outside the exemptions: its open run of the generation is not over and an owe of it is
withdrawn by no run that ends (`not_runOver_rerun`, `OwesApart`), its held start stays, and the run end starts
nothing. -/
theorem endOverRuns_keeps {P Q : List (String × Int64)} {A : Stepping} {starting : Option StartPlace}
    (h : ProgressEntry.Keeps P A) (hPQ : ∀ x ∈ P, x ∈ Q) (hs : ∀ p, starting = some p → (p.task, p.place) ∈ Q) :
    ProgressEntry.Keeps Q (endOverRuns A starting) := by
  refine h.step (endOverRuns_grows A starting) fun hi => Or.inr ?_
  have hE := endOverRuns_eq A starting
  have hF := foldOK_runEnds A.s A.effects starting
  have hEo : (endOverRuns A starting).s.owed = (runEnds A.s A.effects starting).2.1 := by rw [hE]
  have hEr : (endOverRuns A starting).s.openRuns =
      A.s.openRuns.filter (fun r => !decide (RunOver A.s starting r)) := by rw [hE]
  refine core_shrink hi hPQ (by rw [hE]) (by rw [hE]) (by rw [hE]) (by rw [hE]) (by rw [hE]) (by rw [hE])
    (by rw [hE]) (by rw [hE]) (by rw [hE]) (by rw [hE]) (by rw [hE]) (by rw [hE]) (by rw [hE]) (by rw [hE])
    (fun o ho => hF.1 o (hEo ▸ ho)) (fun r hr => (List.mem_filter.mp (hEr ▸ hr)).1) ?_ ?hrr
  case hrr =>
    -- the stale step a task idle at its merge runs again stays carried
    intro t ht _ p hra hpq hrc
    have hgen : (endOverRuns A starting).s.generation = A.s.generation := by rw [hE]
    have hw : (endOverRuns A starting).s.agentWaiters = A.s.agentWaiters := by rw [hE]
    have hrn : (endOverRuns A starting).s.runs = A.s.runs := by rw [hE]
    have harch : (endOverRuns A starting).s.ownArchitect = A.s.ownArchitect := by rw [hE]
    have htv : (endOverRuns A starting).s.tasks.map view = A.s.tasks.map view := by rw [hE]
    rcases hrc with ⟨o, ho, hot, hop⟩ | ⟨r0, hm, h1, h2, h3⟩ | ⟨i, hh⟩ | hns
    · -- the owe stays: a run that withdraws it is that step's run of the generation, which is not over
      refine Or.inl ⟨o, hEo ▸ hF.2.1 o ho fun r hr hov _ _ => ?_, hot, hop⟩
      cases hwo : OwedFor r o
      · rfl
      · exfalso
        simp only [OwedFor, Bool.and_eq_true, decide_eq_true_eq, beq_iff_eq] at hwo
        obtain ⟨⟨⟨hpos, e1⟩, e2⟩, e3⟩ := hwo
        obtain ⟨hp, hg⟩ := hi.1.2.2.2.2.2.2.1 o ho r hr e1.symm e2.symm e3.symm hpos
        have hrt : r.task = t.id := by rw [← e1, hot]
        have hrp : r.place = p := by rw [hp, hop]
        exact not_runOver_rerun hi ht hra hrt hrp hg (not_restarts hs hpq hrt hrp) hov
    · -- the open run stays open
      refine Or.inr (Or.inl ⟨r0, ?_, h1, h2, by rw [hgen]; exact h3⟩)
      rw [hEr]
      refine List.mem_filter.mpr ⟨hm, ?_⟩
      simp only [decide_eq_false (not_runOver_rerun hi ht hra h1 h2 h3 (not_restarts hs hpq h1 h2)),
        Bool.not_false]
    · exact Or.inr (Or.inr (Or.inl ⟨i, ProgressEntry.rerunHeld_of hh rfl hw hgen harch htv⟩))
    · -- the run end starts nothing
      refine Or.inr (Or.inr (Or.inr fun hs => hns ?_))
      rcases hs with ⟨o, ho, e1, e2⟩ | ⟨w, hm, e1, e2, e3⟩ | ⟨r, hm, e1, e2, e3⟩ | ⟨r, hm, e1, e2⟩
      · exact Or.inl ⟨o, hF.1 o (hEo ▸ ho), e1, e2⟩
      · exact Or.inr (Or.inl ⟨w, hw ▸ hm, e1.trans hgen, e2, e3⟩)
      · exact Or.inr (Or.inr (Or.inl ⟨r, (List.mem_filter.mp (hEr ▸ hm)).1, e1.trans hgen, e2, e3⟩))
      · exact Or.inr (Or.inr (Or.inr ⟨r, hrn ▸ hm, e1, e2⟩))
  intro t ht hq hidle hic
  have hq' : (t.id, t.«at») ∉ Q := hq rfl
  have hns : ∀ p, starting = some p → (p.task, p.place) ≠ (t.id, t.«at») := fun p hp he => hq' (he ▸ hs p hp)
  have hc : CarriedEx P A.s t := (hi.2.2.1 t ht).2.2 fun hp => hq' (hPQ _ hp)
  have hgen : (endOverRuns A starting).s.generation = A.s.generation := by rw [hE]
  by_cases hz : t.«at» = 0
  · exact Or.inr (Or.inr (Or.inr (Or.inr (Or.inr hz))))
  have hst : (stepAt t t.«at»).2 = true := (hc.2.2.1 hidle.1).resolve_right fun h => hz h.1
  by_cases hor : OpenRunAt A.s t
  · -- an open run of the task at its place in the generation stays open
    obtain ⟨r, hr, hrt, hrp, hrg⟩ := hor
    refine Or.inr (Or.inl ⟨r, ?_, hrt, hrp, by rw [hgen]; exact hrg⟩)
    rw [hEr]
    refine List.mem_filter.mpr ⟨hr, ?_⟩
    simp only [decide_eq_false (not_runOver hi ht hst hidle hrt hrp hrg hns), Bool.not_false]
  rcases hic with ⟨o, ho, hot, hop⟩ | hic | hic | hic | hic | hic
  · -- the owe stays: a run that withdraws it is at its place in the generation, which `hor` refutes
    refine Or.inl ⟨o, hEo ▸ hF.2.1 o ho fun r hr _ _ _ => ?_, hot, hop⟩
    cases hw : OwedFor r o
    · rfl
    · exfalso
      simp only [OwedFor, Bool.and_eq_true, decide_eq_true_eq, beq_iff_eq] at hw
      obtain ⟨⟨⟨hpos, h1⟩, h2⟩, h3⟩ := hw
      obtain ⟨hp, hg⟩ := hi.1.2.2.2.2.2.2.1 o ho r hr h1.symm h2.symm h3.symm hpos
      exact hor ⟨r, hr, by rw [← h1, hot], by rw [hp, hop], hg⟩
  · exact absurd hic hor
  · exact Or.inr (Or.inr (Or.inl hic))
  · exact Or.inr (Or.inr (Or.inr (Or.inl hic)))
  · have hch : (endOverRuns A starting).s.closeHeld = A.s.closeHeld := by rw [hE]
    exact Or.inr (Or.inr (Or.inr (Or.inr (Or.inl (by rw [hch]; exact hic)))))
  · exact absurd hic hz

/-! ## `SettleStart` -/

theorem step_settleStart {s : State} {e : Event} (hk : e.kind = EventSettleStart) :
    step s e = settleStart s e.«at» e.starting := by
  simp [step, hk, EventReport, EventDelivered, EventPullRequest, EventAgentAvailable, EventAwaitAgent, EventSettle,
    EventSettleStart]

theorem pendAfter_settleStart {P : List (String × Int64)} {e : Event} (hk : e.kind = EventSettleStart) :
    pendAfter P e = P ++ [(e.starting.task, e.starting.place)] := by
  simp [pendAfter, hk, EventAwaitAgent, EventSettleStart]

/-- **`SettleStart` keeps the invariant within a fact**: the start it precedes is owed to the fact, so the ledger
exempts its place, the task's own place or the stale step's it runs again at its merge. -/
theorem eventKeeps_settleStart : EventKeeps step EventSettleStart := by
  intro e s P hk h _ hid
  rw [step_settleStart hk] at hid ⊢
  rw [pendAfter_settleStart hk]
  unfold settleStart at hid ⊢
  have h0 : ProgressEntry.Keeps P { s, effects := [], «at» := e.«at» } := ProgressEntry.Keeps.start h
  have h1 := endOverRuns_keeps (Q := P ++ [(e.starting.task, e.starting.place)]) (starting := some e.starting) h0
    (fun x hx => List.mem_append_left _ hx) (fun p hp => by cases hp; simp)
  exact h1.invAt hid

/-! ## The exemption of a rerun's start in progress (`SettleStartExemptCx`)

The ledger exempts what a task carries at its merge for the stale step it runs again at `p` while the fact owes that
step's start (`(t.id, p) ∈ P`, `CarriedEx`; Main's decision B of 2026-12-20). The exemption is needed
(`exempt_needed`): task `t` stands idle at its merge (3) with its stale step at 2 to run again, carried by that step's
open run alone, whose run row the raised runs hold. A `SettleStart` of `t` at 2 (`handActs`' shape: entry 0, no role)
ends that run (`Restarts`), and then nothing carries the step while the raised runs still name it (`RerunStarted`). The
state keeps the invariant and the event meets its contract; after it the ledger holds with the start owed, while the
reading before the decision (`LedgerOld`, which reads `Carried` of every task outside `P` by its own place) fails at
`t`. The exemption hides no stall (`exempt_control`): in the same state after the event, a ledger whose `P` does not
name `(t, 2)` reads that step and finds it not carried (`Ledger.rerun`). -/

namespace SettleStartExemptCx

/-- The ledger before decision B: every task outside `P`, by its own place, carries `Carried` whole. -/
def LedgerOld (P : List (String × Int64)) (s : State) : Prop :=
  ∀ t ∈ s.tasks, (t.state = TaskPassed → Int64.ofNat t.line.length < t.«at» + 1 ∧ 0 < t.line.length) ∧
    (t.state = TaskRunning → t.wait = WaitAgent → ∃ i, HeldStart s t i) ∧
    ((t.id, t.«at») ∉ P → Carried s t)

def exImplStep : LineStep :=
  { (default : LineStep) with phase := Implementing, role := Implementer, claim := "ci", implements := true }
def exTestStep : LineStep := { (default : LineStep) with phase := Testing, role := Tester, claim := "ct" }
def exMergeStep : LineStep := { (default : LineStep) with phase := Merging, role := Merger, claim := "cm" }

/-- `t` stands idle at its merge (3), its own pull request open, its test (2) to run again. -/
def exemptTask : Task :=
  { (default : Task) with
    id := "t", line := [exImplStep, exTestStep, exMergeStep], «at» := 3, state := TaskRunning,
    pullState := PullRequestOpen, reruns := [2] }

/-- The open run of `t`'s test at 2 in the generation, beside the merge, and its run row. -/
def exRerunRun : OpenRun :=
  { (default : OpenRun) with
    generation := 1, task := "t", place := 2, role := Tester, claim := "ct", entry := 1, retroOpen := true }
def exRerunRow : Run :=
  { (default : Run) with task := "t", place := 2, role := Tester, claim := "ct", entry := 1, phase := Testing }

def exemptPre : State :=
  { (default : State) with
    issue := "LEG-1", generation := 1, tasks := [exemptTask], runs := [exRerunRow], runningAgentsKnown := true,
    openRuns := [exRerunRun] }

/-- The `SettleStart` of `t`'s test at 2, as a hand-off's (`handActs`: entry 0, no role). -/
def exemptStart : Event := NewSettleStartAgain 300 "t" 2 0 ""

/-- The state the `SettleStart` leaves: the run ended (its `end_step` the effect 1). -/
def exemptPost : State := { exemptPre with openRuns := [], lastEffect := 1 }

theorem exPost_eq : (step exemptPre exemptStart).1 = exemptPost := by decide +kernel

theorem exPend_eq : pendAfter [] exemptStart = [("t", 2)] := by decide +kernel

theorem exRerun_at {p : Int64} (h : MergeRerunAt exemptTask p) : p = 2 := by
  have hh := h.2.2
  have hr : exemptTask.reruns.head? = some (2 : Int64) := rfl
  rw [hr] at hh
  exact (Option.some.inj hh).symm

theorem exPre_tasks : exemptPre.tasks = [exemptTask] := rfl
theorem exPost_tasks : exemptPost.tasks = [exemptTask] := rfl

/-- After the event nothing carries `t`'s test at 2: no owe, no open run, no held start, and the raised runs name it. -/
theorem exPost_not_carried : ¬ MergeRerunCarried exemptPost exemptTask 2 := by
  rintro (h | h | ⟨i, hi, -⟩ | h)
  · exact absurd h (by decide +kernel)
  · exact absurd h (by decide +kernel)
  · have hl : exemptPost.agentWaiters.length = 0 := by decide +kernel
    rw [hl] at hi
    exact Nat.not_lt_zero _ hi
  · exact h (by decide +kernel)

theorem exPre_contract : Contract exemptPre := by
  unfold Contract
  refine ⟨by unfold Rows.Contract Rows.ImplementsAtSteps; decide +kernel, rfl, by decide +kernel,
    ⟨fun _ => 0, by decide +kernel⟩, ⟨by unfold OneMerge; decide +kernel, by decide +kernel⟩, by decide +kernel,
    by unfold OwesApart; decide +kernel, by unfold EntriesBelow; decide +kernel,
    ⟨by unfold RunsApart; decide +kernel, by decide +kernel⟩, by decide +kernel⟩

/-- Before the event `t` carries its test at 2 by the open run. -/
theorem exPre_ledger : Ledger [] exemptPre := by
  intro x hx
  rw [exPre_tasks] at hx
  have hx' : x = exemptTask := List.mem_singleton.mp hx
  subst hx'
  refine ⟨by decide +kernel, fun _ hw => absurd hw (by decide +kernel), fun _ => ?_⟩
  refine ⟨by decide +kernel, by decide +kernel, by decide +kernel, by decide +kernel, by decide +kernel,
    by decide +kernel, by decide +kernel, fun _ => by unfold IdleCarried; decide +kernel,
    fun _ hw => absurd hw (by decide +kernel), fun p hra _ => ?_⟩
  rw [exRerun_at hra]
  exact Or.inr (Or.inl (by decide +kernel))

theorem exPre_inv : InvAt [] exemptPre :=
  ⟨exPre_contract, by unfold NoHolds; decide +kernel, exPre_ledger, by unfold Occupants; decide +kernel⟩

/-- After the event the ledger with `t`'s start at 2 owed holds: that step is exempt there. -/
theorem exPost_ledger : Ledger [("t", 2)] exemptPost := by
  intro x hx
  rw [exPost_tasks] at hx
  have hx' : x = exemptTask := List.mem_singleton.mp hx
  subst hx'
  refine ⟨by decide +kernel, fun _ hw => absurd hw (by decide +kernel), fun _ => ?_⟩
  exact ⟨by decide +kernel, by decide +kernel, by decide +kernel, by decide +kernel, by decide +kernel,
    by decide +kernel, by decide +kernel, fun _ => by unfold IdleCarried; decide +kernel,
    fun _ hw => absurd hw (by decide +kernel),
    fun p hra hp => (hp (by rw [exRerun_at hra]; decide +kernel)).elim⟩

/-- **The exemption is needed.** The state keeps the invariant, the `SettleStart` of `t`'s test at 2 meets the contract
on events and mints ids above 0, and after it the ledger with that start owed holds; the reading before decision B
fails there: `t`, outside the starts owed by its own place, stands idle at its merge with its test at 2 to run again,
and does not carry `Carried`. -/
theorem exempt_needed :
    InvAt [] exemptPre ∧ EventOK exemptPre exemptStart ∧ IdsPositive (step exemptPre exemptStart).2 ∧
      Ledger (pendAfter [] exemptStart) (step exemptPre exemptStart).1 ∧
      exemptTask ∈ (step exemptPre exemptStart).1.tasks ∧
      (exemptTask.id, exemptTask.«at») ∉ pendAfter [] exemptStart ∧ MergeRerunAt exemptTask 2 ∧
      ¬ Carried (step exemptPre exemptStart).1 exemptTask ∧
      ¬ LedgerOld (pendAfter [] exemptStart) (step exemptPre exemptStart).1 := by
  have hok : EventOK exemptPre exemptStart := by
    refine ⟨fun h => ?_, fun h => ?_, fun h => ?_, fun h => ?_, fun h => ?_⟩ <;> exact absurd h (by decide +kernel)
  have hids : IdsPositive (step exemptPre exemptStart).2 := by unfold IdsPositive; decide +kernel
  rw [exPost_eq, exPend_eq]
  have hnc : ¬ Carried exemptPost exemptTask := fun h =>
    exPost_not_carried (h.2.2.2.2.2.2.2.2.2 2 (by decide +kernel))
  refine ⟨exPre_inv, hok, hids, exPost_ledger, by decide +kernel, by decide +kernel, by decide +kernel, hnc,
    fun h => ?_⟩
  exact hnc ((h exemptTask (by decide +kernel)).2.2 (by decide +kernel))

/-- **The control: the exemption hides no stall.** In the same state after the event, a ledger whose `P` names neither
`t`'s own place nor its test at 2, `[]` among them, reads that step and finds it not carried. -/
theorem exempt_control :
    ¬ Ledger [] (step exemptPre exemptStart).1 ∧
      ∀ P : List (String × Int64), (exemptTask.id, exemptTask.«at») ∉ P → (exemptTask.id, (2 : Int64)) ∉ P →
        ¬ Ledger P (step exemptPre exemptStart).1 := by
  rw [exPost_eq]
  have hall : ∀ P : List (String × Int64), (exemptTask.id, exemptTask.«at») ∉ P →
      (exemptTask.id, (2 : Int64)) ∉ P → ¬ Ledger P exemptPost := fun P hq hp h =>
    exPost_not_carried (Ledger.rerun h (by decide +kernel) hq (by decide +kernel) hp)
  exact ⟨hall [] List.not_mem_nil List.not_mem_nil, hall⟩

end SettleStartExemptCx

/-! ## The join of the carried joins -/

theorem view_joinedTask (t : Task) : view (SettleKeeps.joinedTask t) = view t := by
  unfold SettleKeeps.joinedTask
  split <;> rfl

theorem lastOf_mem : ∀ (last : Core.EffectID) (es : List Effect),
    SettleKeeps.lastOf last es = last ∨ SettleKeeps.lastOf last es ∈ (SettleKeeps.numbered last es).map (·.id)
  | _, [] => Or.inl rfl
  | last, _ :: es => by
    rcases lastOf_mem (last + 1) es with h | h
    · exact Or.inr (by simp [SettleKeeps.lastOf, SettleKeeps.numbered, h])
    · exact Or.inr (by simp only [SettleKeeps.lastOf, SettleKeeps.numbered, List.map_cons, List.mem_cons] at h ⊢
                       exact Or.inr h)

theorem joinCarried_grows (C : Stepping) : ProgressEntry.Grows C (joinCarried C) := by
  obtain ⟨h1, h2⟩ := SettleKeeps.joinedAgain_joinCarried C
  cases hl : C.s.lingers
  · rw [h2 hl]
    exact ProgressEntry.grows_append (SettleKeeps.numbered C.s.lastEffect (SettleKeeps.carriedJoins C.s.tasks)) (by simp)
      (lastOf_mem _ _)
  · rw [h1 hl]; exact ProgressEntry.Grows.refl C

theorem joinCarried_same (C : Stepping) : ProgressEntry.Same C.s (joinCarried C).s := by
  obtain ⟨h1, h2⟩ := SettleKeeps.joinedAgain_joinCarried C
  cases hl : C.s.lingers
  · rw [h2 hl]
    refine ⟨?_, rfl, rfl, rfl, rfl, rfl, rfl, rfl, rfl, rfl, rfl, rfl, rfl, rfl, rfl, rfl, rfl, rfl⟩
    simp only [List.map_map]
    exact List.map_congr_left fun t _ => view_joinedTask t
  · rw [h1 hl]; exact ProgressEntry.Same.refl _

/-- **The join of the carried joins keeps the invariant.** -/
theorem joinCarried_keeps {P : List (String × Int64)} {C : Stepping} (h : ProgressEntry.Keeps P C) : ProgressEntry.Keeps P (joinCarried C) :=
  h.frame (joinCarried_same C) (joinCarried_grows C)

/-! ## The release of a retro held for children -/

/-- Where no task is held for its children, the release moves nothing. -/
theorem releaseHeldRetro_unheld (st : Stepping) (h : ∀ t ∈ st.s.tasks, t.state ≠ TaskHeldForChildren) :
    releaseHeldRetro st = st := by
  unfold releaseHeldRetro
  simp only [Std.Legacy.Range.forIn_eq_forIn_range', Id.run_bind, Id.run_pure]
  split
  · rfl
  · have hsize : [:st.s.tasks.length].size = st.s.tasks.length := by simp [Std.Legacy.Range.size]
    rw [hsize]
    refine forIn_range_induct _ _ _ (fun _ b => b = st) rfl ?_
    intro k b hk hb
    rw [hb]
    refine ⟨st, ?_, rfl⟩
    have hs : (st.s.tasks.getD k default).state ≠ TaskHeldForChildren := h _ (getD_mem hk)
    have hc : (!(stepAt (st.s.tasks.getD k default) (st.s.tasks.getD k default).«at»).2 ||
        (st.s.tasks.getD k default).state != TaskHeldForChildren) = true := by
      simp only [Bool.or_eq_true, bne_iff_ne, ne_eq]
      exact Or.inr hs
    simp only [hc, ↓reduceIte]
    rfl

/-- Under the invariant, the release moves nothing. -/
theorem releaseHeldRetro_inv {P : List (String × Int64)} {st : Stepping} (h : InvAt P st.s) :
    releaseHeldRetro st = st :=
  releaseHeldRetro_unheld st fun t ht => (h.2.1.2.2.2.2.1 t ht).2.1

/-! ## The release's effects -/

/-- The release only adds effects, keeping their ids, given that an entry does. -/
theorem grows_releaseHeldRetro_of
    (hE : ∀ (st : Stepping) (t : Task) (mb : Bool) (c : Handoff) (reason : String) (n : Notice),
      ProgressEntry.Grows st (enter st t mb c reason n)) (st : Stepping) : ProgressEntry.Grows st (releaseHeldRetro st) := by
  unfold releaseHeldRetro
  simp only [Std.Legacy.Range.forIn_eq_forIn_range', Id.run_bind, Id.run_pure]
  split
  · exact ProgressEntry.Grows.refl _
  · have hsize : [:st.s.tasks.length].size = st.s.tasks.length := by simp [Std.Legacy.Range.size]
    rw [hsize]
    refine forIn_range_induct _ _ _ (fun _ b => ProgressEntry.Grows st b) (ProgressEntry.Grows.refl _) ?_
    intro k b _ hb
    try dsimp only
    split
    · exact ⟨_, rfl, hb⟩
    split
    · exact ⟨_, rfl, hb⟩
    split
    · exact ⟨_, rfl, hb.trans (grows_holdRetro _ _ _ _ _)⟩
    · refine ⟨_, rfl, hb.trans (ProgressEntry.Grows.trans ?_ (hE _ _ _ _ _ _))⟩
      exact ProgressEntry.grows_of_eq rfl rfl

/-- The release keeps the invariant: under it, it moves nothing; on a wrapped counter it only adds effects. -/
theorem releaseHeldRetro_keeps_of
    (hE : ∀ (st : Stepping) (t : Task) (mb : Bool) (c : Handoff) (reason : String) (n : Notice),
      ProgressEntry.Grows st (enter st t mb c reason n)) {P : List (String × Int64)} {st : Stepping} (h : ProgressEntry.Keeps P st) :
    ProgressEntry.Keeps P (releaseHeldRetro st) := by
  rcases h with hb | hi
  · exact Or.inl (hb.grows (grows_releaseHeldRetro_of hE st))
  · rw [releaseHeldRetro_inv hi]; exact Or.inr hi

/-! ## The settle's last pass -/

/-- A predicate every pass of a loop keeps holds of what the loop hands back. -/
theorem forIn_holds {α β : Type} (P : β → Prop) {l : List α} {init : β} {f : α → β → Id (ForInStep β)}
    (h0 : P init) (hf : ∀ a ∈ l, ∀ b, P b → P (Id.run (f a b)).value) : P (Id.run (forIn l init f)) := by
  induction l generalizing init with
  | nil => exact h0
  | cons a l ih =>
    rw [List.forIn_cons]
    have h1 := hf a List.mem_cons_self init h0
    generalize f a init = m at h1 ⊢
    cases m with
    | yield y => exact ih h1 fun b hb => hf b (List.mem_cons_of_mem _ hb)
    | done y => exact h1

/-- A rejoin at an index past the tasks moves nothing. -/
theorem rejoinAttester_past (st : Stepping) (ti : Nat) (h : st.s.tasks.length ≤ ti) : rejoinAttester st ti = st := by
  have hd : st.s.tasks.getD ti default = default := by
    simp [List.getD_eq_getElem?_getD, List.getElem?_eq_none h]
  unfold rejoinAttester
  simp only [Id.run, hd]
  have h1 : (stepAt (default : Task) (firstAttesting default)).2 = false := by decide
  simp [h1]
  rfl

/-- The place a return sends a task to is a step of its line. -/
theorem lastImplementation_step {P : List (String × Int64)} {st : Stepping} (h : InvAt P st.s) {k : Nat}
    (hk : k < st.s.tasks.length) (h0 : lastImplementation (st.s.tasks.getD k default) ≠ 0) :
    (stepAt (st.s.tasks.getD k default) (lastImplementation (st.s.tasks.getD k default))).2 = true :=
  ((Rows.lastImplementation_spec _ (h.1.1.2.2 _ (getD_mem hk))).1 h0).1

/-- **The settle's last pass keeps the invariant**, given what a return (`returnMoved`, the copy's `returnInput`) and a
rejoin (`rejoinAttester`) keep; while a task verifies it holds a task it would return (`waitVerifying`), which keeps the
invariant (`ProgressEntry.waitVerifying_keeps`). -/
theorem returnLacking_keeps_of
    (hRM : ∀ (Q : List (String × Int64)) (st : Stepping) (id : String) (why : FailedInput), ProgressEntry.Keeps Q st →
      (taskIndex st.s.tasks id).1 < st.s.tasks.length →
      lastImplementation (st.s.tasks.getD (taskIndex st.s.tasks id).1 default) ≠ 0 →
      ProgressEntry.Keeps Q (returnMoved st id why))
    (hRJ : ∀ (Q : List (String × Int64)) (st : Stepping) (ti : Nat), ProgressEntry.Keeps Q st →
      ti < st.s.tasks.length → ProgressEntry.Keeps Q (rejoinAttester st ti))
    {P : List (String × Int64)} {st : Stepping} (h : ProgressEntry.Keeps P st) :
    ProgressEntry.Keeps P (returnLacking st) := by
  rw [returnLacking_eq]
  split
  · exact h
  · refine forIn_holds (fun b : Stepping => ProgressEntry.Keeps P b) h fun t _ b hb => ?_
    show ProgressEntry.Keeps P (lackingStep st.s t b)
    unfold lackingStep
    split
    · rename_i hc
      split
      · exact ProgressEntry.waitVerifying_keeps hb _
      have h0 : lastImplementation (b.s.tasks.getD (taskIndex b.s.tasks t.id).1 default) ≠ 0 := by
        simp only [Bool.and_eq_true, bne_iff_ne, ne_eq] at hc
        exact hc.2
      have hlt : (taskIndex b.s.tasks t.id).1 < b.s.tasks.length := by
        by_cases hl : (taskIndex b.s.tasks t.id).1 < b.s.tasks.length
        · exact hl
        · exfalso
          apply h0
          have hd : b.s.tasks.getD (taskIndex b.s.tasks t.id).1 default = default := by
            simp [List.getD_eq_getElem?_getD, List.getElem?_eq_none (Nat.le_of_not_lt hl)]
          rw [hd]
          decide
      exact hRM P b t.id _ hb hlt h0
    · split
      · by_cases hl : (taskIndex b.s.tasks t.id).1 < b.s.tasks.length
        · exact hRJ P b _ hb hl
        · rw [rejoinAttester_past b _ (Nat.le_of_not_lt hl)]; exact hb
      · split
        · exact readForward_of (P := ProgressEntry.Keeps P) hb
            (fun f _ => hb.frame (by constructor <;> rfl) (ProgressEntry.grows_emit b f)) _ _
        · exact hb

/-! ## `Settle` -/

theorem step_settle {s : State} {e : Event} (hk : e.kind = EventSettle) : step s e = settle s e.«at» := by
  simp [step, hk, EventReport, EventDelivered, EventPullRequest, EventAgentAvailable, EventAwaitAgent, EventSettle]

/-- **`Settle` keeps the invariant within a fact**, given what the settle of the attestations, an entry's effects, a
return and a rejoin keep. -/
theorem eventKeeps_settle_of
    (hSA : ∀ (Q : List (String × Int64)) (st : Stepping), ProgressEntry.Keeps Q st →
      ProgressEntry.Keeps Q (settleAttestations st))
    (hE : ∀ (st : Stepping) (t : Task) (mb : Bool) (c : Handoff) (reason : String) (n : Notice),
      ProgressEntry.Grows st (enter st t mb c reason n))
    (hRM : ∀ (Q : List (String × Int64)) (st : Stepping) (id : String) (why : FailedInput), ProgressEntry.Keeps Q st →
      (taskIndex st.s.tasks id).1 < st.s.tasks.length →
      lastImplementation (st.s.tasks.getD (taskIndex st.s.tasks id).1 default) ≠ 0 →
      ProgressEntry.Keeps Q (returnMoved st id why))
    (hRJ : ∀ (Q : List (String × Int64)) (st : Stepping) (ti : Nat), ProgressEntry.Keeps Q st →
      ti < st.s.tasks.length → ProgressEntry.Keeps Q (rejoinAttester st ti)) :
    EventKeeps step EventSettle := by
  intro e s P hk h _ hid
  rw [step_settle hk] at hid ⊢
  have hpend : pendAfter P e = P := by simp [pendAfter, hk, EventAwaitAgent, EventSettleStart, EventSettle]
  rw [hpend]
  unfold settle at hid ⊢
  have h0 : ProgressEntry.Keeps P { s, effects := [], «at» := e.«at» } := ProgressEntry.Keeps.start h
  have h1 := endOverRuns_keeps (starting := none) (hSA P _ (ProgressEntry.releaseVerifying_keeps h0)) (fun x hx => hx)
    (fun p hp => by cases hp)
  exact (returnLacking_keeps_of hRM hRJ (joinCarried_keeps (releaseHeldRetro_keeps_of hE h1))).invAt hid

/-- info: 'Workflow.ProgressSettle.eventKeeps_settleStart' depends on axioms: [propext, Classical.choice, Quot.sound] -/
#guard_msgs in #print axioms eventKeeps_settleStart
/-- info: 'Workflow.ProgressSettle.endOverRuns_keeps' depends on axioms: [propext, Classical.choice, Quot.sound] -/
#guard_msgs in #print axioms endOverRuns_keeps
/-- info: 'Workflow.ProgressSettle.joinCarried_keeps' depends on axioms: [propext, Classical.choice, Quot.sound] -/
#guard_msgs in #print axioms joinCarried_keeps
/-- info: 'Workflow.ProgressSettle.releaseHeldRetro_inv' depends on axioms: [propext, Classical.choice, Quot.sound] -/
#guard_msgs in #print axioms releaseHeldRetro_inv

/-- info: 'Workflow.ProgressSettle.eventKeeps_settle_of' depends on axioms: [propext, Classical.choice, Quot.sound] -/
#guard_msgs in #print axioms eventKeeps_settle_of
/--
info: 'Workflow.ProgressSettle.SettleStartExemptCx.exempt_needed' depends on axioms: [propext, Classical.choice, Quot.sound]
-/
#guard_msgs in #print axioms SettleStartExemptCx.exempt_needed
/--
info: 'Workflow.ProgressSettle.SettleStartExemptCx.exempt_control' depends on axioms: [propext, Classical.choice, Quot.sound]
-/
#guard_msgs in #print axioms SettleStartExemptCx.exempt_control

end Workflow.ProgressSettle
