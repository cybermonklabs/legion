package core

import (
	"sync"

	"github.com/sjawhar/envoy/internal/dispatch/events"
)

type ServerEventState struct {
	HorizonOnce     sync.Once
	EventHorizon    *events.Horizon
	HorizonObserver sync.WaitGroup
	BootMark        chan struct{}
	EventMarks      eventMarks
}
