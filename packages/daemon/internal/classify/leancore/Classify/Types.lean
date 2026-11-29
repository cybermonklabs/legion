/-!
The record types of the classify head-and-settlement fold, as the Go package
`packages/daemon/internal/record` declares them: every field the fold reads or writes.

* A Go slice is a `Slice`: `none` is a nil slice and `some xs` a non-nil one holding `xs`, so the
  Lean code makes nil and empty slices exactly where the Go code does (a fence never settled,
  `CheckRuns == nil`, is not an empty fence, and the store and the tests tell the two apart).
* A Go `time.Time` is `Time`, nanoseconds since the Unix epoch; Go's zero time (year 1) is
  `zeroTime`, which `isZeroTime` tests, and it orders before every other time as in Go.
* A Go `string` is a Lean `String`. Go orders strings by their bytes and Lean by their code points;
  the two orders agree on valid UTF-8, which every string here is (they come from JSON and from
  Postgres text columns).
* GitHub's merge verdict (`Mergeability` .. `StateReadAt`) moves as one group in the fold
  (`advance` clears it, `replayRun` keeps or restores it), so it is one structure, `Verdict`.
-/
namespace Classify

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

abbrev Time := Int

def zeroTime : Time := -62135596800 * 1000000000

def isZeroTime (t : Time) : Bool := t == zeroTime

structure AttemptRun where
  name : String
  id : Int
  head : String := ""
  conclusion : String := ""
  githubConclusion : String := ""
  deriving DecidableEq, Repr, Inhabited

def runSucceeded := "succeeded"
def runSkipped := "skipped"
def runFailed := "failed"
def runCancelled := "cancelled"

structure CommitStatus where
  context : String
  state : String
  createdAt : Time := zeroTime
  head : String := ""
  deriving DecidableEq, Repr, Inhabited

/-- `record.CommitStatus.StampedWith`. -/
def stampedWith (s : CommitStatus) (head : String) : Bool := s.head != "" && s.head == head

/-- `record.ClassifiedPush`. -/
structure Push where
  sha : String
  before : String := ""
  byReviewApp : Bool := false
  sender : String := ""
  deriving DecidableEq, Repr, Inhabited

structure Move where
  before : String
  sha : String
  pushed : Bool := false
  repeats : Slice Push := none
  deriving DecidableEq, Repr, Inhabited

structure Named where
  before : String
  sha : String
  sender : String
  clock : Time := zeroTime
  deriving DecidableEq, Repr, Inhabited

structure Settlement where
  head : String
  checkRuns : Slice AttemptRun := none
  generation : Int := 0
  snapshot : String := ""
  failing : Slice String := none
  cancelled : Slice String := none
  statuses : Slice CommitStatus := none
  deriving DecidableEq, Repr, Inhabited

/-- `Mergeability`, `MergeState`, `ReviewsRequested`, `HeadChecks`, `NullMergeableReads`,
`NullMergeableSince`, `EvidenceReadAt` and `StateReadAt`: the default is "no read". -/
structure Verdict where
  mergeability : String := ""
  mergeState : String := ""
  reviewsRequested : Option Int := none
  headChecks : String := ""
  nullMergeableReads : Int := 0
  nullMergeableSince : Time := zeroTime
  evidenceReadAt : Time := zeroTime
  stateReadAt : Time := zeroTime
  deriving DecidableEq, Repr, Inhabited

structure Judgement where
  headSHA : String
  checkedHead : String := ""
  failing : Slice String := none
  cancelled : Slice String := none
  checkRuns : Slice AttemptRun := none
  generation : Int := 0
  snapshot : String := ""
  statuses : Slice CommitStatus := none
  moves : Slice Move := none
  verdict : Verdict := {}
  deriving DecidableEq, Repr, Inhabited

structure RunStep where
  head : String := ""
  before : String := ""
  sender : String := ""
  syncedAt : Time := zeroTime
  settlement : Option Settlement := none
  reopened : Bool := false
  deriving DecidableEq, Repr, Inhabited

structure HeadRun where
  anchor : Judgement
  pushes : Slice Push := none
  names : Slice Named := none
  since : Time := zeroTime
  settled : Slice Settlement := none
  steps : Slice RunStep := none
  deriving DecidableEq, Repr, Inhabited

/-- The part of `record.PullRequest` the fold reads or writes. `headUpdatedAt` is read only. -/
structure PR where
  headSHA : String := ""
  headUpdatedAt : Time := zeroTime
  checkedHead : String := ""
  failing : Slice String := none
  cancelled : Slice String := none
  checkRuns : Slice AttemptRun := none
  generation : Int := 0
  snapshot : String := ""
  statuses : Slice CommitStatus := none
  settledHeads : Slice Settlement := none
  pushes : Slice Push := none
  moves : Slice Move := none
  run : Option HeadRun := none
  verdict : Verdict := {}
  deriving DecidableEq, Repr, Inhabited

/-- `classify.SettlementCandidate`. -/
structure Candidate where
  head : String := ""
  checkRuns : Slice AttemptRun := none
  generation : Int := 0
  snapshot : String := ""
  failing : Slice String := none
  cancelled : Slice String := none
  statuses : Slice CommitStatus := none
  deriving DecidableEq, Repr, Inhabited

/-- `classify.Arrival`: `clock` is Go's `At`. -/
structure Arrival where
  before : String := ""
  sender : String := ""
  clock : Time := zeroTime
  since : Time := zeroTime
  deriving DecidableEq, Repr, Inhabited

/-- `classify.Dropped`. -/
structure Dropped where
  waiting : Slice Push := none
  repeated : Option Push := none
  copied : Option Push := none
  deriving DecidableEq, Repr, Inhabited

/-- `classify.CiOutcome`. -/
structure CiOutcome where
  failing : Slice String := none
  cancelled : Slice String := none
  deriving DecidableEq, Repr, Inhabited

inductive AttemptSetOrder where
  | newer | equal | older | mixed
  deriving DecidableEq, Repr, Inhabited

inductive Classification where
  | stale | duplicate | conflict | newer | statusesOnly
  deriving DecidableEq, Repr, Inhabited

def Classification.toString : Classification → String
  | .stale => "stale"
  | .duplicate => "duplicate"
  | .conflict => "conflict"
  | .newer => "newer"
  | .statusesOnly => "statuses-only"

def AttemptSetOrder.toString : AttemptSetOrder → String
  | .newer => "newer"
  | .equal => "equal"
  | .older => "older"
  | .mixed => "mixed"

def maxMoves : Nat := 32
def maxWaitingPushes : Nat := 16
def maxRepeats : Nat := maxWaitingPushes
def maxCopies : Nat := maxRepeats + 1
def maxSettledHeads : Nat := 16
def maxRunSteps : Nat := 32
def maxTiedOrders : Nat := 4096

/-- `record.NoCommit`. -/
def noCommit : String := "0000000000000000000000000000000000000000"

end Classify
