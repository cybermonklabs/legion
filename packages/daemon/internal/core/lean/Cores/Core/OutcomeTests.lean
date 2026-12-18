import Cores.Core

/-- The work outcomes `core.ValidOutcome` accepts. `deliver`, `wait` and `save`, and the outcomes
`woken`, `task`, `news`, `new_wait` and `saved`, stay among the kinds and outcomes tried below, so
the copy is checked to refuse them as the Go does since LEGION removed them (93cf0dc0, 71c705ae;
`outcome_test.go`, `TestValidOutcomeByKind`). S3 adds R7's row of the comparison: `comparison` ends `answered`.
`review_wait` and `decided` stay among those tried, refused: LEGION made the round the one obligation of a waiting round
(2026-12-18 07:39Z), so no core opens a `review_wait`. -/
private def allowed : List (String × Core.Outcome) :=
  [("start", "started"), ("step", "delivered"), ("step", "advanced"), ("comparison", "answered")]

example :
    (["start", "deliver", "step", "wait", "save", "notice", "review_wait", "comparison", "", "other"] :
        List String).all
      (fun kind => (["started", "delivered", "advanced", "woken", "task", "news",
        "new_wait", "saved", "decided", "answered", "", "other"] : List Core.Outcome).all
        (fun outcome => Core.validOutcome kind outcome == allowed.contains (kind, outcome))) = true := by
  decide
