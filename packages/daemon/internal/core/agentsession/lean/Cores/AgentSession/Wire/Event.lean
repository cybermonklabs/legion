import Cores.AgentSession.Wire.Fields

namespace AgentSession

open Codec

instance : Wire Event where
  put x rest := match x with
    | .opened p => tag 0 <| Wire.put p rest
    | .input q w => tag 1 <| Wire.put q <| Wire.put w rest
    | .turnStarted q t => tag 2 <| Wire.put q <| Wire.put t rest
    | .reply q t k r c f u => tag 3 <| Wire.put q <| Wire.put t <| Wire.put k <| Wire.put r <|
        Wire.put c <| Wire.put f <| Wire.put u rest
    | .toolPlanned q c e => tag 4 <| Wire.put q <| Wire.put c <| Wire.put e rest
    | .toolStarted q c i => tag 5 <| Wire.put q <| Wire.put c <| Wire.put i rest
    | .toolResult q c st => tag 6 <| Wire.put q <| Wire.put c <| Wire.put st rest
    | .cancelRequested q => tag 7 <| Wire.put q rest
    | .cancelApplied q t c => tag 8 <| Wire.put q <| Wire.put t <| Wire.put c rest
    | .turnEnded q t c => tag 9 <| Wire.put q <| Wire.put t <| Wire.put c rest
    | .checkpoint q c => tag 10 <| Wire.put q <| Wire.put c rest
    | .leaseLost => tag 13 rest
    | .recovered l x m => tag 14 <| Wire.put l <| Wire.put x <| Wire.put m rest
    | .contextFull m => tag 15 <| Wire.put m rest
    | .compactFailed r s i => tag 16 <| Wire.put r <| Wire.put s <| Wire.put i rest
    | .limitReached t => tag 18 <| Wire.put t rest
    | .stopRequested q o => tag 19 <| Wire.put q <| Wire.put o rest
    | .childrenStopping q r c => tag 20 <| Wire.put q <| Wire.put r <| Wire.put c rest
    | .childStopped q c r => tag 21 <| Wire.put q <| Wire.put c <| Wire.put r rest
    | .stopComplete q r => tag 22 <| Wire.put q <| Wire.put r rest
    | .holdSet q o => tag 23 <| Wire.put q <| Wire.put o rest
    | .holdReleased q o => tag 24 <| Wire.put q <| Wire.put o rest
    | .processesEnded q i g c sc => tag 25 <| Wire.put q <| Wire.put i <| Wire.put g <|
        Wire.put c <| Wire.put sc rest
    | .processesLost q i => tag 26 <| Wire.put q <| Wire.put i rest
    | .callsFenced q i => tag 27 <| Wire.put q <| Wire.put i rest
    | .evidenceAsked q r u => tag 28 <| Wire.put q <| Wire.put r <| Wire.put u rest
    | .completeRefused r => tag 29 <| Wire.put r rest
    | .retryStops => tag 30 rest
    | .launchReserved q i => tag 31 <| Wire.put q <| Wire.put i rest
  get bs := match Wire.get (α := Int64) bs with
    | some (i, bs) =>
      if i = 0 then do
        let (p, bs) ← Wire.get bs
        pure (.opened p, bs)
      else if i = 1 then do
        let (q, bs) ← Wire.get bs
        let (w, bs) ← Wire.get bs
        pure (.input q w, bs)
      else if i = 2 then do
        let (q, bs) ← Wire.get bs
        let (t, bs) ← Wire.get bs
        pure (.turnStarted q t, bs)
      else if i = 3 then do
        let (q, bs) ← Wire.get bs
        let (t, bs) ← Wire.get bs
        let (k, bs) ← Wire.get bs
        let (r, bs) ← Wire.get bs
        let (c, bs) ← Wire.get bs
        let (f, bs) ← Wire.get bs
        let (u, bs) ← Wire.get bs
        pure (.reply q t k r c f u, bs)
      else if i = 4 then do
        let (q, bs) ← Wire.get bs
        let (c, bs) ← Wire.get bs
        let (e, bs) ← Wire.get bs
        pure (.toolPlanned q c e, bs)
      else if i = 5 then do
        let (q, bs) ← Wire.get bs
        let (c, bs) ← Wire.get bs
        let (n, bs) ← Wire.get bs
        pure (.toolStarted q c n, bs)
      else if i = 6 then do
        let (q, bs) ← Wire.get bs
        let (c, bs) ← Wire.get bs
        let (st, bs) ← Wire.get bs
        pure (.toolResult q c st, bs)
      else if i = 7 then do
        let (q, bs) ← Wire.get bs
        pure (.cancelRequested q, bs)
      else if i = 8 then do
        let (q, bs) ← Wire.get bs
        let (t, bs) ← Wire.get bs
        let (c, bs) ← Wire.get bs
        pure (.cancelApplied q t c, bs)
      else if i = 9 then do
        let (q, bs) ← Wire.get bs
        let (t, bs) ← Wire.get bs
        let (c, bs) ← Wire.get bs
        pure (.turnEnded q t c, bs)
      else if i = 10 then do
        let (q, bs) ← Wire.get bs
        let (c, bs) ← Wire.get bs
        pure (.checkpoint q c, bs)
      else if i = 13 then pure (.leaseLost, bs)
      else if i = 14 then do
        let (l, bs) ← Wire.get bs
        let (x, bs) ← Wire.get bs
        let (m, bs) ← Wire.get bs
        pure (.recovered l x m, bs)
      else if i = 15 then do
        let (m, bs) ← Wire.get bs
        pure (.contextFull m, bs)
      else if i = 16 then do
        let (r, bs) ← Wire.get bs
        let (s, bs) ← Wire.get bs
        let (interrupted, bs) ← Wire.get bs
        pure (.compactFailed r s interrupted, bs)
      else if i = 18 then do
        let (t, bs) ← Wire.get bs
        pure (.limitReached t, bs)
      else if i = 19 then do
        let (q, bs) ← Wire.get bs
        let (o, bs) ← Wire.get bs
        pure (.stopRequested q o, bs)
      else if i = 20 then do
        let (q, bs) ← Wire.get bs
        let (r, bs) ← Wire.get bs
        let (c, bs) ← Wire.get bs
        pure (.childrenStopping q r c, bs)
      else if i = 21 then do
        let (q, bs) ← Wire.get bs
        let (c, bs) ← Wire.get bs
        let (r, bs) ← Wire.get bs
        pure (.childStopped q c r, bs)
      else if i = 22 then do
        let (q, bs) ← Wire.get bs
        let (r, bs) ← Wire.get bs
        pure (.stopComplete q r, bs)
      else if i = 23 then do
        let (q, bs) ← Wire.get bs
        let (o, bs) ← Wire.get bs
        pure (.holdSet q o, bs)
      else if i = 24 then do
        let (q, bs) ← Wire.get bs
        let (o, bs) ← Wire.get bs
        pure (.holdReleased q o, bs)
      else if i = 25 then do
        let (q, bs) ← Wire.get bs
        let (n, bs) ← Wire.get bs
        let (g, bs) ← Wire.get bs
        let (c, bs) ← Wire.get bs
        let (sc, bs) ← Wire.get bs
        pure (.processesEnded q n g c sc, bs)
      else if i = 26 then do
        let (q, bs) ← Wire.get bs
        let (n, bs) ← Wire.get bs
        pure (.processesLost q n, bs)
      else if i = 27 then do
        let (q, bs) ← Wire.get bs
        let (n, bs) ← Wire.get bs
        pure (.callsFenced q n, bs)
      else if i = 28 then do
        let (q, bs) ← Wire.get bs
        let (r, bs) ← Wire.get bs
        let (u, bs) ← Wire.get bs
        pure (.evidenceAsked q r u, bs)
      else if i = 29 then do
        let (r, bs) ← Wire.get bs
        pure (.completeRefused r, bs)
      else if i = 30 then pure (.retryStops, bs)
      else if i = 31 then do
        let (q, bs) ← Wire.get bs
        let (n, bs) ← Wire.get bs
        pure (.launchReserved q n, bs)
      else none
    | none => none
  get_put x rest := by cases x <;> simp [tag, bind, Option.bind]
instance : Mark Event where
  mark p
    | .opened a => .opened (Mark.mark (p + 1) a)
    | .input q w => .input (Mark.mark (p + 1) q) (Mark.mark (p + 2) w)
    | .turnStarted q t => .turnStarted (Mark.mark (p + 1) q) (Mark.mark (p + 2) t)
    | .reply q t k r c f u => .reply (Mark.mark (p + 1) q) (Mark.mark (p + 2) t) (Mark.mark (p + 3) k)
        (Mark.mark (p + 4) r) (Mark.mark (p + 5) c) (Mark.mark (p + 6) f) (Mark.mark (p + 7) u)
    | .toolPlanned q c e =>
      .toolPlanned (Mark.mark (p + 1) q) (Mark.mark (p + 2) c) (Mark.mark (p + 3) e)
    | .toolStarted q c i =>
      .toolStarted (Mark.mark (p + 1) q) (Mark.mark (p + 2) c) (Mark.mark (p + 3) i)
    | .toolResult q c st => .toolResult (Mark.mark (p + 1) q) (Mark.mark (p + 2) c) (Mark.mark (p + 3) st)
    | .cancelRequested q => .cancelRequested (Mark.mark (p + 1) q)
    | .cancelApplied q t c =>
      .cancelApplied (Mark.mark (p + 1) q) (Mark.mark (p + 2) t) (Mark.mark (p + 3) c)
    | .turnEnded q t c => .turnEnded (Mark.mark (p + 1) q) (Mark.mark (p + 2) t) (Mark.mark (p + 3) c)
    | .checkpoint q c => .checkpoint (Mark.mark (p + 1) q) (Mark.mark (p + 2) c)
    | .leaseLost => .leaseLost
    | .recovered l x m => .recovered (Mark.mark (p + 1) l) (Mark.mark (p + 2) x) (Mark.mark (p + 3) m)
    | .contextFull m => .contextFull (Mark.mark (p + 1) m)
    | .compactFailed r s i => .compactFailed (Mark.mark (p + 1) r) (Mark.mark (p + 2) s) (Mark.mark (p + 3) i)
    | .limitReached t => .limitReached (Mark.mark (p + 1) t)
    | .stopRequested q o => .stopRequested (Mark.mark (p + 1) q) (Mark.mark (p + 2) o)
    | .childrenStopping q r c =>
      .childrenStopping (Mark.mark (p + 1) q) (Mark.mark (p + 2) r) (Mark.mark (p + 3) c)
    | .childStopped q c r =>
      .childStopped (Mark.mark (p + 1) q) (Mark.mark (p + 2) c) (Mark.mark (p + 3) r)
    | .stopComplete q r => .stopComplete (Mark.mark (p + 1) q) (Mark.mark (p + 2) r)
    | .holdSet q o => .holdSet (Mark.mark (p + 1) q) (Mark.mark (p + 2) o)
    | .holdReleased q o => .holdReleased (Mark.mark (p + 1) q) (Mark.mark (p + 2) o)
    | .processesEnded q i g c sc => .processesEnded (Mark.mark (p + 1) q) (Mark.mark (p + 2) i)
        (Mark.mark (p + 3) g) (Mark.mark (p + 4) c) (Mark.mark (p + 5) sc)
    | .processesLost q i => .processesLost (Mark.mark (p + 1) q) (Mark.mark (p + 2) i)
    | .callsFenced q i => .callsFenced (Mark.mark (p + 1) q) (Mark.mark (p + 2) i)
    | .evidenceAsked q r u =>
      .evidenceAsked (Mark.mark (p + 1) q) (Mark.mark (p + 2) r) (Mark.mark (p + 3) u)
    | .completeRefused r => .completeRefused (Mark.mark (p + 1) r)
    | .retryStops => .retryStops
    | .launchReserved q i => .launchReserved (Mark.mark (p + 1) q) (Mark.mark (p + 2) i)
end AgentSession
