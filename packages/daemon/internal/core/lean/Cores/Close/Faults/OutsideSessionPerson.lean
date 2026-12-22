import Cores.Close.Doors

/-!
# OutsideSessionPerson: a session outside the tree is taken for a person

The prior door (`sessionStatusWrite`, `engine_dispatch.go:413`): whether a session that holds no
claim of the tree writes on a running tree is asked of the issue itself (`record.TreeRunning`),
which answers false for every child, so the session's status on a merged child is taken as a
person's move: its done is recorded as a person's close and the child leaves the workflow at done.
`refutes` shows that `DoorsSound` does not hold of it: that session's done writes done while the
child's close waits. `control`: the engine's decision of the same door on the same facts writes no
done.

The raw-event fault `trustsSessionOwner` instead mistakes an outside session's recorded
owner for proof of a person credential. A matching login without that proof is not enough.
-/

namespace Close.Faults.OutsideSessionPerson

open Close Close.Doors

/-- The decision with the prior door: a session outside the tree decides as a person. -/
def decide : Door → Action
  | .status .outsideSession s => Doors.decide (.status .person s)
  | d => Doors.decide d

/-- A merged child whose close waits: it has no read of its checks yet. -/
def waits : Rules.Facts :=
  ⟨"o/r", ⟨1, "h1", "m1", "main", "o/r", Time.zero⟩, [], [], Time.zero, 0, [], [], [], none, 1, [], false, [], false,
    0, "", [], []⟩

def door : Door := .status .outsideSession "done"

theorem refutes : ¬ DoorsSound decide := by
  intro h
  have := h door waits .personsClose rfl
  simp [door] at this

theorem control : writesDone (Doors.decide door) waits = none := by decide

/-- The fault uses the session owner's login without checking the person stamp. -/
def trustsSessionOwner : Door → Action
  | .statusEvent event wait =>
    if event.actor == .outsideSession && event.login != "" then
      Doors.decide (.statusEvent { event with personCredential := true } wait)
    else Doors.decide (.statusEvent event wait)
  | d => Doors.decide d

private def ownerDoor : Door :=
  .statusEvent ⟨.outsideSession, "requester-owner", false, "done"⟩ (.named "requester-owner")

#eval (Doors.decide ownerDoor, writesDone (Doors.decide ownerDoor) waits)
#guard Doors.decide ownerDoor == .setBackAndJudge

theorem unstamped_owner_refutes : ¬ DoorsSound trustsSessionOwner := by
  intro sound
  have wrong := sound ownerDoor waits .personsClose (by decide +kernel)
  have unauthorized : ownerDoor.authorizedPersonClose = false := rfl
  rw [unauthorized] at wrong
  simp at wrong

/-- Even the named initiator's login cannot authorize this unstamped session.
The daemon must set the status back; it does not write done. -/
theorem unstamped_owner_control :
    Doors.decide ownerDoor = .setBackAndJudge ∧
    writesDone (Doors.decide ownerDoor) waits = none := by
  decide +kernel

/-- info: 'Close.Faults.OutsideSessionPerson.refutes' depends on axioms: [propext, Classical.choice, Quot.sound] -/
#guard_msgs in #print axioms refutes
/-- info: 'Close.Faults.OutsideSessionPerson.control' depends on axioms: [propext, Classical.choice, Quot.sound] -/
#guard_msgs in #print axioms control

end Close.Faults.OutsideSessionPerson
