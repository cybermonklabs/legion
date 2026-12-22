import Engine.Model

namespace Engine.V3

structure Basis where
  revision : Nat
  epoch : Nat
  deriving DecidableEq, Repr

/-- Dispatch owns this row. A stop changes its epoch even if the issue later
    returns to the same status. The daemon needs no remembered status to test it. -/
structure IssueRow where
  status : IssueStatus
  managed : Bool
  basis : Basis
  deriving DecidableEq, Repr

def IssueRow.edit (row : IssueRow) (status : IssueStatus) (stop : Bool) : IssueRow :=
  { row with status, basis := ⟨row.basis.revision + 1, row.basis.epoch + if stop then 1 else 0⟩ }

structure Grant where
  epoch : Nat
  committedRevision : Nat
  deriving DecidableEq, Repr

def grantAdmission (row : IssueRow) (read : Basis) (hasSlot : Bool) : Option (IssueRow × Grant) :=
  if row.basis = read ∧ row.status = .todo ∧ row.managed = true ∧ hasSlot = true then
    let active := row.edit .in_progress false
    some (active, ⟨active.basis.epoch, active.basis.revision⟩)
  else none

def mayTakeFirstTurn (current : IssueRow) (grant : Option Grant) : Prop :=
  ∃ g, grant = some g ∧ current.status = .in_progress ∧ current.managed = true ∧
    g.epoch = current.basis.epoch ∧ g.committedRevision ≤ current.basis.revision

def sessionStillCurrent (current : IssueRow) (sessionEpoch : Nat) : Prop :=
  sessionEpoch = current.basis.epoch

/-- A committed grant records the only revision that could allow the first turn. -/
theorem grantPrecedesFirstTurn {row active : IssueRow} {read : Basis} {grant : Grant} {slot : Bool}
    (committed : grantAdmission row read slot = some (active, grant)) :
    mayTakeFirstTurn active (some grant) := by
  unfold grantAdmission at committed
  split at committed
  · rename_i accepted
    obtain ⟨_, _, label, _⟩ := accepted
    have same := Option.some.inj committed
    cases same
    exact ⟨_, rfl, rfl, label, rfl, Nat.le_refl _⟩
  · cases committed

theorem noFirstTurnWithoutGrant (row : IssueRow) : ¬ mayTakeFirstTurn row none := by
  rintro ⟨_, impossible, _⟩
  cases impossible

private def queued : IssueRow := ⟨.todo, true, ⟨4, 0⟩⟩
private def stopped : IssueRow := queued.edit .backlog true
private def resumed : IssueRow := stopped.edit .todo false

theorem staleAdmissionAndSessionRejected :
    grantAdmission resumed queued.basis true = none ∧
    ¬ sessionStillCurrent resumed queued.basis.epoch ∧
    ∃ active grant, grantAdmission resumed resumed.basis true = some (active, grant) ∧
      mayTakeFirstTurn active (some grant) := by
  refine ⟨rfl, ?_, _, _, rfl, grantPrecedesFirstTurn (row := resumed) (read := resumed.basis) (slot := true) rfl⟩
  exact (by decide : 0 ≠ 1)

/-- The durable work record binds each request to the report it answers and to
    the run epoch. It stores intent by key before an architect treats a report as handled. -/
structure RequestKey where
  runEpoch : Nat
  report : Nat
  deriving DecidableEq, Repr

structure WorkRequest where
  report : Nat
  worker : SessionId
  deriving DecidableEq, Repr

abbrev WorkRecord := Table RequestKey WorkRequest

def writeWork (current : IssueRow) (currentAuthority writerAuthority : Nat)
    (id : RequestKey) (request : WorkRequest) (work : WorkRecord) : Option WorkRecord :=
  if current.basis.epoch = id.runEpoch ∧ currentAuthority = writerAuthority ∧ id.report = request.report then
    match work id with
    | none => some (put work id (some request))
    | some prior => if request = prior then some work else none
  else none

/-- Old authority or a changed payload cannot generate another request from the
    same report after a crash. Re-reading then sending the same payload is safe. -/
theorem stableWorkRequestControls :
    let id : RequestKey := ⟨1, 9⟩
    let req : WorkRequest := ⟨9, 8⟩
    let work : WorkRecord := put (fun _ => none) id (some req)
    writeWork resumed 2 2 id req work = some work ∧
    writeWork resumed 2 2 id ⟨9, 7⟩ work = none ∧
    writeWork resumed 2 1 id req work = none ∧
    writeWork resumed 2 2 ⟨0, 9⟩ req work = none := ⟨rfl, rfl, rfl, rfl⟩

structure SlotQueue where
  capacity : Nat
  slots : List SessionId
  woken : List SessionId
  newIssues : List SessionId
  deriving DecidableEq, Repr

def SlotQueue.declareWait (q : SlotQueue) (session : SessionId) : SlotQueue :=
  { q with slots := q.slots.filter (· != session) }

def SlotQueue.wake (q : SlotQueue) (session : SessionId) : SlotQueue :=
  { q with woken := q.woken ++ [session] }

def SlotQueue.next (q : SlotQueue) : Option SessionId :=
  if q.slots.length < q.capacity then (q.woken ++ q.newIssues).head? else none

-- The queue is already in committed rank order within each class. A wait tests
-- the authoritative predicate before arming its deadline.
def readyWhenDeclared (answered : Bool) (now deadline : Nat) : Bool :=
  answered || decide (deadline ≤ now)

theorem slotAndEarlyAnswerControls :
    let q : SlotQueue := ⟨1, [0], [], [1]⟩
    q.next = none ∧ (q.declareWait 0).next = some 1 ∧
      ((q.declareWait 0).wake 0).next = some 0 ∧ readyWhenDeclared true 0 9 = true :=
  ⟨rfl, rfl, rfl, rfl⟩

end Engine.V3
