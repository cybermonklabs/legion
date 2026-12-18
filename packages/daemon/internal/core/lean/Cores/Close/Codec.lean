import Cores.Codec
import Cores.Close.Types

/-!
# `Close` codec: the encoding and marks of the close's types

Each structure is its fields in the order `Close.Types` declares them, as Go's
`internal/record/leancopy` writes and reads them. A `UInt64` is 8 bytes, little-endian, as Go's
`uint64` is written through `Writer.Int64`. An `Option` is a `Bool`, `true` for a value, then the
value. Each instance's law is a theorem by name, which the Go test of the same name checks for its
axioms.
-/

namespace Close

open Codec

instance : Wire UInt64 where
  put u rest := putU64 u rest
  get bs := getU64 bs
  get_put u rest := getU64_putU64 u rest

instance [Wire α] : Wire (Option α) where
  put
    | none, rest => Wire.put false rest
    | some a, rest => Wire.put true (Wire.put a rest)
  get bs := do
    let (present, bs) ← Wire.get (α := Bool) bs
    if present then
      let (a, bs) ← Wire.get (α := α) bs
      pure (some a, bs)
    else pure (none, bs)
  get_put x rest := by cases x <;> simp [bind, Option.bind]

instance : Wire Time where
  put x rest := Wire.put x.sec <| Wire.put x.nsec rest
  get bs := do
    let (sec, bs) ← Wire.get (α := Int64) bs
    let (nsec, bs) ← Wire.get (α := Int64) bs
    pure (⟨sec, nsec⟩, bs)
  get_put x rest := by simp [bind, Option.bind]

instance : Wire Merge where
  put x rest := Wire.put x.number <| Wire.put x.head <| Wire.put x.sha <| Wire.put x.base <|
    Wire.put x.repo <| Wire.put x.mergedAt rest
  get bs := do
    let (number, bs) ← Wire.get (α := Int64) bs
    let (head, bs) ← Wire.get (α := String) bs
    let (sha, bs) ← Wire.get (α := String) bs
    let (base, bs) ← Wire.get (α := String) bs
    let (repo, bs) ← Wire.get (α := String) bs
    let (mergedAt, bs) ← Wire.get (α := Time) bs
    pure (⟨number, head, sha, base, repo, mergedAt⟩, bs)
  get_put x rest := by simp [bind, Option.bind]

instance : Wire Rename where
  put x rest := Wire.put x.from <| Wire.put x.to rest
  get bs := do
    let (fromName, bs) ← Wire.get (α := String) bs
    let (to, bs) ← Wire.get (α := String) bs
    pure (⟨fromName, to⟩, bs)
  get_put x rest := by simp [bind, Option.bind]

instance : Wire CheckBasis where
  put x rest := Wire.put x.kind <| Wire.put x.repo <| Wire.put x.commit <| Wire.put x.branch <|
    Wire.put x.mergeCommit <| Wire.put x.merged rest
  get bs := do
    let (kind, bs) ← Wire.get (α := String) bs
    let (repo, bs) ← Wire.get (α := String) bs
    let (commit, bs) ← Wire.get (α := String) bs
    let (branch, bs) ← Wire.get (α := String) bs
    let (mergeCommit, bs) ← Wire.get (α := String) bs
    let (merged, bs) ← Wire.get (α := Bool) bs
    pure (⟨kind, repo, commit, branch, mergeCommit, merged⟩, bs)
  get_put x rest := by simp [bind, Option.bind]

instance : Wire PassStandsSubject where
  put x rest := Wire.put x.basis <| Wire.put x.answer <| Wire.put x.reason <| Wire.put x.results rest
  get bs := do
    let (basis, bs) ← Wire.get (α := CheckBasis) bs
    let (answer, bs) ← Wire.get (α := String) bs
    let (reason, bs) ← Wire.get (α := String) bs
    let (results, bs) ← Wire.get (α := List String) bs
    pure (⟨basis, answer, reason, results⟩, bs)
  get_put x rest := by simp [bind, Option.bind]

instance : Wire PassStands where
  put x rest := Wire.put x.answer <| Wire.put x.reason <| Wire.put x.subjects <| Wire.put x.results <|
    Wire.put x.commit rest
  get bs := do
    let (answer, bs) ← Wire.get (α := String) bs
    let (reason, bs) ← Wire.get (α := String) bs
    let (subjects, bs) ← Wire.get (α := List PassStandsSubject) bs
    let (results, bs) ← Wire.get (α := List String) bs
    let (commit, bs) ← Wire.get (α := String) bs
    pure (⟨answer, reason, subjects, results, commit⟩, bs)
  get_put x rest := by simp [bind, Option.bind]

instance : Wire CheckBlock where
  put x rest := Wire.put x.blockID <| Wire.put x.when <| Wire.put x.branches <| Wire.put x.ciRepo <|
    Wire.put x.comparedWith <| Wire.put x.passStands rest
  get bs := do
    let (blockID, bs) ← Wire.get (α := String) bs
    let (whenProved, bs) ← Wire.get (α := String) bs
    let (branches, bs) ← Wire.get (α := List String) bs
    let (ciRepo, bs) ← Wire.get (α := String) bs
    let (comparedWith, bs) ← Wire.get (α := List CheckBasis) bs
    let (passStands, bs) ← Wire.get (α := PassStands) bs
    pure (⟨blockID, whenProved, branches, ciRepo, comparedWith, passStands⟩, bs)
  get_put x rest := by simp [bind, Option.bind]

instance : Wire Attribute where
  put x rest := Wire.put x.name <| Wire.put x.value rest
  get bs := do
    let (name, bs) ← Wire.get (α := String) bs
    let (value, bs) ← Wire.get (α := String) bs
    pure (⟨name, value⟩, bs)
  get_put x rest := by simp [bind, Option.bind]

instance : Wire DocumentBlock where
  put x rest := Wire.put x.id <| Wire.put x.type <| Wire.put x.attributes <| Wire.put x.text rest
  get bs := do
    let (id, bs) ← Wire.get (α := String) bs
    let (type, bs) ← Wire.get (α := String) bs
    let (attributes, bs) ← Wire.get (α := List Attribute) bs
    let (text, bs) ← Wire.get (α := String) bs
    pure (⟨id, type, attributes, text⟩, bs)
  get_put x rest := by simp [bind, Option.bind]

instance : Wire CheckApproval where
  put x rest := Wire.put x.version <| Wire.put x.approved <| Wire.put x.current rest
  get bs := do
    let (version, bs) ← Wire.get (α := Int64) bs
    let (approved, bs) ← Wire.get (α := List DocumentBlock) bs
    let (current, bs) ← Wire.get (α := List DocumentBlock) bs
    pure (⟨version, approved, current⟩, bs)
  get_put x rest := by simp [bind, Option.bind]

instance : Wire MergeAncestry where
  put x rest := Wire.put x.repo <| Wire.put x.base <| Wire.put x.recordedMerge <| Wire.put x.basisMerge rest
  get bs := do
    let (repo, bs) ← Wire.get (α := String) bs
    let (base, bs) ← Wire.get (α := String) bs
    let (recordedMerge, bs) ← Wire.get (α := String) bs
    let (basisMerge, bs) ← Wire.get (α := String) bs
    pure (⟨repo, base, recordedMerge, basisMerge⟩, bs)
  get_put x rest := by simp [bind, Option.bind]

instance : Wire CheckReadAnswer where
  put x rest := Wire.put x.results <| Wire.put x.atMergeHead <| Wire.put x.approval <|
    Wire.put x.mergeAncestry rest
  get bs := do
    let (results, bs) ← Wire.get (α := List CheckBlock) bs
    let (atMergeHead, bs) ← Wire.get (α := Option (List CheckBlock)) bs
    let (approval, bs) ← Wire.get (α := Option CheckApproval) bs
    let (mergeAncestry, bs) ← Wire.get (α := List MergeAncestry) bs
    pure (⟨results, atMergeHead, approval, mergeAncestry⟩, bs)
  get_put x rest := by simp [bind, Option.bind]

instance : Wire CheckRead where
  put x rest := Wire.put x.readAt <| Wire.put x.failure <| Wire.put x.answer rest
  get bs := do
    let (readAt, bs) ← Wire.get (α := Time) bs
    let (failure, bs) ← Wire.get (α := String) bs
    let (answer, bs) ← Wire.get (α := Option CheckReadAnswer) bs
    pure (⟨readAt, failure, answer⟩, bs)
  get_put x rest := by simp [bind, Option.bind]

instance : Wire HeldPullRequest where
  put x rest := Wire.put x.repo <| Wire.put x.number <| Wire.put x.hold rest
  get bs := do
    let (repo, bs) ← Wire.get (α := String) bs
    let (number, bs) ← Wire.get (α := Int64) bs
    let (hold, bs) ← Wire.get (α := String) bs
    pure (⟨repo, number, hold⟩, bs)
  get_put x rest := by simp [bind, Option.bind]

instance : Wire ProductionCheck where
  put x rest := Wire.put x.number <| Wire.put x.mergeSHA <| Wire.put x.closedAt <| Wire.put x.outcome <|
    Wire.put x.generation rest
  get bs := do
    let (number, bs) ← Wire.get (α := Int64) bs
    let (mergeSHA, bs) ← Wire.get (α := String) bs
    let (closedAt, bs) ← Wire.get (α := Option Time) bs
    let (outcome, bs) ← Wire.get (α := String) bs
    let (generation, bs) ← Wire.get (α := UInt64) bs
    pure (⟨number, mergeSHA, closedAt, outcome, generation⟩, bs)
  get_put x rest := by simp [bind, Option.bind]

instance : Wire Defect where
  put x rest := Wire.put x.id <| Wire.put x.kind <| Wire.put x.mergedAt <| Wire.put x.withdrawnAt rest
  get bs := do
    let (id, bs) ← Wire.get (α := Int64) bs
    let (kind, bs) ← Wire.get (α := String) bs
    let (mergedAt, bs) ← Wire.get (α := Option Time) bs
    let (withdrawnAt, bs) ← Wire.get (α := Option Time) bs
    pure (⟨id, kind, mergedAt, withdrawnAt⟩, bs)
  get_put x rest := by simp [bind, Option.bind]

instance : Wire CloseFacts where
  put x rest := Wire.put x.repo <| Wire.put x.merge <| Wire.put x.merges <| Wire.put x.renames <|
    Wire.put x.entered <| Wire.put x.beneath <| Wire.put x.openChildren <| Wire.put x.pullRequests <|
    Wire.put x.read <| Wire.put x.generation <| Wire.put x.production <| Wire.put x.productionOn <|
    Wire.put x.defects <| Wire.put x.openChange rest
  get bs := do
    let (repo, bs) ← Wire.get (α := String) bs
    let (merge, bs) ← Wire.get (α := Merge) bs
    let (merges, bs) ← Wire.get (α := List Merge) bs
    let (renames, bs) ← Wire.get (α := List Rename) bs
    let (entered, bs) ← Wire.get (α := Time) bs
    let (beneath, bs) ← Wire.get (α := List String) bs
    let (openChildren, bs) ← Wire.get (α := List String) bs
    let (pullRequests, bs) ← Wire.get (α := List HeldPullRequest) bs
    let (read, bs) ← Wire.get (α := Option CheckRead) bs
    let (generation, bs) ← Wire.get (α := UInt64) bs
    let (production, bs) ← Wire.get (α := List ProductionCheck) bs
    let (productionOn, bs) ← Wire.get (α := Bool) bs
    let (defects, bs) ← Wire.get (α := List Defect) bs
    let (openChange, bs) ← Wire.get (α := Bool) bs
    pure (⟨repo, merge, merges, renames, entered, beneath, openChildren, pullRequests, read, generation,
      production, productionOn, defects, openChange⟩, bs)
  get_put x rest := by simp [bind, Option.bind]

instance : Wire CheckWait where
  put x rest := Wire.put x.check <| Wire.put x.state <| Wire.put x.answer <| Wire.put x.reason <|
    Wire.put x.result <| Wire.put x.commit rest
  get bs := do
    let (check, bs) ← Wire.get (α := String) bs
    let (state, bs) ← Wire.get (α := String) bs
    let (answer, bs) ← Wire.get (α := String) bs
    let (reason, bs) ← Wire.get (α := String) bs
    let (result, bs) ← Wire.get (α := String) bs
    let (commit, bs) ← Wire.get (α := String) bs
    pure (⟨check, state, answer, reason, result, commit⟩, bs)
  get_put x rest := by simp [bind, Option.bind]

instance : Wire CloseWait where
  put x rest := Wire.put x.beneath <| Wire.put x.openChildren <| Wire.put x.pullRequests <|
    Wire.put x.checks <| Wire.put x.unapproved <| Wire.put x.unread <| Wire.put x.production <|
    Wire.put x.defects <| Wire.put x.requests <| Wire.put x.openChange rest
  get bs := do
    let (beneath, bs) ← Wire.get (α := List String) bs
    let (openChildren, bs) ← Wire.get (α := List String) bs
    let (pullRequests, bs) ← Wire.get (α := List HeldPullRequest) bs
    let (checks, bs) ← Wire.get (α := List CheckWait) bs
    let (unapproved, bs) ← Wire.get (α := Bool) bs
    let (unread, bs) ← Wire.get (α := Bool) bs
    let (production, bs) ← Wire.get (α := String) bs
    let (defects, bs) ← Wire.get (α := List String) bs
    let (requests, bs) ← Wire.get (α := List String) bs
    let (openChange, bs) ← Wire.get (α := Bool) bs
    pure (⟨beneath, openChildren, pullRequests, checks, unapproved, unread, production, defects, requests,
      openChange⟩, bs)
  get_put x rest := by simp [bind, Option.bind]

/-! ## Marks, as `Cores/Codec.lean` places them -/

instance : Mark UInt64 := ⟨fun i v => v + UInt64.ofNat i⟩

instance [Mark α] : Mark (Option α) where
  mark p
    | none => none
    | some a => some (Mark.mark p a)

instance : Mark Time where
  mark p x := ⟨Mark.mark (p + 1) x.sec, Mark.mark (p + 2) x.nsec⟩

instance : Mark Merge where
  mark p x := ⟨Mark.mark (p + 1) x.number, Mark.mark (p + 2) x.head, Mark.mark (p + 3) x.sha,
    Mark.mark (p + 4) x.base, Mark.mark (p + 5) x.repo, Mark.mark (p + 6) x.mergedAt⟩

instance : Mark Rename where
  mark p x := ⟨Mark.mark (p + 1) x.from, Mark.mark (p + 2) x.to⟩

instance : Mark CheckBasis where
  mark p x := ⟨Mark.mark (p + 1) x.kind, Mark.mark (p + 2) x.repo, Mark.mark (p + 3) x.commit,
    Mark.mark (p + 4) x.branch, Mark.mark (p + 5) x.mergeCommit, Mark.mark (p + 6) x.merged⟩

instance : Mark PassStandsSubject where
  mark p x := ⟨Mark.mark (p + 1) x.basis, Mark.mark (p + 2) x.answer, Mark.mark (p + 3) x.reason,
    Mark.mark (p + 4) x.results⟩

instance : Mark PassStands where
  mark p x := ⟨Mark.mark (p + 1) x.answer, Mark.mark (p + 2) x.reason, Mark.mark (p + 3) x.subjects,
    Mark.mark (p + 4) x.results, Mark.mark (p + 5) x.commit⟩

instance : Mark CheckBlock where
  mark p x := ⟨Mark.mark (p + 1) x.blockID, Mark.mark (p + 2) x.when, Mark.mark (p + 3) x.branches,
    Mark.mark (p + 4) x.ciRepo, Mark.mark (p + 5) x.comparedWith, Mark.mark (p + 6) x.passStands⟩

instance : Mark Attribute where
  mark p x := ⟨Mark.mark (p + 1) x.name, Mark.mark (p + 2) x.value⟩

instance : Mark DocumentBlock where
  mark p x := ⟨Mark.mark (p + 1) x.id, Mark.mark (p + 2) x.type, Mark.mark (p + 3) x.attributes,
    Mark.mark (p + 4) x.text⟩

instance : Mark CheckApproval where
  mark p x := ⟨Mark.mark (p + 1) x.version, Mark.mark (p + 2) x.approved, Mark.mark (p + 3) x.current⟩

instance : Mark MergeAncestry where
  mark p x := ⟨Mark.mark (p + 1) x.repo, Mark.mark (p + 2) x.base, Mark.mark (p + 3) x.recordedMerge,
    Mark.mark (p + 4) x.basisMerge⟩

instance : Mark CheckReadAnswer where
  mark p x := ⟨Mark.mark (p + 1) x.results, Mark.mark (p + 2) x.atMergeHead, Mark.mark (p + 3) x.approval,
    Mark.mark (p + 4) x.mergeAncestry⟩

instance : Mark CheckRead where
  mark p x := ⟨Mark.mark (p + 1) x.readAt, Mark.mark (p + 2) x.failure, Mark.mark (p + 3) x.answer⟩

instance : Mark HeldPullRequest where
  mark p x := ⟨Mark.mark (p + 1) x.repo, Mark.mark (p + 2) x.number, Mark.mark (p + 3) x.hold⟩

instance : Mark ProductionCheck where
  mark p x := ⟨Mark.mark (p + 1) x.number, Mark.mark (p + 2) x.mergeSHA, Mark.mark (p + 3) x.closedAt,
    Mark.mark (p + 4) x.outcome, Mark.mark (p + 5) x.generation⟩

instance : Mark Defect where
  mark p x := ⟨Mark.mark (p + 1) x.id, Mark.mark (p + 2) x.kind, Mark.mark (p + 3) x.mergedAt,
    Mark.mark (p + 4) x.withdrawnAt⟩

instance : Mark CloseFacts where
  mark p x := ⟨Mark.mark (p + 1) x.repo, Mark.mark (p + 2) x.merge, Mark.mark (p + 3) x.merges,
    Mark.mark (p + 4) x.renames, Mark.mark (p + 5) x.entered, Mark.mark (p + 6) x.beneath,
    Mark.mark (p + 7) x.openChildren, Mark.mark (p + 8) x.pullRequests, Mark.mark (p + 9) x.read,
    Mark.mark (p + 10) x.generation, Mark.mark (p + 11) x.production, Mark.mark (p + 12) x.productionOn,
    Mark.mark (p + 13) x.defects, Mark.mark (p + 14) x.openChange⟩

instance : Mark CheckWait where
  mark p x := ⟨Mark.mark (p + 1) x.check, Mark.mark (p + 2) x.state, Mark.mark (p + 3) x.answer,
    Mark.mark (p + 4) x.reason, Mark.mark (p + 5) x.result, Mark.mark (p + 6) x.commit⟩

instance : Mark CloseWait where
  mark p x := ⟨Mark.mark (p + 1) x.beneath, Mark.mark (p + 2) x.openChildren, Mark.mark (p + 3) x.pullRequests,
    Mark.mark (p + 4) x.checks, Mark.mark (p + 5) x.unapproved, Mark.mark (p + 6) x.unread,
    Mark.mark (p + 7) x.production, Mark.mark (p + 8) x.defects, Mark.mark (p + 9) x.requests,
    Mark.mark (p + 10) x.openChange⟩

/-! ## Each instance's law, by name -/

theorem closeFacts_get_put (v : CloseFacts) (rest : List UInt8) :
    Wire.get (Wire.put v rest) = some (v, rest) :=
  Wire.get_put v rest
theorem closeWait_get_put (v : CloseWait) (rest : List UInt8) :
    Wire.get (Wire.put v rest) = some (v, rest) :=
  Wire.get_put v rest

/-! ## The axioms check -/

/-- info: 'Close.closeFacts_get_put' depends on axioms: [propext, Classical.choice, Quot.sound] -/
#guard_msgs in #print axioms closeFacts_get_put
/-- info: 'Close.closeWait_get_put' depends on axioms: [propext, Classical.choice, Quot.sound] -/
#guard_msgs in #print axioms closeWait_get_put

end Close
