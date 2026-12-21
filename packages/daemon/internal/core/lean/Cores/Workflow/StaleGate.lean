import Cores.Workflow.CaseRules
import Cores.Workflow.Rows.EnterFields
import Cores.Workflow.Witnesses.Round

/-!
# The steps that run again at the merge are the steps the merge waits for (INFRA-6532 S3)

When the approval resets at the merge, its stale steps run again in place there (`stalePlaces`, `Step.lean`; INFRA-3570
R13, R24). The merge waits for two things: the approval (A8: the merger merges only while the approval reads yes, and
only the reviewer's run again at the merge sets it to yes again, `reviewOn` at `reviewRerun`), and the gate, which
waits for the current pass of every step at which it reads attested inputs (`attesterCovered`, `Attest.lean:650-661`,
read by `mergeAttested`,
`Attest.lean:813-821`). LEGION ruled on 2026-12-18 that the steps that run again are "exactly those whose current pass at
the head the merge's gate waits for" (18:37Z), and to keep the plan reviews the gate counts (18:41Z). A narrower
selection leaves the merge waiting on a stale step that never runs again (`Faults/StaleNarrowed.lean`, the gate's plan
review; `Faults/StaleReviewerDropped.lean`, the approval's reviewer); a broader one runs again a step the merge never
waits for (`Faults/StaleBroad.lean`).

On a plan that attests, `stalePlaces` is defined from what the merge waits for (`gateStalePlaces`), so the two cannot
drift:

- `stale_eq_gate`: a place is stale exactly where the merge waits for it (`GatePlace`), by construction.
- `gate_places_rerun` (`GateRerun`): every place at which the gate reads attested inputs, before the merge, runs again.
- `reruns_gated` (`RerunGated`): every place that runs again is one the merge waits for.
- `resetApproval_reruns_reviewer` (`ResetRerunsReviewer`): a reset at the merge puts the reviewer's step among the
  task's reruns, so the approval can read yes again.

On a plan without attestations the gate reads no attested inputs, the merge waits for the approval alone, and
`stalePlaces` keeps the selection by type (`typedStalePlaces`). G4, no wait for ever at an approval that reads no
(INFRA-6532 R7, R13), is not vacuous on either kind of plan (`g4_attesting`, `g4_reviewer_early`,
`g4_reviewer_other_type`, `g4_no_inputs`, `g4_unattested`): a new commit that is no merge of main at the merge (R13
v117, with the owner's answer to D7) owes the reviewer's step again, and once that step passes at the reviewer's new
approval the merger is told to merge.
-/

namespace Workflow.StaleGate

open Workflow
open Workflow.Rows.Fixtures (lineStep implementer outliner task)
open Workflow.Witnesses.Round (reviewer merger atMerge approval appReview pull stepping)

/-! ## A step place is a place of the line -/

theorem placesFrom_all_cons (step : LineStep) (rest : List LineStep) (p : Int64) :
    placesFrom (fun _ => true) (step :: rest) p = p :: placesFrom (fun _ => true) rest (p + 1) := rfl

theorem ofNat_succ_eq (k : Nat) : Int64.ofNat k + 1 = Int64.ofNat (k + 1) := by
  rw [Int64.ofNat_add k 1]
  rfl

/-- The `k`-th place from `start` is a place of the line, for each `k` below its length. -/
theorem ofNat_mem_places : ∀ (l : List LineStep) (k : Nat) (start : Int64), k < l.length →
    start + Int64.ofNat k ∈ placesFrom (fun _ => true) l start
  | [], _, _, h => absurd h (Nat.not_lt_zero _)
  | _ :: _, 0, start, _ => by
    rw [placesFrom_all_cons, show Int64.ofNat 0 = 0 from rfl, Int64.add_zero]
    exact List.mem_cons.mpr (Or.inl rfl)
  | _ :: rest, k + 1, start, h => by
    rw [placesFrom_all_cons]
    have ih := ofNat_mem_places rest k (start + 1) (Nat.lt_of_succ_lt_succ h)
    rw [Int64.add_assoc, Int64.add_comm 1, ofNat_succ_eq] at ih
    exact List.mem_cons_of_mem _ ih

/-- A place at which `t`'s line has a step is one of the line's places. -/
theorem mem_places_of_stepAt {t : Task} {p : Int64} (h : (stepAt t p).2 = true) :
    p ∈ placesFrom (fun _ => true) t.line 1 := by
  unfold stepAt at h
  split at h
  · simp at h
  · rename_i hc
    simp only [Bool.or_eq_true, decide_eq_true_eq, not_or] at hc
    have h1 : 1 ≤ p := Int64.not_lt.mp hc.1
    have h2 : p ≤ Int64.ofNat t.line.length := Int64.not_lt.mp hc.2
    have hk := CaseRules.index_lt h1 h2
    have h1' : (1 : Int64).toInt = 1 := by decide
    have hmax := Int64.toInt_le p
    have hm : Int64.maxValue.toInt = 2 ^ 63 - 1 := by decide
    have h1i : 1 ≤ p.toInt := by
      have h1t := Int64.le_iff_toInt_le.mp h1
      rwa [h1'] at h1t
    have e1 : (p - 1).toInt = p.toInt - 1 := by
      rw [Int64.toInt_sub, h1']
      apply Int.bmod_eq_of_le <;> omega
    have h0 : 0 ≤ p - 1 := by
      have h00 : (0 : Int64).toInt = 0 := by decide
      rw [Int64.le_iff_toInt_le, e1, h00]
      omega
    have e : 1 + Int64.ofNat (p - 1).toNatClampNeg = p := by
      rw [Int64.ofNat_toNatClampNeg _ h0, Int64.add_comm, Int64.sub_add_cancel]
    have hmem := ofNat_mem_places t.line _ 1 hk
    rwa [e] at hmem

theorem stepAt_ok {t : Task} {p : Int64} (h : isStepPlace t p = true) : (stepAt t p).2 = true := by
  unfold isStepPlace at h
  generalize stepAt t p = q at h ⊢
  obtain ⟨step, ok⟩ := q
  simp only [Bool.and_eq_true] at h
  exact h.1.1

/-! ## The places the merge waits for -/

/-- `p` is a step place of `t`'s line before its merge (`isStepPlace`) whose current pass at the head the merge waits
for: the reviewer's (`rolePlace t Reviewer`), whose decision is the approval (A8), or one at which the gate reads attested
inputs (`attestedInputs`, as `attesterCovered` reads them), with `testing` off only of the type review (a reset with no
new commit, a dismissal or a request for changes, leaves the testers' passes current: LEGION's Q3, Q9; `resetBy`). -/
def GatePlace (s : State) (t : Task) (testing : Bool) (p : Int64) : Prop :=
  p < mergePlace t ∧ isStepPlace t p = true ∧
    (p = rolePlace t Reviewer ∨ attestedInputs s t p ≠ [] ∧ (testing = true ∨ (stepAt t p).1.type = TypeReview))

instance (s : State) (t : Task) (testing : Bool) (p : Int64) : Decidable (GatePlace s t testing p) := by
  unfold GatePlace; infer_instance

/-- On a plan that attests, the steps that run again in place at the merge when the approval ends are exactly the places
the merge waits for (LEGION 2026-12-18 18:37Z and 18:41Z; INFRA-3570 R13, R24; A8). It holds by construction:
`stalePlaces` is defined from them (`gateStalePlaces`, `Step.lean`). -/
theorem stale_eq_gate {s : State} {t : Task} {testing : Bool} {p : Int64} (ha : s.attests = true) :
    p ∈ stalePlaces s t testing ↔ GatePlace s t testing p := by
  unfold stalePlaces gateStalePlaces GatePlace
  rw [ite_eq_left ha, List.mem_filter]
  simp only [Bool.and_eq_true, decide_eq_true_eq, Bool.or_eq_true, beq_iff_eq, Bool.not_eq_true',
    List.isEmpty_eq_false_iff, and_assoc]
  exact ⟨fun h => h.2, fun h => ⟨mem_places_of_stepAt (stepAt_ok h.2.1), h⟩⟩

/-- On a plan that attests, `sel` selects each step place before the merge at which the gate reads attested inputs
(`attesterCovered`), with `testing` off each of the type review. -/
def GateRerun (sel : State → Task → Bool → List Int64) : Prop :=
  ∀ s t testing p, s.attests = true → p < mergePlace t → isStepPlace t p = true → attestedInputs s t p ≠ [] →
    (testing = true ∨ (stepAt t p).1.type = TypeReview) → p ∈ sel s t testing

/-- Every place the merge's gate waits on runs again when the approval ends (LEGION 2026-12-18 18:41Z: "keep the broad
selection; there is no contradiction"; INFRA-3570 R13: the gate waits for the current pass of each attesting step, and
R24: a step of type testing or review attests). Without it the gate waits on a stale pass that never runs again: a
stall (`Faults/StaleNarrowed.lean`). Since `stalePlaces` is defined from the gate (`stale_eq_gate`), it needs no premise
on the line: neither Go's loader contract (`record/attestations.go:18-19`, `AttestingStep`) nor a step's place. -/
theorem gate_places_rerun : GateRerun stalePlaces := fun _ _ _ _ ha hm hs hin hty =>
  (stale_eq_gate ha).2 ⟨hm, hs, Or.inr ⟨hin, hty⟩⟩

/-- On a plan that attests, `sel` runs again only places the merge waits for. -/
def RerunGated (sel : State → Task → Bool → List Int64) : Prop :=
  ∀ s t testing p, s.attests = true → p ∈ sel s t testing → GatePlace s t testing p

/-- Every step that runs again at the merge on a plan that attests is one whose current pass the merge waits for
(LEGION 2026-12-18 18:37Z): no tester before the last implementation step (`Faults/StaleBroad.lean`). -/
theorem reruns_gated : RerunGated stalePlaces := fun _ _ _ _ ha hp => (stale_eq_gate ha).1 hp

private theorem allPlaces_lower : ∀ (l : List LineStep) (k : Nat), k + l.length < 2 ^ 62 →
    ∀ p ∈ placesFrom (fun _ => true) l (Int64.ofNat (k + 1)), (k : Int) + 1 ≤ p.toInt
  | [], _, _, _, h => by simp [placesFrom] at h
  | step :: rest, k, hb, p, hp => by
    have hr : k + 1 + rest.length < 2 ^ 62 := by simp at hb; omega
    rw [placesFrom_all_cons, Rows.ofNat_succ k, List.mem_cons] at hp
    rcases hp with h | h
    · subst p
      rw [Rows.ofNat_toInt (k := k + 1) (by omega)]
      omega
    · have h := allPlaces_lower rest (k + 1) hr p h
      omega

/-- In the line-length domain of `Rows.Contract`, the place counter cannot wrap. -/
theorem allPlaces_nodup : ∀ (l : List LineStep) (k : Nat), k + l.length < 2 ^ 62 →
    (placesFrom (fun _ => true) l (Int64.ofNat (k + 1))).Nodup
  | [], _, _ => by simp [placesFrom]
  | step :: rest, k, hb => by
    have hr : k + 1 + rest.length < 2 ^ 62 := by simp at hb; omega
    rw [placesFrom_all_cons, Rows.ofNat_succ k, List.nodup_cons]
    refine ⟨?_, allPlaces_nodup rest (k + 1) hr⟩
    intro h
    have hle := allPlaces_lower rest (k + 1) hr _ h
    rw [Rows.ofNat_toInt (k := k + 1) (by omega)] at hle
    omega

private theorem filter_eq_single {a : Int64} : ∀ l : List Int64, l.Nodup → a ∈ l →
    l.filter (· == a) = [a]
  | [], _, h => by simp at h
  | b :: bs, hn, hm => by
    rw [List.nodup_cons] at hn
    by_cases hb : b = a
    · subst b
      have hz : bs.filter (· == a) = [] := List.filter_eq_nil_iff.mpr fun x hx => by
        have hne : x ≠ a := fun h => hn.1 (h ▸ hx)
        simp [hne]
      simp [hz]
    · have htail : a ∈ bs := (List.mem_cons.mp hm).resolve_left (Ne.symm hb)
      simp [hb, filter_eq_single bs hn.2 htail]

theorem joinReruns_singleton {t : Task} {p : Int64} (bounded : t.line.length < 2 ^ 62)
    (empty : t.reruns = []) (place : (stepAt t p).2 = true) :
    joinReruns t [p] = [p] := by
  simpa [joinReruns, empty, beq_comm] using
    filter_eq_single _ (allPlaces_nodup t.line 0 (by simpa using bounded)) (mem_places_of_stepAt place)

/-! ## The reviewer's step runs again -/

/-- What `resetApproval` leaves of the task at `ti`, where the approval read yes and the task stood at its merge: its
reruns joined with `stale`. Restated for Go 095e77b9 (`hstand`): a reset joins reruns only to a task standing at its
merge. -/
theorem resetApproval_reruns {st : Stepping} {ti : Nat} {why : String} {stale : List Int64} {newCommit : Bool}
    (hti : ti < st.s.tasks.length) (hyes : st.s.pullRequest.approval.yes = true)
    (hstand : standing (st.s.tasks.getD ti default) = Merging) :
    ((resetApproval st ti why stale newCommit).s.tasks.getD ti default).reruns =
      joinReruns (st.s.tasks.getD ti default) stale := by
  rw [Rows.resetApproval_merging hyes hstand, Rows.rerunAgain_tasks]
  dsimp only
  rw [Rows.putTask_getD_same hti]

theorem mem_joinReruns {t : Task} {stale : List Int64} {p : Int64}
    (hl : p ∈ placesFrom (fun _ => true) t.line 1) (hp : p ∈ stale) : p ∈ joinReruns t stale := by
  unfold joinReruns
  rw [List.mem_filter]
  exact ⟨hl, by simp [hp]⟩

/-- On a plan that attests, a reset of the approval at the merge puts the approval's own step, the reviewer's, among the
task's reruns where it is a step place before the merge: the merger merges only while the approval reads yes (A8), and
only the reviewer's run again at the merge sets it to yes again (`reviewOn` at `reviewRerun`). `sel` is the stale
that did not end" is "the approval reads yes", equal strength. Restated for Go 4d334b0d's `newCommit`: the reset is given
the selection's own testing flag, as `resetOn` gives it. Restated for Go 095e77b9: the task stands at its merge
(`standing t = Merging`), where alone a reset joins reruns. -/
def ResetRerunsReviewer (sel : State → Task → Bool → List Int64) : Prop :=
  ∀ st ti why testing,
    let t := st.s.tasks.getD ti default
    ti < st.s.tasks.length → standing t = Merging → st.s.attests = true → st.s.pullRequest.approval.yes = true →
    rolePlace t Reviewer < mergePlace t →
    isStepPlace t (rolePlace t Reviewer) = true →
    rolePlace t Reviewer ∈ ((resetApproval st ti why (sel st.s t testing) testing).s.tasks.getD ti default).reruns

/-- G4 on a plan that attests (INFRA-6532 R7; R13; A8): a reset runs the reviewer's step again, also where the gate
reads no attested inputs there (before the last implementation step, of a type other than review, or of a task with no
implementation inputs: `S3Sheet.GateTie`'s finding, `Faults/StaleReviewerDropped.lean`). -/
theorem resetApproval_reruns_reviewer : ResetRerunsReviewer stalePlaces := by
  intro st ti why testing
  dsimp only
  intro hti hstand ha hyes hm hs
  rw [resetApproval_reruns hti hyes hstand]
  exact mem_joinReruns (mem_places_of_stepAt (stepAt_ok hs)) ((stale_eq_gate ha).2 ⟨hm, hs, Or.inl rfl⟩)

/-! ## G4 on both kinds of plan -/

/-- An attesting review: implement (1), review (2, attests), merge (3). The reviewer's step is a gate place. -/
def attestingLine : List LineStep := [implementer, { reviewer with attests := true }, merger]

/-- Line (a): implement (1), review (2, attests), implement (3), merge (4). The gate reads nothing at the review, which
is before the last implementation step. -/
def reviewerEarlyLine : List LineStep := [implementer, { reviewer with attests := true }, implementer, merger]

/-- Line (b): implement (1), a reviewer-role step of the type planning (2), merge (3). It attests nothing. -/
def reviewerOtherTypeLine : List LineStep :=
  [implementer, lineStep Reviewing Reviewer false false TypePlanning, merger]

/-- Line (c): outline (1, implements nothing), review (2, attests), merge (3). The task implements nothing and needs
nothing, so it has no implementation inputs and the gate reads nothing on its line. -/
def noInputsLine : List LineStep := [outliner, { reviewer with attests := true }, merger]

/-- A plan without attestations: implement (1), review (2), merge (3). -/
def unattestedLine : List LineStep := [implementer, reviewer, merger]

/-- Task `a` at its merge, the last place of `line`, the plan attesting where `attests`, the approval of its own pull
request reading yes at `h1`. Restated from S3's `pendingAt`, whose open read of the commits from `h1` to `h2` no longer
exists (the owner's answer to D7). -/
def approvedAt (attests : Bool) (line : List LineStep) : State :=
  { atMerge (approval true) with attests, tasks := [task "a" line (Int64.ofNat line.length)],
                                 pullRequest := { (atMerge (approval true)).pullRequest with head := "h1" } }

/-- The change of task `a`'s own pull request from `h1` to `h2`, a new commit that is no merge of main (`newWork`; R13
v117, the owner's answer to D7): the approval resets with the testing and review steps stale (Q9). -/
def newCommit : PullRequestEvent :=
  { task := "a", tells := false, newWork := true, pullRequest := (atMerge (approval false)).pullRequest }

/-- What the copy's change leaves (`changeOn`): the approval reading no, its stale steps joined to task `a`'s reruns.
Restated from S3's answer of the read that found a commit that is no forward merge, which reached the same reruns. -/
def ended (attests : Bool) (line : List LineStep) : Stepping :=
  changeOn (stepping (approvedAt attests line)) 0 newCommit

/-- The reviewer's approval of `h2` at the rerun's entry (2). -/
def reapproved : ReviewDecision :=
  { (default : ReviewDecision) with state := DecisionApproved, head := "h2", entry := 2, review := 12 }

def reapproval : Review := { appReview DecisionApproved 2 with id := 12 }

/-- The reviewer's approval of `h2` sets the approval to yes (`startApproval`, as `reviewOn` does), and the review step's
run again passes (`rerunPassed`, as `settleRound` does at an approved round). -/
def passed (attests : Bool) (line : List LineStep) : Stepping :=
  rerunPassed (startApproval (ended attests line) reapproved reapproval) 0 2 default

/-- An owed start or held start of task `a`'s step at `place`, among `effects`: G4's conclusion
(`ResetOwesRerun`, `Round.lean`). -/
def OwesAt (effects : List Effect) (place : Int64) : Prop :=
  ∃ f ∈ effects, (f.kind = EffectOweTask ∨ f.kind = EffectAwaitAgent) ∧ f.owe.task = "a" ∧ f.owe.place = place

instance (effects : List Effect) (place : Int64) : Decidable (OwesAt effects place) := by
  unfold OwesAt; infer_instance

/-- The merger told to merge `h2` (A8), among `effects`. -/
def TellsMerge (effects : List Effect) : Prop :=
  ∃ f ∈ effects, f.kind = EffectRoleMessage ∧ f.message.role = Merger ∧
    f.message.body = mergeMayWords (pull "h2" MergeStateClean) "h2"

instance (effects : List Effect) : Decidable (TellsMerge effects) := by
  unfold TellsMerge; infer_instance

/-- G4 on task `a`'s `line`, its reviewer at place 2: the copy's stale selection is the reviewer's place alone, the new
commit that resets the approval owes the reviewer's start there and does not tell the merger to merge, and once that
step passes at the reviewer's new approval the merger is told to merge. -/
def G4Holds (attests : Bool) (line : List LineStep) : Prop :=
  stalePlaces (approvedAt attests line) ((approvedAt attests line).tasks.getD 0 default) true = [2] ∧
    ((ended attests line).s.tasks.getD 0 default).reruns = [2] ∧
    OwesAt (ended attests line).effects 2 ∧ ¬ TellsMerge (ended attests line).effects ∧
    TellsMerge (passed attests line).effects

instance (attests : Bool) (line : List LineStep) : Decidable (G4Holds attests line) := by
  unfold G4Holds; infer_instance

/-- G4 on a plan that attests, the reviewer's step a gate place (INFRA-6532 R7; R13; LEGION 2026-12-17 23:31Z, points
1-4). -/
theorem g4_attesting : G4Holds true attestingLine := by decide +kernel

/-- G4 on a plan that attests, line (a): the review before the last implementation step. -/
theorem g4_reviewer_early : G4Holds true reviewerEarlyLine := by decide +kernel

/-- G4 on a plan that attests, line (b): the reviewer-role step of the type planning. -/
theorem g4_reviewer_other_type : G4Holds true reviewerOtherTypeLine := by decide +kernel

/-- G4 on a plan that attests, line (c): a task with no implementation inputs. -/
theorem g4_no_inputs : G4Holds true noInputsLine := by decide +kernel

/-- G4 on a plan without attestations (`attests := false`), where the selection is by type (`typedStalePlaces`). -/
theorem g4_unattested : G4Holds false unattestedLine := by decide +kernel

/-- info: 'Workflow.StaleGate.placesFrom_all_cons' does not depend on any axioms -/
#guard_msgs in #print axioms placesFrom_all_cons
/-- info: 'Workflow.StaleGate.ofNat_succ_eq' depends on axioms: [propext, Quot.sound] -/
#guard_msgs in #print axioms ofNat_succ_eq
/-- info: 'Workflow.StaleGate.ofNat_mem_places' depends on axioms: [propext, Quot.sound] -/
#guard_msgs in #print axioms ofNat_mem_places
/-- info: 'Workflow.StaleGate.mem_places_of_stepAt' depends on axioms: [propext, Classical.choice, Quot.sound] -/
#guard_msgs in #print axioms mem_places_of_stepAt
/-- info: 'Workflow.StaleGate.stepAt_ok' depends on axioms: [propext] -/
#guard_msgs in #print axioms stepAt_ok
/-- info: 'Workflow.StaleGate.resetApproval_reruns' depends on axioms: [propext, Classical.choice, Quot.sound] -/
#guard_msgs in #print axioms resetApproval_reruns
/-- info: 'Workflow.StaleGate.mem_joinReruns' depends on axioms: [propext, Classical.choice, Quot.sound] -/
#guard_msgs in #print axioms mem_joinReruns
/-- info: 'Workflow.StaleGate.stale_eq_gate' depends on axioms: [propext, Classical.choice, Quot.sound] -/
#guard_msgs in #print axioms stale_eq_gate
/-- info: 'Workflow.StaleGate.gate_places_rerun' depends on axioms: [propext, Classical.choice, Quot.sound] -/
#guard_msgs in #print axioms gate_places_rerun
/-- info: 'Workflow.StaleGate.reruns_gated' depends on axioms: [propext, Classical.choice, Quot.sound] -/
#guard_msgs in #print axioms reruns_gated
/--
info: 'Workflow.StaleGate.resetApproval_reruns_reviewer' depends on axioms: [propext, Classical.choice, Quot.sound]
-/
#guard_msgs in #print axioms resetApproval_reruns_reviewer
/-- info: 'Workflow.StaleGate.g4_attesting' depends on axioms: [propext, Classical.choice, Quot.sound] -/
#guard_msgs in #print axioms g4_attesting
/-- info: 'Workflow.StaleGate.g4_reviewer_early' depends on axioms: [propext, Classical.choice, Quot.sound] -/
#guard_msgs in #print axioms g4_reviewer_early
/-- info: 'Workflow.StaleGate.g4_reviewer_other_type' depends on axioms: [propext, Classical.choice, Quot.sound] -/
#guard_msgs in #print axioms g4_reviewer_other_type
/-- info: 'Workflow.StaleGate.g4_no_inputs' depends on axioms: [propext, Classical.choice, Quot.sound] -/
#guard_msgs in #print axioms g4_no_inputs
/-- info: 'Workflow.StaleGate.g4_unattested' depends on axioms: [propext, Classical.choice, Quot.sound] -/
#guard_msgs in #print axioms g4_unattested

end Workflow.StaleGate
