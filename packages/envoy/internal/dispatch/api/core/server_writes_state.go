package core

import (
	"context"
	"sync"
	"sync/atomic"
	"time"

	"github.com/sjawhar/envoy/internal/dispatch/auth"
)

type ServerWriteState struct {
	AfterIssueLoad                                         func(ctx context.Context, key string)               `json:"-" dispatch:"private"`
	CloseConfirming                                        func(ctx context.Context, key string) (done func()) `json:"-" dispatch:"private"`
	ClosePreRunBound                                       int                                                 `json:"-" dispatch:"private"`
	AfterControllerAdmitted                                func(ctx context.Context)                           `json:"-" dispatch:"private"`
	InboxStatementBound                                    time.Duration                                       `json:"-" dispatch:"private"`
	ClaimWalkStatement                                     string                                              `json:"-" dispatch:"private"`
	ClaimWalkBound                                         time.Duration                                       `json:"-" dispatch:"private"`
	RequestKeyLease, RequestKeyRenewal, RequestKeyRunLimit time.Duration                                       `json:"-" dispatch:"private"`
	Receiving                                              ReceivingBodies                                     `json:"-" dispatch:"private"`
	RepeatFoundInFlight                                    func()                                              `json:"-" dispatch:"private"`
	StatusChangeAfterStep                                  func(ctx context.Context, step int)                 `json:"-" dispatch:"private"`
	DeleteLeavesSettlement                                 bool                                                `json:"-" dispatch:"private"`
	SlowWrites                                             sync.Map                                            `json:"-" dispatch:"private"`
	SlowWritesArming                                       sync.Mutex                                          `json:"-" dispatch:"private"`
	NewIssueOverride                                       atomic.Pointer[NewIssueSettings]                    `json:"-" dispatch:"private"`
	LoneCRCallers                                          auth.CallerLog                                      `json:"-" dispatch:"private"`
}
