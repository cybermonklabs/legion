import Cores.Workflow.SettleAttest
import Cores.Workflow.SettleKeeps

/-!
# The passes of a `Settle`, in the order doc.go gives them

doc.go "A Settle at time t" (lines 671-695): the attestations settle; then each open run that is over ends; then each
carried join is made again; then the return pass returns or rejoins each task the settle cannot read or whose read
lacks an input. `settle_passes` states that a `Settle` is these passes in this order, each one from the stepping the
one before it left: `AttestationsSettled` (what `settle_moves` states, keeping the time, the open runs and the
settings), `RunsEnded`, `JoinedAgain` and `returnLacking`. LEGION's decision of 2026-12-17 22:45Z (INFRA-3570 R29,
R41) removed the pass between the run end and the joins that released each task held for its children at its retro,
and the lingering tree that stopped the joins: no task is held for its children and no tree lingers.
-/

namespace Workflow

namespace SettlePasses

open SettleRules SettleKeeps

set_option linter.unusedSimpArgs false

/-- doc.go's first pass from `st`: the settle of the attestations, as `settle_moves` states it, keeping the event's
time, the open runs and the settings the later passes read. Each task does what its rule says (`AttestRule`): made
done where its attestation is complete, sent back to its first attesting place, or moved on; and the pass is the chain
of its tasks' steps from the tasks the rounds leave (`SettleAttest.SettleStep`). Restated with `settle_moves` to
LEGION's decision of 2026-12-17 22:45Z (INFRA-3570 R41): no tree lingers, so neither the idle case nor the rule reads
whether it lingers. -/
def AttestationsSettled (st A : Stepping) : Prop :=
  SettleKeeps.Kept st A ∧
  (st.s.attests = false → A = st) ∧
  A.s.applied = st.s.applied ∧ A.s.movedAt = st.s.movedAt ∧ A.s.tasks.map (·.id) = st.s.tasks.map (·.id) ∧
  ∃ m, A.effects = st.effects ++ m ∧
    (∀ j, A.s.tasks.getD j default = st.s.tasks.getD j default ∨
         A.s.tasks.getD j default = { st.s.tasks.getD j default with state := TaskDone, wait := "" } ∨
         (((st.s.tasks.getD j default).wait = WaitAttestation ∨ implements (st.s.tasks.getD j default) = false) ∧
          ((A.s.tasks.getD j default).wait = WaitAttestation ∨
           ∃ f ∈ m, (f.kind = EffectEndStep ∧ f.step.task = (st.s.tasks.getD j default).id) ∨
                    (f.kind = EffectJoin ∧ f.join.task = (st.s.tasks.getD j default).id)))) ∧
    (st.s.attests = true →
      (∀ j, j < st.s.tasks.length → SettleAttest.AttestRule st j (A.s.tasks.getD j default) m) ∧
      SettleAttest.SettleChain st A)

/-- The settle that does nothing does not settle `completeCase`: its passed task's attestation is complete, and the
rule makes it done. -/
theorem identity_does_not_settle :
    ¬ AttestationsSettled SettleAttest.completeCase SettleAttest.completeCase := by
  rintro ⟨-, -, -, -, -, m, -, -, hr⟩
  have hA := ((hr rfl).1 0 (by decide)).1 rfl (by decide +kernel)
  have h1 := congrArg Task.state hA
  exact absurd h1 (by decide)

/--
info: 'Workflow.SettlePasses.identity_does_not_settle' depends on axioms: [propext, Classical.choice, Quot.sound]
-/
#guard_msgs in #print axioms identity_does_not_settle

/-! ## A pass only adds effects -/

theorem output_prefix {next : State} {last : Core.EffectID} {ra : List AgentOccupant} {pre suffix : List Effect}
    {s' : State} {effs : List Effect} (h : EntryOutput next last ra pre suffix s' effs) :
    ∃ l, effs.map unId = pre.map unId ++ l := by
  rw [h.2]
  exact ⟨(stamped last suffix).map unId, List.map_append⟩

theorem prefix_trans {a b c : List Effect} (h1 : ∃ l, b.map unId = a.map unId ++ l)
    (h2 : ∃ l, c.map unId = b.map unId ++ l) : ∃ l, c.map unId = a.map unId ++ l := by
  obtain ⟨l1, h1⟩ := h1
  obtain ⟨l2, h2⟩ := h2
  exact ⟨l1 ++ l2, by rw [h2, h1, List.append_assoc]⟩

theorem prefix_append (a l : List Effect) : ∃ m, (a ++ l).map unId = a.map unId ++ m :=
  ⟨l.map unId, List.map_append⟩

theorem prefix_of_out {B pre effs : List Effect} (hp : B <+: pre) (h : ∃ l, effs.map unId = pre.map unId ++ l) :
    ∃ l, effs.map unId = B.map unId ++ l := by
  obtain ⟨t, rfl⟩ := hp
  obtain ⟨l, hl⟩ := h
  exact ⟨t.map unId ++ l, by rw [hl, List.map_append, List.append_assoc]⟩

theorem by_prop {P Q R G : Prop} (h1 : P → Q) (h2 : ¬ P → R) (hq : Q → G) (hr : R → G) : G :=
  (Classical.em P).elim (fun p => hq (h1 p)) (fun p => hr (h2 p))

theorem by_bool {b : Bool} {Q R G : Prop} (h1 : b = true → Q) (h2 : b = false → R) (hq : Q → G) (hr : R → G) :
    G := by
  cases b
  · exact hr (h2 rfl)
  · exact hq (h1 rfl)

/-- An entry only adds effects to its stepping's. -/
theorem Entry.prefix {B : Stepping} {i : Nat} {T' : Task} {mb : Bool} {c : Handoff} {reason : String}
    {ended : Notice} {suffix : List Effect} {s' : State} {effs : List Effect}
    (h : Entry B i T' mb c reason ended suffix s' effs) : ∃ l, effs.map unId = B.effects.map unId ++ l := by
  unfold Entry at h
  dsimp only at h
  obtain ⟨h1, h2, h3, h4, h5⟩ := h
  by_cases ha : (stepAt T' T'.«at»).1.phase = Accepting
  · exact prefix_of_out (by simp [List.prefix_append]) (output_prefix (h1 ha))
  · refine by_prop (h2 ha)
      (fun hb => And.intro (h3 ha hb) (And.intro (h4 ha hb) (h5 ha hb)))
      (fun ho => prefix_of_out (by simp [List.prefix_append]) (output_prefix ho)) (fun hr => ?_)
    obtain ⟨i5, i6, i7⟩ := hr
    refine by_bool i5 (fun ht => And.intro (i6 ht) (i7 ht))
      (fun ho => prefix_of_out (by simp [List.prefix_append]) (output_prefix ho)) (fun hr => ?_)
    obtain ⟨j6, j7⟩ := hr
    exact by_bool j6 j7 (fun ho => prefix_of_out (by simp [List.prefix_append]) (output_prefix ho))
      (fun ho => prefix_of_out (by simp [List.prefix_append]) (output_prefix ho))

/-- The later passes' effects and owed tasks are the run end's after the first pass's, then the carried joins.
Restated to LEGION's decision of 2026-12-17 22:45Z (INFRA-3570 R29, R41): no release pass stands between the run end
and the joins and no lingering tree stops the joins, so no premise names a task held at its retro or the linger. -/
theorem later_effects {A B C : Stepping} (hB : RunsEnded none A B) (hC : JoinedAgain B C) :
    C.effects = A.effects ++ (runEnds A.s A.effects none).1 ++ numbered B.s.lastEffect (carriedJoins A.s.tasks) ∧
      C.s.owed = (runEnds A.s A.effects none).2.1 := by
  have hBt : B.s.tasks = A.s.tasks := by rw [hB]
  rw [hC]
  refine ⟨?_, ?_⟩
  · show B.effects ++ numbered B.s.lastEffect (carriedJoins B.s.tasks) = _
    rw [hBt]
    rw [hB]
  · show B.s.owed = _
    rw [hB]

/-- The later passes keep whether the plan attests as the first pass left it. Restated to LEGION's decision of
2026-12-17 22:45Z (INFRA-3570 R29, R41): no release pass stands between the run end and the joins and no lingering
tree stops the joins, so no premise names a task held at its retro or the linger. -/
theorem later_attests {A B C : Stepping} (hB : RunsEnded none A B) (hC : JoinedAgain B C) :
    C.s.attests = A.s.attests := by
  rw [hC]
  show B.s.attests = A.s.attests
  rw [hB]

/-! ### Fixtures -/

/-- On a plan that attests, task `a` runs at its implementing place 1 and waits for its attestation, its implementer's
row there completed with a pass, and an open run of that place; task `c` runs at its testing place waiting for a join
a re-admission carried (as `Daemon.WorkflowWitnesses.settleState`). Restated to LEGION's decision of 2026-12-17 22:45Z
(INFRA-3570 R29): `a` was held for its children at its retro, which no task is any longer; it now reaches its retro by
the attestation settle's move instead of by the release. -/
def settleState : State := { (default : State) with
  issue := "L-7", tree := "L-1", generation := 3, owner := "L-1/architect", lastEffect := 4, attests := true,
  tasks := [
    { (default : Task) with
      id := "a", «at» := 1, state := TaskRunning, wait := WaitAttestation,
      line := [lineStep Implementing Implementer "i" true, lineStep Retro Implementer "i"] },
    { (default : Task) with
      id := "c", «at» := 1, state := TaskRunning, wait := WaitJoin, joinUnqueued := true, joinAttempt := 2,
      line := [lineStep Testing Tester "t"] }],
  rows := [{ (default : Row) with task := "a", place := 1, role := Implementer, completed := 1, verdict := VerdictPass }],
  openRuns := [
    { generation := 3, task := "a", place := 1, role := Implementer, claim := "i", entry := 1, retroOpen := false }] }

end SettlePasses

open SettleRules SettleKeeps SettlePasses

/-! ## A `Settle` -/

/--
doc.go "A Settle at time t": the attestations settle (`AttestationsSettled`: what `settle_moves` states, keeping the
event's time, `OpenRuns` and the settings); then each open run that is over ends, in `OpenRuns`' order
(`RunsEnded`); then each carried join is made again (`JoinedAgain`); then each task whose own head's read lacks an
input, and each task that implements, passed or at the merge's gate, no run of which stands at its place in the
current generation (LEGION's decisions of 2026-12-17 06:33Z and 08:05Z), returns to its last implementation step, and
each such passed task that implements nothing is rejoined (08:05Z) (`returnLacking`, whose rule
`LackingRules.returnLacking_spec` states). Each pass works on the stepping the pass before it left, and the `Settle`'s
state and effects are the last one's. Restated to LEGION's decision of 2026-12-17 22:45Z (INFRA-3570 R29, R41): the
pass that released each task held for its children at its retro, or at its merge on the line of the retro beside the
merge, is gone with the hold, and no lingering tree stops the joins.

`hN` is the input's distinct-task-ids contract, as `settle_moves` takes it: the step finds a task by its id.
-/
theorem settle_passes (s : State) (t : Core.Time) (hN : (s.tasks.map (·.id)).Nodup) :
    ∃ A B C : Stepping,
      AttestationsSettled { s, effects := [], «at» := t } A ∧ RunsEnded none A B ∧ JoinedAgain B C ∧
        settle s t = ((returnLacking C).s, (returnLacking C).effects) := by
  have hK := SettleKeeps.Kept.settleAttestations (SettleKeeps.Kept.refl { s, effects := [], «at» := t })
  obtain ⟨h1, h2, h3, h4, m, h5, h6⟩ := settle_moves { s, effects := [], «at» := t } hN
  exact ⟨_, _, _, ⟨hK, h1, h2, h3, h4, m, h5, h6⟩, runsEnded_endOverRuns _ none, joinedAgain_joinCarried _, rfl⟩

/-- `settle_passes` over a step function `f`: doc.go "A Settle at time t", at every input with distinct task ids and
every event of kind `Settle`, whatever its other fields, `f`'s answer to it is the passes in their order from the
event's time, the run end ending only the runs that are over. Restated with `settle_passes` to LEGION's decision of
2026-12-17 22:45Z (INFRA-3570 R29, R41): no release pass, and no lingering tree. -/
def SettlePassesAt (f : State → Event → State × List Effect) : Prop :=
  ∀ (s : State) (e : Event), e.kind = EventSettle → (s.tasks.map (·.id)).Nodup →
    ∃ A B C : Stepping,
      AttestationsSettled { s, effects := [], «at» := e.«at» } A ∧ RunsEnded none A B ∧ JoinedAgain B C ∧
        f s e = ((returnLacking C).s, (returnLacking C).effects)

/-- `SettlePassesAt` read at `NewSettle t`. Restated with `SettlePassesAt` to LEGION's decision of 2026-12-17 22:45Z:
no release pass. -/
theorem SettlePassesAt.at_newSettle {f : State → Event → State × List Effect} (h : SettlePassesAt f) (s : State)
    (t : Core.Time) (hN : (s.tasks.map (·.id)).Nodup) :
    ∃ A B C : Stepping,
      AttestationsSettled { s, effects := [], «at» := t } A ∧ RunsEnded none A B ∧ JoinedAgain B C ∧
        f s (NewSettle t) = ((returnLacking C).s, (returnLacking C).effects) :=
  h s (NewSettle t) rfl hN

theorem step_settle_at (s : State) (t : Core.Time) : step s (NewSettle t) = settle s t := by
  simp [step, NewSettle, EventSettle, EventReport, EventDelivered, EventPullRequest, EventAgentAvailable,
    EventAwaitAgent]

/-- The copy's `step` answers every event of kind `Settle` with `settle` at the event's time, reading no other field. -/
theorem step_settle_kind {s : State} {e : Event} (he : e.kind = EventSettle) : step s e = settle s e.«at» := by
  simp [step, he, EventSettle, EventReport, EventDelivered, EventPullRequest, EventAgentAvailable, EventAwaitAgent]

/-- The copy's `step` meets `SettlePassesAt`. -/
theorem settle_passes_step : SettlePassesAt step := fun s e he hN => by
  obtain ⟨A, B, C, hA, hB, hC, hS⟩ := settle_passes s e.«at» hN
  exact ⟨A, B, C, hA, hB, hC, (step_settle_kind he).trans hS⟩

/-- The return pass changes nothing where the plan does not attest. -/
theorem returnLacking_not_attests {st : Stepping} (h : st.s.attests = false) : returnLacking st = st := by
  rw [returnLacking_eq]
  simp [h]

/-- The return pass takes no task that neither passed nor runs, and rejoins none. -/
theorem returnsLacking_state {s : State} {t : Task} (hp : t.state ≠ TaskPassed) (hr : t.state ≠ TaskRunning) :
    returnsLacking s t = false ∧ rejoinsUnread s t = false := by
  have h1 : (t.state == TaskPassed) = false := by simpa using hp
  have h2 : (t.state == TaskRunning) = false := by simpa using hr
  unfold returnsLacking rejoinsUnread
  simp [h1, h2]

/-- A task that reads no implementation input holds every attestation head its read must hold. -/
theorem containsAttestationHeads_of_noInputs {s : State} {t : Task} (h : implementationInputs s.tasks t = []) :
    containsAttestationHeads s t = true := by
  have hfold : ∀ l : List Attestation,
      List.foldl (fun (_ : Option Bool × Unit) (_ : Attestation) => ((none : Option Bool), ())) (none, ()) l =
        (none, ()) := by
    intro l
    induction l with
    | nil => rfl
    | cons _ _ ih => simpa using ih
  unfold containsAttestationHeads
  simp [h, hfold]

/-- A task that reads no implementation input needs no attestation head. -/
theorem neededAttestationHeads_of_noInputs {s : State} {t : Task} (h : implementationInputs s.tasks t = []) :
    neededAttestationHeads s t = [] := by
  have hfold : ∀ l : List Attestation, List.foldl (fun (b : List Input) (_ : Attestation) => b) [] l = [] := by
    intro l
    induction l with
    | nil => rfl
    | cons _ _ ih => simpa using ih
  unfold neededAttestationHeads
  simp [h, hfold]

/-- For a task that reads no implementation input, a read of its own head stands for the inputs it needs now where it
covered the joined head and compared the inputs its join takes now, which are ready. -/
theorem readStands_of_noInputs {s : State} {t : Task} (h : implementationInputs s.tasks t = [])
    (hc : ownHeadCovered t = true) (hk : t.readComparedKnown = true) (hj : (joinInputs s.tasks t).2 = true)
    (he : t.readCompared = (joinInputs s.tasks t).1) : readStands s t = true := by
  unfold readStands readInputs
  rw [neededAttestationHeads_of_noInputs h]
  generalize joinInputs s.tasks t = p at hj he ⊢
  obtain ⟨i, r⟩ := p
  dsimp only at hj he
  subst hj
  simp [hc, hk, he]

/-- The return pass takes a task whose own current head's read stands for the inputs it needs now (`readStands`,
main's `ReadStands` at cybermonklabs/legion#9982's 22fa0ba1), whose join is current and that reads no implementation
input neither back nor to a rejoin: its read lacks nothing, and it can be read. Restated at LEGION's decisions of
2026-12-17 06:33Z and 08:05Z, which return or rejoin a task no read of whose head stands where its read is due and
cannot be asked. -/
theorem returnsLacking_read {s : State} {t : Task} (hc : readStands s t = true)
    (hj : joinedCurrent s.tasks t = true) (hi : implementationInputs s.tasks t = []) :
    returnsLacking s t = false ∧ rejoinsUnread s t = false := by
  have hl : readLacksInput s t = false := by
    unfold readLacksInput
    simp [hj, containsAttestationHeads_of_noInputs hi]
  have hu : unreadable s t = false := by
    unfold unreadable
    simp [hc]
  unfold returnsLacking rejoinsUnread
  simp [hl, hu]

/-- The return pass changes nothing where it returns and rejoins no task. -/
theorem returnLacking_none {st : Stepping}
    (h : ∀ t ∈ st.s.tasks, returnsLacking st.s t = false ∧ rejoinsUnread st.s t = false) :
    returnLacking st = st := by
  rw [returnLacking_eq]
  split
  · rfl
  · refine forIn_invariant_mem st.s.tasks st _ (fun p => p = st) rfl ?_
    intro t ht p hp
    subst hp
    simp only [lackingStep, (h t ht).1, (h t ht).2, Bool.false_and, Bool.false_eq_true, ↓reduceIte]
    rfl

/-- The return pass changes nothing where each task's own current head's read stands for the inputs it needs now (it
covered the joined head and compared the inputs the task's join takes now, main's `ReadStands` at 22fa0ba1), its join
is current and it reads no implementation input, or it neither passed nor waits for attestation. -/
theorem returnLacking_read {st : Stepping}
    (h : ∀ t ∈ st.s.tasks, (ownHeadCovered t = true ∧ t.readComparedKnown = true ∧
      t.readCompared = (joinInputs st.s.tasks t).1 ∧ joinedCurrent st.s.tasks t = true ∧
      implementationInputs st.s.tasks t = []) ∨
      t.state ≠ TaskPassed ∧ (t.state ≠ TaskRunning ∨ t.wait ≠ WaitAttestation)) :
    returnLacking st = st := by
  refine returnLacking_none fun t ht => ?_
  rcases h t ht with ⟨hc, hk, he, hj, hi⟩ | ⟨hp, hw⟩
  · have hready : (joinInputs st.s.tasks t).2 = true := by
      have hj' := hj
      unfold joinedCurrent at hj'
      generalize joinInputs st.s.tasks t = p at hj' ⊢
      obtain ⟨i, r⟩ := p
      cases r
      · simp at hj'
      · rfl
    exact returnsLacking_read (readStands_of_noInputs hi hc hk hready he) hj hi
  · have h1 : (t.state == TaskPassed) = false := by simpa using hp
    have h2 : (t.state == TaskRunning && t.wait == WaitAttestation) = false := by
      rcases hw with hw | hw
      · simp [show (t.state == TaskRunning) = false by simpa using hw]
      · simp [show (t.wait == WaitAttestation) = false by simpa using hw]
    have h3 : (t.state == TaskRunning && t.wait == WaitAttestation && merges t) = false := by
      rw [h2, Bool.false_and]
    constructor
    · unfold returnsLacking
      simp [h1, h3]
    · unfold rejoinsUnread
      simp [h1, h3]

/-- A `Settle` of `settleState`: the attestation settle moves `a` on, as its row's work stands and no merge's gate is
read: its retro, place 2, is owed and opened, the phase-finished notice told and its step ended passed; the run of its
implementing place is over, as `a` no longer stands in that step, and leaves `OpenRuns` without a second end, the
move having ended it; then `c` is joined again at its attempt 2, Carried. Restated to LEGION's decision of
2026-12-17 22:45Z (INFRA-3570 R29): `a` was held for its children at its retro and released by the release pass, which
is gone; it now reaches its retro by the attestation settle's move. -/
theorem settle_passes_coverage :
    (settleState.tasks.map (·.id)).Nodup ∧
    SettleAttest.MovesOn settleState (settleState.tasks.getD 0 default) ∧
    ¬ SettleAttest.GateRead (settleState.tasks.getD 0 default) ∧
    RunOver settleState none (settleState.openRuns.getD 0 default) ∧
    JoinsAgain (settleState.tasks.getD 1 default) ∧
    let out := step settleState (NewSettle 300)
    out.2.map (·.kind) = [EffectOweTask, EffectOpen, EffectNotice, EffectEndStep, EffectJoin] ∧
    (out.2.getD 0 default).owe.task = "a" ∧ (out.2.getD 0 default).owe.place = 2 ∧
    (out.2.getD 3 default).step.task = "a" ∧ (out.2.getD 3 default).step.place = 1 ∧
    (out.2.getD 3 default).step.result = ResultPassed ∧
    (out.2.getD 4 default).join.task = "c" ∧ (out.2.getD 4 default).join.attempt = 2 ∧
    (out.2.getD 4 default).join.carried = true ∧
    (out.1.tasks.getD 0 default).state = TaskRunning ∧ (out.1.tasks.getD 0 default).«at» = 2 ∧
    (out.1.tasks.getD 1 default).joinUnqueued = false ∧ out.1.openRuns = [] := by
  decide +kernel

/-- info: 'Workflow.settle_passes' depends on axioms: [propext, Classical.choice, Quot.sound] -/
#guard_msgs in #print axioms settle_passes
/-- info: 'Workflow.settle_passes_coverage' depends on axioms: [propext, Classical.choice, Quot.sound] -/
#guard_msgs in #print axioms settle_passes_coverage
/-- info: 'Workflow.SettlePasses.later_effects' depends on axioms: [propext, Classical.choice, Quot.sound] -/
#guard_msgs in #print axioms later_effects
/-- info: 'Workflow.step_settle_at' depends on axioms: [propext, Classical.choice, Quot.sound] -/
#guard_msgs in #print axioms step_settle_at
/-- info: 'Workflow.step_settle_kind' depends on axioms: [propext, Classical.choice, Quot.sound] -/
#guard_msgs in #print axioms step_settle_kind
/-- info: 'Workflow.SettlePassesAt.at_newSettle' depends on axioms: [propext, Classical.choice, Quot.sound] -/
#guard_msgs in #print axioms SettlePassesAt.at_newSettle
/-- info: 'Workflow.settle_passes_step' depends on axioms: [propext, Classical.choice, Quot.sound] -/
#guard_msgs in #print axioms settle_passes_step

namespace Acceptance.Settle

open SettlePasses

/-- `AttestationsSettled` holds `settle_moves`' relation. -/
theorem moves_of_settled {st A : Stepping} (h : AttestationsSettled st A) : MovesBody st A := h.2

/-- The copy's settle of the attestations meets `AttestationsSettled`. -/
theorem copy_settled (st : Stepping) (hN : (st.s.tasks.map (·.id)).Nodup) :
    AttestationsSettled st (settleAttestations st) :=
  ⟨SettleKeeps.Kept.settleAttestations (SettleKeeps.Kept.refl st), settle_moves st hN⟩

/--
info: 'Workflow.Acceptance.Settle.moves_of_settled' depends on axioms: [propext, Classical.choice, Quot.sound]
-/
#guard_msgs in #print axioms moves_of_settled
/--
info: 'Workflow.Acceptance.Settle.copy_settled' depends on axioms: [propext, Classical.choice, Quot.sound]
-/
#guard_msgs in #print axioms copy_settled

end Acceptance.Settle

end Workflow
