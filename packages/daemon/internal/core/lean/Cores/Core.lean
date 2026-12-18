/-!
# `Core`: the exact copy of `packages/daemon/internal/core`

Runner time, effect identities, the work-limit names, and the three effects through which a core
tells the composed step about its obligations: `Open`, `Close` and `Moot`. Each Go type is a Lean
abbreviation of the same width, and each Go struct a structure with its fields in the same order.
-/

namespace Core

/-- `core.Time`: the runner's monotone time in milliseconds. -/
abbrev Time := Int64

/-- `core.EffectID`: names one effect; 0 names none. -/
abbrev EffectID := Int64

/-- `core.Bound`: the name of an obligation's work limit. -/
abbrev Bound := String

def StartBound : Bound := "start"
def DeliverBound : Bound := "deliver"
/-- S3: R7's row "a review round waits on GitHub's merge state", 30 minutes, the issue's architect: the work limit the
round's obligation (site ii's round effect) names where the round waits on GitHub (LEGION 2026-12-17 23:05Z, N1; and
2026-12-18 07:39Z: the round is the one obligation of a waiting round). -/
def ReviewWaitBound : Bound := "review_wait"
/-- S3 (Q4): the comparison of a forward merge has no answer yet, R7's row-3 limit, a row of its own. -/
def ComparisonBound : Bound := "comparison"

/--
`core.Open`: creates the obligation (kind, subject, episode), owed by `owner`. Its work limit is
the bound `workLimit` when `until` is 0, and ends at `until` otherwise.
-/
structure Open where
  kind : String
  subject : String
  episode : Int64
  owner : String
  workLimit : Bound
  «until» : Time
  deriving DecidableEq, Repr, Inhabited

/-- `core.Outcome`: the work that ends an obligation. -/
abbrev Outcome := String

def Started : Outcome := "started"
def Delivered : Outcome := "delivered"
def Advanced : Outcome := "advanced"
/-- S3: a read of the comparison answered. -/
def Answered : Outcome := "answered"

/-- `core.ValidOutcome`: the kinds the workflow core opens, `start`, `step`, and since S3 `comparison`; notice,
`deliver`, `wait` and unknown kinds have no Close outcome. -/
def validOutcome (kind : String) (outcome : Outcome) : Bool :=
  if kind == "start" then outcome == Started
  else if kind == "step" then outcome == Delivered || outcome == Advanced
  else if kind == "comparison" then outcome == Answered
  else false

/-- `core.Close`: ends the obligation (kind, subject, episode) at its work outcome. -/
structure Close where
  kind : String
  subject : String
  episode : Int64
  outcome : Outcome
  deriving DecidableEq, Repr, Inhabited

/-- `core.Withdrawal`: why a producer withdrew an obligation. -/
abbrev Withdrawal := String

def EntrySuperseded : Withdrawal := "entry_superseded"
def TaskWithdrawn : Withdrawal := "task_withdrawn"
def NoLongerWanted : Withdrawal := "no_longer_wanted"
def Backlog : Withdrawal := "backlog"
def ProjectPause : Withdrawal := "project_pause"
def RunEnd : Withdrawal := "run_end"
def NothingToTell : Withdrawal := "nothing_to_tell"

/-- `core.Moot`: ends the obligation (kind, subject, episode); `by_` names the withdrawal. -/
structure Moot where
  kind : String
  subject : String
  episode : Int64
  by_ : Withdrawal
  deriving DecidableEq, Repr, Inhabited

end Core
