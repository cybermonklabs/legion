/-!
# The exact copy of the fold of pushes and CI results (`packages/daemon/internal/classify`)

Each definition here is one Go function of `decisions.go`, `run.go`, `settlement.go`, `attempts.go`,
or of another package the fold calls, by name (Go `ApplyPushDropping` is `applyPushDropping`), and
answers exactly as the Go answers on every input. `lean/README.md` names each Go function with the
definition that copies it, and each part of the package outside the copy with the reason.

* A Go slice is a `Slice`: `none` is nil and `some xs` a non-nil slice holding `xs`. Each definition
  makes nil and empty slices where its Go function does: `make` or a copy of a non-nil slice is
  `some`, `var s []T` grown by appends is `grown`, and `clone` keeps nil apart. A slice local to a
  function whose nil the function never returns or stores is a `List`.
* A Go `time.Time` is a `Time`: the instant, in nanoseconds from the Unix epoch, and its
  location. Go's `Before`, `After`, `Equal` and `IsZero` compare instants, and so do `<`, `>`,
  `sameInstant` and `isZero` here; Go's `==` on a struct that holds a time compares the location
  too, and so does the derived equality of a structure here. Go's zero time (January 1 of year 1,
  in UTC) is `zeroTime`. The fold makes no time but the zero one, so each time it gives back is one
  it was given, with that time's location; a time carries no monotonic reading, as none from JSON
  or the store does.
* A Go map is an association list whose writes keep Go's last-write-wins. Every list the fold builds
  from a map is sorted by a unique key (`sort.Slice`) or read by key alone, so Go's random iteration
  order decides no answer.
* A Go `string` is a Lean `String`. Lean orders strings by their code points and Go by their bytes;
  the two orders agree on valid UTF-8, which every string from JSON and from Postgres is.
* A Go `int` or `int64` is an `Int`. The fold does no arithmetic on ids, generations or counts:
  it compares and copies them, and the two agree on every Go integer it reads.
* The fields of `record.PullRequest` a CI settlement reads are one structure, `CI` (the head, the
  fence and the remembered fences), and GitHub's verdict is one structure, `Verdict`: Go's functions
  move each as a group, and the proofs read them so.
-/

namespace Classify

/-! ## Slices, clocks and bounds -/

/-- A Go slice: `none` is nil, `some xs` a non-nil slice. -/
abbrev Slice (α : Type) := Option (List α)

/-- The elements of a slice, nil holding none. -/
@[inline] def items {α : Type} (s : Slice α) : List α := s.getD []

/-- `append(s, xs...)`: nil stays nil when nothing is appended. -/
@[inline] def sappend {α : Type} (s : Slice α) (xs : List α) : Slice α :=
  match s with
  | none => if xs.isEmpty then none else some xs
  | some ys => some (ys ++ xs)

/-- A slice grown from `var s []T` by appends: nil when nothing was appended. -/
@[inline] def grown {α : Type} (xs : List α) : Slice α := if xs.isEmpty then none else some xs

/-- `clone`: a copy of `s`, nil when `s` is. A Lean value is never shared for writing. -/
abbrev clone {α : Type} (s : Slice α) : Slice α := s

/-- `same`: the same elements in the same order, a nil slice apart from an empty one. -/
def same {α : Type} [BEq α] (a b : Slice α) : Bool := a.isSome == b.isSome && items a == items b

/-- `sameItems`: the same elements in the same order, a nil slice the same as an empty one. -/
def sameItems {α : Type} [BEq α] (a b : Slice α) : Bool := items a == items b

/-- Non-UTC and non-local locations retain their distinct Go identities. -/
inductive Loc | utc | «local» | other (id : String) deriving DecidableEq, Repr, Inhabited
/-- A Go `time.Time`: `ns` the instant in nanoseconds from the Unix epoch, and `loc` its location. -/
structure Time where
  ns : Int
  loc : Loc
  deriving DecidableEq, Repr, Inhabited

instance : LT Time := ⟨fun a b => a.ns < b.ns⟩

instance (a b : Time) : Decidable (a < b) := inferInstanceAs (Decidable (a.ns < b.ns))

/-- `time.Time.Equal`: the same instant, wherever it is read. -/
def sameInstant (a b : Time) : Bool := a.ns == b.ns

/-- Go's zero `time.Time`, January 1 of year 1 in UTC, in nanoseconds from the Unix epoch. -/
def zeroTime : Time := ⟨-62135596800 * 1000000000, .utc⟩

/-- `time.Time.IsZero`: the zero instant, in any location. -/
def isZero (t : Time) : Bool := t.ns == zeroTime.ns

def maxMoves : Nat := 32
def maxWaitingPushes : Nat := 16
def maxRepeats : Nat := maxWaitingPushes
def maxCopies : Nat := maxRepeats + 1
def maxSettledHeads : Nat := 16
def maxRunSteps : Nat := 32
def maxTiedOrders : Nat := 4096

def runSucceeded : String := "succeeded"
def runSkipped : String := "skipped"
def runFailed : String := "failed"
def runCancelled : String := "cancelled"
/-- `cievidence.ConclusionSkipped`: the word GitHub gives a run that ran nothing. -/
def githubSkipped : String := "skipped"
def stateClosed : String := "closed"
def stateOpen : String := "open"

/-! ## Records (`record.go`) -/

/-- `record.ClassifiedPush`. -/
structure Push where
  sha : String
  before : String
  byReviewApp : Bool
  sender : String
  deriving DecidableEq, Repr, Inhabited

/-- `pushKey`. -/
def pushKey (p : Push) : String × String := (p.before, p.sha)

/-- `record.Move`. -/
structure Move where
  before : String
  sha : String
  pushed : Bool
  repeats : Slice Push
  deriving DecidableEq, Repr, Inhabited

/-- `record.Named`: `time` is Go's `At`. -/
structure Named where
  before : String
  sha : String
  sender : String
  time : Time
  deriving DecidableEq, Repr, Inhabited

/-- `record.RunVerdict`: the conclusion of an older run a run that ran nothing keeps. -/
structure RunVerdict where
  id : Int
  conclusion : String
  githubConclusion : String
  deriving DecidableEq, Repr, Inhabited

/-- `record.RunVerdict{}`. -/
def noVerdict : RunVerdict := { id := 0, conclusion := "", githubConclusion := "" }

/-- `record.AttemptRun`. -/
structure AttemptRun where
  name : String
  id : Int
  head : String
  conclusion : String
  githubConclusion : String
  appId : Int
  verdict : RunVerdict
  deriving DecidableEq, Repr, Inhabited

/-- `record.CommitStatus`. -/
structure CommitStatus where
  context : String
  state : String
  createdAt : Time
  head : String
  deriving DecidableEq, Repr, Inhabited

/-- `record.Settlement`, and `SettlementCandidate`, which has the same fields. -/
structure Settlement where
  head : String
  checkRuns : Slice AttemptRun
  generation : Int
  snapshot : String
  failing : Slice String
  cancelled : Slice String
  concluded : Slice AttemptRun
  statuses : Slice CommitStatus
  deriving DecidableEq, Repr, Inhabited

/-- The fence fields of `record.PullRequest`: `CheckedHead` and what it records. -/
structure Fence where
  checkedHead : String
  failing : Slice String
  cancelled : Slice String
  checkRuns : Slice AttemptRun
  generation : Int
  snapshot : String
  statuses : Slice CommitStatus
  deriving DecidableEq, Repr, Inhabited

/-- GitHub's verdict on merging the head, with the time it was read: the eight fields that move
together (`advance`, `withJudgement`, `replayRun`). `reviewsRequested` is Go's `*int`. -/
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

/-- `record.Judgement`. -/
structure Judgement where
  head : String
  fence : Fence
  moves : Slice Move
  verdict : Verdict
  deriving DecidableEq, Repr, Inhabited

/-- `record.RunStep`. -/
structure RunStep where
  head : String
  before : String
  sender : String
  syncedAt : Time
  settlement : Option Settlement
  reopened : Bool
  deriving DecidableEq, Repr, Inhabited

/-- `record.HeadRun`. -/
structure HeadRun where
  anchor : Judgement
  pushes : Slice Push
  names : Slice Named
  since : Time
  settled : Slice Settlement
  steps : Slice RunStep
  deriving DecidableEq, Repr, Inhabited

/-- The CI part of a pull request: `HeadSHA`, the fence and `SettledHeads`. -/
structure CI where
  head : String
  fence : Fence
  settled : Slice Settlement
  deriving DecidableEq, Repr, Inhabited

/-- The fields of `record.ForwardRead` that `ReviewForward` reads. `hasAnswer` records only
whether `Answer` is non-nil. -/
structure ForwardRead where
  repo : String
  number : Int
  baseBranch : String
  head : String
  task : String
  fromHead : String
  clean : Bool
  hasAnswer : Bool
  carry : Bool
  deriving DecidableEq, Repr, Inhabited

/-- Every field of `record.PullRequest` the fold reads or writes, and `State`, which
`RepeatedClose` and `SynchronizeNeedsHeadRead` read and the close and the reopen of the workflow
write. `mergeReadFence` is Go's `MergeReadFence`, which the fold reads and never writes. -/
structure PR where
  ci : CI
  headUpdatedAt : Time
  pushes : Slice Push
  moves : Slice Move
  run : Option HeadRun
  verdict : Verdict
  mergeReadFence : Time
  state : String
  repo : String := ""
  number : Int := 0
  base : String := ""
  task : String := ""
  forwardRead : Option ForwardRead := none
  deriving DecidableEq, Repr, Inhabited

/-- A fence no settlement made: every field Go's zero. -/
def emptyFence : Fence :=
  { checkedHead := "", failing := none, cancelled := none, checkRuns := none, generation := 0,
    snapshot := "", statuses := none }

/-- The verdict of a head no read answered for: every field Go's zero. -/
def unreadVerdict : Verdict :=
  { mergeability := "", mergeState := "", stateReadAt := zeroTime, reviewsRequested := none,
    headChecks := "", nullMergeableReads := 0, nullMergeableSince := zeroTime, evidenceReadAt := zeroTime }

/-- `record.CommitStatus.StampedWith`. -/
def stampedWith (s : CommitStatus) (head : String) : Bool := s.head != "" && s.head == head

/-- `record.AttemptRun.RanNothing`: GitHub skipped the run, and no list of its settlement put it
among the failed or the cancelled (`cievidence.Conclusion.RanNothing`). -/
def ranNothing (r : AttemptRun) : Bool :=
  r.githubConclusion == githubSkipped && r.conclusion != runFailed && r.conclusion != runCancelled

/-- `commitid.Zero`: GitHub's commit of no code, forty zeros (SHA-1) or sixty-four (SHA-256). Go's
`len` counts bytes and this counts characters; the two agree on a string of zeros, and a string
with any other character is no zero commit in either. -/
def commitZero (id : String) : Bool :=
  let cs := id.toList
  (cs.length == 40 || cs.length == 64) && cs.all (· == '0')

/-! ## Association lists (Go maps) -/

def assocGet {K V : Type} [BEq K] (m : List (K × V)) (k : K) : Option V :=
  (m.find? (fun e => e.1 == k)).map (·.2)

def assocSet {K V : Type} [BEq K] (m : List (K × V)) (k : K) (v : V) : List (K × V) :=
  if m.any (fun e => e.1 == k) then m.map (fun e => if e.1 == k then (k, v) else e) else m ++ [(k, v)]

def assocErase {K V : Type} [BEq K] (m : List (K × V)) (k : K) : List (K × V) :=
  m.filter (fun e => !(e.1 == k))

/-- `xs` with each element's index, from 0. -/
def withIdx {α : Type} (xs : List α) : List (Nat × α) := (List.range xs.length).zip xs

/-! ## Clocks (`decisions.go`) -/

/-- `LateLifecycle`. -/
def lateLifecycle (observed applied : Time) : Bool :=
  !isZero observed && !isZero applied && decide (observed < applied)

/-- `LatestClock`. -/
def latestClock (applied observed : Time) : Time :=
  if observed > applied then observed else applied

/-! ## `attempts.go` -/

inductive AttemptSetOrder | newer | equal | older | mixed
  deriving DecidableEq, Repr

def AttemptSetOrder.toString : AttemptSetOrder → String
  | .newer => "newer"
  | .equal => "equal"
  | .older => "older"
  | .mixed => "mixed"

/-- The id `known[name]` holds in `CompareAttemptSets`: the last stored run of the name. -/
def lookupId (stored : List AttemptRun) (n : String) : Option Int :=
  stored.foldl (fun acc r => if r.name == n then some r.id else acc) none

/-- `CompareAttemptSets`. -/
def compareAttemptSets (stored incoming : Slice AttemptRun) : AttemptSetOrder :=
  let hl := (items incoming).foldl (fun (hl : Bool × Bool) r =>
    match lookupId (items stored) r.name with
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

/-- `sort.Slice` by name, over names that are unique. -/
def sortByName (l : List AttemptRun) : List AttemptRun :=
  l.foldl (fun acc r => insertByName r acc) []

/-- `verdictOf`. -/
def verdictOf (r : AttemptRun) : RunVerdict :=
  if ranNothing r || r.conclusion == "" then r.verdict
  else { id := r.id, conclusion := r.conclusion, githubConclusion := r.githubConclusion }

/-- `verdicts[run.Name] = verdict` when `verdict.ID != 0 && verdict.ID >= verdicts[run.Name].ID`. -/
def upsertVerdict (m : List (String × RunVerdict)) (r : AttemptRun) : List (String × RunVerdict) :=
  let v := verdictOf r
  if v.id != 0 && decide (v.id ≥ ((assocGet m r.name).getD noVerdict).id) then assocSet m r.name v else m

/-- The run `mergeAttemptSets` keeps, with the verdict it gives it: the newest verdict of its name
when the run ran nothing and that verdict is of an older run, and none otherwise. -/
def withVerdict (verdicts : List (String × RunVerdict)) (r : AttemptRun) : AttemptRun :=
  let v := (assocGet verdicts r.name).getD noVerdict
  { r with verdict := if ranNothing r && decide (v.id < r.id) then v else noVerdict }

/-- `mergeAttemptSets`: never nil (`make`). -/
def mergeAttemptSets (stored incoming : Slice AttemptRun) : Slice AttemptRun :=
  let all := items stored ++ items incoming
  some (sortByName ((all.foldl upsertRunGe []).map (withVerdict (all.foldl upsertVerdict []))))

/-! ## `settlement.go` -/

inductive Classification | stale | duplicate | conflict | newer | statusesOnly
  deriving DecidableEq, Repr

def Classification.toString : Classification → String
  | .stale => "stale"
  | .duplicate => "duplicate"
  | .conflict => "conflict"
  | .newer => "newer"
  | .statusesOnly => "statuses-only"

/-- `kept[context]` in `statusNews`: the created_at of the last status of the context stamped with
the head. -/
def keptCreated (sts : List CommitStatus) (head ctx : String) : Option Time :=
  sts.foldl (fun acc s => if stampedWith s head && s.context == ctx then some s.createdAt else acc) none

/-- `statusNews`. -/
def statusNews (f : Fence) (c : Settlement) : Bool :=
  (items c.statuses).any fun s =>
    match keptCreated (items f.statuses) c.head s.context with
    | none => true
    | some t => decide (s.createdAt > t)

/-- `ClassifySettlement`: it reads the fence alone. -/
def classifySettlement (f : Fence) (c : Settlement) : Classification :=
  match f.checkRuns with
  | none => .newer
  | some _ =>
    let order := compareAttemptSets f.checkRuns c.checkRuns
    if order == .newer || order == .mixed || (order == .equal && decide (c.generation > f.generation)) then .newer
    else if statusNews f c then .statusesOnly
    else if order == .older || decide (c.generation < f.generation) then .stale
    else if c.snapshot == f.snapshot then .duplicate
    else .conflict

/-- `CiOutcome`. -/
structure CiOutcome where
  failing : Slice String
  cancelled : Slice String
  deriving DecidableEq, Repr, Inhabited

/-- `EffectiveOutcome`: both lists never nil (`make`). -/
def effectiveOutcome (f : Fence) (c : Settlement) : CiOutcome :=
  let reported := ((items c.checkRuns).filter (fun r => !ranNothing r)).map (·.name) ++ items c.failing ++
    items c.cancelled
  let kept (incoming stored : Slice String) : Slice String :=
    some (items incoming ++ (items stored).filter (fun n => !reported.contains n))
  { failing := kept c.failing f.failing, cancelled := kept c.cancelled f.cancelled }

/-- `concluded[name]` in `stampedRuns`: failed for a name `Failing` holds, else cancelled for one
`Cancelled` holds. -/
def listedConclusion (c : Settlement) (n : String) : Option String :=
  if (items c.failing).contains n then some runFailed
  else if (items c.cancelled).contains n then some runCancelled
  else none

/-- `older[run.Name]` in `stampedRuns`: the last run of the name `Concluded` holds. -/
def olderRun (c : Settlement) (n : String) : Option AttemptRun :=
  (items c.concluded).foldl (fun acc r => if r.name == n then some r else acc) none

/-- The verdict `stampedRuns` gives a run of the settlement, its conclusion already stamped: the
older run `Concluded` holds of its name, when the run ran nothing and that older run concluded. -/
def inheritedVerdict (c : Settlement) (r : AttemptRun) : RunVerdict :=
  match olderRun c r.name with
  | some below =>
    if ranNothing r && decide (below.id < r.id) && below.conclusion != "" then
      { id := below.id, conclusion := below.conclusion, githubConclusion := below.githubConclusion }
    else noVerdict
  | none => noVerdict

/-- A run of the settlement with its head and its conclusion stamped (`stampedRuns`' loop up to its
verdict). -/
def stampedRun (c : Settlement) (r : AttemptRun) : AttemptRun :=
  let r := { r with head := c.head }
  match listedConclusion c r.name with
  | some k => { r with conclusion := k }
  | none => if r.conclusion != runSkipped then { r with conclusion := runSucceeded } else r

/-- `stampedRuns`: never nil (`make`). -/
def stampedRuns (c : Settlement) : Slice AttemptRun :=
  some ((items c.checkRuns).map fun r =>
    let r := stampedRun c r
    { r with verdict := inheritedVerdict c r })

/-- `byContext[status.Context] = status`. -/
def upsertStatus (m : List CommitStatus) (s : CommitStatus) : List CommitStatus :=
  if m.any (fun x => x.context == s.context) then m.map (fun x => if x.context == s.context then s else x)
  else m ++ [s]

def insertByContext (s : CommitStatus) : List CommitStatus → List CommitStatus
  | [] => [s]
  | x :: xs => if s.context < x.context then s :: x :: xs else x :: insertByContext s xs

/-- `sort.Slice` by context, over contexts that are unique. -/
def sortByContext (l : List CommitStatus) : List CommitStatus :=
  l.foldl (fun acc s => insertByContext s acc) []

/-- `mergedStatuses`: never nil (`make`). -/
def mergedStatuses (f : Fence) (c : Settlement) (cls : Classification) : Slice CommitStatus :=
  let base := (items f.statuses).foldl (fun m s => if stampedWith s c.head then upsertStatus m s else m) []
  let merged := (items c.statuses).foldl (fun m s =>
    match m.find? (fun x => x.context == s.context) with
    | some kept =>
      if decide (kept.createdAt > s.createdAt) || (cls == .statusesOnly && sameInstant kept.createdAt s.createdAt) then m
      else upsertStatus m { s with head := c.head }
    | none => upsertStatus m { s with head := c.head }) base
  some (sortByContext merged)

/-- `decided[name]` in `concludedBy` after one run of the fence: a run of the name that ran
nothing decides the conclusion of the older run it keeps, when it keeps one, and any other its own
conclusion, when it has one. -/
def decideStep (n : String) (acc : Option String) (r : AttemptRun) : Option String :=
  if r.name != n then acc
  else if ranNothing r then (if r.verdict.id != 0 then some r.verdict.conclusion else acc)
  else if r.conclusion != "" then some r.conclusion else acc

/-- `decided[name]` in `concludedBy`. -/
def decidedOf (fence : List AttemptRun) (n : String) : Option String := fence.foldl (decideStep n) none

/-- One listed name in `concludedBy`'s `names`: it joins unless the fence decides it otherwise. -/
def listedStep (fence : List AttemptRun) (conclusion : String) (kept : List String) (n : String) : List String :=
  match decidedOf fence n with
  | some got => if got != conclusion then kept else if kept.contains n then kept else kept ++ [n]
  | none => if kept.contains n then kept else kept ++ [n]

/-- One run of the fence in `concludedBy`'s `names`: its name joins when the fence decides it so. -/
def decidedStep (fence : List AttemptRun) (conclusion : String) (kept : List String) (r : AttemptRun) : List String :=
  if decidedOf fence r.name == some conclusion && !kept.contains r.name then kept ++ [r.name] else kept

/-- `names` in `concludedBy`: grown from nil (`var kept []string`). -/
def concludedNames (fence : List AttemptRun) (listed : Slice String) (conclusion : String) : Slice String :=
  grown (fence.foldl (decidedStep fence conclusion) ((items listed).foldl (listedStep fence conclusion) []))

/-- `concludedBy`. -/
def concludedBy (fence : Slice AttemptRun) (outcome : CiOutcome) : CiOutcome :=
  { failing := concludedNames (items fence) outcome.failing runFailed,
    cancelled := concludedNames (items fence) outcome.cancelled runCancelled }

/-! ## The fence and the settled heads (`decisions.go`) -/

/-- `ApplySettlement`: it reads and writes the fence alone. -/
def applySettlement (f : Fence) (c : Settlement) : Fence × Bool :=
  let cls := classifySettlement f c
  if cls == .statusesOnly && c.head == f.checkedHead then
    ({ f with statuses := mergedStatuses f c .statusesOnly }, true)
  else if cls != .newer then (f, false)
  else
    let fence := mergeAttemptSets f.checkRuns (stampedRuns c)
    let outcome := concludedBy fence (effectiveOutcome f c)
    let f1 := { f with checkRuns := fence }
    let f2 := if c.head == f.checkedHead then
        { f1 with generation := c.generation, snapshot := c.snapshot, statuses := mergedStatuses f1 c .newer }
      else f1
    ({ f2 with failing := grown (items outcome.failing), cancelled := grown (items outcome.cancelled) }, true)

/-- An entry of no settlement: `record.Settlement{Head: h}`. -/
def emptySettlement (h : String) : Settlement :=
  { head := h, checkRuns := none, generation := 0, snapshot := "", failing := none, cancelled := none,
    concluded := none, statuses := none }

/-- `withFence`: `Failing` and `Cancelled` never nil (`append([]string{}, ...)`), the rest as
remembered. -/
def withFence (ci : CI) (e : Settlement) : CI :=
  { ci with fence := { checkedHead := e.head, failing := some (items e.failing), cancelled := some (items e.cancelled),
                       checkRuns := clone e.checkRuns, generation := e.generation, snapshot := e.snapshot,
                       statuses := clone e.statuses } }

/-- `fenceEntry`. -/
def fenceEntry (f : Fence) : Settlement :=
  { head := f.checkedHead, checkRuns := clone f.checkRuns, generation := f.generation, snapshot := f.snapshot,
    failing := clone f.failing, cancelled := clone f.cancelled, concluded := none, statuses := clone f.statuses }

/-- The remembered entry `SettlementFor` reads: the last one of the head, else an empty one. -/
def remembered (settled : Slice Settlement) (h : String) : Settlement :=
  (items settled).foldl (fun acc e => if e.head == h then e else acc) (emptySettlement h)

/-- `SettlementFor`: it reads the head, the fence and the settled heads. -/
def settlementFor (ci : CI) (c : Settlement) : CI × Bool :=
  if c.head != ci.head then (ci, false)
  else if c.head == ci.fence.checkedHead then (ci, true)
  else (withFence ci (remembered ci.settled c.head), true)

/-- `rememberSettled`: never nil (`make`). -/
def rememberSettled (settled : Slice Settlement) (f : Fence) : Slice Settlement :=
  let kept := (items settled).filter (fun e => e.head != f.checkedHead)
  let kept := kept.drop (kept.length - (maxSettledHeads - 1))
  some (kept ++ [fenceEntry f])

/-- `settle` (`run.go`). -/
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

/-! ## Pushes and moves (`decisions.go`) -/

/-- `moveIndex`: `none` is Go's -1. -/
def moveIndex (moves : List Move) (before sha : String) : Option Nat :=
  moves.findIdx? (fun m => m.before == before && m.sha == sha)

/-- `indexOf`: `none` is Go's -1. -/
def indexOf (pushes : List Push) (p : Push) : Option Nat :=
  pushes.findIdx? (fun q => q == p)

/-- `pushedMoves`. -/
def pushedMoves (moves : Slice Move) (push : Push) : Slice Move × Option Push :=
  let ms := items moves
  match moveIndex ms push.before push.sha with
  | none => (moves, none)
  | some i =>
    let m := ms[i]?.getD default
    if !m.pushed then (some (ms.set i { m with pushed := true }), none)
    else
      let repeats := items m.repeats ++ [push]
      if repeats.length > maxRepeats then (some (ms.set i { m with repeats := some (repeats.drop 1) }), repeats.head?)
      else (some (ms.set i { m with repeats := some repeats }), none)

/-- `withoutCopies`. -/
def withoutCopies (pushes gone : Slice Push) : Slice Push :=
  if (items gone).isEmpty then pushes
  else
    some ((items pushes).foldl (fun (st : List Push × List Push) p =>
      match indexOf st.2 p with
      | some k => (st.1, st.2.eraseIdx k)
      | none => (st.1 ++ [p], st.2)) ([], items gone)).1

/-- `withoutKeys`. -/
def withoutKeys (pushes : Slice Push) (gone : List (String × String)) : Slice Push :=
  if gone.isEmpty then pushes else some ((items pushes).filter (fun p => !gone.contains (pushKey p)))

/-- `unspentPushes`: never nil (`make`). -/
def unspentPushes (pushes : Slice Push) (moves : Slice Move) (arrival : Bool) : Slice Push :=
  some ((items pushes).filter fun p =>
    !((p.before == "" && arrival) || (items moves).any (fun m => m.before == p.before && m.sha == p.sha)))

/-- The pushes no later push shares its two heads with, each where it stands. -/
def lastOfEachMove : List Push → List Push
  | [] => []
  | p :: rest => if rest.any (fun q => pushKey q == pushKey p) then lastOfEachMove rest else p :: lastOfEachMove rest

/-- `newestOfEachMove`: never nil (`make`). -/
def newestOfEachMove (pushes : Slice Push) : Slice Push := some (lastOfEachMove (items pushes))

/-- `oldestOfEachMove`: never nil (`make`). -/
def oldestOfEachMove (pushes : Slice Push) : Slice Push :=
  some ((items pushes).foldl (fun (st : List Push × List (String × String)) p =>
    if st.2.contains (pushKey p) then st else (st.1 ++ [p], st.2 ++ [pushKey p])) ([], [])).1

/-- `newestOfKeys`: nil for no keys, else grown from nil (`var newest`). -/
def newestOfKeys (pushes : Slice Push) (keys : List (String × String)) : Slice Push :=
  if keys.isEmpty then none else grown ((items (newestOfEachMove pushes)).filter (fun p => keys.contains (pushKey p)))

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

/-- `chainOf`: nil when no chain leads there. The search takes at most one frontier entry per head
it reaches, and each head but `dst` is the `before` of a push, so `pushes.length + 2` passes never
run out. -/
def chainOf (pushes : Slice Push) (src dst : String) : Slice Push :=
  if src == "" || src == dst then none
  else chainBfs (items pushes) src ((items pushes).length + 2) [(dst, [])] [dst]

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

/-- `pathFrom`: grown from nil (`var path`). Every pass that grows takes in one push at least, so
`len + 1` passes end it. -/
def pathFrom (pushes : Slice Push) (head : String) (unplaced : Bool) : Slice Push :=
  let ps := items pushes
  grown (pathLoop unplaced ps (ps.length + 1) [] [head] (ps.map (fun _ => false)))

/-- `onPathFrom`. -/
def onPathFrom (pushes : Slice Push) (head : String) : List (String × String) :=
  (items (pathFrom pushes head false)).map pushKey

/-- `boundedPushes`: the pushes, and the pairs it let go in the order Go adds them. -/
def boundedPushes (pushes : Slice Push) (head : String) : Slice Push × List (String × String) :=
  let onPath := onPathFrom pushes head
  let ip := withIdx (items pushes)
  let newest := ip.foldl (fun (m : List ((String × String) × Nat)) e =>
    if !onPath.contains (pushKey e.2) then assocSet m (pushKey e.2) e.1 else m) []
  if newest.length ≤ maxWaitingPushes then (pushes, [])
  else
    let gone := ip.foldl (fun (gone : List (String × String)) e =>
      let k := pushKey e.2
      if (assocGet newest k).getD 0 == e.1 && !onPath.contains k && newest.length - gone.length > maxWaitingPushes then
        gone ++ [k]
      else gone) []
    (withoutKeys pushes gone, gone)

/-- `cappedCopies`. -/
def cappedCopies (pushes : Slice Push) (push : Push) : Slice Push × Option Push :=
  let ps := items pushes
  let idxs := (withIdx ps).filterMap (fun e => if pushKey e.2 == pushKey push then some e.1 else none)
  if idxs.length ≤ maxCopies then (pushes, none)
  else
    match idxs with
    | _ :: second :: _ => (some (ps.eraseIdx second), ps[second]?)
    | _ => (pushes, none)

/-- `madeMoves`: never nil (`make`). -/
def madeMoves (moves : Slice Move) (previous head : String) (chain recorded : Slice Push) : Slice Move :=
  let ms := items moves
  let ch := items chain
  let made := ch.foldl (fun (made : List Move) p =>
    if (moveIndex made p.before p.sha).isNone then made ++ [{ before := p.before, sha := p.sha, pushed := true, repeats := none }]
    else made) []
  let made := if previous != "" && previous != head && (moveIndex made previous head).isNone then
      made ++ [{ before := previous, sha := head, pushed := chain.isSome, repeats := none }]
    else made
  let made := made.map fun mm =>
    match moveIndex ms mm.before mm.sha with
    | none => mm
    | some e =>
      let em := ms[e]?.getD default
      if (items em.repeats).isEmpty then mm
      else
        let reps := withoutCopies em.repeats chain
        if (items reps).length > 0 then { mm with repeats := clone reps } else mm
  let kept := ms.filter (fun m => (moveIndex made m.before m.sha).isNone) ++ made
  let kept := kept.drop (kept.length - maxMoves)
  ((items recorded).foldl (fun (st : Slice Move × List Push) p =>
    match indexOf st.2 p with
    | some k => (st.1, st.2.eraseIdx k)
    | none => if (moveIndex (items st.1) p.before p.sha).isSome then ((pushedMoves st.1 p).1, st.2) else st)
    (some kept, ch)).1

/-! ## Arrivals (`decisions.go`) -/

/-- `Arrival`: `time` is Go's `At`. -/
structure Arrival where
  before : String
  sender : String
  time : Time
  since : Time
  deriving DecidableEq, Repr, Inhabited

/-- `Arrival{}`. -/
def noArrival : Arrival := { before := "", sender := "", time := zeroTime, since := zeroTime }

/-- `sameName`. -/
def sameName (a b : Named) : Bool :=
  a.before == b.before && a.sha == b.sha && a.sender == b.sender && sameInstant a.time b.time

/-- `namedAlready`. -/
def namedAlready (names : Slice Named) (n : Named) : Bool := (items names).any (fun m => sameName m n)

/-- `inWindow`. -/
def inWindow (n : Named) (start : String) (since : Time) : Bool :=
  if isZero n.time || isZero since then true
  else !decide (n.time < since) && !(sameInstant n.time since && n.sha == start)

/-- `newestOfEachName`: never nil (`make`). -/
def newestOfEachName (names : Slice Named) : Slice Named :=
  let ns := items names
  let idx := (withIdx ns).foldl (fun (m : List ((String × String) × Nat)) e =>
    let key := (e.2.before, e.2.sha)
    match assocGet m key with
    | none => assocSet m key e.1
    | some j => if !decide ((ns[j]?.getD default).time > e.2.time) then assocSet m key e.1 else m) []
  some ((withIdx ns).filterMap fun e => if assocGet idx (e.2.before, e.2.sha) == some e.1 then some e.2 else none)

/-- `pushOf`. -/
def pushOf (pr : PR) (before head sender : String) : Option Push :=
  let by' (p : Push) : Bool := p.before == before && p.sha == head && (p.sender == sender || p.sender == "")
  match (items pr.pushes).find? by' with
  | some p => some p
  | none =>
    match moveIndex (items pr.moves) before head with
    | some i => (items ((items pr.moves)[i]?.getD default).repeats).find? by'
    | none => none

/-- `provisional`: never nil (`make`). -/
def provisional (pr : PR) (seen : Slice Named) (own : Option Push) : Slice Push :=
  let all := items pr.pushes ++ (items pr.moves).flatMap (fun m => items m.repeats)
  let pick0 : List ((String × String) × Push) := all.foldl (fun m p => assocSet m (pushKey p) p) []
  let pick1 := (items (newestOfEachName seen)).foldl (fun m n =>
    match pushOf pr n.before n.sha n.sender with
    | some p => assocSet m (pushKey p) p
    | none => m) pick0
  let pick2 := match own with
    | some o => assocSet pick1 (pushKey o) o
    | none => pick1
  some ((lastOfEachMove all).map (fun p => (assocGet pick2 (pushKey p)).getD default))

/-- `beforeChain`. -/
def beforeChain (pr : PR) (before head : String) : Slice Push :=
  let pushes := oldestOfEachMove pr.pushes
  if pr.ci.head == "" || (chainOf pushes pr.ci.head head).isSome then pushes
  else
    let with' := items pushes ++ (items pr.moves).filterMap (fun m => (items m.repeats).head?)
    if with'.length == (items pushes).length then pushes
    else
      let first? : Option (Slice Push) :=
        if before != pr.ci.head then
          match chainOf (some with') pr.ci.head before with
          | none => none
          | some f => some (some f)
        else some none
      match first? with
      | none => pushes
      | some first =>
        match chainOf (some with') before head with
        | none => pushes
        | some second => sappend first second

/-- `withoutLoops`: never nil (`make`). -/
def withoutLoops (src : String) (path : List Push) : Slice Push :=
  let n := path.length
  some ((withIdx path).foldl (fun (st : List Push × List (String × Nat)) e =>
    let (kept, reached) := st
    let (i, p) := e
    match assocGet reached p.sha with
    | some k =>
      if i + 1 < n || p.sha != src then
        let reached := (kept.drop k).foldl (fun r q => assocErase r q.sha) reached
        (kept.take k, assocSet reached p.sha k)
      else (kept ++ [p], assocSet reached p.sha (kept.length + 1))
    | none => (kept ++ [p], assocSet reached p.sha (kept.length + 1))) ([], [(src, 0)])).1

/-! ### `gapPath` -/

/-- `candidate`. -/
structure Cand where
  named : Named
  optional : Bool
  deriving DecidableEq, Repr, Inhabited

/-- `onlyOptional`. -/
def onlyOptional (left : List Cand) : Bool := left.all (·.optional)

def insertByTime (c : Cand) : List Cand → List Cand
  | [] => [c]
  | x :: xs => if c.named.time < x.named.time then c :: x :: xs else x :: insertByTime c xs

/-- `sort.SliceStable` by `At.Before`: each candidate goes after every earlier one of no later
clock. -/
def sortByTime (l : List Cand) : List Cand := l.foldl (fun acc c => insertByTime c acc) []

/-- The first index at or after `start` whose clock differs from `start`'s (`end` in `walk`). -/
def blockEnd (sorted : List Cand) (start : Nat) : Nat :=
  let t := (sorted[start]?.getD default).named.time
  let rec go : Nat → Nat → Nat
    | 0, e => e
    | fuel + 1, e => if e < sorted.length && sameInstant (sorted[e]?.getD default).named.time t then go fuel (e + 1) else e
  go sorted.length start

/-- The variables `gapPath`'s closures share: `best`, `bestOptional`, `ties` and `tries`. -/
structure GapSt where
  best : Slice Named
  bestOpt : Int
  ties : Nat
  tries : Nat
  deriving Inhabited

inductive GapCall where
  | walk (start : Nat) (pos : String) (acc : Slice Named) (opt : Nat)
  | order (e : Nat) (left : List Cand) (pos : String) (acc : Slice Named) (opt : Nat)

/-- `gapPath`'s `walk` and `order` closures as one function. Each `order` call either takes one
candidate out of `left` or ends in one `walk` past its second, and each `walk` makes one `order`
call, so the recursion is never deeper than three calls a candidate and the fuel never runs out. -/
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
            gapGo sorted before fuel (.order e (left.eraseIdx k) c.named.sha (some (items acc ++ [c.named]))
              (opt + if c.optional then 1 else 0)) st
          else st
        | none => st) st

/-- `gapPath`: the path, and Go's `ok`. -/
def gapPath (required optional : List Named) (src before : String) : Slice Named × Bool :=
  let all := required ++ optional
  if all.any (fun n => isZero n.time) then
    let nn := items (newestOfEachName (some all))
    let named := nn.map (fun m => ({ sha := m.sha, before := m.before, byReviewApp := false, sender := "" } : Push))
    let byKey : List ((String × String) × Named) := nn.foldl (fun acc m => assocSet acc (m.before, m.sha) m) []
    let chain := chainOf (some named) src before
    (some ((items chain).map (fun p => (assocGet byKey (pushKey p)).getD default)), chain.isSome || src == before)
  else
    let cands := (required.map (fun n => ({ named := n, optional := false } : Cand))) ++
      (optional.map (fun n => ({ named := n, optional := true } : Cand)))
    let sorted := sortByTime cands
    let st := gapGo sorted before (4 * sorted.length + 8) (.walk 0 src none 0)
      { best := none, bestOpt := -1, ties := 0, tries := 0 }
    if st.bestOpt < 0 || st.ties != 1 || st.tries > maxTiedOrders then (none, false) else (st.best, true)

/-- `arrivalRead`. -/
structure ArrivalRead where
  pushes : Slice Push
  path : Bool
  waits : Bool
  names : Slice Named

/-- `arrivalRead.chained`. -/
def ArrivalRead.chained (read : ArrivalRead) (previous head : String) : Bool :=
  read.path || (chainOf read.pushes previous head).isSome

/-- `arrivalPushes`. -/
def arrivalPushes (pr : PR) (a : Arrival) (head : String) (names : Slice Named) : ArrivalRead :=
  let before := a.before
  if before == "" then { pushes := newestOfEachMove pr.pushes, path := false, waits := false, names := names }
  else if a.sender == "" || pr.ci.head == "" then
    { pushes := beforeChain pr before head, path := false, waits := false, names := names }
  else
    let later (n : Named) : Bool := !isZero a.time && !isZero n.time && decide (n.time > a.time)
    let ro := (items names).foldl (fun (st : List Named × List Named) n =>
      if later n || !inWindow n pr.ci.head a.since then st
      else if !isZero n.time && (sameInstant n.time a.time || sameInstant n.time a.since) then (st.1, st.2 ++ [n])
      else (st.1 ++ [n], st.2)) ([], [])
    let seen := grown (ro.1 ++ ro.2)
    let waiting (own : Option Push) : ArrivalRead :=
      { pushes := provisional pr seen own, path := false, waits := true, names := names }
    match pushOf pr before head a.sender with
    | none => waiting none
    | some own =>
      match gapPath ro.1 ro.2 pr.ci.head before with
      | (_, false) => waiting (some own)
      | (path, true) =>
        match (items path).mapM (fun n => pushOf pr n.before n.sha n.sender) with
        | none => waiting (some own)
        | some gap =>
          let left := (items names).filter (fun n => later n || (!isZero a.time && sameInstant n.time a.time && !namedAlready path n))
          { pushes := withoutLoops pr.ci.head (gap ++ [own]), path := true, waits := false, names := grown left }

/-! ## The judgement and the head run (`run.go`) -/

/-- `judgementOf`. -/
def judgementOf (pr : PR) : Judgement :=
  { head := pr.ci.head, fence := pr.ci.fence, moves := clone pr.moves, verdict := pr.verdict }

/-- Whether the record holds a read of GitHub's verdict of its own: a merge state, a time a read
was taken, or a fence a read must be newer than. -/
def holdsRead (pr : PR) : Bool :=
  pr.verdict.mergeState != "" || !isZero pr.verdict.stateReadAt || !isZero pr.mergeReadFence

/-- `withJudgement`: `keepRead` is a record at the judgement's head with a read time or a fence. -/
def withJudgement (pr : PR) (j : Judgement) : PR :=
  let keepRead := pr.ci.head == j.head && (!isZero pr.verdict.stateReadAt || !isZero pr.mergeReadFence)
  { pr with ci := { pr.ci with head := j.head, fence := j.fence }, moves := clone j.moves,
            verdict := if pr.verdict.mergeState == "" && !keepRead then j.verdict else pr.verdict }

/-- `advance`. -/
def advance (pr : PR) (a : Arrival) (head : String) (names : Slice Named) : PR × Bool × Slice Named :=
  let read := arrivalPushes pr a head names
  let chain : Slice Push := if read.path then read.pushes else chainOf read.pushes pr.ci.head head
  let verdict := if head != pr.ci.head then unreadVerdict else pr.verdict
  let moves := if !read.waits then madeMoves pr.moves pr.ci.head head chain pr.pushes else pr.moves
  let pushes := unspentPushes pr.pushes moves true
  ({ pr with ci := { pr.ci with head := head }, verdict := verdict, moves := moves, pushes := pushes },
   chain.isSome && !read.waits, read.names)

/-- The fence the reopen step of a head run leaves: `Failing` an empty list, the rest Go's zero. -/
def reopenedFence : Fence :=
  { checkedHead := "", failing := some [], cancelled := none, checkRuns := none, generation := 0,
    snapshot := "", statuses := none }

/-- `candidateOf`. -/
def candidateOf (s : Settlement) : Settlement :=
  { head := s.head, checkRuns := clone s.checkRuns, generation := s.generation, snapshot := s.snapshot,
    failing := clone s.failing, cancelled := clone s.cancelled, concluded := clone s.concluded,
    statuses := clone s.statuses }

/-- `applyStep`. -/
def applyStep (pr : PR) (step : RunStep) (names : Slice Named) (since : Time) : PR × Bool × Slice Named :=
  if step.head != "" then
    advance pr { before := step.before, sender := step.sender, time := step.syncedAt, since := since } step.head names
  else
    match step.settlement with
    | some s => ({ pr with ci := (settle pr.ci (candidateOf s)).1 }, true, names)
    | none => if step.reopened then ({ pr with ci := { pr.ci with fence := reopenedFence } }, true, names) else (pr, true, names)

/-- What `replayRun` keeps of the record before each step (its `state`). -/
structure Snap where
  j : Judgement
  pushes : Slice Push
  names : Slice Named
  since : Time
  settled : Slice Settlement
  deriving Inhabited

/-- `replayRun`'s loop over the steps: the record after them, the record before each, and the
indexes of the heads judged with no chain. -/
def replaySteps : PR → Slice Named → Time → Nat → List RunStep → PR × List Snap × List Nat
  | cur, _, _, _, [] => (cur, [], [])
  | cur, names, since, i, step :: rest =>
    let snap : Snap := { j := judgementOf cur, pushes := clone cur.pushes, names := names, since := since,
                         settled := cur.ci.settled }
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
    let moves := (items run.pushes).foldl (fun ms p => (pushedMoves ms p).1) at0.moves
    let at0 := { at0 with ci := { at0.ci with settled := clone run.settled }, run := none, moves := moves,
                          pushes := unspentPushes (clone run.pushes) moves false }
    match replaySteps at0 (clone run.names) run.since 0 (items run.steps) with
    | (cur, snaps, unch) =>
      let cur := if cur.ci.head == pr.ci.head && holdsRead pr then { cur with verdict := pr.verdict } else cur
      let n := (items run.steps).length
      let waiting := (unch.find? (fun i => i + maxRunSteps ≥ n)).getD n
      let cur := if waiting < n then
          match snaps[waiting]? with
          | some s =>
            let r : HeadRun := { anchor := s.j, pushes := s.pushes, names := clone s.names, since := s.since,
                                 settled := clone s.settled, steps := some ((items run.steps).drop waiting) }
            { cur with run := some r }
          | none => cur
        else cur
      { cur with pushes := unspentPushes live cur.moves false }

/-- `runStep`. -/
def runStep (pr : PR) (step : RunStep) : PR :=
  match pr.run with
  | none => pr
  | some run => replayRun { pr with run := some { run with steps := some (items run.steps ++ [step]) } }

/-- `withStep`. -/
def withStep (pr : PR) (s : RunStep) : PR :=
  match pr.run with
  | some _ => runStep pr s
  | none => (applyStep pr s none zeroTime).1

def headStep (head : String) (a : Arrival) : RunStep :=
  { head := head, before := a.before, sender := a.sender, syncedAt := a.time, settlement := none, reopened := false }

def settlementStep (c : Settlement) : RunStep :=
  { head := "", before := "", sender := "", syncedAt := zeroTime, settlement := some c, reopened := false }

def reopenStep : RunStep :=
  { head := "", before := "", sender := "", syncedAt := zeroTime, settlement := none, reopened := true }

/-! ## The exported step functions -/

/-- `AdvancePullRequestHead`. -/
def advancePullRequestHead (pr : PR) (a : Arrival) (head : String) : PR :=
  let opened : Option PR :=
    match pr.run with
    | some _ => some pr
    | none =>
      let read := arrivalPushes pr a head none
      if (read.chained pr.ci.head head && !read.waits) || pr.ci.head == "" then none
      else some { pr with run := some { anchor := judgementOf pr, pushes := clone pr.pushes, names := none,
                                        since := pr.headUpdatedAt, settled := clone pr.ci.settled, steps := none } }
  match opened with
  | none => (advance pr a head none).1
  | some pr =>
    let pr := runStep pr (headStep head a)
    { pr with pushes := unspentPushes pr.pushes pr.moves true }

/-- `inAGap`. -/
def inAGap (run : HeadRun) (n : Named) : Bool :=
  (items run.steps).foldl (fun (st : Bool × Time × String) s =>
    let (found, since, prev) := st
    if found then st
    else if s.head == "" then st
    else if s.before != "" && s.sender != "" && !lateLifecycle s.syncedAt n.time && inWindow n prev since then
      (true, since, prev)
    else (false, s.syncedAt, s.head)) (false, run.since, run.anchor.head) |>.1

def rejectsNameMove (run : HeadRun) (n : Named) : Bool :=
  n.before == "" || n.sha == "" || n.sender == "" || n.before == n.sha || !inAGap run n || namedAlready run.names n

def nameMoveKeepsRun (pr : PR) (n : Named) : Bool :=
  match pr.run with
  | none => true
  | some run => rejectsNameMove run n

/-- `NameMove`. -/
def nameMove (pr : PR) (n : Named) : PR :=
  match pr.run with
  | none => pr
  | some run =>
    if rejectsNameMove run n then pr
    else
      let names := items run.names ++ [n]
      replayRun { pr with run := some { run with names := some (names.drop (names.length - maxMoves)) } }

/-- `Dropped`: `repeatPush` is Go's `Repeat`. -/
structure Dropped where
  waiting : Slice Push
  repeatPush : Option Push
  copy : Option Push
  deriving DecidableEq, Repr, Inhabited

/-- `ApplyPushDropping`. -/
def applyPushDropping (pr : PR) (push : Push) : PR × Dropped :=
  let (moves, rep) := pushedMoves pr.moves push
  let recorded : Slice Push := some (items pr.pushes ++ [push])
  let (unspent, copied) := cappedCopies (unspentPushes recorded moves false) push
  let (pushes, gone) := boundedPushes unspent pr.ci.head
  let dropped : Dropped := { waiting := newestOfKeys unspent gone, repeatPush := rep, copy := copied }
  let pr := { pr with moves := moves, pushes := pushes }
  match pr.run with
  | none => (pr, dropped)
  | some run =>
    let rp := (cappedCopies (withoutKeys (some (items run.pushes ++ [push])) gone) push).1
    let rp := match rep with
      | some r => withoutCopies rp (some [r])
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
    sameItems a.checkRuns b.checkRuns && sameItems a.failing b.failing && sameItems a.cancelled b.cancelled &&
    sameItems a.concluded b.concluded && sameItems a.statuses b.statuses

/-- `redundantSettlement`: a copy of the settlement is a step of the record's open run
(`sameSettlement`), and the settlement changes nothing of the record (`settle`'s answer is false). -/
def redundantSettlement (pr : PR) (run : HeadRun) (s : Settlement) : Bool :=
  (items run.steps).any (fun held => match held.settlement with
    | some h => sameSettlement h s
    | none => false) &&
    !(settle pr.ci (candidateOf s)).2

/-- `JudgementChanged`. -/
def judgementChanged (b a : PR) : Bool :=
  b.ci.head != a.ci.head || b.ci.fence.checkedHead != a.ci.fence.checkedHead ||
    !sameItems b.ci.fence.failing a.ci.fence.failing || !sameItems b.ci.fence.cancelled a.ci.fence.cancelled ||
    !same b.ci.fence.checkRuns a.ci.fence.checkRuns || b.ci.fence.generation != a.ci.fence.generation ||
    b.ci.fence.snapshot != a.ci.fence.snapshot || !sameItems b.ci.fence.statuses a.ci.fence.statuses

/-- `ApplyCheckSettlement`. -/
def applyCheckSettlement (pr : PR) (c : Settlement) : PR × Bool :=
  match pr.run with
  | none => match settle pr.ci c with
    | (ci, ok) => ({ pr with ci := ci }, ok)
  | some run =>
    let step := candidateOf c
    if redundantSettlement pr run step then (pr, false)
    else
      let r := runStep pr (settlementStep step)
      (r, judgementChanged pr r)

/-! ## Predicates -/

/-- `Settled`. -/
def settled (pr : PR) : Bool := pr.ci.fence.checkedHead != "" && pr.ci.fence.checkedHead == pr.ci.head

/-- `HeadRuns`: grown from nil (`var runs`). -/
def headRuns (pr : PR) : Slice AttemptRun :=
  grown ((items pr.ci.fence.checkRuns).filter (fun r => r.head != "" && r.head == pr.ci.head))

/-- `ChecksConcludedOnHead`. -/
def checksConcludedOnHead (pr : PR) : Bool := !(items (headRuns pr)).isEmpty

/-- `withoutDeletions`: the pushes themselves when none is a deletion. -/
def withoutDeletions (pushes : Slice Push) : Slice Push :=
  if (items pushes).any (fun p => commitZero p.sha) then some ((items pushes).filter (fun p => !commitZero p.sha))
  else pushes

/-- `CodeOnItsWay`. -/
def codeOnItsWay (pr : PR) : Bool :=
  !(items (pathFrom (withoutDeletions pr.pushes) pr.ci.head true)).isEmpty

/-- `record.PullRequest.ReviewForward`, returning the clean and pending source heads in order.
Only an unanswered observation that was not issued to carry approval can defer setting it aside. -/
def reviewForward (pr : PR) : String × String :=
  match pr.forwardRead with
  | none => ("", "")
  | some read =>
    if pr.base == "" || read.baseBranch != pr.base || read.head != pr.ci.head ||
        read.repo != pr.repo || read.number != pr.number || read.task != pr.task || read.fromHead == "" then
      ("", "")
    else if read.clean && read.hasAnswer then (read.fromHead, "")
    else if !read.carry && !read.hasAnswer then ("", read.fromHead)
    else ("", "")

/-- `ApprovalStands`. -/
def approvalStands (pr : PR) (reviewed : String) : Bool :=
  let cleanFrom := (reviewForward pr).1
  reviewed != "" && (reviewed == pr.ci.head || reviewed == cleanFrom) && !codeOnItsWay pr

/-- `ApprovalSetAside`. -/
def approvalSetAside (pr : PR) (reviewed : String) : Bool :=
  let forward := reviewForward pr
  reviewed != "" && reviewed != pr.ci.head && reviewed != forward.1 && reviewed != forward.2 && !codeOnItsWay pr

/-- `HeadPushKnown`. -/
def headPushKnown (pr : PR) (head : String) : Bool := (items pr.pushes).any (fun p => p.sha == head)

/-- `RepeatedClose`. -/
def repeatedClose (pr : PR) (observed : Time) : Bool :=
  pr.state == stateClosed && !decide (observed > pr.headUpdatedAt)

/-- `SynchronizeNeedsHeadRead`. -/
def synchronizeNeedsHeadRead (pr : PR) (move : Named) : Bool :=
  pr.state == stateOpen && move.before != "" && move.sha != "" && move.before != pr.ci.head &&
    !isZero move.time && !decide (move.time < pr.headUpdatedAt)

end Classify
