import Cores.AgentSession.Types

namespace AgentSession

def withWait (waits : List EvidenceWait) (incarnation : Incarnation)
    (f : EvidenceWait → EvidenceWait) : List EvidenceWait :=
  match waits with
  | [] => [f ⟨incarnation, 0, 0, false⟩]
  | w :: ws => if w.incarnation = incarnation then f w :: ws else w :: withWait ws incarnation f

def withoutWait (waits : List EvidenceWait) (incarnation : Incarnation) : List EvidenceWait :=
  waits.filter fun w => decide (w.incarnation ≠ incarnation)

def placedOn (calls : List Call) (id : String) (p : Placement) : Bool :=
  match calls.find? (fun c => c.id == id) with
  | some c => c.placement == p
  | none => false

def endFirstWait (waits : List EvidenceWait) (incarnation : Incarnation) (cutoff : Int64)
    (scope : EvidenceScope) : List EvidenceWait :=
  match waits with
  | [] => []
  | w :: ws =>
    if w.incarnation = incarnation && w.lastStarted ≤ cutoff then
      if w.lost && scope != .sessionCgroup then { w with covered := cutoff } :: ws else ws
    else w :: endFirstWait ws incarnation cutoff scope
end AgentSession
