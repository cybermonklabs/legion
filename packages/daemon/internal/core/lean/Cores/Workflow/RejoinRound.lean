import Cores.Workflow.SettleAttest

/-!
# A rejoin's round: what was reported or decided before a rejoin decides nothing of the new join

LEGION's ruling of 2026-12-19 11:30:16Z with the fold of case (iv), and its ruling (A) of 12:50:38Z (INFRA-6532;
ClassifyJoinWait's cases (ii) and (iv) on #10082 6f689188). The settle's rejoin (`rejoinAttester`) enters the task's
first attesting step, so it clears that step's round as an entry does (`clearRejoinedRound`), and keeps of the row's
report only the completion's time and verdict (`rejoinedRow`), which the settle's rejoin of a waiting task reads: trigger
(2a)'s recovery, which #10082 holds and main does not. Ruling (A) widens that recovery: a task that implements nothing
and waits for attestation on a row that holds only the kept completion (`unreported`: no report on this join, and no
reviewer's own approval deciding it) is joined again, whatever a person decided, and a person's approval on that row
stays held for the report of the new join.

- `RejoinClears`, over a rejoin function: after the rejoin, the row of the entered step's key holds no report (Commit,
  Record), its completion's time and verdict as before, and no decision but a person's approval it held on an
  `unreported` row; at a reviewer's step no linked pull request holds a decision. `rejoin_clears` proves it of the copy.
- `UnreportedRejoins`, over a settle function: an integration task (`ownsWork = false`) waits for attestation at a step
  whose work stands, its join ready, and whose row is `unreported`. The settle joins it again (`Rejoined`).
  `unreported_rejoins` proves it of the copy.
- `ApprovalAfterRejoin`, over a rejoin and a settle function: on the row the rejoin left, a person's approval recorded
  after it approves no round (`pullRound`, the round the engine reads too: case (ii) through the engine), and any later
  settle of the task waiting for attestation at that step, its row holding no report since the rejoin and a person's
  decision, joins it again rather than passing it (case (ii) through the core's settle). `approval_after_rejoin`
  proves it of the copy.

`Faults/ApprovalAfterRejoin.lean` plants the copy as at 6f689188 and the copy without ruling (A) against them, with the
controls.
-/

namespace Workflow
namespace RejoinRound

open SettleAttest

/-! ## The rows the rejoin leaves -/

/-- A map of the rows that keeps each row's key finds the mapped row `rowOf` found before. -/
theorem rowOf_map (f : Row → Row) (hkey : ∀ r, (f r).task = r.task ∧ (f r).place = r.place ∧ (f r).role = r.role)
    (task : String) (place : Int64) (role : String) : ∀ rows : List Row,
    rowOf (rows.map f) task place role =
      if (rowOf rows task place role).2 then (f (rowOf rows task place role).1, true) else rowOf rows task place role
  | [] => rfl
  | x :: rows => by
    rw [List.map_cons, rowOf_cons, rowOf_cons]
    obtain ⟨h1, h2, h3⟩ := hkey x
    rw [h1, h2, h3, rowOf_map f hkey task place role rows]
    split <;> simp_all

/-- The rows and linked pull requests a rejoin leaves, where it rejoins: each row of the entered step's key is the
`rejoinedRow`, and at a reviewer's step no linked pull request holds a decision. While a task verifies it rejoins
nothing (`SettleAttest.rejoin_verifying`), so the rows are those of the hold. -/
theorem rejoin_rows (st : Stepping) (ti : Nat) (hown : ownsWork (st.s.tasks.getD ti default) = false)
    (hok : (stepAt (st.s.tasks.getD ti default) (firstAttesting (st.s.tasks.getD ti default))).2 = true)
    (hv : aTaskVerifies st.s.tasks = false) :
    (rejoinAttester st ti).s.rows = st.s.rows.map (fun row =>
      if row.task == (st.s.tasks.getD ti default).id && row.place == firstAttesting (st.s.tasks.getD ti default) &&
        row.role == (stepAt (st.s.tasks.getD ti default) (firstAttesting (st.s.tasks.getD ti default))).1.role
      then rejoinedRow row else row) ∧
    (rejoinAttester st ti).s.linked =
      if (stepAt (st.s.tasks.getD ti default) (firstAttesting (st.s.tasks.getD ti default))).1.role == Reviewer
      then withoutLinkedDecisions st.s.linked else st.s.linked := by
  rw [rejoin_full st ti hown hok]
  unfold rejoinedFrom
  simp only [hv, Bool.false_eq_true, ↓reduceIte]
  refine ⟨?_, ?_⟩ <;> first | trivial | rfl

theorem decisionHeld_default : decisionHeld default = false := by decide

/-- No linked pull request holds a decision after `withoutLinkedDecisions`. -/
theorem withoutLinkedDecisions_holds_none (linked : List PullRequest) :
    ∀ pr ∈ withoutLinkedDecisions linked, decisionHeld pr.decision = false := by
  intro pr hpr
  unfold withoutLinkedDecisions at hpr
  split at hpr
  · rename_i h
    simp only [Bool.not_eq_true', List.any_eq_false] at h
    simpa using h pr hpr
  · obtain ⟨q, -, rfl⟩ := List.mem_map.1 hpr
    exact decisionHeld_default

/-- The decision a rejoin leaves on a row it clears: a person's approval it held on an `unreported` row, else none. -/
def heldDecision (row : Row) : ReviewDecision :=
  if unreported row && row.decision.state == DecisionApproved then row.decision else default

/-- Over a rejoin function: the rejoin of an integration task (`ownsWork = false`),
whose line has an attesting step to go back to, where no task of the stepping verifies (while one
does, the rejoin holds the task instead, LEGION's rule), leaves the row of that step's role there with no
report (no Commit and no Record), its completion's time and verdict as they were (the settle's rejoin trigger, (2a)),
and no decision but a person's approval held on an `unreported` row (`heldDecision`); and at a reviewer's step no linked
pull request holds a decision. -/
def RejoinClears (rejoin : Stepping → Nat → Stepping) : Prop :=
  ∀ (st : Stepping) (ti : Nat),
    ownsWork (st.s.tasks.getD ti default) = false →
    (stepAt (st.s.tasks.getD ti default) (firstAttesting (st.s.tasks.getD ti default))).2 = true →
    aTaskVerifies st.s.tasks = false →
    let T := st.s.tasks.getD ti default
    let place := firstAttesting T
    let role := (stepAt T place).1.role
    let R := rowAt (rejoin st ti).s.rows T.id place role
    let R0 := rowAt st.s.rows T.id place role
    R.commit = "" ∧ R.record = "" ∧ R.decision = heldDecision R0 ∧ R.completed = R0.completed ∧
      R.verdict = R0.verdict ∧
      (role = Reviewer → ∀ pr ∈ (rejoin st ti).s.linked, decisionHeld pr.decision = false)

/-- `rowAt`, where `rowOf` finds a row, is that row. -/
theorem rowAt_found {rows : List Row} {task : String} {place : Int64} {role : String}
    (h : (rowOf rows task place role).2 = true) : rowAt rows task place role = (rowOf rows task place role).1 := by
  unfold rowAt
  rcases hr : rowOf rows task place role with ⟨row, ok⟩
  rw [hr] at h
  cases ok
  · simp at h
  · rfl

/-- `rowAt`, where `rowOf` finds none, is the row of no completion with the key. -/
theorem rowAt_missing {rows : List Row} {task : String} {place : Int64} {role : String}
    (h : ¬ (rowOf rows task place role).2 = true) :
    rowAt rows task place role = { (default : Row) with task, place, role } := by
  unfold rowAt
  rcases hr : rowOf rows task place role with ⟨row, ok⟩
  rw [hr] at h
  cases ok
  · rfl
  · exact absurd rfl h

/-- The row `rowAt` answers is of the role it was asked for. -/
theorem rowAt_role (rows : List Row) (task : String) (place : Int64) (role : String) :
    (rowAt rows task place role).role = role := by
  by_cases h : (rowOf rows task place role).2 = true
  · rw [rowAt_found h]; exact (rowOf_key h).2.2
  · rw [rowAt_missing h]

/-- The row of the entered step after the copy's rejoin: the `rejoinedRow` of the row found there, else the row of no
completion `rowAt` answers. -/
theorem rejoin_rowAt (st : Stepping) (ti : Nat) (hown : ownsWork (st.s.tasks.getD ti default) = false)
    (hok : (stepAt (st.s.tasks.getD ti default) (firstAttesting (st.s.tasks.getD ti default))).2 = true)
    (hv : aTaskVerifies st.s.tasks = false) :
    let T := st.s.tasks.getD ti default
    let place := firstAttesting T
    let role := (stepAt T place).1.role
    rowAt (rejoinAttester st ti).s.rows T.id place role =
      if (rowOf st.s.rows T.id place role).2 then rejoinedRow (rowAt st.s.rows T.id place role)
      else rowAt st.s.rows T.id place role := by
  dsimp only
  rw [(rejoin_rows st ti hown hok hv).1]
  generalize st.s.tasks.getD ti default = T
  generalize firstAttesting T = place
  generalize (stepAt T place).1.role = role
  by_cases h : (rowOf st.s.rows T.id place role).2 = true
  · have hk := rowOf_key h
    have hm : (rowOf (st.s.rows.map fun row =>
        if row.task == T.id && row.place == place && row.role == role then rejoinedRow row else row)
        T.id place role).2 = true := by
      rw [rowOf_map _ (fun r => by split <;> exact ⟨rfl, rfl, rfl⟩), if_pos h]
    rw [rowAt_found hm, rowAt_found h, if_pos h, rowOf_map _ (fun r => by split <;> exact ⟨rfl, rfl, rfl⟩), if_pos h]
    obtain ⟨k1, k2, k3⟩ := hk
    simp [k1, k2, k3]
  · have hm : ¬ (rowOf (st.s.rows.map fun row =>
        if row.task == T.id && row.place == place && row.role == role then rejoinedRow row else row)
        T.id place role).2 = true := by
      rw [rowOf_map _ (fun r => by split <;> exact ⟨rfl, rfl, rfl⟩), if_neg h]
      exact h
    rw [rowAt_missing hm, if_neg h, rowAt_missing h]

theorem rejoin_clears : RejoinClears rejoinAttester := by
  intro st ti hown hok hv
  have hrow := rejoin_rowAt st ti hown hok hv
  have hl := (rejoin_rows st ti hown hok hv).2
  dsimp only at hrow hl ⊢
  generalize st.s.tasks.getD ti default = T at hok hrow hl ⊢
  generalize firstAttesting T = place at hok hrow hl ⊢
  generalize (stepAt T place).1.role = role at hrow hl ⊢
  rw [hrow]
  have hlinked : role = Reviewer → ∀ pr ∈ (rejoinAttester st ti).s.linked, decisionHeld pr.decision = false := by
    intro hr
    rw [hl, hr]
    exact withoutLinkedDecisions_holds_none _
  by_cases h : (rowOf st.s.rows T.id place role).2 = true
  · rw [if_pos h]
    exact ⟨rfl, rfl, rfl, rfl, rfl, hlinked⟩
  · rw [if_neg h, rowAt_missing h]
    exact ⟨rfl, rfl, by unfold heldDecision; split <;> rfl, rfl, rfl, hlinked⟩

/-! ## The round on the row the rejoin left -/

theorem round_default_open : (default : Round).outcome ≠ .roundApproved := by decide

/-- A person's approval on a row with no report (no Commit and no Record) approves no round: it waits for the reviewer's
completion (doc.go:824-825). -/
theorem pullRound_unreported_person («at» : Core.Time) (row : Row) (d : ReviewDecision) (pr : Option PullRequest)
    (own : Bool) (hc : row.commit = "") (hr : row.record = "") (hp : d.person = true) :
    (pullRound «at» row d pr own).outcome ≠ .roundApproved := by
  have hd := round_default_open
  unfold pullRound
  simp only [hc, hr, hp, Id.run, pure]
  repeat' split
  all_goals simp_all

/-! ## The settle of a task whose row holds only the kept completion -/

/-- Over a settle function: an integration task (`ownsWork = false`) waits for attestation at a step whose
work stands, its join ready (`WaitsSettled`), whose row there holds only the completion a rejoin kept and no
reviewer's own approval (`WorkUnreported`). If its line has an attesting step to go back to, the settle joins it
again (`Rejoined`), whatever a person decided. -/
def UnreportedRejoins (settle : Stepping → Stepping) : Prop :=
  ∀ (Z : Stepping) (j : Nat), (Z.s.tasks.map (·.id)).Nodup → Z.s.attests = true → Z.s.lingers = false →
    j < Z.s.tasks.length →
    ownsWork (Z.s.tasks.getD j default) = false → WaitsSettled Z.s (Z.s.tasks.getD j default) →
    WorkUnreported Z.s (Z.s.tasks.getD j default) →
    (stepAt (Z.s.tasks.getD j default) (firstAttesting (Z.s.tasks.getD j default))).2 = true →
    aTaskVerifies (SettleAttest.settleAt Z j).s.tasks = false →
    (settle Z).s.tasks.getD j default = Rejoined (Z.s.tasks.getD j default)

theorem unreported_rejoins : UnreportedRejoins settlePass := by
  intro Z j hN ha hl hj hown hw hu hok hv
  obtain ⟨m, -, hr⟩ := settle_rule Z hN ha hl
  have h := hr j hj
  unfold AttestRule at h
  dsimp only at h
  exact ((h.2.1 (Rejoins.waiting ⟨hown, hw, Or.inr (Or.inl hu)⟩) hok).1 hv).1

/-! ## The statement -/

theorem implements_line {U T : Task} (h : U.line = T.line) : implements U = implements T := by
  unfold implements
  rw [h]

theorem firstAttesting_line {U T : Task} (h : U.line = T.line) : firstAttesting U = firstAttesting T := by
  unfold firstAttesting
  rw [h]

theorem stepAt_line {U T : Task} (h : U.line = T.line) (p : Int64) : stepAt U p = stepAt T p := by
  unfold stepAt
  rw [h]

/-- Over a rejoin and a settle function: for the rejoin of an integration task (`ownsWork = false`) that has an
attesting step to go back to, with `R` the row of that step's role there as the rejoin leaves it:

- the round: a person's approval recorded on `R` afterwards approves no round (`pullRound`, the round of doc.go:824-825,
  which the engine's round reads too: case (ii) through the engine);
- the settle: in any later stepping `Z` in which the same task (by id, line and pull-request-work flag) waits for
  attestation at that step, a reviewer's step, its work standing and its join ready (`WaitsSettled`), its row there
  still holding `R`'s report (no report since the rejoin) and a person's decision, the settle joins it again rather than
  passing it (case (ii) through the core's settle). -/
def ApprovalAfterRejoin (rejoin : Stepping → Nat → Stepping) (settle : Stepping → Stepping) : Prop :=
  ∀ (st : Stepping) (ti : Nat),
    ownsWork (st.s.tasks.getD ti default) = false →
    (stepAt (st.s.tasks.getD ti default) (firstAttesting (st.s.tasks.getD ti default))).2 = true →
    aTaskVerifies st.s.tasks = false →
    let T := st.s.tasks.getD ti default
    let place := firstAttesting T
    let step := (stepAt T place).1
    let R := rowAt (rejoin st ti).s.rows T.id place step.role
    (∀ («at» : Core.Time) (d : ReviewDecision) (pr : Option PullRequest) (own : Bool), d.person = true →
      (pullRound «at» { R with decision := d } d pr own).outcome ≠ .roundApproved) ∧
    (∀ (Z : Stepping) (j : Nat), (Z.s.tasks.map (·.id)).Nodup → Z.s.attests = true → Z.s.lingers = false →
      j < Z.s.tasks.length →
      (Z.s.tasks.getD j default).id = T.id →
      ((Z.s.tasks.getD j default).line, (Z.s.tasks.getD j default).pullRequestWork) = (T.line, T.pullRequestWork) →
      (Z.s.tasks.getD j default).«at» = place → step.role = Reviewer → WaitsSettled Z.s (Z.s.tasks.getD j default) →
      (rowAt Z.s.rows T.id place step.role).commit = R.commit →
      (rowAt Z.s.rows T.id place step.role).record = R.record →
      (rowAt Z.s.rows T.id place step.role).decision.person = true →
      aTaskVerifies (SettleAttest.settleAt Z j).s.tasks = false →
      (settle Z).s.tasks.getD j default = Rejoined (Z.s.tasks.getD j default))

/-- A person's approval passes a rejoined task only on a reviewer report given at or after the rejoin's entry: the
copy's rejoin and each pass of its settle (`settlePass`) meet `ApprovalAfterRejoin`. -/
theorem approval_after_rejoin : ApprovalAfterRejoin rejoinAttester settlePass := by
  intro st ti hown hok hv
  have hcl := rejoin_clears st ti hown hok hv
  dsimp only at hcl ⊢
  obtain ⟨hc, hr, -, -, -, -⟩ := hcl
  refine ⟨fun «at» d pr own hp => pullRound_unreported_person «at» _ d pr own hc hr hp, ?_⟩
  intro Z j hN ha hl hj hid hshape hat hrole hw hzc hzr hzp hvZ
  simp only [Prod.mk.injEq] at hshape
  obtain ⟨hline, hpr⟩ := hshape
  have hrow : stepRow Z.s (Z.s.tasks.getD j default) =
      rowAt Z.s.rows (st.s.tasks.getD ti default).id (firstAttesting (st.s.tasks.getD ti default))
        (stepAt (st.s.tasks.getD ti default) (firstAttesting (st.s.tasks.getD ti default))).1.role := by
    unfold stepRow
    rw [stepAt_line hline, hat, hid]
  have hw' := hw
  unfold WaitsSettled at hw'
  obtain ⟨-, -, -, -, hstands⟩ := hw'
  unfold WorkStandsDoc at hstands
  rw [hrow] at hstands
  have hcomp : (rowAt Z.s.rows (st.s.tasks.getD ti default).id (firstAttesting (st.s.tasks.getD ti default))
      (stepAt (st.s.tasks.getD ti default) (firstAttesting (st.s.tasks.getD ti default))).1.role).completed ≠ 0 := by
    rcases hstands with h | ⟨-, h⟩
    · exact h
    · rw [hzp] at h; exact absurd h (by decide)
  have hu : WorkUnreported Z.s (Z.s.tasks.getD j default) := by
    unfold WorkUnreported unreported
    rw [hrow, hzc.trans hc, hzr.trans hr, hzp, rowAt_role, hrole]
    simp only [beq_self_eq_true, Bool.true_and, Bool.and_true, Bool.not_true, Bool.and_false, Bool.not_false]
    rw [hrole] at hcomp
    exact bne_iff_ne.mpr hcomp
  have hownZ : ownsWork (Z.s.tasks.getD j default) = false := by
    simpa only [ownsWork, hpr, implements_line hline] using hown
  have hokZ : (stepAt (Z.s.tasks.getD j default) (firstAttesting (Z.s.tasks.getD j default))).2 = true := by
    rw [stepAt_line hline, firstAttesting_line hline]
    exact hok
  exact unreported_rejoins Z j hN ha hl hj hownZ hw hu hokZ hvZ

private def waitingReviewCase (prWork : Bool) (report : String) : Stepping :=
  let r : Task :=
    { default with
      id := "r", «at» := 1, state := TaskRunning, wait := WaitAttestation,
      pullState := PullRequestOpen, pullHead := "h2", pullRequestWork := prWork,
      line := [{ default with phase := Reviewing, role := Reviewer, attests := true }] }
  let row : Row :=
    { default with
      task := "r", place := 1, role := Reviewer, completed := 1, commit := report,
      decision := { default with state := DecisionApproved, person := true, head := "h2" } }
  { s := { default with attests := true, tasks := [r], rows := [row] }, effects := [], «at» := 100 }

/-- The same reported review is cleared by the integration rejoin and untouched by the existing pull-request rejoin. -/
theorem rejoin_review_keeps_pull_request_report :
    (rowAt (rejoinAttester (waitingReviewCase false "h2") 0).s.rows "r" 1 Reviewer).commit = "" ∧
    (rejoinAttester (waitingReviewCase true "h2") 0).s.rows = (waitingReviewCase true "h2").s.rows ∧
    (rejoinAttester (waitingReviewCase true "h2") 0).effects = [] := by
  decide +kernel

/-- A person's approval on the kept completion rejoins integration work but does not rejoin an existing pull request. -/
theorem unreported_review_keeps_pull_request_wait :
    WorkUnreported (waitingReviewCase false "").s ((waitingReviewCase false "").s.tasks.getD 0 default) ∧
    WorkUnreported (waitingReviewCase true "").s ((waitingReviewCase true "").s.tasks.getD 0 default) ∧
    ((settlePass (waitingReviewCase false "")).s.tasks.getD 0 default).wait = WaitJoin ∧
    ((settlePass (waitingReviewCase true "")).s.tasks.getD 0 default).wait = WaitAttestation ∧
    (settlePass (waitingReviewCase true "")).effects.any (fun f => f.kind == EffectJoin) = false := by
  decide +kernel

/-- info: 'Workflow.RejoinRound.rowOf_map' depends on axioms: [propext, Classical.choice, Quot.sound] -/
#guard_msgs in #print axioms rowOf_map
/-- info: 'Workflow.RejoinRound.rejoin_clears' depends on axioms: [propext, Classical.choice, Quot.sound] -/
#guard_msgs in #print axioms rejoin_clears
/-- info: 'Workflow.RejoinRound.pullRound_unreported_person' depends on axioms: [propext, Classical.choice, Quot.sound] -/
#guard_msgs in #print axioms pullRound_unreported_person
/-- info: 'Workflow.RejoinRound.unreported_rejoins' depends on axioms: [propext, Classical.choice, Quot.sound] -/
#guard_msgs in #print axioms unreported_rejoins
/-- info: 'Workflow.RejoinRound.approval_after_rejoin' depends on axioms: [propext, Classical.choice, Quot.sound] -/
#guard_msgs in #print axioms approval_after_rejoin

end RejoinRound
end Workflow
