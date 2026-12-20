import Cores.Workflow.SettleAttest
import Cores.Workflow.SettleKeeps
import Cores.Workflow.AcceptedMark

/-!
# The owner's sign-off on a plan that does not attest (INFRA-6532 S4)

Written in the copy first, before the Go. Today the workflow core moves a task on its owner's sign-off only through
the settle of the attestations of an attesting plan (`settleAttestations`, attest.go:821-873), and the engine decides
every other plan's sign-off (`workflow/engine.go:3764-3851`: `signOff`, then `transition` on `TriggerSignOff`). This
module states the rule that makes the core decide it for a plan that does not attest, `settleSignOffs` of
[Step.lean](Step.lean), the second pass of a `Settle`:

- Where the plan does not attest, the tree does not linger, and none of the three holds on the issue's acceptance holds
  (`AcceptanceHeld`, doc.go:646-647: Beneath, Resting, OpenChildren), each task that stands signed off at its owner's
  acceptance (`SignedOff`: running there with no wait, the acceptance's row completed, which is how the loader presents
  the owner's sign-off, `corerun/workflowcore/load.go:458-475`, and with a step before it) moves on, in task order,
  from the stepping the task before it left (`SignOffOne`): to the place after its own, entered as a move enters it,
  not moved back, or done past its line's last place (`SettleAttest.MovesFrom`); carrying the report of the step it
  accepted (`Accepted`, the engine's `acceptedRoleOn` and `phaseRowOn`, engine.go:3820-3827); its acceptance's run
  ended passed (`AcceptanceEnd`); with no phase-finished notice (the engine's `noticeFor` tells none of a sign-off,
  engine.go:4802-4803); and the start of the step it enters names the place of the step it accepted (`markAccepted`,
  LEGION, 2026-12-18 00:59Z and 01:16Z).
- A hold refuses every sign-off, as the engine's `signOffRefusal` refuses it (engine.go:3951-3958): nothing moves.
  A task anywhere else (another place, held, waiting for its children, done, waiting) is left: the sign-off of a place
  is read only while its task stands there.

`signOffs_settled` proves the copy meets the rule for every stepping whose tasks' ids are distinct; `signOffs_unique`
and `signOffs_is_the_copy` show the rule fixes the pass's output, so a planted pass is refuted by one stepping where it
differs from the copy. `signed_place_left` is the rule's "exactly once": a task the pass moves stands, after the
whole pass, no longer at the acceptance whose sign-off moved it, so a repeat of that sign-off reads nothing.
-/

namespace Workflow

namespace SignOffRules

open SettleFrame SettleAttest

/-! ## The rule -/

/-- doc.go:646-647: one of the three holds on the issue's acceptance holds it: an issue beneath it still in the
workflow (Beneath), a root that rests on its approval (Resting), an open Dispatch child (OpenChildren). -/
def AcceptanceHeld (s : State) : Prop := s.beneath ≠ [] ∨ s.resting ≠ [] ∨ s.openChildren ≠ []

/-- `T` stands signed off at its owner's acceptance: running at a place of its line whose step is the acceptance, with
no wait, the acceptance's row completed (the owner's sign-off), and a step before it (the step the sign-off accepts:
the engine's `acceptedRoleOn` fails the sign-off of an acceptance with none, engine.go:3857-3863). -/
def SignedOff (s : State) (T : Task) : Prop :=
  (stepAt T T.«at»).2 = true ∧ T.state = TaskRunning ∧ T.wait = "" ∧ (stepAt T T.«at»).1.phase = Accepting ∧
    (stepAt T (T.«at» - 1)).2 = true ∧ (rowAt s.rows T.id T.«at» (stepAt T T.«at»).1.role).completed ≠ 0

instance (s : State) (T : Task) : Decidable (SignedOff s T) := by unfold SignedOff; infer_instance

/-- The report the sign-off of `T`'s acceptance hands on: the report of the step before it, the step the owner
accepted: that step's row's Version, Role, Session, Commit as Head, Verdict, Summary and Report as Body, under its
phase's handoff word where the step's role writes that record. -/
def Accepted (s : State) (T : Task) : Handoff :=
  let step := (stepAt T (T.«at» - 1)).1
  let row := rowAt s.rows T.id (T.«at» - 1) step.role
  { word := if (handoffOf step.phase).2 = step.role then (handoffOf step.phase).1 else "",
    version := row.version, role := row.role, session := row.session, head := row.commit, verdict := row.verdict,
    summary := row.summary, body := row.report }

/-- The run the move ends, as every move names the run it leaves (`endingOf`): the acceptance's task, place and role,
its row's claim, record and commit, and the entry of its run. `MovesFrom` ends it passed. -/
def AcceptanceEnd (s : State) (T : Task) : StepRecord :=
  let role := (stepAt T T.«at»).1.role
  (endingOf s T Accepting (rowAt s.rows T.id T.«at» role) (entryRun s.runs T.id T.«at» role).1).2

/-- One task's sign-off, the task at index `k` of `X`, giving `Y`: where it stands signed off, it moves on from `X`
(`MovesFrom`) carrying the accepted step's report (`Accepted`), with no notice of the move, its acceptance's run ended
(`AcceptanceEnd`), at `X`'s time, and each start of it the move emits, the `owe_task` of the step it enters or the
`await_agent` that holds it for a busy agent, names the place of the step it accepted, the place before its acceptance
(`markAccepted` from `X`'s effects on); otherwise `Y` is `X`. -/
def SignOffOne (k : Nat) (X Y : Stepping) : Prop :=
  (SignedOff X.s (X.s.tasks.getD k default) →
    Y.«at» = X.«at» ∧ ∃ effs,
      MovesFrom X.s X k (Accepted X.s (X.s.tasks.getD k default)) default
        (AcceptanceEnd X.s (X.s.tasks.getD k default)) Y.s effs ∧
      Y.effects = markAccepted effs X.effects.length (X.s.tasks.getD k default).id
        ((X.s.tasks.getD k default).«at» - 1)) ∧
  (¬ SignedOff X.s (X.s.tasks.getD k default) → Y = X)

/-- S4's rule, the sign-off pass of a `Settle` from `st` to `out`: where the plan attests, the tree lingers, or a hold
on the acceptance holds, `out` is `st` (an attesting plan's sign-off is the attestation settle's; a hold refuses every
sign-off); otherwise each task, in task order, signs off by `SignOffOne` from the stepping the task before it left. -/
def SignOffsSettled (st out : Stepping) : Prop :=
  ((st.s.attests = true ∨ st.s.lingers = true ∨ AcceptanceHeld st.s) → out = st) ∧
  (st.s.attests = false → st.s.lingers = false → ¬ AcceptanceHeld st.s →
    ∃ X : Nat → Stepping, X 0 = st ∧ X st.s.tasks.length = out ∧
      ∀ k < st.s.tasks.length, SignOffOne k (X k) (X (k + 1)))

/-- The rule over a pass `p`, at every stepping whose tasks' ids are distinct (the input contract `settle_moves`
takes: the step finds a task by its id). -/
def SignOffsFor (p : Stepping → Stepping) : Prop :=
  ∀ st : Stepping, (st.s.tasks.map (·.id)).Nodup → SignOffsSettled st (p st)

/-! ## The copy's reading of the rule -/

theorem signOffHeld_iff (s : State) : signOffHeld s = true ↔ AcceptanceHeld s := by
  unfold signOffHeld acceptanceHoldOf AcceptanceHeld
  by_cases h1 : s.beneath = [] <;> by_cases h2 : s.resting = [] <;> by_cases h3 : s.openChildren = [] <;>
    simp [h1, h2, h3]

theorem signedOff_iff (s : State) (T : Task) : signedOff s T = true ↔ SignedOff s T := by
  unfold signedOff SignedOff
  generalize stepAt T T.«at» = p
  obtain ⟨step, ok⟩ := p
  simp only [Bool.and_eq_true, beq_iff_eq, bne_iff_ne, ne_eq]
  constructor
  · rintro ⟨⟨⟨⟨⟨h1, h2⟩, h3⟩, h4⟩, h5⟩, h6⟩
    exact ⟨h1, h2, h3, h4, h5, h6⟩
  · rintro ⟨h1, h2, h3, h4, h5, h6⟩
    exact ⟨⟨⟨⟨⟨h1, h2⟩, h3⟩, h4⟩, h5⟩, h6⟩

theorem acceptedReport_eq (s : State) (T : Task) : acceptedReport s T = Accepted s T := by
  unfold acceptedReport Accepted
  dsimp only
  generalize handoffOf (stepAt T (T.«at» - 1)).1.phase = p
  obtain ⟨word, writer⟩ := p
  by_cases h : writer = (stepAt T (T.«at» - 1)).1.role
  · simp [h]
  · simp [h]

/-- On a plan that does not attest, a task with no wait records no pass: `passAttested` leaves the stepping. -/
theorem passAttested_idle {x : Stepping} {j : Nat} (ha : x.s.attests = false)
    (hw : (x.s.tasks.getD j default).wait = "") : passAttested x j = (false, x) := by
  rw [passAttested_off ha, with_wait_self hw, Workflow.set_getD_self]

/-- The fields the rule's guards read, kept from `s` to `s'`. -/
def Guards (s' s : State) : Prop :=
  s'.attests = s.attests ∧ s'.lingers = s.lingers ∧ s'.beneath = s.beneath ∧ s'.resting = s.resting ∧
    s'.openChildren = s.openChildren

theorem Guards.trans {a b c : State} (h1 : Guards b a) (h2 : Guards c b) : Guards c a :=
  ⟨h2.1.trans h1.1, h2.2.1.trans h1.2.1, h2.2.2.1.trans h1.2.2.1, h2.2.2.2.1.trans h1.2.2.2.1,
    h2.2.2.2.2.trans h1.2.2.2.2⟩

/-- An entry keeps the fields the rule's guards read: each of its cases states its output as its stepping's state with
other fields written. -/
theorem entry_guards {B : Stepping} {i : Nat} {T' : Task} {mb : Bool} {c : Handoff} {reason : String}
    {ended : Notice} {suffix : List Effect} {s' : State} {effs : List Effect}
    (h : Entry B i T' mb c reason ended suffix s' effs) : Guards s' B.s := by
  have hout : ∀ {next : State} {last : Core.EffectID} {ra : List AgentOccupant} {pre suf : List Effect},
      EntryOutput next last ra pre suf s' effs → Guards next B.s → Guards s' B.s :=
    fun ho hg => by rw [ho.1]; exact hg
  unfold Entry at h
  dsimp only at h
  obtain ⟨h1, h2, h3, h4, h5, h6, h7⟩ := h
  cases hh : (retroHoldOf B.s T').2
  · cases hc : childrenHold B T' ended.phase
    · by_cases ha : (stepAt T' T'.«at»).1.phase = Accepting
      · exact hout (h3 hh hc ha) ⟨rfl, rfl, rfl, rfl, rfl⟩
      · refine by_prop (h4 hh hc ha)
          (fun hb => And.intro (h5 hh hc ha hb) (And.intro (h6 hh hc ha hb) (h7 hh hc ha hb)))
          (fun ho => hout ho ⟨rfl, rfl, rfl, rfl, rfl⟩) (fun hr => ?_)
        obtain ⟨i5, i6, i7⟩ := hr
        refine by_bool i5 (fun ht => And.intro (i6 ht) (i7 ht)) (fun ho => hout ho ⟨rfl, rfl, rfl, rfl, rfl⟩)
          (fun hr => ?_)
        obtain ⟨j6, j7⟩ := hr
        exact by_bool j6 j7 (fun ho => hout ho ⟨rfl, rfl, rfl, rfl, rfl⟩) (fun ho => hout ho ⟨rfl, rfl, rfl, rfl, rfl⟩)
    · exact hout (h2 hh hc) ⟨rfl, rfl, rfl, rfl, rfl⟩
  · exact hout (h1 hh) ⟨rfl, rfl, rfl, rfl, rfl⟩

/-- A move keeps the fields the rule's guards read: the task's leave of its place (`Leaves`) writes the owed starts
alone. -/
theorem movesFrom_guards {s : State} {B : Stepping} {k : Nat} {c : Handoff} {e : Notice} {w : StepRecord}
    {s' : State} {effs : List Effect} (h : MovesFrom s B k c e w s' effs) : Guards s' B.s := by
  unfold MovesFrom at h
  dsimp only at h
  by_cases hl : (B.s.tasks.getD k default).«at» + 1 > Int64.ofNat (B.s.tasks.getD k default).line.length
  · rw [(h.1 hl).1]
    exact ⟨rfl, rfl, rfl, rfl, rfl⟩
  · refine Guards.trans ?_ (entry_guards (h.2 hl))
    exact ⟨rfl, rfl, rfl, rfl, rfl⟩

/-! ## The copy meets the rule -/

/-- The pass after the tasks before `k`: a chain of sign-offs from `st`, keeping every task's id, the guards' fields
and the time. -/
def SoFar (st : Stepping) (k : Nat) (b : Stepping) : Prop :=
  ∃ X : Nat → Stepping, X 0 = st ∧ X k = b ∧ (∀ j < k, SignOffOne j (X j) (X (j + 1))) ∧
    b.s.tasks.map (·.id) = st.s.tasks.map (·.id) ∧ Guards b.s st.s ∧ b.«at» = st.«at»

theorem SoFar.extend {st b b' : Stepping} {k : Nat} (h : SoFar st k b) (hR : SignOffOne k b b')
    (hI : b'.s.tasks.map (·.id) = b.s.tasks.map (·.id)) (hG : Guards b'.s b.s) (hA : b'.«at» = b.«at») :
    SoFar st (k + 1) b' := by
  obtain ⟨X, h0, hk, hX, hIb, hGb, hAb⟩ := h
  refine ⟨fun j => if j ≤ k then X j else b', by simp [h0], by simp only [show ¬ k + 1 ≤ k by omega, ↓reduceIte],
    fun j hj => ?_, hI.trans hIb, hGb.trans hG, hA.trans hAb⟩
  by_cases hjk : j < k
  · simp only [Nat.le_of_lt hjk, ↓reduceIte, show j + 1 ≤ k by omega]
    exact hX j hjk
  · have hj' : j = k := by omega
    subst hj'
    simp only [Nat.le_refl, ↓reduceIte, show ¬ j + 1 ≤ j by omega]
    rw [hk]
    exact hR

/-- The copy's sign-off of the task at index `k` of `b`: its move, the sign-off's move from the acceptance
(`acceptedMove`), which marks the accepted place on the starts the move emits. -/
def signOffAt (b : Stepping) (k : Nat) : Stepping :=
  let t := b.s.tasks.getD k default
  let role := (stepAt t t.«at»).1.role
  acceptedMove (stepAt t t.«at»).1.phase t b.effects.length (moveOn b k (acceptedReport b.s t) default
    (endingOf b.s t Accepting (rowAt b.s.rows t.id t.«at» role) (entryRun b.s.runs t.id t.«at» role).1).2)

theorem signOffAt_one {b : Stepping} {k : Nat} (hk : k < b.s.tasks.length) (hN : (b.s.tasks.map (·.id)).Nodup)
    (ha : b.s.attests = false) (hs : SignedOff b.s (b.s.tasks.getD k default)) :
    SignOffOne k b (signOffAt b k) ∧ (signOffAt b k).s.tasks.map (·.id) = b.s.tasks.map (·.id) ∧
      Guards (signOffAt b k).s b.s ∧ (signOffAt b k).«at» = b.«at» := by
  have heq : signOffAt b k =
      { moveOn b k (Accepted b.s (b.s.tasks.getD k default)) default (AcceptanceEnd b.s (b.s.tasks.getD k default)) with
        effects := markAccepted (moveOn b k (Accepted b.s (b.s.tasks.getD k default)) default
          (AcceptanceEnd b.s (b.s.tasks.getD k default))).effects b.effects.length (b.s.tasks.getD k default).id
          ((b.s.tasks.getD k default).«at» - 1) } := by
    unfold signOffAt AcceptanceEnd
    dsimp only
    rw [acceptedMove_accepting hs.2.2.2.1]
    rw [acceptedReport_eq]
  rw [heq]
  have hp := passAttested_idle (j := k) ha hs.2.2.1
  have hM := moveOn_moves b k (Accepted b.s (b.s.tasks.getD k default)) default
    (AcceptanceEnd b.s (b.s.tasks.getD k default)) (s := b.s) (by rw [hp]) hk hN (by rw [hp])
  rw [hp] at hM
  have hAt := (SettleKeeps.Kept.moveOn (ti := k) (c := Accepted b.s (b.s.tasks.getD k default)) (n := default)
    (w := AcceptanceEnd b.s (b.s.tasks.getD k default)) (SettleKeeps.Kept.refl b)).1
  have hI := (moveOn_frame b k (Accepted b.s (b.s.tasks.getD k default)) default
    (AcceptanceEnd b.s (b.s.tasks.getD k default)) hk hN).1.1.2.2.1
  exact ⟨⟨fun _ => ⟨hAt, _, hM, rfl⟩, fun hn => absurd hs hn⟩, hI, movesFrom_guards hM, hAt⟩

/-- Where the plan does not attest, the tree does not linger and no hold holds, the copy's pass is the chain of
sign-offs over every task, keeping every task's id, the guards' fields and the time. -/
theorem signOffs_soFar (st : Stepping) (hN : (st.s.tasks.map (·.id)).Nodup) (ha : st.s.attests = false)
    (hl : st.s.lingers = false) (hh : ¬ AcceptanceHeld st.s) :
    SoFar st st.s.tasks.length (settleSignOffs st) := by
  have hh' : signOffHeld st.s = false := by
    cases hc : signOffHeld st.s
    · rfl
    · exact absurd ((signOffHeld_iff st.s).mp hc) hh
  unfold settleSignOffs
  simp only [ha, hl, hh', Bool.or_false, Bool.false_eq_true, ↓reduceIte, Std.Legacy.Range.forIn_eq_forIn_range',
    Id.run_bind, Id.run_pure]
  have hsize : [:st.s.tasks.length].size = st.s.tasks.length := by simp [Std.Legacy.Range.size]
  rw [hsize]
  refine SettleKeeps.forIn_range_induct _ _ _ (SoFar st)
    ⟨fun _ => st, rfl, rfl, fun _ h => absurd h (Nat.not_lt_zero _), rfl, ⟨rfl, rfl, rfl, rfl, rfl⟩, rfl⟩ ?_
  intro k b hk hb
  have hbl : k < b.s.tasks.length := by
    obtain ⟨-, -, -, -, hI, -, -⟩ := hb
    rw [SettleFrame.length_of_ids hI]; exact hk
  have hbN : (b.s.tasks.map (·.id)).Nodup := by
    obtain ⟨-, -, -, -, hI, -, -⟩ := hb
    rw [hI]; exact hN
  have hba : b.s.attests = false := by
    obtain ⟨-, -, -, -, -, hG, -⟩ := hb
    rw [hG.1]; exact ha
  by_cases hs : SignedOff b.s (b.s.tasks.getD k default)
  · have hs' : signedOff b.s (b.s.tasks.getD k default) = true := (signedOff_iff _ _).mpr hs
    obtain ⟨hR, hI, hG, hA⟩ := signOffAt_one hbl hbN hba hs
    refine ⟨signOffAt b k, ?_, hb.extend hR hI hG hA⟩
    simp only [hs', Bool.not_true, Bool.false_eq_true, ↓reduceIte]
    rfl
  · have hs' : signedOff b.s (b.s.tasks.getD k default) = false := by
      cases hc : signedOff b.s (b.s.tasks.getD k default)
      · rfl
      · exact absurd ((signedOff_iff _ _).mp hc) hs
    refine ⟨b, ?_, hb.extend ⟨fun h => absurd h hs, fun _ => rfl⟩ rfl ⟨rfl, rfl, rfl, rfl, rfl⟩ rfl⟩
    simp only [hs', Bool.not_false, ↓reduceIte]
    rfl

/-- Where the plan attests, the tree lingers or a hold holds, the copy's pass changes nothing. -/
theorem signOffs_idle (st : Stepping) (h : st.s.attests = true ∨ st.s.lingers = true ∨ AcceptanceHeld st.s) :
    settleSignOffs st = st := by
  have hg : (st.s.attests || st.s.lingers || signOffHeld st.s) = true := by
    rcases h with h | h | h
    · simp [h]
    · simp [h]
    · simp [(signOffHeld_iff st.s).mpr h]
  unfold settleSignOffs
  simp [hg]

/-- The copy's sign-off pass meets the rule, at every stepping whose tasks' ids are distinct. -/
theorem signOffs_settled (st : Stepping) (hN : (st.s.tasks.map (·.id)).Nodup) :
    SignOffsSettled st (settleSignOffs st) := by
  refine ⟨fun h => signOffs_idle st h, fun ha hl hh => ?_⟩
  obtain ⟨X, h0, hX, hR, -, -, -⟩ := signOffs_soFar st hN ha hl hh
  exact ⟨X, h0, hX, hR⟩

/-- The copy's sign-off pass keeps every task's id, the fields the rule's guards read, and the time. -/
theorem signOffs_frame (st : Stepping) (hN : (st.s.tasks.map (·.id)).Nodup) :
    (settleSignOffs st).s.tasks.map (·.id) = st.s.tasks.map (·.id) ∧ Guards (settleSignOffs st).s st.s ∧
      (settleSignOffs st).«at» = st.«at» := by
  by_cases h : st.s.attests = true ∨ st.s.lingers = true ∨ AcceptanceHeld st.s
  · rw [signOffs_idle st h]
    exact ⟨rfl, ⟨rfl, rfl, rfl, rfl, rfl⟩, rfl⟩
  · simp only [not_or, Bool.not_eq_true] at h
    obtain ⟨-, -, -, -, hI, hG, hA⟩ := signOffs_soFar st hN h.1 h.2.1 h.2.2
    exact ⟨hI, hG, hA⟩

/-- The copy's sign-off pass meets the rule. -/
theorem signOffsFor_copy : SignOffsFor settleSignOffs := fun st hN => signOffs_settled st hN

/-! ## The rule fixes the output -/

theorem signOffOne_unique {k : Nat} {X Y Z : Stepping} (h1 : SignOffOne k X Y) (h2 : SignOffOne k X Z) : Y = Z := by
  by_cases hs : SignedOff X.s (X.s.tasks.getD k default)
  · obtain ⟨a1, e1, m1, f1⟩ := h1.1 hs
    obtain ⟨a2, e2, m2, f2⟩ := h2.1 hs
    obtain ⟨es, ee⟩ := movesFrom_unique m1 m2
    subst ee
    exact stepping_eq es (f1.trans f2.symm) (a1.trans a2.symm)
  · rw [h1.2 hs, h2.2 hs]

/-- The rule fixes the pass's output. -/
theorem signOffs_unique {st out out' : Stepping} (h1 : SignOffsSettled st out) (h2 : SignOffsSettled st out') :
    out = out' := by
  by_cases hg : st.s.attests = true ∨ st.s.lingers = true ∨ AcceptanceHeld st.s
  · rw [h1.1 hg, h2.1 hg]
  · simp only [not_or, Bool.not_eq_true] at hg
    obtain ⟨X, hX0, hXn, hX⟩ := h1.2 hg.1 hg.2.1 hg.2.2
    obtain ⟨Y, hY0, hYn, hY⟩ := h2.2 hg.1 hg.2.1 hg.2.2
    have key : ∀ k, k ≤ st.s.tasks.length → X k = Y k := by
      intro k
      induction k with
      | zero => intro _; rw [hX0, hY0]
      | succ k ih =>
        intro hk
        have hXY := ih (by omega)
        have h' := hY k (by omega)
        rw [← hXY] at h'
        exact signOffOne_unique (hX k (by omega)) h'
    rw [← hXn, ← hYn]
    exact key _ (Nat.le_refl _)

/-- Where the tasks' ids are distinct, an output in the rule's relation is the copy's sign-off pass. -/
theorem signOffs_is_the_copy {st out : Stepping} (hN : (st.s.tasks.map (·.id)).Nodup) (h : SignOffsSettled st out) :
    out = settleSignOffs st :=
  signOffs_unique h (signOffs_settled st hN)

/-- A pass that differs from the copy at one stepping whose tasks' ids are distinct fails the rule. -/
theorem refutes_of_differs {p : Stepping → Stepping} (st : Stepping) (hN : (st.s.tasks.map (·.id)).Nodup)
    (hd : p st ≠ settleSignOffs st) : ¬ SignOffsFor p :=
  fun h => hd (signOffs_is_the_copy hN (h st hN))

/-! ## Exactly once -/

/-- An entry leaves the entered task at the place it enters. -/
theorem entry_at {B : Stepping} {i : Nat} {T' : Task} {mb : Bool} {c : Handoff} {reason : String}
    {ended : Notice} {suffix : List Effect} {s' : State} {effs : List Effect} (hi : i < B.s.tasks.length)
    (h : Entry B i T' mb c reason ended suffix s' effs) : (s'.tasks.getD i default).«at» = T'.«at» := by
  have hout : ∀ {next : State} {last : Core.EffectID} {ra : List AgentOccupant} {pre suf : List Effect} (X : Task),
      EntryOutput next last ra pre suf s' effs → next.tasks = B.s.tasks.set i X → X.«at» = T'.«at» →
        (s'.tasks.getD i default).«at» = T'.«at» :=
    fun {next _ _ _ _} X ho ht hX => by
      rw [ho.1]
      show (next.tasks.getD i default).«at» = T'.«at»
      rw [ht, getD_set_self hi]
      exact hX
  unfold Entry at h
  dsimp only at h
  obtain ⟨h1, h2, h3, h4, h5, h6, h7⟩ := h
  cases hh : (retroHoldOf B.s T').2
  · cases hc : childrenHold B T' ended.phase
    · by_cases ha : (stepAt T' T'.«at»).1.phase = Accepting
      · exact hout _ (h3 hh hc ha) rfl rfl
      · refine by_prop (h4 hh hc ha)
          (fun hb => And.intro (h5 hh hc ha hb) (And.intro (h6 hh hc ha hb) (h7 hh hc ha hb)))
          (fun ho => hout _ ho rfl (by first | rfl | (split <;> rfl) | (dsimp only; split <;> rfl))) (fun hr => ?_)
        obtain ⟨i5, i6, i7⟩ := hr
        refine by_bool i5 (fun ht => And.intro (i6 ht) (i7 ht))
          (fun ho => hout _ ho rfl (by first | rfl | (split <;> rfl) | (dsimp only; split <;> rfl))) (fun hr => ?_)
        obtain ⟨j6, j7⟩ := hr
        exact by_bool j6 j7 (fun ho => hout _ ho rfl (by first | rfl | (split <;> rfl) | (dsimp only; split <;> rfl)))
          (fun ho => hout _ ho rfl (by first | rfl | (split <;> rfl) | (dsimp only; split <;> rfl)))
    · exact hout _ (h2 hh hc) rfl rfl
  · exact hout _ (h1 hh) rfl rfl

/-- `x + 1` is never `x`, overflow or not. -/
theorem succ_ne_self (x : Int64) : x + 1 ≠ x := by
  intro h
  have h2 : (1 + x) - x = x - x := by rw [Int64.add_comm, h]
  rw [Int64.add_sub_cancel, Int64.sub_self] at h2
  exact absurd h2 (by decide)

/-- The task a sign-off moves no longer stands at the acceptance whose sign-off moved it: it stands at the place after,
or it is done, which is not running. -/
theorem signOffOne_leaves {k : Nat} {X Y : Stepping} (hk : k < X.s.tasks.length) (h : SignOffOne k X Y)
    (hs : SignedOff X.s (X.s.tasks.getD k default)) (ha : X.s.attests = false) :
    (Y.s.tasks.getD k default).«at» ≠ (X.s.tasks.getD k default).«at» ∨
      (Y.s.tasks.getD k default).state ≠ TaskRunning := by
  obtain ⟨-, _, hM, -⟩ := h.1 hs
  unfold MovesFrom at hM
  dsimp only at hM
  by_cases hl : (X.s.tasks.getD k default).«at» + 1 > Int64.ofNat (X.s.tasks.getD k default).line.length
  · right
    rw [(hM.1 hl).1]
    show ((X.s.tasks.set k { X.s.tasks.getD k default with state := doneState X.s (X.s.tasks.getD k default) }).getD
      k default).state ≠ TaskRunning
    rw [getD_set_self hk]
    simp only [doneState, ha, Bool.false_and, Bool.false_eq_true, ↓reduceIte]
    decide
  · left
    rw [entry_at (by exact hk) (hM.2 hl)]
    exact succ_ne_self _

/-- One task's sign-off leaves every other task, the count of tasks and the fields the rule's guards read. -/
theorem signOffOne_frame {k : Nat} {X Y : Stepping} (h : SignOffOne k X Y) :
    (∀ j, j ≠ k → Y.s.tasks.getD j default = X.s.tasks.getD j default) ∧
      Y.s.tasks.length = X.s.tasks.length ∧ Guards Y.s X.s := by
  by_cases hs : SignedOff X.s (X.s.tasks.getD k default)
  · obtain ⟨-, _, hM, -⟩ := h.1 hs
    refine ⟨fun j hj => movesFrom_other hM hj, ?_, movesFrom_guards hM⟩
    unfold MovesFrom at hM
    dsimp only at hM
    by_cases hl : (X.s.tasks.getD k default).«at» + 1 > Int64.ofNat (X.s.tasks.getD k default).line.length
    · rw [(hM.1 hl).1]
      exact List.length_set
    · obtain ⟨T, hT⟩ := entry_tasks (hM.2 hl)
      rw [hT]
      exact List.length_set
  · rw [h.2 hs]
    exact ⟨fun _ _ => rfl, rfl, ⟨rfl, rfl, rfl, rfl, rfl⟩⟩

/-- Exactly once: in the pass's chain, a task signed off when the pass reaches it stands, after the whole pass, no
longer at the acceptance whose sign-off moved it (at another place, or not running), so a later pass reads that
sign-off no more. -/
theorem signed_place_left {st out : Stepping} (h : SignOffsSettled st out) (ha : st.s.attests = false)
    (hl : st.s.lingers = false) (hh : ¬ AcceptanceHeld st.s) :
    ∃ X : Nat → Stepping, X 0 = st ∧ X st.s.tasks.length = out ∧
      ∀ k < st.s.tasks.length, SignedOff (X k).s ((X k).s.tasks.getD k default) →
        (out.s.tasks.getD k default).«at» ≠ ((X k).s.tasks.getD k default).«at» ∨
          (out.s.tasks.getD k default).state ≠ TaskRunning := by
  obtain ⟨X, h0, hn, hX⟩ := h.2 ha hl hh
  have hlen : ∀ m, m ≤ st.s.tasks.length → (X m).s.tasks.length = st.s.tasks.length ∧ (X m).s.attests = false := by
    intro m
    induction m with
    | zero => intro _; rw [h0]; exact ⟨rfl, ha⟩
    | succ m ih =>
      intro hm
      obtain ⟨-, hL, hG⟩ := signOffOne_frame (hX m (by omega))
      obtain ⟨i1, i2⟩ := ih (by omega)
      exact ⟨hL.trans i1, hG.1.trans i2⟩
  refine ⟨X, h0, hn, fun k hk hs => ?_⟩
  have hkeep : ∀ m, k + 1 ≤ m → m ≤ st.s.tasks.length →
      (X m).s.tasks.getD k default = (X (k + 1)).s.tasks.getD k default := by
    intro m
    induction m with
    | zero => intro h1; omega
    | succ m ih =>
      intro h1 h2
      by_cases hm : m + 1 = k + 1
      · rw [hm]
      · rw [(signOffOne_frame (hX m (by omega))).1 k (by omega)]
        exact ih (by omega) (by omega)
  rw [← hn, hkeep _ (by omega) (Nat.le_refl _)]
  obtain ⟨hL, hA⟩ := hlen k (by omega)
  exact signOffOne_leaves (by rw [hL]; exact hk) (hX k hk) hs hA

/-- Where no task stands signed off, the rule leaves the stepping. -/
theorem signOffs_none {st out : Stepping} (h : SignOffsSettled st out)
    (hn : ∀ k < st.s.tasks.length, ¬ SignedOff st.s (st.s.tasks.getD k default)) : out = st := by
  by_cases hg : st.s.attests = true ∨ st.s.lingers = true ∨ AcceptanceHeld st.s
  · exact h.1 hg
  · simp only [not_or, Bool.not_eq_true] at hg
    obtain ⟨X, h0, hX, hR⟩ := h.2 hg.1 hg.2.1 hg.2.2
    have key : ∀ k, k ≤ st.s.tasks.length → X k = st := by
      intro k
      induction k with
      | zero => intro _; exact h0
      | succ k ih =>
        intro hk
        have hXk := ih (by omega)
        have hs : ¬ SignedOff (X k).s ((X k).s.tasks.getD k default) := by rw [hXk]; exact hn k (by omega)
        rw [(hR k (by omega)).2 hs, hXk]
    rw [← hX]
    exact key _ (Nat.le_refl _)

/-! ## Fixtures -/

def ownerClaim : String := "L-1/architect"

/-- A step of a line, with its claim, whether it implements, and whether it is the owner's. -/
def fixStep (phase role claim : String) (impl : Bool := false) (own : Bool := false) : LineStep :=
  { (default : LineStep) with phase, role, claim, implements := impl, owner := own }

/-- The default steps' line: the implementer, the reviewer, the owner's acceptance, the retro and the merge. -/
def defaultLine : List LineStep :=
  [fixStep Implementing Implementer "i" true, fixStep Reviewing Reviewer "r",
   fixStep Accepting Architect ownerClaim false true, fixStep Retro Implementer "i", fixStep Merging Merger "m"]

/-- The reviewer's completed row of task `a`'s review, place 2: the report the acceptance accepts. -/
def reviewRow : Row := { (default : Row) with
  task := "a", place := 2, role := Reviewer, claim := "r", commit := "h1", summary := "approved", record := "rec-r",
  version := 1, report := "{\"head\":\"h1\"}", session := "s-r", completed := 150 }

/-- The owner's sign-off of task `a`'s acceptance, place 3, as the loader presents it: the acceptance's row completed at
the moment of the sign-off, holding nothing else. -/
def signOffRow : Row := { (default : Row) with task := "a", place := 3, role := Architect, completed := 200 }

/-- Task `a` of `L-7`, a plan that does not attest, stands at its owner's acceptance (place 3) on the default steps'
line, signed off; the reviewer's run of entry 1 and the acceptance's run are kept. -/
def signedState : State := { (default : State) with
  issue := "L-7", tree := "L-1", generation := 1, owner := ownerClaim, lastEffect := 4,
  tasks := [{ (default : Task) with id := "a", «at» := 3, state := TaskRunning, line := defaultLine }],
  runs := [{ (default : Run) with task := "a", place := 2, role := Reviewer, claim := "r", entry := 1, given := true },
           { (default : Run) with task := "a", place := 3, role := Architect, claim := ownerClaim }],
  rows := [reviewRow, signOffRow] }

/-- `signedState` as the sign-off pass reaches it in a `Settle` at 300. -/
def signedAt : Stepping := { s := signedState, effects := [], «at» := 300 }

/-- `signedState` with an issue beneath `L-7` still in the workflow. -/
def beneathState : State := { signedState with beneath := ["L-9"] }

/-- `signedState` with a root resting on `L-7`'s approval still in the workflow. -/
def restingState : State := { signedState with resting := [{ key := "L-20", steps := ["spec"], phase := Implementing }] }

/-- `signedState` with an open Dispatch child. -/
def openChildState : State := { signedState with openChildren := [{ key := "L-8", status := "todo", cycle := "" }] }

/-! ## The axioms check -/

/-- info: 'Workflow.SignOffRules.signOffs_settled' depends on axioms: [propext, Classical.choice, Quot.sound] -/
#guard_msgs in #print axioms signOffs_settled
/-- info: 'Workflow.SignOffRules.signOffsFor_copy' depends on axioms: [propext, Classical.choice, Quot.sound] -/
#guard_msgs in #print axioms signOffsFor_copy
/-- info: 'Workflow.SignOffRules.signOffs_unique' depends on axioms: [propext, Classical.choice, Quot.sound] -/
#guard_msgs in #print axioms signOffs_unique
/-- info: 'Workflow.SignOffRules.signOffs_is_the_copy' depends on axioms: [propext, Classical.choice, Quot.sound] -/
#guard_msgs in #print axioms signOffs_is_the_copy
/-- info: 'Workflow.SignOffRules.refutes_of_differs' depends on axioms: [propext, Classical.choice, Quot.sound] -/
#guard_msgs in #print axioms refutes_of_differs
/-- info: 'Workflow.SignOffRules.signOffs_frame' depends on axioms: [propext, Classical.choice, Quot.sound] -/
#guard_msgs in #print axioms signOffs_frame
/-- info: 'Workflow.SignOffRules.signOffs_none' depends on axioms: [propext, Classical.choice, Quot.sound] -/
#guard_msgs in #print axioms signOffs_none
/-- info: 'Workflow.SignOffRules.signed_place_left' depends on axioms: [propext, Classical.choice, Quot.sound] -/
#guard_msgs in #print axioms signed_place_left

end SignOffRules

end Workflow
