package core

import (
	"net/http"
	"sync"
	"sync/atomic"
)

type ServerGoingState struct {
	Going              GoingCatalogue       `json:"-" dispatch:"private"`
	GoingV2            GoingCatalogue       `json:"-" dispatch:"private"`
	GoingRunEvents     *GoingRunEventSignal `json:"-" dispatch:"private"`
	AgentReads         http.Handler         `json:"-" dispatch:"private"`
	AgentReadRoutes    *http.ServeMux       `json:"-" dispatch:"private"`
	GoingWrites        *http.ServeMux       `json:"-" dispatch:"private"`
	GoingReaders       GoingRunReaders      `json:"-" dispatch:"private"`
	ShortCardSlotsOnce sync.Once            `json:"-" dispatch:"private"`
	ShortCardSlots     chan struct{}        `json:"-" dispatch:"private"`
	AgentSockets       atomic.Int64         `json:"-" dispatch:"private"`
	// goingCallsInUse is how many command-bar calls hold one of an AgentListener's call slots now
	// (callWith): in production, the slots of the server's planner.
	GoingCallsInUse atomic.Int64   `json:"-" dispatch:"private"`
	AgentReading    AgentReadQueue `json:"-" dispatch:"private"`
}
