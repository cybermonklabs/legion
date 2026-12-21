import Std

namespace Workflow.CrossNeeds

/-! The loader resolves aliases and selected documents before passing a reference here. Local
names resolve in the subject's plan, never by scanning the composition for a matching slug. -/

structure TaskRef where
  originIssue : String
  /-- The stored `AttestIdentity`, not a Dispatch node address. The producer pairs `ref_key#slug`
  with the artifact version where this contiguous block occurrence began. An edit keeps it;
  deleting and re-adding the same slug changes it. The core uses the supplied string as-is. -/
  originalBlock : String
  deriving DecidableEq, BEq, Repr, Ord, Inhabited

structure Selection where
  document : String
  generation : Nat
  version : Nat
  deriving DecidableEq, BEq, Repr, Inhabited

structure SelectedRef where
  task : TaskRef
  selection : Selection
  deriving DecidableEq, BEq, Repr, Inhabited

inductive Availability where
  | active | inactive | inaccessible | otherDaemon
  deriving DecidableEq, BEq, Repr, Inhabited

structure FinalPass where
  revision : String
  attempt : Nat
  deriving DecidableEq, BEq, Repr, Inhabited

/-- The loader supplies this only for the named task's work actually contained on main.
A stacked merge, reporting receipt, or sibling task's take does not supply this fact. -/
structure MainMerge where
  proofRevision : String
  containingRevision : String
  deriving DecidableEq, BEq, Repr, Inhabited

structure TaskFacts where
  selected : SelectedRef
  availability : Availability
  repository : String
  workRevision : String
  finalAttempt : Nat
  lastPass : Option FinalPass := none
  ownMerge : Bool
  mainMerge : Option MainMerge := none
  deriving DecidableEq, BEq, Repr

abbrev State := List TaskFacts

structure Task where
  selected : SelectedRef
  repository : String
  needs : List SelectedRef := []
  attests : List TaskRef := []
  deriving DecidableEq, BEq, Repr

inductive Milestone where
  | lastPass | ownMain
  deriving DecidableEq, BEq, Repr

inductive Evidence where
  | lastPass (proof : FinalPass)
  | ownMain (proof : MainMerge)
  deriving DecidableEq, BEq, Repr

structure InputProof where
  selected : SelectedRef
  repository : String
  evidence : Evidence
  deriving DecidableEq, BEq, Repr

def InputProof.revision (proof : InputProof) : String :=
  match proof.evidence with
  | .lastPass p => p.revision
  | .ownMain p => p.proofRevision

def requiredMilestone (ownMerge attests : Bool) : Milestone :=
  if ownMerge && !attests then .ownMain else .lastPass

def attestsTask (attests : List TaskRef) (ref : TaskRef) : Bool :=
  attests.any fun target => decide (target = ref)

def selectedFacts (s : State) (ref : SelectedRef) : Option TaskFacts :=
  (s.find? fun row => decide (row.selected.task = ref.task)).filter fun row =>
    decide (row.selected = ref ∧ row.availability = .active)

private def currentPass (row : TaskFacts) (p : FinalPass) : Prop :=
  p.revision ≠ "" ∧ p.revision = row.workRevision ∧ p.attempt = row.finalAttempt

private instance (row : TaskFacts) (p : FinalPass) : Decidable (currentPass row p) :=
  inferInstanceAs (Decidable (p.revision ≠ "" ∧ p.revision = row.workRevision ∧
    p.attempt = row.finalAttempt))

private def currentMain (row : TaskFacts) (p : MainMerge) : Prop :=
  p.proofRevision ≠ "" ∧ p.proofRevision = row.workRevision ∧ p.containingRevision ≠ ""

private instance (row : TaskFacts) (p : MainMerge) : Decidable (currentMain row p) :=
  inferInstanceAs (Decidable (p.proofRevision ≠ "" ∧ p.proofRevision = row.workRevision ∧
    p.containingRevision ≠ ""))

def milestoneEvidence (row : TaskFacts) : Milestone → Option Evidence
  | .lastPass => (row.lastPass.filter fun p => decide (currentPass row p)).map Evidence.lastPass
  | .ownMain => (row.mainMerge.filter fun p => decide (currentMain row p)).map Evidence.ownMain

def Holds (row : TaskFacts) : Milestone → Evidence → Prop
  | .lastPass, .lastPass p => row.lastPass = some p ∧ currentPass row p
  | .ownMain, .ownMain p => row.mainMerge = some p ∧ currentMain row p
  | _, _ => False

theorem milestone_exact (row : TaskFacts) (kind : Milestone) (evidence : Evidence) :
    milestoneEvidence row kind = some evidence ↔ Holds row kind evidence := by
  cases kind <;> cases evidence <;> simp [milestoneEvidence, Holds]

def proveNeed (s : State) (attests : List TaskRef) (ref : SelectedRef) : Option InputProof :=
  (selectedFacts s ref).bind fun row =>
    (milestoneEvidence row (requiredMilestone row.ownMerge (attestsTask attests ref.task))).map
      (InputProof.mk ref row.repository)

def Proves (s : State) (attests : List TaskRef) (ref : SelectedRef) (proof : InputProof) : Prop :=
  ∃ row, selectedFacts s ref = some row ∧ proof.selected = ref ∧ proof.repository = row.repository ∧
    Holds row (requiredMilestone row.ownMerge (attestsTask attests ref.task)) proof.evidence

theorem proveNeed_exact (s : State) (attests : List TaskRef) (ref : SelectedRef) (p : InputProof) :
    proveNeed s attests ref = some p ↔ Proves s attests ref p := by
  cases p
  simp only [proveNeed, Proves, Option.bind_eq_some_iff, Option.map_eq_some_iff, InputProof.mk.injEq,
    milestone_exact]
  constructor
  · rintro ⟨row, hs, e, he, hsel, hr, rfl⟩
    exact ⟨row, hs, hsel.symm, hr.symm, he⟩
  · rintro ⟨row, hs, rfl, rfl, he⟩
    exact ⟨row, hs, _, he, rfl, rfl, rfl⟩

private def collect (s : State) (attests : List TaskRef) : List SelectedRef → Option (List InputProof)
  | [] => some []
  | ref :: rest => (proveNeed s attests ref).bind fun p => (collect s attests rest).map (p :: ·)

/-- The only dependency selector; `none` refuses the whole vector, even if other needs passed. -/
def needsDone (s : State) (task : Task) : Option (List InputProof) :=
  collect s task.attests task.needs

def VectorOf (s : State) (attests : List TaskRef) : List SelectedRef → List InputProof → Prop
  | [], [] => True
  | n :: ns, p :: ps => Proves s attests n p ∧ VectorOf s attests ns ps
  | _, _ => False

private theorem collect_exact (s : State) (attests : List TaskRef) (ns : List SelectedRef)
    (ps : List InputProof) : collect s attests ns = some ps ↔ VectorOf s attests ns ps := by
  induction ns generalizing ps with
  | nil => cases ps <;> simp [collect, VectorOf]
  | cons n ns ih =>
    cases ps <;> simp [collect, VectorOf, Option.bind_eq_some_iff, ih, proveNeed_exact]

theorem needsDone_exact (s : State) (task : Task) (ps : List InputProof) :
    needsDone s task = some ps ↔ VectorOf s task.attests task.needs ps :=
  collect_exact s task.attests task.needs ps

private theorem vector_exists (s : State) (attests : List TaskRef) (ns : List SelectedRef) :
    (∃ ps, VectorOf s attests ns ps) ↔ ∀ n ∈ ns, ∃ p, Proves s attests n p := by
  induction ns with
  | nil =>
    constructor
    · intro _ _ h
      cases h
    · intro _
      exact ⟨[], trivial⟩
  | cons n ns ih =>
    constructor
    · rintro ⟨ps, h⟩ ref href
      cases ps with
      | nil => exact False.elim h
      | cons p ps =>
        rcases List.mem_cons.mp href with rfl | hm
        · exact ⟨p, h.1⟩
        · exact ih.mp ⟨ps, h.2⟩ ref hm
    · intro h
      obtain ⟨p, hp⟩ := h n List.mem_cons_self
      obtain ⟨ps, hps⟩ := ih.mpr fun ref hm => h ref (List.mem_cons_of_mem _ hm)
      exact ⟨p :: ps, hp, hps⟩

theorem dependency_readiness_exact (s : State) (task : Task) :
    (∃ ps, needsDone s task = some ps) ↔ ∀ ref ∈ task.needs, ∃ p, Proves s task.attests ref p := by
  simpa only [needsDone_exact] using vector_exists s task.attests task.needs

structure LocalGates where
  enqueueOpen : Bool
  firstStartOpen : Bool
  deriving DecidableEq, BEq, Repr

structure Ticket where
  subject : SelectedRef
  repository : String
  inputs : List InputProof
  deriving DecidableEq, BEq, Repr, Inhabited

def enqueue (s : State) (task : Task) (gates : LocalGates) : Option Ticket :=
  if gates.enqueueOpen then (needsDone s task).map (Ticket.mk task.selected task.repository) else none

def firstStart (s : State) (task : Task) (gates : LocalGates) (ticket : Ticket) : Bool :=
  gates.firstStartOpen && decide (task.selected = ticket.subject ∧ task.repository = ticket.repository ∧
    needsDone s task = some ticket.inputs)

theorem first_start_exact (s : State) (task : Task) (gates : LocalGates) (ticket : Ticket) :
    firstStart s task gates ticket = true ↔ gates.firstStartOpen = true ∧
      task.selected = ticket.subject ∧ task.repository = ticket.repository ∧
      VectorOf s task.attests task.needs ticket.inputs := by
  simp [firstStart, needsDone_exact]

theorem enqueue_exact (s : State) (task : Task) (gates : LocalGates) (ticket : Ticket) :
    enqueue s task gates = some ticket ↔ gates.enqueueOpen = true ∧
      task.selected = ticket.subject ∧ task.repository = ticket.repository ∧
      VectorOf s task.attests task.needs ticket.inputs := by
  cases ticket
  by_cases h : gates.enqueueOpen
  · simp only [enqueue, if_pos h, h, eq_self, true_and, Option.map_eq_some_iff, Ticket.mk.injEq,
      needsDone_exact]
    constructor
    · rintro ⟨_, hv, hs, hr, rfl⟩
      exact ⟨hs, hr, hv⟩
    · rintro ⟨hs, hr, hv⟩
      exact ⟨_, hv, hs, hr, rfl⟩
  · simp [enqueue, h]

theorem first_start_requires_every_need {s : State} {task : Task} {g : LocalGates} {ticket : Ticket}
    (h : firstStart s task g ticket = true) : ∀ n ∈ task.needs, ∃ p, Proves s task.attests n p :=
  (vector_exists s task.attests task.needs).mp ⟨ticket.inputs, (first_start_exact s task g ticket).mp h |>.2.2.2⟩

private theorem collect_frame (s s' : State) (attests : List TaskRef) (ns : List SelectedRef)
    (h : ∀ n ∈ ns, selectedFacts s n = selectedFacts s' n) :
    collect s attests ns = collect s' attests ns := by
  induction ns with
  | nil => rfl
  | cons n ns ih =>
    change (proveNeed s attests n).bind _ = (proveNeed s' attests n).bind _
    have hn : proveNeed s attests n = proveNeed s' attests n := by
      unfold proveNeed
      rw [h n List.mem_cons_self]
    rw [hn, ih (fun ref hm => h ref (List.mem_cons_of_mem _ hm))]

theorem needs_frame (s s' : State) (task : Task)
    (h : ∀ n ∈ task.needs, selectedFacts s n = selectedFacts s' n) :
    needsDone s task = needsDone s' task :=
  collect_frame s s' task.attests task.needs h

theorem ready_noninterference (s s' : State) (task : Task) (g : LocalGates) (ticket : Ticket)
    (h : ∀ n ∈ task.needs, selectedFacts s n = selectedFacts s' n) :
    enqueue s task g = enqueue s' task g ∧ firstStart s task g ticket = firstStart s' task g ticket := by
  simp [enqueue, firstStart, needs_frame s s' task h]

theorem proving_identity {s : State} {attests : List TaskRef} {n : SelectedRef} {p : InputProof}
    (h : proveNeed s attests n = some p) : ∃ row, selectedFacts s n = some row ∧
      p.selected = n ∧ p.repository = row.repository ∧ p.revision = row.workRevision := by
  obtain ⟨row, hs, hn, hr, he⟩ := (proveNeed_exact s attests n p).mp h
  refine ⟨row, hs, hn, hr, ?_⟩
  cases hm : requiredMilestone row.ownMerge (attestsTask attests n.task) <;>
    cases hp : p.evidence <;> simp [hm, hp, Holds, currentPass, currentMain] at he <;>
    simpa [InputProof.revision, hp] using he.2.2.1

/-- Only this partition may be passed to the repository's join. The other entries remain qualified
revisions for the worker, and cannot supply evidence for an attestation in this repository. -/
def sameRepositoryInputs (repository : String) (inputs : List InputProof) : List InputProof :=
  inputs.filter fun p => decide (p.repository = repository)

def otherRepositoryInputs (repository : String) (inputs : List InputProof) : List InputProof :=
  inputs.filter fun p => decide (p.repository ≠ repository)

theorem repository_partition (repository : String) (ps : List InputProof) (p : InputProof) :
    (p ∈ sameRepositoryInputs repository ps ↔ p ∈ ps ∧ p.repository = repository) ∧
    (p ∈ otherRepositoryInputs repository ps ↔ p ∈ ps ∧ p.repository ≠ repository) := by
  simp [sameRepositoryInputs, otherRepositoryInputs]

theorem foreign_proof_not_local {repository : String} {ps : List InputProof} {p : InputProof}
    (h : p ∈ otherRepositoryInputs repository ps) : p ∉ sameRepositoryInputs repository ps :=
  fun same => ((repository_partition repository ps p).2.mp h).2
    ((repository_partition repository ps p).1.mp same).2

end Workflow.CrossNeeds
