import Cores.Workflow.Acquire

/-!
# The take-in's planted faults

Each plant is `acquire` or `takenInMayStart` with one check dropped, and each is refuted against
the property of `Acquire.lean` that check upholds, by a request `decide` evaluates. The comparison
`acquire_leancopy_test.go` runs the same plants in Go against the copy, so it can fail on each.

- `ignoreSilent` counts a started claim only while its session is ready: a silent holder is passed over.
- `ignoreActing` holds a start a lane runs now like any other.
- `dropHeld` leaves the last held start out of a take.
- `ignorePlan` passes over the plan another tree's owner gave.
- `startUnselected` starts a taken-in issue before a plan is selected for it.
-/

namespace Workflow.Faults.Acquire

open Workflow.Acquire

def ignoreSilent (r : Request) : Decision :=
  acquire { r with claims := r.claims.filter fun c => c.unstarted || c.state == "ready" }

def ignoreActing (r : Request) : Decision :=
  acquire { r with starts := r.starts.map fun s => { s with acting := false } }

def dropHeld (r : Request) : Decision :=
  let d := acquire r
  { d with hold := d.hold.dropLast }

def ignorePlan (r : Request) : Decision :=
  acquire { r with plannedBy := [] }

def startUnselected (_takenIn _selected : Bool) : Bool :=
  true

/-- ACME-2 taken into the tree of ACME-1, with nothing that refuses it. -/
def base : Request :=
  { issue := "ACME-2", tree := "ACME-1", within := "", done := false, pending := "", plannedBy := [],
    children := [], includeChildren := false, claims := [], starts := [] }

/-- The started claim of an architect whose session is silent. -/
def silent : Claim :=
  ⟨"acme-acme-2-architect", "ACME-2", "architect", "ses-b", "idle", false⟩

def acting : Start :=
  ⟨7, "ACME-2", "architect", true⟩

def queued : Start :=
  ⟨7, "ACME-2", "architect", false⟩

theorem refutes_ignore_silent : ¬ StartedClaimRefuses ignoreSilent := by
  intro h
  exact h { base with claims := [silent] } silent (List.mem_singleton.mpr rfl) rfl (by decide +kernel)

theorem refutes_ignore_acting : ¬ ActingStartRefuses ignoreActing := by
  intro h
  exact h { base with starts := [acting] } acting (List.mem_singleton.mpr rfl) rfl (by decide +kernel)

theorem refutes_drop_held : ¬ HoldsNonActingStarts dropHeld := by
  intro h
  exact absurd (h { base with starts := [queued] } (by decide +kernel)) (by decide +kernel)

theorem refutes_ignore_plan : ¬ OtherPlanRefuses ignorePlan := by
  intro h
  exact h { base with plannedBy := ["ACME-5"] } "ACME-5" (List.mem_singleton.mpr rfl) (by decide +kernel)
    (by decide +kernel)

theorem refutes_start_unselected : ¬ StartsOnlySelected startUnselected := by
  intro h
  exact absurd (h false rfl) (by decide)

/-- The copy at each plant's request: the silent claim and the acting start hold the issue, the
queued start is held, and the other tree's plan makes it planned work. -/
theorem copy_at_plants :
    (acquire { base with claims := [silent] }).outcome = .held ∧
      (acquire { base with starts := [acting] }).outcome = .held ∧
      (acquire { base with starts := [queued] }).hold = [7] ∧
      (acquire { base with plannedBy := ["ACME-5"] }).outcome = .planned := by
  decide +kernel

end Workflow.Faults.Acquire
