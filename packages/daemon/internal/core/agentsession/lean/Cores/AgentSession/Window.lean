import Cores.AgentSession.Stop

namespace AgentSession

def checkpoint (s : State) (coversTo : Int64) : State :=
  let floor := if s.floor < coversTo then coversTo else s.floor
  { s with
    compacting := false, method := "", coversTo := 0, floor := floor,
    calls := s.calls.filter fun c => c.status != .done || floor < c.closed }


def splits (c : Call) (b : Int64) : Bool :=
  decide (c.opened ≤ b) && (c.status != .done || decide (b < c.closed))

def validBoundary (calls : List Call) (b : Int64) : Bool :=
  calls.all fun c => !splits c b

def lowerPass (calls : List Call) (b : Int64) : Int64 :=
  calls.foldl (fun b c => if splits c b then c.opened - 1 else b) b

def lower (calls : List Call) : Nat → Int64 → Int64
  | 0, b => b
  | n + 1, b =>
    let next := lowerPass calls b
    if next == b then b else lower calls n next

def olderInput (oldest q : Int64) : Int64 :=
  if oldest == 0 || q < oldest then q else oldest

def unanswered (s : State) : Int64 :=
  if s.calling then
    let first := if s.step ≤ 1 then s.started.foldl olderInput 0 else 0
    s.joined.foldl olderInput first
  else 0

def readTo (s : State) : Int64 :=
  if s.shown < s.seq then s.shown else s.seq

def boundary (s : State) : Int64 :=
  let openInput := unanswered s
  let read := readTo s
  lower s.calls (s.calls.length + 1)
    (if 0 < openInput && openInput - 1 < read then openInput - 1 else read)

def contextFull (s : State) (method : String) : State × List Effect :=
  if s.compacting then (s, [])
  else if blocked s then (s, [.compactSkipped "stopping"])
  else
    let bound := boundary s
    if s.floor < bound && bound ≤ s.seq && bound ≤ s.shown && validBoundary s.calls bound then
      ({ s with compacting := true, method := method, coversTo := bound }, [.compact method bound])
    else (s, [.compactSkipped "nothing_to_compact"])

def keepCompact (s : State) : Bool :=
  let openInput := unanswered s
  s.compacting && decide (s.floor < s.coversTo) && decide (s.coversTo ≤ s.seq) &&
    decide (s.coversTo ≤ s.shown) && (openInput == 0 || decide (s.coversTo < openInput)) &&
    validBoundary s.calls s.coversTo

end AgentSession
