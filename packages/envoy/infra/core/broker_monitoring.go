package core

import (
	"time"

	"github.com/sjawhar/envoy/internal/cipher/policyrev"
)

// BrokerPolicyAgeLimitSeconds is the age at which the broker starts refusing approvals and releases.
const BrokerPolicyAgeLimitSeconds = int(policyrev.ValidationLimit / time.Second)

// BrokerPendingRefusalCode identifies an answer that points the caller to a pending request.
const BrokerPendingRefusalCode = "REQUEST_PENDING"

// BrokerRefusalExcludedCodes matches the codes left out of the general refusal alert.
const BrokerRefusalExcludedCodes = "PROXY_CREDENTIAL_INVALID|" + BrokerPendingRefusalCode

const (
	// BrokerRefusalWindow sums general private refusals across the broker deployment.
	BrokerRefusalWindow = 15 * time.Minute
	// BrokerRefusalMinimum is the inclusive count that opens the general refusal alarm.
	BrokerRefusalMinimum = 21

	// BrokerPendingRefusalWindow sums private pending answers across the broker deployment.
	BrokerPendingRefusalWindow = 15 * time.Minute
	// BrokerPendingRefusalMinimum is the inclusive count that opens the pending alarm.
	BrokerPendingRefusalMinimum = 21

	// BrokerFailedAnswerWindow sums private failed answers across the broker deployment.
	BrokerFailedAnswerWindow = 5 * time.Minute
	// BrokerFailedAnswerMinimum is the inclusive count that opens the failed-answer alarm.
	BrokerFailedAnswerMinimum = 6

	// BrokerUnservableWindow is the window in which a replica must report an unservable secret.
	BrokerUnservableWindow = time.Minute
	// BrokerUnservableMinimum opens the alarm when any replica reports an unservable secret or profile.
	BrokerUnservableMinimum = 1
)
