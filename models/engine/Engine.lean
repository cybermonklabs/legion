import Engine.Authority
import Engine.CloseSafety
import Engine.V6Controls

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
