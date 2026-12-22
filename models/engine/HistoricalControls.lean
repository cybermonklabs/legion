import Engine.Witness
import Engine.Stalls
import Engine.Historical.TimerWitness
import Engine.Historical.IssueRun

-- These checked controls describe superseded rules, not the v6 engine.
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
