import Cores.Core

/-- The work outcomes `core.ValidOutcome` accepts. `save` and `saved` stay among the kinds and
outcomes tried below, so the copy is checked to refuse them as the Go does since LEGION removed the
Saved outcome (93cf0dc0, `outcome_test.go`, `TestValidOutcomeByKind`). -/
private def allowed : List (String × Core.Outcome) :=
  [("start", "started"), ("deliver", "started"), ("step", "delivered"),
   ("step", "advanced"), ("wait", "woken"), ("wait", "task"), ("wait", "news"),
   ("wait", "new_wait")]

example :
    (["start", "deliver", "step", "wait", "save", "notice", "", "other"] : List String).all
      (fun kind => (["started", "delivered", "advanced", "woken", "task", "news",
        "new_wait", "saved", "", "other"] : List Core.Outcome).all
        (fun outcome => Core.validOutcome kind outcome == allowed.contains (kind, outcome))) = true := by
  decide
