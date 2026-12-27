import Cores.AgentSession.Wire.Fields

namespace AgentSession

open Codec

instance : Wire Effect where
  put x rest := match x with
    | .startTurn t i => tag 0 <| Wire.put t <| Wire.put i rest
    | .callModel t k => tag 1 <| Wire.put t <| Wire.put k rest
    | .planTool c p => tag 2 <| Wire.put c <| Wire.put p rest
    | .runTool c => tag 3 <| Wire.put c rest
    | .killTool c => tag 4 <| Wire.put c rest
    | .applyCancel t k c => tag 5 <| Wire.put t <| Wire.put k <| Wire.put c rest
    | .markMayHaveRun c => tag 6 <| Wire.put c rest
    | .attach c => tag 7 <| Wire.put c rest
    | .endTurn c i b => tag 8 <| Wire.put c <| Wire.put i <| Wire.put b rest
    | .compact m b => tag 9 <| Wire.put m <| Wire.put b rest
    | .compactSkipped r => tag 12 <| Wire.put r rest
    | .endProcesses r i => tag 13 <| Wire.put r <| Wire.put i rest
    | .completeStop r s => tag 14 <| Wire.put r <| Wire.put s rest
  get bs := match Wire.get (α := Int64) bs with
    | some (i, bs) =>
      if i = 0 then do
        let (t, bs) ← Wire.get bs
        let (i, bs) ← Wire.get bs
        pure (.startTurn t i, bs)
      else if i = 1 then do
        let (t, bs) ← Wire.get bs
        let (k, bs) ← Wire.get bs
        pure (.callModel t k, bs)
      else if i = 2 then do
        let (c, bs) ← Wire.get bs
        let (p, bs) ← Wire.get bs
        pure (.planTool c p, bs)
      else if i = 3 then do
        let (c, bs) ← Wire.get bs
        pure (.runTool c, bs)
      else if i = 4 then do
        let (c, bs) ← Wire.get bs
        pure (.killTool c, bs)
      else if i = 5 then do
        let (t, bs) ← Wire.get bs
        let (k, bs) ← Wire.get bs
        let (c, bs) ← Wire.get bs
        pure (.applyCancel t k c, bs)
      else if i = 6 then do
        let (c, bs) ← Wire.get bs
        pure (.markMayHaveRun c, bs)
      else if i = 7 then do
        let (c, bs) ← Wire.get bs
        pure (.attach c, bs)
      else if i = 8 then do
        let (c, bs) ← Wire.get bs
        let (i, bs) ← Wire.get bs
        let (b, bs) ← Wire.get bs
        pure (.endTurn c i b, bs)
      else if i = 9 then do
        let (m, bs) ← Wire.get bs
        let (b, bs) ← Wire.get bs
        pure (.compact m b, bs)
      else if i = 12 then do
        let (r, bs) ← Wire.get bs
        pure (.compactSkipped r, bs)
      else if i = 13 then do
        let (r, bs) ← Wire.get bs
        let (n, bs) ← Wire.get bs
        pure (.endProcesses r n, bs)
      else if i = 14 then do
        let (r, bs) ← Wire.get bs
        let (s, bs) ← Wire.get bs
        pure (.completeStop r s, bs)
      else none
    | none => none
  get_put x rest := by cases x <;> simp [tag, bind, Option.bind]
instance : Mark Effect where
  mark p
    | .startTurn t i => .startTurn (Mark.mark (p + 1) t) (Mark.mark (p + 2) i)
    | .callModel t k => .callModel (Mark.mark (p + 1) t) (Mark.mark (p + 2) k)
    | .planTool c pl => .planTool (Mark.mark (p + 1) c) (Mark.mark (p + 2) pl)
    | .runTool c => .runTool (Mark.mark (p + 1) c)
    | .killTool c => .killTool (Mark.mark (p + 1) c)
    | .applyCancel t k c => .applyCancel (Mark.mark (p + 1) t) (Mark.mark (p + 2) k) (Mark.mark (p + 3) c)
    | .markMayHaveRun c => .markMayHaveRun (Mark.mark (p + 1) c)
    | .attach c => .attach (Mark.mark (p + 1) c)
    | .endTurn c i b => .endTurn (Mark.mark (p + 1) c) (Mark.mark (p + 2) i) (Mark.mark (p + 3) b)
    | .compact m b => .compact (Mark.mark (p + 1) m) (Mark.mark (p + 2) b)
    | .compactSkipped r => .compactSkipped (Mark.mark (p + 1) r)
    | .endProcesses r i => .endProcesses (Mark.mark (p + 1) r) (Mark.mark (p + 2) i)
    | .completeStop r s => .completeStop (Mark.mark (p + 1) r) (Mark.mark (p + 2) s)
end AgentSession
