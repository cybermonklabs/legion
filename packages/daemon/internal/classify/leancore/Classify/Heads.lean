import Classify.Settle

/-!
The head half of the fold: pushes, moves and arrivals (`decisions.go`, from `AdvancePullRequestHead`
to `boundedPushes`, and `pathFrom`, `CodeOnItsWay`, `ApprovalStands`). Each definition names the
Go function it is.
-/
namespace Classify

def pushKey (p : Push) : String × String := (p.before, p.sha)

/-- `moveIndex`, `none` for Go's -1. -/
def moveIndex (moves : List Move) (before sha : String) : Option Nat :=
  moves.findIdx? (fun m => m.before == before && m.sha == sha)

/-- `indexOf`, `none` for Go's -1. -/
def indexOf (pushes : List Push) (p : Push) : Option Nat := pushes.findIdx? (· == p)

/-- `LateLifecycle`. -/
def lateLifecycle (observed applied : Time) : Bool :=
  !isZeroTime observed && !isZeroTime applied && decide (observed < applied)

/-- `LatestClock`. -/
def latestClock (applied observed : Time) : Time := if observed > applied then observed else applied

/-- `MovesBy`. -/
def movesBy (pr : PR) (head : String) : Bool := head != "" && head != pr.headSHA

/-- `sameName`. -/
def sameName (a b : Named) : Bool := a.before == b.before && a.sha == b.sha && a.sender == b.sender && a.clock == b.clock

/-- `namedAlready`. -/
def namedAlready (names : Slice Named) (n : Named) : Bool := (items names).any (sameName · n)

/-- `inWindow`. -/
def inWindow (n : Named) (start : String) (since : Time) : Bool :=
  if isZeroTime n.clock || isZeroTime since then true
  else !decide (n.clock < since) && !(n.clock == since && n.sha == start)

/-- `inAGap`. -/
def inAGap (run : HeadRun) (n : Named) : Bool :=
  let rec go (since : Time) (prev : String) : List RunStep → Bool
    | [] => false
    | s :: rest =>
      if s.head == "" then go since prev rest
      else if s.before != "" && s.sender != "" && !lateLifecycle s.syncedAt n.clock && inWindow n prev since then true
      else go s.syncedAt s.head rest
  go run.since run.anchor.headSHA (items run.steps)

/-- `unspentPushes`: never nil. -/
def unspentPushes (pushes : Slice Push) (moves : Slice Move) (arrival : Bool) : Slice Push :=
  some ((items pushes).filter fun p =>
    !((p.before == "" && arrival) || (items moves).any (fun m => m.before == p.before && m.sha == p.sha)))

/-- `pushedMoves`. -/
def pushedMoves (moves : Slice Move) (push : Push) : Slice Move × Option Push :=
  let ms := items moves
  match moveIndex ms push.before push.sha with
  | none => (moves, none)
  | some i =>
    match ms[i]? with
    | none => (moves, none)
    | some m =>
      if !m.pushed then (some (ms.set i { m with pushed := true }), none)
      else
        let repeats := items m.repeats ++ [push]
        if repeats.length > maxRepeats then (some (ms.set i { m with repeats := some repeats.tail }), repeats.head?)
        else (some (ms.set i { m with repeats := some repeats }), none)

/-- `cappedCopies`. -/
def cappedCopies (pushes : Slice Push) (push : Push) : Slice Push × Option Push :=
  let ps := items pushes
  let idxs := (withIdx ps).filterMap (fun e => if pushKey e.2 == pushKey push then some e.1 else none)
  if idxs.length ≤ maxCopies then (pushes, none)
  else
    match idxs with
    | _ :: second :: _ => (some (ps.eraseIdx second), ps[second]?)
    | _ => (pushes, none)

/-- `withoutCopies`. -/
def withoutCopies (pushes gone : Slice Push) : Slice Push :=
  if (items gone).isEmpty then pushes
  else
    some ((items pushes).foldl (fun (acc : List Push × List Push) p =>
      match indexOf acc.1 p with
      | some k => (acc.1.eraseIdx k, acc.2)
      | none => (acc.1, acc.2 ++ [p])) (items gone, [])).2

/-- `withoutKeys`. -/
def withoutKeys (pushes : Slice Push) (gone : List (String × String)) : Slice Push :=
  if gone.isEmpty then pushes else some ((items pushes).filter (fun p => !gone.contains (pushKey p)))

/-- `newestOfEachMove`: never nil. -/
def newestOfEachMove (pushes : Slice Push) : Slice Push :=
  let rec go : List Push → List Push
    | [] => []
    | p :: rest => if rest.any (fun q => pushKey q == pushKey p) then go rest else p :: go rest
  some (go (items pushes))

/-- `oldestOfEachMove`: never nil. -/
def oldestOfEachMove (pushes : Slice Push) : Slice Push :=
  some ((items pushes).foldl (fun (acc : List (String × String) × List Push) p =>
    if acc.1.contains (pushKey p) then acc else (acc.1 ++ [pushKey p], acc.2 ++ [p])) ([], [])).2

/-- `newestOfKeys`. -/
def newestOfKeys (pushes : Slice Push) (keys : List (String × String)) : Slice Push :=
  if keys.isEmpty then none
  else grown ((items (newestOfEachMove pushes)).filter (fun p => keys.contains (pushKey p)))

/-- `newestOfEachName`: never nil. -/
def newestOfEachName (names : Slice Named) : Slice Named :=
  let ns := items names
  let key (n : Named) : String × String := (n.before, n.sha)
  let newest := (withIdx ns).foldl (fun (m : List ((String × String) × Nat)) e =>
    match m.lookup (key e.2) with
    | some j =>
      match ns[j]? with
      | some nj => if !decide (nj.clock > e.2.clock) then amapSet m (key e.2) e.1 else m
      | none => amapSet m (key e.2) e.1
    | none => amapSet m (key e.2) e.1) []
  some ((withIdx ns).filterMap fun e => if newest.lookup (key e.2) == some e.1 then some e.2 else none)

/-! ### `pathFrom`: passes over the pushes until one adds nothing; each pass that adds takes at
least one more push, so `pushes.length + 1` passes always reach the pass that adds nothing. -/

def pathPass (ps : List (Nat × Push)) (unplaced : Bool)
    (st : List String × List Nat × List Push × Bool) : List String × List Nat × List Push × Bool :=
  ps.foldl (fun st e =>
    let (reached, included, path, _) := st
    if !included.contains e.1 && ((unplaced && e.2.before == "") || reached.contains e.2.before) then
      (reached ++ [e.2.sha], included ++ [e.1], path ++ [e.2], true)
    else st) st

def pathLoop (ps : List (Nat × Push)) (unplaced : Bool) : Nat → List String → List Nat → List Push → List Push
  | 0, _, _, path => path
  | fuel + 1, reached, included, path =>
    let (reached', included', path', grew) := pathPass ps unplaced (reached, included, path, false)
    if grew then pathLoop ps unplaced fuel reached' included' path' else path'

/-- `pathFrom`: grown from nil. -/
def pathFrom (pushes : Slice Push) (head : String) (unplaced : Bool) : Slice Push :=
  let ps := items pushes
  grown (pathLoop (withIdx ps) unplaced (ps.length + 1) [head] [] [])

/-- `onPathFrom`. -/
def onPathFrom (pushes : Slice Push) (head : String) : List (String × String) :=
  (items (pathFrom pushes head false)).map pushKey

/-- `boundedPushes`. -/
def boundedPushes (pushes : Slice Push) (head : String) : Slice Push × List (String × String) :=
  let onPath := onPathFrom pushes head
  let ip := withIdx (items pushes)
  let newest := ip.foldl (fun (m : List ((String × String) × Nat)) e =>
    if !onPath.contains (pushKey e.2) then amapSet m (pushKey e.2) e.1 else m) []
  if newest.length ≤ maxWaitingPushes then (pushes, [])
  else
    let gone := ip.foldl (fun (gone : List (String × String)) e =>
      let k := pushKey e.2
      if (newest.lookup k).getD 0 == e.1 && !onPath.contains k && newest.length - gone.length > maxWaitingPushes then
        gone ++ [k]
      else gone) []
    (withoutKeys pushes gone, gone)

/-! ### `chainOf`: a breadth-first search back from `to`. Every head put on the frontier is new to
`reached`, and each is the `before` of a push, so at most `pushes.length + 1` frontier entries
are ever taken. -/

def chainScan (fromH : String) (cur : String × List Push) :
    List Push → List String → List (String × List Push) → Sum (List Push) (List String × List (String × List Push))
  | [], reached, frontier => .inr (reached, frontier)
  | p :: ps, reached, frontier =>
    if p.sha != cur.1 || p.before == "" || reached.contains p.before then chainScan fromH cur ps reached frontier
    else
      let via := p :: cur.2
      if p.before == fromH then .inl via
      else chainScan fromH cur ps (reached ++ [p.before]) (frontier ++ [(p.before, via)])

def chainLoop (pushes : List Push) (fromH : String) : Nat → List String → List (String × List Push) → Slice Push
  | 0, _, _ => none
  | _ + 1, _, [] => none
  | fuel + 1, reached, cur :: rest =>
    match chainScan fromH cur pushes reached rest with
    | .inl via => some via
    | .inr (reached', frontier) => chainLoop pushes fromH fuel reached' frontier

/-- `chainOf`: nil when no chain leads there. -/
def chainOf (pushes : Slice Push) (fromH to : String) : Slice Push :=
  if fromH == "" || fromH == to then none
  else chainLoop (items pushes) fromH ((items pushes).length + 2) [to] [(to, [])]

/-- `madeMoves`: never nil. -/
def madeMoves (moves : Slice Move) (previous head : String) (chain : Slice Push) (recorded : Slice Push) : Slice Move :=
  let ms := items moves
  let made := (items chain).foldl (fun (made : List Move) p =>
    if (moveIndex made p.before p.sha).isNone then made ++ [{ before := p.before, sha := p.sha, pushed := true }] else made) []
  let made := if previous != "" && previous != head && (moveIndex made previous head).isNone then
      made ++ [{ before := previous, sha := head, pushed := chain.isSome }]
    else made
  let made := made.map fun m =>
    match moveIndex ms m.before m.sha with
    | none => m
    | some e =>
      match ms[e]? with
      | none => m
      | some em =>
        if (items em.repeats).isEmpty then m
        else
          let reps := withoutCopies em.repeats chain
          if (items reps).isEmpty then m else { m with repeats := some (items reps) }
  let kept := ms.filter (fun m => (moveIndex made m.before m.sha).isNone) ++ made
  let kept := kept.drop (kept.length - maxMoves)
  let res := (items recorded).foldl (fun (acc : Slice Move × List Push) p =>
    match indexOf acc.2 p with
    | some k => (acc.1, acc.2.eraseIdx k)
    | none => if (moveIndex (items acc.1) p.before p.sha).isSome then ((pushedMoves acc.1 p).1, acc.2) else acc)
    (some kept, items chain)
  res.1

/-- `pushOf`. -/
def pushOf (pr : PR) (before head sender : String) : Option Push :=
  let by_ (p : Push) : Bool := p.before == before && p.sha == head && (p.sender == sender || p.sender == "")
  match (items pr.pushes).find? by_ with
  | some p => some p
  | none =>
    match moveIndex (items pr.moves) before head with
    | some i =>
      match (items pr.moves)[i]? with
      | some m => (items m.repeats).find? by_
      | none => none
    | none => none

/-- `provisional`: never nil. -/
def provisional (pr : PR) (seen : Slice Named) (own : Option Push) : Slice Push :=
  let all := items pr.pushes ++ (items pr.moves).flatMap (fun m => items m.repeats)
  let pick := all.foldl (fun (m : List ((String × String) × Push)) p => amapSet m (pushKey p) p) []
  let pick := (items (newestOfEachName seen)).foldl (fun m n =>
    match pushOf pr n.before n.sha n.sender with
    | some p => amapSet m (pushKey p) p
    | none => m) pick
  let pick := match own with
    | some p => amapSet pick (pushKey p) p
    | none => pick
  some ((items (newestOfEachMove (some all))).filterMap fun p => pick.lookup (pushKey p))

/-- `beforeChain`: never nil. -/
def beforeChain (pr : PR) (before head : String) : Slice Push :=
  let pushes := oldestOfEachMove pr.pushes
  if pr.headSHA == "" || (chainOf pushes pr.headSHA head).isSome then pushes
  else
    let with_ := items pushes ++ (items pr.moves).filterMap (fun m => (items m.repeats).head?)
    if with_.length == (items pushes).length then pushes
    else
      let first : Option (Slice Push) :=
        if before != pr.headSHA then
          match chainOf (some with_) pr.headSHA before with
          | none => none
          | some f => some (some f)
        else some none
      match first with
      | none => pushes
      | some first =>
        match chainOf (some with_) before head with
        | none => pushes
        | some second => sappend first second

/-- `withoutLoops`: never nil. -/
def withoutLoops (fromH : String) (path : List Push) : Slice Push :=
  let n := path.length
  let res := (withIdx path).foldl (fun (acc : List Push × List (String × Nat)) e =>
    let (kept, reached) := acc
    let (i, p) := e
    match reached.lookup p.sha with
    | some k =>
      if i + 1 < n || p.sha != fromH then
        let reached := (kept.drop k).foldl (fun r q => amapErase r q.sha) reached
        (kept.take k, amapSet reached p.sha k)
      else (kept ++ [p], amapSet reached p.sha (kept.length + 1))
    | none => (kept ++ [p], amapSet reached p.sha (kept.length + 1))) ([], [(fromH, 0)])
  some res.1

/-! ### `gapPath` -/

/-- `gapPath`'s branch for named moves of unknown clock. -/
def gapPathUntimed (all : Slice Named) (fromH before : String) : Slice Named × Bool :=
  let newest := items (newestOfEachName all)
  let byKey := newest.foldl (fun (m : List ((String × String) × Named)) n => amapSet m (n.before, n.sha) n) []
  let named : List Push := newest.map fun n => { sha := n.sha, before := n.before }
  let chain := chainOf (some named) fromH before
  let path := (items chain).filterMap fun p => byKey.lookup (pushKey p)
  (some path, chain.isSome || fromH == before)

/-- `candidate`. -/
structure Cand where
  named : Named
  optional : Bool
  deriving Inhabited

/-- The variables `gapPath`'s timed search shares: best, bestOptional, ties and tries. -/
structure GapState where
  best : Slice Named := none
  bestOptional : Int := -1
  ties : Nat := 0
  tries : Nat := 0

/-- The end of the run of moves in `start`'s second. -/
def gapEnd (sorted : Array Cand) (start : Nat) (t : Time) : Nat :=
  let rec go (i : Nat) (fuel : Nat) : Nat :=
    match fuel with
    | 0 => i
    | fuel + 1 => if h : i < sorted.size then (if sorted[i].named.clock == t then go (i + 1) fuel else i) else i
  go start (sorted.size - start)

mutual
/-- `gapPath`'s `walk`. -/
partial def gapWalk (sorted : Array Cand) (before : String) (start : Nat) (cur : String) (acc : Slice Named)
    (optional : Nat) : StateM GapState Unit := do
  let s ← get
  if s.tries > maxTiedOrders || (s.bestOptional ≥ 0 && (optional : Int) > s.bestOptional) then return
  if start == sorted.size then
    if cur != before then return
    if s.bestOptional < 0 || (optional : Int) < s.bestOptional then
      set { s with best := acc, bestOptional := (optional : Int), ties := 1 }
    else set { s with ties := s.ties + 1 }
    return
  let t := sorted[start]!.named.clock
  let e := gapEnd sorted start t
  gapOrder sorted before e ((sorted.extract start e).toList) cur acc optional

/-- `gapPath`'s `order`. -/
partial def gapOrder (sorted : Array Cand) (before : String) (e : Nat) (left : List Cand) (cur : String)
    (acc : Slice Named) (optional : Nat) : StateM GapState Unit := do
  modify fun s => { s with tries := s.tries + 1 }
  if (← get).tries > maxTiedOrders then return
  if left.all (·.optional) then gapWalk sorted before e cur acc optional
  for (k, c) in withIdx left do
    if c.named.before == cur then
      let rest := left.eraseIdx k
      let took := if c.optional then optional + 1 else optional
      gapOrder sorted before e rest c.named.sha (some (items acc ++ [c.named])) took
end

/-- `gapPath`'s branch for named moves all of known clock. -/
def gapPathTimed (required optional : Slice Named) (fromH before : String) : Slice Named × Bool :=
  let cands := (items required).map (fun n => ({ named := n, optional := false } : Cand)) ++
    (items optional).map (fun n => ({ named := n, optional := true } : Cand))
  let sorted := (cands.mergeSort (fun a b => decide (a.named.clock ≤ b.named.clock))).toArray
  let s := ((gapWalk sorted before 0 fromH none 0).run {}).2
  if s.bestOptional < 0 || s.ties != 1 || s.tries > maxTiedOrders then (none, false) else (s.best, true)

/-- `gapPath`. -/
def gapPath (required optional : Slice Named) (fromH before : String) : Slice Named × Bool :=
  let all := sappend required (items optional)
  if (items all).any (fun n => isZeroTime n.clock) then gapPathUntimed all fromH before
  else gapPathTimed required optional fromH before

/-- `arrivalRead`. -/
structure ArrivalRead where
  pushes : Slice Push
  path : Bool := false
  waits : Bool := false
  names : Slice Named

/-- `arrivalRead.chained`. -/
def ArrivalRead.chained (read : ArrivalRead) (previous head : String) : Bool :=
  read.path || (chainOf read.pushes previous head).isSome

/-- `arrivalPushes`. -/
def arrivalPushes (pr : PR) (a : Arrival) (head : String) (names : Slice Named) : ArrivalRead :=
  let before := a.before
  if before == "" then { pushes := newestOfEachMove pr.pushes, names := names }
  else if a.sender == "" || pr.headSHA == "" then { pushes := beforeChain pr before head, names := names }
  else
    let later (n : Named) : Bool := !isZeroTime a.clock && !isZeroTime n.clock && decide (n.clock > a.clock)
    let ro := (items names).foldl (fun (acc : List Named × List Named) n =>
      if later n || !inWindow n pr.headSHA a.since then acc
      else if !isZeroTime n.clock && (n.clock == a.clock || n.clock == a.since) then (acc.1, acc.2 ++ [n])
      else (acc.1 ++ [n], acc.2)) ([], [])
    let required : Slice Named := grown ro.1
    let optional : Slice Named := grown ro.2
    let seen : Slice Named := sappend required ro.2
    let waiting (own : Option Push) : ArrivalRead := { pushes := provisional pr seen own, waits := true, names := names }
    match pushOf pr before head a.sender with
    | none => waiting none
    | some own =>
      let gp := gapPath required optional pr.headSHA before
      if !gp.2 then waiting (some own)
      else
        match (items gp.1).mapM (fun n => pushOf pr n.before n.sha n.sender) with
        | none => waiting (some own)
        | some gap =>
          let left := (items names).filter fun n =>
            later n || (!isZeroTime a.clock && n.clock == a.clock && !namedAlready gp.1 n)
          { pushes := withoutLoops pr.headSHA (gap ++ [own]), path := true, names := grown left }

/-- `advance`. -/
def advance (pr : PR) (a : Arrival) (headSHA : String) (names : Slice Named) : PR × Bool × Slice Named :=
  let read := arrivalPushes pr a headSHA names
  let chain : Slice Push := if read.path then read.pushes else chainOf read.pushes pr.headSHA headSHA
  let chained := chain.isSome
  let pr := if headSHA != pr.headSHA then { pr with verdict := {} } else pr
  let pr := if !read.waits then { pr with moves := madeMoves pr.moves pr.headSHA headSHA chain pr.pushes } else pr
  let pr := { pr with pushes := unspentPushes pr.pushes pr.moves true }
  ({ pr with headSHA := headSHA }, chained && !read.waits, read.names)

/-- `CodeOnItsWay`. -/
def codeOnItsWay (pr : PR) : Bool :=
  let pushes := if (items pr.pushes).any (·.sha == noCommit) then some ((items pr.pushes).filter (·.sha != noCommit))
    else pr.pushes
  !(items (pathFrom pushes pr.headSHA true)).isEmpty

/-- `ApprovalStands`. -/
def approvalStands (pr : PR) (reviewed : String) : Bool :=
  reviewed != "" && reviewed == pr.headSHA && !codeOnItsWay pr

end Classify
