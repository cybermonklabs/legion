import Engine.ProgressV7
import Engine.ControlsV7
import Engine.WorkExchangeV7
import Engine.AdmissionV19
import Engine.V6Controls
import Engine.FleetAdmissionWitness
import Engine.TimedFleetWitness
import Engine.FleetNoStranding
import Engine.FleetAuthority
import Engine.RuleRunner

#print axioms Engine.V6.everyWriteUsesFactOwner
#print axioms Engine.V6.onlyAuthorizedCloseWritesDone
#print axioms Engine.V6.completeDeliveryCanClose
#print axioms Engine.V6.staleSubjectCannotClose
#print axioms Engine.V6.missingSubjectCannotClose
#print axioms Engine.V6.openOrIntermediateDeliveryCannotClose
#print axioms Engine.V6.pendingAttemptSettlesAfterReboot
#print axioms Engine.V6.pendingReceiptControls
#print axioms Engine.V6.crashAfterGrantControl
#print axioms Engine.V6.reportWhileArchitectAbsentControl
#print axioms Engine.V6.acceptingWaitDoesNotReleaseIssueSlot
#print axioms Engine.V7.noControllerObligation
#print axioms Engine.V7.projectsWorldStep
#print axioms Engine.V7.backoffIsCapped
#print axioms Engine.V7.r9A_personAnswerEnablesWake
#print axioms Engine.V7.r9B_noStrandingAtIssue
#print axioms Engine.V7.otherActivityDoesNotResetDeadline
#print axioms Engine.V7.silentArchitectReplacementEnabled
#print axioms Engine.V7.r9A_parentDutyReceivesDisposition
#print axioms Engine.V7.r9A_deliverToLiveArchitect
#print axioms Engine.V7.r9B_noReplacementDuringPersonWait
#print axioms Engine.V7.r9A_terminalRequestAnswered
#print axioms Engine.V7.r9B_refusedTerminalRequestLeavesArchitect
#print axioms Engine.V7.r9C_durableFinalRequestTerminates
#print axioms Engine.V7.rootFailureRetriesWithoutNotice
#print axioms Engine.V7.parentDutyMixedHolderAndRearms
#print axioms Engine.V7.mixedHolderRuleRemovalControl
#print axioms Engine.V7.personWaitAndWakeControl
#print axioms Engine.V7.finalRequestCommitAndRefusalControl
#print axioms Engine.V7.r9C_conditionalTermination
#print axioms Engine.V7.r9A_startAttemptDisposition
#print axioms Engine.V7.freshAttemptIsAvailable
#print axioms Engine.V7.r9A_durableWorkRequestAnswered
#print axioms Engine.V7.r9A_answeredAskWakes
#print axioms Engine.V7.v7PreservesOtherOwners
#print axioms Engine.V7.r9A_wantedArchitectGetsAttempt
#print axioms Engine.V7.parentRequestWithoutDispatchFairness
#print axioms Engine.V7.answeredPersonWaitWithoutWakeFairness
#print axioms Engine.V7.authorizedCloseHasFairInfiniteWitness
#print axioms Engine.V7.Admission.r9A_admissionGrantAnswered
#print axioms Engine.V7.Admission.wantedProjectsAdmittedSlot
#print axioms Engine.V7.Admission.alreadyWorkingReservesWithoutStatusWrite
#print axioms Engine.V7.Admission.todoReservationStaysHeldUntilGrantDisposition
#print axioms Engine.V7.Admission.admissionPreservesOtherOwners
#print axioms Engine.V7.Admission.stopRacingGrantRefusesAndReleases
#print axioms Engine.V6.fairRecordedStartWitness
#print axioms Engine.V7.fairRecordedReportWitness
#print axioms Engine.V7.Fleet.stepProjectsAdmission
#print axioms Engine.V7.Fleet.stepProjectsWork
#print axioms Engine.V7.Fleet.stepProjectsTerminal
#print axioms Engine.V7.Fleet.reachabilityProjects
#print axioms Engine.V7.Fleet.reachableSlotsAgree
#print axioms Engine.V7.Fleet.admissionReachesArchitectAttempt
#print axioms Engine.V7.Fleet.staleReleaseCannotReopen
#print axioms Engine.V7.Fleet.r9A_fleetAdmissionAnswered
#print axioms Engine.V7.Fleet.r9A_fleetWorkAnswered
#print axioms Engine.V7.Fleet.r9A_fleetTerminalAnswered
#print axioms Engine.V7.TimedFleet.projectsFleet
#print axioms Engine.V7.TimedFleet.r9A_timedAttemptSettles
#print axioms Engine.V7.TimedFleet.r9A_liveDeliveryHasReceipt
#print axioms Engine.V7.TimedFleet.timeoutAndUniqueReplacementTrace
#print axioms Engine.V7.TimedFleet.activeReleaseDoesNotEndOnDaemonTicks
#print axioms Engine.V7.TimedFleet.r9A_startSendAtReleaseGaps
#print axioms Engine.V7.TimedFleet.backToBackReleasesDefeatWeakStartFairness
#print axioms Engine.V7.TimedFleet.reachableTracksAttempts
#print axioms Engine.V7.TimedFleet.reachablePendingUnanswered
#print axioms Engine.V7.TimedFleet.r9B_noStrandingOnRun
#print axioms Engine.V7.TimedFleet.personWaitSuppressesArchitectStart
#print axioms Engine.V7.TimedFleet.answeredWaitWithNoArchitectEnablesRestart
#print axioms Engine.V7.TimedFleet.refusalRecordsCurrentArchitectDuty
#print axioms Engine.V7.TimedFleet.currentArchitectCanDecideRefusal
#print axioms Engine.V7.r9C_correlatedTerminalAnswer
#print axioms Engine.V7.authorizedTerminalAnswerCommitsExactPayload
#print axioms Engine.V7.TerminalCommit.stopKeepsActor
#print axioms Engine.V7.TimedFleet.r9C_finalRequestHandled
#print axioms Engine.V7.closeCanBecomeReadyBeforeHandling
#print axioms Engine.V7.TimedFleet.runWritesOnlyOwnedFacts
#print axioms Engine.V7.TimedFleet.reportCommitUsesCurrentEvidence
#print axioms Engine.V7.TimedFleet.workCommitUsesAuthoredDecision
#print axioms Engine.V7.TimedFleet.closeCommitChecksCustodyAndEpoch
#print axioms Engine.V7.TimedFleet.modeFenceChangesOnlyModeAndEpoch
#print axioms Engine.V7.parentCommitsUseCurrentPremise
#print axioms Engine.V7.committedTerminalAnswerWasAuthorized
#print axioms Engine.V7.TerminalCommit.stopAlsoStopsChild
#print axioms Engine.V7.TimedFleet.GapControls.r9B_nextActAfterReplay
#print axioms Engine.V7.TimedFleet.GapControls.newArchitectActRequiresOldAttemptRetired
#print axioms Engine.V7.RuleRunner.protectedMergeSafe
#print axioms Engine.V7.RuleRunner.protectedMergeControls
#print axioms Engine.V7.RuleRunner.modeCommitUsesIssueEpoch
#print axioms Engine.V7.RuleRunner.opaqueModeControls
#print axioms Engine.V7.RuleRunner.stopResumeGapControl
#print axioms Engine.V7.RuleRunner.epochRetirementControl
#print axioms Engine.V7.RuleRunner.parentStopCascadeControl
#print axioms Engine.V7.RuleRunner.protectedDeliveryControl
#print axioms Engine.V7.RuleRunner.staleAdmissionControl
#print axioms Engine.V7.RuleRunner.directWorkingControl
#print axioms Engine.V7.TimedFleet.ParentControls.reparentedChildDispositionControl
#print axioms Engine.V7.TimedFleet.ParentControls.admittedChildStopControl
#print axioms Engine.V7.TimedFleet.ParentControls.newParentDeadlineRearmsControl
#print axioms Engine.V7.TimedFleet.ParentControls.wrongIssueNoticeRecipientControl
#print axioms Engine.V7.TimedFleet.Audit.refusesAuthorizedCloseControl
#print axioms Engine.V7.TimedFleet.Audit.undeliveredCloseControls
#print axioms Engine.V7.TimedFleet.Audit.olderCheckCannotAuthorizeCloseControl
#print axioms Engine.V7.TimedFleet.Audit.unsolicitedWorkerControl
#print axioms Engine.V7.TimedFleet.Audit.earlyPersonAnswerIsReconciled
