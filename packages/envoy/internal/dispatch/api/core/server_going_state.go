package core

import (
	"net/http"
	"sync"

	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/duty"
)

type ServerGoingState struct {
	Going              GoingCatalogue       `json:"-" dispatch:"private"`
	GoingV2            GoingCatalogue       `json:"-" dispatch:"private"`
	GoingRunEvents     *GoingRunEventSignal `json:"-" dispatch:"private"`
	AgentReads         http.Handler         `json:"-" dispatch:"private"`
	AgentListeners     duty.Work            `json:"-" dispatch:"private"`
	GoingWrites        *http.ServeMux       `json:"-" dispatch:"private"`
	GoingReaders       goingRunReaders      `json:"-" dispatch:"private"`
	ShortCardSlotsOnce sync.Once            `json:"-" dispatch:"private"`
	ShortCardSlots     chan struct{}        `json:"-" dispatch:"private"`
}
