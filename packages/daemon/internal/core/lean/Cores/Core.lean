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
def NoticeBound : Bound := "notice"

def workflowNoticeSubject (issue task : String) := "workflow:" ++ issue ++ "/" ++ task
def deliveryNoticeSubject (agent notice : String) := "delivery:" ++ agent ++ "/" ++ notice

example : workflowNoticeSubject "LEG-7" "a" = "workflow:LEG-7/a" := by decide
example : deliveryNoticeSubject "agent" "notice" = "delivery:agent/notice" := by decide

theorem workflowNoticeSubject_slash_collision :
    ("A/B" : String) ≠ "A" ∧ ("c" : String) ≠ "B/c" ∧
      workflowNoticeSubject "A/B" "c" = workflowNoticeSubject "A" "B/c" := by
  decide

/-- info: 'Core.workflowNoticeSubject_slash_collision' depends on axioms: [propext] -/
#guard_msgs in #print axioms workflowNoticeSubject_slash_collision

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
def Woken : Outcome := "woken"
def Task : Outcome := "task"
def News : Outcome := "news"
def NewWait : Outcome := "new_wait"
def Saved : Outcome := "saved"

/-- `core.ValidOutcome`: notice and unknown kinds have no Close outcome. -/
def validOutcome (kind : String) (outcome : Outcome) : Bool :=
  if kind == "start" || kind == "deliver" then outcome == Started
  else if kind == "step" then outcome == Delivered || outcome == Advanced
  else if kind == "wait" then
    outcome == Woken || outcome == Task || outcome == News || outcome == NewWait
  else if kind == "save" then outcome == Saved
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

def TaskStopped : Withdrawal := "task_stopped"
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
