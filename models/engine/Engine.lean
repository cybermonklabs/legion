import Engine.Ownership
import Engine.Witness
import Engine.Stalls
import Engine.TimerWitness
import Engine.RulesV3
import Engine.RulesV4
import Engine.ChargedProgress
import Engine.Recovery
import Engine.IssueRun

#print axioms Engine.singleOwnership
#print axioms Engine.progressFalse
#print axioms Engine.progressWithObligations
#print axioms Engine.stalledRunAnswers
#print axioms Engine.stalledRunNeverDoneOrTold
#print axioms Engine.unpublishedChangeFailsFairness
#print axioms Engine.checkedCloseCanCommit
#print axioms Engine.staleCheckRequiresRefusal
#print axioms Engine.refusedArchitectCanRetry
#print axioms Engine.creationOrderAllowsAdmission
#print axioms Engine.matchingStatusCanHideUnreadEvent
#print axioms Engine.gapReadRecoversCurrentStatus
#print axioms Engine.wantedWorkerCanStayUnstarted
#print axioms Engine.unchangedPlanCanHoldWorker
#print axioms Engine.openChildCanHoldParent
#print axioms Engine.watchdogSingleOwnership
#print axioms Engine.keepRunningPrefix
#print axioms Engine.keptWorkerStartsCycle
#print axioms Engine.keptWorkerCycle
#print axioms Engine.keptWorkerNeverResolves
#print axioms Engine.stalledNoticeControls
#print axioms Engine.V3.grantPrecedesFirstTurn
#print axioms Engine.V3.staleAdmissionAndSessionRejected
#print axioms Engine.V3.stableWorkRequestControls
#print axioms Engine.V3.slotAndEarlyAnswerControls
#print axioms Engine.V4.workerExtensionControls
#print axioms Engine.V4.unboundedBackwardsCycle
#print axioms Engine.V4.backwardAskDoesNotRefuseMove
#print axioms Engine.V4.freshWorkCycle
#print axioms Engine.V4.freshWorkNeverResolves
#print axioms Engine.Charged.unresolvedEventuallyDue
#print axioms Engine.Charged.replayAndRefusalControls
#print axioms Engine.Charged.refusedCloseCounterControl
#print axioms Engine.Charged.unchargedResetControl
#print axioms Engine.Charged.emptyEndPreservesDeadline
#print axioms Engine.Charged.architectRecoveryControls
#print axioms Engine.Charged.droppingDeadlineWithSessionFailsP1
#print axioms Engine.Charged.unresolvedRunUsesChargedCounter
#print axioms Engine.Charged.p1ForIssueRun
#print axioms Engine.Charged.doneWitness
#print axioms Engine.Charged.askWitness
#print axioms Engine.Charged.quietAskWitness
#print axioms Engine.Charged.quietForeverControl
#print axioms Engine.Charged.p1ForAdmission
#print axioms Engine.Charged.stopWritesAuthorizedReceipt
#print axioms Engine.Charged.namedPersonAskWitness
#print axioms Engine.Charged.earlierEpochOutcomesDoNotCount
