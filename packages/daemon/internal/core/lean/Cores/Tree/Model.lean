import Cores.Tree.State

/-!
# The issue tree's state machine: Dispatch's writes, the repair, and the engine's start and stop set

LEGION's design of 2026-12-15 (dispatch://INFRA-3570/artifact/design-2026-12-15-md, rows 8, 16, 31
and 35, and its answers to INFRA-6532 on Envoy). Dispatch keeps rule 1 (`Rule1`) over the closed
issues of listed projects; the engine reads rule 2 (`Runnable`).

- `apply` is Dispatch's write of one event; `none` is a refusal, and `step` leaves the state as it
  was on one. A close of an issue of a listed project with an open issue below it is refused. A
  reopen (closed to any other status) restarts the reopened issue with a plan of no tasks, walks
  every issue above it, of any project, and sets each closed one of a listed project to
  `inProgress` with no tasks in the same write (`reopen`); a closed issue of an unlisted project
  stays closed (LEGION, 19:23Z and 20:06Z). A create of an open issue, or a move of an issue at or
  below which one is open, under a closed issue at or above which a closed issue of a listed
  project is (itself, if listed), is refused, and a create reopens nothing (LEGION, 20:06Z); so is
  a move that would put an issue at or below itself, a link to an issue that does not exist, and a
  create of an id an existing link already names (Dispatch's ids are fresh, so this never fires
  there; it keeps theorem 1 free of an invariant on links). Every other write is accepted: a hold
  of a parent or the removal of its label among them, whatever lies below it.
- `repair` runs at Dispatch's start: each closed issue of a listed project with an open issue below
  it is reopened by the same `reopen` as a child's reopen; no link changes and no other issue
  moves. `start` lists projects and runs it.
- `engine` is the engine's own step: from the event, the rows its write changed (`touched`) and the
  set it held before, it walks up from each issue at or below a changed row to check rule 2
  (`engineCheck`), and keeps every other issue's place. `Runnable` appears only in the theorems.
- `Agent` and `Slot` are the engine's desired state: one agent for each open step of a runnable
  issue, and one admission slot for each runnable issue with an open step.

What this abstracts: a plan is the count of its open steps (`Issue.steps`), with no step kinds,
roles or phases; a reopened issue restarts with a plan of no tasks (design row 8), so `reopen`
sets the count to zero; `plan` stands for any change of a plan's open steps. No write moves an
issue to another project. Writers' rights (design row 14), the obligation on a parent that waits
for a child (row 16), the save and freeze of a stopped issue (row 30) and the capacity bound are
not modelled.

Assumptions (not theorems): the repair runs at every Dispatch start while the parent rule's
setting is on, and that setting is switched on only after every project runs the new engine, so no
old engine reads a state the repair or a reopen writes. The listed projects change only at a
Dispatch start (`start`), which runs the repair. The projects the deployment runs (`runs`, the
daemon's `projects` in `legion.yaml`, read once at boot) change only at a daemon start, where the
engine builds its set again from rule 2 (`runnableSet`, `engine_from_scratch`); no event changes
them (`runs_step`).
-/

namespace Tree

inductive Event where
  | setStatus (i : Id) (st : Status)
  | setLabel (i : Id) (b : Bool)
  | create (i : Id) (x : Issue)
  | move (i : Id) (p : Option Id)
  | plan (i : Id) (k : Nat)
  deriving DecidableEq, Repr

/-- The issue an event names. -/
def Event.target : Event → Id
  | .setStatus i _ | .setLabel i _ | .create i _ | .move i _ | .plan i _ => i

/-- Rewrites every entry, keeping each id where it is. -/
def modify (s : State) (f : Id → Issue → Issue) : State :=
  { s with issues := s.issues.map fun e => (e.1, f e.1 e.2) }

/-- Adds a new issue. -/
def insert (s : State) (i : Id) (x : Issue) : State := { s with issues := (i, x) :: s.issues }

/-- `g` on the entry of `i`, every other entry as it was. -/
def at_ (i : Id) (g : Issue → Issue) : Id → Issue → Issue := fun j y => if j = i then g y else y

/-- What a reopen writes on each closed issue of a listed project above the reopened one: the
workflow's `inProgress`, restarting with a plan of no tasks. -/
def reopen (x : Issue) : Issue := { x with status := .inProgress, steps := 0 }

/-- The write of a reopen of closed `i` to `st`: `i` takes `st` with a plan of no tasks, and each
closed issue of a listed project above it, through issues of any project, takes `reopen`. -/
def reopenWrite (s : State) (i : Id) (st : Status) : Id → Issue → Issue := fun j y =>
  if j = i then { y with status := st, steps := 0 }
  else if Anc s i j ∧ RuleClosed s j then reopen y else y

def apply (s : State) : Event → Option State
  | .setStatus i st =>
    if (get s i).isNone then none
    else if st = .done ∧ Listed s i ∧ HasOpenDesc s i then none
    else if Closed s i ∧ st ≠ .done then some (modify s (reopenWrite s i st))
    else some (modify s (at_ i ({ · with status := st })))
  | .setLabel i b =>
    if (get s i).isNone then none else some (modify s (at_ i ({ · with label := b })))
  | .plan i k =>
    if (get s i).isNone then none else some (modify s (at_ i ({ · with steps := k })))
  | .create i x =>
    if (get s i).isSome ∨ Named s i then none
    else match x.parent with
      | none => some (insert s i x)
      | some p =>
        if (get s p).isNone ∨ (x.status ≠ .done ∧ Closed s p ∧ ClosedAtOrAbove s p) then none
        else some (insert s i x)
  | .move i p =>
    if (get s i).isNone then none
    else match p with
      | none => some (modify s (at_ i ({ · with parent := none })))
      | some q =>
        if (get s q).isNone ∨ q = i ∨ Anc s q i ∨
            (OpenAtOrBelow s i ∧ Closed s q ∧ ClosedAtOrAbove s q) then none
        else some (modify s (at_ i ({ · with parent := some q })))

def step (s : State) (e : Event) : State := (apply s e).getD s

def run (s : State) (es : List Event) : State := es.foldl step s

/-- What the repair writes on issue `j`: `reopen` when it is a closed issue of a listed project
with an open issue below it. -/
def repairWrite (s : State) : Id → Issue → Issue :=
  fun j y => if RuleClosed s j ∧ HasOpenDesc s j then reopen y else y

/-- The start-up repair: each closed issue of a listed project with an open issue below it takes
`reopen`. -/
def repair (s : State) : State := modify s (repairWrite s)

/-- A Dispatch start with the projects `L` listed: the listing, then the repair. -/
def start (s : State) (L : List Nat) : State := repair { s with listed := L }

/-! ## The engine -/

/-- The rows Dispatch's write of `e` changes: the issue it names, and for a reopen each closed
issue of a listed project above it. -/
def touched (s : State) : Event → List Id
  | .setStatus i st =>
    if Closed s i ∧ st ≠ .done then
      i :: (keys s).filter fun j => decide (Anc s i j ∧ RuleClosed s j)
    else [i]
  | .setLabel i _ | .plan i _ | .create i _ | .move i _ => [i]

/-- The rows the repair changes. -/
def repairRows (s : State) : List Id :=
  (keys s).filter fun j => decide (RuleClosed s j ∧ HasOpenDesc s j)

/-- Whether issue `a` stops what is at and below it: held, or without the label in a project the
deployment runs. -/
def blocksB (s : State) (a : Id) : Bool :=
  match get s a with
  | some x => x.status.held || (s.runs.contains x.project && !x.label)
  | none => false

def workingB (s : State) (d : Id) : Bool :=
  match get s d with
  | some x => x.status.working && s.runs.contains x.project
  | none => false

/-- The engine's check of rule 2 at `d`: `d` is in the workflow and of a project the deployment
runs, and neither `d` nor any issue on the walk from `d` to its root stops it. -/
def engineCheck (s : State) (d : Id) : Bool :=
  workingB s d && !blocksB s d && (up s (fuel s) d).all fun a => !blocksB s a

/-- Whether `d` is one of `rows` or below one, by the walk up from `d`. -/
def below (s : State) (rows : List Id) (d : Id) : Bool :=
  rows.any fun c => c == d || (up s (fuel s) d).contains c

/-- The engine's step over its start and stop set `E`: each issue at or below a changed row of the
new state `s'` is checked again, and every other issue keeps its place in `E`. -/
def engineStep (s' : State) (rows : List Id) (E : Id → Bool) (d : Id) : Bool :=
  if below s' rows d then engineCheck s' d else E d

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
