import Cores.Workflow.SettleAttest
import Cores.Workflow.SettleKeeps
import Cores.Workflow.SignOffRules
import Cores.Workflow.SettleFixpoint

/-!
# The five passes of a `Settle`

Release waits for a verifier (`VerifyingReleased`), then repeat each round's sign-off and attestation passes
(`AttestationsRepeated`). End runs that are over (`RunsEnded`), rejoin carried waits (`JoinedAgain`), then
return tasks whose own head lacks an input (`returnLacking`). Each pass starts from the preceding output.

`copy_repeated` shows the model meets the round relation; `AttestationsRepeated.is_the_copy` shows the
relation fixes the model's result.
-/

namespace Workflow

namespace SettlePasses

open SettleRules SettleKeeps

set_option linter.unusedSimpArgs false

/-- doc.go "A Settle at time t", its first pass: where no task verifies, each task that waits for a verifying waits
again as it did before the hold, a running task for its attestation and a passed one for nothing (`releaseVerifying`;
LEGION's ruling (a)), so the passes after it do what the verifying held back. -/
def VerifyingReleased (st R : Stepping) : Prop := R = releaseVerifying st
/-- One pass of doc.go's pass after the release from `st`: the settle's pass of the attestations, as `settle_moves`
states it (`Acceptance.Settle.MovesBody`, its statement word for word), keeping the event's time, the open runs and the
settings the later passes read. Each task does what its rule says (`AttestRule`): made done where its attestation is
complete, sent back to its first attesting place or, while a task verifies, held waiting for that verifying
(`verifyingHeld`), or moved on; and the pass is the chain of its tasks' steps from the tasks the rounds leave
(`SettleAttest.SettleStep`). -/
def AttestationsSettled (st A : Stepping) : Prop :=
  SettleKeeps.Kept st A ∧ Acceptance.Settle.MovesBody st A

/-- One pass of the copy's settle meets `AttestationsSettled`. -/
theorem pass_settled (st : Stepping) (hN : (st.s.tasks.map (·.id)).Nodup) :
    AttestationsSettled st (settlePass st) :=
  ⟨SettleKeeps.Kept.settlePass (SettleKeeps.Kept.refl st), settle_moves st hN⟩

/-- One round of the attestations settle from `st` (`attestRound`): the owner's sign-off pass
(`SignOffRules.SignOffsSettled`), then the pass of the attestations (`AttestationsSettled`) from the stepping the
sign-off pass left, `A` the last; keeping what `SettleKeeps.Kept` names and the tasks' ids. -/
def RoundSettled (st A : Stepping) : Prop :=
  SettleKeeps.Kept st A ∧ A.s.tasks.map (·.id) = st.s.tasks.map (·.id) ∧
    ∃ P, SignOffRules.SignOffsSettled st P ∧ AttestationsSettled P A

/-- One round of the copy's settle meets `RoundSettled`. -/
theorem round_settled (st : Stepping) (hN : (st.s.tasks.map (·.id)).Nodup) : RoundSettled st (attestRound st) := by
  have hSN : ((settleSignOffs st).s.tasks.map (·.id)).Nodup := by
    rw [SignOffRest.settleSignOffs_ids st hN]; exact hN
  exact ⟨SettleKeeps.Kept.settlePass (SettleKeeps.Kept.settleSignOffs (SettleKeeps.Kept.refl st)),
    SignOffRest.attestRound_ids st hN, settleSignOffs st, SignOffRules.signOffs_settled st hN, pass_settled _ hSN⟩

/-- The attestations settle from `st`: a chain of rounds, each `RoundSettled` and each changing something, at most one
more than the tasks, ending at `A`, where one more round changes nothing. -/
def AttestationsRepeated (st A : Stepping) : Prop :=
  ∃ (k : Nat) (X : Nat → Stepping), k ≤ st.s.tasks.length + 1 ∧ X 0 = st ∧ X k = A ∧
    (∀ i, i < k → RoundSettled (X i) (X (i + 1)) ∧ X (i + 1) ≠ X i) ∧ RoundSettled A A

/-- The copy's settle of the attestations meets `AttestationsRepeated` (`SettleFixpoint.settle_repeats`). -/
theorem copy_repeated (st : Stepping) (hN : (st.s.tasks.map (·.id)).Nodup) :
    AttestationsRepeated st (settleAttestations st) := by
  obtain ⟨k, hk, he, hne, hfix⟩ := SettleFixpoint.settle_repeats st hN
  refine ⟨k, fun i => SettleRepeat.rounds i st, hk, rfl, he.symm, fun i hi => ⟨?_, hne i hi⟩, ?_⟩
  · show RoundSettled (SettleRepeat.rounds i st) (SettleRepeat.rounds (i + 1) st)
    rw [SettleRepeat.rounds_succ']
    exact round_settled _ (SettleFixpoint.rounds_ids i st hN).1
  · have h := round_settled (SettleRepeat.rounds k st) (SettleFixpoint.rounds_ids k st hN).1
    rw [hfix] at h
    rw [he]
    exact h

/-- A relation each round's input stands in to its output, reflexive and transitive, holds from
`AttestationsRepeated`'s input to its output. -/
theorem AttestationsRepeated.rel {st A : Stepping} (h : AttestationsRepeated st A) (P : Stepping → Stepping → Prop)
    (hrefl : ∀ x, P x x) (htrans : ∀ a b c, P a b → P b c → P a c)
    (hstep : ∀ x y, RoundSettled x y → P x y) : P st A := by
  obtain ⟨k, X, -, h0, hk, hs, -⟩ := h
  have : ∀ i, i ≤ k → P st (X i) := by
    intro i hi
    induction i with
    | zero => rw [h0]; exact hrefl st
    | succ i ih => exact htrans _ _ _ (ih (by omega)) (hstep _ _ (hs i (by omega)).1)
  rw [← hk]
  exact this k (Nat.le_refl k)

/-- `AttestationsRepeated` keeps what each round keeps (`SettleKeeps.Kept`). -/
theorem AttestationsRepeated.kept {st A : Stepping} (h : AttestationsRepeated st A) : SettleKeeps.Kept st A :=
  h.rel SettleKeeps.Kept SettleKeeps.Kept.refl (fun _ _ _ => SettleKeeps.Kept.trans) fun _ _ hs => hs.1

/-- `AttestationsRepeated` keeps the tasks' ids, as each round does. -/
theorem AttestationsRepeated.ids {st A : Stepping} (h : AttestationsRepeated st A) :
    A.s.tasks.map (·.id) = st.s.tasks.map (·.id) :=
  h.rel (fun a b => b.s.tasks.map (·.id) = a.s.tasks.map (·.id)) (fun _ => rfl)
    (fun _ _ _ h1 h2 => h2.trans h1) fun _ _ hs => hs.2.1

/-- Where every round from `st` leaves `st`, `AttestationsRepeated` names `st`: the chain has no round. -/
theorem AttestationsRepeated.still {st A : Stepping} (h : AttestationsRepeated st A)
    (hs : ∀ y, RoundSettled st y → y = st) : A = st := by
  obtain ⟨k, X, -, h0, hk, hst, -⟩ := h
  cases k with
  | zero => rw [← hk, h0]
  | succ k =>
    exfalso
    obtain ⟨h1, hne⟩ := hst 0 (Nat.zero_lt_succ k)
    rw [h0] at h1 hne
    exact hne (hs _ h1)

/-- Where the tree lingers, or the plan does not attest and no task stands signed off, `AttestationsRepeated` names
its input: the round's sign-off pass moves nothing there (a lingering tree holds every sign-off), and its pass of the
attestations changes nothing, so the chain has no round. -/
theorem AttestationsRepeated.idle {st A : Stepping} (h : AttestationsRepeated st A)
    (hi : st.s.lingers = true ∨
      (st.s.attests = false ∧
        ∀ k < st.s.tasks.length, ¬ SignOffRules.SignedOff st.s (st.s.tasks.getD k default))) :
    A = st := by
  refine h.still fun y hy => ?_
  obtain ⟨-, -, P, hS, hP⟩ := hy
  have hP0 : P = st := by
    rcases hi with hl | ⟨-, hn⟩
    · exact hS.1 (Or.inl hl)
    · exact SignOffRules.signOffs_none hS hn
  rw [hP0] at hP
  rcases hi with hl | ⟨ha, -⟩
  · exact hP.2.1 (Or.inr hl)
  · exact hP.2.1 (Or.inl ha)

/-- `AttestationsRepeated` ends at a stepping its round leaves. -/
theorem AttestationsRepeated.last {st A : Stepping} (h : AttestationsRepeated st A) : RoundSettled A A := by
  obtain ⟨-, -, -, -, -, -, h⟩ := h
  exact h

/-- `settle_moves`' relation fixes its output: two outputs of one input are one. Where the plan does not attest or the
tree lingers the relation names the input; elsewhere the chain of the pass's steps fixes the output
(`SettleAttest.chain_determines`). -/
theorem moves_determines {st A A' : Stepping} (hA : Acceptance.Settle.MovesBody st A)
    (hA' : Acceptance.Settle.MovesBody st A') : A = A' := by
  by_cases h : st.s.attests = false ∨ st.s.lingers = true
  · exact (hA.1 h).trans (hA'.1 h).symm
  · have ha : st.s.attests = true := by
      cases hx : st.s.attests
      · exact absurd (Or.inl hx) h
      · rfl
    have hl : st.s.lingers = false := by
      cases hx : st.s.lingers
      · rfl
      · exact absurd (Or.inr hx) h
    obtain ⟨-, -, -, -, _m, -, -, hr⟩ := hA
    obtain ⟨-, -, -, -, _m', -, -, hr'⟩ := hA'
    exact SettleAttest.chain_determines (hr ha hl).2 (hr' ha hl).2

/-- Where the tasks' ids are distinct, `AttestationsSettled` names the copy's pass: its pass's relation fixes the
output (`moves_determines`), and the copy's pass meets it (`settle_moves`). -/
theorem settled_eq_pass {x y : Stepping} (hN : (x.s.tasks.map (·.id)).Nodup) (h : AttestationsSettled x y) :
    y = settlePass x :=
  moves_determines h.2 (settle_moves x hN)

/-- Where the tasks' ids are distinct, `RoundSettled` names the copy's round: its sign-off pass is the copy's
(`SignOffRules.signOffs_is_the_copy`), and the pass after it the copy's pass (`settled_eq_pass`). -/
theorem round_eq {x y : Stepping} (hN : (x.s.tasks.map (·.id)).Nodup) (h : RoundSettled x y) :
    y = attestRound x := by
  obtain ⟨-, -, P, hS, hP⟩ := h
  rw [SignOffRules.signOffs_is_the_copy hN hS] at hP
  have hSN : ((settleSignOffs x).s.tasks.map (·.id)).Nodup := by
    rw [SignOffRest.settleSignOffs_ids x hN]; exact hN
  rw [SettleRepeat.attestRound_eq]
  exact settled_eq_pass hSN hP

/-- Where the tasks' ids are distinct, `AttestationsRepeated` names the copy's settle of the attestations: each round
is the copy's (`round_eq`), and the chain ends at the first round that changes nothing. -/
theorem AttestationsRepeated.is_the_copy {st A : Stepping} (hN : (st.s.tasks.map (·.id)).Nodup)
    (h : AttestationsRepeated st A) : A = settleAttestations st := by
  obtain ⟨k, X, hk, h0, hA, hstep, hfix⟩ := h
  have hX : ∀ i, i ≤ k → X i = SettleRepeat.rounds i st := by
    intro i hi
    induction i with
    | zero => exact h0
    | succ i ih =>
      have h1 := (hstep i (by omega)).1
      rw [ih (by omega)] at h1
      rw [round_eq (SettleFixpoint.rounds_ids i st hN).1 h1, SettleRepeat.rounds_succ']
  have hAk : A = SettleRepeat.rounds k st := by rw [← hA, hX k (Nat.le_refl k)]
  have hNA : (A.s.tasks.map (·.id)).Nodup := by rw [hAk]; exact (SettleFixpoint.rounds_ids k st hN).1
  have hfk : attestRound (SettleRepeat.rounds k st) = SettleRepeat.rounds k st := by
    rw [← hAk]; exact (round_eq hNA hfix).symm
  obtain ⟨k', -, he', hne', hfix'⟩ := SettleFixpoint.settle_repeats st hN
  rw [hAk, he']
  rcases Nat.lt_trichotomy k k' with hlt | heq | hgt
  · exfalso
    apply hne' k hlt
    rw [SettleRepeat.rounds_succ', hfk]
  · rw [heq]
  · exfalso
    have h2 := (hstep k' hgt).2
    rw [hX (k' + 1) hgt, hX k' (Nat.le_of_lt hgt), SettleRepeat.rounds_succ', hfix'] at h2
    exact h2 rfl

/-- The settle that does nothing does not settle `completeCase`: its passed task's attestation is complete, and the
rule makes it done. -/
theorem identity_does_not_settle :
    ¬ AttestationsSettled SettleAttest.completeCase SettleAttest.completeCase := by
  rintro ⟨-, -, -, -, -, m, -, -, hr⟩
  have hA := ((hr rfl rfl).1 0 (by decide)).1 rfl (by decide +kernel)
  have h1 := congrArg Task.state hA
  exact absurd h1 (by decide)

/--
info: 'Workflow.SettlePasses.identity_does_not_settle' depends on axioms: [propext, Classical.choice, Quot.sound]
-/
#guard_msgs in #print axioms identity_does_not_settle
/-- info: 'Workflow.SettlePasses.pass_settled' depends on axioms: [propext, Classical.choice, Quot.sound] -/
#guard_msgs in #print axioms pass_settled
/-- info: 'Workflow.SettlePasses.round_settled' depends on axioms: [propext, Classical.choice, Quot.sound] -/
#guard_msgs in #print axioms round_settled
/-- info: 'Workflow.SettlePasses.round_eq' depends on axioms: [propext, Classical.choice, Quot.sound] -/
#guard_msgs in #print axioms round_eq
/-- info: 'Workflow.SettlePasses.moves_determines' depends on axioms: [propext, Classical.choice, Quot.sound] -/
#guard_msgs in #print axioms moves_determines
/-- info: 'Workflow.SettlePasses.settled_eq_pass' depends on axioms: [propext, Classical.choice, Quot.sound] -/
#guard_msgs in #print axioms settled_eq_pass
/-- info: 'Workflow.SettlePasses.copy_repeated' depends on axioms: [propext, Classical.choice, Quot.sound] -/
#guard_msgs in #print axioms copy_repeated
/-- info: 'Workflow.SettlePasses.AttestationsRepeated.kept' depends on axioms: [propext, Classical.choice, Quot.sound] -/
#guard_msgs in #print axioms AttestationsRepeated.kept
/-- info: 'Workflow.SettlePasses.AttestationsRepeated.ids' depends on axioms: [propext, Classical.choice, Quot.sound] -/
#guard_msgs in #print axioms AttestationsRepeated.ids
/-- info: 'Workflow.SettlePasses.AttestationsRepeated.idle' depends on axioms: [propext, Classical.choice, Quot.sound] -/
#guard_msgs in #print axioms AttestationsRepeated.idle
/--
info: 'Workflow.SettlePasses.AttestationsRepeated.is_the_copy' depends on axioms: [propext, Classical.choice, Quot.sound]
-/
#guard_msgs in #print axioms AttestationsRepeated.is_the_copy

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
  obtain ⟨h1, h2, h3, h4, h5, h6, h7⟩ := h
  cases hh : terminalHold B.s T'
  · cases hc : childrenHold B T' ended.phase
    · by_cases ha : (stepAt T' T'.«at»).1.phase = Accepting
      · exact prefix_of_out (by simp [List.prefix_append]) (output_prefix (h3 hh hc ha))
      · refine by_prop (h4 hh hc ha)
          (fun hb => And.intro (h5 hh hc ha hb) (And.intro (h6 hh hc ha hb) (h7 hh hc ha hb)))
          (fun ho => prefix_of_out (by simp [List.prefix_append]) (output_prefix ho)) (fun hr => ?_)
        obtain ⟨i5, i6, i7⟩ := hr
        refine by_bool i5 (fun ht => And.intro (i6 ht) (i7 ht))
          (fun ho => prefix_of_out (by simp [List.prefix_append]) (output_prefix ho)) (fun hr => ?_)
        obtain ⟨j6, j7⟩ := hr
        exact by_bool j6 j7 (fun ho => prefix_of_out (by simp [List.prefix_append]) (output_prefix ho))
          (fun ho => prefix_of_out (by simp [List.prefix_append]) (output_prefix ho))
    · exact prefix_of_out (by simp [List.prefix_append]) (output_prefix (h2 hh hc))
  · exact prefix_of_out (by simp [List.prefix_append]) (output_prefix (h1 hh))

/-- An entry keeps whether the plan attests. -/
theorem entry_attests {B : Stepping} {i : Nat} {T' : Task} {mb : Bool} {c : Handoff} {reason : String}
    {ended : Notice} {suffix : List Effect} {s' : State} {effs : List Effect}
    (h : Entry B i T' mb c reason ended suffix s' effs) : s'.attests = B.s.attests := by
  have hout : ∀ {next : State} {last : Core.EffectID} {ra : List AgentOccupant} {pre suf : List Effect},
      EntryOutput next last ra pre suf s' effs → s'.attests = next.attests :=
    fun ho => by rw [ho.1]
  unfold Entry at h
  dsimp only at h
  obtain ⟨h1, h2, h3, h4, h5, h6, h7⟩ := h
  cases hh : terminalHold B.s T'
  · cases hc : childrenHold B T' ended.phase
    · by_cases ha : (stepAt T' T'.«at»).1.phase = Accepting
      · exact (hout (h3 hh hc ha)).trans rfl
      · refine by_prop (h4 hh hc ha)
          (fun hb => And.intro (h5 hh hc ha hb) (And.intro (h6 hh hc ha hb) (h7 hh hc ha hb)))
          (fun ho => (hout ho).trans rfl) (fun hr => ?_)
        obtain ⟨i5, i6, i7⟩ := hr
        refine by_bool i5 (fun ht => And.intro (i6 ht) (i7 ht)) (fun ho => (hout ho).trans rfl) (fun hr => ?_)
        obtain ⟨j6, j7⟩ := hr
        exact by_bool j6 j7 (fun ho => (hout ho).trans rfl) (fun ho => (hout ho).trans rfl)
    · exact (hout (h2 hh hc)).trans rfl
  · exact (hout (h1 hh)).trans rfl

/-- The later passes append the run ends and carried joins, in that order. -/
theorem later_effects {st A B D : Stepping} (hK : SettleKeeps.Kept st A) (hl : st.s.lingers = false)
    (hB : RunsEnded none A B) (hD : JoinedAgain B D) :
    D.effects = A.effects ++ (runEnds A.s A.effects none).1 ++ numbered B.s.lastEffect (carriedJoins A.s.tasks) ∧
      D.s.owed = (runEnds A.s A.effects none).2.1 := by
  have hBt : B.s.tasks = A.s.tasks := by rw [hB]
  have hBl : B.s.lingers = false := by rw [hB]; exact hK.2.2.2.1.trans hl
  rw [hD.2 hBl]
  refine ⟨?_, ?_⟩
  · show B.effects ++ numbered B.s.lastEffect (carriedJoins B.s.tasks) = _
    rw [hBt]
    rw [hB]
  · show B.s.owed = _
    rw [hB]

/-- The later passes keep whether the plan attests as the first pass left it. -/
theorem later_attests {st A B D : Stepping} (hK : SettleKeeps.Kept st A) (hl : st.s.lingers = false)
    (hB : RunsEnded none A B) (hD : JoinedAgain B D) :
    D.s.attests = A.s.attests := by
  have hBl : B.s.lingers = false := by rw [hB]; exact hK.2.2.2.1.trans hl
  rw [hD.2 hBl]
  show B.s.attests = A.s.attests
  rw [hB]

/-! ### Fixtures -/

/-- Task `a` has a saved native retro wait and an obsolete open run. Task `c` waits for a carried join. -/
def settleState : State := { (default : State) with
  issue := "L-7", tree := "L-1", generation := 3, owner := "L-1/architect", lastEffect := 4,
  childrenWait := { (default : ChildrenWait) with owner := "a", start := Retro, children := ["L-9"], since := 200 },
  tasks := [
    { (default : Task) with
      id := "a", «at» := 2, state := TaskAwaitingChildren,
      line := [lineStep Implementing Implementer "i" true, lineStep Retro Implementer "i"] },
    { (default : Task) with
      id := "c", «at» := 1, state := TaskRunning, wait := WaitJoin, joinUnqueued := true, joinAttempt := 2,
      line := [lineStep Testing Tester "t"] }],
  openRuns := [
    { generation := 3, task := "a", place := 2, role := Implementer, claim := "i", entry := 1, retroOpen := false }] }

end SettlePasses

open SettleRules SettleKeeps SettlePasses SignOffRules

/-! ## A `Settle` -/

/--
doc.go "A Settle at time t": where no task verifies, each task that waits for a verifying waits again as it did before
the hold (`VerifyingReleased`); then the attestations settle (`AttestationsRepeated`: its round, the owner's sign-off
pass, `SignOffRules.SignOffsSettled`, then its pass, `AttestationsSettled`, what `settle_moves` states, keeping the
event's time, `OpenRuns` and the settings, repeated until a round changes nothing); then each open run that is over
ends, in `OpenRuns`' order (`RunsEnded`); then each carried join is made again where Lingers is false
(`JoinedAgain`); then each task whose own head's read lacks an input, and each
task that implements, passed or at the merge's gate, no run of which stands at its place in the current generation
(LEGION's decisions of 2026-12-17 06:33Z and 08:05Z), returns to its last implementation step, and each such passed
task that implements nothing is rejoined (08:05Z) (`returnLacking`, whose rule `LackingRules.returnLacking_spec`
states). Each pass works on the stepping the pass before it left, and the `Settle`'s state and effects are the last
one's.

`hN` is the input's distinct-task-ids contract, as `settle_moves` takes it: the step finds a task by its id.
-/
theorem settle_passes (s : State) (t : Core.Time) (hN : (s.tasks.map (·.id)).Nodup) :
    ∃ R A B D : Stepping,
      VerifyingReleased { s, effects := [], «at» := t } R ∧
      AttestationsRepeated R A ∧ RunsEnded none A B ∧
        JoinedAgain B D ∧ settle s t = ((returnLacking D).s, (returnLacking D).effects) := by
  have hNR : ((releaseVerifying { s, effects := [], «at» := t }).s.tasks.map (·.id)).Nodup := by
    rw [releaseVerifying_ids]
    exact hN
  have hR := runsEnded_endOverRuns (settleAttestations (releaseVerifying { s, effects := [], «at» := t })) none
  exact ⟨_, _, _, _, rfl, copy_repeated _ hNR, hR, joinedAgain_joinCarried _, rfl⟩

/-- A `Settle` at the event's time runs the five passes in order. The run-end pass ends only runs that are over. -/
def SettlePassesAt (f : State → Event → State × List Effect) : Prop :=
  ∀ (s : State) (e : Event), e.kind = EventSettle → (s.tasks.map (·.id)).Nodup →
    ∃ R A B D : Stepping,
      VerifyingReleased { s, effects := [], «at» := e.«at» } R ∧
      AttestationsRepeated R A ∧ RunsEnded none A B ∧
        JoinedAgain B D ∧ f s e = ((returnLacking D).s, (returnLacking D).effects)

/-- `SettlePassesAt` read at `NewSettle t`. -/
theorem SettlePassesAt.at_newSettle {f : State → Event → State × List Effect} (h : SettlePassesAt f) (s : State)
    (t : Core.Time) (hN : (s.tasks.map (·.id)).Nodup) :
    ∃ R A B D : Stepping,
      VerifyingReleased { s, effects := [], «at» := t } R ∧
      AttestationsRepeated R A ∧ RunsEnded none A B ∧
        JoinedAgain B D ∧ f s (NewSettle t) = ((returnLacking D).s, (returnLacking D).effects) :=
  h s (NewSettle t) rfl hN

theorem step_settle_at (s : State) (t : Core.Time) : step s (NewSettle t) = settle s t := by
  simp [step, NewSettle, EventSettle, EventReport, EventDelivered, EventPullRequest, EventAgentAvailable,
    EventAwaitAgent]

/-- The copy's `step` answers every event of kind `Settle` with `settle` at the event's time, reading no other field. -/
theorem step_settle_kind {s : State} {e : Event} (he : e.kind = EventSettle) : step s e = settle s e.«at» := by
  simp [step, he, EventSettle, EventReport, EventDelivered, EventPullRequest, EventAgentAvailable, EventAwaitAgent]

/-- The copy's `step` meets `SettlePassesAt`. -/
theorem settle_passes_step : SettlePassesAt step := fun s e he hN => by
  obtain ⟨R, A, B, D, hR0, hA, hB, hD, hE⟩ := settle_passes s e.«at» hN
  exact ⟨R, A, B, D, hR0, hA, hB, hD, (step_settle_kind he).trans hE⟩

/-- The return pass changes nothing where the plan does not attest. -/
theorem returnLacking_not_attests {st : Stepping} (h : st.s.attests = false) : returnLacking st = st := by
  rw [returnLacking_eq]
  simp [h]

/-- The return pass takes no task that neither passed nor runs, rejoins none, and asks no read of one. -/
theorem returnsLacking_state {s : State} {t : Task} (hp : t.state ≠ TaskPassed) (hr : t.state ≠ TaskRunning) :
    returnsLacking s t = false ∧ rejoinsUnread s t = false ∧ (forwardWaits s t).2 = false := by
  have h1 : (t.state == TaskPassed) = false := by simpa using hp
  have h2 : (t.state == TaskRunning) = false := by simpa using hr
  refine ⟨?_, ?_, ?_⟩
  · unfold returnsLacking
    simp [h1, h2]
  · unfold rejoinsUnread
    simp [h1, h2]
  · unfold forwardWaits
    simp [h1, h2, hr]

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
  have hh : heldAttestationHeads s t = true := by
    unfold heldAttestationHeads
    simp [h, hfold]
  unfold containsAttestationHeads
  rw [hh, Bool.or_true]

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
input neither back nor to a rejoin, where its pass did not go stale (`passMoved`): its read lacks nothing, and it can be
read; and asks no read of it where none waits (`forwardWaits`). The pass returns or rejoins a task no read of whose
head stands where its read is due and cannot be asked. -/
theorem returnsLacking_read {s : State} {t : Task} (hc : readStands s t = true)
    (hj : joinedCurrent s.tasks t = true) (hi : implementationInputs s.tasks t = [])
    (hm : passMoved s t = false) (hf : (forwardWaits s t).2 = false) :
    returnsLacking s t = false ∧ rejoinsUnread s t = false ∧ (forwardWaits s t).2 = false := by
  have hl : readLacksInput s t = false := by
    unfold readLacksInput
    simp [hj, containsAttestationHeads_of_noInputs hi]
  have hu : unreadable s t = false := by
    unfold unreadable
    simp [hc]
  refine ⟨?_, ?_, hf⟩
  · unfold returnsLacking
    simp [hl, hu, hm]
  · unfold rejoinsUnread
    simp [hu, hm]

/-- The return pass changes nothing where it returns and rejoins no task, and asks no read. -/
theorem returnLacking_none {st : Stepping}
    (h : ∀ t ∈ st.s.tasks,
      returnsLacking st.s t = false ∧ rejoinsUnread st.s t = false ∧ (forwardWaits st.s t).2 = false) :
    returnLacking st = st := by
  rw [returnLacking_eq]
  split
  · rfl
  · refine forIn_invariant_mem st.s.tasks st _ (fun p => p = st) rfl ?_
    intro t ht p hp
    subst hp
    simp only [lackingStep, (h t ht).1, (h t ht).2.1, (h t ht).2.2, Bool.false_and, Bool.false_eq_true, ↓reduceIte]
    rfl

/-- The return pass changes nothing where each task's own current head's read stands for the inputs it needs now (it
covered the joined head and compared the inputs the task's join takes now, main's `ReadStands` at 22fa0ba1), its join
is current, it reads no implementation input, and its own pull request is not open (so its pass neither went stale nor
waits for a read of whether only merges of main lead to the pull request's head: `passMoved`, `forwardWaits`, spec
R13), or it neither passed nor waits for attestation. -/
theorem returnLacking_read {st : Stepping}
    (h : ∀ t ∈ st.s.tasks, (ownHeadCovered t = true ∧ t.readComparedKnown = true ∧
      t.readCompared = (joinInputs st.s.tasks t).1 ∧ joinedCurrent st.s.tasks t = true ∧
      implementationInputs st.s.tasks t = [] ∧ (t.pullState == PullRequestOpen) = false) ∨
      t.state ≠ TaskPassed ∧ (t.state ≠ TaskRunning ∨ t.wait ≠ WaitAttestation)) :
    returnLacking st = st := by
  refine returnLacking_none fun t ht => ?_
  rcases h t ht with ⟨hc, hk, he, hj, hi, hpo⟩ | ⟨hp, hw⟩
  · have hready : (joinInputs st.s.tasks t).2 = true := by
      have hj' := hj
      unfold joinedCurrent at hj'
      generalize joinInputs st.s.tasks t = p at hj' ⊢
      obtain ⟨i, r⟩ := p
      cases r
      · simp at hj'
      · rfl
    have hm : passMoved st.s t = false := by
      unfold passMoved movedFrom
      simp [hpo]
    have hf : (forwardWaits st.s t).2 = false := by
      unfold forwardWaits forwardDue
      dsimp only
      repeat' split
      all_goals simp [hpo]
    exact returnsLacking_read (readStands_of_noInputs hi hc hk hready he) hj hi hm hf
  · have h1 : (t.state == TaskPassed) = false := by simpa using hp
    have h2 : (t.state == TaskRunning && t.wait == WaitAttestation) = false := by
      rcases hw with hw | hw
      · simp [show (t.state == TaskRunning) = false by simpa using hw]
      · simp [show (t.wait == WaitAttestation) = false by simpa using hw]
    have h3 : (t.state == TaskRunning && t.wait == WaitAttestation && merges t) = false := by
      rw [h2, Bool.false_and]
    refine ⟨?_, ?_, ?_⟩
    · unfold returnsLacking
      simp [h1, h3]
    · unfold rejoinsUnread
      simp [h1, h3]
    · unfold forwardWaits waitsAtMergeGate
      rcases hw with hw | hw
      · simp [h1, hw]
      · simp [h1, hw]

/-- `Settle` ends `a`'s over run, then restarts `c`'s carried join. It leaves the saved terminal wait
for admission to reconcile. -/
theorem settle_passes_coverage :
    (settleState.tasks.map (·.id)).Nodup ∧
    settleState.openChildren = [] ∧
    RunOver settleState none (settleState.openRuns.getD 0 default) ∧
    JoinsAgain (settleState.tasks.getD 1 default) ∧
    let out := step settleState (NewSettle 300)
    out.2.map (·.kind) = [EffectEndStep, EffectJoin] ∧
    (out.2.getD 0 default).step.task = "a" ∧ (out.2.getD 0 default).step.result = ResultStopped ∧
    (out.2.getD 1 default).join.task = "c" ∧ (out.2.getD 1 default).join.attempt = 2 ∧
    (out.2.getD 1 default).join.carried = true ∧
    (out.1.tasks.getD 0 default).state = TaskAwaitingChildren ∧ (out.1.tasks.getD 0 default).«at» = 2 ∧
    out.1.childrenWait = settleState.childrenWait ∧ out.1.movedAt = settleState.movedAt ∧
    (out.1.tasks.getD 1 default).joinUnqueued = false ∧ out.1.openRuns = [] := by
  decide +kernel

/-- info: 'Workflow.settle_passes' depends on axioms: [propext, Classical.choice, Quot.sound] -/
#guard_msgs in #print axioms settle_passes
/-- info: 'Workflow.settle_passes_coverage' depends on axioms: [propext, Classical.choice, Quot.sound] -/
#guard_msgs in #print axioms settle_passes_coverage
/-- info: 'Workflow.SettlePasses.entry_attests' depends on axioms: [propext, Classical.choice, Quot.sound] -/
#guard_msgs in #print axioms entry_attests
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

/-- One pass of the copy's settle of the attestations (`settlePass`) meets `AttestationsSettled`. -/
theorem copy_settled (st : Stepping) (hN : (st.s.tasks.map (·.id)).Nodup) :
    AttestationsSettled st (settlePass st) :=
  SettlePasses.pass_settled st hN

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
