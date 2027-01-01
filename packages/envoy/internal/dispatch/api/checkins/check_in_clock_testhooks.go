//go:build testhooks

package checkins

import (
	"errors"
	"net/http"
	"time"

	"github.com/cybermonklabs/legion/packages/envoy/clock"
	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/api/core"
	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/checkins"
	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/platform/routing"
)

func ClockOf(base clock.Clock) checkins.Clock {
	if base == nil {
		base = clock.Real()
	}
	return checkins.NewOffsetClock(base)
}

type checkInClockInput struct {
	OffsetSeconds int64 `json:"offset_seconds"`
}

func (s *Server) setCheckInClock(w http.ResponseWriter, r *http.Request) {
	var input checkInClockInput
	if err := core.DecodeJSONTestHook(r, &input); err != nil {
		s.WriteHandlerError(w, r, err)
		return
	}
	offset, ok := s.Deps.CheckInClock.(*checkins.OffsetClock)
	if !ok {
		s.WriteHandlerError(w, r, errors.New("this server's check-in clock takes no offset"))
		return
	}
	offset.Set(time.Duration(input.OffsetSeconds) * time.Second)
	routing.WriteJSON(w, http.StatusOK, core.TestHookOK{OK: true})
}
