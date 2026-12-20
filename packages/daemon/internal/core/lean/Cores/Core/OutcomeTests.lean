import Cores.Core

/-- The work outcomes `core.ValidOutcome` accepts. `deliver`, `wait` and `save`, and the outcomes
`woken`, `task`, `news`, `new_wait` and `saved`, stay among the kinds and outcomes tried below, so
the copy is checked to refuse them as the Go does since LEGION removed them (93cf0dc0, 71c705ae;
`outcome_test.go`, `TestValidOutcomeByKind`). `review_wait` and `decided` stay among those tried, refused: LEGION made
the round the one obligation of a waiting round (2026-12-18 07:39Z), so no core opens a `review_wait`; `comparison`
too, refused: the comparison of a forward merge is gone (INFRA-3570 spec v117, R13, the owner's answer to D7). `round`
takes `answered` alone: the reviewer's next report closes the round obligation the composed route opened on the core's
round effect (INFRA-6532 spec R7 revised 2026-12-19, LEGION 2026-12-19 07:21:25Z); its other ends are moots. -/
private def allowed : List (String × Core.Outcome) :=
  [("start", "started"), ("step", "delivered"), ("step", "advanced"), ("round", "answered")]

example :
    (["start", "deliver", "step", "wait", "save", "notice", "review_wait", "comparison", "round", "", "other"] :
        List String).all
      (fun kind => (["started", "delivered", "advanced", "woken", "task", "news",
        "new_wait", "saved", "decided", "answered", "", "other"] : List Core.Outcome).all
        (fun outcome => Core.validOutcome kind outcome == allowed.contains (kind, outcome))) = true := by
  decide
