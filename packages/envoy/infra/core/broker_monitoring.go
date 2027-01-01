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

// BrokerPendingRefusalWindow is the window over which the pending alert counts requests.
const BrokerPendingRefusalWindow = 15 * time.Minute

// BrokerPendingRefusalThreshold is the count that pending answers must exceed to alert.
const BrokerPendingRefusalThreshold = 20
