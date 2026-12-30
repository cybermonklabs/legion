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
	// autoReviewRoutes holds each mounted route whose own declaration says Auto-review may run it
	// (autoReviewRoutes); a server that mounts no route table holds none, so every row waits.
	AutoReviewRoutes map[string]bool `json:"-" dispatch:"private"`
}
