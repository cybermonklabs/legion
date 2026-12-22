import Engine.Ownership
import Engine.Witness
import Engine.Stalls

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
