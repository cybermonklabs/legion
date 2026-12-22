import Cores.Close.Doors

/-!
# `Close.Unmerged`: no close over a passed head that no merged head holds, and the next change that carries it

A close must not lose a task's passed head that no merged head holds. The wait names that head so
the architect can plan the next change with it as an input.

The judge takes the heads from `record.CloseFacts.Unmerged`. The daemon uses GitHub's compare to
find which passed heads and held commits no merged head holds (`readUnmergedHeads`). The workflow
loads them only from a read that counts (`closeWaitFrom`), so a stale read cannot start a change.
The carried-head ledger below models the events that supply that input. A merge records a
receipt, not containment. Only positive evidence in a counted read or a person's close can
retire a live reason. Starting a change carries every live reason, not just the inputs proposed
by `judged`. The database, GitHub comparison and admission's read queue are outside the model.

- `ruled_no_close_unmerged`: the judge's wait is done only where the facts hold no such head (`NoCloseOverUnmerged`).
- `no_close_over_unmerged`: no door but a person's close writes done for a merged issue whose facts hold one. A
  person's move out of the workflow stays a person's close (`Doors.decide`).
- `judged`: what the engine does after the judge for a merged issue in verifying (Go's `judgeCloseNoting`, then
  `startChangeIfDue` and `StartNextChange`), as far as such a head decides it: it closes on a done wait; where the wait
  holds such a head, no run of the issue is open, its tree does not linger and no next change of it is open, it starts
  the next change carrying each such head as its input; else it waits. A change for another reason (a defect, a
  failed check) is Go's `changeReasons`, which this module does not state.
- `judged_never_closes`, `unmerged_starts_change` and `unmerged_waits_for_runs`: the three cases over every facts.
- `mainGateFacts` and `main_gate_change`: `m`'s pull request merged at `hm` and the check read counted,
  but `t` passed at `h1`, which no merged head holds. The judge refuses the close, and the next
  change carries `t@h1`; with that head merged the same facts close.
-/

namespace Close.Unmerged

open Close Close.Rules Close.Doors

/-! ## No close over an unmerged head -/

/-- The statement over a judge: a done wait holds no task's passed head that no merged head holds. -/
def NoCloseOverUnmerged (judge : Facts → Wait) : Prop := ∀ f, (judge f).done = true → f.unmerged = []

/-- **No close while a task's passed head is on no merged head**: the judge's wait is done only where the facts hold no
such head (from guarantee 7b's first statement, `ruled_sound`, whose `DoneMeans` now ends with it). -/
theorem ruled_no_close_unmerged : NoCloseOverUnmerged Rules.closeWaitOf := fun f h =>
  (ruled_sound f h).2.2.2.2.2.2.2

/-- **No door closes over an unmerged head**: a door writes done for a merged issue whose facts hold a task's passed head
that no merged head holds only as a person's close. -/
theorem no_close_over_unmerged (d : Door) (f : Facts) (by_ : DoneBy) (h : writesDone (Doors.decide d) f = some by_)
    (hu : f.unmerged ≠ []) : by_ = .personsClose ∧ ∃ s, d = .status .person s := by
  rcases doors_sound d f by_ h with ⟨-, hdone⟩ | hp
  · exact absurd (ruled_no_close_unmerged f hdone) hu
  · exact hp

/-- The judge's wait lists the facts' unmerged heads, whether or not the read counts. -/
theorem closeWaitOf_unmerged (f : Facts) : (Rules.closeWaitOf f).unmerged = f.unmerged := by
  simp only [Rules.closeWaitOf, closeWaitBy]
  cases f.fresh <;> rfl

/-! ## The next change -/

/-- What the engine does after the judge for a merged issue in verifying. -/
inductive Judged where
  /-- The close on its checks (`closeOnChecks`). -/
  | close
  /-- The judge starts a next change with these newly missing heads. The start also carries any
  live head reasons already in the ledger. -/
  | change (inputs : List UnmergedHead)
  /-- The close waits, its wait stored. -/
  | waits
  deriving DecidableEq, Repr

/-- Go's `judgeCloseNoting` (`workflow/close_wait.go:1265-1304`) and `startChangeIfDue` (`workflow/next_change.go:749-789`)
for a merged issue in verifying, in the workflow, after the boot, as far as a task's unmerged head decides it:
`runsOpen` says a run of the issue is open (`record.Store.OpenRuns`), `lingers` that its tree lingers
(`record.TreeLingers`); a next change already open (`f.openChange`) is `StartNextChange`'s one guard. -/
def judged (f : Facts) (runsOpen lingers : Bool) : Judged :=
  if (Rules.closeWaitOf f).done then .close
  else if !(Rules.closeWaitOf f).unmerged.isEmpty && !runsOpen && !lingers && !f.openChange then
    .change (Rules.closeWaitOf f).unmerged
  else .waits

/-- The engine never closes over an unmerged head. -/
theorem judged_never_closes (f : Facts) (runsOpen lingers : Bool) (hu : f.unmerged ≠ []) :
    judged f runsOpen lingers ≠ .close := by
  intro h
  unfold judged at h
  split at h
  · exact hu (ruled_no_close_unmerged f ‹_›)
  · split at h <;> cases h

/-- **The issue moves on to the next change whose input is the unmerged head**: where the facts hold a task's passed
head that no merged head holds, no run of the issue is open, its tree does not linger and no next change of it is
open, the engine starts the next change, and its input is each such head. -/
theorem unmerged_starts_change (f : Facts) (hu : f.unmerged ≠ []) (hr : f.openChange = false) :
    judged f false false = .change f.unmerged := by
  have hnd : (Rules.closeWaitOf f).done = false := by
    cases h : (Rules.closeWaitOf f).done
    · rfl
    · exact absurd (ruled_no_close_unmerged f h) hu
  have he : f.unmerged.isEmpty = false := by
    cases hf : f.unmerged with
    | nil => exact absurd hf hu
    | cons _ _ => rfl
  simp only [judged, hnd, closeWaitOf_unmerged, he, hr, Bool.false_eq_true, ↓reduceIte, Bool.not_false,
    Bool.and_self]

/-- The change waits for the issue's open runs, and for a tree that lingers (R22, D10). -/
theorem unmerged_waits_for_runs (f : Facts) (lingers : Bool) (hu : f.unmerged ≠ []) :
    judged f true lingers = .waits ∧ judged f false true = .waits := by
  have hnd : (Rules.closeWaitOf f).done = false := by
    cases h : (Rules.closeWaitOf f).done
    · rfl
    · exact absurd (ruled_no_close_unmerged f h) hu
  simp [judged, hnd]
/-! ## Carried-head reasons -/

inductive ReasonState where
  | open
  | pendingProof
  | proved
  | withdrawn
  deriving DecidableEq, Repr

/-- The part of an `unmerged_head` reason the close reads and carries. -/
structure CarriedHead where
  input : UnmergedHead
  carriedBy : UInt64
  state : ReasonState
  deriving DecidableEq, Repr

def CarriedHead.live (r : CarriedHead) : Bool := r.state == .open || r.state == .pendingProof

/-- The close reads unproved merge receipts of this or any earlier generation. -/
def CarriedHead.pendingFor (r : CarriedHead) (generation : UInt64) : Bool :=
  r.state == .pendingProof && decide (r.carriedBy ≤ generation)

def headsToCompare (generation : UInt64) (reasons : List CarriedHead) : List UnmergedHead :=
  (reasons.filter fun r => r.pendingFor generation).map (·.input)

/-- A taken merge records the receipt without retiring the reason it carried. -/
def markCarriedMerge (generation : UInt64) (r : CarriedHead) : CarriedHead :=
  if r.carriedBy == generation && r.state == .open then { r with state := .pendingProof } else r

/-- `held` is the positive containment list from GitHub in the newest read, not the complement of
the unmerged list. The engine applies it only if it kept the read and the read counts. -/
def proveCarried (f : Facts) (held : List String) (r : CarriedHead) : CarriedHead :=
  if f.fresh.isSome && r.pendingFor f.generation && held.contains r.input.head then
    { r with state := .proved }
  else r

/-- An authorized person's close withdraws the reason without creating containment evidence. -/
def closeCarriedByPerson (byPerson : Bool) (r : CarriedHead) : CarriedHead :=
  if byPerson && r.live then { r with state := .withdrawn } else r

/-- The head reasons a successfully started next change takes, regardless of the door that
requested it. Unselected rows stay in the store; this is the carried list, not a new ledger. -/
def carryNextChange (generation : UInt64) (reasons : List CarriedHead) : List CarriedHead :=
  (reasons.filter (·.live)).map fun r => { r with carriedBy := generation, state := .open }

theorem carried_merge_keeps_live (generation : UInt64) (r : CarriedHead) (h : r.live = true) :
    (markCarriedMerge generation r).live = true := by
  unfold markCarriedMerge
  split
  · simp [CarriedHead.live]
  · exact h

def OnlyProvesCounted (prove : Facts → List String → CarriedHead → CarriedHead) : Prop :=
  ∀ f held r, (prove f held r).state = .proved → r.state ≠ .proved →
    f.fresh.isSome = true ∧ r.pendingFor f.generation = true ∧ held.contains r.input.head = true

theorem proves_only_counted : OnlyProvesCounted proveCarried := by
  intro f held r ha hb
  by_cases h : (f.fresh.isSome && r.pendingFor f.generation && held.contains r.input.head) = true
  · simp only [Bool.and_eq_true] at h
    exact ⟨h.1.1, h.1.2, h.2⟩
  · unfold proveCarried at ha
    rw [ite_eq_right h] at ha
    exact (hb ha).elim

theorem retired_reason_not_read (generation : UInt64) (r : CarriedHead)
    (h : r.state = .proved ∨ r.state = .withdrawn) : r.pendingFor generation = false := by
  rcases h with h | h <;> simp [CarriedHead.pendingFor, h]

theorem next_change_carries_live (generation : UInt64) (rs : List CarriedHead) (r : CarriedHead)
    (hr : r ∈ rs) (hl : r.live = true) :
    { r with carriedBy := generation, state := .open } ∈ carryNextChange generation rs :=
  List.mem_map.mpr ⟨r, List.mem_filter.mpr ⟨hr, hl⟩, rfl⟩


/-- What the next change's notice says of each head it carries, to the owning architect, who plans it
(`next-change`, `nextChangeReason`). -/
def reasonText (u : UnmergedHead) : String :=
  s!"task {u.task} passed at {u.head}, which no merged head holds: this change carries that head as its input, so its work is not lost. Merge that commit itself into the change: a cherry-pick or a rebase makes another commit, which does not count"

/-- The lines of the next change's notice for the heads it carries; none where no change starts. -/
def changeNotice : Judged → List String
  | .change inputs => inputs.map reasonText
  | _ => []

/-! ## `mainGate`'s close -/

/-- The close facts of `mainGate`'s end state by the loader's mapping: the issue's merge is `m`'s own pull request #12
at `hm`, the read of its checks counts and lists none (entered at second 1 of generation 2, read at second 5), and
`t`'s passed head `h1` is on no merged head (`hm` joined `t` at `h0`). -/
def mainGateFacts : Facts :=
  ⟨"o/r", ⟨12, "hm", "m12", "main", "o/r", Time.zero⟩, [], [], ⟨1, 0⟩, 2, [], [], [],
    some ⟨2, ⟨5, 0⟩, "", .decoded ⟨[], none, none, []⟩⟩, 2, [], false, [], false, 0, "", [], [⟨"t", "h1"⟩], default⟩

set_option maxRecDepth 4096 in
/-- **`mainGate`'s close**: the judge's wait holds `t@h1` alone and is not done; the engine starts the next change with
`t@h1` as its input, whose notice names it. Control: the same facts with that head merged close. -/
theorem main_gate_change :
    (Rules.closeWaitOf mainGateFacts).done = false ∧ (Rules.closeWaitOf mainGateFacts).unmerged = [⟨"t", "h1"⟩] ∧
      judged mainGateFacts false false = .change [⟨"t", "h1"⟩] ∧
      changeNotice (judged mainGateFacts false false) =
        ["task t passed at h1, which no merged head holds: this change carries that head as its input, so its work is not lost. Merge that commit itself into the change: a cherry-pick or a rebase makes another commit, which does not count"] ∧
      judged mainGateFacts true false = .waits ∧
      (Rules.closeWaitOf { mainGateFacts with unmerged := [] }).done = true ∧
      judged { mainGateFacts with unmerged := [] } false false = .close := by
  decide

/-- No door but a person's close writes done for `mainGate`'s issue. -/
theorem main_gate_no_door_closes (d : Door) (by_ : DoneBy) (h : writesDone (Doors.decide d) mainGateFacts = some by_) :
    by_ = .personsClose ∧ ∃ s, d = .status .person s :=
  no_close_over_unmerged d mainGateFacts by_ h (by decide)

namespace CarryCases

def original : CarriedHead := ⟨⟨"t", "h1"⟩, 3, .open⟩

def receipt : CarriedHead := markCarriedMerge 3 original

def counted : Facts :=
  let read : Read := ⟨3, ⟨5, 0⟩, "", .decoded ⟨[], none, none, []⟩⟩
  { mainGateFacts with generation := 3, enteredGeneration := 3, unmerged := [], read := some read }

def stale : Facts := { counted with entered := ⟨5, 0⟩ }

/-- The taken merge, a stale read at the entry, or omission of positive evidence leaves the reason
live. Only the later, counted read that answers containment proves it. -/
theorem carried_head_needs_positive_counted_read :
    receipt.state = .pendingProof ∧
    proveCarried stale ["h1"] receipt = receipt ∧
    proveCarried counted [] receipt = receipt ∧
    (proveCarried counted ["h1"] receipt).state = .proved := by
  decide

/-- The loader asks about an earlier merge receipt until proof or a person's close retires it. -/
theorem prior_receipt_is_read_until_retired :
    headsToCompare 4 [receipt] = [original.input] ∧
    headsToCompare 4 [proveCarried counted ["h1"] receipt] = [] ∧
    headsToCompare 4 [closeCarriedByPerson true receipt] = [] ∧
    closeCarriedByPerson false receipt = receipt ∧
    (closeCarriedByPerson true receipt).state = .withdrawn := by
  decide

/-- A new request carries an unproved receipt but neither a proved nor a withdrawn reason. -/
theorem request_carries_only_live_head_reasons :
    carryNextChange 4 [receipt] = [{ original with carriedBy := 4 }] ∧
    carryNextChange 4 [proveCarried counted ["h1"] receipt] = [] ∧
    carryNextChange 4 [closeCarriedByPerson true receipt] = [] := by
  decide

end CarryCases

/-! ## The axioms check -/

/-- info: 'Close.Unmerged.ruled_no_close_unmerged' depends on axioms: [propext, Classical.choice, Quot.sound] -/
#guard_msgs in #print axioms ruled_no_close_unmerged
/-- info: 'Close.Unmerged.no_close_over_unmerged' depends on axioms: [propext, Classical.choice, Quot.sound] -/
#guard_msgs in #print axioms no_close_over_unmerged
/-- info: 'Close.Unmerged.closeWaitOf_unmerged' depends on axioms: [propext, Classical.choice, Quot.sound] -/
#guard_msgs in #print axioms closeWaitOf_unmerged
/-- info: 'Close.Unmerged.judged_never_closes' depends on axioms: [propext, Classical.choice, Quot.sound] -/
#guard_msgs in #print axioms judged_never_closes
/-- info: 'Close.Unmerged.unmerged_starts_change' depends on axioms: [propext, Classical.choice, Quot.sound] -/
#guard_msgs in #print axioms unmerged_starts_change
/-- info: 'Close.Unmerged.unmerged_waits_for_runs' depends on axioms: [propext, Classical.choice, Quot.sound] -/
#guard_msgs in #print axioms unmerged_waits_for_runs
/-- info: 'Close.Unmerged.main_gate_change' depends on axioms: [propext, Classical.choice, Quot.sound] -/
#guard_msgs in #print axioms main_gate_change
/-- info: 'Close.Unmerged.main_gate_no_door_closes' depends on axioms: [propext, Classical.choice, Quot.sound] -/
#guard_msgs in #print axioms main_gate_no_door_closes

end Close.Unmerged
