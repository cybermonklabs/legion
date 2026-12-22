import Engine.Witness
import Engine.Stalls
import Engine.Historical.TimerWitness
import Engine.Historical.IssueRun
import Engine.Historical.FleetV6

-- These checked controls describe superseded rules, not the v7 engine.
#print axioms Engine.progressFalse
#print axioms Engine.stalledRunNeverDoneOrTold
#print axioms Engine.keptWorkerNeverResolves
#print axioms Engine.V4.unboundedBackwardsCycle
#print axioms Engine.V4.freshWorkNeverResolves
#print axioms Engine.Charged.refusedCloseCounterControl
#print axioms Engine.Charged.quietForeverControl
#print axioms Engine.Charged.unchargedResetControl
#print axioms Engine.Charged.droppingDeadlineWithSessionFailsP1
#print axioms Engine.Charged.p1ForAdmission
#print axioms Engine.V6.projectedRunStartsAtAdmittedSlice
#print axioms Engine.V6.slotHeldUntilOutcome
#print axioms Engine.V6.mixedTraceWithChildObligationRemoved
#print axioms Engine.V6.controllerDischargesCapacityObligation
