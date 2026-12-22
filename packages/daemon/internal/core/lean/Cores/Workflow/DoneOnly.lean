import Cores.Workflow.C5Starts
import Cores.Workflow.SettleAttest

/-!
# A task is made done only through the settle of the attestations

LEGION's decision of 2026-12-16 16:46Z (INFRA-3570): a failure of an attester revokes each failed input, which goes
back to its last implementation step, and "it becomes done again only as any task does, through `finishAttested`".
This module holds what the statement over every step reads, and the gate's half of its proof: the gate of the settle
(`AttestationComplete`, whose `taskAttested` the copy's `finishPass` reads) gives a pass from every attester that reads
the task (`attested_of_taskAttested`). The pass names the task's passed head unless it is an existing pull request's own
pass whose source carries to the current head (`attestationSourceCurrent`); it names a nonempty read head in both cases.
This is guarantee 7a(1) of INFRA-3570's plan and CHECK's assumption DK-6. Work that is an existing
pull request (`Task.pullRequestWork`) is finished by its own attesting steps alone, or on main (`OwnDone`,
`SettleAttest.FinishCovered`), and the gate's answer for any task is `GateDone`. What an attester reads depends only on
the tasks' ids, needs, lines and whether their work is an existing pull request (`shape`), the plan's attests, and the
evidence (`attested_congr`). The walk over every function of the copy is `DoneOnlyWalk.lean`.
-/

namespace Workflow

namespace DoneOnly

open SettleFrame (ofNat_succ' ne_of_eq_some_true ne_of_eq_none)

/-- The fields of a task that say what it attests and what attests it: its id, needs and line, and whether its work is
an existing pull request (`Task.pullRequestWork`, which `ownsWork` reads, `Attest.lean`). -/
def shape (t : Task) : String × List String × List LineStep × Bool := (t.id, t.needs, t.line, t.pullRequestWork)

/-- Every attester of `s` that reads `id` at a checked place holds a pass there with `id`'s exact
passed head and a nonempty read head. This is the exact-head condition, without the exception for
an existing pull request's own pass. -/
def AttestedByAll (s : State) (id : String) : Prop :=
  ∀ X ∈ s.tasks, ∀ k < X.line.length, isStepPlace X (Int64.ofNat (k + 1)) = true →
    id ∈ attestedInputs s X (Int64.ofNat (k + 1)) →
    ∃ e ∈ s.evidence, e.task = id ∧ e.attester = X.id ∧ e.position = Int64.ofNat (k + 1) ∧ e.verdict = VerdictPass ∧
      e.sourceHead = (taskOf s.tasks id).1.passedHead ∧ e.readHead ≠ ""

/-- `AttestedByAll` with the head the passes are at given: every attester of `s` that reads `id` holds a pass for it at
`head`, read at a head of its own. The walk (`DoneOnlyWalk.lean`) carries it with the head of the task it writes. -/
def AttestedAtHead (s : State) (id head : String) : Prop :=
  ∀ X ∈ s.tasks, ∀ k < X.line.length, isStepPlace X (Int64.ofNat (k + 1)) = true →
    id ∈ attestedInputs s X (Int64.ofNat (k + 1)) →
    ∃ e ∈ s.evidence, e.task = id ∧ e.attester = X.id ∧ e.position = Int64.ofNat (k + 1) ∧ e.verdict = VerdictPass ∧
      e.sourceHead = head ∧ e.readHead ≠ ""

/-- Each attester of an existing pull request holds its own pass at the current head, or at a
source whose persisted forward observation carries it to that head. -/
def OwnAttestedAtHead (s : State) (T : Task) : Prop :=
  ∀ k < T.line.length, isStepPlace T (Int64.ofNat (k + 1)) = true → T.id ∈ attestedInputs s T (Int64.ofNat (k + 1)) →
    ∃ e ∈ s.evidence, e.task = T.id ∧ e.attester = T.id ∧ e.position = Int64.ofNat (k + 1) ∧ e.verdict = VerdictPass ∧
      e.sourceHead ≠ "" ∧ carriedTo (forwardFor T e.sourceHead) e.sourceHead = true ∧ e.readHead ≠ ""

instance (s : State) (T : Task) : Decidable (OwnAttestedAtHead s T) := by
  unfold OwnAttestedAtHead; infer_instance

/-- How the gate of the settle finishes work that is an existing pull request (`SettleAttest.FinishCovered`,
`workflow/attest.go:1218-1227`): its work is on main, or its pull request's head is nonempty and is its passed head
(`SettleAttest.PullRequestHeadCurrent`) and each of its own attesting steps holds a current pass at that head
(`OwnAttestedAtHead`). The gate reads no other attester of such a task. -/
def OwnDone (s : State) (T : Task) : Prop :=
  onMain T = true ∨ SettleAttest.PullRequestHeadCurrent T ∧ OwnAttestedAtHead s T

instance (s : State) (T : Task) : Decidable (OwnDone s T) := by unfold OwnDone; infer_instance

/-- What the gate of the settle gives a task it makes done: for ordinary work, a pass from every attester that reads
it, at its passed head (`AttestedAtHead`); for work that is an existing pull request, `OwnDone`. -/
def GateDone (s : State) (T : Task) : Prop :=
  if T.pullRequestWork then OwnDone s T else AttestedAtHead s T.id T.passedHead

/-- The fields of a task beyond its shape that `GateDone` reads: its passed head, its pull request's head and state,
and the two facts `onMain` reads, plus the exact-pair history for an own pass. -/
def headView (t : Task) : String × String × String × Bool × Bool × Forward × List Forward :=
  (t.passedHead, t.pullHead, t.pullState, t.pullMergedIntoIssueBase, t.passedHeadOnMain, t.forward, t.forwardHistory)

theorem attestedByAll_iff {s : State} {id : String} :
    AttestedByAll s id ↔ AttestedAtHead s id (taskOf s.tasks id).1.passedHead := Iff.rfl

/-- With distinct ids, the task of the id of the task at `i` is that task. -/
theorem taskOf_at {l : List Task} (hN : (l.map (·.id)).Nodup) {i : Nat} (hi : i < l.length) :
    (taskOf l (l.getD i default).id).1 = l.getD i default := by
  unfold taskOf
  rw [C5Frames.taskIndex_nodup hN hi]
  rfl

/-- With distinct ids, a task of the list read back at its own id's index. -/
theorem getD_taskIndex_of_mem {l : List Task} (hN : (l.map (·.id)).Nodup) {t : Task} (ht : t ∈ l) :
    l.getD (taskIndex l t.id).1 default = t := by
  obtain ⟨j, hj, rfl⟩ := List.getElem_of_mem ht
  have e : l.getD j default = l[j] := by rw [List.getD_eq_getElem?_getD, List.getElem?_eq_getElem hj, Option.getD_some]
  have hi := Rows.taskIndex_nodup hN hj
  rw [e] at hi
  rw [hi, e]

/-! ## What an attester reads depends on the shapes alone -/

theorem shape_eq {u v : Task} (h : shape u = shape v) : u.id = v.id ∧ u.needs = v.needs ∧ u.line = v.line := by
  simp only [shape, Prod.mk.injEq] at h
  exact ⟨h.1, h.2.1, h.2.2.1⟩

theorem shape_flag {u v : Task} (h : shape u = shape v) : u.pullRequestWork = v.pullRequestWork :=
  congrArg (fun r : String × List String × List LineStep × Bool => r.2.2.2) h

theorem ids_of_shape {a b : List Task} (h : a.map shape = b.map shape) : a.map (·.id) = b.map (·.id) := by
  have := congrArg (List.map Prod.fst) h
  simpa [List.map_map, Function.comp_def, shape] using this

theorem length_of_shape {a b : List Task} (h : a.map shape = b.map shape) : a.length = b.length := by
  simpa using congrArg List.length h

theorem getD_shape {a b : List Task} (h : a.map shape = b.map shape) (i : Nat) :
    shape (a.getD i default) = shape (b.getD i default) := by
  have h' := congrArg (fun l => l[i]?) h
  simp only [List.getElem?_map] at h'
  simp only [List.getD_eq_getElem?_getD]
  rcases ha : a[i]? with _ | x <;> rcases hb : b[i]? with _ | y <;> simp_all

theorem taskOf_shape {a b : List Task} (h : a.map shape = b.map shape) (id : String) :
    (taskOf a id).2 = (taskOf b id).2 ∧ shape (taskOf a id).1 = shape (taskOf b id).1 := by
  unfold taskOf
  rw [SettleAttest.taskIndex_ids (ids_of_shape h) id]
  generalize taskIndex b id = p
  obtain ⟨i, ok⟩ := p
  cases ok
  · exact ⟨rfl, rfl⟩
  · exact ⟨rfl, getD_shape h i⟩

theorem implements_shape {u v : Task} (h : shape u = shape v) : implements u = implements v := by
  unfold implements; rw [(shape_eq h).2.2]

theorem ownsWork_shape {u v : Task} (h : shape u = shape v) : ownsWork u = ownsWork v := by
  unfold ownsWork; rw [implements_shape h, shape_flag h]

theorem visitInputs_shape {a b : List Task} (h : a.map shape = b.map shape) :
    ∀ (fuel : Nat) (id : String) (acc : List String × List String),
      visitInputs a fuel id acc = visitInputs b fuel id acc
  | 0, _, _ => rfl
  | fuel + 1, id, (seen, found) => by
    have ih := visitInputs_shape h fuel
    obtain ⟨hok, hv⟩ := taskOf_shape h id
    simp only [visitInputs]
    generalize taskOf a id = p at hok hv
    generalize taskOf b id = q at hok hv
    obtain ⟨u, ok⟩ := p
    obtain ⟨v, ok'⟩ := q
    dsimp only at hok hv ⊢
    subst hok
    have hown := ownsWork_shape hv
    have hn := (shape_eq hv).2.1
    have hfun : (fun acc need => visitInputs a fuel need acc) = (fun acc need => visitInputs b fuel need acc) := by
      funext acc need; exact ih need acc
    simp only [hown, hn, hfun]

theorem implementationInputs_shape {a b : List Task} (h : a.map shape = b.map shape) {t u : Task}
    (htu : shape t = shape u) : implementationInputs a t = implementationInputs b u := by
  have hneeds : a.map (fun u => u.needs.length) = b.map (fun u => u.needs.length) := by
    have := congrArg (List.map (fun v : String × List String × List LineStep × Bool => v.2.1.length)) h
    simpa [List.map_map, Function.comp_def, shape] using this
  have hn := (shape_eq htu).2.1
  have hfuel : needsFuel a t = needsFuel b u := by unfold needsFuel; rw [hneeds, hn]
  unfold implementationInputs
  simp only [hfuel, visitInputs_shape h, hn]
  congr 1
  congr 1
  funext s
  congr 1
  exact SettleAttest.forIn_congr_ids (ids_of_shape h) _ _ fun u v r huv => by simp only [huv]

theorem stepAt_shape {u v : Task} (h : shape u = shape v) (p : Int64) : stepAt u p = stepAt v p := by
  unfold stepAt; rw [(shape_eq h).2.2]

theorem isStepPlace_shape {u v : Task} (h : shape u = shape v) (p : Int64) : isStepPlace u p = isStepPlace v p := by
  unfold isStepPlace; rw [stepAt_shape h]

theorem lastImplementation_shape {u v : Task} (h : shape u = shape v) : lastImplementation u = lastImplementation v := by
  unfold lastImplementation; rw [(shape_eq h).2.2]

theorem attestedInputs_shape {s s' : State} (ha : s.attests = s'.attests) (h : s.tasks.map shape = s'.tasks.map shape)
    {t u : Task} (htu : shape t = shape u) (p : Int64) : attestedInputs s t p = attestedInputs s' u p := by
  simp only [attestedInputs_eq]
  rw [ha, stepAt_shape htu, ownsWork_shape htu, shape_flag htu, lastImplementation_shape htu, (shape_eq htu).1,
    implementationInputs_shape h htu]

/-- What every attester reads, and the passes it holds at a head, are the same in two states of the same attests,
shapes and evidence. -/
theorem attested_congr {s s' : State} (ha : s.attests = s'.attests) (h : s.tasks.map shape = s'.tasks.map shape)
    (he : s.evidence = s'.evidence) {id head : String} (hA : AttestedAtHead s id head) : AttestedAtHead s' id head := by
  intro X' hX' k hk hp hin
  obtain ⟨j, hj, hjX⟩ := List.getElem_of_mem hX'
  have hlen := length_of_shape h
  have hj' : j < s.tasks.length := by omega
  have hsh : shape s.tasks[j] = shape X' := by
    have := getD_shape h j
    simp only [List.getD_eq_getElem?_getD, List.getElem?_eq_getElem hj', List.getElem?_eq_getElem hj,
      Option.getD_some] at this
    rw [this, hjX]
  have hline := (shape_eq hsh).2.2
  obtain ⟨e, he', h1, h2, h3, h4⟩ := hA s.tasks[j] (List.getElem_mem hj') k (by rw [hline]; exact hk)
    (by rw [isStepPlace_shape hsh]; exact hp) (by rw [attestedInputs_shape ha h hsh]; exact hin)
  exact ⟨e, he ▸ he', h1, h2.trans (shape_eq hsh).1, h3, h4⟩

/-- A carried own pass reads the input's head and matching history entry. -/
theorem carried_headView {u v : Task} (h : headView u = headView v) (source : String) :
    carriedTo (forwardFor u source) source = carriedTo (forwardFor v source) source := by
  simp only [headView, Prod.mk.injEq] at h
  have hh := h.2.1
  have hf := h.2.2.2.2.2.1
  have hl := h.2.2.2.2.2.2
  unfold forwardFor
  rw [hh, hf, hl]
  by_cases hlookup : (source != "" && (v.forward.«from» != source || v.forward.to != v.pullHead)) = true
  · simp only [hlookup, ↓reduceIte]
    generalize v.forwardHistory.find? (fun f => f.«from» == source && f.to == v.pullHead) = prior
    cases prior <;> simp only [carriedTo, hh, hf]
  · simp only [hlookup, ↓reduceIte, carriedTo, hh, hf]

/-- An own pass is preserved when the attests flag, task views and evidence agree. -/
theorem ownAttested_congr {s s' : State} (ha : s.attests = s'.attests) (h : s.tasks.map shape = s'.tasks.map shape)
    (he : s.evidence = s'.evidence) {T T' : Task} (hsh : shape T = shape T') (hv : headView T = headView T')
    (hA : OwnAttestedAtHead s T) : OwnAttestedAtHead s' T' := by
  intro k hk hp hin
  obtain ⟨hid, -, hline⟩ := shape_eq hsh
  obtain ⟨e, he', h1, h2, h3, h4, h5, hc, h6⟩ := hA k (by rw [hline]; exact hk) (by rw [isStepPlace_shape hsh]; exact hp)
    (by rw [attestedInputs_shape ha h hsh, hid]; exact hin)
  exact ⟨e, he ▸ he', h1.trans hid, h2.trans hid, h3, h4, h5, (carried_headView hv _).symm.trans hc, h6⟩

theorem onMain_headView {u v : Task} (h : headView u = headView v) : onMain u = onMain v := by
  simp only [headView, Prod.mk.injEq] at h
  unfold onMain onMainByOwnPullRequest
  rw [h.2.2.1, h.2.2.2.1, h.2.2.2.2.1]

theorem prHead_headView {u v : Task} (h : headView u = headView v) :
    SettleAttest.PullRequestHeadCurrent u ↔ SettleAttest.PullRequestHeadCurrent v := by
  simp only [headView, Prod.mk.injEq] at h
  unfold SettleAttest.PullRequestHeadCurrent
  rw [h.1, h.2.1]

/-- What the gate gives a task it makes done is the same in two states of the same attests, shapes and evidence, and
for a task of the same shape and head fields. -/
theorem gateDone_congr {s s' : State} {T T' : Task} (ha : s.attests = s'.attests)
    (h : s.tasks.map shape = s'.tasks.map shape) (he : s.evidence = s'.evidence) (hG : GateDone s T)
    (hsh : shape T = shape T') (hv : headView T = headView T') : GateDone s' T' := by
  have hph : T.passedHead = T'.passedHead := by
    simp only [headView, Prod.mk.injEq] at hv
    exact hv.1
  unfold GateDone at hG ⊢
  rw [← shape_flag hsh]
  by_cases hf : T.pullRequestWork = true
  · rw [if_pos hf] at hG ⊢
    unfold OwnDone at hG ⊢
    rcases hG with h1 | ⟨h1, h2⟩
    · exact Or.inl (by rw [← onMain_headView hv]; exact h1)
    · refine Or.inr ⟨(prHead_headView hv).1 h1, ?_⟩
      exact ownAttested_congr ha h he hsh hv h2
  · rw [if_neg hf] at hG ⊢
    rw [← (shape_eq hsh).1, ← hph]
    exact attested_congr ha h he hG

/-! ## The gate gives a pass from every attester -/

theorem evidenceOf_found {ev : List Attestation} {a b : String} {p : Int64} (h : (evidenceOf ev a b p).2 = true) :
    (evidenceOf ev a b p).1 ∈ ev ∧ (evidenceOf ev a b p).1.task = a ∧ (evidenceOf ev a b p).1.attester = b ∧
      (evidenceOf ev a b p).1.position = p := by
  unfold evidenceOf at h ⊢
  simp only [Id.run] at h ⊢
  induction ev with
  | nil => simp at h
  | cons x xs ih =>
    simp only [List.forIn_cons] at h ⊢
    by_cases hx : (x.task == a && x.attester == b && x.position == p) = true
    · simp only [hx, ↓reduceIte] at h ⊢
      simp only [Bool.and_eq_true, beq_iff_eq] at hx
      exact ⟨List.mem_cons_self, hx.1.1, hx.1.2, hx.2⟩
    · simp only [hx, Bool.false_eq_true, ↓reduceIte] at h ⊢
      obtain ⟨h1, h2, h3, h4⟩ := ih h
      exact ⟨List.mem_cons_of_mem _ h1, h2, h3, h4⟩

/-- What `attesterCovered`'s inner loop refuses an input for. -/
def coverBad (s : State) (X : Task) (p : Int64) (id : String) : Bool :=
  !attestationCurrent s (taskOf s.tasks id).1 X.id p

/-- With a task of id `id`, the task `taskOf` reads has that id. -/
theorem taskOf_id {l : List Task} {id : String} (h : (taskOf l id).2 = true) : (taskOf l id).1.id = id := by
  have hf := @C5Frames.taskIndex_found l id
  unfold taskOf at h ⊢
  generalize taskIndex l id = p at h hf ⊢
  obtain ⟨i, ok⟩ := p
  cases ok
  · simp at h
  · exact (hf rfl).2.2

/-- Without a task of id `id`, `taskOf` reads the default task. -/
theorem taskOf_none {l : List Task} {id : String} (h : (taskOf l id).2 = false) : (taskOf l id).1 = default := by
  unfold taskOf at h ⊢
  generalize taskIndex l id = p at h ⊢
  obtain ⟨i, ok⟩ := p
  cases ok
  · rfl
  · simp at h

/-- The refusal is the negation of the same attestation check the gate uses. -/
theorem coverBad_current (s : State) (X : Task) (p : Int64) (id : String) :
    coverBad s X p id = !attestationCurrent s (taskOf s.tasks id).1 X.id p := rfl

private theorem currentEvidence_fields {s : State} {u : Task} {attester : String} {p : Int64}
    (h : attestationCurrent s u attester p = true) :
    u.passedHead ≠ "" ∧
      ∃ e ∈ s.evidence, e.task = u.id ∧ e.attester = attester ∧ e.position = p ∧ e.verdict = VerdictPass ∧
        e.sourceHead ≠ "" ∧ e.readHead ≠ "" ∧ attestationSourceCurrent u attester e.sourceHead = true := by
  unfold attestationCurrent at h
  generalize he : evidenceOf s.evidence u.id attester p = r at h
  obtain ⟨a, found⟩ := r
  dsimp only at h
  split at h
  · cases h
  · rename_i hn
    have hgood := Bool.of_not_eq_true hn
    simp only [Bool.or_eq_false_iff, Bool.not_eq_false', beq_eq_false_iff_ne] at hgood
    have hvalid := hgood.2
    simp only [validPassedAttestation, Bool.and_eq_true, bne_iff_ne, beq_iff_eq] at hvalid
    have hfound : (evidenceOf s.evidence u.id attester p).2 = true := by
      rw [he]
      exact hgood.1.1.1
    have hrow := evidenceOf_found hfound
    rw [he] at hrow
    obtain ⟨hemem, htask, hattester, hpos⟩ := hrow
    exact ⟨hgood.1.1.2, a, hemem, htask, hattester, hpos, hvalid.1.2, hvalid.1.1, hvalid.2, h⟩

/-- At each checked step, the gate refuses none of the inputs it attests. -/
theorem attesterCovered_spec {s : State} {X : Task} (h : attesterCovered s X = true) :
    ∀ k < X.line.length, isStepPlace X (Int64.ofNat (k + 1)) = true →
      ∀ id ∈ attestedInputs s X (Int64.ofNat (k + 1)), coverBad s X (Int64.ofNat (k + 1)) id = false := by
  intro k hk hp id hid
  rw [coverBad_current, SettleFrame.attesterCovered_current_at h k hk hp id hid]
  rfl

/-- A loop of an `Option (Option γ)` early answer that never answers `some none` ran every pass, each keeping `P`. -/
theorem forIn_early_ne_none {α β γ : Type} [Inhabited α] {l : List α} {init : Option (Option γ) × β}
    {f : α → Option (Option γ) × β → Id (ForInStep (Option (Option γ) × β))}
    (P : Nat → Option (Option γ) × β → Prop)
    (hne : (Id.run (forIn l init f)).1 ≠ some none) (h0 : P 0 init)
    (hs : ∀ n, n < l.length → ∀ b, P n b →
      (∃ b', f (l.getD n default) b = pure (ForInStep.yield b') ∧ P (n + 1) b') ∨
      (∃ b', f (l.getD n default) b = pure (ForInStep.done b') ∧ b'.1 = some none)) :
    P l.length (Id.run (forIn l init f)) := by
  rcases forIn_pos_early l init f P (fun b => b.1 = some none) h0 hs with hq | hp
  · exact absurd hq hne
  · exact hp

theorem ne_some_none_of_some_some {γ : Type} {o : Option (Option γ)} {x : γ} (h : o = some (some x)) :
    o ≠ some none := by
  rw [h]; intro h'; cases h'

theorem ne_some_none_of_none {γ : Type} {o : Option (Option γ)} (h : o = none) : o ≠ some none := by
  rw [h]; intro h'; cases h'

/-- The inner loop of `attestedPass`: each id of `L` not yet required is added. -/
def growReq (L req : List String) (g : Bool) : List String × Bool :=
  Id.run (forIn L (req, g) fun id (__s : List String × Bool) =>
    if (!__s.fst.contains id) = true then (pure (ForInStep.yield (__s.fst ++ [id], true)) : Id _)
    else pure (ForInStep.yield (__s.fst, __s.snd)))

theorem growReq_keeps (L req : List String) (g : Bool) : ∀ y ∈ req, y ∈ (growReq L req g).1 := by
  intro y hy
  unfold growReq
  refine forIn_inv (fun c : List String × Bool => y ∈ c.1) hy ?_
  intro a _ b hb
  split
  · exact List.mem_append_left _ hb
  · exact hb

/-- The ids an attester's steps read, as `attestedPass` reads them: itself where it owns work (it implements, or its
work is an existing pull request, `ownsWork`), else its implementation inputs. -/
def readsOf (s : State) (X : Task) : List String :=
  if ownsWork X then [X.id] else implementationInputs s.tasks X

theorem any_contains_mono {l r1 r2 : List String} (h : l.any (fun id => r1.contains id) = true)
    (hs : ∀ y ∈ r1, y ∈ r2) : l.any (fun id => r2.contains id) = true := by
  simp only [List.any_eq_true, List.contains_iff_mem] at h ⊢
  obtain ⟨y, hy, hr⟩ := h
  exact ⟨y, hy, hs y hr⟩

/-- What `attestedPass` answers where it answers: every attester that reads an id required at its start is
covered. -/
theorem attestedPass_covered {s : State} {required : List String} {x : List String × Bool}
    (h : attestedPass s required = some x) :
    ∀ X ∈ s.tasks, X.line.any (fun step => step.attests) = true →
      (readsOf s X).any (fun id => required.contains id) = true → attesterCovered s X = true := by
  unfold attestedPass at h
  simp only [Id.run_bind] at h
  let P : Nat → Option (Option (List String × Bool)) × List String × Bool → Prop := fun n b =>
    b.1 = none ∧ (∀ y ∈ required, y ∈ b.2.1) ∧ ∀ j < n,
      (s.tasks.getD j default).line.any (fun step => step.attests) = true →
      (readsOf s (s.tasks.getD j default)).any (fun id => required.contains id) = true →
      attesterCovered s (s.tasks.getD j default) = true
  have hfin : ∀ b : Option (Option (List String × Bool)) × List String × Bool, P s.tasks.length b →
      ∀ X ∈ s.tasks, X.line.any (fun step => step.attests) = true →
        (readsOf s X).any (fun id => required.contains id) = true → attesterCovered s X = true := by
    intro b hb X hX
    obtain ⟨j, hj, rfl⟩ := List.getElem_of_mem hX
    have := hb.2.2 j hj
    simpa [List.getD_eq_getElem?_getD, hj] using this
  split at h <;>
    first
    | (rename_i r heq
       have hr : r = some x := by simpa using h
       subst hr
       have hne := ne_some_none_of_some_some heq
       clear heq h
       revert hne)
    | (rename_i heq
       have hne := ne_some_none_of_none heq
       clear heq h
       revert hne)
  all_goals
    intro hne
    refine hfin _ (forIn_early_ne_none P hne ⟨rfl, fun y hy => hy, fun j hj => absurd hj (Nat.not_lt_zero _)⟩ ?_)
    intro n hn b hb
    obtain ⟨b1, req, grew⟩ := b
    obtain ⟨hb1, hsub, hgood⟩ := hb
    dsimp only at hb1 hsub
    subst hb1
    have hP : ∀ (req' : List String) (g : Bool), (∀ y ∈ required, y ∈ req') →
        ((s.tasks.getD n default).line.any (fun step => step.attests) = true →
          (readsOf s (s.tasks.getD n default)).any (fun id => required.contains id) = true →
          attesterCovered s (s.tasks.getD n default) = true) → P (n + 1) (none, req', g) := by
      intro req' g hs' hA'
      refine ⟨rfl, hs', fun j hj => ?_⟩
      rcases Nat.lt_succ_iff_lt_or_eq.mp hj with hj | rfl
      · exact hgood j hj
      · exact hA'
    dsimp only
    generalize s.tasks.getD n default = A at hP ⊢
    by_cases hat : (A.line.any fun step => step.attests) = true
    · by_cases himp : ownsWork A = true
      · by_cases hany : ([A.id].any fun id => req.contains id) = true
        · by_cases hcov : attesterCovered s A = true
          · refine Or.inl ⟨(none, (growReq [A.id] req grew).1, (growReq [A.id] req grew).2), ?_,
              hP _ _ (fun y hy => growReq_keeps _ _ _ y (hsub y hy)) (fun _ _ => hcov)⟩
            simp only [hat, himp, hany, hcov, Bool.not_true, Bool.false_eq_true, ↓reduceIte]
            rfl
          · simp only [Bool.not_eq_true] at hcov
            refine Or.inr ⟨(some none, req, grew), ?_, rfl⟩
            simp only [hat, himp, hany, hcov, Bool.not_true, Bool.not_false, Bool.false_eq_true, ↓reduceIte]
        · refine Or.inl ⟨(none, req, grew), ?_, hP _ _ hsub (fun _ hr => ?_)⟩
          · simp only [Bool.not_eq_true] at hany
            simp only [hat, himp, hany, Bool.not_true, Bool.not_false, Bool.false_eq_true, ↓reduceIte]
          · simp only [readsOf, himp, ↓reduceIte] at hr
            exact absurd (any_contains_mono hr hsub) hany
      · simp only [Bool.not_eq_true] at himp
        by_cases hany : ((implementationInputs s.tasks A).any fun id => req.contains id) = true
        · by_cases hcov : attesterCovered s A = true
          · refine Or.inl ⟨(none, (growReq (implementationInputs s.tasks A) req grew).1,
              (growReq (implementationInputs s.tasks A) req grew).2), ?_,
              hP _ _ (fun y hy => growReq_keeps _ _ _ y (hsub y hy)) (fun _ _ => hcov)⟩
            simp only [hat, himp, hany, hcov, Bool.not_true, Bool.not_false, Bool.false_eq_true, ↓reduceIte]
            rfl
          · simp only [Bool.not_eq_true] at hcov
            refine Or.inr ⟨(some none, req, grew), ?_, rfl⟩
            simp only [hat, himp, hany, hcov, Bool.not_true, Bool.not_false, Bool.false_eq_true, ↓reduceIte]
        · refine Or.inl ⟨(none, req, grew), ?_, hP _ _ hsub (fun _ hr => ?_)⟩
          · simp only [Bool.not_eq_true] at hany
            simp only [hat, himp, hany, Bool.not_true, Bool.not_false, Bool.false_eq_true, ↓reduceIte]
          · simp only [readsOf, himp, Bool.false_eq_true, ↓reduceIte] at hr
            exact absurd (any_contains_mono hr hsub) hany
    · refine Or.inl ⟨(none, req, grew), ?_, hP _ _ hsub (fun h' => absurd h' hat)⟩
      simp only [Bool.not_eq_true] at hat
      simp only [hat, Bool.not_false, ↓reduceIte]

/-- A step that attests: its line has an attesting step. -/
theorem stepAt_attests {X : Task} {p : Int64} (hok : (stepAt X p).2 = true) (ha : (stepAt X p).1.attests = true) :
    X.line.any (fun step => step.attests) = true := by
  unfold stepAt at hok ha
  split at hok
  · cases hok
  · rename_i hc
    simp only [hc, Bool.false_eq_true, ↓reduceIte] at ha
    rw [List.getD_eq_getElem?_getD] at ha
    rcases hx : X.line[(p - 1).toNatClampNeg]? with _ | y
    · rw [hx] at ha; cases ha
    · rw [hx] at ha
      exact List.any_eq_true.mpr ⟨y, List.mem_of_getElem? hx, ha⟩

/-- An id an attester's step reads: the attester has an attesting step, and the id is one `attestedPass` reads. -/
theorem attests_of_mem {s : State} {X : Task} {p : Int64} {id : String} (h : id ∈ attestedInputs s X p) :
    X.line.any (fun step => step.attests) = true ∧ id ∈ readsOf s X := by
  simp only [attestedInputs_eq] at h
  split at h
  · simp at h
  · generalize hst : stepAt X p = st at h
    obtain ⟨step, ok⟩ := st
    dsimp only at h
    split at h
    · simp at h
    · rename_i hc
      simp only [Bool.or_eq_true, Bool.not_eq_true', not_or, Bool.not_eq_false] at hc
      have hany := stepAt_attests (X := X) (p := p) (by rw [hst]; exact hc.1) (by rw [hst]; exact hc.2)
      refine ⟨hany, ?_⟩
      unfold readsOf
      split at h
      · rename_i himp
        split at h
        · simp at h
        · simpa [himp] using h
      · rename_i himp
        simpa [himp] using h

/-- The gate's source-head condition: ordinary and cross-task passes match `passedHead`; only
an existing pull request's own pass may carry from its original source. -/
def CurrentAttestedByAll (s : State) (id : String) : Prop :=
  ∀ X ∈ s.tasks, ∀ k < X.line.length, isStepPlace X (Int64.ofNat (k + 1)) = true →
    id ∈ attestedInputs s X (Int64.ofNat (k + 1)) →
    ∃ e ∈ s.evidence, e.task = id ∧ e.attester = X.id ∧ e.position = Int64.ofNat (k + 1) ∧ e.verdict = VerdictPass ∧
      attestationSourceCurrent (taskOf s.tasks id).1 X.id e.sourceHead = true ∧ e.readHead ≠ ""

theorem attested_of_taskAttested {s : State} {id : String} (h : taskAttested s id = true) : CurrentAttestedByAll s id := by
  unfold taskAttested at h
  simp only [growAttested] at h
  split at h
  · cases h
  · rename_i r g heq
    intro X hX k hk hp hin
    obtain ⟨hany, hr⟩ := attests_of_mem hin
    have hcov := attestedPass_covered heq X hX hany
      (List.any_eq_true.mpr ⟨id, hr, by simp⟩)
    have hc := SettleFrame.attesterCovered_current_at hcov k hk hp id hin
    obtain ⟨hhead, e, he, htask, hattester, hpos, hv, -, hread, hsrc⟩ := currentEvidence_fields hc
    have hhas : (taskOf s.tasks id).2 = true := by
      cases hf : (taskOf s.tasks id).2
      · rw [taskOf_none hf] at hhead
        exact (hhead rfl).elim
      · rfl
    exact ⟨e, he, htask.trans (taskOf_id hhas), hattester, hpos, hv, hsrc, hread⟩

/-- The gate's own check gives each attesting step a valid pass carried to the current head. -/
theorem ownAttested_of_covered {s : State} {X : Task} (h : attesterCovered s X = true)
    (hX : (taskOf s.tasks X.id).1 = X) (hpr : X.pullRequestWork = true) : OwnAttestedAtHead s X := by
  intro k hk hp hin
  have hc := SettleFrame.attesterCovered_current_at h k hk hp X.id hin
  rw [hX] at hc
  obtain ⟨-, e, he, htask, hattester, hpos, hv, hnonempty, hread, hsrc⟩ := currentEvidence_fields hc
  have hcarry : carriedTo (forwardFor X e.sourceHead) e.sourceHead = true := by
    simpa only [attestationSourceCurrent, hpr, beq_self_eq_true, Bool.true_and, ↓reduceIte] using hsrc
  exact ⟨e, he, htask, hattester, hpos, hv, hnonempty, hcarry, hread⟩

/-- What the gate of the settle reads of a task it makes done (`SettleAttest.FinishCovered`), of a task `taskOf` reads
at its own id: `GateDone`. -/
theorem gateDone_of_covered {s : State} {T : Task} (hX : (taskOf s.tasks T.id).1 = T)
    (h : SettleAttest.FinishCovered s T) : GateDone s T := by
  unfold SettleAttest.FinishCovered at h
  unfold GateDone
  by_cases hf : T.pullRequestWork = true
  · rw [if_pos hf] at h ⊢
    unfold OwnDone
    rcases h with h1 | ⟨h1, h2⟩
    · exact Or.inl h1
    · exact Or.inr ⟨h1, ownAttested_of_covered h2 hX hf⟩
  · rw [if_neg hf] at h ⊢
    intro X hXm k hk hp hin
    obtain ⟨e, he, h1, h2, h3, hv, hc, hread⟩ := attested_of_taskAttested h.2.2.1 X hXm k hk hp hin
    have hsource : e.sourceHead = T.passedHead := by
      simpa only [hX, attestationSourceCurrent, Bool.of_not_eq_true hf, Bool.false_and, Bool.false_eq_true,
        ↓reduceIte, beq_iff_eq] using hc
    exact ⟨e, he, h1, h2, h3, hv, hsource, hread⟩

/--
info: 'Workflow.DoneOnly.attested_of_taskAttested' depends on axioms: [propext, Classical.choice, Quot.sound]
-/
#guard_msgs in #print axioms attested_of_taskAttested
/-- info: 'Workflow.DoneOnly.attested_congr' depends on axioms: [propext, Quot.sound] -/
#guard_msgs in #print axioms attested_congr

end DoneOnly

end Workflow
