package core

import (
	"context"
	"sync"
	"sync/atomic"
	"time"

	"github.com/sjawhar/envoy/internal/dispatch/auth"
)

type ServerWriteState struct {
	AfterIssueLoad                                         func(ctx context.Context, key string)
	AfterControllerAdmitted                                func(ctx context.Context)
	InboxStatementBound                                    time.Duration
	ClaimWalkStatement                                     string
	ClaimWalkBound                                         time.Duration
	RequestKeyLease, RequestKeyRenewal, RequestKeyRunLimit time.Duration
	Receiving                                              receivingBodies
	RepeatFoundInFlight                                    func()
	StatusChangeAfterStep                                  func(ctx context.Context, step int)
	DeleteLeavesSettlement                                 bool
	SlowWrites                                             sync.Map
	SlowWritesArming                                       sync.Mutex
	NewIssueOverride                                       atomic.Pointer[NewIssueSettings]
	LoneCRCallers                                          auth.CallerLog
}
