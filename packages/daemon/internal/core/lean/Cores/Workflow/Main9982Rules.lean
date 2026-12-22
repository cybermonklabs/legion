import Cores.Workflow.UnreadRules
import Cores.Workflow.ProofsReturn
import Cores.Workflow.ProgressRelease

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
  without the read's digest `read:<task>` among the task's joined inputs, on both report outcomes. Fault:
  `Faults/ReadDigestStale.lean`.
- Row 8b (`workflow/attestation.go:1045-1047`): `unread_waits_for_join`: the settle's last pass leaves as it was each
  task whose join is not ready (an input it reads through an attester still runs). Fault:
  `Faults/UnreadJoinUnready.lean`.
- Row 5 (`workflow/attestation.go:787-808`, `lackingInputs` `:830-840`): `start_names_lacking`: the start of a task the
  settle returns names, where its read lacks inputs, its joined head and each input it lacks (`lackingInputs`, each an
  input the read compared that the head does not contain, `lackingInputs_mem`); else its passed head and that it has no
  run. Fault: `Faults/LackingNamesNothing.lean`.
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

/-- The ordinary report has the original rule on every model input, without extra premises. -/
theorem completion_reads_no_digest_ordinary :
    CompletionReadsNoDigest (fun s t place => completionInputs s t place false) := by
  intro s t place
  unfold completionInputs dropDigest
  simp only [joinInputsForReport, reworkReady, Bool.false_and, Bool.not_false, Bool.and_true, Bool.true_or,
    keep_loop, List.filter_filter, Bool.and_assoc, Bool.and_self] <;> rfl

private theorem headOf_absent {l : List Input} {key : String}
    (h : ¬ ∃ x ∈ l, x.key = key) : headOf l key = "" := by
  unfold headOf
  rcases hb : binarySearchFunc l key (fun x k => compare x.key k) with ⟨i, found⟩
  cases found with
  | false => rfl
  | true =>
    have hf := binarySearchFunc_found (x := l) (v := key) (cmp := fun x k => compare x.key k) (by rw [hb])
    rw [hb] at hf
    have hm : l.getD i default ∈ l := by
      rw [List.getD_eq_getElem?_getD, List.getElem?_eq_getElem hf.1]
      exact List.getElem_mem hf.1
    exact (h ⟨l.getD i default, hm, Std.LawfulEqOrd.eq_of_compare hf.2⟩).elim

/-- Filtering `read:` keys preserves a lookup of any other key, whether present or absent. -/
private theorem headOf_dropDigest {t : Task} {key : String}
    (hs : t.joinedInputs.Pairwise (fun a b => a.key < b.key))
    (hk : "read:".toList.isPrefixOf key.toList = false) :
    headOf (dropDigest t).joinedInputs key = headOf t.joinedInputs key := by
  by_cases h : ∃ x ∈ t.joinedInputs, x.key = key
  · obtain ⟨x, hx, rfl⟩ := h
    have hs' : (dropDigest t).joinedInputs.Pairwise (fun a b => a.key < b.key) :=
      List.Pairwise.filter _ hs
    have hx' : x ∈ (dropDigest t).joinedInputs := by
      change x ∈ t.joinedInputs.filter (fun i => !("read:".toList.isPrefixOf i.key.toList))
      exact List.mem_filter.mpr ⟨hx, by simp only [hk, Bool.not_false]⟩
    rw [Progress.headOf_mem hs' hx', Progress.headOf_mem hs hx]
  · have h' : ¬ ∃ x ∈ (dropDigest t).joinedInputs, x.key = key := by
      rintro ⟨x, hx, he⟩
      simp only [dropDigest, List.mem_filter] at hx
      exact h ⟨x, hx.1, he⟩
    rw [headOf_absent h', headOf_absent h]

private theorem taskOf_noReadKey {tasks : List Task}
    (h : ∀ u ∈ tasks, "read:".toList.isPrefixOf u.id.toList = false) (id : String) :
    "read:".toList.isPrefixOf (taskOf tasks id).1.id.toList = false := by
  unfold taskOf
  rcases hi : taskIndex tasks id with ⟨i, ok⟩
  cases ok with
  | false => rfl
  | true =>
    have hm := (C5Frames.taskIndex_found (l := tasks) (id := id) (by rw [hi])).2.1
    rw [hi] at hm
    exact h _ hm

private theorem joinInputsForReport_dropDigest (tasks : List Task) (t : Task)
    (hs : t.joinedInputs.Pairwise (fun a b => a.key < b.key))
    (hr : ∀ id, reworkReady (dropDigest t) (taskOf tasks id).1 true = reworkReady t (taskOf tasks id).1 true) :
    joinInputsForReport tasks (dropDigest t) true = joinInputsForReport tasks t true := by
  have hn : (dropDigest t).needs = t.needs := rfl
  have hi : implementationInputs tasks (dropDigest t) = implementationInputs tasks t := rfl
  unfold joinInputsForReport
  simp only [hn, hi]
  try dsimp only
  congr 2
  apply forIn_congr_body
  intro id acc
  have hw : headOf (dropDigest t).joinedInputs ("work:" ++ id) = headOf t.joinedInputs ("work:" ++ id) :=
    headOf_dropDigest hs (by rw [String.toList_append] <;> rfl)
  have hrid := hr id
  rcases htask : taskOf tasks id with ⟨need, ok⟩
  rw [htask] at hrid
  try dsimp only at hrid ⊢
  simp only [hrid, hw]

/-- Completion inputs do not read `read:` metadata. A failing report also looks up a possibly reworking
input by task ID, so that ID must not begin with the reserved `read:` prefix: on arbitrary model inputs,
otherwise deleting metadata could delete the entry used to decide readiness. The other lookup begins
with `work:` and cannot collide. Both lookups use binary search, so their list must be sorted by key. -/
theorem completion_reads_no_digest (s : State) (t : Task) (place : Int64) (fails : Bool)
    (h : fails = true → t.joinedInputs.Pairwise (fun a b => a.key < b.key) ∧
      ∀ u ∈ s.tasks, "read:".toList.isPrefixOf u.id.toList = false) :
    completionInputs s t place fails = completionInputs s (dropDigest t) place fails := by
  cases fails with
  | false => exact completion_reads_no_digest_ordinary s t place
  | true =>
    obtain ⟨hs, hkeys⟩ := h rfl
    have hr (id : String) :
        reworkReady (dropDigest t) (taskOf s.tasks id).1 true = reworkReady t (taskOf s.tasks id).1 true := by
      unfold reworkReady
      rw [headOf_dropDigest hs (taskOf_noReadKey hkeys id)]
    have hj := joinInputsForReport_dropDigest s.tasks t hs hr
    have hi : implements (dropDigest t) = implements t := rfl
    have ha : attestedInputs s (dropDigest t) place = attestedInputs s t place := rfl
    have hid : (dropDigest t).id = t.id := rfl
    have hf : (dropDigest t).joinedInputs =
        t.joinedInputs.filter (fun i => !("read:".toList.isPrefixOf i.key.toList)) := rfl
    unfold completionInputs
    simp only [hi, hj, ha, hid, hr, hf, keep_loop, List.filter_filter, Bool.and_assoc, Bool.and_self] <;> rfl

/-! ## Row 8b: the join-ready check -/

/-- Main's rule over a settle pass (`workflow/attestation.go:1045-1047` at 22fa0ba1): from every stepping whose tasks
keep the rows' contract, each task whose join is not ready (an input it reads, directly or through a task that
implements nothing, is not passed) is left as it was: no read of it can be asked yet, so it is neither returned nor
rejoined. -/
def WaitsWhileJoinUnready (pass : Stepping → Stepping) : Prop :=
  ∀ st : Stepping, Contract st.s → ∀ j < st.s.tasks.length, (readInputs st.s (st.s.tasks.getD j default)).2 = false →
    (pass st).s.tasks.getD j default = st.s.tasks.getD j default

/-- A task whose join is not ready is neither returned nor rejoined by the settle's last pass. -/
theorem unready_not_returned {s : State} {t : Task} (hr : (readInputs s t).2 = false) :
    returnsLacking s t = false ∧ rejoinsUnread s t = false := by
  have hs : readStands s t = false := by
    unfold readStands
    simp [hr]
  have hu : unreadable s t = false := by
    unfold unreadable
    simp [hr]
  have hl : readLacksInput s t = false := by
    unfold readLacksInput
    simp [hs]
  have hm : passMoved s t = false := by
    unfold passMoved
    simp [hs]
  constructor
  · unfold returnsLacking
    simp [hl, hu, hm]
  · unfold rejoinsUnread
    simp [hu, hm]

/-- The copy's settle waits for a task's join. -/
theorem unread_waits_for_join : WaitsWhileJoinUnready returnLacking := by
  intro st hc j hj hr
  obtain ⟨hrl, hru⟩ := unready_not_returned hr
  exact ((returnLacking_spec st hc).2.1 j hj).2.2 hrl hru

/-! ## Row 5: the start names the missing inputs -/

/-- Each input `t`'s head lacks is an input its read compares that the head does not contain. -/
theorem lackingInputs_mem (s : State) (t : Task) (i : Input) :
    i ∈ lackingInputs s t ↔
      i ∈ (readInputs s t).1 ∧ headOf t.joinedInputs i.key ≠ i.head ∧ t.joinedHead ≠ i.head := by
  unfold lackingInputs
  simp [List.mem_filter, bne_iff_ne]

/-- Main's rule over what a return carries to the start (`workflow/attestation.go:787-808` at 22fa0ba1): where the
task's read lacks inputs, its joined head and each input it lacks (`lackingInputs`), which the start names for its
implementer to merge; else, where its pass did not go stale (`passMoved`), no read can serve it, and the start
says so: its passed head and that its step has no run in this generation. -/
def NamesLacking (why : State → Task → Task → FailedInput) : Prop :=
  ∀ s t u,
    (readLacksInput s t = true →
      (why s t u).lacking = lackingInputs s t ∧ (why s t u).unread = false ∧ (why s t u).head = u.joinedHead) ∧
    (readLacksInput s t = false → passMoved s t = false →
      (why s t u).unread = true ∧ (why s t u).lacking = [] ∧ (why s t u).head = u.passedHead)

/-- The copy's return names what its head lacks. -/
theorem start_names_lacking : NamesLacking lackingWhy := by
  intro s t u
  refine ⟨fun h => ?_, fun h hm => ?_⟩
  · unfold lackingWhy
    simp only [h, ↓reduceIte]
    refine ⟨?_, ?_, ?_⟩ <;> first | trivial | rfl
  · unfold lackingWhy
    simp only [h, hm, Bool.false_eq_true, ↓reduceIte]
    refine ⟨?_, ?_, ?_⟩ <;> first | trivial | rfl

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
/-- info: 'Workflow.Main9982Rules.completion_reads_no_digest_ordinary' depends on axioms: [propext, Classical.choice, Quot.sound] -/
#guard_msgs in #print axioms completion_reads_no_digest_ordinary
/-- info: 'Workflow.Main9982Rules.completion_reads_no_digest' depends on axioms: [propext, Classical.choice, Quot.sound] -/
#guard_msgs in #print axioms completion_reads_no_digest
/-- info: 'Workflow.Main9982Rules.unread_waits_for_join' depends on axioms: [propext, Classical.choice, Quot.sound] -/
#guard_msgs in #print axioms unread_waits_for_join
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
