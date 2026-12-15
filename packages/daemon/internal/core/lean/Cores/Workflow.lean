import Cores.Workflow.Types
import Cores.Workflow.Codec
import Cores.Workflow.Words
import Cores.Workflow.Step
import Cores.Workflow.Link
import Cores.Workflow.ProofsBase
import Cores.Workflow.Proofs
import Cores.Workflow.SettleRules
import Cores.Workflow.AwaitAgentRepeat
import Cores.Workflow.Faults.AwaitAgentRetakes
import Cores.Workflow.SettlePasses
import Cores.Workflow.C5
import Cores.Workflow.PullRequestMergeWitness
import Cores.Workflow.Witnesses.Restated
import Cores.Workflow.Witnesses.ReturnSettle
import Cores.Workflow.Faults.L15
import Cores.Workflow.Faults.RefusalReceipt
import Cores.Workflow.Faults.AttestingPass
import Cores.Workflow.Faults.ResetAllocator
import Cores.Workflow.Faults.AttestingPassThrough
import Cores.Workflow.Faults.AttestingSilent
import Cores.Workflow.Faults.AttestingMoves
import Cores.Workflow.Faults.AttestingFail
import Cores.Workflow.Faults.AttestingReviewGate
import Cores.Workflow.Faults.AttestingApprovalRefused
import Cores.Workflow.Faults.OpenTwice
import Cores.Workflow.Faults.CloseEarly
import Cores.Workflow.Faults.MootAnyBy
import Cores.Workflow.Faults.WorkPointCloses
import Cores.Workflow.Faults.StartPointClosesOther
import Cores.Workflow.Faults.StartMootUnwithdrawn
import Cores.Workflow.Faults.MootUnentered
import Cores.Workflow.Faults.SettleStartOpens
import Cores.Workflow.Faults.AwaitAgentAgain
import Cores.Workflow.Faults.RunEndLeavesOwed
import Cores.Workflow.C5Settle
import Cores.Workflow.Faults.ReleaseKeepsOwed
import Cores.Workflow.C5Answers
import Cores.Workflow.Faults.SilentAnswers
import Cores.Workflow.Faults.AwaitDropsOwed
import Cores.Workflow.Faults.OweAgain
import Cores.Workflow.Faults.OpenOnResend
import Cores.Workflow.Faults.ReturnOweFailure
import Cores.Workflow.Faults.RestartMoots
import Cores.Workflow.Faults.SettleStartRetro
import Cores.Workflow.Faults.RunEndOwnEnds
import Cores.Workflow.Faults.SettleReleaseFirst
import Cores.Workflow.Faults.SettleLeavesComplete
import Cores.Workflow.Faults.Compare
import Cores.Workflow.Faults.SettleGateFaults
import Cores.Workflow.Witnesses.StationaryMove
import Cores.Workflow.Faults.RoundStuckOpened
import Cores.Workflow.Faults.AttestNamesOnly
import Cores.Workflow.Rows.FailedFix
import Cores.Workflow.Faults.FailedFixUncounted
import Cores.Workflow.Faults.FailedFixCountsAll
import Cores.Workflow.Rows.ReturnRule
import Cores.Workflow.Faults.ReviewModelSol
import Cores.Workflow.Rows.HeadFailed
import Cores.Workflow.Rows.ChangeGuard
import Cores.Workflow.Rows.ReturnWhole
import Cores.Workflow.Rows.PlanContract
import Cores.Workflow.Rows.HeadFailedArms
import Cores.Workflow.Faults.ReviewHeadFailedSol
import Cores.Workflow.Faults.ReviewReturnSol
import Cores.Workflow.Faults.ReviewReturnRecipientsSol
import Cores.Workflow.Faults.ReviewReturnRefused
import Cores.Workflow.Rows.HeadFailedWhole
import Cores.Workflow.Faults.ReviewHeadFailedRefused
import Cores.Workflow.Faults.HeadFailedIgnored
import Cores.Workflow.Faults.WaitingHoldsChange

/-!
# The workflow core's copy, its proofs and its planted faults

`lake build Cores.Workflow` builds every module of the entry `step-workflow`: the copy, its codec,
its link, the theorems with their axioms checks, and the planted faults with their refutations.
-/
