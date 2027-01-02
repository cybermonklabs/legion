package core

import (
	"time"

	"github.com/cybermonklabs/legion/dispatch/internal/auth"
	"github.com/cybermonklabs/legion/internal/metrics"
)

type ServerWriteState struct {
	InboxStatementBound                  time.Duration    `json:"-" dispatch:"private"`
	ClaimWalkStatement                   string           `json:"-" dispatch:"private"`
	ClaimWalkBound, GoingTurnLimit       time.Duration    `json:"-" dispatch:"private"`
	RequestKeyLease, RequestKeyRenewal   time.Duration    `json:"-" dispatch:"private"`
	Receiving                            ReceivingBodies  `json:"-" dispatch:"private"`
	LargeBodies                          LargeBodies      `json:"-" dispatch:"private"`
	NameSteps                            NameSteps        `json:"-" dispatch:"private"`
	LoneCRCallers                        auth.CallerLog   `json:"-" dispatch:"private"`
	WriteAttemptsRetried, WriteConflicts *metrics.Counter `json:"-" dispatch:"private"`
}
