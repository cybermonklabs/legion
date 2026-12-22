/-!
# `Workflow.Acquire`: the copy of `workflow.Acquire` and `workflow.TakenInMayStart`

`acquire` decides an architect's take-in of an issue into its tree (`internal/core/workflow/acquire.go`),
its checks in the Go's order: done work is closed; an issue the taking tree holds is taken; a take-in
that waits for its receipt fences a second; the first claim that has started holds the issue, whether
its session is live or silent; the first start a lane runs now holds it; the first plan another tree's
owner gave makes it planned work; open children need `includeChildren`. Each refusal's holder is the
Go's text, byte for byte. `takenInMayStart` lets an issue a take-in brought into its tree start only
from a plan an owner of that tree selected.

Each property is stated of any rule (`StartedClaimRefuses` and the rest), so each planted rule of
`Faults/Acquire.lean` is refuted against the statement its dropped check upholds.
-/

namespace Workflow.Acquire

/-- `workflow.AcquireClaim`. -/
structure Claim where
  token : String
  issue : String
  role : String
  session : String
  state : String
  unstarted : Bool
  deriving DecidableEq

/-- `workflow.AcquireStart`. -/
structure Start where
  issue : String
  role : String
  acting : Bool
  deriving DecidableEq

/-- `workflow.AcquireRequest`. -/
structure Request where
  issue : String
  tree : String
  within : String
  done : Bool
  pending : String
  plannedBy : List String
  children : List String
  includeChildren : Bool
  claims : List Claim
  starts : List Start

/-- `workflow.AcquireOutcome`, whose strings are `Outcome.text`. -/
inductive Outcome where
  | take
  | taken
  | closed
  | pending
  | held
  | planned
  | children
  deriving DecidableEq

def Outcome.text : Outcome → String
  | .take => "take"
  | .taken => "taken"
  | .closed => "closed"
  | .pending => "pending"
  | .held => "held"
  | .planned => "planned"
  | .children => "children"

/-- `workflow.AcquireDecision`. -/
structure Decision where
  outcome : Outcome
  holder : String := ""

/-- `acquireHolder`: the claim that refuses a take-in. -/
def claimHolder (c : Claim) : String :=
  "the " ++ c.role ++ " of " ++ c.issue ++ " (claim " ++ c.token ++ ", " ++ c.state ++
    (if c.session != "" then ", session " ++ c.session else "") ++ ")"

/-- The start a lane runs now that refuses a take-in. -/
def startHolder (s : Start) : String :=
  "the start of the " ++ s.role ++ " of " ++ s.issue ++ ", which runs now"

/-- `workflow.Acquire`. The Go's loop over the starts returns at the first one a lane runs now, which
is `find?`. -/
def acquire (r : Request) : Decision :=
  if r.done then { outcome := .closed, holder := r.issue ++ " is done" }
  else if r.tree != "" && r.within == r.tree then { outcome := .taken }
  else if r.pending != "" then
    { outcome := .pending, holder := "the take-in of " ++ r.issue ++ " into the tree of " ++ r.pending }
  else
    match r.claims.find? (fun c => !c.unstarted) with
    | some c => { outcome := .held, holder := claimHolder c }
    | none =>
      match r.starts.find? (fun s => s.acting) with
      | some s => { outcome := .held, holder := startHolder s }
      | none =>
        match r.plannedBy.find? (fun tree => tree != r.tree) with
        | some tree =>
          { outcome := .planned, holder := "the plan the owner of the tree of " ++ tree ++ " gave " ++ r.issue }
        | none =>
          if !r.children.isEmpty && !r.includeChildren then
            { outcome := .children, holder := ", ".intercalate r.children }
          else { outcome := .take }

/-- `workflow.TakenInMayStart`. -/
def takenInMayStart (takenIn selected : Bool) : Bool :=
  !takenIn || selected

/-! ## The properties, of any rule -/

/-- A claim that has started refuses the take-in, whatever its session and its state: a silent
holder holds the issue as a live one does. -/
def StartedClaimRefuses (f : Request → Decision) : Prop :=
  ∀ r, ∀ c ∈ r.claims, c.unstarted = false → (f r).outcome ≠ .take

/-- A start a lane runs now refuses the take-in. -/
def ActingStartRefuses (f : Request → Decision) : Prop :=
  ∀ r, ∀ s ∈ r.starts, s.acting = true → (f r).outcome ≠ .take

/-- A plan another tree's owner gave refuses the take-in. -/
def OtherPlanRefuses (f : Request → Decision) : Prop :=
  ∀ r, ∀ tree ∈ r.plannedBy, tree ≠ r.tree → (f r).outcome ≠ .take

/-- An issue a take-in brought in starts only once a plan is selected for it. -/
def StartsOnlySelected (g : Bool → Bool → Bool) : Prop :=
  ∀ selected, g true selected = true → selected = true

/-! ## The take -/

/-- What every take passed: no claim had started, no lane runs a start, and no other tree's plan
stood. -/
theorem take_path {r : Request} (h : (acquire r).outcome = .take) :
    r.claims.find? (fun c => !c.unstarted) = none ∧ r.starts.find? (fun s => s.acting) = none ∧
      r.plannedBy.find? (fun tree => tree != r.tree) = none := by
  revert h
  generalize hd : acquire r = d
  unfold acquire at hd
  intro h
  repeat' split at hd
  all_goals subst hd
  all_goals first
    | exact ⟨by assumption, by assumption, by assumption⟩
    | simp at h

theorem take_leaves_no_started_claim {r : Request} (h : (acquire r).outcome = .take) :
    ∀ c ∈ r.claims, c.unstarted = true := by
  intro c hc
  simpa using List.find?_eq_none.mp (take_path h).1 c hc

theorem started_claim_refuses : StartedClaimRefuses acquire := by
  unfold StartedClaimRefuses
  intro r c hc hu h
  have := take_leaves_no_started_claim h c hc
  simp [hu] at this

/-- Past the done, taken and waiting checks, the first claim that has started refuses the take-in
and is named its holder. -/
theorem started_claim_holds {r : Request} {c : Claim} (hd : r.done = false)
    (ht : (r.tree != "" && r.within == r.tree) = false) (hp : r.pending = "")
    (hc : r.claims.find? (fun c => !c.unstarted) = some c) :
    acquire r = { outcome := .held, holder := claimHolder c } := by
  simp only [acquire, hd, ht, hp, hc, Bool.false_eq_true, bne_self_eq_false, ↓reduceIte]

theorem acting_start_refuses : ActingStartRefuses acquire := by
  unfold ActingStartRefuses
  intro r s hs ha h
  have := List.find?_eq_none.mp (take_path h).2.1 s hs
  simp [ha] at this

/-- Past the claims, the first start a lane runs now refuses the take-in and is named its holder. -/
theorem acting_start_holds {r : Request} {s : Start} (hd : r.done = false)
    (ht : (r.tree != "" && r.within == r.tree) = false) (hp : r.pending = "")
    (hc : r.claims.find? (fun c => !c.unstarted) = none)
    (hs : r.starts.find? (fun s => s.acting) = some s) :
    acquire r = { outcome := .held, holder := startHolder s } := by
  simp only [acquire, hd, ht, hp, hc, hs, Bool.false_eq_true, bne_self_eq_false, ↓reduceIte]

theorem other_plan_refuses : OtherPlanRefuses acquire := by
  unfold OtherPlanRefuses
  intro r tree ht hne h
  exact hne (by simpa using List.find?_eq_none.mp (take_path h).2.2 tree ht)

/-- A plan the taking tree's own owner gave ahead of the take-in refuses nothing. -/
theorem own_plan_stands (r : Request) (h : ∀ tree ∈ r.plannedBy, tree = r.tree) :
    acquire r = acquire { r with plannedBy := [] } := by
  have hf : r.plannedBy.find? (fun tree => tree != r.tree) = none :=
    List.find?_eq_none.mpr fun tree ht => by simp [h tree ht]
  simp only [acquire, hf, List.find?_nil]

/-! ## The start of a taken-in issue -/

theorem taken_in_starts_only_selected : StartsOnlySelected takenInMayStart := by
  unfold StartsOnlySelected
  intro selected h
  simpa [takenInMayStart] using h

theorem takenInMayStart_truth_table :
    takenInMayStart false false = true ∧ takenInMayStart false true = true ∧
      takenInMayStart true false = false ∧ takenInMayStart true true = true := by
  decide

theorem takenInMayStart_iff (takenIn selected : Bool) :
    takenInMayStart takenIn selected = true ↔ takenIn = false ∨ selected = true := by
  cases takenIn <;> cases selected <;> decide

end Workflow.Acquire
