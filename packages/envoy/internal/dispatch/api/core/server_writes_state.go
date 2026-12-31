package core

import (
	"time"

	"github.com/sjawhar/envoy/internal/dispatch/auth"
)

type ServerWriteState struct {
	InboxStatementBound                                    time.Duration   `json:"-" dispatch:"private"`
	ClaimWalkStatement                                     string          `json:"-" dispatch:"private"`
	ClaimWalkBound, GoingTurnLimit                         time.Duration   `json:"-" dispatch:"private"`
	RequestKeyLease, RequestKeyRenewal, RequestKeyRunLimit time.Duration   `json:"-" dispatch:"private"`
	Receiving                                              ReceivingBodies `json:"-" dispatch:"private"`
	LargeBodies                                            LargeBodies     `json:"-" dispatch:"private"`
	NameSteps                                              NameSteps       `json:"-" dispatch:"private"`
	DecodedWriteStepped                                    func()          `json:"-" dispatch:"private"`
	DeleteLeavesSettlement                                 bool            `json:"-" dispatch:"private"`
	LoneCRCallers                                          auth.CallerLog  `json:"-" dispatch:"private"`
}
