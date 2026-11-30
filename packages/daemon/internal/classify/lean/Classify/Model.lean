/-!
# A model of the head and CI-settlement fold of `packages/daemon/internal/classify`

Each definition here mirrors one Go function of `decisions.go`, `run.go`, `settlement.go` and
`attempts.go`, by name (Go `ApplyPushDropping` is `applyPushDropping`), and is meant to answer
exactly as the Go answers on every input: string comparison is Lean's `String` order, which for
valid UTF-8 is Go's byte order; a Go map is an association list whose reads and writes keep Go's
last-write-wins; a sort is an insertion sort, stable where Go's is (`sort.SliceStable`) and over
unique keys where Go's is not. `nil` and an empty slice are told apart (`Option (List _)`) exactly
where the Go tells them apart (`CheckRuns == nil`, `same`); everywhere else a list is a list.

A time is a `Nat`: `0` is Go's zero `time.Time`, and `n > 0` is `time.Unix(0, n)`. Go's
`Before`, `After`, `Equal` and `IsZero` are `<`, `>`, `=` and `= 0` on it, which agree with Go's
because the zero time is before every Unix time.

The Go-side comparison (`spike_model_fuzz_test.go`) checks that every definition here answers as
the Go does, field by field, after every step of a random input sequence.
-/

namespace Classify

abbrev Time := Nat

def maxMoves : Nat := 32
def maxWaitingPushes : Nat := 16
def maxRepeats : Nat := maxWaitingPushes
def maxCopies : Nat := maxRepeats + 1
def maxSettledHeads : Nat := 16
def maxRunSteps : Nat := 32
def maxTiedOrders : Nat := 4096
def noCommit : String := "0000000000000000000000000000000000000000"

/-! ## Records (record.go) -/

structure Push where
  sha : String
  before : String
  byReviewApp : Bool
  sender : String
  deriving DecidableEq, Repr, Inhabited

def Push.key (p : Push) : String × String := (p.before, p.sha)

structure Move where
  before : String
  sha : String
  pushed : Bool
  repeats : List Push
  deriving DecidableEq, Repr, Inhabited

structure Named where
  before : String
  sha : String
  sender : String
  time : Time
  deriving DecidableEq, Repr, Inhabited

structure AttemptRun where
  name : String
  id : Int
  head : String
  conclusion : String
  githubConclusion : String
  deriving DecidableEq, Repr, Inhabited

structure CommitStatus where
  context : String
  state : String
  createdAt : Time
  head : String
  deriving DecidableEq, Repr, Inhabited

/-- `record.Settlement`, and `SettlementCandidate`, which has the same fields. -/
structure Settlement where
  head : String
  checkRuns : Option (List AttemptRun)
  generation : Int
  snapshot : String
  failing : List String
  cancelled : List String
  statuses : List CommitStatus
  deriving DecidableEq, Repr, Inhabited

/-- The fence fields of `record.PullRequest`: CheckedHead and what it records. -/
structure Fence where
  checkedHead : String
  failing : List String
  cancelled : List String
  checkRuns : Option (List AttemptRun)
  generation : Int
  snapshot : String
  statuses : List CommitStatus
  deriving DecidableEq, Repr, Inhabited

/-- GitHub's verdict on merging the head, with the time it was read: the eight fields that move
together (`advance`, `withJudgement`, `replayRun`). -/
structure Verdict where
  mergeability : String
  mergeState : String
  stateReadAt : Time
  reviewsRequested : Option Int
  headChecks : String
  nullMergeableReads : Int
  nullMergeableSince : Time
  evidenceReadAt : Time
  deriving DecidableEq, Repr, Inhabited

structure Judgement where
  head : String
  fence : Fence
  moves : List Move
  verdict : Verdict
  deriving DecidableEq, Repr, Inhabited

structure RunStep where
  head : String
  before : String
  sender : String
  syncedAt : Time
  settlement : Option Settlement
  reopened : Bool
  deriving DecidableEq, Repr, Inhabited

structure HeadRun where
  anchor : Judgement
  pushes : List Push
  names : List Named
  since : Time
  settled : List Settlement
  steps : List RunStep
  deriving DecidableEq, Repr, Inhabited

/-- The CI part of a pull request: its head, its fence and what it remembers of settled heads. -/
structure CI where
  head : String
  fence : Fence
  settled : List Settlement
  deriving DecidableEq, Repr, Inhabited

/-- Every field of `record.PullRequest` the fold reads or writes. -/
structure PR where
  ci : CI
  headUpdatedAt : Time
  pushes : List Push
  moves : List Move
  run : Option HeadRun
  verdict : Verdict
  deriving DecidableEq, Repr, Inhabited

def emptyFence : Fence :=
  { checkedHead := "", failing := [], cancelled := [], checkRuns := none, generation := 0,
    snapshot := "", statuses := [] }

def unreadVerdict : Verdict :=
  { mergeability := "", mergeState := "", stateReadAt := 0, reviewsRequested := none,
    headChecks := "", nullMergeableReads := 0, nullMergeableSince := 0, evidenceReadAt := 0 }

/-! ## Association lists (Go maps) -/

def assocGet {K V : Type} [BEq K] (m : List (K × V)) (k : K) : Option V :=
  (m.find? (fun e => e.1 == k)).map (·.2)

def assocSet {K V : Type} [BEq K] (m : List (K × V)) (k : K) (v : V) : List (K × V) :=
  if m.any (fun e => e.1 == k) then m.map (fun e => if e.1 == k then (k, v) else e) else m ++ [(k, v)]

def assocErase {K V : Type} [BEq K] (m : List (K × V)) (k : K) : List (K × V) :=
  m.filter (fun e => !(e.1 == k))

/-! ## Clocks -/

/-- `LateLifecycle`. -/
def lateLifecycle (observed applied : Time) : Bool :=
  observed != 0 && applied != 0 && observed < applied

/-- `LatestClock`. -/
def latestClock (applied observed : Time) : Time :=
  if applied < observed then observed else applied

/-! ## attempts.go -/

inductive AttemptSetOrder | newer | equal | older | mixed
  deriving DecidableEq, Repr

/-- The id `known[name]` holds in `CompareAttemptSets`: the last stored run of the name. -/
def lookupId (stored : List AttemptRun) (n : String) : Option Int :=
  stored.foldl (fun acc r => if r.name == n then some r.id else acc) none

/-- `CompareAttemptSets`. -/
def compareAttemptSets (stored incoming : List AttemptRun) : AttemptSetOrder :=
  let hl := incoming.foldl (fun (hl : Bool × Bool) r =>
    match lookupId stored r.name with
    | none => (true, hl.2)
    | some sid => if r.id > sid then (true, hl.2) else if r.id < sid then (hl.1, true) else hl)
    (false, false)
  match hl with
  | (true, true) => .mixed
  | (true, false) => .newer
  | (false, true) => .older
  | (false, false) => .equal

/-- `merged[run.Name] = run` when `!found || run.ID >= known.ID`. -/
def upsertRunGe (m : List AttemptRun) (r : AttemptRun) : List AttemptRun :=
  match m.find? (fun x => x.name == r.name) with
  | none => m ++ [r]
  | some k => if r.id ≥ k.id then m.map (fun x => if x.name == r.name then r else x) else m

def insertByName (r : AttemptRun) : List AttemptRun → List AttemptRun
  | [] => [r]
  | x :: xs => if r.name < x.name then r :: x :: xs else x :: insertByName r xs

def sortByName (l : List AttemptRun) : List AttemptRun :=
  l.foldl (fun acc r => insertByName r acc) []

/-- `mergeAttemptSets`. -/
def mergeAttemptSets (stored incoming : List AttemptRun) : List AttemptRun :=
  sortByName ((stored ++ incoming).foldl upsertRunGe [])

/-! ## settlement.go -/

inductive Classification | stale | duplicate | conflict | newer | statusesOnly
  deriving DecidableEq, Repr

def Classification.toString : Classification → String
  | .stale => "stale"
  | .duplicate => "duplicate"
  | .conflict => "conflict"
  | .newer => "newer"
  | .statusesOnly => "statuses-only"

/-- `CommitStatus.StampedWith`. -/
def stampedWith (s : CommitStatus) (head : String) : Bool := s.head != "" && s.head == head

def keptCreated (sts : List CommitStatus) (head ctx : String) : Option Time :=
  sts.foldl (fun acc s => if stampedWith s head && s.context == ctx then some s.createdAt else acc) none

/-- `statusNews`. -/
def statusNews (f : Fence) (c : Settlement) : Bool :=
  c.statuses.any fun s =>
    match keptCreated f.statuses c.head s.context with
    | none => true
    | some t => t < s.createdAt

/-- `ClassifySettlement`. -/
def classifySettlement (f : Fence) (c : Settlement) : Classification :=
  match f.checkRuns with
  | none => .newer
  | some runs =>
    let order := compareAttemptSets runs (c.checkRuns.getD [])
    if order == .newer || order == .mixed || (order == .equal && c.generation > f.generation) then .newer
    else if statusNews f c then .statusesOnly
    else if order == .older || c.generation < f.generation then .stale
    else if c.snapshot == f.snapshot then .duplicate
    else .conflict

/-- `EffectiveOutcome`. -/
def effectiveOutcome (f : Fence) (c : Settlement) : List String × List String :=
  let reported := (c.checkRuns.getD []).map (·.name) ++ c.failing ++ c.cancelled
  let kept (incoming stored : List String) := incoming ++ stored.filter (fun n => !reported.contains n)
  (kept c.failing f.failing, kept c.cancelled f.cancelled)

/-- `stampedRuns`. -/
def stampedRuns (c : Settlement) : List AttemptRun :=
  (c.checkRuns.getD []).map fun r =>
    let r := { r with head := c.head }
    if c.failing.contains r.name then { r with conclusion := "failed" }
    else if c.cancelled.contains r.name then { r with conclusion := "cancelled" }
    else if r.conclusion != "skipped" then { r with conclusion := "succeeded" }
    else r

def upsertStatus (m : List CommitStatus) (s : CommitStatus) : List CommitStatus :=
  if m.any (fun x => x.context == s.context) then m.map (fun x => if x.context == s.context then s else x)
  else m ++ [s]

def insertByContext (s : CommitStatus) : List CommitStatus → List CommitStatus
  | [] => [s]
  | x :: xs => if s.context < x.context then s :: x :: xs else x :: insertByContext s xs

def sortByContext (l : List CommitStatus) : List CommitStatus :=
  l.foldl (fun acc s => insertByContext s acc) []

/-- `mergedStatuses`. -/
def mergedStatuses (f : Fence) (c : Settlement) (cls : Classification) : List CommitStatus :=
  let base := f.statuses.foldl (fun m s => if stampedWith s c.head then upsertStatus m s else m) []
  let merged := c.statuses.foldl (fun m s =>
    match m.find? (fun x => x.context == s.context) with
    | some kept =>
      if s.createdAt < kept.createdAt || (cls == .statusesOnly && kept.createdAt == s.createdAt) then m
      else upsertStatus m { s with head := c.head }
    | none => upsertStatus m { s with head := c.head }) base
  sortByContext merged

/-- `decided[name]` in `concludedBy`. -/
def decidedOf (fence : List AttemptRun) (n : String) : Option String :=
  fence.foldl (fun acc r => if r.conclusion != "" && r.name == n then some r.conclusion else acc) none

def concludedNames (fence : List AttemptRun) (listed : List String) (conclusion : String) : List String :=
  let first := listed.foldl (fun (kept : List String) n =>
    match decidedOf fence n with
    | some got => if got != conclusion then kept else if kept.contains n then kept else kept ++ [n]
    | none => if kept.contains n then kept else kept ++ [n]) []
  fence.foldl (fun kept r =>
    if r.conclusion == conclusion && !kept.contains r.name then kept ++ [r.name] else kept) first

/-- `concludedBy`. -/
def concludedBy (fence : List AttemptRun) (outcome : List String × List String) : List String × List String :=
  (concludedNames fence outcome.1 "failed", concludedNames fence outcome.2 "cancelled")

/-- `ApplySettlement`: it reads and writes the fence alone. -/
def applySettlement (f : Fence) (c : Settlement) : Fence × Bool :=
  let cls := classifySettlement f c
  if cls == .statusesOnly && c.head == f.checkedHead then
    ({ f with statuses := mergedStatuses f c .statusesOnly }, true)
  else if cls != .newer then (f, false)
  else
    let fence := mergeAttemptSets (f.checkRuns.getD []) (stampedRuns c)
    let outcome := concludedBy fence (effectiveOutcome f c)
    let f1 := { f with checkRuns := some fence }
    let f2 := if c.head == f.checkedHead then
        { f1 with generation := c.generation, snapshot := c.snapshot, statuses := mergedStatuses f1 c .newer }
      else f1
    ({ f2 with failing := outcome.1, cancelled := outcome.2 }, true)

/-! ## Settled heads (decisions.go) -/

def emptySettlement (h : String) : Settlement :=
  { head := h, checkRuns := none, generation := 0, snapshot := "", failing := [], cancelled := [], statuses := [] }

/-- `withFence`. -/
def withFence (ci : CI) (e : Settlement) : CI :=
  { ci with fence := { checkedHead := e.head, failing := e.failing, cancelled := e.cancelled,
                       checkRuns := e.checkRuns, generation := e.generation, snapshot := e.snapshot,
                       statuses := e.statuses } }

/-- `fenceEntry`. -/
def fenceEntry (f : Fence) : Settlement :=
  { head := f.checkedHead, checkRuns := f.checkRuns, generation := f.generation, snapshot := f.snapshot,
    failing := f.failing, cancelled := f.cancelled, statuses := f.statuses }

/-- The remembered entry `SettlementFor` reads: the last one of the head, else an empty one. -/
def remembered (settled : List Settlement) (h : String) : Settlement :=
  settled.foldl (fun acc e => if e.head == h then e else acc) (emptySettlement h)

/-- `SettlementFor`: it reads the head, the fence and the settled heads. -/
def settlementFor (ci : CI) (c : Settlement) : CI × Bool :=
  if c.head != ci.head then (ci, false)
  else if c.head == ci.fence.checkedHead then (ci, true)
  else (withFence ci (remembered ci.settled c.head), true)

/-- `rememberSettled`. -/
def rememberSettled (settled : List Settlement) (f : Fence) : List Settlement :=
  let kept := settled.filter (fun e => e.head != f.checkedHead)
  let kept := kept.drop (kept.length - (maxSettledHeads - 1))
  kept ++ [fenceEntry f]

/-- `settle` (run.go). -/
def settle (ci : CI) (c : Settlement) : CI × Bool :=
  match settlementFor ci c with
  | (_, false) => (ci, false)
  | (stood, true) =>
    match applySettlement stood.fence c with
    | (f', true) => ({ stood with fence := f', settled := rememberSettled stood.settled f' }, true)
    | (_, false) =>
      if stood.fence.checkedHead != ci.fence.checkedHead && classifySettlement stood.fence c != .stale then
        (stood, true)
      else (ci, false)

/-! ## Pushes and moves (decisions.go) -/

def moveIndex (moves : List Move) (before sha : String) : Option Nat :=
  moves.findIdx? (fun m => m.before == before && m.sha == sha)

def indexOf (pushes : List Push) (p : Push) : Option Nat :=
  pushes.findIdx? (fun q => q == p)

/-- `pushedMoves`. -/
def pushedMoves (moves : List Move) (push : Push) : List Move × Option Push :=
  match moveIndex moves push.before push.sha with
  | none => (moves, none)
  | some i =>
    let m := moves[i]?.getD default
    if !m.pushed then (moves.set i { m with pushed := true }, none)
    else
      let repeats := m.repeats ++ [push]
      if repeats.length > maxRepeats then (moves.set i { m with repeats := repeats.drop 1 }, repeats.head?)
      else (moves.set i { m with repeats := repeats }, none)

/-- `withoutCopies`. -/
def withoutCopies (pushes gone : List Push) : List Push :=
  if gone.isEmpty then pushes
  else
    (pushes.foldl (fun (st : List Push × List Push) p =>
      match indexOf st.2 p with
      | some k => (st.1, st.2.eraseIdx k)
      | none => (st.1 ++ [p], st.2)) ([], gone)).1

/-- `withoutKeys`. -/
def withoutKeys (pushes : List Push) (gone : List (String × String)) : List Push :=
  if gone.isEmpty then pushes else pushes.filter (fun p => !gone.contains p.key)

/-- `unspentPushes`. -/
def unspentPushes (pushes : List Push) (moves : List Move) (arrival : Bool) : List Push :=
  pushes.filter fun p =>
    !((p.before == "" && arrival) || moves.any (fun m => m.before == p.before && m.sha == p.sha))

/-- `newestOfEachMove`: each push no later push shares its two heads with. -/
def newestOfEachMove : List Push → List Push
  | [] => []
  | p :: rest => if rest.any (fun q => q.key == p.key) then newestOfEachMove rest else p :: newestOfEachMove rest

/-- `oldestOfEachMove`. -/
def oldestOfEachMove (pushes : List Push) : List Push :=
  (pushes.foldl (fun (st : List Push × List (String × String)) p =>
    if st.2.contains p.key then st else (st.1 ++ [p], st.2 ++ [p.key])) ([], [])).1

/-- `newestOfKeys`. -/
def newestOfKeys (pushes : List Push) (keys : List (String × String)) : List Push :=
  if keys.isEmpty then [] else (newestOfEachMove pushes).filter (fun p => keys.contains p.key)

/-- One pass of `chainOf`'s breadth-first search: the pushes that left `head`. -/
def chainScan (pushes : List Push) (src head : String) (via : List Push)
    (st : List (String × List Push) × List String) : Option (List Push) × List (String × List Push) × List String :=
  pushes.foldl (fun (acc : Option (List Push) × List (String × List Push) × List String) p =>
    match acc with
    | (some found, fr, rc) => (some found, fr, rc)
    | (none, fr, rc) =>
      if p.sha != head || p.before == "" || rc.contains p.before then (none, fr, rc)
      else
        let via' := p :: via
        if p.before == src then (some via', fr, rc)
        else (none, fr ++ [(p.before, via')], rc ++ [p.before])) (none, st.1, st.2)

def chainBfs (pushes : List Push) (src : String) : Nat → List (String × List Push) → List String → Option (List Push)
  | 0, _, _ => none
  | _ + 1, [], _ => none
  | fuel + 1, (head, via) :: frontier, reached =>
    match chainScan pushes src head via (frontier, reached) with
    | (some found, _, _) => some found
    | (none, fr, rc) => chainBfs pushes src fuel fr rc

/-- `chainOf`: `none` is Go's nil. The search pops at most one entry per distinct head it
reaches, which is at most one more than the pushes, so the fuel never runs out. -/
def chainOf (pushes : List Push) (src dst : String) : Option (List Push) :=
  if src == "" || src == dst then none else chainBfs pushes src (pushes.length + 2) [(dst, [])] [dst]

/-- One pass of `pathFrom`'s loop. -/
def pathPass (unplaced : Bool) (pushes : List Push) (included : List Bool) (path : List Push) (reached : List String) :
    List Push × List String × List Bool × Bool :=
  (pushes.zip included).foldl (fun (st : List Push × List String × List Bool × Bool) (pi : Push × Bool) =>
    let (path, reached, inc, grew) := st
    let (p, was) := pi
    if !was && ((unplaced && p.before == "") || reached.contains p.before) then
      (path ++ [p], reached ++ [p.sha], inc ++ [true], true)
    else (path, reached, inc ++ [was], grew)) (path, reached, [], false)

def pathLoop (unplaced : Bool) (pushes : List Push) : Nat → List Push → List String → List Bool → List Push
  | 0, path, _, _ => path
  | fuel + 1, path, reached, included =>
    match pathPass unplaced pushes included path reached with
    | (path', reached', included', grew) =>
      if grew then pathLoop unplaced pushes fuel path' reached' included' else path'

/-- `pathFrom`: every pass that grows takes in one push at least, so `len + 1` passes end it. -/
def pathFrom (pushes : List Push) (head : String) (unplaced : Bool) : List Push :=
  pathLoop unplaced pushes (pushes.length + 1) [] [head] (pushes.map (fun _ => false))

/-- `boundedPushes`, with the pairs it let go in the order Go adds them. -/
def boundedPushes (pushes : List Push) (head : String) : List Push × List (String × String) :=
  let onPath := (pathFrom pushes head false).map Push.key
  let waitingKeys := ((newestOfEachMove pushes).filter (fun p => !onPath.contains p.key)).map Push.key
  if waitingKeys.length ≤ maxWaitingPushes then (pushes, [])
  else
    let gone := waitingKeys.take (waitingKeys.length - maxWaitingPushes)
    (withoutKeys pushes gone, gone)

/-- `cappedCopies`. -/
def cappedCopies (pushes : List Push) (push : Push) : List Push × Option Push :=
  let idx := (List.range pushes.length).filter (fun i => (pushes[i]?.map Push.key) == some push.key)
  if idx.length ≤ maxCopies then (pushes, none)
  else
    match idx[1]? with
    | some j => (pushes.eraseIdx j, pushes[j]?)
    | none => (pushes, none)

/-- `madeMoves`. -/
def madeMoves (moves : List Move) (previous head : String) (chain : Option (List Push)) (recorded : List Push) :
    List Move :=
  let ch := chain.getD []
  let made := ch.foldl (fun (made : List Move) p =>
    if (moveIndex made p.before p.sha).isNone then made ++ [{ before := p.before, sha := p.sha, pushed := true, repeats := [] }]
    else made) []
  let made := if previous != "" && previous != head && (moveIndex made previous head).isNone then
      made ++ [{ before := previous, sha := head, pushed := chain.isSome, repeats := [] }]
    else made
  let made := made.map fun mm =>
    match moveIndex moves mm.before mm.sha with
    | none => mm
    | some e =>
      let em := moves[e]?.getD default
      if em.repeats.isEmpty then mm
      else
        let reps := withoutCopies em.repeats ch
        if reps.length > 0 then { mm with repeats := reps } else mm
  let kept := moves.filter (fun m => (moveIndex made m.before m.sha).isNone) ++ made
  let kept := if kept.length > maxMoves then kept.drop (kept.length - maxMoves) else kept
  (recorded.foldl (fun (st : List Move × List Push) p =>
    match indexOf st.2 p with
    | some k => (st.1, st.2.eraseIdx k)
    | none => if (moveIndex st.1 p.before p.sha).isSome then ((pushedMoves st.1 p).1, st.2) else st) (kept, ch)).1

/-! ## Arrivals (decisions.go) -/

structure Arrival where
  before : String
  sender : String
  time : Time
  since : Time
  deriving DecidableEq, Repr, Inhabited

def noArrival : Arrival := { before := "", sender := "", time := 0, since := 0 }

/-- `sameName`. -/
def sameName (a b : Named) : Bool :=
  a.before == b.before && a.sha == b.sha && a.sender == b.sender && a.time == b.time

/-- `namedAlready`. -/
def namedAlready (names : List Named) (n : Named) : Bool := names.any (fun m => sameName m n)

/-- `inWindow`. -/
def inWindow (n : Named) (start : String) (since : Time) : Bool :=
  if n.time == 0 || since == 0 then true
  else !(n.time < since) && !(n.time == since && n.sha == start)

/-- `newestOfEachName`. -/
def newestOfEachName (names : List Named) : List Named :=
  let idx := (List.range names.length).foldl (fun (m : List ((String × String) × Nat)) i =>
    match names[i]? with
    | none => m
    | some n =>
      match assocGet m (n.before, n.sha) with
      | none => assocSet m (n.before, n.sha) i
      | some j => if !(n.time < (names[j]?.getD default).time) then assocSet m (n.before, n.sha) i else m) []
  (List.range names.length).filterMap fun i =>
    match names[i]? with
    | some n => if assocGet idx (n.before, n.sha) == some i then some n else none
    | none => none

/-- `pushOf`. -/
def pushOf (pr : PR) (before head sender : String) : Option Push :=
  let by' (p : Push) : Bool := p.before == before && p.sha == head && (p.sender == sender || p.sender == "")
  match pr.pushes.find? by' with
  | some p => some p
  | none =>
    match moveIndex pr.moves before head with
    | some i => (pr.moves[i]?.getD default).repeats.find? by'
    | none => none

/-- `provisional`. -/
def provisional (pr : PR) (seen : List Named) (own : Option Push) : List Push :=
  let all := pr.pushes ++ pr.moves.flatMap (·.repeats)
  let pick0 : List ((String × String) × Push) := all.foldl (fun m p => assocSet m p.key p) []
  let pick1 := (newestOfEachName seen).foldl (fun m n =>
    match pushOf pr n.before n.sha n.sender with
    | some p => assocSet m p.key p
    | none => m) pick0
  let pick2 := match own with
    | some o => assocSet pick1 o.key o
    | none => pick1
  (newestOfEachMove all).map (fun p => (assocGet pick2 p.key).getD p)

/-- `beforeChain`. -/
def beforeChain (pr : PR) (before head : String) : List Push :=
  let pushes := oldestOfEachMove pr.pushes
  if pr.ci.head == "" || (chainOf pushes pr.ci.head head).isSome then pushes
  else
    let with' := pushes ++ pr.moves.filterMap (fun m => m.repeats.head?)
    if with'.length == pushes.length then pushes
    else
      let first? : Option (List Push) := if before != pr.ci.head then chainOf with' pr.ci.head before else some []
      match first? with
      | none => pushes
      | some first =>
        match chainOf with' before head with
        | none => pushes
        | some second => first ++ second

/-- `withoutLoops`. -/
def withoutLoops (src : String) (path : List Push) : List Push :=
  let n := path.length
  ((List.range n).foldl (fun (st : List Push × List (String × Nat)) i =>
    let (kept, reached) := st
    match path[i]? with
    | none => st
    | some p =>
      match assocGet reached p.sha with
      | some k =>
        if i + 1 < n || p.sha != src then
          let reached := (kept.drop k).foldl (fun r q => assocErase r q.sha) reached
          (kept.take k, assocSet reached p.sha k)
        else (kept ++ [p], assocSet reached p.sha (kept.length + 1))
      | none => (kept ++ [p], assocSet reached p.sha (kept.length + 1))) ([], [(src, 0)])).1

/-! ### gapPath -/

structure Cand where
  named : Named
  optional : Bool
  deriving DecidableEq, Repr, Inhabited

def insertByTime (c : Cand) : List Cand → List Cand
  | [] => [c]
  | x :: xs => if c.named.time < x.named.time then c :: x :: xs else x :: insertByTime c xs

/-- `sort.SliceStable` by `At.Before`: each candidate goes after every earlier one of no later
clock. -/
def sortByTime (l : List Cand) : List Cand := l.foldl (fun acc c => insertByTime c acc) []

def onlyOptional (left : List Cand) : Bool := left.all (·.optional)

/-- The first index at or after `start` whose clock differs from `start`'s. -/
def blockEnd (sorted : List Cand) (start : Nat) : Nat :=
  let t := (sorted[start]?.getD default).named.time
  let rec go : Nat → Nat → Nat
    | 0, e => e
    | fuel + 1, e => if e < sorted.length && (sorted[e]?.getD default).named.time == t then go fuel (e + 1) else e
  go sorted.length start

structure GapSt where
  best : List Named
  bestOpt : Int
  ties : Nat
  tries : Nat
  deriving Inhabited

inductive GapCall where
  | walk (start : Nat) (pos : String) (acc : List Named) (opt : Nat)
  | order (e : Nat) (left : List Cand) (pos : String) (acc : List Named) (opt : Nat)

/-- `gapPath`'s `walk` and `order` closures as one function. The fuel bounds the depth of the
recursion, which is at most three per candidate, so it never runs out. -/
def gapGo (sorted : List Cand) (before : String) : Nat → GapCall → GapSt → GapSt
  | 0, _, st => st
  | fuel + 1, .walk start pos acc opt, st =>
    if st.tries > maxTiedOrders || (st.bestOpt ≥ 0 && (opt : Int) > st.bestOpt) then st
    else if start == sorted.length then
      if pos != before then st
      else if st.bestOpt < 0 || (opt : Int) < st.bestOpt then { st with best := acc, bestOpt := opt, ties := 1 }
      else { st with ties := st.ties + 1 }
    else
      let e := blockEnd sorted start
      gapGo sorted before fuel (.order e ((sorted.drop start).take (e - start)) pos acc opt) st
  | fuel + 1, .order e left pos acc opt, st =>
    let st := { st with tries := st.tries + 1 }
    if st.tries > maxTiedOrders then st
    else
      let st := if onlyOptional left then gapGo sorted before fuel (.walk e pos acc opt) st else st
      (List.range left.length).foldl (fun st k =>
        match left[k]? with
        | some c =>
          if c.named.before == pos then
            gapGo sorted before fuel (.order e (left.eraseIdx k) c.named.sha (acc ++ [c.named])
              (opt + if c.optional then 1 else 0)) st
          else st
        | none => st) st

/-- `gapPath`: `none` is Go's `ok == false`. -/
def gapPath (required optional : List Named) (src before : String) : Option (List Named) :=
  let all := required ++ optional
  if all.any (fun n => n.time == 0) then
    let nn := newestOfEachName all
    let named := nn.map (fun m => ({ sha := m.sha, before := m.before, byReviewApp := false, sender := "" } : Push))
    let byKey : List ((String × String) × Named) := nn.foldl (fun acc m => assocSet acc (m.before, m.sha) m) []
    match chainOf named src before with
    | some chain => some (chain.map (fun p => (assocGet byKey p.key).getD default))
    | none => if src == before then some [] else none
  else
    let cands := (required.map (fun n => ({ named := n, optional := false } : Cand))) ++
      (optional.map (fun n => ({ named := n, optional := true } : Cand)))
    let sorted := sortByTime cands
    let st := gapGo sorted before (4 * sorted.length + 8) (.walk 0 src [] 0) { best := [], bestOpt := -1, ties := 0, tries := 0 }
    if st.bestOpt < 0 || st.ties != 1 || st.tries > maxTiedOrders then none else some st.best

structure ArrivalRead where
  pushes : List Push
  path : Bool
  waits : Bool
  names : List Named

/-- `arrivalRead.chained`. -/
def ArrivalRead.chained (read : ArrivalRead) (previous head : String) : Bool :=
  read.path || (chainOf read.pushes previous head).isSome

/-- `arrivalPushes`. -/
def arrivalPushes (pr : PR) (a : Arrival) (head : String) (names : List Named) : ArrivalRead :=
  let before := a.before
  if before == "" then { pushes := newestOfEachMove pr.pushes, path := false, waits := false, names := names }
  else if a.sender == "" || pr.ci.head == "" then
    { pushes := beforeChain pr before head, path := false, waits := false, names := names }
  else
    let later (n : Named) : Bool := a.time != 0 && n.time != 0 && a.time < n.time
    let ro := names.foldl (fun (st : List Named × List Named) n =>
      if later n || !inWindow n pr.ci.head a.since then st
      else if n.time != 0 && (n.time == a.time || n.time == a.since) then (st.1, st.2 ++ [n])
      else (st.1 ++ [n], st.2)) ([], [])
    let seen := ro.1 ++ ro.2
    let waiting (own : Option Push) : ArrivalRead :=
      { pushes := provisional pr seen own, path := false, waits := true, names := names }
    match pushOf pr before head a.sender with
    | none => waiting none
    | some own =>
      match gapPath ro.1 ro.2 pr.ci.head before with
      | none => waiting (some own)
      | some path =>
        match path.mapM (fun n => pushOf pr n.before n.sha n.sender) with
        | none => waiting (some own)
        | some gap =>
          let left := names.filter (fun n => later n || (a.time != 0 && n.time == a.time && !namedAlready path n))
          { pushes := withoutLoops pr.ci.head (gap ++ [own]), path := true, waits := false, names := left }

/-! ## The judgement and the head run (run.go) -/

/-- `judgementOf`. -/
def judgementOf (pr : PR) : Judgement :=
  { head := pr.ci.head, fence := pr.ci.fence, moves := pr.moves, verdict := pr.verdict }

/-- `withJudgement`. -/
def withJudgement (pr : PR) (j : Judgement) : PR :=
  { pr with ci := { pr.ci with head := j.head, fence := j.fence }, moves := j.moves,
            verdict := if pr.verdict.mergeState == "" then j.verdict else pr.verdict }

/-- `advance`. -/
def advance (pr : PR) (a : Arrival) (head : String) (names : List Named) : PR × Bool × List Named :=
  let read := arrivalPushes pr a head names
  let chain : Option (List Push) := if read.path then some read.pushes else chainOf read.pushes pr.ci.head head
  let verdict := if head != pr.ci.head then unreadVerdict else pr.verdict
  let moves := if !read.waits then madeMoves pr.moves pr.ci.head head chain pr.pushes else pr.moves
  let pushes := unspentPushes pr.pushes moves true
  ({ pr with ci := { pr.ci with head := head }, verdict := verdict, moves := moves, pushes := pushes },
   chain.isSome && !read.waits, read.names)

/-- `applyStep`. -/
def applyStep (pr : PR) (step : RunStep) (names : List Named) (since : Time) : PR × Bool × List Named :=
  if step.head != "" then
    advance pr { before := step.before, sender := step.sender, time := step.syncedAt, since := since } step.head names
  else
    match step.settlement with
    | some s => ({ pr with ci := (settle pr.ci s).1 }, true, names)
    | none => if step.reopened then ({ pr with ci := { pr.ci with fence := emptyFence } }, true, names) else (pr, true, names)

/-- What `replayRun` keeps of the record before each step (`before[i]`). -/
structure Snap where
  j : Judgement
  pushes : List Push
  names : List Named
  since : Time
  settled : List Settlement
  deriving Inhabited

/-- `replayRun`'s loop over the steps: the record after them, the record before each, and the
indexes of the heads judged with no chain. -/
def replaySteps : PR → List Named → Time → Nat → List RunStep → PR × List Snap × List Nat
  | cur, _, _, _, [] => (cur, [], [])
  | cur, names, since, i, step :: rest =>
    let snap : Snap := { j := judgementOf cur, pushes := cur.pushes, names := names, since := since, settled := cur.ci.settled }
    match applyStep cur step names since with
    | (cur', chained, names') =>
      let since' := if step.head != "" then step.syncedAt else since
      let unch := if step.head != "" && !chained then [i] else []
      match replaySteps cur' names' since' (i + 1) rest with
      | (fin, snaps, us) => (fin, snap :: snaps, unch ++ us)

/-- `replayRun`. -/
def replayRun (pr : PR) : PR :=
  match pr.run with
  | none => pr
  | some run =>
    let live := pr.pushes
    let at0 := withJudgement pr run.anchor
    let moves := run.pushes.foldl (fun ms p => (pushedMoves ms p).1) at0.moves
    let at0 := { at0 with ci := { at0.ci with settled := run.settled }, run := none, moves := moves,
                          pushes := unspentPushes run.pushes moves false }
    match replaySteps at0 run.names run.since 0 run.steps with
    | (cur, snaps, unch) =>
      let cur := if pr.verdict.mergeState != "" && cur.ci.head == pr.ci.head then { cur with verdict := pr.verdict } else cur
      let n := run.steps.length
      let waiting := (unch.find? (fun i => i + maxRunSteps ≥ n)).getD n
      let cur := if waiting < n then
          match snaps[waiting]? with
          | some s =>
            let r : HeadRun := { anchor := s.j, pushes := s.pushes, names := s.names, since := s.since,
                                 settled := s.settled, steps := run.steps.drop waiting }
            { cur with run := some r }
          | none => cur
        else cur
      { cur with pushes := unspentPushes live cur.moves false }

/-- `runStep`. -/
def runStep (pr : PR) (step : RunStep) : PR :=
  match pr.run with
  | none => pr
  | some run => replayRun { pr with run := some { run with steps := run.steps ++ [step] } }

/-- `withStep`. -/
def withStep (pr : PR) (s : RunStep) : PR :=
  match pr.run with
  | some _ => runStep pr s
  | none => (applyStep pr s [] 0).1

def headStep (head : String) (a : Arrival) : RunStep :=
  { head := head, before := a.before, sender := a.sender, syncedAt := a.time, settlement := none, reopened := false }

def settlementStep (c : Settlement) : RunStep :=
  { head := "", before := "", sender := "", syncedAt := 0, settlement := some c, reopened := false }

def reopenStep : RunStep :=
  { head := "", before := "", sender := "", syncedAt := 0, settlement := none, reopened := true }

/-! ## The exported step functions -/

/-- `AdvancePullRequestHead`. -/
def advancePullRequestHead (pr : PR) (a : Arrival) (head : String) : PR :=
  let opened : Option PR :=
    match pr.run with
    | some _ => some pr
    | none =>
      let read := arrivalPushes pr a head []
      if (read.chained pr.ci.head head && !read.waits) || pr.ci.head == "" then none
      else some { pr with run := some { anchor := judgementOf pr, pushes := pr.pushes, names := [],
                                        since := pr.headUpdatedAt, settled := pr.ci.settled, steps := [] } }
  match opened with
  | none => (advance pr a head []).1
  | some pr =>
    let pr := runStep pr (headStep head a)
    { pr with pushes := unspentPushes pr.pushes pr.moves true }

/-- `inAGap`. -/
def inAGap (run : HeadRun) (n : Named) : Bool :=
  (run.steps.foldl (fun (st : Bool × Time × String) s =>
    let (found, since, prev) := st
    if found then st
    else if s.head == "" then st
    else if s.before != "" && s.sender != "" && !lateLifecycle s.syncedAt n.time && inWindow n prev since then
      (true, since, prev)
    else (false, s.syncedAt, s.head)) (false, run.since, run.anchor.head)).1

/-- `NameMove`. -/
def nameMove (pr : PR) (n : Named) : PR :=
  match pr.run with
  | none => pr
  | some run =>
    if n.before == "" || n.sha == "" || n.sender == "" || n.before == n.sha || !inAGap run n || namedAlready run.names n then pr
    else
      let names := run.names ++ [n]
      let names := if names.length > maxMoves then names.drop (names.length - maxMoves) else names
      replayRun { pr with run := some { run with names := names } }

structure Dropped where
  waiting : List Push
  repeatPush : Option Push
  copy : Option Push
  deriving DecidableEq, Repr, Inhabited

/-- `ApplyPushDropping`. -/
def applyPushDropping (pr : PR) (push : Push) : PR × Dropped :=
  let (moves, rep) := pushedMoves pr.moves push
  let recorded := pr.pushes ++ [push]
  let (unspent, copied) := cappedCopies (unspentPushes recorded moves false) push
  let (pushes, gone) := boundedPushes unspent pr.ci.head
  let dropped : Dropped := { waiting := newestOfKeys unspent gone, repeatPush := rep, copy := copied }
  let pr := { pr with moves := moves, pushes := pushes }
  match pr.run with
  | none => (pr, dropped)
  | some run =>
    let rp := (cappedCopies (withoutKeys (run.pushes ++ [push]) gone) push).1
    let rp := match rep with
      | some r => withoutCopies rp [r]
      | none => rp
    (replayRun { pr with run := some { run with pushes := rp } }, dropped)

/-- `ApplyPush`. -/
def applyPush (pr : PR) (push : Push) : PR := (applyPushDropping pr push).1

/-- `MovesBy`. -/
def movesBy (pr : PR) (head : String) : Bool := head != "" && head != pr.ci.head

/-- `Reopen`: a reopen that names no head moves none (`MovesBy`). -/
def reopen (pr : PR) (head : String) : PR :=
  let pr := if movesBy pr head then advancePullRequestHead pr noArrival head else pr
  withStep pr reopenStep

/-- `sameSettlement`. -/
def sameSettlement (a b : Settlement) : Bool :=
  a.head == b.head && a.generation == b.generation && a.snapshot == b.snapshot &&
    a.checkRuns.getD [] == b.checkRuns.getD [] && a.failing == b.failing && a.cancelled == b.cancelled &&
    a.statuses == b.statuses

/-- `redundantSettlement`: an exact copy of the settlement is a step of the record's open run
(`slices.ContainsFunc`), and the settlement changes nothing of the record (`settle`'s answer is
false). -/
def redundantSettlement (pr : PR) (run : HeadRun) (s : Settlement) : Bool :=
  run.steps.any (fun held => match held.settlement with
    | some h => sameSettlement h s
    | none => false) &&
    !(settle pr.ci s).2

/-- `JudgementChanged`. -/
def judgementChanged (b a : PR) : Bool :=
  b.ci.head != a.ci.head || b.ci.fence.checkedHead != a.ci.fence.checkedHead ||
    b.ci.fence.failing != a.ci.fence.failing || b.ci.fence.cancelled != a.ci.fence.cancelled ||
    b.ci.fence.checkRuns != a.ci.fence.checkRuns || b.ci.fence.generation != a.ci.fence.generation ||
    b.ci.fence.snapshot != a.ci.fence.snapshot || b.ci.fence.statuses != a.ci.fence.statuses

/-- `ApplyCheckSettlement`. -/
def applyCheckSettlement (pr : PR) (c : Settlement) : PR × Bool :=
  match pr.run with
  | none => match settle pr.ci c with
    | (ci, ok) => ({ pr with ci := ci }, ok)
  | some run =>
    if redundantSettlement pr run c then (pr, false)
    else
      let r := runStep pr (settlementStep c)
      (r, judgementChanged pr r)

/-! ## Predicates -/

/-- `Settled`. -/
def settled (pr : PR) : Bool := pr.ci.fence.checkedHead != "" && pr.ci.fence.checkedHead == pr.ci.head

/-- `HeadRuns`. -/
def headRuns (pr : PR) : List AttemptRun :=
  (pr.ci.fence.checkRuns.getD []).filter (fun r => r.head != "" && r.head == pr.ci.head)

/-- `ChecksConcludedOnHead`. -/
def checksConcludedOnHead (pr : PR) : Bool := !(headRuns pr).isEmpty

/-- `CodeOnItsWay`. -/
def codeOnItsWay (pr : PR) : Bool :=
  !(pathFrom (pr.pushes.filter (fun p => p.sha != noCommit)) pr.ci.head true).isEmpty

/-- `ApprovalStands`. -/
def approvalStands (pr : PR) (reviewed : String) : Bool :=
  reviewed != "" && reviewed == pr.ci.head && !codeOnItsWay pr

/-- `ApprovalSetAside`. -/
def approvalSetAside (pr : PR) (reviewed : String) : Bool :=
  reviewed != "" && !approvalStands pr reviewed && !codeOnItsWay pr

/-- `HeadPushKnown`. -/
def headPushKnown (pr : PR) (head : String) : Bool := pr.pushes.any (fun p => p.sha == head)

/-! ## The workflow's use of the fold (workflow/pullrequest.go), as the harness drives it -/

/-- A synchronize (`pullRequestSynchronized`): late by GitHub's clock, it only names its move;
otherwise it moves the head or names its move, and the clock is kept. -/
def synchronize (pr : PR) (head before sender : String) (t : Time) : PR :=
  let named : Named := { before := before, sha := head, sender := sender, time := t }
  if lateLifecycle t pr.headUpdatedAt then nameMove pr named
  else
    let pr := if movesBy pr head then advancePullRequestHead pr { before := before, sender := sender, time := t, since := 0 } head
      else nameMove pr named
    { pr with headUpdatedAt := latestClock pr.headUpdatedAt t }

/-- A close at another head (`pullRequestClosed`), its state left out. -/
def closeAt (pr : PR) (head : String) (t : Time) : PR :=
  let pr := if head != "" && head != pr.ci.head then advancePullRequestHead pr noArrival head else pr
  { pr with headUpdatedAt := latestClock pr.headUpdatedAt t }

/-! ## Inputs -/

inductive Input where
  | push (p : Push)
  | sync (head before sender : String) (t : Time)
  | close (head : String) (t : Time)
  | settle (c : Settlement)
  | reopen (head : String)
  | read (v : Verdict)
  deriving DecidableEq, Repr, Inhabited

def emptyPR (head : String) : PR :=
  { ci := { head := head, fence := emptyFence, settled := [] }, headUpdatedAt := 0, pushes := [], moves := [],
    run := none, verdict := unreadVerdict }

/-- One step of the fold. -/
def step (pr : PR) : Input → PR
  | .push p => applyPush pr p
  | .sync h b s t => synchronize pr h b s t
  | .close h t => closeAt pr h t
  | .settle c => (applyCheckSettlement pr c).1
  | .reopen h => reopen pr h
  | .read v => { pr with verdict := v }

def runFrom (pr : PR) (xs : List Input) : PR := xs.foldl step pr

end Classify
