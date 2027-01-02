package statekit

import (
	"sync"

	"github.com/sjawhar/envoy/internal/dispatch/duty"
	"github.com/sjawhar/envoy/internal/dispatch/events"
)

type ServerEventState struct {
	HorizonOnce     sync.Once         `json:"-" dispatch:"private"`
	EventHorizon    *events.Horizon   `json:"-" dispatch:"private"`
	HorizonObserver duty.Work         `json:"-" dispatch:"private"`
	BootMark        chan struct{}     `json:"-" dispatch:"private"`
	EventMarks      events.EventMarks `json:"-" dispatch:"private"`
}
