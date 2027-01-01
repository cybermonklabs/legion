package core

import (
	"net/http"
	"sync"

	"github.com/sjawhar/envoy/internal/dispatch/duty"
	"github.com/sjawhar/envoy/internal/dispatch/goingapi"
)

type ServerGoingState struct {
	GoingV2            GoingCatalogue       `json:"-" dispatch:"private"`
	GoingAPI           goingapi.Catalogue   `json:"-" dispatch:"private"`
	GoingMounts        map[[2]string]bool   `json:"-" dispatch:"private"`
	GoingRunEvents     *GoingRunEventSignal `json:"-" dispatch:"private"`
	AgentReads         http.Handler         `json:"-" dispatch:"private"`
	AgentListeners     duty.Work            `json:"-" dispatch:"private"`
	GoingWrites        *http.ServeMux       `json:"-" dispatch:"private"`
	GoingReaders       goingRunReaders      `json:"-" dispatch:"private"`
	ShortCardSlotsOnce sync.Once            `json:"-" dispatch:"private"`
	ShortCardSlots     chan struct{}        `json:"-" dispatch:"private"`
}
