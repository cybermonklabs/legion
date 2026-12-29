package core

import (
	"net/http"
	"sync"
)

type ServerGoingState struct {
	Going              GoingCatalogue
	GoingV2            GoingCatalogue
	GoingRunEvents     *GoingRunEventSignal
	AgentReads         http.Handler
	GoingWrites        *http.ServeMux
	GoingReaders       goingRunReaders
	ShortCardSlotsOnce sync.Once
	ShortCardSlots     chan struct{}
}
