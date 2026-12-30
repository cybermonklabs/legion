package sessiontiming

import "github.com/sjawhar/envoy/internal/contracts"

const (
	Heartbeat      = contracts.SessionHeartbeat
	LiveWindow     = contracts.SessionLiveWindow
	ClaimStale     = contracts.SessionClaimStale
	CallTimeout    = contracts.ListenerCallTimeout
	CallRetryDelay = contracts.ListenerCallRetryDelay
	CallAttempts   = contracts.ListenerCallAttempts
)
