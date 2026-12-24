import Engine.Proofs.R9A.Certificate
import Engine.Proofs.R9.R9C
import Engine.Proofs.R12b2.WorkOriginal
import Engine.Proofs.R12b.Replay
import Engine.Proofs.R12b.RefusedRetry
import Engine.Proofs.R12a2.RetryCompletes
import Engine.Proofs.R12a2.ReplyTransport

namespace Engine.V7.Proofs.R12b

open Contracts

/-- Assemble the exact Requests property from the original runner
certificates, without changing any of the three control statements. -/
theorem requestsOfOriginalCertificates
    (live : CertifiedOriginal Temporal LiveDelivery) : CertifiedOriginal Temporal Requests := by
  intro r input boot causal fair
  exact ⟨(Contracts.Proofs.R9A.r9AOfLiveDelivery live r input boot causal fair).1,
    Contracts.Proofs.R9.certifiedR9C r input boot causal ⟨fair.2.1, fair.2.2.1⟩,
    originalRetrySafe r, Contracts.Proofs.R12a2.RetryCompletes.certifiedRetryCompletes r input boot causal fair,
    Contracts.Proofs.R12a2.ReplyTransport.certifiedAllReplyTransport r input boot causal fair,
    Contracts.Proofs.R12b2.originalOncePerAction r input boot causal fair⟩

theorem retryComparisonsOfOriginalCertificates
    (live : CertifiedOriginal Temporal LiveDelivery) :
    r12_15_replayedRefusal ∧ r12_15_lostAnswerNoRetry { request := .dropsTimedOutRetry } ∧ r12_15_lostAnswerWrongId :=
  let original := requestsOfOriginalCertificates live
  ⟨RefusedRetryTrace.replayedRefusalOfRequests original, RetryTrace.missingRetryOfRequests original,
    RetryTrace.wrongRetryOfRequests original⟩

/-- Requests for every fair run of the Original engine, with the published
LiveDelivery certificate. -/
theorem certifiedRequests : CertifiedOriginal Temporal Requests :=
  requestsOfOriginalCertificates Contracts.Proofs.R9ADelivery.certifiedLiveDelivery

theorem certifiedRetryComparisons :
    r12_15_replayedRefusal ∧ r12_15_lostAnswerNoRetry { request := .dropsTimedOutRetry } ∧ r12_15_lostAnswerWrongId :=
  retryComparisonsOfOriginalCertificates Contracts.Proofs.R9ADelivery.certifiedLiveDelivery

#print axioms requestsOfOriginalCertificates
#print axioms retryComparisonsOfOriginalCertificates
#print axioms certifiedRequests
#print axioms certifiedRetryComparisons

end Engine.V7.Proofs.R12b
