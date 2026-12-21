import Cores.Workflow.Step

namespace Workflow

/-- The one staged exception to workflow progress: the root still lingers. Here a current report can
be refused as `TREE_LINGERING` and the settle can end its open run without owing the next start.
An ordinary task dependency and stopping a task are separate runtime decisions, not linger. -/
def StagedLinger (s : State) : Prop := s.lingers = true

end Workflow
