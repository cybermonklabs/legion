import Cores.Delivery.Faults.C5Common

/-!
# Acceptance: a started task owed again holds no deliver obligation

R7's table: a deliver obligation is created when "a task is owed to a worker whose session runs,
or the worker's own turn ends with the task still owed". The copy closes a task's deliver
obligation when its turn starts (`confirm`), and opens a new episode for a started task only in
`requeued` (a result error, a busy or no-turn result, a late refusal, a `down`). The expiry of the
result bound after the task's turn ended (order 7) and the expiry of a restart's doubt (order 8)
put a started task back in the queue without `requeued`.

`turn_end_owes_unowned`: `T1`'s turn starts (its obligation closes as started) and ends with no
result; at the result bound the copy sends `T1` again, and holds no obligation for it.
`restart_owes_unowned`: `T1`'s turn starts, the runner restarts; at the doubt's bound `T1` is queued
again, not withdrawn, and the copy holds no obligation for it. No registered statement requires an
Open at either event (`TriggerNarrow.trig_of_agree`).
-/

namespace Delivery.Acceptance.UnownedRequeue

open Delivery Delivery.Witness Delivery.Faults.C5

def renderedT1 : Event :=
  { (default : Event) with kind := EventRendered, «at» := 2100, rendered := ⟨4, false, "d"⟩ }

def answerT1 : Event :=
  { (default : Event) with kind := EventPromptAnswer, «at» := 2200, promptAnswer := ⟨6, default, AnswerAccepted⟩ }

def startT1 : Event := turnStartedOf 2300 worker 1

def endT1 : Event :=
  { (default : Event) with kind := EventTurnEnded, «at» := 2400, turn := ⟨worker, 1, ⟨1, 2⟩, false, ""⟩ }

def restartAt : Event := { (default : Event) with kind := EventRestart, «at» := 3000 }

/-- An event no row reads, at time `t`: the runner's tick. -/
def tick (t : Core.Time) : Event := { (default : Event) with kind := "tick", «at» := t }

def promptedT1 : List Event := oneTask ++ [renderedT1, answerT1]

set_option maxRecDepth 100000 in
theorem turn_end_owes_unowned :
    let s := runOf step defaults default (promptedT1 ++ [startT1, endT1])
    let r := step defaults s (tick 8000)
    (s.tasks.map fun u => (u.id, u.started)) = [("T1", true)] ∧
    (r.2.filter (·.kind == EffectPrompt)).map (·.prompt.task) = ["T1"] ∧
    r.2.all (·.kind != EffectOpen) = true ∧ r.1.owed = [] := by
  decide +kernel

set_option maxRecDepth 100000 in
theorem restart_owes_unowned :
    let r := step defaults (runOf step defaults default (promptedT1 ++ [startT1, restartAt])) (tick 8100)
    (r.1.tasks.map fun u => (u.id, u.phase, u.withdrawn)) = [("T1", TaskQueued, "")] ∧
    r.2.all (·.kind != EffectOpen) = true ∧ r.1.owed = [] := by
  decide +kernel

#print axioms turn_end_owes_unowned
#print axioms restart_owes_unowned

end Delivery.Acceptance.UnownedRequeue
