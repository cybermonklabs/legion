package core

import (
	"time"

	"github.com/sjawhar/envoy/internal/dispatch/auth"
	"github.com/sjawhar/envoy/internal/metrics"
)

type ServerWriteState struct {
	InboxStatementBound                                    time.Duration                 `json:"-" dispatch:"private"`
	ClaimWalkStatement                                     string                        `json:"-" dispatch:"private"`
	ClaimWalkBound, GoingTurnLimit                         time.Duration                 `json:"-" dispatch:"private"`
	RequestKeyLease, RequestKeyRenewal, RequestKeyRunLimit time.Duration                 `json:"-" dispatch:"private"`
	Receiving                                              ReceivingBodies               `json:"-" dispatch:"private"`
	NameSteps                                              NameSteps                     `json:"-" dispatch:"private"`
	DecodedWriteStepped                                    func()                        `json:"-" dispatch:"private"`
	DeleteLeavesSettlement                                 bool                          `json:"-" dispatch:"private"`
	LoneCRCallers                                          auth.CallerLog                `json:"-" dispatch:"private"`
	WriteAttemptsRetried, WriteConflicts                   *metrics.Counter              `json:"-" dispatch:"private"`
	WriteAttemptWait                                       func() time.Duration          `json:"-" dispatch:"private"`
	WriteConflicted                                        func(route string, err error) `json:"-" dispatch:"private"`
}
