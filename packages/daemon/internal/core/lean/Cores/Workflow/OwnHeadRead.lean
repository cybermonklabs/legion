import Cores.Workflow.SettleAttest
import Cores.Workflow.Witnesses.OwnHeadRead

/-!
# A task is finished only on the read of its own current head (cybermonklabs/legion#9982)

#9982 (LEGION, INFRA-3570; open at `b868a608`) fixes main's engine: a task with attestations is done only at a head
whose own ancestry read found every input. Before it, a task's pass carried its join's inputs to its new head unread, a
read that found an input missing kept it (the read's answer was merged into the carried inputs), and a pull request
merged at that head let the task finish with no read at all.

The copy's record of what a task's head holds is `joinedHead` and `joinedInputs`. `joinedInputs` names the head an
ancestry read of the task's own head read under the task's own key (`ownKey`, Go's `"head:" + t.ID`,
`daemon/outbox_task_attestations.go:103`). The engine writes that read's answer (`attestationJoined`), which the copy
does not model; with #9982 it writes the answer alone, so where the key names `joinedHead`, `joinedInputs` is what the
read of `joinedHead` found. A pass moves `joinedHead` to the pass's head and keeps `joinedInputs` (`passAttested`), so
the key then names the older head; the copy's writer of a report's read, `keepAttestations`, writes no such key.

`ReadFound s T` is the rule: a read of `T`'s own current head stands, and it found each input `T`'s join takes now and,
where `T` implements or merges, the head at which each input was attested by an attester that does not read it.
`finishAttested_reads_own_head` states it over every stepping, for `finishAttested`, the settle's finish and the only
maker of done tasks that do not merge in any step (`done_only_through_attestation`, DoneOnlyStep.lean):
every ordinary task it makes done reads `ReadFound` in its output. Work that is an existing pull request
(`Task.pullRequestWork`) reads no ancestry: the finish makes it done on main, or where its pull request's nonempty head
is its passed head and each of its own attesting steps holds a current pass there (`OwnFinished`, Go's gate,
`workflow/attest.go:1218-1227`). `gate_opens_on_own_head_read` states it for the merge's gate, which attests the task
that merges, but for a task whose own pull request merged to main, which stands as merged at its gate (LEGION's decision
of 2026-12-17 04:13Z, the spec's R7 and R24 at v104 and v105), and for an existing pull request at its current head.
`Faults/MergedHeadProves.lean` plants the copy before the fix, which takes a merged pull request for the read, and
`Witnesses/OwnHeadRead.lean` holds #9982's table on the copy's step.
-/

namespace Workflow

namespace OwnHeadRead

open SettleAttest

set_option linter.unusedSimpArgs false

/-- The key under which the ancestry read of `t`'s own head records the head it read (Go's `"head:" + t.ID`). -/
def ownKey (t : Task) : String := "head:" ++ t.id

/-- The key under which a task's record holds the head at which attestation `a` read its input. -/
def attestationKey (a : Attestation) : String := s!"attestation:{a.task}:{a.attester}:{a.position}"

/-- #9982's rule, of task `T` in state `s`: a read of `T`'s own current head stands — `T` has a joined head, the head
of its last own pass, and its record names that head under `T`'s own key, which only the ancestry read of that head
writes — and that read found every input `T`'s attesters need. Each input `T`'s join takes now (each need and
implementation input at the head it passed at, and a need's work head, `joinInputs`) is `T`'s own head or is held under
its key. Where `T` implements or merges, the read also holds the head from each step that passed an
implementation input at its passed head, that the plan still names for that input, and whose task does
not read `T`. A task that neither implements nor merges is not held to those attestation heads. -/
def ReadFound (s : State) (T : Task) : Prop :=
  T.joinedHead ≠ "" ∧ headOf T.joinedInputs (ownKey T) = T.joinedHead ∧
    (joinInputs s.tasks T).2 = true ∧
    (∀ i ∈ (joinInputs s.tasks T).1, T.joinedHead = i.head ∨ headOf T.joinedInputs i.key = i.head) ∧
    ((implements T || merges T) = true → ∀ a ∈ s.evidence, a.task ∈ implementationInputs s.tasks T →
      a.verdict = VerdictPass → reads s.tasks a.attester T.id = false → (taskOf s.tasks a.task).2 = true →
      (taskOf s.tasks a.task).1.passedHead = a.sourceHead → attestationNamed s.tasks a = true →
      T.joinedHead = a.readHead ∨ headOf T.joinedInputs (attestationKey a) = a.readHead)

/-- How the finish makes done work that is an existing pull request (`SettleAttest.FinishCovered`): its work is on main,
or its pull request's nonempty head is its passed head (`SettleAttest.PullRequestHeadCurrent`) and each of its own
attesting steps holds a current pass there (`attesterCovered`, which reads such a task's own passes alone;
`DoneOnly.ownAttested_of_covered` reads them out of the evidence). -/
def OwnFinished (s : State) (T : Task) : Prop :=
  onMain T = true ∨ PullRequestHeadCurrent T ∧ attesterCovered s T = true

/-- What a task the finish makes done holds in its output: ordinary work, `ReadFound`; work that is an existing pull
request, `OwnFinished`. -/
def FinishedOnOwnHead (s : State) (T : Task) : Prop :=
  if T.pullRequestWork then OwnFinished s T else ReadFound s T

/-- The statement over a finish `finish` (the copy's `finishAttested`, or a planted one): from every stepping, every
task the finish holds done that its input did not hold done reads `FinishedOnOwnHead` in the finish's output:
`ReadFound` where its work is ordinary. -/
def FinishesOnOwnHeadRead (finish : Stepping → Stepping) : Prop :=
  ∀ (st : Stepping) (j : Nat), ((finish st).s.tasks.getD j default).state = TaskDone →
    (st.s.tasks.getD j default).state ≠ TaskDone →
      FinishedOnOwnHead (finish st).s ((finish st).s.tasks.getD j default)

theorem FinishedOnOwnHead.read {s : State} {T : Task} (h : FinishedOnOwnHead s T) (hf : T.pullRequestWork = false) :
    ReadFound s T := by
  unfold FinishedOnOwnHead at h
  rw [hf] at h
  exact h

theorem FinishedOnOwnHead.own {s : State} {T : Task} (h : FinishedOnOwnHead s T) (hf : T.pullRequestWork = true) :
    OwnFinished s T := by
  unfold FinishedOnOwnHead at h
  rw [hf] at h
  exact h

/-! ## What the gate's parts say -/

theorem ownHeadCovered_spec {t : Task} (h : ownHeadCovered t = true) :
    t.joinedHead ≠ "" ∧ headOf t.joinedInputs (ownKey t) = t.joinedHead := by
  unfold ownHeadCovered at h
  simp only [Bool.and_eq_true, bne_iff_ne, ne_eq, beq_iff_eq] at h
  exact h

/-- A read of `t`'s own current head stands for the inputs `t` needs now: it covered the joined head, and compared
those inputs (main's `ReadStands` at cybermonklabs/legion#9982's 22fa0ba1). -/
theorem readStands_spec {s : State} {t : Task} (h : readStands s t = true) :
    t.joinedHead ≠ "" ∧ headOf t.joinedInputs (ownKey t) = t.joinedHead ∧
      t.readComparedKnown = true ∧ t.readCompared = (readInputs s t).1 := by
  unfold readStands at h
  simp only [Bool.and_eq_true, beq_iff_eq] at h
  obtain ⟨⟨⟨-, hc⟩, hk⟩, he⟩ := h
  exact ⟨(ownHeadCovered_spec hc).1, (ownHeadCovered_spec hc).2, hk, he⟩

theorem passedHeadCurrent_spec {s : State} {t : Task} (h : passedHeadCurrent s t = true) :
    t.joinedHead ≠ "" ∧ headOf t.joinedInputs (ownKey t) = t.joinedHead := by
  unfold passedHeadCurrent at h
  simp only [Bool.and_eq_true] at h
  obtain ⟨h1, h2, -⟩ := readStands_spec h.2
  exact ⟨h1, h2⟩

/-- A loop whose every pass from `(none, ())` leaves with `some false` where `bad` names its element, and goes on with
`(none, ())` where it does not, leaves with `some false` or ends with `(none, ())` after no bad element. -/
theorem forIn_early {α : Type} (l : List α) (f : α → Option Bool × Unit → Id (ForInStep (Option Bool × Unit)))
    (bad : α → Bool)
    (hf : ∀ a ∈ l, f a (none, ()) =
      if bad a = true then pure (ForInStep.done (some false, ())) else pure (ForInStep.yield (none, ()))) :
    Id.run (forIn l ((none : Option Bool), ()) f) = (some false, ()) ∨
      (Id.run (forIn l ((none : Option Bool), ()) f) = (none, ()) ∧ ∀ a ∈ l, bad a = false) := by
  induction l with
  | nil => exact Or.inr ⟨rfl, fun a ha => absurd ha List.not_mem_nil⟩
  | cons x xs ih =>
    rw [List.forIn_cons, hf x List.mem_cons_self]
    have ih := ih fun a ha => hf a (List.mem_cons_of_mem _ ha)
    cases hb : bad x
    · simp only [Bool.false_eq_true, ↓reduceIte]
      rcases ih with h | ⟨h1, h2⟩
      · exact Or.inl h
      · refine Or.inr ⟨h1, fun a ha => ?_⟩
        rcases List.mem_cons.mp ha with rfl | ha
        · exact hb
        · exact h2 a ha
    · simp only [↓reduceIte]
      exact Or.inl rfl

theorem joinedCurrent_spec {tasks : List Task} {t : Task} (h : joinedCurrent tasks t = true) :
    (joinInputs tasks t).2 = true ∧
      ∀ i ∈ (joinInputs tasks t).1, t.joinedHead = i.head ∨ headOf t.joinedInputs i.key = i.head := by
  unfold joinedCurrent at h
  generalize joinInputs tasks t = p at h ⊢
  obtain ⟨inputs, ready⟩ := p
  cases ready
  · simp at h
  · refine ⟨rfl, ?_⟩
    simp only [Bool.not_true, Bool.false_eq_true, ↓reduceIte, Id.run_bind] at h
    rcases forIn_early inputs (fun i (_ : Option Bool × Unit) =>
        if (headOf t.joinedInputs i.key != i.head && t.joinedHead != i.head) = true then
          pure (ForInStep.done (some false, ()))
        else pure (ForInStep.yield (none, ())))
      (fun i => headOf t.joinedInputs i.key != i.head && t.joinedHead != i.head) (fun _ _ => rfl)
      with hq | ⟨-, hall⟩
    · rw [hq] at h
      cases h
    · intro i hi
      have := hall i hi
      simp only [Bool.and_eq_false_iff, bne_eq_false_iff_eq] at this
      rcases this with h1 | h1
      · exact Or.inr h1
      · exact Or.inl h1

/-- What `heldAttestationHeads`' loop refuses an attestation for: it reads the attestation (not its first or second
`continue`) and the task's join holds neither the head it read as the task's own head nor under its key. -/
def headBad (s : State) (t : Task) (a : Attestation) : Bool :=
  !(!(implementationInputs s.tasks t).contains a.task || a.verdict != VerdictPass || reads s.tasks a.attester t.id ||
    !attestationNamed s.tasks a) &&
    !(!(taskOf s.tasks a.task).2 || (taskOf s.tasks a.task).1.passedHead != a.sourceHead) &&
    (t.joinedHead != a.readHead && headOf t.joinedInputs (attestationKey a) != a.readHead)

theorem heldAttestationHeads_spec {s : State} {t : Task} (h : heldAttestationHeads s t = true) :
    ∀ a ∈ s.evidence, a.task ∈ implementationInputs s.tasks t → a.verdict = VerdictPass →
      reads s.tasks a.attester t.id = false → (taskOf s.tasks a.task).2 = true →
      (taskOf s.tasks a.task).1.passedHead = a.sourceHead → attestationNamed s.tasks a = true →
      t.joinedHead = a.readHead ∨ headOf t.joinedInputs (attestationKey a) = a.readHead := by
  unfold heldAttestationHeads at h
  simp only [Id.run_bind] at h
  rcases forIn_early s.evidence (fun a (_ : Option Bool × Unit) =>
        if (!(implementationInputs s.tasks t).contains a.task || a.verdict != VerdictPass ||
            reads s.tasks a.attester t.id || !attestationNamed s.tasks a) = true then pure (ForInStep.yield (none, ()))
        else if (!(taskOf s.tasks a.task).2 || (taskOf s.tasks a.task).1.passedHead != a.sourceHead) = true then
          pure (ForInStep.yield (none, ()))
        else if (t.joinedHead != a.readHead &&
            headOf t.joinedInputs s!"attestation:{a.task}:{a.attester}:{a.position}" != a.readHead) = true then
          pure (ForInStep.done (some false, ()))
        else pure (ForInStep.yield (none, ())))
      (headBad s t) (fun a _ => by
        unfold headBad attestationKey
        generalize (!(implementationInputs s.tasks t).contains a.task || a.verdict != VerdictPass ||
          reads s.tasks a.attester t.id || !attestationNamed s.tasks a) = c1
        generalize (!(taskOf s.tasks a.task).2 || (taskOf s.tasks a.task).1.passedHead != a.sourceHead) = c2
        generalize (t.joinedHead != a.readHead &&
          headOf t.joinedInputs s!"attestation:{a.task}:{a.attester}:{a.position}" != a.readHead) = c3
        cases c1 <;> cases c2 <;> cases c3 <;> rfl) with hq | ⟨-, hall⟩
  · rw [hq] at h
    cases h
  · intro a ha h1 h2 h3 h4 h5 hn
    have hc : (implementationInputs s.tasks t).contains a.task = true := List.contains_iff_mem.mpr h1
    have := hall a ha
    unfold headBad at this
    rw [hc, h2, h3, h4, h5, hn] at this
    simp only [bne_self_eq_false, Bool.not_true, Bool.or_false, Bool.not_false, Bool.true_and,
      Bool.and_eq_false_iff, bne_eq_false_iff_eq] at this
    exact this

/-- The fence of a task that implements or merges holds each head `heldAttestationHeads` reads. -/
theorem containsAttestationHeads_spec {s : State} {t : Task} (h : containsAttestationHeads s t = true)
    (hf : (implements t || merges t) = true) :
    ∀ a ∈ s.evidence, a.task ∈ implementationInputs s.tasks t → a.verdict = VerdictPass →
      reads s.tasks a.attester t.id = false → (taskOf s.tasks a.task).2 = true →
      (taskOf s.tasks a.task).1.passedHead = a.sourceHead → attestationNamed s.tasks a = true →
      t.joinedHead = a.readHead ∨ headOf t.joinedInputs (attestationKey a) = a.readHead :=
  heldAttestationHeads_spec (by unfold containsAttestationHeads at h; simpa [hf] using h)

/-- The gate of the settle and of the merge reads `ReadFound`: a task whose attestation is complete has a read of its
own current head standing. The read found every input its join takes now and, where it implements or merges,
the required heads from attesters still named by the plan that do not read it. -/
theorem readFound_of_complete {s : State} {T : Task} (h : AttestationComplete s T) : ReadFound s T := by
  obtain ⟨-, hjc, -, -, hcah, hphc⟩ := h
  obtain ⟨h1, h2⟩ := passedHeadCurrent_spec hphc
  obtain ⟨h3, h4⟩ := joinedCurrent_spec hjc
  exact ⟨h1, h2, h3, h4, fun hf => containsAttestationHeads_spec hcah hf⟩

/-! ## What `ReadFound` reads -/

theorem joinInputs_needs {ts : List Task} {t u : Task} (h : t.needs = u.needs) :
    joinInputs ts t = joinInputs ts u := by
  unfold joinInputs
  rw [implementationInputs_congr_needs h, h]

theorem visitReads_view {a b : List Task} (h : a.map view = b.map view) («to» : String) :
    ∀ (fuel : Nat) (id : String) (seen : List String),
      visitReads a «to» fuel id seen = visitReads b «to» fuel id seen
  | 0, _, _ => rfl
  | fuel + 1, id, seen => by
    have ih := visitReads_view h «to» fuel
    obtain ⟨hok, hv⟩ := taskOf_view h id
    simp only [visitReads]
    generalize taskOf a id = p at hok hv
    generalize taskOf b id = q at hok hv
    obtain ⟨u, ok⟩ := p
    obtain ⟨v, ok'⟩ := q
    dsimp only at hok hv ⊢
    subst hok
    obtain ⟨-, hn, -⟩ := view_eq hv
    simp only [ih, hn]

theorem reads_view {a b : List Task} (h : a.map view = b.map view) («from» «to» : String) :
    reads a «from» «to» = reads b «from» «to» := by
  have hneeds : a.map (fun u => u.needs.length) = b.map (fun u => u.needs.length) := by
    have := congrArg (List.map (fun v : JoinView =>
      v.2.1.length)) h
    simpa [List.map_map, Function.comp_def, view] using this
  unfold reads
  rw [hneeds, visitReads_view h]

/-- `ReadFound` reads the tasks' views, the evidence, and the id, needs, line and record of the task. -/
theorem ReadFound.congr {a b : State} {T U : Task} (hv : a.tasks.map view = b.tasks.map view)
    (he : a.evidence = b.evidence) (hid : T.id = U.id) (hn : T.needs = U.needs) (hj : T.joinedHead = U.joinedHead)
    (hi : T.joinedInputs = U.joinedInputs) (hl : T.line = U.line) (h : ReadFound a T) : ReadFound b U := by
  have hJ : joinInputs b.tasks U = joinInputs a.tasks T := by rw [← joinInputs_needs hn, joinInputs_view hv]
  have hI : implementationInputs b.tasks U = implementationInputs a.tasks T := by
    rw [← implementationInputs_congr_needs hn, implementationInputs_view hv]
  obtain ⟨h1, h2, h3, h4, h5⟩ := h
  refine ⟨hj ▸ h1, ?_, hJ ▸ h3, ?_, ?_⟩
  · unfold ownKey at h2 ⊢
    rw [← hid, ← hi, ← hj]
    exact h2
  · rw [hJ, ← hj, ← hi]
    exact h4
  · intro hf x hx hin hp hr hok hph hNamed
    have hf' : (implements T || merges T) = true := by
      unfold implements merges at hf ⊢
      rw [hl]
      exact hf
    obtain ⟨hok', hvw⟩ := taskOf_view hv x.task
    obtain ⟨-, -, -, hph', -⟩ := view_eq hvw
    rw [← hj, ← hi]
    exact h5 hf' x (he ▸ hx) (hI ▸ hin) hp (by rw [reads_view hv, hid]; exact hr) (hok'.trans hok)
      (hph'.trans hph) (by rw [SettleAttest.attestationNamed_view hv]; exact hNamed)

theorem finished_fields (s : State) (T : Task) :
    (finished s T).id = T.id ∧ (finished s T).needs = T.needs ∧ (finished s T).joinedHead = T.joinedHead ∧
      (finished s T).joinedInputs = T.joinedInputs := by
  unfold finished
  split <;> exact ⟨rfl, rfl, rfl, rfl⟩

theorem finished_line (s : State) (T : Task) : (finished s T).line = T.line := by
  unfold finished
  split <;> rfl

/-- The finish writes only the state and the wait of each task (`SettleAttest.finished`, round by round): every other
field of the task at `j`, its id, record, heads and whether its work is an existing pull request, is the input's. -/
theorem finishAttested_task (st : Stepping) (j : Nat) :
    ∃ a w, (finishAttested st).s.tasks.getD j default = { st.s.tasks.getD j default with state := a, wait := w } := by
  unfold finishAttested
  refine finishRounds_inv (fun x => ∀ j, ∃ a w,
      x.s.tasks.getD j default = { st.s.tasks.getD j default with state := a, wait := w }) ?_ _ st
    (fun j => ⟨(st.s.tasks.getD j default).state, (st.s.tasks.getD j default).wait, rfl⟩) j
  intro x hx j
  obtain ⟨ht, -⟩ := SettleAttest.finishPass_tasks x
  obtain ⟨a, w, haw⟩ := hx j
  rw [ht]
  by_cases hj : j < x.s.tasks.length
  · rw [getD_map_task _ _ hj]
    unfold finished
    split
    · exact ⟨TaskDone, "", by rw [haw]⟩
    · exact ⟨a, w, haw⟩
  · have h1 : (x.s.tasks.map (finished x.s)).getD j default = default := by
      rw [List.getD_eq_getElem?_getD, List.getElem?_eq_none (by simp only [List.length_map]; omega)]
      rfl
    have h2 : x.s.tasks.getD j default = default := by
      rw [List.getD_eq_getElem?_getD, List.getElem?_eq_none (by omega)]
      rfl
    rw [h1]
    exact ⟨a, w, h2 ▸ haw⟩

theorem finishAttested_pullRequestWork (st : Stepping) (j : Nat) :
    ((finishAttested st).s.tasks.getD j default).pullRequestWork = (st.s.tasks.getD j default).pullRequestWork := by
  obtain ⟨a, w, h⟩ := finishAttested_task st j
  rw [h]

theorem finishAttested_onMain (st : Stepping) (j : Nat) :
    onMain ((finishAttested st).s.tasks.getD j default) = onMain (st.s.tasks.getD j default) := by
  obtain ⟨a, w, h⟩ := finishAttested_task st j
  rw [h]
  try rfl

/-- A current pass reads the evidence and the task view, including the forward history for an own pass. -/
theorem attestationCurrent_view {s s' : State} {u v : Task} (he : s.evidence = s'.evidence) (hv : view u = view v)
    (attester : String) (p : Int64) : attestationCurrent s u attester p = attestationCurrent s' v attester p := by
  obtain ⟨hid, -, -, hph, -, hsp⟩ := view_eq hv
  obtain ⟨hhead, hf, hhist⟩ := view_forward hv
  have hown := view_pullRequestWork hv
  unfold attestationCurrent attestationSourceCurrent
  rw [he, hid, hph, hsp, hown]
  generalize evidenceOf s'.evidence v.id attester p = ev
  rcases ev with ⟨a, ok⟩
  dsimp only
  split
  · rfl
  · split
    · unfold forwardFor
      rw [hf, hhead, hhist]
      by_cases hlookup : (a.sourceHead != "" &&
          (v.forward.«from» != a.sourceHead || v.forward.to != v.pullHead)) = true
      · simp only [hlookup, ↓reduceIte]
        generalize v.forwardHistory.find? (fun f => f.«from» == a.sourceHead && f.to == v.pullHead) = prior
        cases prior <;> simp only [carriedTo, hf, hhead]
      · simp only [hlookup, ↓reduceIte, carriedTo, hf, hhead]
    · rfl

/-- The gate's check of a task's attesters (`attesterCovered`) reads the plan's attests, the evidence and the tasks'
views. -/
theorem attesterCovered_view {s s' : State} (ha : s.attests = s'.attests) (hv : s.tasks.map view = s'.tasks.map view)
    (he : s.evidence = s'.evidence) (T : Task) : attesterCovered s T = attesterCovered s' T := by
  have hA : ∀ p, attestedInputs s T p = attestedInputs s' T p := fun p => by
    unfold attestedInputs
    rw [ha, implementationInputs_view hv]
  have hC : ∀ (id : String) (p : Int64), attestationCurrent s (taskOf s.tasks id).1 T.id p =
      attestationCurrent s' (taskOf s'.tasks id).1 T.id p := fun id p =>
    attestationCurrent_view he (taskOf_view hv id).2 T.id p
  ok_unfold [Workflow.attesterCovered, hA, hC]

/-- `FinishedOnOwnHead` reads the tasks' views, the evidence, the plan's attests, and of the task its id, needs, record,
whether its work is an existing pull request, its work on main, its pull request's head and the gate's check of its
attesters. -/
theorem FinishedOnOwnHead.congr {a b : State} {T U : Task} (hv : a.tasks.map view = b.tasks.map view)
    (he : a.evidence = b.evidence) (hid : T.id = U.id) (hn : T.needs = U.needs) (hj : T.joinedHead = U.joinedHead)
    (hi : T.joinedInputs = U.joinedInputs) (hl : T.line = U.line)
    (hf : T.pullRequestWork = U.pullRequestWork) (hm : onMain T = onMain U)
    (hp : PullRequestHeadCurrent T ↔ PullRequestHeadCurrent U) (hc : attesterCovered a T = attesterCovered b U)
    (h : FinishedOnOwnHead a T) : FinishedOnOwnHead b U := by
  unfold FinishedOnOwnHead at h ⊢
  rw [← hf]
  by_cases hpr : T.pullRequestWork = true
  · rw [if_pos hpr] at h ⊢
    unfold OwnFinished at h ⊢
    rw [← hm, ← hc]
    exact h.imp id (fun h' => ⟨hp.1 h'.1, h'.2⟩)
  · rw [if_neg hpr] at h ⊢
    exact ReadFound.congr hv he hid hn hj hi hl h

/-- The finish's gate (`FinishCovered`) gives `FinishedOnOwnHead`. -/
theorem finishedOnOwnHead_of_covered {s : State} {T : Task} (h : FinishCovered s T) : FinishedOnOwnHead s T := by
  unfold FinishCovered at h
  unfold FinishedOnOwnHead
  by_cases hf : T.pullRequestWork = true
  · rw [if_pos hf] at h ⊢
    exact h
  · rw [if_neg hf] at h ⊢
    exact readFound_of_complete h

/-! ## The finish and the merge's gate -/

/-- Every task `x` holds done that `st` does not reads `FinishedOnOwnHead` in `x`. -/
def FinishInv (st x : Stepping) : Prop :=
  ∀ j, (x.s.tasks.getD j default).state = TaskDone → (st.s.tasks.getD j default).state ≠ TaskDone →
    FinishedOnOwnHead x.s (x.s.tasks.getD j default)

theorem finishInv_finishPass (st x : Stepping) (hx : FinishInv st x) : FinishInv st (finishPass x) := by
  intro j hd hn
  obtain ⟨ht, -⟩ := SettleAttest.finishPass_tasks x
  have hev : (finishPass x).s.evidence = x.s.evidence := by
    have := congrArg State.evidence (keeps3_finishPass x)
    simpa using this
  have hat : (finishPass x).s.attests = x.s.attests := by
    have := congrArg State.attests (keeps3_finishPass x)
    simpa using this
  have hview : (finishPass x).s.tasks.map view = x.s.tasks.map view := by rw [ht, map_view_finished]
  by_cases hj : j < x.s.tasks.length
  · rw [ht, getD_map_task _ _ hj] at hd ⊢
    have hcov : attesterCovered x.s (x.s.tasks.getD j default) =
        attesterCovered (finishPass x).s (x.s.tasks.getD j default) :=
      attesterCovered_view hat.symm hview.symm hev.symm _
    unfold finished at hd ⊢
    split at hd
    · rename_i hc
      rw [if_pos hc]
      exact FinishedOnOwnHead.congr hview.symm hev.symm rfl rfl rfl rfl rfl rfl rfl Iff.rfl (hcov.trans rfl)
        (finishedOnOwnHead_of_covered hc.2)
    · rename_i hc
      rw [if_neg hc]
      exact FinishedOnOwnHead.congr hview.symm hev.symm rfl rfl rfl rfl rfl rfl rfl Iff.rfl hcov (hx j hd hn)
  · have hlen : (finishPass x).s.tasks.length = x.s.tasks.length := by rw [ht, List.length_map]
    rw [List.getD_eq_getElem?_getD, List.getElem?_eq_none (by omega)] at hd
    exact absurd hd (by decide)

/-- The copy's finish, the settle's (doc.go lines 651-652) and the merge's gate's: from every stepping, each ordinary
task it makes done has a read of its own current head standing, which found every input its attesters need; each task
whose work is an existing pull request is on main, or at its pull request's nonempty head with its own attesters'
current passes. A pass's carried inputs and a pull request merged at the head finish no ordinary task. -/
theorem finishAttested_reads_own_head : FinishesOnOwnHeadRead finishAttested := by
  intro st j hd hn
  unfold finishAttested at hd ⊢
  exact finishRounds_inv (FinishInv st) (finishInv_finishPass st) _ st (fun j hd hn => absurd hd hn) j hd hn

/-- An opened gate speaks either for work already on main, the current head of an existing pull
request, or a successful ancestry read of ordinary work. -/
theorem gate_opens_on_own_head_read (st : Stepping) (ti : Nat) (h : (mergeAttested st ti).1 = true) :
    let F := (finishAttested st).s
    let T := F.tasks.getD ti default
    onMain T = true ∨ (T.pullRequestWork = true ∧ PullRequestHeadCurrent T) ∨ ReadFound F T := by
  let F := (finishAttested st).s
  let T := F.tasks.getD ti default
  have hgate : GateOpen F T := (gate_iff st ti).1 h
  rcases hgate.2 with hm | hc
  · exact Or.inl hm
  · by_cases hp : T.pullRequestWork = true
    · exact Or.inr (Or.inl ⟨hp, by simpa only [hp, ↓reduceIte] using hc⟩)
    · exact Or.inr (Or.inr (readFound_of_complete (by simpa only [hp, ↓reduceIte] using hc)))

/-- #9982's third case as the finish's input: the read of `head-c` found `a`. -/
def holdingCase : Stepping :=
  { s := Witnesses.OwnHeadRead.withC Witnesses.OwnHeadRead.holding PullRequestMerged, effects := [], «at» := 0 }

/-- #9982's first case as the finish's input: `c`'s pull request merged at `head-c`, no read of it. -/
def unreadCase : Stepping :=
  { s := Witnesses.OwnHeadRead.withC Witnesses.OwnHeadRead.carried PullRequestMerged, effects := [], «at» := 0 }

/-- The statement's case occurs: on `holdingCase` the finish makes `c` done, and `c` was passed; on `unreadCase` it
leaves `c` passed. -/
theorem finishAttested_reads_own_head_coverage :
    ((finishAttested holdingCase).s.tasks.getD 1 default).state = TaskDone ∧
    (holdingCase.s.tasks.getD 1 default).state = TaskPassed ∧
    ((finishAttested unreadCase).s.tasks.getD 1 default).state = TaskPassed := by
  decide +kernel

/-- An existing pull request open at `h2`, passed at `h2`, whose one step attests nothing: it has no own attester to
miss. -/
def prOpenTask : Task :=
  { (default : Task) with
    id := "pr", line := [{ (default : LineStep) with phase := Testing, role := Tester }], «at» := 1,
    state := TaskPassed, pullRequestWork := true, pullState := PullRequestOpen, pullHead := "h2", passedHead := "h2" }

def prOpenCase : Stepping :=
  { s := { (default : State) with attests := true, tasks := [prOpenTask] }, effects := [], «at» := 0 }

/-- The same task as ordinary work. -/
def ordinaryOpenCase : Stepping :=
  { s := { (default : State) with attests := true, tasks := [{ prOpenTask with pullRequestWork := false }] },
    effects := [], «at» := 0 }

/-- The existing pull request branch's case: the finish makes `prOpenCase`'s task done at its pull request's head,
with no read asked; the control: the same task as ordinary work stays passed, no read of its head standing. -/
theorem finishAttested_reads_own_head_pr_case :
    ((finishAttested prOpenCase).s.tasks.getD 0 default).state = TaskDone ∧
    (prOpenCase.s.tasks.getD 0 default).state = TaskPassed ∧ (finishAttested prOpenCase).effects = [] ∧
    ((finishAttested ordinaryOpenCase).s.tasks.getD 0 default).state = TaskPassed := by
  decide +kernel

/-- info: 'Workflow.OwnHeadRead.readFound_of_complete' depends on axioms: [propext, Classical.choice, Quot.sound] -/
#guard_msgs in #print axioms readFound_of_complete
/--
info: 'Workflow.OwnHeadRead.finishAttested_reads_own_head' depends on axioms: [propext, Classical.choice, Quot.sound]
-/
#guard_msgs in #print axioms finishAttested_reads_own_head
/--
info: 'Workflow.OwnHeadRead.gate_opens_on_own_head_read' depends on axioms: [propext, Classical.choice, Quot.sound]
-/
#guard_msgs in #print axioms gate_opens_on_own_head_read
/--
info: 'Workflow.OwnHeadRead.finishAttested_reads_own_head_coverage' depends on axioms: [propext, Classical.choice, Quot.sound]
-/
#guard_msgs in #print axioms finishAttested_reads_own_head_coverage

end OwnHeadRead

end Workflow
