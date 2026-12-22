import Cores.Core

/-- The work outcomes `core.ValidOutcome` accepts. `deliver`, `wait` and `save`, and the outcomes
`woken`, `task`, `news`, `new_wait` and `saved`, stay among the kinds and outcomes tried below, so
the copy is checked to refuse them as the Go does since LEGION removed them (93cf0dc0, 71c705ae;
`outcome_test.go`, `TestValidOutcomeByKind`). -/
private def allowed : List (String × Core.Outcome) :=
  [("start", "started"), ("step", "delivered"), ("step", "advanced")]

example :
    (["start", "deliver", "step", "wait", "save", "notice", "", "other"] : List String).all
      (fun kind => (["started", "delivered", "advanced", "woken", "task", "news",
        "new_wait", "saved", "", "other"] : List Core.Outcome).all
        (fun outcome => Core.validOutcome kind outcome == allowed.contains (kind, outcome))) = true := by
  decide
