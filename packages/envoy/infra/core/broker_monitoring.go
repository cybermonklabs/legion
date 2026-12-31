package core

import (
	"time"

	"github.com/sjawhar/envoy/internal/cipher/requests"
)

// BrokerPolicyAgeLimitSeconds is the age at which the broker starts refusing approvals and releases.
const BrokerPolicyAgeLimitSeconds = int(requests.PolicyAgeLimit / time.Second)
