import Cores.AgentSession.Calls

namespace AgentSession

def blocked (s : State) : Bool :=
  !s.stops.isEmpty || !s.held.isEmpty

def newest (s : State) : Int64 :=
  s.stops.foldl (fun n r => if n < r.seq then r.seq else n) 0

def quiet (s : State) : Bool :=
  s.phase == .idle && !anyOpen s.calls && !s.compacting && s.awaiting.isEmpty &&
    s.stops.all (·.asked)

def holdUnion (held origins : List String) : List String :=
  origins.foldl (fun acc origin => if acc.contains origin then acc else acc ++ [origin]) held

def markAsked (stops : List Stop) (request : Int64) : List Stop :=
  stops.map fun r => if r.seq == request then { r with asked := true } else r

def addChildren (awaiting children : List ChildAsk) : List ChildAsk :=
  children.foldl (fun acc child => if acc.any (fun a => decide (a = child)) then acc
    else acc ++ [child]) awaiting

def removeChild (awaiting : List ChildAsk) (child : String) (request : Int64) : List ChildAsk :=
  awaiting.filter fun a => !(a.child == child && a.request == request)

def settleStop (r : Stop) (waiting : List Int64) : Stop × List Int64 :=
  if r.completing then (r, waiting)
  else
    let parts := (r.settled ++ waiting).partition fun q => decide (q < r.seq)
    ({ r with completing := true, settled := parts.1 }, parts.2)

def settleStops : List Stop → List Int64 → List Stop × List Int64 × List Effect
  | [], waiting => ([], waiting, [])
  | r :: rs, waiting =>
    let current := settleStop r waiting
    let tail := settleStops rs current.2
    (current.1 :: tail.1, tail.2.1,
      (if r.completing then [] else [.completeStop r.seq current.1.settled]) ++ tail.2.2)

def repeatStops : List Stop → List Stop × List Int64 × List Effect
  | [] => ([], [], [])
  | r :: rs =>
    let tail := repeatStops rs
    if r.completing then
      let parts := r.settled.partition fun q => decide (q < r.seq)
      ({ r with settled := parts.1 } :: tail.1, parts.2 ++ tail.2.1,
        .completeStop r.seq parts.1 :: tail.2.2)
    else (r :: tail.1, tail.2.1, tail.2.2)

def tryComplete (s : State) : State × List Effect :=
  if s.stops.isEmpty || !quiet s then (s, [])
  else if !s.awaitingEvidence.isEmpty then
    let latest := newest s
    if s.evidenceRound < latest && s.asking < latest then
      ({ s with asking := latest },
        [.endProcesses latest (s.awaitingEvidence.map (·.incarnation))])
    else (s, [])
  else
    let settled := settleStops s.stops s.waiting
    ({ s with stops := settled.1, waiting := settled.2.1 }, settled.2.2)
end AgentSession
