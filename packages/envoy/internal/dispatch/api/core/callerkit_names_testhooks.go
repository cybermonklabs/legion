//go:build testhooks

package core

import (
	"github.com/sjawhar/envoy/internal/dispatch/api/core/callerkit"
)

// These names go when their last user names them in core/callerkit.
type (
	ActorInputForTest = callerkit.ActorInputForTest
)

var (
	AdmitsDelegationForTest           = callerkit.AdmitsDelegationForTest
	CutTextForTest                    = callerkit.CutTextForTest
	DelegationRefusalForTest          = callerkit.DelegationRefusalForTest
	ErrCredentialExpiredForTest       = callerkit.ErrCredentialExpiredForTest
	InsufficientScopeChallengeForTest = callerkit.InsufficientScopeChallengeForTest
	ScopelessCredentialForTest        = callerkit.ScopelessCredentialForTest
	ServiceAccountCredentialForTest   = callerkit.ServiceAccountCredentialForTest
	ServiceTokenClaimsTokenIDForTest  = callerkit.ServiceTokenClaimsTokenIDForTest
	VerifyServiceTokenForTest         = callerkit.VerifyServiceTokenForTest
)
