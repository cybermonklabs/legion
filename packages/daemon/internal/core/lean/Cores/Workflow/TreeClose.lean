namespace Workflow

/-- Go's `TreeCloseOf` (`internal/core/workflow/tree_close.go:22-30`): an open retro takes precedence
 over an open production check. -/
def treeCloseOf (retroOpen checkOpen : Bool) : String :=
  if retroOpen then "after_retros" else if checkOpen then "after_checks" else "now"

/-- Go's `ChildRequestOf` (`internal/core/workflow/tree_close.go:43-48`): a child starts in its existing
 tree, reopening it if it is closed. -/
def childRequestOf (treeLive : Bool) : String :=
  if treeLive then "in_tree" else "reopens_tree"

example : treeCloseOf false false = "now" ∧ treeCloseOf false true = "after_checks" ∧
    treeCloseOf true false = "after_retros" ∧ treeCloseOf true true = "after_retros" := by decide

example : childRequestOf true = "in_tree" ∧ childRequestOf false = "reopens_tree" := by decide

end Workflow
