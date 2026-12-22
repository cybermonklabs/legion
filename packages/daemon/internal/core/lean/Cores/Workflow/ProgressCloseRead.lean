import Cores.Workflow.ProgressCloseLacking
import Cores.Workflow.LackingRules

/-!
# The attestation's readers, read on two states whose tasks differ only where none of them reads (INFRA-6532)

The close of a fact changes, after the settle's last pass reads its state, only the state, wait, place, count of
returns or joins and retro notices of a task (`returnLacking`, `agentAvailable`), and the carried mark of a task the
last pass returns or rejoins, which that move ends (`endedUnmerged`). The readers of the attestation
(`implementationInputs`, `reads`, `containsAttestationHeads`, `joinInputs`, `joinedCurrent`, `inputsDone`) read of the
other tasks their ids, lines, needs and heads (`SameView`), and their states only through `stepsPassed` and `inputDone`.
This file gives each reader's value on one state from its value on the other, and the readers' own facts the close's
proof uses: when `joinInputs` is ready, and what `taskAttested` false names.
-/

namespace Workflow
namespace Progress
namespace Close

/-! ## Two tasks of one view -/

/-- The fields of a task the readers of the attestation read of it, but its state: the same, but for a carried mark,
which only ends (a return or a rejoin ends it, and no move sets it). -/
def SameView (x y : Task) : Prop :=
  y.id = x.id ∧ y.line = x.line ∧ y.needs = x.needs ∧ y.passedHead = x.passedHead ∧ y.joinedHead = x.joinedHead ∧
    y.joinedInputs = x.joinedInputs ∧ y.pullState = x.pullState ∧ y.pullHead = x.pullHead ∧
    y.pullMergedIntoIssueBase = x.pullMergedIntoIssueBase ∧ y.passedHeadOnMain = x.passedHeadOnMain ∧
    y.attestationTargets = x.attestationTargets ∧
    (y.endedUnmerged = true → x.endedUnmerged = true)

theorem SameView.refl (x : Task) : SameView x x := ⟨rfl, rfl, rfl, rfl, rfl, rfl, rfl, rfl, rfl, rfl, rfl, id⟩

theorem SameView.trans {x y z : Task} (h1 : SameView x y) (h2 : SameView y z) : SameView x z := by
  obtain ⟨a1, a2, a3, a4, a5, a6, a7, a8, a9, a10, a11, a12⟩ := h1
  obtain ⟨b1, b2, b3, b4, b5, b6, b7, b8, b9, b10, b11, b12⟩ := h2
  exact ⟨b1.trans a1, b2.trans a2, b3.trans a3, b4.trans a4, b5.trans a5, b6.trans a6, b7.trans a7, b8.trans a8,
    b9.trans a9, b10.trans a10, b11.trans a11, fun h => a12 (b12 h)⟩

/-- A task and the task with another wait are of one view: the hold for a verifying (`waitVerifying`) writes the wait
alone. -/
theorem SameView.wait (x : Task) (w : String) : SameView x { x with wait := w } :=
  ⟨rfl, rfl, rfl, rfl, rfl, rfl, rfl, rfl, rfl, rfl, rfl, id⟩

theorem SameView.targets {x y : Task} (h : SameView x y) :
    y.attestationTargets = x.attestationTargets := h.2.2.2.2.2.2.2.2.2.2.1

theorem SameView.mark {x y : Task} (h : SameView x y) :
    y.endedUnmerged = true → x.endedUnmerged = true := h.2.2.2.2.2.2.2.2.2.2.2

/-- Two finds of an id that the readers read alike: found on both or neither, and the same task but perhaps its wait,
which no reader of the attestation reads (the hold for a verifying writes the wait alone, `waitVerifying`). -/
def FoundAlike (p q : Task × Bool) : Prop := q.2 = p.2 ∧ ∃ w, q.1 = { p.1 with wait := w }

theorem FoundAlike.of_eq {p q : Task × Bool} (h : p = q) : FoundAlike p q := by
  subst h
  exact ⟨rfl, p.1.wait, rfl⟩

theorem FoundAlike.steps_eq {p q : Task × Bool} (h : FoundAlike p q) : stepsPassed q.1 = stepsPassed p.1 := by
  obtain ⟨-, w, hw⟩ := h
  rw [hw]
  rfl

theorem FoundAlike.done_eq {p q : Task × Bool} (h : FoundAlike p q) : inputDone q.1 = inputDone p.1 := by
  obtain ⟨-, w, hw⟩ := h
  rw [hw]
  rfl

/-- A find whose task differs only in its wait is the other find with that wait. -/
theorem FoundAlike.eq {p q : Task × Bool} (h : FoundAlike p q) : ∃ w, q = ({ p.1 with wait := w }, p.2) := by
  obtain ⟨h1, w, h2⟩ := h
  exact ⟨w, Prod.ext h2 h1⟩

/-- Two lists of tasks of one view at each index. -/
def ViewsAgree (a b : List Task) : Prop := b.length = a.length ∧ ∀ j, SameView (a.getD j default) (b.getD j default)

theorem ViewsAgree.ids {a b : List Task} (h : ViewsAgree a b) : b.map (·.id) = a.map (·.id) :=
  Rows.ids_of_getD h.1 fun j _ => (h.2 j).1

theorem ViewsAgree.index {a b : List Task} (h : ViewsAgree a b) (id : String) :
    Workflow.taskIndex b id = Workflow.taskIndex a id :=
  C5Frames.taskIndex_ids h.ids id

/-- The task of an id on each list: found on both or neither, of one view. -/
theorem ViewsAgree.find {a b : List Task} (h : ViewsAgree a b) (id : String) :
    (Workflow.taskOf b id).2 = (Workflow.taskOf a id).2 ∧
      SameView (Workflow.taskOf a id).1 (Workflow.taskOf b id).1 := by
  unfold Workflow.taskOf
  rw [h.index id]
  rcases Workflow.taskIndex a id with ⟨i, ok⟩
  cases ok
  · exact ⟨rfl, SameView.refl _⟩
  · exact ⟨rfl, h.2 _⟩

theorem implements_of_view {x y : Task} (h : SameView x y) : implements y = implements x := by
  unfold implements; rw [h.2.1]

theorem merges_of_view {x y : Task} (h : SameView x y) : merges y = merges x := by
  unfold merges; rw [h.2.1]

/-! ## The readers that read views alone -/

theorem visitInputs_agree {a b : List Task} (h : ViewsAgree a b) :
    ∀ (fuel : Nat) (id : String) (acc : List String × List String),
      visitInputs b fuel id acc = visitInputs a fuel id acc
  | 0, _, _ => rfl
  | fuel + 1, id, (seen, found) => by
    unfold visitInputs
    obtain ⟨hok, hv⟩ := h.find id
    rcases hA : Workflow.taskOf a id with ⟨ua, oka⟩
    rcases hB : Workflow.taskOf b id with ⟨ub, okb⟩
    rw [hA, hB] at hok hv
    simp only at hok hv
    subst hok
    have himp := implements_of_view hv
    have hneeds : ub.needs = ua.needs := hv.2.2.1
    simp only [himp, hneeds]
    split
    · rfl
    · split
      · rfl
      · split
        · rfl
        · have hf : ∀ (l : List String) (acc : List String × List String),
              l.foldl (fun acc need => visitInputs b fuel need acc) acc =
                l.foldl (fun acc need => visitInputs a fuel need acc) acc := by
            intro l
            induction l with
            | nil => intro _; rfl
            | cons n l ih => intro acc; simp only [List.foldl_cons]; rw [visitInputs_agree h fuel n acc]; exact ih _
          exact hf _ _

theorem needsFuel_agree {a b : List Task} (h : ViewsAgree a b) (t : Task) : needsFuel b t = needsFuel a t := by
  unfold needsFuel
  have : b.map (fun u => u.needs.length) = a.map (fun u => u.needs.length) := by
    apply List.ext_getElem (by simp [h.1])
    intro n h1 h2
    have hv := h.2 n
    simp only [List.length_map] at h1 h2
    simp only [List.getElem_map]
    have e1 : b.getD n default = b[n] := by simp [List.getD_eq_getElem?_getD, h1]
    have e2 : a.getD n default = a[n] := by simp [List.getD_eq_getElem?_getD, h2]
    rw [e1, e2] at hv
    rw [hv.2.2.1]
  rw [this]

theorem implementationInputs_agree {a b : List Task} (h : ViewsAgree a b) (t : Task) :
    implementationInputs b t = implementationInputs a t := by
  unfold implementationInputs
  simp only [Id.run]
  rw [needsFuel_agree h t]
  have hv : ∀ fuel id acc, visitInputs b fuel id acc = visitInputs a fuel id acc := visitInputs_agree h
  simp only [hv]
  generalize (forIn t.needs (([], []) : List String × List String) fun need r =>
    (pure (ForInStep.yield (visitInputs a (needsFuel a t) need r)) : Id _)) = acc
  have hloop : ∀ (l : List Task) (init : List String),
      (forIn (m := Id) l init fun u r =>
        if acc.2.contains u.id = true then pure (ForInStep.yield (r ++ [u.id])) else pure (ForInStep.yield r)) =
        init ++ (l.map (·.id)).filter (fun x => acc.2.contains x) := by
    intro l
    induction l with
    | nil => intro init; simp; rfl
    | cons u l ih =>
      intro init
      rw [List.forIn_cons]
      by_cases hc : acc.2.contains u.id = true
      · have hc' : u.id ∈ acc.2 := by simpa using hc
        simp only [hc, ↓reduceIte, pure_bind]
        rw [ih]
        simp [hc']
      · have hc' : u.id ∉ acc.2 := by simpa using hc
        simp only [hc, Bool.false_eq_true, ↓reduceIte, pure_bind]
        rw [ih]
        simp [hc']
  show (do let r ← forIn (m := Id) b [] _; pure r : Id _) = (do let r ← forIn (m := Id) a [] _; pure r : Id _)
  rw [hloop b [], hloop a [], h.ids]

theorem visitReads_agree {a b : List Task} (h : ViewsAgree a b) («to» : String) :
    ∀ (fuel : Nat) (id : String) (seen : List String),
      visitReads b «to» fuel id seen = visitReads a «to» fuel id seen
  | 0, _, _ => rfl
  | fuel + 1, id, seen => by
    unfold visitReads
    obtain ⟨hok, hv⟩ := h.find id
    rcases hA : Workflow.taskOf a id with ⟨ua, oka⟩
    rcases hB : Workflow.taskOf b id with ⟨ub, okb⟩
    rw [hA, hB] at hok hv
    simp only at hok hv
    subst hok
    have hneeds : ub.needs = ua.needs := hv.2.2.1
    simp only [hneeds]
    split
    · rfl
    · split
      · rfl
      · split
        · rfl
        · have hf : ∀ (l : List String) (acc : Bool × List String),
              l.foldl (fun (found, seen) need => if found then (true, seen) else visitReads b «to» fuel need seen) acc =
                l.foldl (fun (found, seen) need => if found then (true, seen) else visitReads a «to» fuel need seen)
                  acc := by
            intro l
            induction l with
            | nil => intro _; rfl
            | cons n l ih =>
              intro acc
              simp only [List.foldl_cons]
              rw [visitReads_agree h «to» fuel n]
              exact ih _
          exact hf _ _

theorem reads_agree {a b : List Task} (h : ViewsAgree a b) («from» «to» : String) :
    reads b «from» «to» = reads a «from» «to» := by
  unfold reads
  have : (b.map fun u => u.needs.length).sum = (a.map fun u => u.needs.length).sum := by
    congr 1
    apply List.ext_getElem (by simp [h.1])
    intro n h1 h2
    have hv := h.2 n
    simp only [List.length_map] at h1 h2
    simp only [List.getElem_map]
    have e1 : b.getD n default = b[n] := by simp [List.getD_eq_getElem?_getD, h1]
    have e2 : a.getD n default = a[n] := by simp [List.getD_eq_getElem?_getD, h2]
    rw [e1, e2] at hv
    rw [hv.2.2.1]
  rw [this, visitReads_agree h]

theorem attestationDeclared_grows {a b : State} (h : ViewsAgree a.tasks b.tasks)
    (ha : a.attests = b.attests) (e : Attestation) (hd : attestationDeclared a e = true) :
    attestationDeclared b e = true := by
  obtain ⟨hf, hv⟩ := h.find e.attester
  have hs : isStepPlace (taskOf b.tasks e.attester).1 e.position =
      isStepPlace (taskOf a.tasks e.attester).1 e.position := by
    unfold isStepPlace stepAt
    rw [hv.2.1]
  have hg := SettleAttest.attestedInputs_grow e.position ha hv.1.symm hv.2.1.symm hv.2.2.1.symm
    hv.targets.symm fun id => ⟨(h.find id).1.symm, (h.find id).2.mark⟩
  rcases h₁ : taskOf a.tasks e.attester with ⟨x, fx⟩
  rcases h₂ : taskOf b.tasks e.attester with ⟨y, fy⟩
  simp only [attestationDeclared, h₁, h₂, Bool.and_eq_true, List.contains_iff_mem] at hd ⊢
  simp only [h₁, h₂] at hf hs hg
  exact ⟨⟨hf.trans hd.1.1, hs.trans hd.1.2⟩, hg _ hd.2⟩

/-- Rejoining or returning an input can add a required head, not remove one. -/
theorem containsAttestationHeads_agree {a b : State} (h : ViewsAgree a.tasks b.tasks) (he : b.evidence = a.evidence)
    (ha : a.attests = b.attests) (t : Task) (hb : containsAttestationHeads b t = true) :
    containsAttestationHeads a t = true := by
  apply LackingRules.containsAttestationHeads_of_declared
  intro e hm hi hv hr hf hp hd
  apply OwnHeadRead.containsAttestationHeads_spec hb e (he.symm ▸ hm)
  · rw [implementationInputs_agree h t]; exact hi
  · exact hv
  · rw [reads_agree h]; exact hr
  · rw [(h.find e.task).1]; exact hf
  · rw [(h.find e.task).2.2.2.2.1]; exact hp
  · exact attestationDeclared_grows h ha e hd

private theorem attestation_at_mark_agree {a b : State} (h : ViewsAgree a.tasks b.tasks)
    (ha : a.attests = b.attests) (e : Attestation)
    (hm : (taskOf b.tasks e.task).1.endedUnmerged = (taskOf a.tasks e.task).1.endedUnmerged) :
    attestationDeclared b e = attestationDeclared a e ∧ attestationNamed b.tasks e = attestationNamed a.tasks e := by
  obtain ⟨hf, hv⟩ := h.find e.attester
  exact SettleAttest.attestation_head_read_eq e ha.symm hf hv.1 hv.2.1 hv.2.2.1 hv.targets (h.find e.task).1 hm

private theorem skip_head_agree {a b : State} (h : ViewsAgree a.tasks b.tasks) (ha : a.attests = b.attests)
    (t : Task) (hm : ∀ id ∈ implementationInputs a.tasks t,
      (taskOf b.tasks id).1.endedUnmerged = (taskOf a.tasks id).1.endedUnmerged) (e : Attestation) :
    (!(implementationInputs b.tasks t).contains e.task || e.verdict != VerdictPass || reads b.tasks e.attester t.id ||
      !attestationDeclared b e || !attestationNamed b.tasks e) =
    (!(implementationInputs a.tasks t).contains e.task || e.verdict != VerdictPass || reads a.tasks e.attester t.id ||
      !attestationDeclared a e || !attestationNamed a.tasks e) := by
  rw [implementationInputs_agree h, reads_agree h]
  by_cases hi : e.task ∈ implementationInputs a.tasks t
  · obtain ⟨hd, hn⟩ := attestation_at_mark_agree h ha e (hm _ hi)
    rw [hd, hn]
  · have hno : (implementationInputs a.tasks t).contains e.task = false :=
      Bool.eq_false_iff.mpr (fun hyes => hi (List.contains_iff_mem.mp hyes))
    simp [hno]

/-- Required-head equality uses only the carried marks of the task's own implementation inputs. -/
theorem neededAttestationHeads_agree {a b : State} (h : ViewsAgree a.tasks b.tasks) (he : b.evidence = a.evidence)
    (ha : a.attests = b.attests) (t : Task) (hm : ∀ id ∈ implementationInputs a.tasks t,
      (taskOf b.tasks id).1.endedUnmerged = (taskOf a.tasks id).1.endedUnmerged) :
    neededAttestationHeads b t = neededAttestationHeads a t := by
  have hok : ∀ id, (Workflow.taskOf b.tasks id).2 = (Workflow.taskOf a.tasks id).2 := fun id => (h.find id).1
  have hph : ∀ id, (Workflow.taskOf b.tasks id).1.passedHead = (Workflow.taskOf a.tasks id).1.passedHead :=
    fun id => (h.find id).2.2.2.2.1
  unfold neededAttestationHeads
  simp only [Id.run, he, skip_head_agree h ha t hm, hok, hph]

theorem containsAttestationHeads_agree_of_marks {a b : State} (h : ViewsAgree a.tasks b.tasks)
    (he : b.evidence = a.evidence) (ha : a.attests = b.attests) (t : Task) (hm : ∀ id ∈ implementationInputs a.tasks t,
      (taskOf b.tasks id).1.endedUnmerged = (taskOf a.tasks id).1.endedUnmerged) :
    containsAttestationHeads b t = containsAttestationHeads a t := by
  have hok : ∀ id, (Workflow.taskOf b.tasks id).2 = (Workflow.taskOf a.tasks id).2 := fun id => (h.find id).1
  have hph : ∀ id, (Workflow.taskOf b.tasks id).1.passedHead = (Workflow.taskOf a.tasks id).1.passedHead :=
    fun id => (h.find id).2.2.2.2.1
  unfold containsAttestationHeads
  simp only [Id.run, he, skip_head_agree h ha t hm, hok, hph]

/-- `readInputs` reads the join and the heads at which the inputs were attested. -/
theorem readInputs_congr {a b : State} {t : Task} (hj : joinInputs b.tasks t = joinInputs a.tasks t)
    (hn : neededAttestationHeads b t = neededAttestationHeads a t) : readInputs b t = readInputs a t := by
  unfold readInputs
  simp only [Id.run, hj, hn]

/-- `readStands` reads of the state only `readInputs`. -/
theorem readStands_congr {a b : State} {t : Task} (h : readInputs b t = readInputs a t) :
    readStands b t = readStands a t := by
  unfold readStands
  rw [h]

/-- A loop's value reads its body only on the list's elements. -/
theorem forIn_congr_mem {α β : Type} (l : List α) (init : β) {f g : α → β → Id (ForInStep β)}
    (h : ∀ a ∈ l, ∀ b, f a b = g a b) : forIn l init f = forIn l init g := by
  induction l generalizing init with
  | nil => rfl
  | cons x xs ih =>
    rw [List.forIn_cons, List.forIn_cons, h x List.mem_cons_self]
    congr 1
    funext r
    cases r with
    | done b => rfl
    | yield b => exact ih b fun a ha => h a (List.mem_cons_of_mem _ ha)

/-- `joinInputs` reads the task of each id it joins, but its wait, and the implementation inputs. -/
theorem joinInputs_congr {a b : List Task} {t : Task} (h1 : implementationInputs a t = implementationInputs b t)
    (h2 : ∀ id ∈ t.needs ++ implementationInputs b t, FoundAlike (Workflow.taskOf a id) (Workflow.taskOf b id)) :
    joinInputs a t = joinInputs b t := by
  have hids : joinIds a t = joinIds b t := by
    unfold joinIds
    rw [h1]
    refine List.filter_congr fun id hid => ?_
    obtain ⟨-, w, hw⟩ := h2 id hid
    rw [hw]
    rfl
  unfold joinInputs
  rw [hids]
  simp only [Id.run]
  congr 1
  apply forIn_congr_mem
  intro id hid r
  obtain ⟨w, hw⟩ := (h2 id (List.mem_filter.mp hid).1).eq
  rw [hw]
  all_goals
    generalize Workflow.taskOf a id = p
    obtain ⟨u, f⟩ := p
    rfl

theorem joinedCurrent_congr {a b : List Task} {t : Task} (h : joinInputs a t = joinInputs b t) :
    joinedCurrent a t = joinedCurrent b t := by
  unfold joinedCurrent
  simp only [Id.run, h]

theorem inputsDone_congr {a b : List Task} {t : Task}
    (h : ∀ id ∈ t.needs, FoundAlike (Workflow.taskOf a id) (Workflow.taskOf b id)) :
    inputsDone a t = inputsDone b t := by
  unfold inputsDone
  have key : ∀ l : List String, (∀ id ∈ l, FoundAlike (Workflow.taskOf a id) (Workflow.taskOf b id)) →
      l.all (fun id => (Workflow.taskOf a id).2 && inputDone (Workflow.taskOf a id).1) =
        l.all (fun id => (Workflow.taskOf b id).2 && inputDone (Workflow.taskOf b id).1) := by
    intro l
    induction l with
    | nil => intro _; rfl
    | cons x xs ih =>
      intro hl
      have hx := hl x List.mem_cons_self
      simp only [List.all_cons, hx.1, hx.done_eq, ih fun id hid => hl id (List.mem_cons_of_mem _ hid)]
  exact key _ h

/-- `joinInputs` is ready where every id it joins names a task that passed at a head. -/
theorem joinInputs_ready {tasks : List Task} {t : Task}
    (h : ∀ id ∈ t.needs ++ implementationInputs tasks t, (Workflow.taskOf tasks id).2 = true ∧
      stepsPassed (Workflow.taskOf tasks id).1 = true ∧ (Workflow.taskOf tasks id).1.passedHead ≠ "") :
    (joinInputs tasks t).2 = true := by
  have h' : ∀ id ∈ joinIds tasks t, (Workflow.taskOf tasks id).2 = true ∧
      stepsPassed (Workflow.taskOf tasks id).1 = true ∧ (Workflow.taskOf tasks id).1.passedHead ≠ "" :=
    fun id hid => h id (List.mem_filter.mp hid).1
  unfold joinInputs
  simp only [Id.run]
  generalize joinIds tasks t = L at h'
  have key : ∀ (l : List String) (acc : List Input), (∀ id ∈ l, (Workflow.taskOf tasks id).2 = true ∧
      stepsPassed (Workflow.taskOf tasks id).1 = true ∧ (Workflow.taskOf tasks id).1.passedHead ≠ "") →
      ∃ out : List Input, (forIn (m := Id) l ((none : Option (List Input × Bool)), acc) fun id r =>
        if (!(Workflow.taskOf tasks id).snd || !stepsPassed (Workflow.taskOf tasks id).fst ||
            (Workflow.taskOf tasks id).fst.passedHead == "") = true then
          pure (ForInStep.done (some ([], false), r.snd))
        else if (t.needs.contains id && (Workflow.taskOf tasks id).fst.joinedHead != "" &&
            (Workflow.taskOf tasks id).fst.joinedHead != (Workflow.taskOf tasks id).fst.passedHead) = true then
          pure (ForInStep.yield (none, putInput (putInput r.snd
            { key := id, head := (Workflow.taskOf tasks id).fst.passedHead })
            { key := "work:" ++ id, head := (Workflow.taskOf tasks id).fst.joinedHead }))
        else pure (ForInStep.yield (none, putInput r.snd { key := id, head := (Workflow.taskOf tasks id).fst.passedHead })))
        = (none, out) := by
    intro l
    induction l with
    | nil => intro acc _; exact ⟨acc, rfl⟩
    | cons x xs ih =>
      intro acc hl
      obtain ⟨h1, h2, h3⟩ := hl x List.mem_cons_self
      have hg : (!(Workflow.taskOf tasks x).snd || !stepsPassed (Workflow.taskOf tasks x).fst ||
          (Workflow.taskOf tasks x).fst.passedHead == "") = false := by
        simp [h1, h2, h3]
      rw [List.forIn_cons]
      simp only [hg, Bool.false_eq_true, ↓reduceIte]
      split
      · exact ih _ fun id hid => hl id (List.mem_cons_of_mem _ hid)
      · exact ih _ fun id hid => hl id (List.mem_cons_of_mem _ hid)
  obtain ⟨out, hout⟩ := key L [] h'
  rw [hout]
  rfl

/-- A loop whose every step from an unanswered state holds `P` of its element and stays unanswered, or stops with a
result, holds `P` of each element where it ends unanswered. -/
theorem forIn_none_all {α R A : Type} (P : α → Prop) (f : α → Option R × A → Id (ForInStep (Option R × A)))
    (hf : ∀ a acc, (P a ∧ ∃ acc', f a (none, acc) = .yield (none, acc')) ∨
      ∃ r acc', f a (none, acc) = .done (some r, acc')) :
    ∀ (L : List α) (acc : A), (forIn L ((none : Option R), acc) f).1 = none → ∀ a ∈ L, P a
  | [], _, _ => fun _ h => by simp at h
  | a :: L, acc, hn => by
    rw [List.forIn_cons] at hn
    rcases hf a acc with ⟨hp, acc', he⟩ | ⟨r, acc', he⟩
    · rw [he] at hn
      intro b hb
      rcases List.mem_cons.mp hb with rfl | hb
      · exact hp
      · exact forIn_none_all P f hf L acc' hn b hb
    · rw [he] at hn
      simp at hn

/-- A loop whose only early stop is with the result `v` ends with no result or with `v`. -/
theorem forIn_some_val {α R A : Type} (v : R) (f : α → Option R × A → Id (ForInStep (Option R × A)))
    (hf : ∀ a acc, (∃ acc', f a (none, acc) = .yield (none, acc')) ∨ ∃ acc', f a (none, acc) = .done (some v, acc')) :
    ∀ (L : List α) (acc : A) (r : R), (forIn L ((none : Option R), acc) f).1 = some r → r = v
  | [], _, _, h => by simp at h
  | a :: L, acc, r, hn => by
    rw [List.forIn_cons] at hn
    rcases hf a acc with ⟨acc', he⟩ | ⟨acc', he⟩
    · rw [he] at hn
      exact forIn_some_val v f hf L acc' r hn
    · rw [he] at hn
      exact (Option.some.inj hn).symm

/-- Where the join of `t` is ready, each task it joins passed. -/
theorem joinIds_passed (tasks : List Task) (t : Task) (hr : (joinInputs tasks t).2 = true) :
    ∀ id ∈ joinIds tasks t, stepsPassed (Workflow.taskOf tasks id).1 = true := by
  unfold joinInputs at hr
  simp only [Id.run_bind] at hr
  revert hr
  generalize joinIds tasks t = L
  intro hr
  split at hr
  · rename_i r heq
    have hv := forIn_some_val ([], false) _ (fun a acc => by
      dsimp only
      split
      · exact Or.inr ⟨_, rfl⟩
      · split <;> exact Or.inl ⟨_, rfl⟩) L [] r heq
    rw [hv] at hr
    exact absurd hr (by decide)
  · rename_i heq
    refine forIn_none_all (fun id => stepsPassed (Workflow.taskOf tasks id).1 = true) _ (fun a acc => ?_) L [] heq
    dsimp only
    split
    · exact Or.inr ⟨_, _, rfl⟩
    · rename_i hc
      refine Or.inl ⟨?_, ?_⟩
      · simp only [Bool.or_eq_true, Bool.not_eq_true', not_or] at hc
        simpa using hc.1.2
      · split <;> exact ⟨_, rfl⟩

/-- Where the join of `t` is ready, each need and implementation input of it passed: one the join reads by
`joinIds_passed`, and a carried need it skips because the carried case reads only a passed need. -/
theorem joinInputs_passed (tasks : List Task) (t : Task) (hr : (joinInputs tasks t).2 = true) :
    ∀ id ∈ t.needs ++ implementationInputs tasks t, stepsPassed (Workflow.taskOf tasks id).1 = true := by
  intro id hid
  by_cases hc : carriedUnmerged (Workflow.taskOf tasks id).1 = true
  · exact carriedUnmerged_passed hc
  · exact joinIds_passed tasks t hr id (List.mem_filter.mpr ⟨hid, by simpa using hc⟩)

/-! ## What `taskAttested` false names -/

/-- The inner loop of `attestedPass`: the ids `l` added to the required ones. -/
def addInputs (l : List String) (init : List String × Bool) : List String × Bool :=
  Id.run (forIn l init fun id (r : List String × Bool) =>
    if (!r.fst.contains id) = true then pure (ForInStep.yield (r.fst ++ [id], true))
    else pure (ForInStep.yield (r.fst, r.snd)))

/-- One step of `attestedPass`'s loop over the attesters. -/
def passBody (s : State) (attester : Task) (r : Option (Option (List String × Bool)) × List String × Bool) :
    Id (ForInStep (Option (Option (List String × Bool)) × List String × Bool)) :=
  if (!attester.line.any fun step => step.attests) = true then
    pure (ForInStep.yield (none, r.snd.fst, r.snd.snd))
  else if (!(attesterInputs s attester).any fun id => r.snd.fst.contains id) = true then
    pure (ForInStep.yield (none, r.snd.fst, r.snd.snd))
  else if (!attesterCovered s attester) = true then
    pure (ForInStep.done (some none, r.snd.fst, r.snd.snd))
  else
    let q := addInputs (attesterInputs s attester) (r.snd.fst, r.snd.snd)
    pure (ForInStep.yield (none, q.fst, q.snd))

theorem attestedPass_eq (s : State) (required : List String) :
    attestedPass s required =
      match (Id.run (forIn s.tasks ((none : Option (Option (List String × Bool))), required, false)
          (passBody s))).fst with
      | some r => r
      | none => some ((Id.run (forIn s.tasks ((none : Option (Option (List String × Bool))), required, false)
          (passBody s))).snd.fst, (Id.run (forIn s.tasks ((none : Option (Option (List String × Bool))), required, false)
          (passBody s))).snd.snd) := by
  unfold attestedPass
  simp only [Id.run]
  have hb : (fun attester (__s : Option (Option (List String × Bool)) × List String × Bool) =>
      if (!attester.line.any fun step => step.attests) = true then
        (pure (ForInStep.yield (none, __s.snd.fst, __s.snd.snd)) : Id _)
      else if (!implements attester) = true then
        if (!(implementationInputs s.tasks attester).any fun id => __s.snd.fst.contains id) = true then
          pure (ForInStep.yield (none, __s.snd.fst, __s.snd.snd))
        else if (!attesterCovered s attester) = true then pure (ForInStep.done (some none, __s.snd.fst, __s.snd.snd))
        else do
          let __s ← forIn (implementationInputs s.tasks attester) (__s.snd.fst, __s.snd.snd) fun id __s =>
            if (!__s.fst.contains id) = true then pure (ForInStep.yield (__s.fst ++ [id], true))
            else pure (ForInStep.yield (__s.fst, __s.snd))
          pure (ForInStep.yield (none, __s.fst, __s.snd))
      else if (![attester.id].any fun id => __s.snd.fst.contains id) = true then
        pure (ForInStep.yield (none, __s.snd.fst, __s.snd.snd))
      else if (!attesterCovered s attester) = true then pure (ForInStep.done (some none, __s.snd.fst, __s.snd.snd))
      else do
        let __s ← forIn [attester.id] (__s.snd.fst, __s.snd.snd) fun id __s =>
          if (!__s.fst.contains id) = true then pure (ForInStep.yield (__s.fst ++ [id], true))
          else pure (ForInStep.yield (__s.fst, __s.snd))
        pure (ForInStep.yield (none, __s.fst, __s.snd))) = passBody s := by
    funext attester r
    unfold passBody attesterInputs addInputs
    by_cases hi : implements attester = true <;> simp [hi] <;> rfl
  rw [hb]
  generalize forIn s.tasks ((none : Option (Option (List String × Bool))), required, false) (passBody s) = st
  rcases st with ⟨_ | _, _, _⟩ <;> rfl

theorem addInputs_reach (s : State) (a : String) {v : Task} (hv : v ∈ s.tasks)
    (hatt : v.line.any (fun step => step.attests) = true) (hcov : attesterCovered s v = true) {y : String}
    (hy : AttestReach s a y) (hyi : y ∈ attesterInputs s v) :
    ∀ (l : List String), (∀ x ∈ l, x ∈ attesterInputs s v) → ∀ (init : List String × Bool),
      (∀ x ∈ init.1, AttestReach s a x) → ∀ x ∈ (addInputs l init).1, AttestReach s a x := by
  intro l
  induction l with
  | nil => intro _ init hi; exact hi
  | cons z zs ih =>
    intro hl init hi
    unfold addInputs at ih ⊢
    rw [List.forIn_cons]
    have hz : AttestReach s a z := AttestReach.via hv hatt hcov hy hyi (hl z List.mem_cons_self)
    split
    · refine ih (fun x hx => hl x (List.mem_cons_of_mem _ hx)) _ fun x hx => ?_
      rcases List.mem_append.mp hx with hx | hx
      · exact hi x hx
      · rw [List.mem_singleton.mp hx]; exact hz
    · exact ih (fun x hx => hl x (List.mem_cons_of_mem _ hx)) _ hi

/-- One pass of `growAttested` keeps every id it requires reached by the attestation of `a`, and where it answers
`none`, an attester that reads a reached id is not covered. -/
theorem attestedPass_reach (s : State) (a : String) (required : List String)
    (hr : ∀ x ∈ required, AttestReach s a x) :
    (attestedPass s required = none → ∃ u ∈ s.tasks, u.line.any (fun step => step.attests) = true ∧
        ∃ x, AttestReach s a x ∧ x ∈ attesterInputs s u ∧ attesterCovered s u = false) ∧
      ∀ r g, attestedPass s required = some (r, g) → ∀ x ∈ r, AttestReach s a x := by
  let W : Prop := ∃ u ∈ s.tasks, u.line.any (fun step => step.attests) = true ∧
    ∃ x, AttestReach s a x ∧ x ∈ attesterInputs s u ∧ attesterCovered s u = false
  let I : Option (Option (List String × Bool)) × List String × Bool → Prop := fun st =>
    (∀ x ∈ st.2.1, AttestReach s a x) ∧ (st.1 = none ∨ st.1 = some none ∧ W)
  have hI : I (Id.run (forIn s.tasks ((none : Option (Option (List String × Bool))), required, false)
      (passBody s))) := by
    refine Workflow.forIn_inv I ⟨hr, Or.inl rfl⟩ fun v hv st hst => ?_
    unfold passBody
    split
    · exact ⟨hst.1, Or.inl rfl⟩
    · rename_i hatt
      have hatt' : v.line.any (fun step => step.attests) = true := by simpa using hatt
      split
      · exact ⟨hst.1, Or.inl rfl⟩
      · rename_i hany
        have hany' : (attesterInputs s v).any (fun id => st.2.1.contains id) = true := by simpa using hany
        obtain ⟨y, hyi, hyc⟩ := List.any_eq_true.mp hany'
        have hy : AttestReach s a y := hst.1 y (by simpa using hyc)
        split
        · rename_i hcov
          have hcov' : attesterCovered s v = false := by simpa using hcov
          exact ⟨hst.1, Or.inr ⟨rfl, v, hv, hatt', y, hy, hyi, hcov'⟩⟩
        · rename_i hcov
          have hcov' : attesterCovered s v = true := by simpa using hcov
          exact ⟨addInputs_reach s a hv hatt' hcov' hy hyi _ (fun _ h => h) _ hst.1, Or.inl rfl⟩
  rw [attestedPass_eq]
  generalize Id.run (forIn s.tasks ((none : Option (Option (List String × Bool))), required, false)
    (passBody s)) = st at hI ⊢
  obtain ⟨h1, h2 | ⟨h2, hw⟩⟩ := hI
  · rw [h2]
    refine ⟨fun h => absurd h (by simp), fun r g h => ?_⟩
    simp only [Option.some.injEq, Prod.mk.injEq] at h
    rw [← h.1]
    exact h1
  · rw [h2]
    exact ⟨fun _ => hw, fun r g h => absurd h (by simp)⟩

/-- **What `taskAttested` false names**: an attester that reads an id the attestation of `a` reaches, and does not
cover its inputs. -/
theorem uncovered_of_taskAttested {s : State} {a : String} (h : taskAttested s a = false) :
    ∃ u ∈ s.tasks, u.line.any (fun step => step.attests) = true ∧
      ∃ x, AttestReach s a x ∧ x ∈ attesterInputs s u ∧ attesterCovered s u = false := by
  unfold taskAttested at h
  have key : ∀ (fuel : Nat) (required : List String), (∀ x ∈ required, AttestReach s a x) →
      growAttested s fuel required = false →
      ∃ u ∈ s.tasks, u.line.any (fun step => step.attests) = true ∧
        ∃ x, AttestReach s a x ∧ x ∈ attesterInputs s u ∧ attesterCovered s u = false := by
    intro fuel
    induction fuel with
    | zero => intro _ _ h; exact absurd h (by simp [growAttested])
    | succ n ih =>
      intro required hr hg
      obtain ⟨hnone, hsome⟩ := attestedPass_reach s a required hr
      unfold growAttested at hg
      revert hnone hsome hg
      cases attestedPass s required with
      | none => intro hnone _ _; exact hnone rfl
      | some p =>
        obtain ⟨r, g⟩ := p
        intro _ hsome hg
        cases g
        · exact absurd hg (by simp)
        · exact ih r (hsome r true rfl) (by simpa using hg)
  exact key _ [a] (fun x hx => by rw [List.mem_singleton.mp hx]; exact AttestReach.self) h

/-- info: 'Workflow.Progress.Close.uncovered_of_taskAttested' depends on axioms: [propext, Classical.choice, Quot.sound] -/
#guard_msgs in #print axioms uncovered_of_taskAttested
/-- info: 'Workflow.Progress.Close.containsAttestationHeads_agree' depends on axioms: [propext, Classical.choice, Quot.sound] -/
#guard_msgs in #print axioms containsAttestationHeads_agree
/-- info: 'Workflow.Progress.Close.joinInputs_ready' depends on axioms: [propext, Classical.choice, Quot.sound] -/
#guard_msgs in #print axioms joinInputs_ready

end Close
end Progress
end Workflow

