import Cores.Close.Doors

/-!
# ControllerPark: a controller can park without dropping or restarting verification

An authorized park preserves the wait, including on a next change. A later authorized todo
restores the active wait. The fault closes instead of parking. Two more faults treat the
controller's done as a person's close, or give the resumed wait a new generation.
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

def verifying : WaitRecord := ⟨.verifying, 2, ⟨3, 0⟩, 2, Rules.closeWaitOf waits⟩

def nextChange : WaitRecord := { verifying with place := .nextChange, entered := ⟨4, 0⟩ }

/-- `TestTheControllerCanParkAndResumeAVerifyingChild`: preserve the stored clock and terms. -/
theorem verifying_park_resume :
    waitAfter (Doors.decide (.status .controller "backlog")) (.active verifying) = .parked verifying ∧
    waitAfter (Doors.decide door) (.active verifying) = .parked verifying ∧
    waitAfter (Doors.decide .resumeParked) (.parked verifying) = .active verifying :=
  ⟨controller_park_keeps_wait _ _ rfl, controller_park_keeps_wait _ _ rfl, controller_resume_keeps_wait _⟩

/-- A parked next change keeps its own place and entry, not the verifying entry. -/
theorem next_change_park_resume :
    waitAfter (Doors.decide door) (.active nextChange) = .parked nextChange ∧
    waitAfter (Doors.decide .resumeParked) (.parked nextChange) = .active nextChange :=
  ⟨controller_park_keeps_wait _ _ rfl, controller_resume_keeps_wait _⟩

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
    resumeInNewGeneration verifying ≠ waitAfter (Doors.decide .resumeParked) (.parked verifying) := by
  decide

/-- info: 'Close.Faults.ControllerPark.refutes' depends on axioms: [propext, Classical.choice, Quot.sound] -/
#guard_msgs in #print axioms refutes
/-- info: 'Close.Faults.ControllerPark.control' depends on axioms: [propext, Classical.choice, Quot.sound] -/
#guard_msgs in #print axioms control

end Close.Faults.ControllerPark
