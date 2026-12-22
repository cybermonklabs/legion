import Cores.Workflow.MergedRejectionRules

/-!
# The clarification a rejection that names no failed input asks once

The engine at 3e5132c7 asked the reviewer once to name the failed inputs where a request for changes rejected a round
that reads other than exactly one input and the reviewer completed naming none (`clarifyAttestationFailure`,
`workflow/attestation.go:649-667`, called from `rejectedAttestation` at `attestation.go:449-455`: no failed input,
the round reads other than one input, the reviewer's row holds a decision). It was told once for each issue,
generation, task, reviewer entry, join attempt and decision head (processed kind `attestation-failure-clarification`,
key `issue:generation:task:entry:joinAttempt:head`, `attestation.go:658-659`), a `CapPrompt` to the reviewer's claim
with the words of `attestation.go:663-665`. The copy makes it the third once-told kind of `tellRejection`
(`ToldFailureClarification`, `tellClarification`), beside `attestation-failure-on-main` and
`linked-rejection-undecided`, and sends it where the engine did: `settleRound` calls `tellRejection` where
`rejectedAttestation` returns no work. Since 8594292a (Go `review.go:749-767` at ee7c1f79) it is told only at a fact
other than the reviewer's completion (a review, or the round's re-ask at a pull-request fact), as a prompt to the
reviewer's claim (`EffectTell`, the engine's `CapPrompt`); at the completion main's core tells no clarification.

- `clarification_only`: `rejectionTell` names the clarification only for a task not on main that implements nothing,
  whose round reads inputs, other than exactly one, whose reviewer's row holds a decision and no input failed; and it
  names the inputs the round reads. `clarification_when`: there it names it.
- `tellClarification_once`: where the told record of its key stands, the tell changes nothing: told at most once per
  key. `clarification_twice`: the same rejection twice tells once.
- `clarify_words`, `clarify_asked`, `clarify_at_review`, `clarify_at_completion`, `clarify_again_silent`: on
  integration task `c` reading `a` and `b`, a request for changes naming no failed input, at a review, prompts the
  reviewer `v` once, with the engine's words, and writes the told record `L-7:3:c:1:1:c1`; settled at a review
  (`settleRound`) it returns no input; at the reviewer's completion it tells nothing and returns no input; the same
  rejection again tells nothing.
- `named_failure_asks_nothing` (the control): where the reviewer named `a` failed (its evidence at the decision's head),
  the rejection returns `a` and asks nothing.
-/

namespace Workflow.ClarifyFailure

open Workflow MergedRejectionRules

/-- `rejectionTell` names the clarification only where the engine asked it: a task not on main that implements
nothing, whose round reads inputs, other than exactly one, whose reviewer's row holds a decision, and no input failed at
the reviewer's entry; it names the inputs the round reads. -/
theorem clarification_only (s : State) (t : Task) (row : Row) (other : Nat) (xs : List String)
    (h : rejectionTell s t row other = some (ToldFailureClarification, xs)) :
    onMain t = false ∧ implements t = false ∧ attestedInputs s t t.«at» ≠ [] ∧
      (attestedInputs s t t.«at»).length ≠ 1 ∧ decisionHeld row.decision = true ∧
      failedInputs s t t.«at» (entryRun s.runs t.id (rolePlace t Reviewer) Reviewer).1.entry = [] ∧
      xs = attestedInputs s t t.«at» := by
  unfold rejectionTell at h
  simp only at h
  split at h
  · simp [ToldFailureOnMain, ToldFailureClarification] at h
  rename_i hm
  split at h
  · simp at h
  rename_i hi
  split at h
  · simp at h
  rename_i hn
  split at h
  · split at h <;> simp [ToldFailureOnMain, ToldFailureClarification] at h
  rename_i hf
  split at h
  · simp [ToldLinkedUndecided, ToldFailureClarification] at h
  split at h
  · rename_i hc
    have hx : xs = attestedInputs s t t.«at» := by
      first
        | exact (Prod.mk.inj (Option.some.inj h)).2.symm
        | exact h.symm
        | (simp only [Id.run_pure, Option.some.injEq, Prod.mk.injEq, true_and] at h; exact h.symm)
    have hc : decisionHeld row.decision = true ∧ (attestedInputs s t t.«at»).length ≠ 1 := by simpa using hc
    refine ⟨by simpa using hm, by simpa using hi, ?_, hc.2, hc.1, ?_, hx⟩
    · intro he; simp [he] at hn
    · cases hfl : failedInputs s t t.«at» (entryRun s.runs t.id (rolePlace t Reviewer) Reviewer).1.entry with
      | nil => rfl
      | cons x l => simp [hfl, hc.1] at hf
  split at h
  · simp [ToldFailureOnMain, ToldFailureClarification] at h
  · simp at h

/-- And there `rejectionTell` names it, with the inputs the round reads. -/
theorem clarification_when (s : State) (t : Task) (row : Row) (other : Nat)
    (hm : onMain t = false) (hi : implements t = false) (hn : attestedInputs s t t.«at» ≠ [])
    (hl : (attestedInputs s t t.«at»).length ≠ 1) (hd : decisionHeld row.decision = true)
    (hf : failedInputs s t t.«at» (entryRun s.runs t.id (rolePlace t Reviewer) Reviewer).1.entry = []) :
    rejectionTell s t row other = some (ToldFailureClarification, attestedInputs s t t.«at») := by
  unfold rejectionTell
  simp [hm, hi, hn, hl, hd, hf]

/-- `tellRejection` of a rejection `rejectionTell` names the clarification of, at a fact other than the reviewer's
completion, is `tellClarification`. -/
theorem tellRejection_clarification {st : Stepping} {t : Task} {row : Row} {other : Nat} {by_ : String}
    {xs : List String} (h : rejectionTell st.s t row other = some (ToldFailureClarification, xs))
    (hby : by_ ≠ byCompletion) :
    tellRejection st t row other by_ = tellClarification st t row xs := by
  unfold tellRejection
  rw [h]
  have hb : (by_ != byCompletion) = true := bne_iff_ne.mpr hby
  simp only [beq_self_eq_true, ↓reduceIte, hb]

/-- At the reviewer's completion `tellRejection` of a rejection `rejectionTell` names the clarification of changes
nothing: main's core tells no clarification there. -/
theorem tellRejection_clarification_completion {st : Stepping} {t : Task} {row : Row} {other : Nat}
    {xs : List String} (h : rejectionTell st.s t row other = some (ToldFailureClarification, xs)) :
    tellRejection st t row other byCompletion = st := by
  unfold tellRejection
  rw [h]
  simp only [beq_self_eq_true, ↓reduceIte, bne_self_eq_false, Bool.false_eq_true]

/-- `tellRejection` of a rejection `rejectionTell` names nothing of changes nothing. -/
theorem tellRejection_none {st : Stepping} {t : Task} {row : Row} {other : Nat} {by_ : String}
    (h : rejectionTell st.s t row other = none) : tellRejection st t row other by_ = st := by
  unfold tellRejection
  rw [h]

/-- Told at most once per key: where the told record of the clarification's key stands, the tell changes nothing. -/
theorem tellClarification_once (st : Stepping) (t : Task) (row : Row) (inputs : List String)
    (h : st.s.told.contains (clarificationTold st.s t row) = true) :
    tellClarification st t row inputs = st := by
  unfold tellClarification
  dsimp only [Id.run, pure, bind]
  split
  · rfl
  · contradiction

/-- After the tell the told record of its key stands. -/
theorem tellClarification_contains (st : Stepping) (t : Task) (row : Row) (inputs : List String) :
    (tellClarification st t row inputs).s.told.contains (clarificationTold st.s t row) = true := by
  unfold tellClarification
  dsimp only [Id.run, pure, bind]
  split
  · assumption
  · rw [List.contains_iff_mem]
    split
    · rw [told_emit]
      exact mem_putTold_self _ _
    · exact mem_putTold_self _ _

/-- A step that only tells or prompts (`PromptsOnly`) changes nothing `rejectionTell` reads. -/
theorem rejectionTell_tellsOnly {st p : Stepping} (h : PromptsOnly st p) (t : Task) (row : Row) (other : Nat) :
    rejectionTell p.s t row other = rejectionTell st.s t row other := by
  obtain ⟨⟨told, last, hs⟩, -, -⟩ := h
  rw [hs]
  rfl

/-- A step that only tells or prompts (`PromptsOnly`) changes nothing the clarification's key reads. -/
theorem clarificationTold_tellsOnly {st p : Stepping} (h : PromptsOnly st p) (t : Task) (row : Row) :
    clarificationTold p.s t row = clarificationTold st.s t row := by
  obtain ⟨⟨told, last, hs⟩, -, -⟩ := h
  rw [hs]
  rfl

/-- The same rejection twice tells once: where `rejectionTell` names the clarification, the tell of the same
rejection after the first changes nothing, at a fact other than the reviewer's completion (at the completion neither
tells, `tellRejection_clarification_completion`). -/
theorem clarification_twice (st : Stepping) (t : Task) (row : Row) (other : Nat) (by_ : String) (xs : List String)
    (h : rejectionTell st.s t row other = some (ToldFailureClarification, xs)) (hby : by_ ≠ byCompletion) :
    tellRejection (tellRejection st t row other by_) t row other by_ = tellRejection st t row other by_ := by
  rw [tellRejection_clarification h hby]
  have hT := tellClarification_shape st t row xs
  rw [tellRejection_clarification ((rejectionTell_tellsOnly hT t row other).trans h) hby]
  apply tellClarification_once
  rw [clarificationTold_tellsOnly hT]
  exact tellClarification_contains st t row xs

/-! ## The integration task that reads two inputs -/

namespace Witness

def implStep (claim : String) : LineStep :=
  { (default : LineStep) with phase := Implementing, role := Implementer, claim, implements := true,
                              type := TypeImplementation }
def reviewStep : LineStep :=
  { (default : LineStep) with phase := Reviewing, role := Reviewer, claim := "v", attests := true, type := TypeReview }
def mergeStep : LineStep := { (default : LineStep) with phase := Merging, role := Merger, claim := "merger" }

/-- Input `id`, implemented and passed at `head`, its own pull request open. -/
def input (id head : String) : Task :=
  { (default : Task) with
    id, line := [implStep "i"], «at» := 1, state := TaskPassed, passedHead := head, joinedHead := head,
    joinedInputs := [{ key := "head:" ++ id, head }], pullState := PullRequestOpen, pullHead := head }

/-- `c` implements nothing, needs `a` and `b`, its reviewer attests both; its join took `a1` and `b1` into `c1`. -/
def cTask : Task :=
  { (default : Task) with
    id := "c", line := [reviewStep, mergeStep], «at» := 1, state := TaskRunning, needs := ["a", "b"],
    joinedHead := "c1", joinedInputs := [{ key := "a", head := "a1" }, { key := "b", head := "b1" }], joinAttempt := 1,
    pullState := PullRequestOpen, pullHead := "c1" }

/-- The reviewer's row of `c`, requesting changes at `c1`. -/
def rejected : Row :=
  { (default : Row) with task := "c", place := 1, role := Reviewer, claim := "v",
                         decision := { (default : ReviewDecision) with state := DecisionChangesRequested, head := "c1",
                                                                       body := "review" } }

/-- Issue `L-7` with `a`, `b` and `c`, the reviewer's row `rejected`, the evidence `evidence`. -/
def issue (evidence : List Attestation) : Stepping :=
  { s := { (default : State) with
      issue := "L-7", tree := "L-1", generation := 3, owner := "L-1/architect", attests := true,
      tasks := [input "a" "a1", input "b" "b1", cTask],
      runs := [{ (default : Run) with task := "c", place := 1, role := Reviewer, claim := "v", entry := 1, given := true }],
      rows := [rejected], evidence },
    effects := [], «at» := 200 }

/-- The reviewer named no failed input. -/
def unnamed : Stepping := issue []

/-- The reviewer named `a` failed: its evidence of `c`'s entry 1, join attempt 1, read at `c1` from `a1`. -/
def named : Stepping :=
  issue [{ task := "a", attester := "c", position := 1, entry := 1, attempt := 1, sourceHead := "a1", readHead := "c1",
           verdict := VerdictFail, report := "" }]

/-- `c`'s round settled at the reviewer's completion, on the request for changes that names no failed input. -/
def completed : Stepping := settleRound unnamed 2 rejected byCompletion 200 default default default

/-- `c`'s round settled at a review that is not the reviewer's answer, on the same request for changes. -/
def reviewed : Stepping := settleRound unnamed 2 rejected byOtherReview 200 default default default

end Witness

open Witness

/-- The engine's words for `c` at `c1` reading `a` and `b` (`attestation.go:663-665`; Go prints the inputs as
`[a b]`). -/
theorem clarify_words :
    clarificationWords "c" "c1" ["a", "b"] =
      "Your review of task c at head c1 requested changes. It reads implementation tasks [a b]. " ++
      "Complete the review with failed_tasks listing every failed input. Reuse the handoff record if its report is unchanged. " ++
      "No input returned because the failure identifies no tasks." := by
  decide +kernel

/-- A request for changes of `c`'s round naming no failed input returns nothing, names the clarification, and at a
review prompts the reviewer `v` once with the engine's words (`EffectTell`), and writes the told record
`L-7:3:c:1:1:c1`. -/
theorem clarify_asked :
    (rejectedAttestation unnamed cTask rejected).1 = false ∧
    rejectionTell unnamed.s cTask rejected 0 = some (ToldFailureClarification, ["a", "b"]) ∧
    (tellRejection unnamed cTask rejected 0 byOtherReview).effects.map
        (fun f => (f.kind, f.tell.claim, f.tell.role, f.tell.task, f.tell.why)) =
      [(EffectTell, "v", Reviewer, "c", clarificationWords "c" "c1" ["a", "b"])] ∧
    (tellRejection unnamed cTask rejected 0 byOtherReview).s.told =
      [{ kind := ToldFailureClarification, key := "L-7:3:c:1:1:c1" }] := by
  decide +kernel

/-- Where the engine asked it: settled at a review, the round (`settleRound`) prompts the reviewer `v` with the
engine's words, writes the told record, and moves no task: no input returned. -/
theorem clarify_at_review :
    reviewed.s.told = [{ kind := ToldFailureClarification, key := "L-7:3:c:1:1:c1" }] ∧
    (reviewed.effects.filter (·.kind == EffectTell)).map (fun f => (f.tell.claim, f.tell.role, f.tell.why)) =
      [("v", Reviewer, clarificationWords "c" "c1" ["a", "b"])] ∧
    reviewed.s.tasks.map (fun t => (t.id, t.«at», t.state)) =
      [("a", 1, TaskPassed), ("b", 1, TaskPassed), ("c", 1, TaskRunning)] := by
  decide +kernel

/-- At the reviewer's completion the round's settle (`settleRound`) tells no clarification, as main's core: no told
record, no role message or prompt, and no task moves: no input returned. -/
theorem clarify_at_completion :
    completed.s.told = [] ∧
    completed.effects.filter (fun f => f.kind == EffectRoleMessage || f.kind == EffectTell) = [] ∧
    completed.s.tasks.map (fun t => (t.id, t.«at», t.state)) =
      [("a", 1, TaskPassed), ("b", 1, TaskPassed), ("c", 1, TaskRunning)] := by
  decide +kernel

/-- The same rejection again tells nothing: the told record stands (`clarification_twice`). -/
theorem clarify_again_silent :
    tellRejection (tellRejection unnamed cTask rejected 0 byOtherReview) cTask rejected 0 byOtherReview =
      tellRejection unnamed cTask rejected 0 byOtherReview :=
  clarification_twice _ _ _ _ _ _ clarify_asked.2.1 (by decide)

/-- The control: where the reviewer named `a` failed, the rejection returns work, the input `a` (`returnAttested`),
and asks nothing. -/
theorem named_failure_asks_nothing :
    (rejectedAttestation named cTask rejected).1 = true ∧
    failedInputs named.s cTask cTask.«at» 1 = ["a"] ∧ (returnAttested named 2 default).1 = true ∧
    rejectionTell named.s cTask rejected 0 = none ∧ ∀ by_, tellRejection named cTask rejected 0 by_ = named := by
  have h : (rejectedAttestation named cTask rejected).1 = true ∧
      failedInputs named.s cTask cTask.«at» 1 = ["a"] ∧ (returnAttested named 2 default).1 = true ∧
      rejectionTell named.s cTask rejected 0 = none := by
    decide +kernel
  exact ⟨h.1, h.2.1, h.2.2.1, h.2.2.2, fun _ => tellRejection_none h.2.2.2⟩

/-- info: 'Workflow.ClarifyFailure.clarification_only' depends on axioms: [propext, Classical.choice, Quot.sound] -/
#guard_msgs in #print axioms clarification_only
/-- info: 'Workflow.ClarifyFailure.clarification_when' depends on axioms: [propext, Classical.choice, Quot.sound] -/
#guard_msgs in #print axioms clarification_when
/-- info: 'Workflow.ClarifyFailure.tellClarification_once' depends on axioms: [propext, Classical.choice, Quot.sound] -/
#guard_msgs in #print axioms tellClarification_once
/-- info: 'Workflow.ClarifyFailure.clarification_twice' depends on axioms: [propext, Classical.choice, Quot.sound] -/
#guard_msgs in #print axioms clarification_twice
/-- info: 'Workflow.ClarifyFailure.clarify_words' depends on axioms: [propext] -/
#guard_msgs in #print axioms clarify_words
/-- info: 'Workflow.ClarifyFailure.clarify_asked' depends on axioms: [propext, Classical.choice, Quot.sound] -/
#guard_msgs in #print axioms clarify_asked
/-- info: 'Workflow.ClarifyFailure.clarify_at_completion' depends on axioms: [propext, Classical.choice, Quot.sound] -/
#guard_msgs in #print axioms clarify_at_completion
/-- info: 'Workflow.ClarifyFailure.clarify_again_silent' depends on axioms: [propext, Classical.choice, Quot.sound] -/
#guard_msgs in #print axioms clarify_again_silent
/-- info: 'Workflow.ClarifyFailure.named_failure_asks_nothing' depends on axioms: [propext, Classical.choice, Quot.sound] -/
#guard_msgs in #print axioms named_failure_asks_nothing

end Workflow.ClarifyFailure
