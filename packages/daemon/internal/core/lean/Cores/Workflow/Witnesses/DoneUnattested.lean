import Cores.Workflow.DoneKept

/-!
# A passed task left with no attester is made done with no attestation (LEGION, 2026-12-18 02:10Z)

A later plan version can remove the last attester of a passed task: drop the attester task, or retype its tester step to
an implementer step, while that attester waits or is stopped (`plan_given.go:405-410`, taken on Postgres). Once the
task's own head's read stands, the next settle makes it done with no attestation row, since `taskAttested` holds where
no attester is left (`core/workflow/attest.go:1087-1113`, `936-970`).

In the copy: the plan attests; `t` implements, passed at `h`, its own head's read standing (`head:t = h`). In
`dropped` no task's line attests `t`; in `retyped` the attester `q`'s step is an implementer step, which attests nothing.
One settle makes `t` done, and the state holds no attestation (`evidence = []`). 7a(1) holds there
(`attestedAt_of`, `done_only_through_attestation`) only because no attester reads `t`: no step place of any task has
`t` among its attested inputs, so `DoneOnly.AttestedByAll` holds with nothing to check (`dropped_done`,
`retyped_done`). The control, which the same instrument reads: with the attester `q` kept (its tester step attests and
reads `t`, and `q` waits for its attestation), the same settle leaves `t` passed (`kept_passed`).

The workflow refuses such a plan version when it records it, where the version takes off the last attester of a task
of the plan in force that one attested (`compareVersion`, `plan.UnattestedSince`, `unattestedTasks` in
`plan/validate_steps.go`), and records nothing; it takes, and logs, a version that leaves a task with no attester as
the plan in force held it. The copy reads no plan check, so the witness shows what the core does with a plan in force
that leaves a passed task no attester.
-/

namespace Workflow.Witnesses.DoneUnattested

open Workflow DoneKept

def implStep : LineStep :=
  { (default : LineStep) with
    phase := Implementing, role := Implementer, claim := "LEG-7/impl-t", implements := true,
    type := TypeImplementation }

/-- The attester's tester step: it attests. -/
def testStep : LineStep :=
  { (default : LineStep) with
    phase := Testing, role := Tester, claim := "LEG-7/tester-q", attests := true, type := TypeTesting }

/-- The attester's step retyped to an implementer step: it attests nothing. -/
def retypedStep : LineStep :=
  { (default : LineStep) with
    phase := Implementing, role := Implementer, claim := "LEG-7/tester-q", implements := true,
    type := TypeImplementation }

/-- `t` implements, passed at `h`, its own head's read standing: the read of `h` compared the inputs `t` needs now,
none (main's `read:t`, cybermonklabs/legion#9982 at 22fa0ba1; a read stands only for the inputs it compared). -/
def tTask : Task :=
  { (default : Task) with
    id := "t", line := [implStep], «at» := 1, state := TaskPassed, passedHead := "h",
    joinedHead := "h", joinedInputs := [{ key := "head:t", head := "h" }], readComparedKnown := true }

/-- `q` needs `t` and waits for its attestation at its one step. -/
def qTask (line : List LineStep) : Task :=
  { (default : Task) with
    id := "q", line, «at» := 1, state := TaskRunning, needs := ["t"], attestationTargets := some ["t"],
    wait := WaitAttestation }

def issueWith (tasks : List Task) : State :=
  { (default : State) with
    issue := "LEG-7", tree := "LEG-1", generation := 3, owner := "LEG-1/architect", attests := true, tasks }

/-- The attester kept. -/
def kept : State := issueWith [tTask, qTask [testStep]]

/-- The attester dropped. -/
def dropped : State := issueWith [tTask]

/-- The attester's step retyped. -/
def retyped : State := issueWith [tTask, qTask [retypedStep]]

def settleEvent : Event := NewSettle 200

/-- No step place of any task of `s` has `id` among its attested inputs. -/
def NoAttester (s : State) (id : String) : Prop :=
  ∀ X ∈ s.tasks, ∀ k < X.line.length, isStepPlace X (Int64.ofNat (k + 1)) = true →
    id ∉ attestedInputs s X (Int64.ofNat (k + 1))

instance (s : State) (id : String) : Decidable (NoAttester s id) := by unfold NoAttester; infer_instance

/-- With no attester, `AttestedByAll` holds with nothing to check. -/
theorem attestedByAll_of_none {s : State} {id : String} (h : NoAttester s id) : DoneOnly.AttestedByAll s id :=
  fun X hX k hk hp hin => absurd hin (h X hX k hk hp)

/-- The attester dropped: the plan attests, `t` passed in the input; the settle makes it done, with no attestation in
the state and no attester of `t`; 7a(1) holds at the step. -/
theorem dropped_done :
    dropped.attests = true ∧ (dropped.tasks.getD 0 default).state = TaskPassed ∧
    merges (dropped.tasks.getD 0 default) = false ∧
    ((step dropped settleEvent).1.tasks.getD 0 default).id = "t" ∧
    ((step dropped settleEvent).1.tasks.getD 0 default).state = TaskDone ∧
    (step dropped settleEvent).1.evidence = [] ∧
    NoAttester (step dropped settleEvent).1 "t" := by
  decide +kernel

theorem dropped_attested : AttestedAt dropped (step dropped settleEvent) ∧
    DoneOnly.AttestedByAll (step dropped settleEvent).1 "t" :=
  ⟨attestedAt_of (by decide), attestedByAll_of_none dropped_done.2.2.2.2.2.2⟩

/-- The attester's step retyped: the same. -/
theorem retyped_done :
    retyped.attests = true ∧ (retyped.tasks.getD 0 default).state = TaskPassed ∧
    ((step retyped settleEvent).1.tasks.getD 0 default).id = "t" ∧
    ((step retyped settleEvent).1.tasks.getD 0 default).state = TaskDone ∧
    (step retyped settleEvent).1.evidence = [] ∧
    NoAttester (step retyped settleEvent).1 "t" := by
  decide +kernel

theorem retyped_attested : AttestedAt retyped (step retyped settleEvent) ∧
    DoneOnly.AttestedByAll (step retyped settleEvent).1 "t" :=
  ⟨attestedAt_of (by decide), attestedByAll_of_none retyped_done.2.2.2.2.2⟩

/-- The control: with the attester kept, `q`'s tester step reads `t`, and the same settle leaves `t` passed. -/
theorem kept_passed :
    ¬ NoAttester kept "t" ∧ "t" ∈ attestedInputs kept (qTask [testStep]) 1 ∧
    ((step kept settleEvent).1.tasks.getD 0 default).state = TaskPassed := by
  decide +kernel

/-- info: 'Workflow.Witnesses.DoneUnattested.dropped_done' depends on axioms: [propext, Classical.choice, Quot.sound] -/
#guard_msgs in #print axioms dropped_done
/-- info: 'Workflow.Witnesses.DoneUnattested.dropped_attested' depends on axioms: [propext, Classical.choice, Quot.sound] -/
#guard_msgs in #print axioms dropped_attested
/-- info: 'Workflow.Witnesses.DoneUnattested.retyped_done' depends on axioms: [propext, Classical.choice, Quot.sound] -/
#guard_msgs in #print axioms retyped_done
/-- info: 'Workflow.Witnesses.DoneUnattested.retyped_attested' depends on axioms: [propext, Classical.choice, Quot.sound] -/
#guard_msgs in #print axioms retyped_attested
/-- info: 'Workflow.Witnesses.DoneUnattested.kept_passed' depends on axioms: [propext, Classical.choice, Quot.sound] -/
#guard_msgs in #print axioms kept_passed

end Workflow.Witnesses.DoneUnattested
