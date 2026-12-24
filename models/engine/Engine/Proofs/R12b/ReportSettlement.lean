import Engine.Proofs.R12b.ReportWorker
import Engine.Proofs.R12b.RetrySettlement

namespace Engine.V7.Proofs.R12b.ReportTrace

open Engine.V6 Contracts FairContinuation

private def rules (faulty : Bool) : Rules := if faulty then orphanReportRules else Original

private theorem shutdown (merge : OpaqueMerge.State) (faulty : Bool) :
    RetryTrace.Shutdown (rules faulty) (recordedReport merge faulty) := by
  constructor
  · cases faulty <;> constructor <;> first
    | rfl
    | exact (fun h => by cases h)
    | exact ⟨(by intro h; cases h), rfl, rfl, rfl, rfl⟩
  · cases faulty <;> exact List.mem_cons_self ..
  · cases faulty <;> rfl
  · cases faulty <;> rfl
  · cases faulty <;> intro h <;> cases h
  · cases faulty <;> intro h <;> cases h
  · intro n before notApply
    cases faulty <;> rcases n with _ | _ | _ | _ | _ | later <;>
      first | exact (show True from trivial) | omega
  · cases faulty <;> exact Or.inr (Or.inr ⟨_, rfl, rfl⟩)

/-- The report fork does not settle by dropping a live worker or its slot.
Both finite histories consume an actual stop and its corresponding receipts. -/
noncomputable def configuredReportShutdown (merge : OpaqueMerge.State) (faulty : Bool) : Prefix (rules faulty) 39 :=
  appendPrefix (configuredReportPrefix merge faulty) (RetryTrace.suffix (shutdown merge faulty))
    (configuredReportPrefixEnds merge faulty).symm (by cases faulty <;> rfl)

theorem configuredReportShutdownEnds (merge : OpaqueMerge.State) (faulty : Bool) :
    (configuredReportShutdown merge faulty).state 39 = RootShutdown.released (recordedReport merge faulty) :=
  (appendPrefixEnd (configuredReportPrefix merge faulty) (RetryTrace.suffix (shutdown merge faulty)) _ _).1.trans
    (RetryTrace.suffixEnds (shutdown merge faulty))

#print axioms configuredReportShutdown
#print axioms configuredReportShutdownEnds

end Engine.V7.Proofs.R12b.ReportTrace
