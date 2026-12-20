import Cores.Workflow.UnreadRules
import Cores.Workflow.ProofsReturn

/-!
# Main's merged #9982 (22fa0ba1): the rules the copy did not hold, stated over every state

cybermonklabs/legion#9982 merged to main as 22fa0ba1. A read-only comparison of its 17 rules with the copy
(`local/9982-final-check.md`) found three not held (rows 2, 10 and 15) and four partly held (rows 5, 7b, 8b and 12).
Each rule is stated here as main's code states it (paths under `packages/daemon/internal/` at 22fa0ba1), over a
function of the copy, so a planted function can be refuted; row 10 is in `UnreadRules.lean`
(`gate_attester_unread_rejoins`). Each planted copy before the change is under `Faults/`, and the table cases are
`Witnesses/Main9982.lean`.

- Row 2 (`record/attestations.go:152-188`; `workflow/attestation.go:216-229`, `:246-253`, `:1003-1027`): a read answers
  only for the inputs it compared. `answers_only_compared`: where the read of a task's own head did not compare the
  inputs it needs now (`ComparedNow`: the loader named them, `readCompared`, and they are its `readInputs`), neither the
  settle's return test (`readLacksInput`) nor its finish test (`passedHeadCurrent`, which the merge's gate reads too)
  passes on it; `uncompared_read_due`: the read of its head is due again (`ReadDue`), so the rounds and the gate ask it
  (`queue_reads`). Fault: `Faults/ReadAnswersUncompared.lean`.
- Row 15 (`record/attestations.go:121`): `completion_reads_no_digest`: a completion's inputs are the same with or
  without the read's digest `read:<task>` among the task's joined inputs. Fault: `Faults/ReadDigestStale.lean`.
- Row 8b (`workflow/attestation.go:1045-1047`): `unread_waits_for_join`: the settle's last pass leaves as it was each
  task whose join is not ready (an input it reads through an attester still runs) and whose pull request did not move
  after its pass; `unready_cases` says what the pass does to every such task, moved or not; `moved_waits_for_join`
  (LEGION 2026-12-20 01:54:16Z): one whose pull request moved, returned or rejoined, waits for its join, owed nothing
  and no start of it emitted. Faults: `Faults/UnreadJoinUnready.lean`, `Faults/MovedStartsUnready.lean`.
- Row 5 (`workflow/attestation.go:787-808`, `lackingInputs` `:830-840`): `start_names_lacking`: the start of a task the
  settle returns names, where its read lacks inputs, its joined head and each input it lacks (`lackingInputs`, each an
  input the read compared that the head does not contain, `lackingInputs_mem`); where its pull request moved after its
  pass, its passed head and that the head moved (`movedHead`); else its passed head and that it has no run. Fault:
  `Faults/LackingNamesNothing.lean`.
- Row 7b (`workflow/attestation.go:867-871`, read through `onMain`): `merged_gate_asks_no_read`: the merge's gate asks
  no read of a task whose work is on main: its stepping is the rounds alone. Fault: `Faults/MergedGateReads.lean`.
- Row 12 (`workflow/attestation.go:427-436`): `revoke_tells_off_main`: a revoke waits, tells the failed head of each
  failed input whose work is not on main, and returns each failed input; and every tell it emits names such an input
  (`input_tells_prefix`, `ProofsReturn.lean`). Fault: `Faults/MergedInputTold.lean`.
-/

namespace Workflow

namespace Main9982Rules

open Rows OwnHeadRead LackingRules SettleAttest UnreadRules

set_option linter.unusedSimpArgs false

/-! ## Row 2: a read answers only for the inputs it compared -/

/-- The read of `t`'s own head compared the inputs `t` needs now: the loader named them (`readComparedKnown`, main's
`read:<task>` read back), they are ready, and they are `t`'s `readInputs` in `s`. -/
def ComparedNow (s : State) (t : Task) : Prop :=
  t.readComparedKnown = true ∧ (readInputs s t).2 = true ∧ t.readCompared = (readInputs s t).1

instance (s : State) (t : Task) : Decidable (ComparedNow s t) := by unfold ComparedNow; infer_instance

/-- A read of `t`'s own head stands for the inputs it needs now exactly where it covered `t`'s joined head and compared
those inputs. -/
theorem readStands_iff (s : State) (t : Task) :
    readStands s t = true ↔ ownHeadCovered t = true ∧ ComparedNow s t := by
  unfold readStands ComparedNow
  simp only [Bool.and_eq_true, beq_iff_eq]
  constructor
  · rintro ⟨⟨⟨h1, h2⟩, h3⟩, h4⟩
    exact ⟨h2, h3, h1, h4⟩
  · rintro ⟨h2, h3, h1, h4⟩
    exact ⟨⟨⟨h1, h2⟩, h3⟩, h4⟩

/-- Main's rule over a return test `lacks` and a finish test `current`: a read answers only for the inputs it compared.
Where the read of `t`'s own head did not compare the inputs `t` needs now, `t` is neither returned (`lacks`) nor
finished (`current`) on its answer. -/
def AnswersOnlyCompared (lacks current : State → Task → Bool) : Prop :=
  ∀ s t, ¬ ComparedNow s t → lacks s t = false ∧ current s t = false

theorem readStands_false_of {s : State} {t : Task} (h : ¬ ComparedNow s t) : readStands s t = false := by
  cases hb : readStands s t
  · rfl
  · exact absurd ((readStands_iff s t).1 hb).2 h

/-- The copy's return test and finish test read a read only for the inputs it compared (main's 22fa0ba1,
`workflow/attestation.go:216-229` and `:246-253`, `record/attestations.go:178-188`). -/
theorem answers_only_compared : AnswersOnlyCompared readLacksInput passedHeadCurrent := by
  intro s t h
  have hr := readStands_false_of h
  constructor
  · unfold readLacksInput
    simp [hr]
  · unfold passedHeadCurrent
    simp [hr]

/-- Where the read of `t`'s own head did not compare the inputs `t` needs now, `t`'s needs are done and its step has
run, the read of its head is due again (`ReadDue`): the rounds and the merge's gate ask it (`queue_reads`), where the
copy before read the old answer as lacking an input and returned `t` (main's `queueAttestationRead`,
`workflow/attestation.go:1009-1012`). -/
theorem uncompared_read_due {s : State} {t : Task} (h : ¬ ComparedNow s t) (hd : inputsDone s.tasks t = true)
    (hr : (latestRunAt s.runs t.id t.«at»).2 = true) : ReadDue s t :=
  ⟨hd, readStands_false_of h, hr⟩

/-! ## Row 15: completion inputs leave out `read:<task>` -/

/-- `t` without the read's digest: its joined inputs less each key that begins `read:`. -/
def dropDigest (t : Task) : Task :=
  { t with joinedInputs := t.joinedInputs.filter fun i => !("read:".toList.isPrefixOf i.key.toList) }

/-- Main's rule over a completion's inputs `ci` (`record/attestations.go:121` at 22fa0ba1, which the completion route's
proof reads): the read's digest is no input. A completion of `t`'s step at any place reads the same inputs with or
without the keys `read:` among `t`'s joined inputs. -/
def CompletionReadsNoDigest (ci : State → Task → Int64 → List Input × Bool) : Prop :=
  ∀ s t place, ci s t place = ci s (dropDigest t) place

/-- The loop that keeps each input `p` keeps. -/
theorem keep_loop (p : Input → Bool) : ∀ (l acc : List Input),
    (forIn (m := Id) l acc fun i r => if p i = true then pure (ForInStep.yield (r ++ [i])) else pure (ForInStep.yield r)) =
      pure (acc ++ l.filter p)
  | [], acc => by simp
  | i :: l, acc => by
    rw [List.forIn_cons]
    by_cases h : p i = true
    · simp only [h, ↓reduceIte, List.filter_cons_of_pos h]
      show (forIn (m := Id) l (acc ++ [i]) _) = _
      rw [keep_loop p l (acc ++ [i])]
      simp
    · simp only [h, Bool.false_eq_true, ↓reduceIte, List.filter_cons_of_neg h]
      show (forIn (m := Id) l acc _) = _
      exact keep_loop p l acc

/-- The copy's completion inputs read no `read:` key. -/
theorem completion_reads_no_digest : CompletionReadsNoDigest completionInputs := by
  intro s t place
  unfold completionInputs dropDigest
  simp only [keep_loop, List.filter_filter, Bool.and_assoc, Bool.and_self]
  rfl

/-! ## Row 8b: the join-ready check -/

/-- Main's rule over a settle pass (`workflow/attestation.go:1045-1047` at 22fa0ba1): from every stepping whose tasks
keep the rows' contract, each task whose join is not ready (an input it reads, directly or through a task that
implements nothing, is not passed) and whose pull request did not move is left as it was: no read of it can be asked
yet, so it is neither returned nor rejoined. The exception is a task whose pull request moved after its pass
(`pullMovedAfterPass`): its return does not depend on the join's readiness. -/
def WaitsWhileJoinUnready (pass : Stepping → Stepping) : Prop :=
  ∀ st : Stepping, Contract st.s → ∀ j < st.s.tasks.length,
    (readInputs st.s (st.s.tasks.getD j default)).2 = false →
    pullMovedAfterPass (st.s.tasks.getD j default) = false →
    (pass st).s.tasks.getD j default = st.s.tasks.getD j default

/-- The copy's settle waits for a task's join (unless its pull request moved). -/
theorem unread_waits_for_join : WaitsWhileJoinUnready returnLacking := by
  intro st hc j hj hr hm
  have hs : readStands st.s (st.s.tasks.getD j default) = false := by
    unfold readStands; generalize (readInputs st.s (st.s.tasks.getD j default)) = ri at hr ⊢; simp [hr]
  have hu : unreadable st.s (st.s.tasks.getD j default) = false := by
    unfold unreadable; generalize (readInputs st.s (st.s.tasks.getD j default)) = ri at hr ⊢; simp [hr]
  have hl : readLacksInput st.s (st.s.tasks.getD j default) = false := by
    unfold readLacksInput; rw [hs]; simp
  have hrl : returnsLacking st.s (st.s.tasks.getD j default) = false := by
    unfold returnsLacking; rw [hl, hu, hm]; simp
  have hru : rejoinsUnread st.s (st.s.tasks.getD j default) = false := by
    unfold rejoinsUnread; rw [hu, hm]; simp
  exact ((returnLacking_spec st hc).2.1 j hj).2.2.1 hrl hru

/-- Every task whose join is not ready, moved or not: the last pass returns it exactly when it implements and its pull
request moved after its pass (`movedCase`), and rejoins it exactly when it implements nothing and its pull request moved
(`movedRejoins`). Where its pull request did not move it is neither returned nor rejoined, as main's rule says. -/
theorem unready_cases {s : State} {t : Task} (hr : (readInputs s t).2 = false) :
    returnsLacking s t = movedCase s t ∧ rejoinsUnread s t = movedRejoins s t := by
  have hs : readStands s t = false := by
    unfold readStands; generalize (readInputs s t) = ri at hr ⊢; simp [hr]
  have hu : unreadable s t = false := by
    unfold unreadable; generalize (readInputs s t) = ri at hr ⊢; simp [hr]
  have hl : readLacksInput s t = false := by unfold readLacksInput; rw [hs]; simp
  constructor
  · unfold returnsLacking movedCase; rw [hl, hu]
    generalize s.attests = a; generalize s.lingers = l; generalize onMain t = m
    generalize (t.state == TaskPassed || t.state == TaskRunning && t.wait == WaitAttestation && merges t) = g
    generalize implements t = i; generalize pullMovedAfterPass t = v
    revert a l m g i v; decide
  · unfold rejoinsUnread movedRejoins; rw [hu]
    generalize s.attests = a; generalize s.lingers = l; generalize onMain t = m
    generalize (t.state == TaskPassed || t.state == TaskRunning && t.wait == WaitAttestation && merges t) = g
    generalize implements t = i; generalize pullMovedAfterPass t = v
    revert a l m g i v; decide

/-- LEGION 2026-12-20 01:54:16Z: a task whose join is not ready and whose own pull request moved after its pass is
returned (it implements and has an implementation step) or rejoined (it implements nothing and its first attesting place
is a step of its line), and its next start waits for its join: the pass leaves it running and waiting for its join,
owes it nothing, and emits no start of it. -/
def MovedWaitsForJoin (pass : Stepping → Stepping) : Prop :=
  ∀ st : Stepping, Contract st.s → aTaskVerifies st.s.tasks = false → ∀ j < st.s.tasks.length,
    (readInputs st.s (st.s.tasks.getD j default)).2 = false →
    (movedCase st.s (st.s.tasks.getD j default) = true ∧ lastImplementation (st.s.tasks.getD j default) ≠ 0 ∨
      movedRejoins st.s (st.s.tasks.getD j default) = true ∧
        (stepAt (st.s.tasks.getD j default) (firstAttesting (st.s.tasks.getD j default))).2 = true) →
    ((pass st).s.tasks.getD j default).state = TaskRunning ∧
    ((pass st).s.tasks.getD j default).wait = WaitJoin ∧
    (∀ o ∈ (pass st).s.owed, o.task ≠ (st.s.tasks.getD j default).id) ∧
    (∀ f ∈ (pass st).effects.drop st.effects.length,
      (f.kind = EffectOweTask ∨ f.kind = EffectAwaitAgent) → f.owe.task ≠ (st.s.tasks.getD j default).id)

/-- The copy's settle makes a moved task whose join is not ready wait for its join: the return goes through
`returnToJoin` (`LackingRules.JoinWaitedBy`), the rejoin through `rejoinAttester` (`LackingRules.RejoinedBy`), and
neither owes the task anything nor emits a start of it (`LackingRules.OwesNone`). -/
theorem moved_waits_for_join : MovedWaitsForJoin returnLacking := by
  intro st hc hv j hj hr hcase
  obtain ⟨-, hall, -, rest, hrest⟩ := returnLacking_spec st hc
  obtain ⟨-, hRej, -, hJW, hON⟩ := hall j hj
  obtain ⟨hrl, hru⟩ := unready_cases hr
  -- no start of the task among the effects the pass appended
  have heff : ∀ X : Task, Rows.starts X.id (returnLacking st) = Rows.starts X.id st →
      ∀ f ∈ (returnLacking st).effects.drop st.effects.length,
        (f.kind = EffectOweTask ∨ f.kind = EffectAwaitAgent) → f.owe.task ≠ X.id := by
    intro X hs f hf hk heq
    rw [hrest, List.drop_left] at hf
    have h0 : rest.countP (isStart X.id) = 0 := by
      have h := hs
      simp only [Rows.starts, Rows.count, hrest, List.countP_append] at h
      omega
    apply List.countP_eq_zero.1 h0 f hf
    rcases hk with hk | hk <;> simp [isStart, hk, heq]
  rcases hcase with ⟨hm, -⟩ | ⟨hm, hok⟩
  · obtain ⟨hY, hO⟩ := hJW (hrl.trans hm) hv hr
    rw [hY]
    exact ⟨rfl, rfl, hO.2, heff _ hO.1⟩
  · have hO := hON (hru.trans hm) hv hok
    rw [(hRej (hru.trans hm) hv).1 hok]
    exact ⟨rfl, rfl, hO.2, heff _ hO.1⟩

/-! ## Row 5: the start names the missing inputs -/

/-- Each input `t`'s head lacks is an input its read compares that the head does not contain. -/
theorem lackingInputs_mem (s : State) (t : Task) (i : Input) :
    i ∈ lackingInputs s t ↔
      i ∈ (readInputs s t).1 ∧ headOf t.joinedInputs i.key ≠ i.head ∧ t.joinedHead ≠ i.head := by
  unfold lackingInputs
  simp [List.mem_filter, bne_iff_ne]

/-- Main's rule over what a return carries to the start (`workflow/attestation.go:787-808` at 22fa0ba1): where the
implementer to merge; where the pull request moved after the pass, the start says so: its passed head, and that the pull
request's head moved; else no read can serve it, and the start says so: its passed head and that its step has no run in
this generation. -/
def NamesLacking (why : State → Task → Task → FailedInput) : Prop :=
  ∀ s t u,
    (readLacksInput s t = true →
      (why s t u).lacking = lackingInputs s t ∧ (why s t u).unread = false ∧
      (why s t u).movedHead = false ∧ (why s t u).head = u.joinedHead) ∧
    (readLacksInput s t = false → pullMovedAfterPass t = true →
      (why s t u).movedHead = true ∧ (why s t u).unread = false ∧
      (why s t u).lacking = [] ∧ (why s t u).head = u.passedHead) ∧
    (readLacksInput s t = false → pullMovedAfterPass t = false →
      (why s t u).unread = true ∧ (why s t u).movedHead = false ∧
      (why s t u).lacking = [] ∧ (why s t u).head = u.passedHead)

/-- The copy's return names what its head lacks, or that its pull request moved, or that no read can serve it. -/
theorem start_names_lacking : NamesLacking lackingWhy := by
  intro s t u
  refine ⟨fun h => ?_, fun h1 h2 => ?_, fun h1 h2 => ?_⟩
  · unfold lackingWhy; simp only [h, ↓reduceIte]; decide
  · unfold lackingWhy; simp only [h1, h2, Bool.false_eq_true, ↓reduceIte]; decide
  · unfold lackingWhy; simp only [h1, h2, Bool.false_eq_true, ↓reduceIte]; decide

/-! ## Row 7b: no read at a merged gate -/

/-- Main's rule over a merge's gate (`workflow/attestation.go:867-871` at 22fa0ba1, read through `onMain`): the gate
asks no read of a task whose work is on main. Its stepping is the rounds that make done each task whose attestation is
complete, and nothing more. -/
def AsksNoMergedRead (gate : Stepping → Nat → Bool × Stepping) : Prop :=
  ∀ st ti, onMain ((finishAttested st).s.tasks.getD ti default) = true → (gate st ti).2 = finishAttested st

/-- The copy's gate asks no read of merged work. -/
theorem merged_gate_asks_no_read : AsksNoMergedRead mergeAttested := by
  intro st ti h
  rw [mergeAttested_reads]
  dsimp only
  rw [if_pos h]

/-! ## Row 12: nobody is told that merged work failed -/

/-- Main's rule over a revoke `ret` (`workflow/attestation.go:427-436` at 22fa0ba1, `returnable`): where a failure of
the task at `ti`, which implements nothing, names failed inputs and no task verifies, the revoke is: the task waits for
attestation (`waitAttestation`), the tasks that need a failed input whose work is not on main are told its failed head
(`failedTells` over those inputs), and each failed input returns in turn (`returnInputTrace`). An input whose work is on
main is told to nobody. While a task verifies the inputs are held, not returned (`returnAttested_held_trace`). -/
def TellsOffMain (ret : Stepping → Nat → Handoff → Bool × Stepping) : Prop :=
  ∀ st ti c, st.s.attests = true → implements (st.s.tasks.getD ti default) = false →
    attestedInputs st.s (st.s.tasks.getD ti default) (st.s.tasks.getD ti default).«at» ≠ [] →
    failedFor st ti ≠ [] → aTaskVerifies st.s.tasks = false →
    let t := st.s.tasks.getD ti default
    let W := waitAttestation st ti
    (ret st ti c).2 =
      (returnInputTrace (failedTells W t ((failedFor st ti).filter fun id => !onMain (taskOf W.s.tasks id).1)) t
        (rowAt st.s.rows t.id t.«at» (stepAt t t.«at»).1.role) c (failedFor st ti)).2

/-- The copy's revoke tells no one that merged work failed. -/
theorem revoke_tells_off_main : TellsOffMain returnAttested := fun st ti c ha himp hin hf hv =>
  returnAttested_input_trace st ti c ha himp hin hf hv

/-- The tells of a revoke each name a failed input whose work is not on main (the effect-level reading of
`revoke_tells_off_main`, from `input_tells_prefix`). -/
theorem revoke_tells_name_off_main (st : Stepping) (ti : Nat) (c : Handoff)
    (hi : ti < st.s.tasks.length) (ha : st.s.attests = true)
    (himp : implements (st.s.tasks.getD ti default) = false)
    (hin : attestedInputs st.s (st.s.tasks.getD ti default) (st.s.tasks.getD ti default).«at» ≠ [])
    (hf : failedFor st ti ≠ []) :
    ∃ moots inputTells rest,
      (returnAttested st ti c).2.effects = st.effects ++ moots ++ inputTells ++ rest ∧
      (∀ f ∈ moots, f.kind = EffectMoot) ∧
      ∀ f ∈ inputTells, f.kind = EffectTell ∧ ∃ id ∈ failedFor st ti,
        onMain (taskOf (waitAttestation st ti).s.tasks id).1 = false ∧
        f.tell.why = inputHeadWords id st.s.issue "failed"
          (evidenceOf st.s.evidence id (st.s.tasks.getD ti default).id (st.s.tasks.getD ti default).«at»).1.readHead
          (evidenceOf st.s.evidence id (st.s.tasks.getD ti default).id (st.s.tasks.getD ti default).«at»).1.sourceHead
          f.tell.task := by
  obtain ⟨moots, tells, rest, he, hm, -, ht⟩ := input_tells_prefix st ti c hi ha himp hin hf
  refine ⟨moots, tells, rest, he, hm, fun f hfm => ?_⟩
  obtain ⟨hk, id, hid, hw⟩ := ht f hfm
  obtain ⟨hidf, hom⟩ := List.mem_filter.mp hid
  exact ⟨hk, id, hidf, by simpa using hom, hw⟩

/-- info: 'Workflow.Main9982Rules.answers_only_compared' depends on axioms: [propext, Classical.choice, Quot.sound] -/
#guard_msgs in #print axioms answers_only_compared
/-- info: 'Workflow.Main9982Rules.uncompared_read_due' depends on axioms: [propext, Classical.choice, Quot.sound] -/
#guard_msgs in #print axioms uncompared_read_due
/-- info: 'Workflow.Main9982Rules.completion_reads_no_digest' depends on axioms: [propext, Classical.choice, Quot.sound] -/
#guard_msgs in #print axioms completion_reads_no_digest
/-- info: 'Workflow.Main9982Rules.unread_waits_for_join' depends on axioms: [propext, Classical.choice, Quot.sound] -/
#guard_msgs in #print axioms unread_waits_for_join
/-- info: 'Workflow.Main9982Rules.unready_cases' depends on axioms: [propext, Classical.choice, Quot.sound] -/
#guard_msgs in #print axioms unready_cases
/-- info: 'Workflow.Main9982Rules.moved_waits_for_join' depends on axioms: [propext, Classical.choice, Quot.sound] -/
#guard_msgs in #print axioms moved_waits_for_join
/-- info: 'Workflow.Main9982Rules.lackingInputs_mem' depends on axioms: [propext, Classical.choice, Quot.sound] -/
#guard_msgs in #print axioms lackingInputs_mem
/-- info: 'Workflow.Main9982Rules.start_names_lacking' depends on axioms: [propext, Classical.choice, Quot.sound] -/
#guard_msgs in #print axioms start_names_lacking
/-- info: 'Workflow.Main9982Rules.merged_gate_asks_no_read' depends on axioms: [propext, Classical.choice, Quot.sound] -/
#guard_msgs in #print axioms merged_gate_asks_no_read
/-- info: 'Workflow.Main9982Rules.revoke_tells_off_main' depends on axioms: [propext, Classical.choice, Quot.sound] -/
#guard_msgs in #print axioms revoke_tells_off_main
/-- info: 'Workflow.Main9982Rules.revoke_tells_name_off_main' depends on axioms: [propext, Classical.choice, Quot.sound] -/
#guard_msgs in #print axioms revoke_tells_name_off_main

end Main9982Rules

end Workflow
