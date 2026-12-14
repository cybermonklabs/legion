import Cores.Core

private def allowed : List (String × Core.Outcome) :=
  [("start", "started"), ("deliver", "started"), ("step", "delivered"),
   ("step", "advanced"), ("wait", "woken"), ("wait", "task"), ("wait", "news"),
   ("wait", "new_wait"), ("save", "saved")]

example :
    (["start", "deliver", "step", "wait", "save", "notice", "", "other"] : List String).all
      (fun kind => (["started", "delivered", "advanced", "woken", "task", "news",
        "new_wait", "saved", "", "other"] : List Core.Outcome).all
        (fun outcome => Core.validOutcome kind outcome == allowed.contains (kind, outcome))) = true := by
  decide
