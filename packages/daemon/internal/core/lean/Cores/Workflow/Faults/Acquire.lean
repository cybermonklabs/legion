import Cores.Workflow.Acquire

/-!
# The take-in and takeover plants

Each plant is `acquire` or `takenInMayStart` with one check changed. A concrete request refutes each
plant. `acquire_leancopy_test.go` compares the corresponding Go plants against the Lean copy.

- `ignoreSilent` counts a started claim only while its session is ready: a silent holder is passed over.
- `ignoreActing` skips an acting manager start.
- `ignorePlan` passes over the plan another tree's owner gave.
- `ignoreAcknowledgedTree` accepts an acknowledgement for another destination.
- `ignoreRevision` accepts an acknowledgement at another management revision.
- `workerHolds` makes a started worker claim hold the issue instead of keeping its step on takeover.
- `liveIgnored` lets a manager that no longer holds its role block.
- `staleIgnored` passes over the management revision check.
- `parentIgnored` permits a fresh take-in with no parent.
- `startUnselected` starts a taken-in issue before a plan is selected for it.
-/

namespace Workflow.Faults.Acquire

open Workflow.Acquire

def ignoreSilent (r : Request) : Decision :=
  acquire { r with claims := r.claims.filter fun c => c.unstarted || c.state == "ready" }

def ignoreActing (r : Request) : Decision :=
  acquire { r with starts := r.starts.map fun s =>
    if s.kind == "manages" then { s with acting := false } else s }

def ignorePlan (r : Request) : Decision :=
  acquire { r with plannedBy := [] }

def ignoreAcknowledgedTree (r : Request) : Decision :=
  acquire { r with acknowledgements := r.acknowledgements.map fun a => { a with tree := r.tree } }

def ignoreRevision (r : Request) : Decision :=
  acquire { r with acknowledgements := r.acknowledgements.map fun a => { a with revision := r.revision } }

def workerHolds (r : Request) : Decision :=
  acquire { r with claims := r.claims.map fun c =>
    if c.kind == "works" then { c with kind := "holds" } else c }

def liveIgnored (r : Request) : Decision :=
  acquire { r with claims := r.claims.map fun c => { c with live := true } }

def staleIgnored (r : Request) : Decision :=
  acquire { r with acknowledgements := r.acknowledgements.filter fun a =>
    a.operation != r.operation || a.revision == r.revision }

def parentIgnored (r : Request) : Decision :=
  let d := acquire r
  if d.outcome = .parentRequired then { outcome := .take } else d

def startUnselected (_takenIn _selected : Bool) : Bool :=
  true

/-- ACME-2 taken into the tree of ACME-1, with nothing that refuses it. -/
def base : Request :=
  { issue := "ACME-2", tree := "ACME-1", within := "", done := false, pending := "", plannedBy := [],
    children := [], includeChildren := false, claims := [], starts := [],
    operation := "0f8a6d2e-4c1b-4c3e-9a57-2d6b8e1f0c94", parent := "ACME-1",
    revision := 3, acknowledgements := [] }

/-- A live architect's started claim whose session is idle. -/
def silent : Claim :=
  ⟨"acme-acme-2-architect", "ACME-2", "architect", "ses-b", "idle", false, true, "manages"⟩

def acting : Start :=
  ⟨"ACME-2", "architect", true, "manages"⟩

def queued : Start :=
  ⟨"ACME-2", "architect", false, "manages"⟩

private def managerRequest (a : Acknowledgement) : Request :=
  { base with claims := [{ silent with state := "ready" }], acknowledgements := [a] }

private def exactAck : Acknowledgement :=
  ⟨base.operation, base.issue, base.tree, base.parent, silent.session, base.revision⟩

private def workerRequest : Request :=
  { base with claims := [⟨"acme-acme-2-implementer", "ACME-2", "implementer",
    "ses-i", "working", false, true, "works"⟩] }

theorem refutes_ignore_silent : ¬ StartedClaimRefuses ignoreSilent := by
  intro h
  exact h { base with claims := [silent] } silent (List.mem_singleton.mpr rfl) rfl (by decide +kernel)

theorem refutes_ignore_acting : ¬ ActingStartRefuses ignoreActing := by
  intro h
  exact h { base with starts := [acting] } acting (List.mem_singleton.mpr rfl) rfl (by decide +kernel)

theorem refutes_ignore_plan : ¬ OtherPlanRefuses ignorePlan := by
  intro h
  exact h { base with plannedBy := ["ACME-5"] } "ACME-5" (List.mem_singleton.mpr rfl) (by decide +kernel)
    (by decide +kernel)

theorem refutes_ignore_acknowledged_tree :
    let r := managerRequest { exactAck with tree := "ACME-9" }
    (acquire r).outcome = .unacknowledged ∧ (ignoreAcknowledgedTree r).outcome = .takeOver := by
  decide +kernel

theorem refutes_ignore_revision :
    let r := managerRequest { exactAck with revision := 2 }
    (acquire r).outcome = .stale ∧
      (acquire r).holder =
        "the takeover of ACME-2 was acknowledged at management revision 2, and the issue is now at revision 3" ∧
      (ignoreRevision r).outcome = .takeOver := by
  decide +kernel

theorem refutes_worker_holds :
    (acquire workerRequest).outcome = .takeOver ∧ (workerHolds workerRequest).outcome = .held := by
  decide +kernel

theorem refutes_live_ignored :
    let r := { base with claims := [{ silent with live := false, state := "failed" }] }
    (acquire r).outcome = .takeOver ∧ (liveIgnored r).outcome = .unacknowledged := by
  decide +kernel

theorem refutes_stale_ignored :
    let ack := { exactAck with revision := 2 }
    let claimRequest := managerRequest ack
    let startRequest := { base with starts := [acting], acknowledgements := [ack] }
    (acquire claimRequest).outcome = .stale ∧ (staleIgnored claimRequest).outcome = .unacknowledged ∧
      (acquire startRequest).outcome = .stale ∧ (staleIgnored startRequest).outcome = .held := by
  decide +kernel

theorem refutes_parent_ignored :
    let r := { base with parent := "" }
    (acquire r).outcome = .parentRequired ∧ (parentIgnored r).outcome = .take := by
  decide +kernel

theorem acting_worker_takes_over :
    (acquire { base with starts := [{ acting with kind := "works" }] }).outcome = .takeOver := by
  decide +kernel

theorem refutes_start_unselected : ¬ StartsOnlySelected startUnselected := by
  intro h
  exact absurd (h false rfl) (by decide)

/-- A silent manager has not acknowledged; an acting manager start holds; a queued start does not
hold; a plan from another tree makes it a takeover. -/
theorem copy_at_plants :
    (acquire { base with claims := [silent] }).outcome = .unacknowledged ∧
      (acquire { base with starts := [acting] }).outcome = .held ∧
      (acquire { base with starts := [queued] }).outcome = .take ∧
      (acquire { base with plannedBy := ["ACME-5"] }).outcome = .takeOver := by
  decide +kernel

end Workflow.Faults.Acquire
