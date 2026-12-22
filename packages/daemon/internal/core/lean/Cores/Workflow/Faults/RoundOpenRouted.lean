import Cores.Workflow.Witnesses.Round

/-!
# RoundOpenRouted: the core asks the composed route to open the round obligation

The planted fault of `openRound` before c2101c3a (at 896d456b it emitted `EffectRound`, naming the reviewer's claim,
run and words, and the composed route turned it into the Open of the round obligation, `core/daemon`'s `roundOpen`):
the workflow core opened no obligation of kind `round` itself, so its own effects did not say what the table holds.
Since c2101c3a the core emits the generic `EffectOpen` of kind `round` (`ObligationRound`), subject
`<issue>/<task>/reviewer/round`, its episode the effect's own id, owed by the issue's owner with the start limit, and
keeps that id as the task's `round` (Go `core/workflow/review.go:540-550` at c2101c3a; `OpenedKinds` lists `round`,
`types.go:682-683`; `TestTheCoreOpensOnlyItsDeclaredObligationKinds`).

Task `a` of `Witnesses/Round.lean` at its review (2), running, waiting for nothing and owed nothing, its round
standing and not waiting on GitHub; no effect emitted yet.

- `OpensRoundObligation`: the round's open is that `EffectOpen`, of id 1, and the task keeps episode 1.
- `fires`: the old `openRound` emits the routed effect instead. `refutes`: it breaks `OpensRoundObligation`.
- `control`: the copy meets it; `control_here`: a task whose round waits on GitHub opens none.
-/

namespace Workflow.Faults.RoundOpenRouted

open Workflow Workflow.Witnesses.Round

/-- The routed round effect before c2101c3a: the reviewer's claim, its task, place and entry, its words. -/
def roundEffectOld (t : Task) (worked : StepRecord) : Effect :=
  { (default : Effect) with
    kind := "round"
    owe := { (default : Owe) with claim := worked.claim, role := Reviewer, task := t.id, place := t.«at»,
                                  phase := Reviewing, entry := worked.entry }
    message := { «to» := worked.claim, role := Reviewer,
                 body := s!"task {t.id}'s review round at place {t.«at»} has answered nothing" } }

/-- The copy's `openRound` before c2101c3a, on the reviewer's completion of entry 1. -/
def openRoundOld (st : Stepping) (ti : Nat) : Stepping :=
  let t := st.s.tasks.getD ti default
  if roundDue st ti && roundStands t && !roundWaits st.s t then
    let (id, st) := emit st (roundEffectOld t { (default : StepRecord) with claim := "LEG-7/reviewer", entry := 1 })
    { st with s.tasks := putTask st.s.tasks ti { t with round := id } }
  else st

/-- Task `a` at its review with no effect emitted. -/
def atReview : Stepping := stepping (at_ 2 1 MergeStateClean)

/-- The Open of `a`'s round obligation, episode 1. -/
def roundOpen : Effect :=
  { (default : Effect) with
    id := 1, kind := EffectOpen
    «open» := { kind := ObligationRound, subject := "LEG-7/a/reviewer/round", episode := 1, owner := "LEG-7/architect",
                workLimit := Core.StartBound, «until» := 0 } }

/-- c2101c3a: the core itself opens the round obligation, its episode its own id. -/
def OpensRoundObligation (op : Stepping → Nat → Stepping) : Prop :=
  (op atReview 0).effects = [roundOpen] ∧ (op atReview 0).s.tasks.map (·.round) = [1]

/-- The fault fires: the old `openRound` emits the routed effect, which opens nothing. -/
theorem fires :
    (openRoundOld atReview 0).effects ≠ [roundOpen] ∧ (openRoundOld atReview 0).effects.map (·.kind) = ["round"] := by
  decide +kernel

/-- CLOSED: `OpensRoundObligation` refuses the old `openRound`. -/
theorem refutes : ¬ OpensRoundObligation openRoundOld := fun h => fires.1 h.1

/-- The control: the copy meets `OpensRoundObligation`. -/
theorem control : OpensRoundObligation openRound := by
  unfold OpensRoundObligation
  decide +kernel

/-- The control: where the reviewer's approval waits on GitHub's merge state (`BLOCKED`), the copy opens nothing. -/
theorem control_here :
    (openRound (stepping { at_ 2 1 MergeStateBlocked with
      pullRequest.approval := { yes := true, head := "h2" }, rows := [priorReview VerdictPass] }) 0).effects = [] := by
  decide +kernel

/-- info: 'Workflow.Faults.RoundOpenRouted.fires' depends on axioms: [propext, Classical.choice, Quot.sound] -/
#guard_msgs in #print axioms fires
/-- info: 'Workflow.Faults.RoundOpenRouted.refutes' depends on axioms: [propext, Classical.choice, Quot.sound] -/
#guard_msgs in #print axioms refutes
/-- info: 'Workflow.Faults.RoundOpenRouted.control' depends on axioms: [propext, Classical.choice, Quot.sound] -/
#guard_msgs in #print axioms control
/-- info: 'Workflow.Faults.RoundOpenRouted.control_here' depends on axioms: [propext, Classical.choice, Quot.sound] -/
#guard_msgs in #print axioms control_here

end Workflow.Faults.RoundOpenRouted
