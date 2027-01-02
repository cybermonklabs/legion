package statekit

import (
	"time"

	"github.com/sjawhar/envoy/internal/dispatch/api/core/wirekit"
	"github.com/sjawhar/envoy/internal/dispatch/auth"
	"github.com/sjawhar/envoy/internal/metrics"
)

type ServerWriteState struct {
	InboxStatementBound                  time.Duration           `json:"-" dispatch:"private"`
	ClaimWalkStatement                   string                  `json:"-" dispatch:"private"`
	ClaimWalkBound, GoingTurnLimit       time.Duration           `json:"-" dispatch:"private"`
	RequestKeyLease, RequestKeyRenewal   time.Duration           `json:"-" dispatch:"private"`
	Receiving                            wirekit.ReceivingBodies `json:"-" dispatch:"private"`
	LargeBodies                          wirekit.LargeBodies     `json:"-" dispatch:"private"`
	NameSteps                            wirekit.NameSteps       `json:"-" dispatch:"private"`
	LoneCRCallers                        auth.CallerLog          `json:"-" dispatch:"private"`
	WriteAttemptsRetried, WriteConflicts *metrics.Counter        `json:"-" dispatch:"private"`
}
