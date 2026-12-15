import Cores.Tree.State

/-!
# The issue tree's state machine: Dispatch's writes, the repair, and the engine's start and stop set

LEGION's design of 2026-12-15 (dispatch://INFRA-3570/artifact/design-2026-12-15-md, rows 8, 16, 31
and 35, and its answers to INFRA-6532 on Envoy). Dispatch keeps rule 1 (`Rule1`); the engine reads
rule 2 (`Runnable`).

- `apply` is Dispatch's write of one event; `none` is a refusal, and `step` leaves the state as it
  was on one. A close of an issue with an open issue below it is refused. A reopen (closed to any
  other status) sets each closed ancestor to `inProgress` in the same write (`reopen`). A create or
  move of an open issue under a closed one is refused, and so is a move that would put an issue
  below itself or a link to an issue that does not exist. Every other write is accepted: a hold of
  a parent or the removal of its label among them, whatever lies below it.
- `repair` runs at Dispatch's start: each closed issue with an open issue below it is reopened by
  the same `reopen` as a child's reopen; no link changes and no other issue moves.
- `engine` is the engine's own step: from the event, the rows its write changed (`touched`) and the
  set it held before, it recomputes rule 2 at and below each changed row, and keeps the rest.
- `Agent` and `Slot` are the engine's desired state: one agent for each open step of a runnable
  issue, and one admission slot for each runnable issue with an open step.

What this abstracts: a plan is the count of its open steps (`Issue.steps`), with no step kinds,
roles or phases; a reopened issue restarts with a plan of no tasks (design row 8), so `reopen`
sets the count to zero; `plan` stands for any change of a plan's open steps. Writers' rights
(design row 14), the obligation on a parent that waits for a child (row 16), the save and freeze
of a stopped issue (row 30) and the capacity bound are not modelled.

Assumption (not a theorem): the repair runs at every Dispatch start while the parent rule's setting
is on, and that setting is switched on only after every project runs the new engine, so no old
engine reads a state the repair or a reopen writes.
-/

namespace Tree

inductive Event where
  | setStatus (i : Id) (st : Status)
  | setLabel (i : Id) (b : Bool)
  | create (i : Id) (x : Issue)
  | move (i : Id) (p : Option Id)
  | plan (i : Id) (k : Nat)
  deriving DecidableEq, Repr

/-- Rewrites every entry, keeping each id where it is. -/
def modify (s : State) (f : Id → Issue → Issue) : State := s.map fun e => (e.1, f e.1 e.2)

/-- `g` on the entry of `i`, every other entry as it was. -/
def at_ (i : Id) (g : Issue → Issue) : Id → Issue → Issue := fun j y => if j = i then g y else y

/-- What a reopen writes on each closed issue above the reopened one: the workflow's `inProgress`,
restarting with a plan of no tasks. -/
def reopen (x : Issue) : Issue := { x with status := .inProgress, steps := 0 }

/-- The write of a reopen of closed `i` to `st`: `i` takes `st`, each closed ancestor `reopen`. -/
def reopenWrite (s : State) (i : Id) (st : Status) : Id → Issue → Issue := fun j y =>
  if j = i then { y with status := st } else if Anc s i j ∧ Closed s j then reopen y else y

def apply (s : State) : Event → Option State
  | .setStatus i st =>
    if (get s i).isNone then none
    else if st = .done ∧ HasOpenDesc s i then none
    else if Closed s i ∧ st ≠ .done then some (modify s (reopenWrite s i st))
    else some (modify s (at_ i ({ · with status := st })))
  | .setLabel i b =>
    if (get s i).isNone then none else some (modify s (at_ i ({ · with label := b })))
  | .plan i k =>
    if (get s i).isNone then none else some (modify s (at_ i ({ · with steps := k })))
  | .create i x =>
    if (get s i).isSome then none
    else match x.parent with
      | none => some ((i, x) :: s)
      | some p =>
        if (get s p).isNone ∨ (x.status ≠ .done ∧ Closed s p) then none else some ((i, x) :: s)
  | .move i p =>
    if (get s i).isNone then none
    else match p with
      | none => some (modify s (at_ i ({ · with parent := none })))
      | some q =>
        if (get s q).isNone ∨ q = i ∨ Anc s q i ∨ (Open s i ∧ Closed s q) then none
        else some (modify s (at_ i ({ · with parent := some q })))

def step (s : State) (e : Event) : State := (apply s e).getD s

def run (s : State) (es : List Event) : State := es.foldl step s

/-- The start-up repair: each closed issue with an open issue below it takes `reopen`. -/
def repair (s : State) : State :=
  modify s fun j y => if Closed s j ∧ HasOpenDesc s j then reopen y else y

/-! ## The engine -/

/-- The rows Dispatch's write of `e` changes: the issue it names, and for a reopen each closed
issue above it. -/
def touched (s : State) : Event → List Id
  | .setStatus i st =>
    if Closed s i ∧ st ≠ .done then i :: (keys s).filter fun j => decide (Anc s i j ∧ Closed s j)
    else [i]
  | .setLabel i _ | .plan i _ | .create i _ | .move i _ => [i]

/-- The rows the repair changes. -/
def repairRows (s : State) : List Id := (keys s).filter fun j => decide (Closed s j ∧ HasOpenDesc s j)

/-- The engine's step over its start and stop set `E`: rule 2 is read again at and below each
changed row of the new state `s'`, and every other issue keeps its place in `E`. -/
def engineStep (s' : State) (rows : List Id) (E : Id → Bool) (d : Id) : Bool :=
  if ∃ c, c ∈ rows ∧ AncOrSelf s' d c then decide (Runnable s' d) else E d

def engine (s : State) (e : Event) (E : Id → Bool) : Id → Bool :=
  engineStep (step s e) (touched s e) E

def engineRepair (s : State) (E : Id → Bool) : Id → Bool :=
  engineStep (repair s) (repairRows s) E

def engineRun : State → List Event → (Id → Bool) → (Id → Bool)
  | _, [], E => E
  | s, e :: es, E => engineRun (step s e) es (engine s e E)

/-- The set the engine starts from: rule 2 read over the whole state. -/
def runnableSet (s : State) : Id → Bool := fun d => decide (Runnable s d)

/-! ## The engine's desired agents and slots -/

/-- One agent for each open step `k` of a runnable issue. -/
def Agent (s : State) (i : Id) (k : Nat) : Prop := Runnable s i ∧ k < stepsOf s i

/-- One admission slot for each runnable issue with an open step. -/
def Slot (s : State) (i : Id) : Prop := Runnable s i ∧ 0 < stepsOf s i

instance (s : State) (i : Id) (k : Nat) : Decidable (Agent s i k) :=
  inferInstanceAs (Decidable (Runnable s i ∧ k < stepsOf s i))

instance (s : State) (i : Id) : Decidable (Slot s i) :=
  inferInstanceAs (Decidable (Runnable s i ∧ 0 < stepsOf s i))

end Tree
