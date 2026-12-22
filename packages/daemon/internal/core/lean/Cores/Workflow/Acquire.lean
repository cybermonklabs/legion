/-!
# `Workflow.Acquire`: take-in, takeover, and ready-subset claims

`acquire` decides an architect's take-in or takeover of an issue into its tree
(`internal/core/workflow/acquire.go`). After the done, already taken and pending checks, the first
blocking claim or acting start supplies the holder, byte for byte. Workers keep their work; a
manager's claim blocks unless its session acknowledges the exact operation, issue, tree, parent
and revision. If the children check passes, running work or a plan from another tree makes the
decision a takeover, not a take-in. `takenInMayStart` lets an issue a take-in brought into its tree
start only from a plan an owner of that tree selected.
`claim` gives another tree only the ready tasks it names in an issue's selected plan.
`claimedMayStart` stops the source's own start while Dispatch is reserving a claim.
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
  kind : String
  deriving DecidableEq

/-- `workflow.AcquireStart`. -/
structure Start where
  issue : String
  role : String
  acting : Bool
  kind : String
  deriving DecidableEq

/-- `workflow.AcquireAcknowledgement`. -/
structure Acknowledgement where
  operation : String
  issue : String
  tree : String
  parent : String
  session : String
  revision : UInt64
  deriving BEq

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
  operation : String
  parent : String
  revision : UInt64
  acknowledgements : List Acknowledgement

/-- `workflow.AcquireOutcome`, whose strings are `Outcome.text`. -/
inductive Outcome where
  | take
  | takeOver
  | taken
  | closed
  | pending
  | held
  | unacknowledged
  | children
  deriving DecidableEq

def Outcome.text : Outcome → String
  | .take => "take"
  | .takeOver => "take_over"
  | .taken => "taken"
  | .closed => "closed"
  | .pending => "pending"
  | .held => "held"
  | .unacknowledged => "unacknowledged"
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

/-- `workflow.acknowledged`. An empty session cannot acknowledge, even if a record names it. -/
def acknowledged (r : Request) (session : String) : Bool :=
  session != "" && r.acknowledgements.contains
    { operation := r.operation, issue := r.issue, tree := r.tree, parent := r.parent,
      session, revision := r.revision }

/-- Whether this claim stops the Go loop. A started worker or acknowledged manager instead counts
as existing work. Kinds are strings: an unrecognized kind blocks just as `holds` does. -/
def claimBlocks (r : Request) (c : Claim) : Bool :=
  !c.unstarted && c.kind != "works" && (c.kind != "manages" || !acknowledged r c.session)

def startBlocks (s : Start) : Bool :=
  s.acting && s.kind != "works"

/-- `workflow.Acquire`. If neither loop returns, every started claim and acting start it saw
counts as existing work, so finding any of them gives the Go loop's final `existing` flag. -/
def acquire (r : Request) : Decision :=
  if r.done then { outcome := .closed, holder := r.issue ++ " is done" }
  else if r.tree != "" && r.within == r.tree then { outcome := .taken }
  else if r.pending != "" then
    { outcome := .pending, holder := "the take-in of " ++ r.issue ++ " into the tree of " ++ r.pending }
  else
    match r.claims.find? (claimBlocks r) with
    | some c =>
      if c.kind == "manages" then { outcome := .unacknowledged, holder := claimHolder c }
      else { outcome := .held, holder := claimHolder c }
    | none =>
      match r.starts.find? startBlocks with
      | some s => { outcome := .held, holder := startHolder s }
      | none =>
        if !r.children.isEmpty && !r.includeChildren then
          { outcome := .children, holder := ", ".intercalate r.children }
        else
          match r.plannedBy.find? (fun tree => tree != r.tree) with
          | some _ => { outcome := .takeOver }
          | none =>
            match r.claims.find? (fun c => !c.unstarted) with
            | some _ => { outcome := .takeOver }
            | none =>
              match r.starts.find? (fun s => s.acting) with
              | some _ => { outcome := .takeOver }
              | none => { outcome := .take }

/-- `workflow.TakenInMayStart`. -/
def takenInMayStart (takenIn selected : Bool) : Bool :=
  !takenIn || selected

/-! ## The properties, of any rule -/

/-- A started claim rules out a fresh take-in, whether it blocks acquisition or makes it a
takeover. -/
def StartedClaimRefuses (f : Request → Decision) : Prop :=
  ∀ r, ∀ c ∈ r.claims, c.unstarted = false → (f r).outcome ≠ .take

/-- An acting start rules out a fresh take-in. -/
def ActingStartRefuses (f : Request → Decision) : Prop :=
  ∀ r, ∀ s ∈ r.starts, s.acting = true → (f r).outcome ≠ .take

/-- Another tree's plan rules out a fresh take-in. -/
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

/-- Past the done, taken and pending checks, the first blocking claim supplies the refusal and
its holder. -/
theorem started_claim_holds {r : Request} {c : Claim} (hd : r.done = false)
    (ht : (r.tree != "" && r.within == r.tree) = false) (hp : r.pending = "")
    (hc : r.claims.find? (claimBlocks r) = some c) :
    acquire r =
      { outcome := if c.kind == "manages" then .unacknowledged else .held, holder := claimHolder c } := by
  by_cases hm : (c.kind == "manages") = true <;>
    simp only [acquire, hd, ht, hp, hc, hm, Bool.false_eq_true, bne_self_eq_false, ↓reduceIte]

theorem acting_start_refuses : ActingStartRefuses acquire := by
  unfold ActingStartRefuses
  intro r s hs ha h
  have := List.find?_eq_none.mp (take_path h).2.1 s hs
  simp [ha] at this

/-- With no blocking claim, the first acting non-worker start holds the issue. -/
theorem acting_start_holds {r : Request} {s : Start} (hd : r.done = false)
    (ht : (r.tree != "" && r.within == r.tree) = false) (hp : r.pending = "")
    (hc : r.claims.find? (claimBlocks r) = none)
    (hs : r.starts.find? startBlocks = some s) :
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
  have hc : claimBlocks { r with plannedBy := [] } = claimBlocks r := by
    funext c
    unfold claimBlocks acknowledged <;> rfl
  simp only [acquire, hf, List.find?_nil, hc]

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

/-! ## A claim of a ready subset -/

/-- `workflow.ClaimTask`. -/
structure ClaimTask where
  id : String
  state : String
  acting : String
  claim : String
  found : Bool
  awaitsAgent : Bool
  ran : Bool
  unmet : List String

/-- `workflow.ClaimRequest`. Both chains give Dispatch ancestors nearest first. -/
structure ClaimRequest where
  issue : String
  tree : String
  within : String
  pending : String
  done : Bool
  treeChain : List String
  issueChain : List String
  tasks : List ClaimTask

/-- `workflow.ClaimOutcome`, whose strings are `ClaimOutcome.text`. -/
inductive ClaimOutcome where
  | take
  | taken
  | closed
  | pending
  | outside
  | missing
  | held
  | notReady
  deriving DecidableEq

def ClaimOutcome.text : ClaimOutcome → String
  | .take => "take"
  | .taken => "taken"
  | .closed => "closed"
  | .pending => "pending"
  | .outside => "outside"
  | .missing => "missing"
  | .held => "held"
  | .notReady => "not_ready"

/-- `workflow.ClaimDecision`. -/
structure ClaimDecision where
  outcome : ClaimOutcome
  task : String := ""
  holder : String := ""

private def sameComposition (tree issue : List String) : Bool :=
  match tree.getLast?, issue.getLast? with
  | some t, some i => t == i
  | _, _ => false

private def claimTaskBlock (issue : String) (t : ClaimTask) : Option ClaimDecision :=
  if !t.found then
    some ⟨.missing, t.id, "the selected plan of " ++ issue ++ " has no task " ++ t.id⟩
  else if t.claim != "" then
    some { outcome := .held, task := t.id, holder := t.claim }
  else if t.acting != "" then
    some { outcome := .held, task := t.id, holder := t.acting }
  else if t.ran || !(t.state == "waiting" || (t.state == "running" && t.awaitsAgent)) then
    some ⟨.held, t.id, "task " ++ t.id ++ " of " ++ issue ++ ", which is " ++ t.state⟩
  else if !t.unmet.isEmpty then
    some ⟨.notReady, t.id, "task " ++ t.id ++ " of " ++ issue ++ " needs " ++ ", ".intercalate t.unmet⟩
  else none

private def claimTasks (issue : String) : List ClaimTask → ClaimDecision
  | [] => { outcome := .take }
  | t :: ts =>
    match claimTaskBlock issue t with
    | some d => d
    | none => claimTasks issue ts

/-- `workflow.Claim`. The first refusal stops the whole subset. -/
def claim (r : ClaimRequest) : ClaimDecision :=
  if r.done then { outcome := .closed, holder := r.issue ++ " is done" }
  else if r.tree != "" && r.within == r.tree then { outcome := .taken }
  else if r.pending != "" then
    { outcome := .pending, holder := "the take-in of " ++ r.issue ++ " into the tree of " ++ r.pending }
  else if !sameComposition r.treeChain r.issueChain then
    ⟨.outside, "", r.issue ++ " is outside the composition of the tree of " ++ r.tree⟩
  else claimTasks r.issue r.tasks

/-- `workflow.ClaimedMayStart`. -/
def claimedMayStart (pending : Bool) : Bool :=
  !pending

end Workflow.Acquire
