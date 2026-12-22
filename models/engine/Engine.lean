import Engine.Authority
import Engine.CloseSafety

#print axioms Engine.V6.everyWriteUsesFactOwner
#print axioms Engine.V6.onlyAuthorizedCloseWritesDone
#print axioms Engine.V6.completeDeliveryCanClose
#print axioms Engine.V6.staleSubjectCannotClose
#print axioms Engine.V6.missingSubjectCannotClose
#print axioms Engine.V6.openOrIntermediateDeliveryCannotClose
