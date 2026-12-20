import Cores.Tree.Proofs

/-!
# The tree model's cases: a reachable example of each theorem, and the table for the code's tests

`today` has the shapes of today's data: a closed parent with an open child (one of the 76), a held
parent with a working child, a closed parent of an unlisted project with an open child, a closed
grandparent of a listed project above a closed parent of an unlisted project above an open issue,
and closed chains. Closed issues 1, 8 and 13 keep open steps of an old plan, so a reopen that does
not clear them fails the cases. Project 1 is listed and project 2 is not. `good` is `today` after
the start-up repair (`good_eq`). Each example is checked by `decide`, so Dispatch's and the
engine's table tests can copy the state, the event and the expected result from here.
-/

namespace Tree.Cases

def iss (st : Status) (p : Option Id) (project : Nat) (steps : Nat := 0) : Issue :=
  ⟨st, p, true, project, steps⟩

def today : State := ⟨[
  (1, iss .done none 1 3),
  (2, iss .todo (some 1) 1 2),
  (3, iss .backlog none 1),
  (4, iss .inProgress (some 3) 1 1),
  (5, iss .done none 2),
  (6, iss .todo (some 5) 2 1),
  (8, iss .done none 1 1),
  (9, iss .done (some 8) 2),
  (10, iss .todo (some 9) 1 1),
  (11, iss .done (some 12) 1),
  (12, iss .done none 1),
  (13, iss .done none 1 2),
  (14, iss .done (some 13) 2),
  (15, iss .done (some 14) 1),
  (20, iss .todo none 2 1),
  (21, iss .todo (some 20) 2 1)], [1], [1, 2]⟩

/-- `today` after the repair: issues 1 and 8 reopened to `inProgress` with their old steps cleared. -/
def good : State := ⟨[
  (1, ⟨.inProgress, none, true, 1, 0⟩),
  (2, iss .todo (some 1) 1 2),
  (3, iss .backlog none 1),
  (4, iss .inProgress (some 3) 1 1),
  (5, iss .done none 2),
  (6, iss .todo (some 5) 2 1),
  (8, ⟨.inProgress, none, true, 1, 0⟩),
  (9, iss .done (some 8) 2),
  (10, iss .todo (some 9) 1 1),
  (11, iss .done (some 12) 1),
  (12, iss .done none 1),
  (13, iss .done none 1 2),
  (14, iss .done (some 13) 2),
  (15, iss .done (some 14) 1),
  (20, iss .todo none 2 1),
  (21, iss .todo (some 20) 2 1)], [1], [1, 2]⟩

/-! ## Theorem 2: the repair, from today's state -/

theorem today_wf : WF today := by decide
theorem today_breaks_rule1 : ¬ Rule1 today := by decide

/-- The repair reopens the closed issues of the listed project with an open issue below them (1,
and 8 through issue 9 of the unlisted project), and nothing else: 5 and 9 of the unlisted project
stay closed, held 3 and its working child 4 keep their records, and no link changes. -/
theorem good_eq : repair today = good := by decide

example : Rule1 (repair today) := repair_rule1 today
example : Rule1 good := good_eq ▸ repair_rule1 today
example : repair good = good := good_eq ▸ repair_idem today
example : parentOf good 2 = some 1 ∧ parentOf good 10 = some 9 := by decide

/-- With no project listed, rule 1 asks nothing; listing project 1 and starting reaches it. -/
example : Rule1 ⟨today.issues, [], [1, 2]⟩ ∧ ¬ Rule1 ⟨today.issues, [1], [1, 2]⟩ := by decide
example : Rule1 (start ⟨today.issues, [], [1, 2]⟩ [1]) := start_rule1 _ _

/-- Listing project 2 as well reopens its closed issues with an open issue below them (5 and 9);
14, with no open issue below it, stays closed. -/
example : stat (start today [1, 2]) 5 = some .inProgress ∧ stat (start today [1, 2]) 9 = some .inProgress ∧
    stat (start today [1, 2]) 14 = some .done := by decide

/-! ## The agents: a repaired parent is eligible and holds no slot -/

example : Runnable good 1 ∧ ¬ Slot good 1 ∧ ¬ Agent good 1 0 ∧ stepsOf today 1 = 3 ∧
    stepsOf good 1 = 0 := by decide
example : Slot today 2 ∧ Agent today 2 1 ∧ ¬ Agent today 2 2 := by decide
example : ∀ i, i ∈ keys today → (Slot good i ↔ Slot today i) := by decide
example (i : Id) (k : Nat) : Agent good i k ↔ Agent today i k := good_eq ▸ repair_agents today i k

/-! ## Theorem 1: each write from `good`, which holds rule 1 -/

theorem good_wf : WF good := by decide
theorem good_rule1 : Rule1 good := by decide

/-- A reopen through a closed issue of an unlisted project reopens the closed issue of the listed
project above it (13, clearing its two old steps) and leaves the unlisted one (14) closed. -/
example : stat (step good (.setStatus 15 .todo)) 13 = some .inProgress ∧
    stat (step good (.setStatus 15 .todo)) 14 = some .done ∧
    stepsOf good 13 = 2 ∧ stepsOf (step good (.setStatus 15 .todo)) 13 = 0 := by decide
example : Rule1 (step good (.setStatus 15 .todo)) := rule1_kept good (.setStatus 15 .todo) good_rule1
example : WF (step good (.setStatus 15 .todo)) := wf_kept good _ good_wf

/-- A create of an id an existing link already names is refused: here issue 1 names absent 7. -/
def dangling : State := ⟨[(1, iss .todo (some 7) 1 1)], [1], [1]⟩
example : Rule1 dangling ∧ Acyclic dangling ∧ ¬ Linked dangling := by decide
example : apply dangling (.create 7 (iss .done none 1)) = none := by decide
example : apply dangling (.create 7 (iss .done (some 1) 1)) = none := by decide

/-- A child's reopen sets its closed parent of the listed project to `inProgress`. -/
example : stat (step good (.setStatus 11 .todo)) 12 = some .inProgress := by decide

/-- A person's direct reopen restarts the issue with a plan of no tasks (LEGION, 20:06Z): 13 had
two old steps and comes back with none, so no agent or slot. -/
example : stepsOf good 13 = 2 ∧ stat (step good (.setStatus 13 .todo)) 13 = some .todo ∧
    stepsOf (step good (.setStatus 13 .todo)) 13 = 0 ∧ ¬ Slot (step good (.setStatus 13 .todo)) 13 := by
  decide

/-- Transition 1: a close with an open issue below, through an unlisted issue, is refused; a close
of an issue of the unlisted project with an open child is not. -/
example : apply good (.setStatus 8 .done) = none := by decide
example : stat (step good (.setStatus 20 .done)) 20 = some .done := by decide

/-- Transition 3: a create of an open issue under a closed issue that is, or has above it, a closed
issue of the listed project is refused (LEGION, 20:06Z); a create reopens nothing. -/
example : apply good (.create 30 (iss .todo (some 12) 1)) = none := by decide
example : apply good (.create 30 (iss .todo (some 14) 2)) = none := by decide
example : (apply good (.create 30 (iss .todo (some 5) 2))).isSome := by decide
example : (apply good (.create 30 (iss .done (some 12) 1))).isSome := by decide

/-- Transition 3 for a move: an open issue, or an issue with an open issue below it, under a
closed issue of the listed project is refused; so is a cycle and a missing parent. -/
example : apply good (.move 2 (some 12)) = none := by decide
example : apply good (.move 5 (some 12)) = none := by decide
example : apply good (.move 1 (some 2)) = none := by decide
example : apply good (.move 2 (some 99)) = none := by decide
example : (apply good (.move 2 (some 3))).isSome := by decide

/-- Transition 4: a hold of a parent with a child in work is accepted, and so is a status write of
a working child under a held parent. -/
example : (apply good (.setStatus 1 .backlog)).isSome := by decide
example : (apply good (.setStatus 4 .testing)).isSome := by decide
example : (apply good (.setLabel 1 false)).isSome := by decide

/-! ## Theorems 3 and 4: the engine's set across a hold and its return -/

/-- The hold of 1 stops its child 2 with no status change; the return to `inProgress` restarts it,
and every record is back. -/
example : runnableSet good 2 = true ∧
    engine good (.setStatus 1 .backlog) (runnableSet good) 2 = false ∧
    stat (step good (.setStatus 1 .backlog)) 2 = some .todo := by decide
example : run good [.setStatus 1 .backlog, .setStatus 1 .inProgress] = good := by decide
example : engineRun good [.setStatus 1 .backlog, .setStatus 1 .inProgress] (runnableSet good) 2 = true := by
  decide
example (d : Id) : engineRun good [.setStatus 1 .backlog, .setStatus 1 .inProgress] (runnableSet good) d = true ↔
    Runnable good d := by
  rw [engine_from_scratch]
  rw [show run good [.setStatus 1 .backlog, .setStatus 1 .inProgress] = good by decide]

/-- The label's removal stops 2 the same way, and the label back restarts it. -/
example : engine good (.setLabel 1 false) (runnableSet good) 2 = false := by decide
example : run good [.setLabel 1 false, .setLabel 1 true] = good := by decide

/-- At Dispatch's start, the engine's step over the repair's rows makes 1 eligible. -/
example : runnableSet today 1 = false ∧ engineRepair today (runnableSet today) 1 = true := by decide


/-! ## Rule 2 and the projects the deployment runs (LEGION, 00:01Z) -/

/-- Project 1 is run but not listed; project 3 (SAMI-1's) is listed but not run, so a reading of
rule 2 that read `listed` for `runs` fails here. 50 is an unlabelled SAMI-1 epic above Legion root
51 and its child 52; 53 is a held SAMI-1 epic above Legion root 54; 55 is an unlabelled issue of
project 1 above 56; 57 is a labelled issue of project 3. 60 is a held issue of project 1 above
unlabelled SAMI-1 issue 61 above Legion issue 62, and 63 an unlabelled issue of project 1 above
labelled SAMI-1 issue 64 above Legion issue 65: the walk must pass over the SAMI-1 issue, labelled
or not, and read what is above it. -/
def sami : State := ⟨[
  (50, ⟨.todo, none, false, 3, 0⟩),
  (51, iss .todo (some 50) 1 1),
  (52, iss .todo (some 51) 1 1),
  (53, ⟨.backlog, none, false, 3, 0⟩),
  (54, iss .todo (some 53) 1 1),
  (55, ⟨.todo, none, false, 1, 0⟩),
  (56, iss .todo (some 55) 1 1),
  (57, iss .todo none 3 1),
  (60, iss .backlog none 1),
  (61, ⟨.todo, some 60, false, 3, 0⟩),
  (62, iss .todo (some 61) 1 1),
  (63, ⟨.todo, none, false, 1, 0⟩),
  (64, ⟨.todo, some 63, true, 3, 0⟩),
  (65, iss .todo (some 64) 1 1)], [3], [1]⟩

/-- The SAMI-1 epic's missing label is never read: 51 and 52 run. A held epic stops what is below
it in any project; a missing label in a project the deployment runs stops what is below it; an
issue of a project the deployment does not run never runs; and a stop above a SAMI-1 issue still
reaches the work below it (62 and 65). -/
example : Runnable sami 51 ∧ Runnable sami 52 ∧ ¬ Runnable sami 54 ∧ ¬ Runnable sami 56 ∧
    ¬ Runnable sami 57 ∧ ¬ Runnable sami 62 ∧ ¬ Runnable sami 65 := by decide

/-- A write above a SAMI-1 issue reaches the work below it: the return of 60 starts 62, and the
label on 63 starts 65. -/
example : runnableSet sami 62 = false ∧ engine sami (.setStatus 60 .todo) (runnableSet sami) 62 = true ∧
    runnableSet sami 65 = false ∧ engine sami (.setLabel 63 true) (runnableSet sami) 65 = true := by
  decide

/-- A label write on the SAMI-1 epic stops and starts nothing: 51 stays in the engine's set when
the epic gains the label, and when it loses it again. -/
def samiL : State := step sami (.setLabel 50 true)
example : engine sami (.setLabel 50 true) (runnableSet sami) 51 = true ∧
    engine samiL (.setLabel 50 false) (runnableSet samiL) 51 = true ∧
    engine samiL (.setLabel 50 false) (runnableSet samiL) 52 = true := by decide
example : Runnable (step sami (.setLabel 50 true)) 51 ↔ Runnable sami 51 :=
  unrun_label_keeps (s := sami) (p := 50) (x := ⟨.todo, none, false, 3, 0⟩) (by decide) (by decide) 51

/-- The epic's hold stops 51 and 52 with no status change, and its return restarts them. -/
example : engine sami (.setStatus 50 .backlog) (runnableSet sami) 51 = false ∧
    engine sami (.setStatus 50 .backlog) (runnableSet sami) 52 = false ∧
    stat (step sami (.setStatus 50 .backlog)) 52 = some .todo := by decide
example : run sami [.setStatus 50 .backlog, .setStatus 50 .todo] = sami := by decide
example : engineRun sami [.setStatus 50 .backlog, .setStatus 50 .todo] (runnableSet sami) 51 = true ∧
    engineRun sami [.setStatus 50 .backlog, .setStatus 50 .todo] (runnableSet sami) 52 = true := by
  decide

/-- A label removal of Legion root 51, in a project the deployment runs, stops it and 52. -/
example : engine sami (.setLabel 51 false) (runnableSet sami) 51 = false ∧
    engine sami (.setLabel 51 false) (runnableSet sami) 52 = false := by decide

end Tree.Cases
