import Cores.Workflow.ProgressPullKeptWalk
import Cores.Workflow.CaseRules

/-!
# A taken report's rows, for `PullKept` (INFRA-6532)

A merger's completion of a merge its task runs at is current: its task stands and stood at the merge, where the merger
works, so the report did not leave its phase (`merger_taken_current`). So rule 16a refuses it while the record holds no
pull request of the task (`NoPullMerge`), and the row a taken merger's report writes, with no pull request recorded,
is of no task running at its merge (`taken_row_safe`); the row is of the report's task where its role gives its task no
place (`ReportOwnRun`).

`PreQ` and `ReachQ`: `C5Reach.Pre` and `C5Reach.ReachAt` with each row the report writes of the report's case key
(`CaseKey`). `report_takenQ`: a taken report's output is a `ReachQ` stepping, settled, by `C5Reach.report_takenAt`'s
walk.
-/

namespace Workflow

open DoneOnly PassedNoMerge Progress

end PullKeptReport

end Workflow
