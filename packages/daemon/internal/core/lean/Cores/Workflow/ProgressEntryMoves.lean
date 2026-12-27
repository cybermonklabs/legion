import Cores.Workflow.ProgressEntryAttest

/-!
# What the moves keep of the invariant within a fact

INFRA-6532. The `Step.lean` functions that move a task (`enter`, `moveOn`, `returnInput`, `returnInputs`,
`returnAttested`, `returnWork`), each with what it keeps of `InvAt` (`ProgressEntry.Keeps`) and `Grows`.

- `enter`: under `NoHolds` no hold is taken (`holdsStart_free`); the task, re-read with the view it was written with,
  accepts at an acceptance (an idle task at an acceptance carries it), waits for its busy agent (`waitAgent`), or enters
  ready (`enterReady`), and where it enters its merge with stale steps to run again (S3) the first of them is owed or
  held at its own place, a step and no merge by the contract's `RerunPlaces` (`afterEntry_keeps`). Its exemption leaves
  the list. Its holds (`holdRetro`, `awaitChildren`, `rememberHeldRetroAgent`) only add effects and write tasks, so
  `enter` grows on every branch. A move that writes the task before `enter` states the invariant where `enter` has
  forgotten the task's running agent (`enter_keeps_of`), so no occupant names the task it writes.
- `moveOn`: where the merge's gate holds the task, it waits for its attestation and carries it
  (`passAttested_held_keeps`, through `waitAttestation_keepsQ`); else at its line's end it is passed or done, waiting
  for nothing (carried), or it is put at its next place, a step since that place is not past its line's end
  (`stepAt_next`), and entered (`enter_keeps_of`). Its exemptions leave the list.
- `returnInput`: the input is put running at the place, a step of its line, waiting for nothing, and entered moved
  back; marking its owed start failed (`oweFailedFrom`) keeps the effects' ids, and marking its held start failed
  (`setAgentWaitFailure`) keeps every held start, since `invalidAgentWait` reads no `start.failed`. Where no task has
  the id, `taskIndex` answers index 0 and the task there is returned; the exemptions of the absent id stand for no task
  (`Keeps.drop`).
- `returnInputs`: each input it returns has an implementation step at its last implementing place
  (`Rows.lastImplementation_spec` under the contract's bound on a line), so `returnInput_keeps` applies.
- `returnAttested`: where it returns failed inputs, the task waits for its attestation (carried: the plan attests and
  the task implements nothing) and its exemptions leave the list; the tells keep every field the invariant reads.
- `returnWork`: where `returnAttested` returns, as there; else the task is put running at its return place (a step:
  the named place, the first implementation step before it, or its own place) and entered moved back.
-/

namespace Workflow.ProgressEntry

open Workflow Progress

set_option linter.unusedSimpArgs false

/-! ## `enter` -/

theorem grows_holdRetro (st : Stepping) (ti : Nat) (t : Task) (hold : RetroHold) (n : Notice) :
    Grows st (holdRetro st ti t hold n) := by
  unfold holdRetro
  simp only [Id.run_bind, Id.run_pure]
  split
  · exact ((grows_putTask _ _ _).trans (grows_tellEnded _ _)).trans (grows_emit _ _)
  · exact (grows_putTask _ _ _).trans (grows_tellEnded _ _)

theorem grows_awaitChildren (st : Stepping) (ti : Nat) (t : Task) (mb : Bool) (c : Handoff) (n : Notice)
    {reason : String} : Grows st (awaitChildren st ti t mb c n reason) := by
  unfold awaitChildren
  simp only [Id.run_bind, Id.run_pure]
  split
  all_goals exact ((grows_of_eq rfl rfl).trans (grows_emit _ _)).trans (grows_emit _ _)

theorem grows_rememberHeldRetroAgent (st : Stepping) (task : String) :
    Grows st (rememberHeldRetroAgent st task) := by
  unfold rememberHeldRetroAgent
  simp only [Id.run_bind, Id.run_pure]
  repeat' split
  all_goals first
    | exact Grows.refl _
    | exact grows_rememberRunningAgent _ _ _ _

theorem grows_holdsStart (st : Stepping) (t : Task) (mb : Bool) (c : Handoff) (n : Notice) {reason : String} :
    Grows st (holdsStart st t mb c n reason).2 := by
  unfold holdsStart
  simp only [Id.run_bind, Id.run_pure]
  repeat' split
  all_goals first
    | exact Grows.refl _
    | exact grows_putTask _ _ _
    | exact grows_holdRetro _ _ _ _ _
    | exact grows_awaitChildren _ _ _ _ _ _

/-! ## S3: what follows an entry (`afterEntry`)

A task that enters its merge with stale steps to run again (`t.reruns ≠ []`) has the start of the first of them owed, or
held for its busy agent, at that step's own place `p` (`oweRerun`: `rerunStart` on the view `{ t with «at» := p }`, its
running agent forgotten first, every task kept as it stood), and the merger is told (`tellMerger`, which writes no
field the invariant reads). The contract's rerun places (`RerunPlaces`) make `p` a step of the task's line and no
merge, so the start is owed (`rerunTail`) or held (`rerunWait_keeps`) there, and the task carries `MergeRerunCarried`
at `p`: its exemption leaves the list. -/

/-- `forgetRunningAgent` reads of the stepping only its running steps and whether they are known. -/
def forgetList (known : Bool) (ra : List AgentOccupant) (task : String) : List AgentOccupant :=
  if !known then ra
  else
    let (i, found) := taskIndex (ra.map fun a => { (default : Task) with id := a.task }) task
    if found then ra.take i ++ ra.drop (i + 1) else ra

theorem forget_list (q : Stepping) (task : String) :
    forgetRunningAgent q task =
      { q with s.runningAgents := forgetList q.s.runningAgentsKnown q.s.runningAgents task } := by
  unfold forgetRunningAgent forgetList
  cases q.s.runningAgentsKnown
  · rfl
  · generalize taskIndex (q.s.runningAgents.map fun a => { (default : Task) with id := a.task }) task = r
    obtain ⟨i, found⟩ := r
    cases found <;> rfl

/-- A write of the tasks before `forgetRunningAgent` is the same write after it. -/
theorem forget_withTasks (q : Stepping) (ts : List Task) (task : String) :
    forgetRunningAgent { q with s.tasks := ts } task = { forgetRunningAgent q task with s.tasks := ts } := by
  rw [forget_list, forget_list]
  try rfl

/-- A write of the tasks alone after a stepping grows as the stepping does. -/
theorem grows_withTasks {a b : Stepping} (g : Grows a b) (ts : List Task) : Grows a { b with s.tasks := ts } := g

theorem keeps_withTasks {P : List (String × Int64)} {E : Stepping} {ts : List Task} (h : Keeps P E)
    (he : E.s.tasks = ts) : Keeps P { E with s.tasks := ts } := by
  subst he
  exact h

/-- Telling the merger writes the pull request's told mark and a message, which no part of the invariant reads. -/
theorem fr_tellMerger (st : Stepping) (ti : Nat) : Fr st (tellMerger st ti) := by
  have hT : ∀ told : String, Fr st { st with s.pullRequest.mergerTold := told } :=
    fun _ => ⟨by same_rfl, grows_of_eq rfl rfl⟩
  unfold tellMerger
  simp only [Id.run_bind, Id.run_pure, Rows.id_pure, Rows.id_run]
  repeat' split
  all_goals first
    | exact Fr.refl _
    | exact (hT _).trans (fr_emit _ _)
    | exact hT _

private theorem fr_tellMergerApproval (st : Stepping) (ti : Nat) : Fr st (tellMergerApproval st ti) := by
  have hT : ∀ told : String, Fr st { st with s.pullRequest.mergerTold := told } :=
    fun _ => ⟨by same_rfl, grows_of_eq rfl rfl⟩
  unfold tellMergerApproval
  simp only [Id.run_bind, Id.run_pure, Rows.id_pure, Rows.id_run]
  repeat' split
  all_goals first
    | exact Fr.refl _
    | exact ((hT _).trans (fr_emit _ _)).trans (fr_emit _ _)
    | exact (hT _).trans (fr_emit _ _)
    | exact hT _

theorem tellMerger_keeps {P : List (String × Int64)} {st : Stepping} (h : Keeps P st) (ti : Nat) :
    Keeps P (tellMerger st ti) := h.fr (fr_tellMerger st ti)

/-- The row an entry writes at its place (`holdRerun`'s and `enterReady`'s). -/
def rerunRows (X : Stepping) (t : Task) (step : LineStep) : Stepping :=
  if (enteredRow X.s t step).2 = true then { X with s.rows := putRow X.s.rows (enteredRow X.s t step).1 } else X

/-- `enterReady`'s owe once its withdrawals are made, at a step that is no merge (the form of `Rows.readyTail`). -/
def rerunTail (X : Stepping) (t : Task) (step : LineStep) (claim : String) (mb : Bool) (c : Handoff)
    (reason : String) (ended : Notice) : Stepping :=
  let entry := max (highestEntry X.s.runs step.role) (roleEntry X.s.entries step.role) + 1
  let X1 := { X with s.runs := putRun X.s.runs { (default : Run) with
    task := t.id, place := t.«at», role := step.role, claim, entry, movedBack := mb, given := true } }
  let X2 := if step.role == Reviewer then { X1 with s.linked := withoutLinkedDecisions X1.s.linked } else X1
  tellEnded (rememberRunningAgent (owe X2 EffectOweTask { (default : Owe) with
    claim, role := step.role, task := t.id, place := t.«at», phase := step.phase, entry, movedBack := mb,
    report := c, reason, failed := default, fromAgentWait := false }) t step claim) ended

/-- `enterReady` from an entry at a step that is no merge: its withdrawals, then its owe (as `Rows.enterReady_eq`). -/
theorem enterReady_off (q : Stepping) (t : Task) (step : LineStep) (claim : String) (mb : Bool) (c : Handoff)
    (reason : String) (ended : Notice) (hm : step.phase ≠ Merging) :
    enterReady q t step claim mb c reason ended false default =
      rerunTail (mootOwed (rerunRows (mootAgentTask q t.id Core.EntrySuperseded) t step)
        (fun o => o.task == t.id && o.place == t.«at» && o.role == step.role) Core.EntrySuperseded)
        t step claim mb c reason ended := by
  have hm' : (step.phase == Merging) = false := by simpa using hm
  unfold enterReady rerunTail rerunRows
  simp only [Id.run_bind, Id.run_pure, Rows.id_pure, Rows.id_run, Rows.id_bind, hm', Bool.false_and,
    Bool.false_eq_true, ↓reduceIte, Bool.not_false]
  by_cases h : (enteredRow (mootAgentTask q t.id Core.EntrySuperseded).s t step).2 = true
  · simp only [h, ↓reduceIte]
    split <;> rfl
  · simp only [h, Bool.false_eq_true, ↓reduceIte]
    split <;> rfl

/-- `holdRerun` as a chain: the row, the withdrawal of the starts owed to the view, then its held start. -/
theorem holdRerun_eq (st : Stepping) (view : Task) (step : LineStep) (claim reason : String) :
    holdRerun st view step claim reason =
      waitAgent (mootOwed (rerunRows st view step)
          (fun o => o.task == view.id && o.place == view.«at» && o.role == step.role) Core.EntrySuperseded)
        view step { (default : Owe) with claim, reason }
        (mootOwed (rerunRows st view step)
          (fun o => o.task == view.id && o.place == view.«at» && o.role == step.role) Core.EntrySuperseded).«at» :=
  rfl

theorem grows_holdRerun (st : Stepping) (view : Task) (step : LineStep) (claim reason : String) :
    Grows st (holdRerun st view step claim reason) := by
  rw [holdRerun_eq]
  refine Grows.trans ?_ (grows_waitAgent _ _ _ _ _)
  refine Grows.trans ?_ (grows_mootOwed _ _ _)
  unfold rerunRows
  split
  · exact grows_of_eq rfl rfl
  · exact Grows.refl _

theorem grows_rerunStart (st : Stepping) (view : Task) (step : LineStep) (claim reason : String) :
    Grows st (rerunStart st view step claim reason) := by
  unfold rerunStart
  split
  · exact grows_holdRerun _ _ _ _ _
  · exact grows_enterReady _ _ _ _ _ _ _ _

theorem grows_oweRerun (st : Stepping) (ti : Nat) (why : String) : Grows st (oweRerun st ti why) := by
  unfold oweRerun
  dsimp only
  split
  · exact Grows.refl _
  · split
    · exact grows_withTasks ((grows_forgetRunningAgent _ _).trans (grows_rerunStart _ _ _ _ _)) _
    · exact Grows.refl _

theorem grows_bindMergePull (st : Stepping) (ti : Nat) : Grows st (bindMergePull st ti) := by
  unfold bindMergePull
  split
  · exact Grows.refl _
  · exact grows_putTask _ _ _

theorem fr_bindMergePull (st : Stepping) (ti : Nat) : Fr st (bindMergePull st ti) := by
  unfold bindMergePull
  dsimp only
  split
  · exact Fr.refl _
  · rename_i h
    have hz : (st.s.tasks.getD ti default).mergePull = 0 := by
      by_contra hn
      apply h
      simp [hn]
    refine fr_task st ti _ ?_
    simp [view, replacedAtMerge, hz]

theorem grows_prepareDeferredApprovalRerun (st : Stepping) (ti : Nat) (t : Task) :
    Grows st (prepareDeferredApprovalRerun st ti t).2 := by
  unfold prepareDeferredApprovalRerun markApprovalRerunUnavailable
  dsimp only [Id.run, pure, bind]
  repeat' split
  all_goals first | exact Grows.refl _ | exact grows_of_eq rfl rfl | exact grows_putTask _ _ _

theorem grows_withdrawAgentWaits (st : Stepping) (which : AgentWaiter → Bool) (by_ : Core.Withdrawal) :
    Grows st (withdrawAgentWaits st which by_) := by
  unfold withdrawAgentWaits
  dsimp only [Id.run, pure, bind]
  refine forIn_inv (fun b : Stepping × Nat => Grows st b.1) (Grows.refl _) fun _ _ b hb => ?_
  dsimp only [Id.run, pure, ForInStep.value]
  repeat' split
  all_goals first | exact hb | exact hb.trans (grows_removeAgentWait _ _) | exact hb.trans (grows_mootAgentWait _ _ _)

theorem grows_supersedeReruns (st : Stepping) (t : Task) : Grows st (supersedeReruns st t) := by
  unfold supersedeReruns
  dsimp only [Id.run, pure, bind]
  refine Grows.trans ?_ (grows_withdrawAgentWaits _ _ _)
  refine forIn_inv (Grows st) (Grows.refl _) fun _ _ b hb => ?_
  dsimp only [Id.run, pure, ForInStep.value]
  split
  · exact hb.trans (grows_mootOwed _ _ _)
  · exact hb

theorem grows_rerunAgain (st : Stepping) (ti : Nat) (why : String) (places : List Int64) (restart : Bool) :
    Grows st (rerunAgain st ti why places restart) := by
  unfold rerunAgain
  dsimp only
  refine (grows_bindMergePull st ti).trans ((grows_supersedeReruns _ _).trans (Grows.trans (grows_putTask _ _ _) ?_))
  split
  · exact grows_oweRerun _ _ _
  · exact Grows.refl _

theorem grows_checkMergerApproval (st : Stepping) (ti : Nat) : Grows st (checkMergerApproval st ti).2 := by
  unfold checkMergerApproval discardUnbackedApproval carryLegacyApproval markApprovalRerunUnavailable
  dsimp only [Id.run, pure, bind]
  repeat' split
  all_goals first
    | exact Grows.refl _
    | exact grows_of_eq rfl rfl
    | exact (grows_of_eq rfl rfl).trans (grows_rerunAgain _ _ _ _ _)

/-- `afterEntry` only adds effects. -/
theorem grows_afterEntry (st : Stepping) (t : Task) (step : LineStep) : Grows st (afterEntry st t step) := by
  unfold afterEntry
  split
  · exact Grows.refl _
  · dsimp only
    refine Grows.trans ?_ ((grows_checkMergerApproval _ _).trans ?_)
    · split
      · exact grows_oweRerun _ _ _
      · exact Grows.refl _
    · split
      · exact (fr_tellMergerApproval _ _).2
      · exact Grows.refl _

theorem grows_rerunTail (X : Stepping) (t : Task) (step : LineStep) (claim : String) (mb : Bool) (c : Handoff)
    (reason : String) (n : Notice) : Grows X (rerunTail X t step claim mb c reason n) := by
  unfold rerunTail
  dsimp only
  refine Grows.trans ?_ (grows_tellEnded _ _)
  refine Grows.trans ?_ (grows_rememberRunningAgent _ _ _ _)
  refine Grows.trans ?_ (grows_owe _ _ _)
  split
  · exact grows_of_eq rfl rfl
  · exact grows_of_eq rfl rfl

/-- `E` keeps of `X` the tasks, the open runs, the generation, the close's hold, the owner's architect, and each start
owed at another place than `p`. -/
def OffKept (X E : Stepping) (p : Int64) : Prop :=
  E.s.tasks = X.s.tasks ∧ E.s.openRuns = X.s.openRuns ∧ E.s.generation = X.s.generation ∧
    E.s.closeHeld = X.s.closeHeld ∧ E.s.ownArchitect = X.s.ownArchitect ∧ ∀ o ∈ X.s.owed, o.place ≠ p → o ∈ E.s.owed

theorem OffKept.trans {X Y Z : Stepping} {p : Int64} (h1 : OffKept X Y p) (h2 : OffKept Y Z p) : OffKept X Z p :=
  ⟨h2.1.trans h1.1, h2.2.1.trans h1.2.1, h2.2.2.1.trans h1.2.2.1, h2.2.2.2.1.trans h1.2.2.2.1,
    h2.2.2.2.2.1.trans h1.2.2.2.2.1, fun o ho hp => h2.2.2.2.2.2 o (h1.2.2.2.2.2 o ho hp) hp⟩

theorem offKept_same {X E : Stepping} {p : Int64} (h1 : E.s.tasks = X.s.tasks) (h2 : E.s.openRuns = X.s.openRuns)
    (h3 : E.s.generation = X.s.generation) (h4 : E.s.closeHeld = X.s.closeHeld)
    (h5 : E.s.ownArchitect = X.s.ownArchitect) (h6 : E.s.owed = X.s.owed) : OffKept X E p :=
  ⟨h1, h2, h3, h4, h5, fun o ho _ => by rw [h6]; exact ho⟩

theorem offKept_forget (X : Stepping) (task : String) (p : Int64) : OffKept X (forgetRunningAgent X task) p := by
  rw [forget_list]
  exact offKept_same rfl rfl rfl rfl rfl rfl

theorem offKept_mootAgentTask (X : Stepping) (task : String) (by_ : Core.Withdrawal) (p : Int64) :
    OffKept X (mootAgentTask X task by_) p := by
  rw [mootAgentTask_spec]
  exact offKept_same rfl rfl rfl rfl rfl rfl

theorem offKept_rows (X : Stepping) (t : Task) (step : LineStep) (p : Int64) : OffKept X (rerunRows X t step) p := by
  unfold rerunRows
  split
  · exact offKept_same rfl rfl rfl rfl rfl rfl
  · exact offKept_same rfl rfl rfl rfl rfl rfl

theorem offKept_mootOwed (X : Stepping) (m : Owed → Bool) (by_ : Core.Withdrawal) {p : Int64}
    (hm : ∀ o, m o = true → o.place = p) : OffKept X (mootOwed X m by_) p := by
  rw [mootOwed_eq]
  refine ⟨rfl, rfl, rfl, rfl, rfl, fun o ho hp => List.mem_filter.mpr ⟨ho, ?_⟩⟩
  show (!m o) = true
  cases hmo : m o
  · rfl
  · exact absurd (hm o hmo) hp

theorem offKept_owe (X : Stepping) (kind : EffectKind) (o : Owe) (p : Int64) : OffKept X (owe X kind o) p := by
  rw [owe_eq]
  exact ⟨rfl, rfl, rfl, rfl, rfl, fun x hx _ => List.mem_append_left _ hx⟩

theorem offKept_remember (X : Stepping) (t : Task) (step : LineStep) (claim : String) (p : Int64) :
    OffKept X (rememberRunningAgent X t step claim) p := by
  obtain ⟨ra, hra⟩ := rememberRunningAgent_eq X t step claim
  rw [hra]
  exact offKept_same rfl rfl rfl rfl rfl rfl

theorem offKept_tellEnded (X : Stepping) (n : Notice) (p : Int64) : OffKept X (tellEnded X n) p := by
  rw [tellEnded_spec]
  exact offKept_same rfl rfl rfl rfl rfl rfl

theorem offKept_tail (X : Stepping) (t : Task) (step : LineStep) (claim : String) (mb : Bool) (c : Handoff)
    (reason : String) (n : Notice) (p : Int64) : OffKept X (rerunTail X t step claim mb c reason n) p := by
  unfold rerunTail
  dsimp only
  refine OffKept.trans ?_ (offKept_tellEnded _ _ _)
  refine OffKept.trans ?_ (offKept_remember _ _ _ _ _)
  refine OffKept.trans ?_ (offKept_owe _ _ _ _)
  split
  · exact offKept_same rfl rfl rfl rfl rfl rfl
  · exact offKept_same rfl rfl rfl rfl rfl rfl

/-- A task's idle history stands where only starts owed at another place than its own go. -/
theorem idleCarried_off {X E : Stepping} {p : Int64} {t : Task} (h : IdleCarried X.s t) (hk : OffKept X E p)
    (hp : t.«at» ≠ p) : IdleCarried E.s t :=
  idleCarried_of h rfl hk.2.2.2.1
    (fun ⟨o, ho, h1, h2⟩ => Or.inl ⟨o, hk.2.2.2.2.2 o ho (fun he => hp (h2.symm.trans he)), h1, h2⟩)
    (fun hr => Or.inr (Or.inl (openRunAt_of hr rfl hk.2.1 hk.2.2.1)))

theorem tellEnded_owed_eq (X : Stepping) (n : Notice) : (tellEnded X n).s.owed = X.s.owed := by
  rw [tellEnded_spec]

theorem tellEnded_tasks_eq (X : Stepping) (n : Notice) : (tellEnded X n).s.tasks = X.s.tasks := by
  rw [tellEnded_spec]

theorem remember_owed_eq (X : Stepping) (t : Task) (step : LineStep) (claim : String) :
    (rememberRunningAgent X t step claim).s.owed = X.s.owed := by
  obtain ⟨ra, hra⟩ := rememberRunningAgent_eq X t step claim
  rw [hra]

theorem remember_tasks_eq (X : Stepping) (t : Task) (step : LineStep) (claim : String) :
    (rememberRunningAgent X t step claim).s.tasks = X.s.tasks := by
  obtain ⟨ra, hra⟩ := rememberRunningAgent_eq X t step claim
  rw [hra]

theorem emit_owed_eq (X : Stepping) (e : Effect) : (emit X e).2.s.owed = X.s.owed := rfl

theorem emit_tasks_eq (X : Stepping) (e : Effect) : (emit X e).2.s.tasks = X.s.tasks := rfl

/-- The owe `rerunTail` makes: a start owed to the task it is given, at that task's place. -/
theorem tail_owes (X : Stepping) (t : Task) (step : LineStep) (claim : String) (mb : Bool) (c : Handoff)
    (reason : String) (n : Notice) :
    ∃ o ∈ (rerunTail X t step claim mb c reason n).s.owed, o.task = t.id ∧ o.place = t.«at» := by
  unfold rerunTail
  dsimp only
  rw [tellEnded_owed_eq, remember_owed_eq, owe_eq]
  exact ⟨_, List.mem_append_right _ (List.mem_singleton_self _), rfl, rfl⟩

theorem rerunRows_keeps {P : List (String × Int64)} {X : Stepping} (h : Keeps P X) (t : Task) (step : LineStep) :
    Keeps P (rerunRows X t step) := by
  unfold rerunRows
  split
  · exact rows_keeps h _
  · exact h

theorem mootRows_running (F : Stepping) (v : Task) (step : LineStep) (m : Owed → Bool) (by_ : Core.Withdrawal) :
    (mootOwed (rerunRows F v step) m by_).s.runningAgents = F.s.runningAgents := by
  rw [mootOwed_eq]
  unfold rerunRows
  split <;> rfl

theorem mootRows_waiters (F : Stepping) (v : Task) (step : LineStep) (m : Owed → Bool) (by_ : Core.Withdrawal) :
    (mootOwed (rerunRows F v step) m by_).s.agentWaiters = F.s.agentWaiters := by
  rw [mootOwed_eq]
  unfold rerunRows
  split <;> rfl

/-- The owe of the view `{ t with «at» := p }` (`rerunTail`) keeps the invariant: the run put with its role's next
entry (of `t`'s id, at `p`: `t` is exempt, so its stale step started there is no other task's), the start owed (its
entry fresh: no start of `t` at `p` and the step's role is owed, `hno`, which the entry's withdrawal leaves), and the
running agent remembered for `t`: idle at its step, which no wait names, or waiting for its join with its first stale
step at `p` (S3's A2, `Occupants`). -/
theorem rerunTail_keeps {P : List (String × Int64)} {M : Stepping} (h : Keeps P M) {t : Task}
    (htm : t ∈ M.s.tasks) (hrun : t.state = TaskRunning) (hP : (t.id, t.«at») ∈ P) (p : Int64) (step : LineStep)
    (hocc : t.wait = "" ∧ (stepAt t t.«at»).2 = true ∧ (∀ w ∈ M.s.agentWaiters, w.task ≠ t.id) ∨
      t.wait = WaitJoin ∧ t.reruns.head? = some p)
    (hno : ∀ o ∈ M.s.owed, o.task = t.id → o.place = p → o.role = step.role → False)
    (claim : String) (mb : Bool) (c : Handoff) (reason : String) (n : Notice) :
    Keeps P (rerunTail M { t with «at» := p } step claim mb c reason n) := by
  rcases h with hb | hI
  · exact Or.inl (hb.grows (grows_rerunTail _ _ _ _ _ _ _ _))
  have hEB := (invAt_iff.mp hI).1.contract.below
  have hN := (invAt_iff.mp hI).1.contract.nodup
  -- the run is `t`'s, which is exempt
  have hrr : InvAt P M.s → ∀ u ∈ M.s.tasks, (u.id, u.«at») ∉ P → u.id = t.id → ∀ p', MergeRerunAt u p' → p ≠ p' :=
    fun _ u hu hnp hid _ _ => absurd (by rw [C5Frames.eq_of_ids_nodup hN hu htm hid]; exact hP) hnp
  unfold rerunTail
  dsimp only
  split
  · refine tellEnded_keeps (rememberRunningAgent_keeps
      (owe_fresh_keeps ((putRun_keeps (Or.inr hI) _ ?_ hrr
          fun _ o ho h1 h2 h3 _ => (hno o ho h1.symm h2.symm h3.symm).elim).fr (fr_linked _ _)) _ (by rfl) ?_ ?_
        fun r hr _ _ h3 _ => by
          have hr' : r ∈ putRun M.s.runs _ := hr
          unfold putRun at hr'
          rcases mem_put_cases hr' with hr' | rfl
          · exact Or.inl (Int64.le_trans (entry_le_highest hr' _ h3) (i64_le_max_left _ _))
          · exact Or.inr rfl) _ _ _ ?_) n
    · intro r hr _ h2 h3 h4
      exact (fresh_open hEB _ r hr h2 h3 h4).elim
    · exact fresh_below M.s.runs M.s.entries { (default : Run) with
        task := t.id, place := p, role := step.role, claim,
        entry := max (highestEntry M.s.runs step.role) (roleEntry M.s.entries step.role) + 1, movedBack := mb,
        given := true } step.role rfl
    · intro r hr _ h2 h3 h4
      exact (fresh_open hEB _ r hr h2 h3 h4).elim
    · refine ⟨t, by rw [owe_eq]; exact htm, rfl, ?_⟩
      rcases hocc with ⟨hw, hstep, hnw⟩ | ⟨hwj, hhd⟩
      · exact Or.inl ⟨⟨hrun, hw⟩, hstep, noRerunW_of_none (by rw [owe_eq]; exact hnw)⟩
      · exact Or.inr ⟨hrun, hwj, fun _ => Or.inr hhd⟩
  · refine tellEnded_keeps (rememberRunningAgent_keeps
      (owe_fresh_keeps (putRun_keeps (Or.inr hI) _ ?_ hrr
          fun _ o ho h1 h2 h3 _ => (hno o ho h1.symm h2.symm h3.symm).elim) _ (by rfl) ?_ ?_
        fun r hr _ _ h3 _ => by
          have hr' : r ∈ putRun M.s.runs _ := hr
          unfold putRun at hr'
          rcases mem_put_cases hr' with hr' | rfl
          · exact Or.inl (Int64.le_trans (entry_le_highest hr' _ h3) (i64_le_max_left _ _))
          · exact Or.inr rfl) _ _ _ ?_) n
    · intro r hr _ h2 h3 h4
      exact (fresh_open hEB _ r hr h2 h3 h4).elim
    · exact fresh_below M.s.runs M.s.entries { (default : Run) with
        task := t.id, place := p, role := step.role, claim,
        entry := max (highestEntry M.s.runs step.role) (roleEntry M.s.entries step.role) + 1, movedBack := mb,
        given := true } step.role rfl
    · intro r hr _ h2 h3 h4
      exact (fresh_open hEB _ r hr h2 h3 h4).elim
    · refine ⟨t, by rw [owe_eq]; exact htm, rfl, ?_⟩
      rcases hocc with ⟨hw, hstep, hnw⟩ | ⟨hwj, hhd⟩
      · exact Or.inl ⟨⟨hrun, hw⟩, hstep, noRerunW_of_none (by rw [owe_eq]; exact hnw)⟩
      · exact Or.inr ⟨hrun, hwj, fun _ => Or.inr hhd⟩

/-- The held start of `t`'s first stale step at `p`, `t` idle at its merge (`rerunWaits`), is valid where its fields are
that step's. -/
theorem rerunHeld_valid {s : State} {i : Nat} {t : Task} (hti : taskIndex s.tasks t.id = (i, true))
    (ht : s.tasks.getD i default = t) (hrun : t.state = TaskRunning) (hw : t.wait = "") (hph : phaseAt t = Merging)
    {p : Int64} (hhd : t.reruns.head? = some p) (hps : (stepAt t p).2 = true) (w : AgentWaiter)
    (h1 : w.generation = s.generation) (h2 : w.task = t.id) (h3 : w.place = p)
    (h4 : w.role = (stepAt t p).1.role) (h5 : w.claim = claimOf s t p)
    (h6 : w.agent = (agentOfStep (stepAt t p).1 w.claim).planned)
    (h7 : w.claimAgent = (agentOfStep (stepAt t p).1 w.claim).claim) (h8 : w.start.task = w.task)
    (h9 : w.start.place = w.place) (h10 : w.start.role = w.role) (h11 : w.start.claim = w.claim)
    (h12 : w.start.phase = (stepAt t p).1.phase) : invalidAgentWait s w = "" := by
  obtain ⟨sp, hsp⟩ : ∃ sp, stepAt t p = (sp, true) := ⟨(stepAt t p).1, by rw [← hps]⟩
  rw [hsp] at h4 h6 h7 h12
  have hrw : rerunWaits t p = true := by
    unfold rerunWaits
    unfold phaseAt at hph
    simp [hrun, hw, hph, hhd]
  unfold invalidAgentWait
  rw [List.getD_eq_getElem?_getD] at ht
  simp only [Id.run_pure, Id.run_bind]
  simp [h1, h2, h3, hti, ht, hrun, hrw, hsp, h4, h5, h6, h7, h8, h9, h10, h11, h12]

/-- `holdRerun`'s held start of the view `{ t with «at» := p }`, every task kept as it stood (`oweRerun`): the task's
own held starts go and the view's start is held (its phase the stale step's, no merge; no occupant names the task), so
`t`, idle at its merge, carries that held start, and its exemption leaves the list. -/
theorem rerunWait_keeps {P Q : List (String × Int64)} {S : Stepping} (h : Keeps P S) {i : Nat}
    (hi : i < S.s.tasks.length) {t : Task} (ht : S.s.tasks.getD i default = t) (hrun : t.state = TaskRunning)
    (hw : t.wait = "") (hstep : (stepAt t t.«at»).2 = true) (hph : phaseAt t = Merging) {p : Int64}
    (hhd : t.reruns.head? = some p) (hps : (stepAt t p).2 = true) (hpm : (stepAt t p).1.phase ≠ Merging)
    (hhr : t.reruns ≠ []) (hP : (t.id, t.«at») ∈ P) (hocc : ∀ o ∈ S.s.runningAgents, o.task ≠ t.id)
    (hic : IdleCarried S.s t) (hPQ : ∀ x ∈ P, x.1 ≠ t.id → x ∈ Q) (claim reason : String)
    (hcl : claim = claimOf S.s t p) (since : Core.Time) :
    Keeps Q { waitAgent S { t with «at» := p } (stepAt t p).1 { (default : Owe) with claim, reason } since with
      s.tasks := S.s.tasks } := by
  have hg := grows_withTasks (grows_waitAgent S { t with «at» := p } (stepAt t p).1
    { (default : Owe) with claim, reason } since) S.s.tasks
  rcases h with hb | hI
  · exact Or.inl (hb.grows hg)
  have hc := (invAt_iff.mp hI).1
  have hN := hc.contract.nodup
  have htm : t ∈ S.s.tasks := ht ▸ getD_mem hi
  have hti : taskIndex S.s.tasks t.id = (i, true) := by rw [← ht]; exact C5Frames.taskIndex_nodup hN hi
  have hWa : (waitAgent S { t with «at» := p } (stepAt t p).1 { (default : Owe) with claim, reason }
      since).s.agentWaiters = put (S.s.agentWaiters.filter (·.task != t.id))
        (newWait S { t with «at» := p } (stepAt t p).1 { (default : Owe) with claim, reason } since) waitCmp :=
    waitAgent_agentWaiters _ _ _ _ _
  rw [waitAgent_eq, hWa] at hg ⊢
  refine Keeps.step (Or.inr hI : Keeps P S) hg fun _ => ?_
  by_cases h0 : S.s.lastEffect + Int64.ofNat (waitMs S { t with «at» := p }).length + 1 = 0
  · left
    refine ⟨_, List.mem_append_right _ List.mem_cons_self, Or.inl ?_⟩
    show S.s.lastEffect + Int64.ofNat (waitMs S { t with «at» := p }).length + 1 ≤ 0
    rw [h0]; exact Int64.le_refl _
  right
  have hkeep : ∀ w ∈ S.s.agentWaiters, w.task ≠ t.id → w ∈ put (S.s.agentWaiters.filter (·.task != t.id))
      (newWait S { t with «at» := p } (stepAt t p).1 { (default : Owe) with claim, reason } since) waitCmp :=
    fun w hm hne => mem_put_of_mem (List.mem_filter.mpr ⟨hm, by simpa using hne⟩) (waitCmp_ne hne)
  -- the task's own held starts go, and the view's start is held
  have hA : Core P { S.s with
      agentWaiters := put (S.s.agentWaiters.filter (·.task != t.id))
        (newWait S { t with «at» := p } (stepAt t p).1 { (default : Owe) with claim, reason } since) waitCmp } := by
    refine core_waiters hc (by same_rfl) (fun w hm => ?_) ?_ ?_ ?_
      (fun hW => waitsOne_put (waitsOne_sub hW List.filter_sublist rfl) (fun w hm he => by
        have := (List.mem_filter.mp hm).2
        simp only [bne_iff_ne, ne_eq, decide_eq_true_eq] at this
        exact this he) fun w hw => waitCmp_ne hw)
    · rcases mem_put_cases hm with hm | rfl
      · have hm' := (List.mem_filter.mp hm).1
        exact ⟨hc.contract.episodes w hm', hc.noHolds.2.2.2.2.2 w hm', hc.contract.noMergeWaits w hm'⟩
      · exact ⟨h0, rfl, hpm⟩
    · intro u hu _ hwa ⟨w, hm, hW⟩
      refine ⟨w, hkeep w hm fun he => ?_, hW⟩
      have hut : u = t := C5Frames.eq_of_ids_nodup hN hu htm ((heldW_task hW).symm.trans he)
      rw [hut, hw] at hwa
      exact absurd hwa (by decide)
    · intro u hu p' hp _ hrc
      refine rerunCarried_waiters hrc (fun w hm hW => hkeep w hm fun he =>
        hp (by rw [C5Frames.eq_of_ids_nodup hN hu htm (hW.1.symm.trans he)]; exact hP)) fun w hm _ h2 _ => ?_
      -- the held start put is `t`'s own, which is exempt
      rcases mem_put_cases hm with hm | rfl
      · exact (List.mem_filter.mp hm).1
      · exact absurd (by rw [C5Frames.eq_of_ids_nodup hN hu htm h2.symm]; exact hP) hp
    · intro w hm
      rcases mem_put_cases hm with hm | rfl
      · exact Or.inl (List.mem_filter.mp hm).1
      · exact Or.inr hocc
  -- the task carries the held start of its first stale step
  have hB : Core Q { S.s with
      agentWaiters := put (S.s.agentWaiters.filter (·.task != t.id))
        (newWait S { t with «at» := p } (stepAt t p).1 { (default : Owe) with claim, reason } since) waitCmp } := by
    refine core_dischargeOr hA htm (Or.inr ?_) hPQ
    refine carried_idle hrun hw hstep (fun _ _ => Or.inr (Or.inr (Or.inl hhr))) hic fun p' hra => ?_
    have e : p' = p := by
      have := hra.2.2
      rw [hhd] at this
      exact (Option.some.inj this).symm
    subst e
    refine Or.inr (Or.inr (Or.inl (rerunHeld_iff.mpr ⟨_, mem_put_self _ _ _, rfl, rfl, rfl, h0, ?_, rfl⟩)))
    exact rerunHeld_valid hti ht hrun hw hph hhd hps _ rfl rfl rfl rfl hcl rfl rfl rfl rfl rfl rfl rfl
  exact core_same (by same_rfl) hB

/-- The start of `t`'s first stale step at `p` (`rerunStart` on the view `{ t with «at» := p }`, `t`'s running agent
forgotten first, every task kept as it stood) keeps the invariant, `t`'s exemption gone: where the step's agent is busy
its start is held (`rerunWait_keeps`), else the entry's owe owes it (`rerunTail_keeps`); either way `t`, idle at its
merge, carries `MergeRerunCarried` at `p`, and its idle history stands (the starts withdrawn are owed at `p`, not at
`t`'s place). -/
theorem rerunStart_keeps {P Q : List (String × Int64)} {X : Stepping} (hI : InvAt P X.s) {i : Nat}
    (hi : i < X.s.tasks.length) {t : Task} (ht : X.s.tasks.getD i default = t) (hrun : t.state = TaskRunning)
    (hw : t.wait = "") (hstep : (stepAt t t.«at»).2 = true) (hph : phaseAt t = Merging) {p : Int64}
    (hhd : t.reruns.head? = some p) (hps : (stepAt t p).2 = true) (hpm : (stepAt t p).1.phase ≠ Merging)
    (hP : (t.id, t.«at») ∈ P) (hic : IdleCarried X.s t) (hPQ : ∀ x ∈ P, x.1 ≠ t.id → x ∈ Q) (why : String) :
    Keeps Q { rerunStart (forgetRunningAgent X t.id) { t with «at» := p } (stepAt t p).1 (claimOf X.s t p) why with
      s.tasks := X.s.tasks } := by
  have hc := (invAt_iff.mp hI).1
  have hN := hc.contract.nodup
  have htm : t ∈ X.s.tasks := ht ▸ getD_mem hi
  have hpne : t.«at» ≠ p := fun he => hpm (by rw [← he]; exact hph)
  have hhr : t.reruns ≠ [] := fun he => by rw [he] at hhd; exact absurd hhd (by simp)
  have huniq : ∀ u ∈ X.s.tasks, u.id = t.id → u = t := fun u hu he => C5Frames.eq_of_ids_nodup hN hu htm he
  have hF : Keeps P (forgetRunningAgent X t.id) := forgetRunningAgent_keeps (Or.inr hI) t.id
  have hKF : OffKept X (forgetRunningAgent X t.id) p := offKept_forget X t.id p
  have hgone := forgetRunningAgent_gone X t.id hc.contract.parts.2.1 hc.occupants.1
  -- each start owed to the view at `p` is withdrawn while `t` is exempt
  have hmoot : ∀ Y : Stepping, Keeps P Y → Y.s.tasks = X.s.tasks →
      Keeps P (mootOwed Y (fun o => o.task == ({ t with «at» := p } : Task).id &&
        o.place == ({ t with «at» := p } : Task).«at» && o.role == (stepAt t p).1.role) Core.EntrySuperseded) := by
    intro Y hY hYt
    refine mootOwed_keeps hY _ _ ?_ ?_
    · intro o _ hm u hu hid _ _
      left
      simp only [Bool.and_eq_true, beq_iff_eq] at hm
      rw [huniq u (hYt ▸ hu) (hid.trans hm.1.1)]
      exact hP
    · intro o _ hm u hu hid _
      left
      simp only [Bool.and_eq_true, beq_iff_eq] at hm
      rw [huniq u (hYt ▸ hu) (hid.trans hm.1.1)]
      exact hP
  have hmp : ∀ o : Owed, (o.task == ({ t with «at» := p } : Task).id &&
      o.place == ({ t with «at» := p } : Task).«at» && o.role == (stepAt t p).1.role) = true → o.place = p := by
    intro o hm
    simp only [Bool.and_eq_true, beq_iff_eq] at hm
    exact hm.1.2
  unfold rerunStart
  split
  · -- the step's agent is busy: its start is held for it
    rw [holdRerun_eq]
    have hKR1 := hKF.trans (offKept_rows (forgetRunningAgent X t.id) ({ t with «at» := p } : Task) (stepAt t p).1 p)
    have hK1 := hmoot _ (rerunRows_keeps hF ({ t with «at» := p } : Task) (stepAt t p).1) hKR1.1
    have hKS := hKR1.trans (offKept_mootOwed _ _ Core.EntrySuperseded hmp)
    rw [← hKS.1]
    refine rerunWait_keeps hK1 (by rw [hKS.1]; exact hi) (by rw [hKS.1]; exact ht) hrun hw hstep hph hhd hps hpm
      hhr hP (fun o ho => hgone o (by rw [mootRows_running] at ho; exact ho)) (idleCarried_off hic hKS hpne) hPQ
      _ _ ?_ _
    unfold claimOf
    rw [hKS.2.2.2.2.1]
  · -- the step's agent is free: the entry's owe owes its start
    rw [enterReady_off _ _ _ _ _ _ _ _ hpm]
    have hM1 := mootAgentTask_keeps hF ({ t with «at» := p } : Task).id Core.EntrySuperseded
      (fun u hu hid _ => by rw [huniq u (hKF.1 ▸ hu) hid, hw]; decide)
      (fun u hu hid _ _ => by rw [huniq u (hKF.1 ▸ hu) hid]; exact hP)
    have hKM1 := hKF.trans (offKept_mootAgentTask _ ({ t with «at» := p } : Task).id Core.EntrySuperseded p)
    have hM1w : (mootAgentTask (forgetRunningAgent X t.id) ({ t with «at» := p } : Task).id
        Core.EntrySuperseded).s.agentWaiters = (forgetRunningAgent X t.id).s.agentWaiters.filter (·.task != t.id) := by
      rw [mootAgentTask_spec]
      try rfl
    generalize mootAgentTask (forgetRunningAgent X t.id) ({ t with «at» := p } : Task).id Core.EntrySuperseded = M1
      at hM1 hKM1 hM1w ⊢
    have hKR1 := hKM1.trans (offKept_rows M1 ({ t with «at» := p } : Task) (stepAt t p).1 p)
    have hM2 := hmoot _ (rerunRows_keeps hM1 ({ t with «at» := p } : Task) (stepAt t p).1) hKR1.1
    have hKM2 := hKR1.trans (offKept_mootOwed _ _ Core.EntrySuperseded hmp)
    have hE := rerunTail_keeps hM2 (by rw [hKM2.1]; exact htm) hrun hP p (stepAt t p).1
      (Or.inl ⟨hw, hstep, fun w hw' => by rw [mootRows_waiters, hM1w] at hw'; exact none_of_filter (u := t) w hw'⟩)
      (fun o ho h1 h2 h3 => by
        rw [mootOwed_eq] at ho
        have h := (List.mem_filter.mp ho).2
        simp [h1, h2, h3] at h)
      (claimOf X.s t p) false default why default
    have hKE := hKM2.trans (offKept_tail _ ({ t with «at» := p } : Task) (stepAt t p).1 (claimOf X.s t p) false default
      why default p)
    refine keeps_withTasks (Keeps.discharge hE (by rw [hKE.1]; exact htm) (fun _ => ?_) hPQ) hKE.1
    refine carried_idle hrun hw hstep (fun _ _ => Or.inr (Or.inr (Or.inl hhr)))
      (idleCarried_off hic hKE hpne) fun p' hra => ?_
    have e : p' = p := by
      have := hra.2.2
      rw [hhd] at this
      exact (Option.some.inj this).symm
    rw [e]
    exact Or.inl (tail_owes _ ({ t with «at» := p } : Task) _ _ _ _ _ _)

/-- What follows the entry of a task at its merge with stale steps to run again (`afterEntry`) keeps the invariant,
the task's exemption gone: the start of its first stale step is owed or held at that step's place
(`rerunStart_keeps`; the place a step of the line and no merge by the contract's `RerunPlaces`), and the merger is
told. The task's idle history before (`hic`) is the entry's: its start owed, or its own pull request merged into the
issue's base (`mergeEntry_kept`). -/
theorem afterEntry_keeps {P Q : List (String × Int64)} {X : Stepping} (h : Keeps P X) {i : Nat}
    (hi : i < X.s.tasks.length) {t : Task} (ht : X.s.tasks.getD i default = t) (hrun : t.state = TaskRunning)
    (hw : t.wait = "") (hstep : (stepAt t t.«at»).2 = true) {step : LineStep} (hstp : step = (stepAt t t.«at»).1)
    (hm : step.phase = Merging) (hne : t.reruns ≠ []) (hP : (t.id, t.«at») ∈ P) (hic : IdleCarried X.s t)
    (hPQ : ∀ x ∈ P, x.1 ≠ t.id → x ∈ Q) : Keeps Q (afterEntry X t step) := by
  rcases h with hb | hI
  · exact Or.inl (hb.grows (grows_afterEntry X t step))
  have hc := (invAt_iff.mp hI).1
  have htm : t ∈ X.s.tasks := ht ▸ getD_mem hi
  have hti : taskIndex X.s.tasks t.id = (i, true) := by
    rw [← ht]; exact C5Frames.taskIndex_nodup hc.contract.nodup hi
  obtain ⟨p, rest, hrr⟩ : ∃ p rest, t.reruns = p :: rest := by
    cases hr : t.reruns with
    | nil => exact absurd hr hne
    | cons p rest => exact ⟨p, rest, rfl⟩
  have hhd : t.reruns.head? = some p := by rw [hrr]; rfl
  obtain ⟨hps, hpm⟩ := hc.contract.rerunPlaces t htm p (by rw [hrr]; exact List.mem_cons_self)
  have hph : phaseAt t = Merging := by unfold phaseAt; rw [← hstp]; exact hm
  have hstand : standing t = Merging := by rw [rerun_standing hrun hstep, ← hstp, hm]
  have hList : t.reruns.isEmpty = false := by simp [hrr]
  have hStarted : Keeps Q (oweRerun X i (X.s.tasks.getD i default).rerunWhy) := by
    simp only [oweRerun, ht, hhd, hps, hstand, beq_self_eq_true, Bool.and_self, ↓reduceIte]
    exact rerunStart_keeps hI hi ht hrun hw hstep hph hhd hps hpm hP hic hPQ _
  simpa only [afterEntry, hm, bne_self_eq_false, Bool.false_eq_true, ↓reduceIte, hList, Bool.not_false,
    hti, Bool.or_true, tellMerger] using tellMerger_keeps hStarted i

theorem afterEntry_cond {step : LineStep} {t : Task} :
    (step.phase == Merging && !t.reruns.isEmpty) = true ↔ step.phase = Merging ∧ t.reruns ≠ [] := by
  cases t.reruns <;> simp

/-- An entry ready at its merge with a stale step to run again takes no merge (`takesMergeNow` reads the reruns): every
task stands as it stood, and the task, idle there, carries its idle history (its start owed, or its own pull request
merged into the issue's base). -/
theorem mergeEntry_kept (st : Stepping) (t : Task) (step : LineStep) (claim : String) (mb : Bool) (c : Handoff)
    (reason : String) (n : Notice) (hm : step.phase = Merging) (hstp : step = (stepAt t t.«at»).1)
    (hne : t.reruns ≠ []) (fresh : Bool := false) :
    (enterReady st t step claim mb c reason n false default fresh).s.tasks = st.s.tasks ∧
      IdleCarried (enterReady st t step claim mb c reason n false default fresh).s t := by
  have hT : (step.phase == Merging && takesMergeNow st.s t) = false := by
    unfold takesMergeNow
    cases hr : t.reruns with
    | nil => exact absurd hr hne
    | cons _ _ => simp
  have hph : phaseAt t = Merging := by unfold phaseAt; rw [← hstp]; exact hm
  cases hB : (step.phase == Merging && t.pullState == PullRequestMerged && t.pullMergedIntoIssueBase)
  · rw [enterReady_owe st t step claim mb c reason n hT hB]
    dsimp only
    split
    all_goals
      refine ⟨?_, Or.inl ?_⟩
      · simp only [emit_tasks_eq, tellEnded_tasks_eq, remember_tasks_eq]
      · unfold StartOwed
        simp only [emit_owed_eq, tellEnded_owed_eq, remember_owed_eq]
        exact ⟨_, List.mem_append_right _ (List.mem_singleton_self _), rfl, rfl⟩
  · rw [enterReady_mergedBase st t step claim mb c reason n hT hB]
    dsimp only
    refine ⟨by rw [tellEnded_tasks_eq], ?_⟩
    simp only [Bool.and_eq_true, beq_iff_eq] at hB
    exact Or.inr (Or.inr (Or.inr (Or.inl ⟨hph, hB.1.2, hB.2⟩)))

theorem grows_enterRest (st : Stepping) (t : Task) (mb : Bool) (c : Handoff) (reason : String) (n : Notice)
    (fresh : Bool := false) : Grows st (enterRest st t mb c reason n fresh) := by
  cases ha : ((stepAt t t.«at»).1.phase == Accepting)
  · cases hb : agentBusy st.s t (stepAt t t.«at»).1 (claimOf st.s t t.«at»)
    · rw [enterRest_ready st t mb c reason n ha hb]
      have hR : ∀ (prep : Task × Stepping), Grows st prep.2 →
          Grows st (afterEntry (enterReady prep.2 prep.1 (stepAt t t.«at»).1 (claimOf st.s t t.«at»)
            mb c reason n false default fresh) prep.1 (stepAt t t.«at»).1) :=
        fun _ h => (h.trans (grows_enterReady _ _ _ _ _ _ _ _ fresh)).trans (grows_afterEntry _ _ _)
      split
      · exact hR _ (grows_prepareDeferredApprovalRerun _ _ _)
      · exact hR _ (Grows.refl _)
    · rw [enterRest_busy st t mb c reason n ha hb]
      exact ((grows_entered st t (stepAt t t.«at»).1 st.s.agentWaiters _ st.effects st.s.lastEffect
        (grows_of_eq rfl rfl)).trans (grows_waitAgent _ _ _ _ _)).trans (grows_tellEnded _ _)
  · rw [enterRest_accepting st t mb c reason n ha]
    exact (grows_putRun _ _).trans (grows_tellEnded _ _)

private theorem enter_with_binding (st : Stepping) (t : Task) (mb : Bool) (c : Handoff) (reason : String)
    (n : Notice) (fresh : Bool) :
    enter st t mb c reason n fresh =
      let F := forgetRunningAgent st t.id
      let i := taskIndex F.s.tasks t.id
      let B := if i.2 then bindMergePull F i.1 else F
      let T := if i.2 then B.s.tasks.getD i.1 default else t
      let C := clearSignOff B T
      let H := holdsStart C T mb c n reason
      if H.1 then rememberHeldRetroAgent H.2 T.id
      else enterRest H.2 (H.2.s.tasks.getD (taskIndex H.2.s.tasks T.id).1 default) mb c reason n fresh := by
  unfold enter enterRest
  dsimp only
  split <;> rfl

private theorem grows_enter_from_forget (st : Stepping) (t : Task) (mb : Bool) (c : Handoff) (reason : String)
    (n : Notice) (fresh : Bool) : Grows (forgetRunningAgent st t.id) (enter st t mb c reason n fresh) := by
  rw [enter_with_binding]
  dsimp only
  refine Grows.trans ?_ (Grows.trans (grows_clearSignOff _ _) (Grows.trans
    (grows_holdsStart _ _ mb c n (reason := reason)) ?_))
  · split
    · exact grows_bindMergePull _ _
    · exact Grows.refl _
  · split
    · exact grows_rememberHeldRetroAgent _ _
    · exact grows_enterRest _ _ _ _ _ _ fresh

/-- `enter` only adds effects, on every branch, holds included. -/
theorem grows_enter (st : Stepping) (t : Task) (mb : Bool) (c : Handoff) (reason : String) (n : Notice)
    (fresh : Bool := false) : Grows st (enter st t mb c reason n fresh) :=
  (grows_forgetRunningAgent st t.id).trans (grows_enter_from_forget st t mb c reason n fresh)

/-- The busy read is false at a merge (`agentBusyUnder`, `Step.lean:186-187`): the core waits for no merge's agent. -/
theorem agentBusyUnder_merging {s : State} {t : Task} {step : LineStep} {claim : String} {identity : AgentIdentity}
    (h : agentBusyUnder s t step claim identity = true) : step.phase ≠ Merging := by
  intro hm
  unfold agentBusyUnder at h
  simp [hm] at h

/-- `enterRest` keeps the invariant: the task, idle at its step and exempt, accepts at an acceptance (carried by
the acceptance), waits for its busy agent, or enters ready, then where it enters its merge with stale steps to run again
the start of the first is owed or held there (`afterEntry_keeps`); its exemption leaves the list. -/
theorem enterRest_keeps {P Q : List (String × Int64)} {st : Stepping} (h : Keeps P st) {i : Nat}
    (hi : i < st.s.tasks.length) {t : Task} (ht : st.s.tasks.getD i default = t) (hrun : t.state = TaskRunning)
    (hw : t.wait = "") (hstep : (stepAt t t.«at»).2 = true) (hP : (t.id, t.«at») ∈ P)
    (hocc : InvAt P st.s → ∀ o ∈ st.s.runningAgents, o.task ≠ t.id)
    (hPQ : ∀ x ∈ P, x.1 ≠ t.id → x ∈ Q) (mb : Bool) (c : Handoff) (reason : String) (n : Notice)
    (fresh : Bool := false) :
    Keeps Q (enterRest st t mb c reason n fresh) := by
  rcases h with hb | hI
  · exact Or.inl (hb.grows (grows_enterRest st t mb c reason n fresh))
  have h : Keeps P st := Or.inr hI
  have htm : t ∈ st.s.tasks := ht ▸ getD_mem hi
  cases ha : ((stepAt t t.«at»).1.phase == Accepting)
  · cases hb : agentBusy st.s t (stepAt t t.«at»).1 (claimOf st.s t t.«at»)
    · rw [enterRest_ready st t mb c reason n ha hb]
      by_cases hae : ((stepAt t t.«at»).1.phase == Merging && !t.reruns.isEmpty) = true
      · -- the task enters its merge with stale steps to run again: it stays exempt through the entry, and the start
        -- of its first stale step, owed or held after it, discharges it
        obtain ⟨hm, hne⟩ := afterEntry_cond.mp hae
        have hlist : t.reruns.isEmpty = false := by
          cases hrr : t.reruns
          · exact absurd hrr hne
          · rfl
        have hprep : prepareDeferredApprovalRerun st (taskIndex st.s.tasks t.id).1 t = (t, st) := by
          unfold prepareDeferredApprovalRerun
          simp [hlist]
        simp only [hm, beq_self_eq_true, ↓reduceIte, hprep]
        have hX := mergeEntry_kept st t (stepAt t t.«at»).1 (claimOf st.s t t.«at») mb c reason n hm rfl hne fresh
        refine afterEntry_keeps (P := (t.id, t.«at») :: Q)
          (enterReady_keeps h hi ht hrun hw hstep rfl hP (fun _ => hocc) (fun _ _ => List.mem_cons_self)
            (fun x hx hx' => List.mem_cons_of_mem _ (hPQ x hx hx')) (claimOf st.s t t.«at») mb c reason n fresh)
          (by rw [hX.1]; exact hi) (by rw [hX.1]; exact ht) hrun hw hstep rfl hm hne List.mem_cons_self hX.2 ?_
        intro x hx hx'
        rcases List.mem_cons.mp hx with rfl | hx
        · exact absurd rfl hx'
        · exact hx
      · by_cases hm : (stepAt t t.«at»).1.phase = Merging
        · have hnil : t.reruns = [] := Classical.byContradiction fun hn =>
            hae (afterEntry_cond.mpr ⟨hm, hn⟩)
          simp only [hm, beq_self_eq_true, ↓reduceIte]
          unfold prepareDeferredApprovalRerun
          simp only [hnil, Id.run, pure, bind]
        · simpa [hm, afterEntry] using enterReady_keeps h hi ht hrun hw hstep rfl hP (fun _ => hocc)
            (fun he _ => (hm he).elim) hPQ (claimOf st.s t t.«at») mb c reason n fresh
    · rw [enterRest_busy st t mb c reason n ha hb]
      dsimp only
      have hE := keeps_entered h (fun _ => htm) hw hP (stepAt t t.«at»).1 st.s.agentWaiters (Or.inl rfl)
        (if (enteredRow st.s t (stepAt t t.«at»).1).2 = true then
          putRow st.s.rows (enteredRow st.s t (stepAt t t.«at»).1).1 else st.s.rows)
        st.effects st.s.lastEffect (grows_of_eq rfl rfl)
      exact tellEnded_keeps (waitAgent_keeps hE hi ht hrun hstep rfl rfl (by rw [hw]; decide) (fun _ => hocc hI) hPQ
        st.«at» (agentBusyUnder_merging hb)) n
  · rw [enterRest_accepting st t mb c reason n ha]
    refine tellEnded_keeps ?_ n
    have hN := (invAt_iff.mp hI).1.contract.nodup
    have hR := putRun_keeps h { (default : Run) with
        task := t.id, place := t.«at», role := (stepAt t t.«at»).1.role, claim := claimOf st.s t t.«at» }
      (fun r _ _ _ he hp => by rw [he] at hp; exact absurd hp (by dsimp only; decide))
      (fun _ u hu hnp hid _ _ => absurd (by rw [C5Frames.eq_of_ids_nodup hN hu htm hid]; exact hP) hnp)
      (fun _ _ _ _ _ _ h0 => absurd h0 (by first | decide | (dsimp only; decide)))
    have hacc : phaseAt t = Accepting := beq_iff_eq.mp ha
    refine hR.discharge htm (fun _ => carried_idle hrun hw hstep (fun hm => ?_) (Or.inr (Or.inr (Or.inl hacc)))
      (fun p hp => absurd hp (noRerun (Or.inl (by rw [hacc]; decide))))) hPQ
    exact absurd (hacc.symm.trans hm) (by decide)

/-- `enter_keeps` from the invariant once `enter`'s first act, the forgetting of the task's running agent, is made: a
move that writes the task first states the invariant there, where no occupant names the task. -/
theorem enter_keeps_of {P Q : List (String × Int64)} {st : Stepping} {i : Nat} {t : Task}
    (h : Keeps P (forgetRunningAgent st t.id))
    (hgone : InvAt P (forgetRunningAgent st t.id).s →
      ∀ o ∈ (forgetRunningAgent st t.id).s.runningAgents, o.task ≠ t.id)
    (hi : i < st.s.tasks.length) (ht : st.s.tasks.getD i default = t) (hrun : t.state = TaskRunning)
    (hw : t.wait = "") (hstep : (stepAt t t.«at»).2 = true) (hP : (t.id, t.«at») ∈ P)
    (hPQ : ∀ x ∈ P, x.1 ≠ t.id → x ∈ Q) (mb : Bool) (c : Handoff) (reason : String) (n : Notice)
    (fresh : Bool := false) :
    Keeps Q (enter st t mb c reason n fresh) := by
  have hg := grows_enter_from_forget st t mb c reason n fresh
  rcases h with hb | hI
  · exact Or.inl (hb.grows hg)
  have hc := (invAt_iff.mp hI).1
  have hFt : (forgetRunningAgent st t.id).s.tasks = st.s.tasks := SettleFrame.forgetRunningAgent_tasks _ _
  have hN : (st.s.tasks.map (·.id)).Nodup := hFt ▸ hc.contract.nodup
  have hti : taskIndex st.s.tasks t.id = (i, true) := by rw [← ht]; exact C5Frames.taskIndex_nodup hN hi
  obtain ⟨-, hbn, hrs, hoc, -, -⟩ := hc.noHolds
  let B := bindMergePull (forgetRunningAgent st t.id) i
  let T := B.s.tasks.getD i default
  have hB : Fr (forgetRunningAgent st t.id) B := fr_bindMergePull _ _
  have hvB : B.s.tasks.map view = st.s.tasks.map view := by rw [hB.1.tasks, hFt]
  have hvT : view T = view t := by rw [show T = B.s.tasks.getD i default from rfl, view_getD hvB i, ht]
  have htiB : taskIndex B.s.tasks T.id = (i, true) := by
    rw [(view_eq hvT).1, C5Frames.taskIndex_ids (ids_of_view hvB)]
    exact hti
  let C := clearSignOff B T
  have hCF : Fr (forgetRunningAgent st t.id) C := hB.trans (fr_clearSignOff B T)
  have hF : Keeps P C := (ProgressEntry.Keeps.start hI).fr hCF
  have hCt : C.s.tasks = B.s.tasks := clearSignOff_tasks B T
  have hH := fr_holdsStart C T mb c n (reason := reason)
    (hCF.1.beneath.trans hbn) (hCF.1.resting.trans hrs) (hCF.1.children.trans hoc) (by rw [hCt, htiB]; rfl)
  rw [enter_with_binding]
  dsimp only
  rw [hFt, hti]
  simp only [↓reduceIte, hH.1, Bool.false_eq_true]
  have hKH : Keeps P (holdsStart C T mb c n reason).2 := hF.fr hH.2
  have hSH := hH.2.1
  generalize (holdsStart C T mb c n reason).2 = H at hKH hSH ⊢
  have hvH : H.s.tasks.map view = st.s.tasks.map view := by rw [hSH.tasks, hCt, hvB]
  have htiH : taskIndex H.s.tasks T.id = (i, true) := by
    rw [(view_eq hvT).1, C5Frames.taskIndex_ids (ids_of_view hvH) t.id]
    exact hti
  rw [htiH]
  dsimp only
  have hv : view (H.s.tasks.getD i default) = view t := by rw [view_getD hvH i, ht]
  obtain ⟨hid, hl, -, hat, hst, hwt, -⟩ := view_eq hv
  have hiH : i < H.s.tasks.length := by rw [length_of_view hvH]; exact hi
  have hrH : H.s.runningAgents = (forgetRunningAgent st t.id).s.runningAgents :=
    hSH.running.trans hCF.1.running
  refine enterRest_keeps hKH hiH rfl (by rw [hst]; exact hrun) (by rw [hwt]; exact hw)
    (by rw [Rows.stepAt_congr hl, hat]; exact hstep) (by rw [hid, hat]; exact hP) ?_ (by rw [hid]; exact hPQ)
    mb c reason n fresh
  intro _ o ho
  rw [hid]
  exact hgone hI o (hrH ▸ ho)

/-- `enter` keeps the invariant: under `NoHolds` no hold is taken, the task is re-read with its view, and
`enterRest` enters it; its exemption leaves the list. -/
theorem enter_keeps {P Q : List (String × Int64)} {st : Stepping} (h : Keeps P st) {i : Nat}
    (hi : i < st.s.tasks.length) {t : Task} (ht : st.s.tasks.getD i default = t) (hrun : t.state = TaskRunning)
    (hw : t.wait = "") (hstep : (stepAt t t.«at»).2 = true) (hP : (t.id, t.«at») ∈ P)
    (hPQ : ∀ x ∈ P, x.1 ≠ t.id → x ∈ Q) (mb : Bool) (c : Handoff) (reason : String) (n : Notice)
    (fresh : Bool := false) :
    Keeps Q (enter st t mb c reason n fresh) := by
  rcases h with hb | hI
  · exact Or.inl (hb.grows (grows_enter st t mb c reason n fresh))
  have hc := (invAt_iff.mp hI).1
  exact enter_keeps_of (forgetRunningAgent_keeps (Or.inr hI) t.id)
    (fun _ => forgetRunningAgent_gone st t.id hc.contract.parts.2.1 hc.occupants.1) hi ht hrun hw hstep hP hPQ
    mb c reason n fresh

/-! ## Int64 facts of a place -/

theorem toInt_add_one {x : Int64} (h1 : 0 ≤ x.toInt) (h2 : x.toInt < 2 ^ 62) : (x + 1).toInt = x.toInt + 1 := by
  rw [Int64.toInt_add, Int64.toInt_one]
  simp only [Int.bmod]
  split <;> omega

/-- A task at a step stands on a line of at least one step. -/
theorem len_pos_of_stepAt {t : Task} {p : Int64} (h : (stepAt t p).2 = true) : 0 < t.line.length := by
  unfold stepAt at h
  split at h
  · exact absurd h (by decide)
  · rename_i hc
    rcases Nat.eq_zero_or_pos t.line.length with h0 | h0
    · exfalso
      apply hc
      rw [h0]
      simp only [Bool.or_eq_true, decide_eq_true_eq, gt_iff_lt]
      by_cases hp : p < 1
      · exact Or.inl hp
      · right
        rw [Int64.lt_iff_toInt_lt] at hp ⊢
        have : (Int64.ofNat 0).toInt = 0 := by decide
        rw [this]
        simp only [Int64.toInt_one] at hp
        omega
    · exact h0

/-- The place after a task's step, not past its line's end, is a step of its line. -/
theorem stepAt_next {t : Task} (hs : (stepAt t t.«at»).2 = true) (hN : t.line.length < 2 ^ 62)
    (hn : ¬ (Int64.ofNat t.line.length < t.«at» + 1)) : (stepAt t (t.«at» + 1)).2 = true := by
  unfold stepAt at hs ⊢
  split at hs
  · exact absurd hs (by decide)
  · rename_i hc
    split
    · rename_i hc'
      exfalso
      simp only [Bool.or_eq_true, decide_eq_true_eq, not_or, gt_iff_lt] at hc hc'
      have hlen : (Int64.ofNat t.line.length).toInt = t.line.length := Int64.toInt_ofNat_of_lt (by omega)
      obtain ⟨h1, h2⟩ := hc
      rw [Int64.lt_iff_toInt_lt, Int64.toInt_one] at h1
      rw [Int64.lt_iff_toInt_lt, hlen] at h2
      have he := toInt_add_one (x := t.«at») (by omega) (by omega)
      rw [Int64.lt_iff_toInt_lt, hlen, he] at hn
      rcases hc' with hc' | hc'
      · rw [Int64.lt_iff_toInt_lt, he, Int64.toInt_one] at hc'; omega
      · rw [Int64.lt_iff_toInt_lt, he, hlen] at hc'; omega
    · rfl

/-! ## What a finished task carries -/

theorem doneState_cases (s : State) (t : Task) :
    doneState s t = TaskPassed ∧ s.attests = true ∨ doneState s t = TaskDone := by
  unfold doneState
  split
  · rename_i h
    simp only [Bool.and_eq_true] at h
    exact Or.inl ⟨rfl, h.1⟩
  · exact Or.inr rfl

/-- A passed task that waits for nothing, at its line's end, on a plan that attests, carries all `Carried` asks. -/
theorem carried_passedTask (s : State) (u : Task) (hs : u.state = TaskPassed) (hw : u.wait = "")
    (hatt : s.attests = true) (hend : Int64.ofNat u.line.length < u.«at» + 1) (hlen : 0 < u.line.length) :
    Carried s u := by
  refine ⟨Or.inr (Or.inl hs), Or.inl hw, fun h => ?_, fun _ => hatt, fun _ => ⟨hend, hlen⟩, fun h => ?_,
    fun h => ?_, fun h => ?_, fun h => ?_, fun _ h => ?_⟩
  · exact absurd (hs.symm.trans h) (by decide)
  · rcases h with h | ⟨h, -⟩
    · exact absurd (hw.symm.trans h) (by decide)
    · exact absurd (hs.symm.trans h) (by decide)
  · exact absurd (hs.symm.trans h.1) (by decide)
  · exact absurd (hs.symm.trans h.1) (by decide)
  · exact absurd (hs.symm.trans h) (by decide)
  · exact absurd (hs.symm.trans h.1.1) (by decide)

/-! ## `waitAttestation`, its task's exemption discharged -/

/-- `waitAttestation` keeps the invariant with the task's exemptions discharged: the task waits for its attestation,
running at its step on a plan that attests, merging if it implements, so it carries what it must. -/
theorem waitAttestation_keepsQ {P Q : List (String × Int64)} {st : Stepping} (h : Keeps P st) {ti : Nat}
    (hi : ti < st.s.tasks.length) (hrun : (st.s.tasks.getD ti default).state = TaskRunning)
    (hstep : (stepAt (st.s.tasks.getD ti default) (st.s.tasks.getD ti default).«at»).2 = true)
    (hnm : InvAt P st.s → (stepAt (st.s.tasks.getD ti default) (st.s.tasks.getD ti default).«at»).1.phase ≠ Merging)
    (hatt : st.s.attests = true)
    (hmer : implements (st.s.tasks.getD ti default) = true → merges (st.s.tasks.getD ti default) = true)
    (hPQ : ∀ x ∈ P, x.1 ≠ (st.s.tasks.getD ti default).id → x ∈ Q) :
    Keeps Q (waitAttestation st ti) := by
  rcases h with hb | hI
  · exact Or.inl (hb.grows (grows_waitAttestation st ti))
  have hc := (invAt_iff.mp hI).1
  unfold waitAttestation
  dsimp only
  split
  · have hnm := hnm hI
    generalize hT : st.s.tasks.getD ti default = T at hrun hstep hnm hmer hPQ ⊢
    have hTm : T ∈ st.s.tasks := hT ▸ getD_mem hi
    have h1 : Keeps ((T.id, T.«at») :: P)
        (mootOwed st (fun o => o.task == T.id && o.place == T.«at» && o.role == (stepAt T T.«at»).1.role)
          Core.EntrySuperseded) := by
      refine mootOwed_keeps (Keeps.mono (Or.inr hI) fun x hx => List.mem_cons_of_mem _ hx) _ _ ?_ ?_
      · intro o _ hm t ht hid _ _
        left
        simp only [Bool.and_eq_true, beq_iff_eq] at hm
        rw [C5Frames.eq_of_ids_nodup hc.contract.nodup ht hTm (hid.trans hm.1.1)]
        exact List.mem_cons_self
      · intro o _ hm t ht hid _
        left
        simp only [Bool.and_eq_true, beq_iff_eq] at hm
        rw [C5Frames.eq_of_ids_nodup hc.contract.nodup ht hTm (hid.trans hm.1.1)]
        exact List.mem_cons_self
    have h2 := forgetRunningAgent_keeps h1 T.id
    have hmt : (forgetRunningAgent (mootOwed st (fun o => o.task == T.id && o.place == T.«at» &&
        o.role == (stepAt T T.«at»).1.role) Core.EntrySuperseded) T.id).s.tasks = st.s.tasks := by
      rw [SettleFrame.forgetRunningAgent_tasks, SettleFrame.mootOwed_tasks]
    have hat : (forgetRunningAgent (mootOwed st (fun o => o.task == T.id && o.place == T.«at» &&
        o.role == (stepAt T T.«at»).1.role) Core.EntrySuperseded) T.id).s.attests = st.s.attests := by
      obtain ⟨ra, hra⟩ := forgetRunningAgent_eq (mootOwed st (fun o => o.task == T.id && o.place == T.«at» &&
        o.role == (stepAt T T.«at»).1.role) Core.EntrySuperseded) T.id
      rw [hra, mootOwed_eq]
    have hk : (mootOwed st (fun o => o.task == T.id && o.place == T.«at» &&
        o.role == (stepAt T T.«at»).1.role) Core.EntrySuperseded).s.runningAgentsKnown = true := by
      rw [mootOwed_eq]; exact hc.contract.parts.2.1
    have hps : (mootOwed st (fun o => o.task == T.id && o.place == T.«at» &&
        o.role == (stepAt T T.«at»).1.role) Core.EntrySuperseded).s.runningAgents.Pairwise
        (fun a b => a.task < b.task) := by
      rw [mootOwed_eq]; exact hc.occupants.1
    refine putTask_keeps h2 (by rw [hmt]; exact hi) _ (by rw [hmt, hT]) (by rw [hmt, hT]) (by rw [hmt, hT]) ?_ ?_ ?_
      ?_ ?_ (Or.inl (by rw [hmt, hT])) (hE := fun _ => Or.inl ⟨by rw [hmt, hT], by rw [hmt, hT], by rw [hmt, hT]⟩)
      (hpm := fun _ => Or.inl (by rw [hmt, hT]))
      (hwm := fun _ hm => (hnm hm).elim)
    · intro _
      refine ⟨?_, ?_, ?_, (hc.noHolds.2.2.2.2.1 T hTm).2.2.2⟩ <;> (dsimp only; rw [hrun]; decide)
    · intro hs
      dsimp only at hs
      rw [hrun] at hs
      exact absurd hs (by decide)
    · intro _ o ho hid
      exact absurd hid (forgetRunningAgent_gone _ T.id hk hps o ho)
    · intro x hx hne
      rcases List.mem_cons.mp hx with rfl | hx
      · exact absurd rfl hne
      · exact hPQ x hx hne
    · right
      intro _
      exact carried_waitAttestation _ _ hrun rfl (by rw [Rows.stepAt_congr rfl]; exact hstep)
        (by dsimp only; rw [hat]; exact hatt) hmer
  · rename_i hwa
    have hw : (st.s.tasks.getD ti default).wait = WaitAttestation := by simpa using hwa
    exact Keeps.discharge (Or.inr hI) (getD_mem hi)
      (fun _ => carried_waitAttestation _ _ hrun hw hstep hatt hmer) hPQ

/-! ## `passAttested` where its gate holds -/

/-- Where the merge's gate holds the task, `passAttested` leaves it waiting for its attestation, carried: its
exemptions leave the list. -/
theorem passAttested_held_keeps {P Q : List (String × Int64)} {st : Stepping} (h : Keeps P st) {ti : Nat}
    (hi : ti < st.s.tasks.length)
    (hT : (st.s.tasks.getD ti default).state = TaskRunning ∧
        (stepAt (st.s.tasks.getD ti default) (st.s.tasks.getD ti default).«at»).2 = true ∨
      (st.s.tasks.getD ti default).state = TaskPassed ∧
        Int64.ofNat (st.s.tasks.getD ti default).line.length < (st.s.tasks.getD ti default).«at» + 1 ∧
        0 < (st.s.tasks.getD ti default).line.length)
    (hPQ : ∀ x ∈ P, x.1 ≠ (st.s.tasks.getD ti default).id → x ∈ Q) :
    (passAttested st ti).1 = true → Keeps Q (passAttested st ti).2 := by
  have hv := passRecorded_view st ti
  rw [SettleFrame.passAttested_eq, SettleFrame.recordThen_eq]
  generalize SettleFrame.passRecorded st ti = R at hv ⊢
  obtain ⟨t, ch⟩ := R
  dsimp only at hv ⊢
  have hS : Fr st { st with s.tasks := putTask st.s.tasks ti t } := fr_task st ti t hv
  have hSt : ({ st with s.tasks := putTask st.s.tasks ti t } : Stepping).s.tasks.getD ti default = t :=
    getD_putTask_self hi t
  have hW := SettleFrame.whole_mergeAttested { st with s.tasks := putTask st.s.tasks ti t } ti
  have hKR := attestKR_mergeAttested { st with s.tasks := putTask st.s.tasks ti t } ti
  rw [SettleFrame.passGate_eq]
  generalize mergeAttested { st with s.tasks := putTask st.s.tasks ti t } ti = M at hW hKR ⊢
  have hWt : SettleFrame.DoneOrSame t (M.2.s.tasks.getD ti default) := by
    have := hW.2 ti
    rw [hSt] at this
    exact this
  have hiM : ti < M.2.s.tasks.length := by
    rw [hW.1.length]; simpa [putTask] using hi
  generalize hT0 : st.s.tasks.getD ti default = T at hT hv hPQ
  obtain ⟨hid, hline, -, hat, hst, -⟩ := view_eq hv
  split
  · rename_i hg
    simp only [Bool.and_eq_true, decide_eq_true_eq] at hg
    obtain ⟨⟨⟨hatt, hmer⟩, hls⟩, hlt⟩ := hg
    have hls' : SettleFrame.lastStepOf T = true := by simpa only [hT0] using hls
    have hnm : phaseAt T ≠ Merging := phase_of_isStepPlace (Bool.and_eq_true.mp hls').1
    have hrun : T.state = TaskRunning ∧ (stepAt T T.«at»).2 = true := by
      rcases hT with hT | ⟨-, hlt2, -⟩
      · exact hT
      · exfalso
        rw [hat, hline] at hlt
        exact i64_not_between hlt hlt2
    have hMt : M.2.s.tasks.getD ti default = t :=
      hWt.of_ne (by rw [hst, hrun.1]; exact SettleFrame.running_ne_passed)
    split
    · intro _
      exact waitAttestation_keepsQ (hKR.2.1 P (h.fr hS)) hiM (by rw [hMt, hst]; exact hrun.1)
        (by rw [hMt, Rows.stepAt_congr hline, hat]; exact hrun.2)
        (fun _ => by rw [hMt, Rows.stepAt_congr hline, hat]; exact hnm) (by rw [hKR.2.2]; exact hatt)
        (fun _ => by rw [hMt]; exact hmer) (by rw [hMt, hid]; exact hPQ)
    · split
      · intro hb; exact Bool.noConfusion hb
      · intro hb; exact Bool.noConfusion hb
  · split
    · intro hb; exact Bool.noConfusion hb
    · intro hb; exact Bool.noConfusion hb

/-! ## `moveOn` -/

theorem grows_tasks (E : Stepping) (ts : List Task) : Grows E { E with s.tasks := ts } := grows_of_eq rfl rfl

/-! ## A task's leaving of its place -/

theorem grows_leaves (B : Stepping) (id : String) (place : Int64) : Grows B (Leaves B id place) := by
  rw [← mootOwed_leaves]
  exact grows_mootOwed _ _ _

/-- A task's leaving of its place (`Leaves`; LEGION's decision of 2026-12-19 04:37:14Z, #10082 design row 3: each start
still owed to it there is mooted, no longer wanted) keeps the invariant with that task at that place exempt: it
withdraws only starts owed to it there, and the move that follows writes the task. The task `T` is one of the state's,
so the only task of its id, which a start of a stale step owed at `T`'s place could be of (S3), is `T` itself. -/
theorem leaves_keeps {P : List (String × Int64)} {B : Stepping} (h : Keeps P B) {T : Task} (hT : T ∈ B.s.tasks) :
    Keeps ((T.id, T.«at») :: P) (Leaves B T.id T.«at») := by
  rcases h with hb | hI
  · exact Or.inl (hb.grows (grows_leaves B T.id T.«at»))
  have hN := (invAt_iff.mp hI).1.contract.nodup
  rw [← mootOwed_leaves]
  refine mootOwed_keeps (Keeps.mono (Or.inr hI) fun x hx => List.mem_cons_of_mem _ hx) _ _ ?_ ?_
  · intro o _ hm t _ hid hat _
    left
    simp only [Bool.and_eq_true, beq_iff_eq] at hm
    rw [hid, hat, hm.1, hm.2]
    exact List.mem_cons_self
  · intro o _ hm u hu hid _
    left
    simp only [Bool.and_eq_true, beq_iff_eq] at hm
    rw [C5Frames.eq_of_ids_nodup hN hu hT (hid.trans hm.1)]
    exact List.mem_cons_self

/-- A return of `T` to `d` leaves `T`'s place where `d` is another place (`LeavesFor`): as `leaves_keeps`. -/
theorem leavesFor_keeps {P : List (String × Int64)} {B : Stepping} (h : Keeps P B) {T : Task} (hT : T ∈ B.s.tasks)
    (d : Int64) : Keeps ((T.id, T.«at») :: P) (LeavesFor B T d) := by
  unfold LeavesFor
  split
  · exact h.mono fun x hx => List.mem_cons_of_mem _ hx
  · exact leaves_keeps h hT

theorem grows_leavesFor (B : Stepping) (T : Task) (d : Int64) : Grows B (LeavesFor B T d) := by
  unfold LeavesFor
  split
  · exact Grows.refl _
  · exact grows_leaves _ _ _

theorem leftFrom_keeps {P : List (String × Int64)} {B : Stepping} (h : Keeps P B) {T : Task} (hT : T ∈ B.s.tasks)
    (d : Int64) : Keeps ((T.id, T.«at») :: P) (leftFrom B T d) := by
  rw [leftFrom_leavesFor]
  exact leavesFor_keeps h hT d

theorem grows_leftFrom (B : Stepping) (T : Task) (d : Int64) : Grows B (leftFrom B T d) := by
  rw [leftFrom_leavesFor]
  exact grows_leavesFor B T d

/-- `moveOn` only adds effects. -/
theorem grows_moveOn (st : Stepping) (ti : Nat) (carried : Handoff) (ended : Notice) (worked : StepRecord) :
    Grows st (moveOn st ti carried ended worked) := by
  have hp := grows_passAttested st ti
  cases hheld : (passAttested st ti).1
  · rw [moveOn_through hheld]
    dsimp only
    generalize (passAttested st ti).2 = B at hp
    have hL := hp.trans (grows_leaves B (B.s.tasks.getD ti default).id (B.s.tasks.getD ti default).«at»)
    split
    · exact (((hL.trans (grows_forgetRunningAgent _ _)).trans (grows_tasks _ _)).trans
        (grows_tellEnded _ _)).trans (grows_emit _ _)
    · exact ((hL.trans (grows_tasks _ _)).trans (grows_enter _ _ _ _ _ _)).trans (grows_emit _ _)
  · rw [moveOn_held hheld]
    split
    · exact hp
    · exact hp.trans (grows_emit _ _)

/-- `moveOn` keeps the invariant: where the gate holds the task it waits for its attestation (carried); else at its
line's end it is passed or done, waiting for nothing (carried), or it enters its next step (`enter_keeps`). Its
exemptions leave the list. The task leaves its merge only owing no rerun (`hmr`: the settle skips a merge with reruns,
`Step.lean:787-791`, and a report moves a task on only at a phase that is no merge), so the task it writes off its
merge owes none (`RerunsAtMerge`). -/
theorem moveOn_keeps {P Q : List (String × Int64)} {st : Stepping} (h : Keeps P st) {ti : Nat}
    (hi : ti < st.s.tasks.length)
    (hT : (st.s.tasks.getD ti default).state = TaskRunning ∧
        (stepAt (st.s.tasks.getD ti default) (st.s.tasks.getD ti default).«at»).2 = true ∨
      (st.s.tasks.getD ti default).state = TaskPassed ∧
        Int64.ofNat (st.s.tasks.getD ti default).line.length < (st.s.tasks.getD ti default).«at» + 1 ∧
        0 < (st.s.tasks.getD ti default).line.length)
    (hmr : standing (st.s.tasks.getD ti default) = Merging → (st.s.tasks.getD ti default).reruns = [])
    (hPQ : ∀ x ∈ P, x.1 ≠ (st.s.tasks.getD ti default).id → x ∈ Q) (carried : Handoff) (ended : Notice)
    (worked : StepRecord) : Keeps Q (moveOn st ti carried ended worked) := by
  rcases h with hb | hI
  · exact Or.inl (hb.grows (grows_moveOn st ti carried ended worked))
  have h : Keeps P st := Or.inr hI
  have hc := (invAt_iff.mp hI).1
  have hTm : st.s.tasks.getD ti default ∈ st.s.tasks := getD_mem hi
  have hN62 : (st.s.tasks.getD ti default).line.length < 2 ^ 62 := hc.contract.parts.1.1.2.2 _ hTm
  cases hheld : (passAttested st ti).1
  · have hpa := (passAttested_keeps h hi hT hmr).1
    obtain ⟨hlen, hfs⟩ := passAttested_task st ti hi hT
    obtain ⟨hw', hid', hl', -, hat', hst', -, -, hrr'⟩ := hfs hheld
    rw [moveOn_through hheld]
    dsimp only
    generalize (passAttested st ti).2 = B at hpa hlen hw' hid' hl' hat' hst' hrr' ⊢
    generalize hT0 : st.s.tasks.getD ti default = T at hT hPQ hTm hN62 hpa hid' hl' hat' hst' hrr' hmr
    have hiB : ti < B.s.tasks.length := by rw [hlen]; exact hi
    generalize hT' : B.s.tasks.getD ti default = T' at hw' hid' hl' hat' hst' hrr' ⊢
    have hT'm : T' ∈ B.s.tasks := hT' ▸ getD_mem hiB
    -- the task owes no rerun: off its merge by the contract (`RerunsAtMerge`), at it by `hmr`
    have hT'r : T'.reruns = [] := by
      rw [hrr']
      by_cases hm : standing T = Merging
      · exact hmr hm
      · exact hc.contract.reruns_nil hTm hm
    have hlen0 : 0 < T'.line.length := by
      rw [hl']
      rcases hT with hT | hT
      · exact len_pos_of_stepAt hT.2
      · exact hT.2.2
    -- the task leaves its place first: each start owed to it there is mooted (LEGION 2026-12-19 04:37:14Z)
    have hL : Keeps ((T.id, T.«at») :: P) (Leaves B T'.id T'.«at») :=
      (leaves_keeps hpa hT'm).mono fun x hx => by
        rcases List.mem_cons.mp hx with rfl | hx
        · rw [hid', hat']; exact List.mem_cons_self
        · exact hx
    generalize hLdef : Leaves B T'.id T'.«at» = L at hL ⊢
    have hLt : L.s.tasks = B.s.tasks := by rw [← hLdef]; rfl
    have hLa : L.s.attests = B.s.attests := by rw [← hLdef]; rfl
    have hiL : ti < L.s.tasks.length := by rw [hLt]; exact hiB
    have hTL : L.s.tasks.getD ti default = T' := by rw [hLt]; exact hT'
    have hT'mL : T' ∈ L.s.tasks := by rw [hLt]; exact hT'm
    rw [← hLt]
    split
    · rename_i hend
      refine emit_keeps (tellEnded_keeps ?_ ended) _
      rcases hL with hbB | hIB
      · exact Or.inl (hbB.grows ((grows_forgetRunningAgent L T'.id).trans (grows_of_eq rfl rfl)))
      have hcB := (invAt_iff.mp hIB).1
      have hFt : (forgetRunningAgent L T'.id).s.tasks = L.s.tasks := SettleFrame.forgetRunningAgent_tasks _ _
      have e : L.s.tasks.set ti { T' with state := doneState B.s T' } =
          putTask (forgetRunningAgent L T'.id).s.tasks ti { T' with state := doneState B.s T' } := by
        rw [hFt]; rfl
      rw [e]
      have hgetF : (forgetRunningAgent L T'.id).s.tasks.getD ti default = T' := by rw [hFt, hTL]
      have hgone := forgetRunningAgent_gone L T'.id hcB.contract.parts.2.1 hcB.occupants.1
      have hatF : (forgetRunningAgent L T'.id).s.attests = B.s.attests := by
        obtain ⟨ra, hra⟩ := forgetRunningAgent_eq L T'.id
        rw [hra]
        exact hLa
      refine putTask_keeps (forgetRunningAgent_keeps (Or.inr hIB) T'.id) (by rw [hFt]; exact hiL) _
        (by rw [hgetF]) (by rw [hgetF]) (by rw [hgetF]) ?_ ?_ ?_ ?_ ?_ (Or.inl (by rw [hgetF]))
        (hE := fun _ => Or.inr fun h => absurd hT'r h) (hpm := fun _ => Or.inr fun h => merges_of_doneState h)
        (hwm := fun _ _ => by change T'.wait ≠ WaitAttestation ∧ T'.wait ≠ WaitVerifying; rw [hw']; decide)
      · intro _
        refine ⟨?_, ?_, ?_, (hcB.noHolds.2.2.2.2.1 T' hT'mL).2.2.2⟩ <;> dsimp only <;>
          rcases doneState_cases B.s T' with ⟨hd, -⟩ | hd <;> rw [hd] <;> decide
      · exact fun _ => ⟨hend, hlen0⟩
      · intro _ o ho hid
        exact absurd hid (hgone o ho)
      · intro x hx hne
        rcases List.mem_cons.mp hx with rfl | hx
        · exact absurd hid'.symm hne
        · exact hPQ x hx (by rw [← hid']; exact hne)
      · right
        intro _
        rcases doneState_cases B.s T' with ⟨hd, hatt⟩ | hd
        · exact carried_passedTask _ _ hd hw' (by dsimp only; rw [hatF]; exact hatt) hend hlen0
        · exact carried_doneTask _ _ hd hw'
    · rename_i hnend
      have hrunT : T.state = TaskRunning ∧ (stepAt T T.«at»).2 = true := by
        rcases hT with hT | ⟨-, hlt, -⟩
        · exact hT
        · exfalso
          apply hnend
          show Int64.ofNat T'.line.length < T'.«at» + 1
          rw [hat', hl']
          exact hlt
      refine emit_keeps ?_ _
      have hnext : (stepAt { T' with «at» := T'.«at» + 1 } (T'.«at» + 1)).2 = true := by
        rw [Rows.stepAt_congr (show ({ T' with «at» := T'.«at» + 1 } : Task).line = T.line from hl'), hat']
        refine stepAt_next hrunT.2 hN62 ?_
        intro hlt
        apply hnend
        show Int64.ofNat T'.line.length < T'.«at» + 1
        rw [hat', hl']
        exact hlt
      -- the task is written at its next place where `enter`'s first act has forgotten its running agent, so no
      -- occupant names it (a held start of its stale step there may be valid once it stands at its merge, S3)
      rcases hL with hbL | hIL
      · exact Or.inl (hbL.grows ((grows_tasks _ _).trans (grows_enter _ _ _ _ _ _)))
      have hcL := (invAt_iff.mp hIL).1
      have hgoneL := forgetRunningAgent_gone L T'.id hcL.contract.parts.2.1 hcL.occupants.1
      have hFL : (forgetRunningAgent L T'.id).s.tasks = L.s.tasks := SettleFrame.forgetRunningAgent_tasks _ _
      have hK1 : Keeps ((({ T' with «at» := T'.«at» + 1 } : Task).id, ({ T' with «at» := T'.«at» + 1 } : Task).«at») ::
          (T.id, T.«at») :: P)
          (forgetRunningAgent { L with s.tasks := putTask L.s.tasks ti { T' with «at» := T'.«at» + 1 } }
            ({ T' with «at» := T'.«at» + 1 } : Task).id) := by
        rw [forget_withTasks, ← hFL]
        refine putTask_keeps (forgetRunningAgent_keeps (Or.inr hIL) T'.id) (by rw [hFL]; exact hiL) _
          (by rw [hFL, hTL]) (by rw [hFL, hTL]) (by rw [hFL, hTL]) ?_ ?_ (fun _ o ho he => absurd he (hgoneL o ho))
          (fun x hx _ => List.mem_cons_of_mem _ hx) (Or.inl ⟨List.mem_cons_self, by dsimp only; rw [hw']; decide⟩)
          (Or.inl (by rw [hFL, hTL])) (hE := fun _ => Or.inr fun h => absurd hT'r h)
          (hpm := fun _ => Or.inl (by rw [hFL, hTL]))
          (hwm := fun _ _ => by change T'.wait ≠ WaitAttestation ∧ T'.wait ≠ WaitVerifying; rw [hw']; decide)
        · intro _
          refine ⟨?_, ?_, ?_, (hcL.noHolds.2.2.2.2.1 T' hT'mL).2.2.2⟩ <;>
            (dsimp only; rw [hst', hrunT.1]; decide)
        · exact always_of_ne (by dsimp only; rw [hst', hrunT.1]; decide)
      refine enter_keeps_of hK1 (fun _ o ho => hgoneL o (by rw [forget_withTasks] at ho; exact ho))
        (by simpa [putTask] using hiL) (getD_putTask_self hiL _) (by dsimp only; rw [hst', hrunT.1]) hw' hnext
        List.mem_cons_self ?_ false carried "" ended
      intro x hx hne
      rcases List.mem_cons.mp hx with rfl | hx
      · exact absurd rfl hne
      rcases List.mem_cons.mp hx with rfl | hx
      · exact absurd hid'.symm hne
      · exact hPQ x hx (by rw [← hid']; exact hne)
  · rw [moveOn_held hheld]
    have hk := passAttested_held_keeps h hi hT hPQ hheld
    split
    · exact hk
    · exact emit_keeps hk _

/-! ## Exemptions of an id no task has -/

/-- Exemptions of ids no task of the state has may leave the list. -/
theorem Keeps.drop {P Q : List (String × Int64)} {st : Stepping} (h : Keeps P st)
    (hd : ∀ x ∈ P, x ∈ Q ∨ ∀ u ∈ st.s.tasks, u.id ≠ x.1) : Keeps Q st :=
  h.step (Grows.refl _) fun hI => by
    have hc := (invAt_iff.mp hI).1
    refine Or.inr ⟨hc.contract, hc.noHolds, ledger_mk (Ledger.always hc.ledger)
      (fun u hu _ => Ledger.waits hc.ledger u hu) fun u hu hq => ?_, hc.occupants⟩
    refine (Ledger.carried hc.ledger u hu fun hp => ?_).mono fun p hp => ?_
    · rcases hd _ hp with h | h
      · exact hq h
      · exact h u hu rfl
    · rcases hd _ hp with h | h
      · exact h
      · exact absurd rfl (h u hu)

/-! ## `oweFailedFrom` and `setAgentWaitFailure` -/

theorem oweFailedFrom_ids (effects : List Effect) (from_ : Nat) (id : String) (why : FailedInput) :
    (oweFailedFrom effects from_ id why).map (·.id) = effects.map (·.id) := by
  unfold oweFailedFrom
  simp only [Id.run_bind, Id.run_pure]
  split
  · rfl
  · rename_i k _
    change List.map (fun x => x.id) (effects.set k _) = _
    rw [List.map_set]
    conv => rhs; rw [← SettleFrame.set_getD_self effects k, List.map_set]

/-- Marking an owed start failed keeps every field the invariant reads and the effects' ids. -/
theorem fr_oweFailed (st : Stepping) (from_ : Nat) (id : String) (why : FailedInput) :
    Fr st { st with effects := oweFailedFrom st.effects from_ id why } :=
  ⟨Same.refl _, grows_of_tags (oweFailedFrom_tags _ _ _ _) rfl⟩

/-- A loop that may leave early, read at its place in the list (`C5Starts.forIn_pos_early`). -/
theorem forIn_early {α β : Type} [Inhabited α] (l : List α) (init : β) (f : α → β → Id (ForInStep β))
    (P : Nat → β → Prop) (Q : β → Prop) (h0 : P 0 init)
    (hs : ∀ n, n < l.length → ∀ b, P n b →
      (∃ b', f (l.getD n default) b = pure (ForInStep.yield b') ∧ P (n + 1) b') ∨
      (∃ b', f (l.getD n default) b = pure (ForInStep.done b') ∧ Q b')) :
    Q (forIn l init f).run ∨ P l.length (forIn l init f).run := by
  suffices key : ∀ (rest pre : List α) (b : β), pre ++ rest = l → P pre.length b →
      Q (forIn rest b f).run ∨ P l.length (forIn rest b f).run from key l [] init rfl h0
  intro rest
  induction rest with
  | nil =>
    intro pre b hl hb
    simp only [List.append_nil] at hl
    subst hl
    exact Or.inr hb
  | cons y rest ih =>
    intro pre b hl hb
    have hn : pre.length < l.length := by rw [← hl]; simp
    have hy : l.getD pre.length default = y := by rw [← hl]; simp
    rcases hs pre.length hn b hb with ⟨b', hf, hb'⟩ | ⟨b', hf, hq⟩
    · rw [hy] at hf
      rw [List.forIn_cons, hf]
      exact ih (pre ++ [y]) b' (by rw [← hl]; simp) (by simpa using hb')
    · rw [hy] at hf
      rw [List.forIn_cons, hf]
      exact Or.inl hq

/-- `setAgentWaitFailure` writes, in place, the first held start of the episode it names
(`C5Starts.setAgentWaitFailure_spec`). -/
theorem failure_spec (st : Stepping) (episode : Core.EffectID) (failed : FailedInput) :
    setAgentWaitFailure st episode failed = st ∨
      ∃ j w, st.s.agentWaiters[j]? = some w ∧ w.episode = episode ∧
        setAgentWaitFailure st episode failed =
          { st with s.agentWaiters := st.s.agentWaiters.set j { w with start.failed := failed } } := by
  unfold setAgentWaitFailure
  simp only [Id.run_bind]
  generalize hr : (forIn st.s.agentWaiters ((none : Option Stepping), 0) _ : Id (Option Stepping × Nat)) = r
  have key : (∀ q, r.1 = some q → ∃ j w, st.s.agentWaiters[j]? = some w ∧ w.episode = episode ∧
      q = { st with s.agentWaiters := st.s.agentWaiters.set j { w with start.failed := failed } }) ∨
      (r.1 = none ∧ r.2 = st.s.agentWaiters.length) := by
    rw [← hr]
    refine forIn_early st.s.agentWaiters ((none : Option Stepping), 0) _
      (fun (n : Nat) (b : Option Stepping × Nat) => b.1 = none ∧ b.2 = n)
      (fun (b : Option Stepping × Nat) => ∀ q, b.1 = some q → ∃ j w, st.s.agentWaiters[j]? = some w ∧
        w.episode = episode ∧
        q = { st with s.agentWaiters := st.s.agentWaiters.set j { w with start.failed := failed } })
      ⟨rfl, rfl⟩ ?_
    intro n hn b ⟨hb1, hb2⟩
    have hg : st.s.agentWaiters.getD n default = st.s.agentWaiters[n] := by
      rw [List.getD_eq_getElem?_getD, List.getElem?_eq_getElem hn, Option.getD_some]
    by_cases he : ((st.s.agentWaiters.getD n default).episode == episode) = true
    · refine Or.inr ⟨_, ite_eq_left he, fun q hq => ?_⟩
      obtain rfl := Option.some.inj hq
      refine ⟨n, st.s.agentWaiters.getD n default, by rw [hg, List.getElem?_eq_getElem hn],
        beq_iff_eq.mp he, ?_⟩
      rw [hb2]
    · exact Or.inl ⟨_, ite_eq_right he, rfl, by rw [hb2]⟩
  rcases key with hq | hp
  · split
    · rename_i q hq'
      obtain ⟨j, w, h1, h2, h3⟩ := hq q hq'
      exact Or.inr ⟨j, w, h1, h2, h3⟩
    · exact Or.inl rfl
  · split
    · rename_i q hq'
      have hc : (none : Option Stepping) = some q := hp.1.symm.trans hq'
      cases hc
    · exact Or.inl rfl

theorem invalidAgentWait_failed (s : State) (w : AgentWaiter) (f : FailedInput) :
    invalidAgentWait s { w with start.failed := f } = invalidAgentWait s w := by
  unfold invalidAgentWait
  rfl

/-- `setAgentWaitFailure` keeps the invariant: it writes only a held start's failed input, which no part of the
invariant reads (`invalidAgentWait` reads no `start.failed`). The running steps are set aside while the held starts
change (`core_waiters` then asks nothing of the occupants), and stand again after: each occupant's rerun clause reads
of the written held start only what it reads of the one it replaces. -/
theorem setAgentWaitFailure_keeps {P : List (String × Int64)} {st : Stepping} (h : Keeps P st)
    (ep : Core.EffectID) (f : FailedInput) : Keeps P (setAgentWaitFailure st ep f) := by
  rcases failure_spec st ep f with he | ⟨j, w, hj, -, he⟩
  · rw [he]; exact h
  rw [he]
  refine h.step (grows_of_eq rfl rfl) fun hI => Or.inr ?_
  have hc := (invAt_iff.mp hI).1
  obtain ⟨hjl, hjw⟩ := List.getElem?_eq_some_iff.mp hj
  have hwm : w ∈ st.s.agentWaiters := hjw ▸ List.getElem_mem hjl
  have hc0 : Core P { st.s with runningAgents := [] } :=
    core_running hc (by same_rfl) ⟨List.Pairwise.nil, fun _ ha => by simp at ha⟩
  have hc1 : Core P { st.s with
      agentWaiters := st.s.agentWaiters.set j { w with start.failed := f }
      runningAgents := [] } := by
    refine core_waiters hc0 (by same_rfl) (fun y hy => ?_) ?_ ?_ (fun _ _ => Or.inr fun _ ha => by simp at ha)
      (fun hW => waitsOne_set hW
        (by show _ = (st.s.agentWaiters.getD j default).task; rw [getD_of_lt hjl, hjw]; all_goals rfl)
        (by show _ = (st.s.agentWaiters.getD j default).generation; rw [getD_of_lt hjl, hjw]; all_goals rfl))
    · rcases List.mem_or_eq_of_mem_set hy with hy | rfl
      · exact ⟨hc.contract.episodes y hy, hc.noHolds.2.2.2.2.2 y hy, hc.contract.noMergeWaits y hy⟩
      · exact ⟨hc.contract.episodes w hwm, hc.noHolds.2.2.2.2.2 w hwm, hc.contract.noMergeWaits w hwm⟩
    · intro t _ _ _ ⟨y, hy, hY⟩
      have hy' : y ∈ st.s.agentWaiters := hy
      obtain ⟨k, hk, rfl⟩ := List.mem_iff_getElem.mp hy'
      by_cases hkj : k = j
      · subst hkj
        refine ⟨{ w with start.failed := f }, List.mem_iff_getElem?.mpr ⟨k, List.getElem?_set_self hk⟩, ?_⟩
        rw [hjw] at hY
        obtain ⟨h1, h2, h3, h4, h5, h6⟩ := hY
        exact ⟨h1, h2, h3, h4, by rw [invalidAgentWait_failed]; exact h5, h6⟩
      · refine ⟨_, List.mem_iff_getElem?.mpr ⟨k, ?_⟩, hY⟩
        rw [List.getElem?_set_ne (Ne.symm hkj)]
        exact List.getElem?_eq_getElem hk
    · intro t _ p _ _ hrc
      rcases hrc with ho | hrn | hh | hns
      · exact Or.inl ho
      · exact Or.inr (Or.inl hrn)
      · obtain ⟨y, hy, hY⟩ := rerunHeld_iff.mp hh
        refine Or.inr (Or.inr (Or.inl (rerunHeld_iff.mpr ?_)))
        have hy' : y ∈ st.s.agentWaiters := hy
        obtain ⟨k, hk, rfl⟩ := List.mem_iff_getElem.mp hy'
        by_cases hkj : k = j
        · subst hkj
          refine ⟨{ w with start.failed := f }, List.mem_iff_getElem?.mpr ⟨k, List.getElem?_set_self hk⟩, ?_⟩
          rw [hjw] at hY
          obtain ⟨h1, h2, h3, h4, h5, h6⟩ := hY
          exact ⟨h1, h2, h3, h4, by rw [invalidAgentWait_failed]; exact h5, h6⟩
        · refine ⟨_, List.mem_iff_getElem?.mpr ⟨k, ?_⟩, hY⟩
          rw [List.getElem?_set_ne (Ne.symm hkj)]
          exact List.getElem?_eq_getElem hk
      · -- nothing starts the rerun: the written held start has the fields `RerunStarted` reads of the one it replaces
        refine Or.inr (Or.inr (Or.inr fun hst => hns ?_))
        rcases hst with ho | ⟨y, hy, h1, h2, h3⟩ | hr
        · exact Or.inl ho
        · refine Or.inr (Or.inl ?_)
          rcases List.mem_or_eq_of_mem_set hy with hy | rfl
          · exact ⟨y, hy, h1, h2, h3⟩
          · exact ⟨w, hwm, h1, h2, h3⟩
        · exact Or.inr (Or.inr hr)
  refine core_running hc1 (by same_rfl) ⟨hc.occupants.1, fun o ho => ?_⟩
  obtain ⟨t, htm, hid, hidle⟩ := hc.occupants.2 o ho
  refine ⟨t, htm, hid, ?_⟩
  rcases hidle with ⟨hi, hs, hn⟩ | hj'
  · refine Or.inl ⟨hi, hs, fun y hy hcl => ?_⟩
    rcases List.mem_or_eq_of_mem_set hy with hy | rfl
    · exact hn y hy hcl
    · obtain ⟨h1, h2, h3, h4, h5, h6⟩ := hcl.2
      exact hn w hwm ⟨hcl.1, h1, h2, h3, h4, by rw [invalidAgentWait_failed] at h5; exact h5, h6⟩
  · exact Or.inr hj'

theorem grows_setAgentWaitFailure (st : Stepping) (ep : Core.EffectID) (f : FailedInput) :
    Grows st (setAgentWaitFailure st ep f) := by
  obtain ⟨ws, he⟩ := setAgentWaitFailure_eq st ep f
  rw [he]
  exact grows_of_eq rfl rfl

/-- The return's search for the start it owed (`markAgentWait`) keeps the invariant. -/
theorem markAgentWait_keeps {P : List (String × Int64)} {q : Stepping} (h : Keeps P q) (from_ : Nat) (id : String)
    (why : FailedInput) : Keeps P (markAgentWait q from_ id why) := by
  unfold markAgentWait
  refine forIn_invariant _ _ _ (Keeps P) h ?_
  intro e r hr
  simp only [markStep]
  split
  · split
    · exact setAgentWaitFailure_keeps hr _ _
    · exact hr
  · exact hr

theorem grows_markAgentWait (q : Stepping) (from_ : Nat) (id : String) (why : FailedInput) :
    Grows q (markAgentWait q from_ id why) := by
  obtain ⟨ws, he⟩ := markAgentWait_eq q from_ id why
  rw [he]
  exact grows_of_eq rfl rfl

/-! ## `returnInput` -/

/-- `inputTail`: the input written, entered moved back, its owed start marked failed, then the search for its held
start. -/
theorem inputTail_loop (st : Stepping) (id : String) (input : Task) (why : FailedInput) (carried : Handoff) :
    Rows.inputTail st id input why carried =
      markAgentWait
        { (enter { st with s.tasks := putTask st.s.tasks (taskIndex st.s.tasks id).1 input } input true carried ""
            default) with
          effects := oweFailedFrom (enter { st with s.tasks := putTask st.s.tasks (taskIndex st.s.tasks id).1 input }
            input true carried "" default).effects st.effects.length id why }
        st.effects.length id why := by
  unfold Rows.inputTail markAgentWait
  simp only [Id.run_bind, Id.run_pure]

theorem grows_inputTail (st : Stepping) (id : String) (input : Task) (why : FailedInput) (carried : Handoff) :
    Grows st (Rows.inputTail st id input why carried) := by
  rw [inputTail_loop]
  exact (((grows_putTask _ _ _).trans (grows_enter _ _ _ _ _ _)).trans (fr_oweFailed _ _ _ _).2).trans
    (grows_markAgentWait _ _ _ _)

/-- `returnInput` only adds effects. -/
theorem grows_returnInput (st : Stepping) (id : String) (place : Int64) (why : FailedInput) (carried : Handoff) :
    Grows st (returnInput st id place why carried) := by
  rw [Rows.returnInput_eq]
  exact (grows_leftFrom _ _ _).trans (grows_inputTail _ _ _ _ _)

/-- `inputTail` keeps the invariant: the input, written running at a step waiting for nothing, owing no rerun, and
exempt, is entered (`enter_keeps_of`, the input written where `enter` has forgotten its running agent); the failure
marks keep every field the invariant reads. -/
theorem inputTail_keeps {P Q : List (String × Int64)} {st : Stepping} (h : Keeps P st) (id : String) (input : Task)
    (why : FailedInput) (carried : Handoff) {k : Nat} (hkk : (taskIndex st.s.tasks id).1 = k)
    (hk : k < st.s.tasks.length) (hid : input.id = (st.s.tasks.getD k default).id)
    (hl : input.line = (st.s.tasks.getD k default).line) (hn : input.needs = (st.s.tasks.getD k default).needs)
    (hheld : input.agentHeldByChildren = (st.s.tasks.getD k default).agentHeldByChildren)
    (hrun : input.state = TaskRunning) (hw : input.wait = "") (hstep : (stepAt input input.«at»).2 = true)
    (hrr : input.reruns = []) (hPQ : ∀ x ∈ P, x.1 ≠ input.id → x ∈ Q) :
    Keeps Q (Rows.inputTail st id input why carried) := by
  rw [inputTail_loop, hkk]
  refine markAgentWait_keeps (Keeps.fr ?_ (fr_oweFailed _ _ _ _)) _ _ _
  rcases h with hb | hI
  · exact Or.inl (hb.grows ((grows_putTask _ _ _).trans (grows_enter _ _ _ _ _ _)))
  have hc := (invAt_iff.mp hI).1
  have hgone := forgetRunningAgent_gone st input.id hc.contract.parts.2.1 hc.occupants.1
  have hFt : (forgetRunningAgent st input.id).s.tasks = st.s.tasks := SettleFrame.forgetRunningAgent_tasks _ _
  have hK1 : Keeps ((input.id, input.«at») :: P)
      (forgetRunningAgent { st with s.tasks := putTask st.s.tasks k input } input.id) := by
    rw [forget_withTasks, ← hFt]
    refine putTask_keeps (forgetRunningAgent_keeps (Or.inr hI) input.id) (by rw [hFt]; exact hk) input
      (by rw [hFt]; exact hid) (by rw [hFt]; exact hl) (by rw [hFt]; exact hn) (fun _ => ?_)
      (always_of_ne (by rw [hrun]; decide)) (fun _ o ho he => absurd he (hgone o ho))
      (fun x hx _ => List.mem_cons_of_mem _ hx) (Or.inl ⟨List.mem_cons_self, by rw [hw]; decide⟩)
      (Or.inr fun p hp => by rw [hrr] at hp; simp at hp) (hE := fun _ => Or.inr fun h => absurd hrr h)
      (hpm := fun _ => Or.inr fun h => absurd (hrun.symm.trans h) (by decide))
      (hwm := fun _ _ => by rw [hw]; decide)
    refine ⟨by rw [hrun]; decide, by rw [hrun]; decide, by rw [hrun]; decide, ?_⟩
    rw [hheld]
    exact (hc.noHolds.2.2.2.2.1 _ (getD_mem hk)).2.2.2
  refine enter_keeps_of hK1 (fun _ o ho => hgone o (by rw [forget_withTasks] at ho; exact ho))
    (by simpa [putTask] using hk) (getD_putTask_self hk input) hrun hw hstep List.mem_cons_self ?_ true carried ""
    default
  intro x hx hne
  rcases List.mem_cons.mp hx with rfl | hx
  · exact absurd rfl hne
  · exact hPQ x hx hne

/-- `returnInput` keeps the invariant: the input of `id`, at the index `taskIndex` finds, leaves its place (`leftFrom`:
each start owed to it there is mooted, LEGION 2026-12-19 04:37:14Z), is put running at `place`, a step of its line,
waiting for nothing, and entered moved back; its exemptions leave the list. Where no task has the id (`taskIndex` then
answers index 0), the task there is the one returned, and the exemptions of the absent id stand for no task. -/
theorem returnInput_keeps {P Q : List (String × Int64)} {st : Stepping} (h : Keeps P st) (id : String)
    (place : Int64) (why : FailedInput) (carried : Handoff)
    (hi : (taskIndex st.s.tasks id).1 < st.s.tasks.length)
    (hplace : (stepAt (st.s.tasks.getD (taskIndex st.s.tasks id).1 default) place).2 = true)
    (hPQ : ∀ x ∈ P, x.1 ≠ id → x ∈ Q) : Keeps Q (returnInput st id place why carried) := by
  rcases h with hb | hI
  · exact Or.inl (hb.grows (grows_returnInput st id place why carried))
  rw [Rows.returnInput_eq]
  dsimp only
  generalize hk : (taskIndex st.s.tasks id).1 = k at hi hplace ⊢
  have hP' : ∃ P', Keeps P' st ∧ ∀ x ∈ P', x.1 ≠ (st.s.tasks.getD k default).id → x ∈ Q := by
    by_cases hXid : (st.s.tasks.getD k default).id = id
    · exact ⟨P, Or.inr hI, fun x hx hne => hPQ x hx (by rw [← hXid]; exact hne)⟩
    · refine ⟨P.filter (fun x => x.1 != id), Keeps.drop (Or.inr hI) fun x hx => ?_, fun x hx hne => ?_⟩
      · by_cases hxid : x.1 = id
        · right
          intro u hu hu'
          have hm := Rows.taskIndex_mem (l := st.s.tasks) (id := id) (List.mem_map.mpr ⟨u, hu, hu'.trans hxid⟩)
          rw [hk] at hm
          exact hXid hm.2
        · left
          exact List.mem_filter.mpr ⟨hx, by simpa using hxid⟩
      · have hx' := List.mem_filter.mp hx
        exact hPQ x hx'.1 (by simpa using hx'.2)
  obtain ⟨P', hK, hPQ'⟩ := hP'
  have hLK := leftFrom_keeps hK (getD_mem hi) place
  have hLt : (leftFrom st (st.s.tasks.getD k default) place).s.tasks = st.s.tasks := by
    rw [leftFrom_leavesFor]; exact LeavesFor_tasks _ _ _
  refine inputTail_keeps (k := k) hLK id _ why carried (by rw [hLt]; exact hk) (by rw [hLt]; exact hi)
    (by rw [hLt]; try rfl) (by rw [hLt]; try rfl) (by rw [hLt]; try rfl) (by rw [hLt]; try rfl) rfl rfl hplace rfl
    fun x hx hne => ?_
  rcases List.mem_cons.mp hx with rfl | hx
  · exact absurd rfl hne
  · exact hPQ' x hx hne

/-! ## `returnInputs` -/

/-- `returnInputs` only adds effects. -/
theorem grows_returnInputs (st : Stepping) (ids : List String) (base : FailedInput) (carried : Handoff) :
    Grows st (returnInputs st ids base carried) := by
  unfold returnInputs
  simp only [Id.run_bind, Id.run_pure]
  refine forIn_invariant _ _ _ (fun r => Grows st r) (Grows.refl _) ?_
  intro id r hr
  try dsimp only
  split
  · exact hr
  · exact hr.trans (grows_returnInput _ _ _ _ _)

/-- `returnInputs` keeps the invariant: each input it returns has an implementation step at its last implementing
place (`lastImplementation_spec`), so `returnInput_keeps` applies; exemptions stay. -/
theorem returnInputs_keeps {P : List (String × Int64)} {st : Stepping} (h : Keeps P st) (ids : List String)
    (base : FailedInput) (carried : Handoff) : Keeps P (returnInputs st ids base carried) := by
  unfold returnInputs
  simp only [Id.run_bind, Id.run_pure]
  refine forIn_invariant _ _ _ (Keeps P) h ?_
  intro id r hr
  try dsimp only
  split
  · exact hr
  · rename_i hc
    rcases hr with hb | hI
    · exact Or.inl (hb.grows (grows_returnInput _ _ _ _ _))
    have hcon := (invAt_iff.mp hI).1.contract
    simp only [Bool.or_eq_true, Bool.not_eq_true', beq_iff_eq, not_or] at hc
    have hlt : (taskIndex r.s.tasks id).1 < r.s.tasks.length := by
      rcases Nat.lt_or_ge (taskIndex r.s.tasks id).1 r.s.tasks.length with hlt | hge
      · exact hlt
      · exfalso
        rw [List.getD_eq_getElem?_getD, List.getElem?_eq_none hge, Option.getD_none] at hc
        exact hc.2 rfl
    have hN : (r.s.tasks.getD (taskIndex r.s.tasks id).1 default).line.length < 2 ^ 62 :=
      hcon.parts.1.1.2.2 _ (getD_mem hlt)
    exact returnInput_keeps (Or.inr hI) id _ _ carried hlt ((Rows.lastImplementation_spec _ hN).1 hc.2).1
      (fun x hx _ => hx)

/-! ## `returnAttested` -/

/-- The hold of a task for a verifying writes its wait alone: it adds no effect. -/
theorem grows_waitVerifying (x : Stepping) (ti : Nat) : Grows x (waitVerifying x ti) := by
  rcases waitVerifying_cases x ti with e | ⟨-, e⟩ <;> rw [e]
  · exact Grows.refl _
  · exact ⟨[], by simp, Or.inl rfl⟩

/-- `returnAttested` only adds effects. -/
theorem grows_returnAttested (st : Stepping) (ti : Nat) (c : Handoff) : Grows st (returnAttested st ti c).2 := by
  unfold returnAttested
  simp only [Id.run_pure, Id.run_bind]
  split
  · exact Grows.refl _
  · split
    · exact Grows.refl _
    · split
      -- while a task verifies the failed inputs are held, each hold adding no effect
      · refine holdInputs_inv (Grows st) (fun x _ hx => hx.trans (grows_waitVerifying x _)) _ _ ?_
        refine forIn_invariant _ _ _ (fun r => Grows st r) (grows_waitAttestation st ti) ?_
        intro id r hr
        exact hr.trans (fr_tellInputHead _ _ _ _ _).2
      · refine Grows.trans ?_ (grows_returnInputs _ _ _ _)
        refine forIn_invariant _ _ _ (fun r => Grows st r) (grows_waitAttestation st ti) ?_
        intro id r hr
        exact hr.trans (fr_tellInputHead _ _ _ _ _).2

/-- Where `returnAttested` returns failed inputs, the task waits for its attestation (running at its step on a plan
that attests, implementing nothing, so carried) and its exemptions leave the list; the tells keep every field the
invariant reads; each returned input is entered (`returnInputs_keeps`). -/
theorem returnAttested_true_keeps {P Q : List (String × Int64)} {st : Stepping} (h : Keeps P st) {ti : Nat}
    (hi : ti < st.s.tasks.length) (hrun : (st.s.tasks.getD ti default).state = TaskRunning)
    (hstep : (stepAt (st.s.tasks.getD ti default) (st.s.tasks.getD ti default).«at»).2 = true)
    (hPQ : ∀ x ∈ P, x.1 ≠ (st.s.tasks.getD ti default).id → x ∈ Q) (c : Handoff) :
    (returnAttested st ti c).1 = true → Keeps Q (returnAttested st ti c).2 := by
  unfold returnAttested
  simp only [Id.run_pure, Id.run_bind]
  split
  · intro hb; exact Bool.noConfusion hb
  · rename_i hg
    split
    · intro hb; exact Bool.noConfusion hb
    · intro _
      have hatt : st.s.attests = true := by
        cases ha : st.s.attests
        · exact absurd (by simp only [ha, Bool.not_false, Bool.true_or]) hg
        · rfl
      have himp : implements (st.s.tasks.getD ti default) = false := by
        cases hm : implements (st.s.tasks.getD ti default)
        · rfl
        · exact absurd (by simp only [hm, Bool.or_true, Bool.true_or]) hg
      have hnm : InvAt P st.s → (stepAt (st.s.tasks.getD ti default) (st.s.tasks.getD ti default).«at»).1.phase ≠ Merging := by
        intro hI
        have hg' := Bool.of_not_eq_true hg
        simp only [Bool.or_eq_false_iff, Bool.not_eq_false', beq_eq_false_iff_ne, ne_eq, List.length_eq_zero_iff] at hg'
        have ha := attests_of_attestedInputs hg'.2
        exact (invAt_iff.mp hI).1.contract.unattestingMerges _ (getD_mem hi) _ (mem_of_stepAt_attests ha) ha
      have hW : Keeps Q (waitAttestation st ti) := waitAttestation_keepsQ h hi hrun hstep hnm hatt
        (fun hm => absurd (hm.symm.trans himp) (by decide)) hPQ
      split
      -- while a task verifies the failed inputs are held (`waitVerifying_keeps`)
      · refine holdInputs_inv (Keeps Q) (fun x ti' hx => waitVerifying_keeps hx ti') _ _ ?_
        exact forIn_invariant _ _ _ (Keeps Q) hW (fun id r hr => hr.fr (fr_tellInputHead _ _ _ _ _))
      · refine returnInputs_keeps ?_ _ _ _
        exact forIn_invariant _ _ _ (Keeps Q) hW (fun id r hr => hr.fr (fr_tellInputHead _ _ _ _ _))

/-- `returnAttested` keeps the invariant: where it returns nothing the stepping stands; where it returns the failed
inputs, the task waits for its attestation, carried, so its exemptions leave the list. -/
theorem returnAttested_keeps {P Q : List (String × Int64)} {st : Stepping} (h : Keeps P st) {ti : Nat}
    (hi : ti < st.s.tasks.length) (hrun : (st.s.tasks.getD ti default).state = TaskRunning)
    (hstep : (stepAt (st.s.tasks.getD ti default) (st.s.tasks.getD ti default).«at»).2 = true)
    (hPQ : ∀ x ∈ P, x.1 ≠ (st.s.tasks.getD ti default).id → x ∈ Q) (c : Handoff) :
    Keeps P (returnAttested st ti c).2 ∧ ((returnAttested st ti c).1 = true → Keeps Q (returnAttested st ti c).2) := by
  refine ⟨?_, returnAttested_true_keeps h hi hrun hstep hPQ c⟩
  cases hr : (returnAttested st ti c).1
  · rw [returnAttested_false hr]; exact h
  · exact returnAttested_true_keeps h hi hrun hstep (fun x hx _ => hx) c hr

/-! ## `returnWork` -/

theorem implementationBefore_step (t : Task) (last : Bool) :
    ∀ (l : List LineStep) (p q : Int64), implementationBefore t last l p = some q → isStepPlace t q = true := by
  intro l
  induction l with
  | nil => intro _ _ h; cases h
  | cons step rest ih =>
    intro p q h
    by_cases hp : p < t.«at»
    · by_cases hg : (step.implements && isStepPlace t p) = true
      · have hs : isStepPlace t p = true := by
          have hf := hg
          simp only [Bool.and_eq_true] at hf
          exact hf.2
        cases last
        · have he : p = q := by
            simpa only [implementationBefore, hp, ↓reduceIte, hg, Bool.false_eq_true, Option.some_or,
              Option.some.injEq] using h
          exact he ▸ hs
        · cases ht : implementationBefore t true rest (p + 1) with
          | none =>
            have he : p = q := by
              simpa only [implementationBefore, hp, ↓reduceIte, hg, ht, Option.none_or, Option.some.injEq] using h
            exact he ▸ hs
          | some x =>
            apply ih (p + 1) q
            simpa only [implementationBefore, hp, ↓reduceIte, hg, ht, Option.some_or] using h
      · cases last
        · apply ih (p + 1) q
          simpa only [implementationBefore, hp, ↓reduceIte, hg, Bool.false_eq_true, Option.none_or] using h
        · apply ih (p + 1) q
          simpa only [implementationBefore, hp, ↓reduceIte, hg, Bool.false_eq_true, Option.or_none] using h
    · simp only [implementationBefore, hp, ↓reduceIte] at h
      cases h

theorem isStepPlace_step {t : Task} {p : Int64} (h : isStepPlace t p = true) : (stepAt t p).2 = true := by
  unfold isStepPlace at h
  rcases hs : stepAt t p with ⟨step, ok⟩
  rw [hs] at h
  dsimp only at h
  simp only [Bool.and_eq_true] at h
  exact h.1.1

/-- `returnTarget`, where it names a place, names a step of the line. -/
theorem returnTarget_step {t : Task} (h : returnTarget t ≠ 0) : (stepAt t (returnTarget t)).2 = true := by
  unfold returnTarget at h ⊢
  rcases hf : implementationBefore t (stepAt t t.«at»).1.attests t.line 1 with _ | q
  · rw [hf] at h; exact absurd rfl h
  · simp only [Option.getD_some]
    exact isStepPlace_step (implementationBefore_step t _ t.line 1 q hf)

theorem returnWork_zero {st : Stepping} {ti : Nat} {rt : Int64} {c : Handoff} {reason : String} {n : Notice}
    {w : StepRecord} (h : returnAttested st ti c = (false, st)) (h0 : targetOf (st.s.tasks.getD ti default) rt = 0) :
    returnWork st ti rt c reason n w = st := by
  unfold returnWork
  rw [h]
  have h0' : (targetOf (st.s.tasks.getD ti default) rt == 0) = true := by rw [h0]; decide
  simp only [Bool.false_eq_true, ↓reduceIte, returnPlace_eq, h0']
  rfl

/-- `returnWork` only adds effects. -/
theorem grows_returnWork (st : Stepping) (ti : Nat) (returnTo : Int64) (carried : Handoff) (reason : String)
    (ended : Notice) (worked : StepRecord) : Grows st (returnWork st ti returnTo carried reason ended worked) := by
  cases hr : (returnAttested st ti carried).1
  · have he : returnAttested st ti carried = (false, st) := Prod.ext hr (returnAttested_false hr)
    by_cases h0 : targetOf (st.s.tasks.getD ti default) returnTo = 0
    · rw [returnWork_zero he h0]; exact Grows.refl _
    · rw [returnWork_back he h0]
      exact (((grows_leavesFor _ _ _).trans (grows_tasks _ _)).trans (grows_enter _ _ _ _ _ _)).trans (grows_emit _ _)
  · have he : returnAttested st ti carried = (true, (returnAttested st ti carried).2) := Prod.ext hr rfl
    rw [returnWork_returned he]
    split
    · exact grows_returnAttested st ti carried
    · exact (grows_returnAttested st ti carried).trans (grows_emit _ _)

/-- `returnWork` keeps the invariant: where `returnAttested` returns failed inputs the task waits for its attestation
(carried); else the task leaves its place where it returns to another (`LeavesFor`: each start owed to it there is
mooted, LEGION 2026-12-19 04:37:14Z), is put running at its return place, a step of its line, waiting for nothing, and
entered moved back (`enter_keeps`). Its exemptions leave the list. The task returns out of its merge only owing no rerun
(`hmr`: a return out of the merge clears the reruns first, `clearReruns`, and a report returns a task only at a phase
that is no merge), so the task it writes owes none off its merge (`RerunsAtMerge`). -/
theorem returnWork_keeps {P Q : List (String × Int64)} {st : Stepping} (h : Keeps P st) {ti : Nat}
    (hi : ti < st.s.tasks.length)
    (hT : (st.s.tasks.getD ti default).state = TaskRunning ∧
      (stepAt (st.s.tasks.getD ti default) (st.s.tasks.getD ti default).«at»).2 = true)
    {returnTo : Int64} (hto : 0 < returnTo → (stepAt (st.s.tasks.getD ti default) returnTo).2 = true)
    (hmr : standing (st.s.tasks.getD ti default) = Merging → (st.s.tasks.getD ti default).reruns = [])
    (hPQ : ∀ x ∈ P, x.1 ≠ (st.s.tasks.getD ti default).id → x ∈ Q) (carried : Handoff) (reason : String)
    (ended : Notice) (worked : StepRecord) : Keeps Q (returnWork st ti returnTo carried reason ended worked) := by
  rcases h with hb | hI
  · exact Or.inl (hb.grows (grows_returnWork st ti returnTo carried reason ended worked))
  have h : Keeps P st := Or.inr hI
  have hc := (invAt_iff.mp hI).1
  cases hr : (returnAttested st ti carried).1
  · have he : returnAttested st ti carried = (false, st) := Prod.ext hr (returnAttested_false hr)
    have h0 : targetOf (st.s.tasks.getD ti default) returnTo ≠ 0 := targetOf_ne _ (at_ne_zero_of_stepAt hT.2)
    rw [returnWork_back he h0]
    dsimp only
    refine emit_keeps ?_ _
    have hTm : st.s.tasks.getD ti default ∈ st.s.tasks := getD_mem hi
    generalize hT0 : st.s.tasks.getD ti default = T at hT hto hPQ hTm hmr ⊢
    -- the task owes no rerun: off its merge by the contract (`RerunsAtMerge`), at it by `hmr`
    have hTr : T.reruns = [] := by
      by_cases hm : standing T = Merging
      · exact hmr hm
      · exact hc.contract.reruns_nil hTm hm
    have htarget : (stepAt T (targetOf T returnTo)).2 = true := by
      unfold targetOf
      split
      · rename_i hp
        exact hto hp
      · split
        · exact hT.2
        · rename_i hne
          exact returnTarget_step hne
    have hLv := leavesFor_keeps h hTm (targetOf T returnTo)
    generalize hLdef : LeavesFor st T (targetOf T returnTo) = L at hLv ⊢
    have hLt : L.s.tasks = st.s.tasks := by rw [← hLdef]; exact LeavesFor_tasks _ _ _
    have hiL : ti < L.s.tasks.length := by rw [hLt]; exact hi
    have hTL : L.s.tasks.getD ti default = T := by rw [hLt]; exact hT0
    rw [← hLt]
    -- the task is written at its return place where `enter`'s first act has forgotten its running agent
    rcases hLv with hbL | hIL
    · exact Or.inl (hbL.grows ((grows_tasks _ _).trans (grows_enter _ _ _ _ _ _)))
    have hcL := (invAt_iff.mp hIL).1
    have hgoneL := forgetRunningAgent_gone L T.id hcL.contract.parts.2.1 hcL.occupants.1
    have hFL : (forgetRunningAgent L T.id).s.tasks = L.s.tasks := SettleFrame.forgetRunningAgent_tasks _ _
    have hK1 : Keeps ((T.id, targetOf T returnTo) :: (T.id, T.«at») :: P)
        (forgetRunningAgent { L with
          s.tasks := putTask L.s.tasks ti
            { T with
              wait := ""
              «at» := targetOf T returnTo
              pass := T.pass + 1 } }
          ({ T with wait := "", «at» := targetOf T returnTo, pass := T.pass + 1 } : Task).id) := by
      rw [forget_withTasks, ← hFL]
      refine putTask_keeps (forgetRunningAgent_keeps (Or.inr hIL) T.id) (by rw [hFL]; exact hiL) _
        (by rw [hFL, hTL]) (by rw [hFL, hTL]) (by rw [hFL, hTL]) ?_ ?_ (fun _ o ho he => absurd he (hgoneL o ho))
        (fun x hx _ => List.mem_cons_of_mem _ hx) (Or.inl ⟨List.mem_cons_self, by dsimp only; decide⟩)
        (Or.inl (by rw [hFL, hTL])) (hE := fun _ => Or.inr fun h => absurd hTr h)
        (hpm := fun _ => Or.inl (by rw [hFL, hTL]))
      · intro _
        refine ⟨?_, ?_, ?_, (hc.noHolds.2.2.2.2.1 T hTm).2.2.2⟩ <;> (dsimp only; rw [hT.1]; decide)
      · exact always_of_ne (by dsimp only; rw [hT.1]; decide)
    refine enter_keeps_of hK1 (fun _ o ho => hgoneL o (by rw [forget_withTasks] at ho; exact ho))
      (by simpa [putTask] using hiL) (getD_putTask_self hiL _) hT.1 rfl htarget List.mem_cons_self ?_ true carried
      reason ended
    intro x hx hne
    rcases List.mem_cons.mp hx with rfl | hx
    · exact absurd rfl hne
    rcases List.mem_cons.mp hx with rfl | hx
    · exact absurd rfl hne
    · exact hPQ x hx hne
  · have he : returnAttested st ti carried = (true, (returnAttested st ti carried).2) := Prod.ext hr rfl
    rw [returnWork_returned he]
    have hk := (returnAttested_keeps h hi hT.1 hT.2 hPQ carried).2 hr
    split
    · exact hk
    · exact emit_keeps hk _

/-! ## The axioms check -/

/-- info: 'Workflow.ProgressEntry.grows_holdRetro' depends on axioms: [propext, Classical.choice, Quot.sound] -/
#guard_msgs in #print axioms grows_holdRetro
/-- info: 'Workflow.ProgressEntry.grows_awaitChildren' depends on axioms: [propext, Classical.choice, Quot.sound] -/
#guard_msgs in #print axioms grows_awaitChildren
/--
info: 'Workflow.ProgressEntry.grows_rememberHeldRetroAgent' depends on axioms: [propext, Classical.choice, Quot.sound]
-/
#guard_msgs in #print axioms grows_rememberHeldRetroAgent
/-- info: 'Workflow.ProgressEntry.grows_holdsStart' depends on axioms: [propext, Classical.choice, Quot.sound] -/
#guard_msgs in #print axioms grows_holdsStart
/-- info: 'Workflow.ProgressEntry.forget_list' depends on axioms: [propext] -/
#guard_msgs in #print axioms forget_list
/-- info: 'Workflow.ProgressEntry.forget_withTasks' depends on axioms: [propext] -/
#guard_msgs in #print axioms forget_withTasks
/-- info: 'Workflow.ProgressEntry.grows_withTasks' does not depend on any axioms -/
#guard_msgs in #print axioms grows_withTasks
/-- info: 'Workflow.ProgressEntry.keeps_withTasks' depends on axioms: [propext, Classical.choice, Quot.sound] -/
#guard_msgs in #print axioms keeps_withTasks
/-- info: 'Workflow.ProgressEntry.fr_tellMerger' depends on axioms: [propext] -/
#guard_msgs in #print axioms fr_tellMerger
/-- info: 'Workflow.ProgressEntry.tellMerger_keeps' depends on axioms: [propext, Classical.choice, Quot.sound] -/
#guard_msgs in #print axioms tellMerger_keeps
/-- info: 'Workflow.ProgressEntry.enterReady_off' depends on axioms: [propext, Classical.choice, Quot.sound] -/
#guard_msgs in #print axioms enterReady_off
/-- info: 'Workflow.ProgressEntry.holdRerun_eq' depends on axioms: [propext, Classical.choice, Quot.sound] -/
#guard_msgs in #print axioms holdRerun_eq
/-- info: 'Workflow.ProgressEntry.grows_holdRerun' depends on axioms: [propext, Classical.choice, Quot.sound] -/
#guard_msgs in #print axioms grows_holdRerun
/-- info: 'Workflow.ProgressEntry.grows_rerunStart' depends on axioms: [propext, Classical.choice, Quot.sound] -/
#guard_msgs in #print axioms grows_rerunStart
/-- info: 'Workflow.ProgressEntry.grows_oweRerun' depends on axioms: [propext, Classical.choice, Quot.sound] -/
#guard_msgs in #print axioms grows_oweRerun
/-- info: 'Workflow.ProgressEntry.grows_afterEntry' depends on axioms: [propext, Classical.choice, Quot.sound] -/
#guard_msgs in #print axioms grows_afterEntry
/-- info: 'Workflow.ProgressEntry.grows_rerunTail' depends on axioms: [propext, Classical.choice, Quot.sound] -/
#guard_msgs in #print axioms grows_rerunTail
/-- info: 'Workflow.ProgressEntry.OffKept.trans' does not depend on any axioms -/
#guard_msgs in #print axioms OffKept.trans
/-- info: 'Workflow.ProgressEntry.offKept_same' does not depend on any axioms -/
#guard_msgs in #print axioms offKept_same
/-- info: 'Workflow.ProgressEntry.offKept_forget' depends on axioms: [propext] -/
#guard_msgs in #print axioms offKept_forget
/-- info: 'Workflow.ProgressEntry.offKept_mootAgentTask' depends on axioms: [propext, Classical.choice, Quot.sound] -/
#guard_msgs in #print axioms offKept_mootAgentTask
/-- info: 'Workflow.ProgressEntry.offKept_rows' depends on axioms: [propext, Classical.choice, Quot.sound] -/
#guard_msgs in #print axioms offKept_rows
/-- info: 'Workflow.ProgressEntry.offKept_mootOwed' depends on axioms: [propext, Quot.sound] -/
#guard_msgs in #print axioms offKept_mootOwed
/-- info: 'Workflow.ProgressEntry.offKept_owe' depends on axioms: [propext] -/
#guard_msgs in #print axioms offKept_owe
/-- info: 'Workflow.ProgressEntry.offKept_remember' depends on axioms: [propext, Classical.choice, Quot.sound] -/
#guard_msgs in #print axioms offKept_remember
/-- info: 'Workflow.ProgressEntry.offKept_tellEnded' depends on axioms: [propext] -/
#guard_msgs in #print axioms offKept_tellEnded
/-- info: 'Workflow.ProgressEntry.offKept_tail' depends on axioms: [propext, Classical.choice, Quot.sound] -/
#guard_msgs in #print axioms offKept_tail
/-- info: 'Workflow.ProgressEntry.idleCarried_off' depends on axioms: [propext] -/
#guard_msgs in #print axioms idleCarried_off
/-- info: 'Workflow.ProgressEntry.tellEnded_owed_eq' depends on axioms: [propext] -/
#guard_msgs in #print axioms tellEnded_owed_eq
/-- info: 'Workflow.ProgressEntry.tellEnded_tasks_eq' depends on axioms: [propext] -/
#guard_msgs in #print axioms tellEnded_tasks_eq
/-- info: 'Workflow.ProgressEntry.remember_owed_eq' depends on axioms: [propext, Classical.choice, Quot.sound] -/
#guard_msgs in #print axioms remember_owed_eq
/-- info: 'Workflow.ProgressEntry.remember_tasks_eq' depends on axioms: [propext, Classical.choice, Quot.sound] -/
#guard_msgs in #print axioms remember_tasks_eq
/-- info: 'Workflow.ProgressEntry.emit_owed_eq' does not depend on any axioms -/
#guard_msgs in #print axioms emit_owed_eq
/-- info: 'Workflow.ProgressEntry.emit_tasks_eq' does not depend on any axioms -/
#guard_msgs in #print axioms emit_tasks_eq
/-- info: 'Workflow.ProgressEntry.tail_owes' depends on axioms: [propext, Classical.choice, Quot.sound] -/
#guard_msgs in #print axioms tail_owes
/-- info: 'Workflow.ProgressEntry.rerunRows_keeps' depends on axioms: [propext, Classical.choice, Quot.sound] -/
#guard_msgs in #print axioms rerunRows_keeps
/-- info: 'Workflow.ProgressEntry.mootRows_running' depends on axioms: [propext, Classical.choice, Quot.sound] -/
#guard_msgs in #print axioms mootRows_running
/-- info: 'Workflow.ProgressEntry.mootRows_waiters' depends on axioms: [propext, Classical.choice, Quot.sound] -/
#guard_msgs in #print axioms mootRows_waiters
/-- info: 'Workflow.ProgressEntry.rerunTail_keeps' depends on axioms: [propext, Classical.choice, Quot.sound] -/
#guard_msgs in #print axioms rerunTail_keeps
/-- info: 'Workflow.ProgressEntry.rerunHeld_valid' depends on axioms: [propext, Classical.choice, Quot.sound] -/
#guard_msgs in #print axioms rerunHeld_valid
/-- info: 'Workflow.ProgressEntry.rerunWait_keeps' depends on axioms: [propext, Classical.choice, Quot.sound] -/
#guard_msgs in #print axioms rerunWait_keeps
/-- info: 'Workflow.ProgressEntry.rerunStart_keeps' depends on axioms: [propext, Classical.choice, Quot.sound] -/
#guard_msgs in #print axioms rerunStart_keeps
/-- info: 'Workflow.ProgressEntry.afterEntry_keeps' depends on axioms: [propext, Classical.choice, Quot.sound] -/
#guard_msgs in #print axioms afterEntry_keeps
/-- info: 'Workflow.ProgressEntry.afterEntry_cond' depends on axioms: [propext] -/
#guard_msgs in #print axioms afterEntry_cond
/-- info: 'Workflow.ProgressEntry.mergeEntry_kept' depends on axioms: [propext, Classical.choice, Quot.sound] -/
#guard_msgs in #print axioms mergeEntry_kept
/-- info: 'Workflow.ProgressEntry.enter_keeps_of' depends on axioms: [propext, Classical.choice, Quot.sound] -/
#guard_msgs in #print axioms enter_keeps_of
/-- info: 'Workflow.ProgressEntry.grows_enterRest' depends on axioms: [propext, Classical.choice, Quot.sound] -/
#guard_msgs in #print axioms grows_enterRest
/-- info: 'Workflow.ProgressEntry.grows_enter' depends on axioms: [propext, Classical.choice, Quot.sound] -/
#guard_msgs in #print axioms grows_enter
/-- info: 'Workflow.ProgressEntry.enterRest_keeps' depends on axioms: [propext, Classical.choice, Quot.sound] -/
#guard_msgs in #print axioms enterRest_keeps
/-- info: 'Workflow.ProgressEntry.enter_keeps' depends on axioms: [propext, Classical.choice, Quot.sound] -/
#guard_msgs in #print axioms enter_keeps
/-- info: 'Workflow.ProgressEntry.leaves_keeps' depends on axioms: [propext, Classical.choice, Quot.sound] -/
#guard_msgs in #print axioms leaves_keeps
/-- info: 'Workflow.ProgressEntry.grows_leaves' depends on axioms: [propext, Classical.choice, Quot.sound] -/
#guard_msgs in #print axioms grows_leaves
/-- info: 'Workflow.ProgressEntry.leavesFor_keeps' depends on axioms: [propext, Classical.choice, Quot.sound] -/
#guard_msgs in #print axioms leavesFor_keeps
/-- info: 'Workflow.ProgressEntry.grows_leavesFor' depends on axioms: [propext, Classical.choice, Quot.sound] -/
#guard_msgs in #print axioms grows_leavesFor
/-- info: 'Workflow.ProgressEntry.leftFrom_keeps' depends on axioms: [propext, Classical.choice, Quot.sound] -/
#guard_msgs in #print axioms leftFrom_keeps
/-- info: 'Workflow.ProgressEntry.grows_leftFrom' depends on axioms: [propext, Classical.choice, Quot.sound] -/
#guard_msgs in #print axioms grows_leftFrom
/-- info: 'Workflow.ProgressEntry.toInt_add_one' depends on axioms: [propext, Quot.sound] -/
#guard_msgs in #print axioms toInt_add_one
/-- info: 'Workflow.ProgressEntry.len_pos_of_stepAt' depends on axioms: [propext, Quot.sound] -/
#guard_msgs in #print axioms len_pos_of_stepAt
/-- info: 'Workflow.ProgressEntry.stepAt_next' depends on axioms: [propext, Quot.sound] -/
#guard_msgs in #print axioms stepAt_next
/-- info: 'Workflow.ProgressEntry.doneState_cases' depends on axioms: [propext] -/
#guard_msgs in #print axioms doneState_cases
/-- info: 'Workflow.ProgressEntry.carried_passedTask' depends on axioms: [propext, Classical.choice, Quot.sound] -/
#guard_msgs in #print axioms carried_passedTask
/-- info: 'Workflow.ProgressEntry.waitAttestation_keepsQ' depends on axioms: [propext, Classical.choice, Quot.sound] -/
#guard_msgs in #print axioms waitAttestation_keepsQ
/--
info: 'Workflow.ProgressEntry.passAttested_held_keeps' depends on axioms: [propext, Classical.choice, Quot.sound]
-/
#guard_msgs in #print axioms passAttested_held_keeps
/-- info: 'Workflow.ProgressEntry.grows_tasks' depends on axioms: [propext] -/
#guard_msgs in #print axioms grows_tasks
/-- info: 'Workflow.ProgressEntry.grows_moveOn' depends on axioms: [propext, Classical.choice, Quot.sound] -/
#guard_msgs in #print axioms grows_moveOn
/-- info: 'Workflow.ProgressEntry.moveOn_keeps' depends on axioms: [propext, Classical.choice, Quot.sound] -/
#guard_msgs in #print axioms moveOn_keeps
/-- info: 'Workflow.ProgressEntry.Keeps.drop' depends on axioms: [propext, Classical.choice, Quot.sound] -/
#guard_msgs in #print axioms Keeps.drop
/-- info: 'Workflow.ProgressEntry.oweFailedFrom_ids' depends on axioms: [propext, Quot.sound] -/
#guard_msgs in #print axioms oweFailedFrom_ids
/-- info: 'Workflow.ProgressEntry.fr_oweFailed' depends on axioms: [propext, Quot.sound] -/
#guard_msgs in #print axioms fr_oweFailed
/-- info: 'Workflow.ProgressEntry.forIn_early' depends on axioms: [propext, Quot.sound] -/
#guard_msgs in #print axioms forIn_early
/-- info: 'Workflow.ProgressEntry.failure_spec' depends on axioms: [propext, Classical.choice, Quot.sound] -/
#guard_msgs in #print axioms failure_spec
/--
info: 'Workflow.ProgressEntry.invalidAgentWait_failed' depends on axioms: [propext, Classical.choice, Quot.sound]
-/
#guard_msgs in #print axioms invalidAgentWait_failed
/--
info: 'Workflow.ProgressEntry.setAgentWaitFailure_keeps' depends on axioms: [propext, Classical.choice, Quot.sound]
-/
#guard_msgs in #print axioms setAgentWaitFailure_keeps
/--
info: 'Workflow.ProgressEntry.grows_setAgentWaitFailure' depends on axioms: [propext, Classical.choice, Quot.sound]
-/
#guard_msgs in #print axioms grows_setAgentWaitFailure
/-- info: 'Workflow.ProgressEntry.markAgentWait_keeps' depends on axioms: [propext, Classical.choice, Quot.sound] -/
#guard_msgs in #print axioms markAgentWait_keeps
/-- info: 'Workflow.ProgressEntry.grows_markAgentWait' depends on axioms: [propext, Classical.choice, Quot.sound] -/
#guard_msgs in #print axioms grows_markAgentWait
/-- info: 'Workflow.ProgressEntry.inputTail_loop' depends on axioms: [propext, Classical.choice, Quot.sound] -/
#guard_msgs in #print axioms inputTail_loop
/-- info: 'Workflow.ProgressEntry.grows_inputTail' depends on axioms: [propext, Classical.choice, Quot.sound] -/
#guard_msgs in #print axioms grows_inputTail
/-- info: 'Workflow.ProgressEntry.grows_returnInput' depends on axioms: [propext, Classical.choice, Quot.sound] -/
#guard_msgs in #print axioms grows_returnInput
/-- info: 'Workflow.ProgressEntry.inputTail_keeps' depends on axioms: [propext, Classical.choice, Quot.sound] -/
#guard_msgs in #print axioms inputTail_keeps
/-- info: 'Workflow.ProgressEntry.returnInput_keeps' depends on axioms: [propext, Classical.choice, Quot.sound] -/
#guard_msgs in #print axioms returnInput_keeps
/-- info: 'Workflow.ProgressEntry.grows_returnInputs' depends on axioms: [propext, Classical.choice, Quot.sound] -/
#guard_msgs in #print axioms grows_returnInputs
/-- info: 'Workflow.ProgressEntry.returnInputs_keeps' depends on axioms: [propext, Classical.choice, Quot.sound] -/
#guard_msgs in #print axioms returnInputs_keeps
/-- info: 'Workflow.ProgressEntry.grows_returnAttested' depends on axioms: [propext, Classical.choice, Quot.sound] -/
#guard_msgs in #print axioms grows_returnAttested
/--
info: 'Workflow.ProgressEntry.returnAttested_true_keeps' depends on axioms: [propext, Classical.choice, Quot.sound]
-/
#guard_msgs in #print axioms returnAttested_true_keeps
/-- info: 'Workflow.ProgressEntry.returnAttested_keeps' depends on axioms: [propext, Classical.choice, Quot.sound] -/
#guard_msgs in #print axioms returnAttested_keeps
/-- info: 'Workflow.ProgressEntry.implementationBefore_step' depends on axioms: [propext] -/
#guard_msgs in #print axioms implementationBefore_step
/-- info: 'Workflow.ProgressEntry.isStepPlace_step' depends on axioms: [propext] -/
#guard_msgs in #print axioms isStepPlace_step
/-- info: 'Workflow.ProgressEntry.returnTarget_step' depends on axioms: [propext] -/
#guard_msgs in #print axioms returnTarget_step
/-- info: 'Workflow.ProgressEntry.returnWork_zero' depends on axioms: [propext, Classical.choice, Quot.sound] -/
#guard_msgs in #print axioms returnWork_zero
/-- info: 'Workflow.ProgressEntry.grows_returnWork' depends on axioms: [propext, Classical.choice, Quot.sound] -/
#guard_msgs in #print axioms grows_returnWork
/-- info: 'Workflow.ProgressEntry.returnWork_keeps' depends on axioms: [propext, Classical.choice, Quot.sound] -/
#guard_msgs in #print axioms returnWork_keeps

end Workflow.ProgressEntry
