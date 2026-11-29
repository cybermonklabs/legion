import Classify.Types

/-!
The CI settlement half of the fold: `attempts.go` and `settlement.go`, and the settlement
functions of `decisions.go` and `run.go` (`SettlementFor`, `withFence`, `fenceEntry`,
`rememberSettled`, `ApplySettlement`, `settle`). Each definition names the Go function it is.
-/
namespace Classify

/-! ### Association lists: the Go maps of the fold. A Go map assignment replaces the value of
its key; iteration order never decides an answer (every map read here is a lookup, and every
list built from a map is sorted by its unique key). -/

def amapSet {κ ν : Type} [BEq κ] (m : List (κ × ν)) (k : κ) (v : ν) : List (κ × ν) :=
  if m.any (fun e => e.1 == k) then m.map (fun e => if e.1 == k then (k, v) else e) else m ++ [(k, v)]

def amapErase {κ ν : Type} [BEq κ] (m : List (κ × ν)) (k : κ) : List (κ × ν) :=
  m.filter (fun e => !(e.1 == k))

/-- `xs` with each element's index, from 0. -/
def withIdx {α : Type} (xs : List α) : List (Nat × α) := (List.range xs.length).zip xs

/-- Go's `a < b` on strings (byte order, which is code-point order on valid UTF-8). -/
@[inline] def strLt (a b : String) : Bool := decide (a < b)

/-- `CompareAttemptSets`. -/
def compareAttemptSets (stored incoming : Slice AttemptRun) : AttemptSetOrder :=
  let known : List (String × Int) := (items stored).foldl (fun m r => amapSet m r.name r.id) []
  let hl := (items incoming).foldl (fun (acc : Bool × Bool) run =>
    match known.lookup run.name with
    | none => (true, acc.2)
    | some sid => if run.id > sid then (true, acc.2) else if run.id < sid then (acc.1, true) else acc)
    (false, false)
  if hl.1 && hl.2 then .mixed else if hl.1 then .newer else if hl.2 then .older else .equal

/-- `mergeAttemptSets`: never nil (`make`). -/
def mergeAttemptSets (stored incoming : Slice AttemptRun) : Slice AttemptRun :=
  let merged := (items stored ++ items incoming).foldl (fun (m : List (String × AttemptRun)) run =>
    match m.lookup run.name with
    | some known => if run.id ≥ known.id then amapSet m run.name run else m
    | none => amapSet m run.name run) []
  some ((merged.map (·.2)).mergeSort (fun a b => !strLt b.name a.name))

/-- `stampedRuns`: never nil (`make`). -/
def stampedRuns (c : Candidate) : Slice AttemptRun :=
  some ((items c.checkRuns).map fun run =>
    let run := { run with head := c.head }
    if (items c.failing).contains run.name then { run with conclusion := runFailed }
    else if (items c.cancelled).contains run.name then { run with conclusion := runCancelled }
    else if run.conclusion != runSkipped then { run with conclusion := runSucceeded }
    else run)

/-- `statusNews`. -/
def statusNews (pr : PR) (c : Candidate) : Bool :=
  let kept : List (String × Time) :=
    (items pr.statuses).foldl (fun m s => if stampedWith s c.head then amapSet m s.context s.createdAt else m) []
  (items c.statuses).any fun s =>
    match kept.lookup s.context with
    | none => true
    | some t => decide (s.createdAt > t)

/-- `ClassifySettlement`. -/
def classifySettlement (pr : PR) (c : Candidate) : Classification :=
  match pr.checkRuns with
  | none => .newer
  | some fence =>
    let order := compareAttemptSets (some fence) c.checkRuns
    if order == .newer || order == .mixed || (order == .equal && decide (c.generation > pr.generation)) then .newer
    else if statusNews pr c then .statusesOnly
    else if order == .older || decide (c.generation < pr.generation) then .stale
    else if c.snapshot == pr.snapshot then .duplicate
    else .conflict

/-- `EffectiveOutcome`: both lists never nil (`make`). -/
def effectiveOutcome (pr : PR) (c : Candidate) : CiOutcome :=
  let reported := (items c.checkRuns).map (·.name) ++ items c.failing ++ items c.cancelled
  let kept (incoming stored : Slice String) : Slice String :=
    some (items incoming ++ (items stored).filter (fun n => !reported.contains n))
  { failing := kept c.failing pr.failing, cancelled := kept c.cancelled pr.cancelled }

/-- `mergedStatuses`: never nil (`make`). -/
def mergedStatuses (pr : PR) (c : Candidate) (classified : Classification) : Slice CommitStatus :=
  let byContext : List (String × CommitStatus) :=
    (items pr.statuses).foldl (fun m s => if stampedWith s c.head then amapSet m s.context s else m) []
  let byContext := (items c.statuses).foldl (fun m s =>
    match m.lookup s.context with
    | some kept =>
      if decide (kept.createdAt > s.createdAt) || (classified == .statusesOnly && kept.createdAt == s.createdAt) then m
      else amapSet m s.context { s with head := c.head }
    | none => amapSet m s.context { s with head := c.head }) byContext
  some ((byContext.map (·.2)).mergeSort (fun a b => !strLt b.context a.context))

/-- `concludedBy`: each list grown from nil (`var kept []string`). -/
def concludedBy (fence : Slice AttemptRun) (outcome : CiOutcome) : CiOutcome :=
  let decided : List (String × String) :=
    (items fence).foldl (fun m r => if r.conclusion != "" then amapSet m r.name r.conclusion else m) []
  let names (listed : Slice String) (conclusion : String) : Slice String :=
    let kept := (items listed).foldl (fun (kept : List String) name =>
      match decided.lookup name with
      | some got => if got != conclusion then kept else if kept.contains name then kept else kept ++ [name]
      | none => if kept.contains name then kept else kept ++ [name]) []
    grown ((items fence).foldl (fun kept r =>
      if r.conclusion == conclusion && !kept.contains r.name then kept ++ [r.name] else kept) kept)
  { failing := names outcome.failing runFailed, cancelled := names outcome.cancelled runCancelled }

/-- `withFence`: Failing and Cancelled never nil (`append([]string{}, ...)`), the rest as kept. -/
def withFence (pr : PR) (e : Settlement) : PR :=
  { pr with checkedHead := e.head, failing := some (items e.failing), cancelled := some (items e.cancelled),
            checkRuns := e.checkRuns, statuses := e.statuses, generation := e.generation, snapshot := e.snapshot }

/-- `fenceEntry`. -/
def fenceEntry (pr : PR) : Settlement :=
  { head := pr.checkedHead, checkRuns := pr.checkRuns, generation := pr.generation, snapshot := pr.snapshot,
    failing := pr.failing, cancelled := pr.cancelled, statuses := pr.statuses }

/-- `SettlementFor`. -/
def settlementFor (pr : PR) (c : Candidate) : PR × Bool :=
  if c.head != pr.headSHA then (pr, false)
  else if c.head == pr.checkedHead then (pr, true)
  else
    let remembered := (items pr.settledHeads).foldl (fun acc s => if s.head == c.head then s else acc)
      ({ head := c.head } : Settlement)
    (withFence pr remembered, true)

/-- `rememberSettled`: never nil. -/
def rememberSettled (settled : Slice Settlement) (pr : PR) : Slice Settlement :=
  let kept := (items settled).filter (fun e => e.head != pr.checkedHead)
  some (kept.drop (kept.length - (maxSettledHeads - 1)) ++ [fenceEntry pr])

/-- `ApplySettlement`. -/
def applySettlement (pr : PR) (c : Candidate) : PR × Bool :=
  let classified := classifySettlement pr c
  if classified == .statusesOnly && c.head == pr.checkedHead then
    ({ pr with statuses := mergedStatuses pr c .statusesOnly }, true)
  else if classified != .newer then (pr, false)
  else
    let fence := mergeAttemptSets pr.checkRuns (stampedRuns c)
    let outcome := concludedBy fence (effectiveOutcome pr c)
    let pr1 := { pr with checkRuns := fence }
    let pr2 := if c.head == pr1.checkedHead then
        { pr1 with generation := c.generation, snapshot := c.snapshot, statuses := mergedStatuses pr1 c .newer }
      else pr1
    ({ pr2 with failing := grown (items outcome.failing), cancelled := grown (items outcome.cancelled) }, true)

/-- `settle`. -/
def settle (pr : PR) (c : Candidate) : PR × Bool :=
  let sf := settlementFor pr c
  let stood := sf.1
  if !sf.2 then (pr, false)
  else
    let ap := applySettlement stood c
    if ap.2 then ({ ap.1 with settledHeads := rememberSettled ap.1.settledHeads ap.1 }, true)
    else if stood.checkedHead != pr.checkedHead && classifySettlement stood c != .stale then (stood, true)
    else (pr, false)

/-- `Settled`. -/
def settled (pr : PR) : Bool := pr.checkedHead != "" && pr.checkedHead == pr.headSHA

/-- `HeadRuns`: grown from nil. -/
def headRuns (pr : PR) : Slice AttemptRun :=
  grown ((items pr.checkRuns).filter (fun r => r.head != "" && r.head == pr.headSHA))

/-- `ChecksConcludedOnHead`. -/
def checksConcludedOnHead (pr : PR) : Bool := !(items (headRuns pr)).isEmpty

end Classify
