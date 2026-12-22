import Cores.Close.Doors

/-!
# ControllerPark: a controller can park without dropping or restarting verification

An authorized park preserves the wait. A later authorized todo restores verifying at the same
entry or restarts a next change with the open reasons. The faults close instead of parking, take
the controller's done as a person's close, or start a new generation when verifying resumes.
-/

namespace Close.Faults.ControllerPark

open Close Close.Doors

/-- A faulty park drops the wait as if a person had closed it. -/
def decide : Door → Action
  | .status .controller s =>
    if s == "backlog" || s == "icebox" then .personsClose else Doors.decide (.status .controller s)
  | d => Doors.decide d

/-- A merged issue whose close waits: it has no read of its checks yet. -/
def waits : Rules.Facts :=
  ⟨"o/r", ⟨1, "h1", "m1", "main", "o/r", Time.zero⟩, [], [], Time.zero, 0, [], [], [], none, 1, [], false, [], false,
    0, "", [], []⟩

def door : Door := .status .controller "icebox"

theorem refutes : ¬ DoorsSound decide := by
  intro h
  have := h door waits .personsClose rfl
  simp [door] at this

theorem control : writesDone (Doors.decide door) waits = none := by decide

def verifying : WaitRecord := ⟨.verifying, 2, ⟨3, 0⟩, 2, Rules.closeWaitOf waits, []⟩

def nextChange : WaitRecord :=
  { verifying with place := .nextChange, entered := ⟨4, 0⟩, openReasons := [3] }

/-- `TestTheControllerCanParkAndResumeAVerifyingChild`: preserve the stored clock and terms. -/
theorem verifying_park_resume :
    waitAfter (Doors.decide (.status .controller "backlog")) (.active verifying) = .parked verifying ∧
    waitAfter (Doors.decide door) (.active verifying) = .parked verifying ∧
    waitAfter (Doors.decide (.resumeParked .controller)) (.parked verifying) = .active verifying :=
  ⟨controller_park_keeps_wait _ _ rfl, controller_park_keeps_wait _ _ rfl, controller_resume_keeps_wait _ rfl⟩

/-- The next change keeps its wait while parked and restarts with the open reason on todo. -/
theorem next_change_park_resume :
    waitAfter (Doors.decide door) (.active nextChange) = .parked nextChange ∧
    waitAfter (Doors.decide (.resumeParked .controller)) (.parked nextChange) = .restartingChange 3 [3] :=
  ⟨controller_park_keeps_wait _ _ rfl, controller_resume_restarts_change _ rfl⟩

theorem refutes_park_keeps_wait :
    waitAfter (decide door) (.active verifying) ≠ .parked verifying := by decide

def doneAsPerson : Door → Action
  | .status .controller "done" => .personsClose
  | d => Doors.decide d

theorem refutes_done : ¬ DoorsSound doneAsPerson := by
  intro h
  have := h (.status .controller "done") waits .personsClose rfl
  simp at this

/-- `TestNoAgentsStatusEndsTheCloseWaitOfAMergedChild/the_controller's_done`. -/
theorem control_done :
    Doors.decide (.status .controller "done") = .setBackAndJudge ∧
    writesDone (Doors.decide (.status .controller "done")) waits = none :=
  ⟨controller_done_goes_to_judge, by decide⟩

def resumeInNewGeneration (w : WaitRecord) : WaitState :=
  .active { w with generation := w.generation + 1 }

theorem refutes_resume_same_generation :
    resumeInNewGeneration verifying ≠ waitAfter (Doors.decide (.resumeParked .controller)) (.parked verifying) := by
  decide

/-- info: 'Close.Faults.ControllerPark.refutes' depends on axioms: [propext, Classical.choice, Quot.sound] -/
#guard_msgs in #print axioms refutes
/-- info: 'Close.Faults.ControllerPark.control' depends on axioms: [propext, Classical.choice, Quot.sound] -/
#guard_msgs in #print axioms control

end Close.Faults.ControllerPark
