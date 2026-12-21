/-!
# `Close.Types`: the values `record.CloseWaitOf` reads and answers

Each structure copies the Go struct of `internal/record` or `internal/dispatch` it is named after,
with the fields `CloseWaitOf` reads, in the order Go declares them. A field the close reads nothing
of is left out; the comparison's generator gives every Go field a value, the left-out ones too, so
a read of one would show as a disagreement. A Go `int` and `int64` is an `Int64`, a `uint64` a
`UInt64`, a pointer an `Option`, and a `time.Time` a `Time`.

Two fields are not Go's layout:

* `CheckRead.answer` is the answer as Go's `json.Unmarshal` decodes `CheckRead.Answer` into a
  `record.CheckReadAnswer`, and `none` where `Answer` is empty or does not decode. The JSON decoding
  is Go's, and nothing here proves it.
* `DocumentBlock.attributes` is Go's `map[string]string` as a list of its entries sorted by name:
  a map holds each name once, and `sameCheckBlock` reads it by name alone.

`CloseFacts.renames` is `ghrepo.Renames` as its pairs (`Renames.Pairs`), each side as
`Repository.String` writes it.
-/

namespace Close

/-- Go's `time.Time` as `t.Unix()` and `t.Nanosecond()`. -/
structure Time where
  sec : Int64
  nsec : Int64
  deriving DecidableEq, Repr

/-- Go's zero `time.Time`, January 1 of year 1, UTC: what `IsZero` answers true of. -/
def Time.zero : Time := ⟨-62135596800, 0⟩

instance : Inhabited Time := ⟨Time.zero⟩

def Time.isZero (t : Time) : Bool := t.sec == -62135596800 && t.nsec == 0

/-- Go's `t.After(u)`. -/
def Time.after (t u : Time) : Bool := u.sec < t.sec || (t.sec == u.sec && u.nsec < t.nsec)

/-- `record.Merge`. -/
structure Merge where
  number : Int64
  head : String
  sha : String
  base : String
  repo : String
  mergedAt : Time
  deriving DecidableEq, Repr, Inhabited

/-- `Merge.Merged`: the snapshot names the pull request that merged. -/
def Merge.merged (m : Merge) : Bool := 0 < m.number

/-- One pair of `ghrepo.Renames`: the repository as it was and the one it moved to. -/
structure Rename where
  «from» : String
  to : String
  deriving DecidableEq, Repr, Inhabited

/-- `dispatch.CheckBasis`, without `PullRequest`. -/
structure CheckBasis where
  kind : String
  repo : String
  commit : String
  branch : String
  mergeCommit : String
  merged : Bool
  deriving DecidableEq, Repr, Inhabited

/-- `dispatch.PassStandsSubject`. -/
structure PassStandsSubject where
  basis : CheckBasis
  answer : String
  reason : String
  results : List String
  deriving DecidableEq, Repr, Inhabited

/-- `dispatch.PassStands`, without `Deploy`. -/
structure PassStands where
  answer : String
  reason : String
  subjects : List PassStandsSubject
  results : List String
  commit : String
  deriving DecidableEq, Repr, Inhabited

/-- `dispatch.CheckBlock`, without `ArtifactID`, `CICheck`, `Subject`, `Program` and
`ComparedNothing`. -/
structure CheckBlock where
  blockID : String
  «when» : String
  branches : List String
  ciRepo : String
  comparedWith : List CheckBasis
  passStands : PassStands
  deriving DecidableEq, Repr, Inhabited

/-- One entry of `dispatch.DocumentBlock.Attributes`. -/
structure Attribute where
  name : String
  value : String
  deriving DecidableEq, Repr, Inhabited

/-- `dispatch.DocumentBlock`. -/
structure DocumentBlock where
  id : String
  type : String
  attributes : List Attribute
  text : String
  deriving DecidableEq, Repr, Inhabited

/-- `record.CheckApproval`. -/
structure CheckApproval where
  version : Int64
  approved : List DocumentBlock
  current : List DocumentBlock
  deriving DecidableEq, Repr, Inhabited

/-- `record.MergeAncestry`. -/
structure MergeAncestry where
  repo : String
  base : String
  recordedMerge : String
  basisMerge : String
  deriving DecidableEq, Repr, Inhabited

/-- `record.CheckReadAnswer`, without `Children`: `results` is `Results.Checks` and `atMergeHead`
is `AtMergeHead.Checks`, `none` where `AtMergeHead` is nil. -/
structure CheckReadAnswer where
  results : List CheckBlock
  atMergeHead : Option (List CheckBlock)
  approval : Option CheckApproval
  mergeAncestry : List MergeAncestry
  deriving DecidableEq, Repr, Inhabited

/-- `record.CheckRead`, without `Issue`, `Generation` and `RecordedAt`; `answer` is Go's decode of
`Answer` (the module's doc). -/
structure CheckRead where
  readAt : Time
  failure : String
  answer : Option CheckReadAnswer
  deriving DecidableEq, Repr, Inhabited

/-- `record.HeldPullRequest`. -/
structure HeldPullRequest where
  repo : String
  number : Int64
  hold : String
  deriving DecidableEq, Repr, Inhabited

/-- `record.ProductionCheck`, with the fields the production term reads: `Number`, `MergeSHA`,
`ClosedAt`, `Outcome` and `Generation`. -/
structure ProductionCheck where
  number : Int64
  mergeSHA : String
  closedAt : Option Time
  outcome : String
  generation : UInt64
  deriving DecidableEq, Repr, Inhabited

/-- `record.Defect`, with the fields the close reads: `ID`, `Kind`, `MergedAt` and `WithdrawnAt`. -/
structure Defect where
  id : Int64
  kind : String
  mergedAt : Option Time
  withdrawnAt : Option Time
  deriving DecidableEq, Repr, Inhabited

/-- `Defect.Open`: no withdrawal ended it and no merged change carried it. -/
def Defect.isOpen (d : Defect) : Bool := d.withdrawnAt.isNone && d.mergedAt.isNone

/-- `record.CloseFacts`: every field, in Go's order. -/
structure CloseFacts where
  repo : String
  merge : Merge
  merges : List Merge
  renames : List Rename
  entered : Time
  beneath : List String
  openChildren : List String
  pullRequests : List HeldPullRequest
  read : Option CheckRead
  generation : UInt64
  production : List ProductionCheck
  productionOn : Bool
  defects : List Defect
  openChange : Bool
  deriving DecidableEq, Repr, Inhabited

/-- `record.CheckWait`. -/
structure CheckWait where
  check : String
  state : String
  answer : String
  reason : String
  result : String
  commit : String
  deriving DecidableEq, Repr, Inhabited

/-- `record.CloseWait`. -/
structure CloseWait where
  beneath : List String
  openChildren : List String
  pullRequests : List HeldPullRequest
  checks : List CheckWait
  unapproved : Bool
  unread : Bool
  production : String
  defects : List String
  requests : List String
  openChange : Bool
  deriving DecidableEq, Repr, Inhabited

/-! ## Go's constants, as Dispatch and the record spell them -/

def PassStandsYes := "yes"
def PassStandsNo := "no"
def PassStandsUnknown := "unknown"

def ReasonFail := "fail"
def ReasonNoResult := "no_result"
def ReasonReadFailed := "read_failed"
def ReasonProgramNotNamed := "program_not_named"
def ReasonNoDeploy := "no_deploy"
def ReasonDeployNotMerged := "deploy_not_merged"
def ReasonNoResultFromDeploy := "no_result_from_deploy"
def ReasonNotYetDue := "not_yet_due"

def BasisNamed := "named"
def BasisBranch := "branch"

def CheckBeforeMerge := "before_merge"
def CheckAfterMerge := "after_merge"
def CheckDefaultBranch := "default_branch"

def CheckStatePass := "pass"
def CheckStateFail := "fail"
def CheckStateNoResult := "no_result"
def CheckStateUnknown := "unknown"

def ProductionAwaitingChange := "awaiting_change"
def ProductionOpening := "opening"
def ProductionOpen := "open"
def ProductionNotRun := "not_run"
def ProductionDefect := "defect"

def CheckRecorded := "recorded"
def CheckDefect := "defect"

def DefectKindCheck := "check"
def DefectKindProduction := "production"
def DefectKindRequest := "request"

def CheckBlockType := "check"
def CheckSubjectAttribute := "subject"
def CheckProgramAttribute := "program"

end Close
