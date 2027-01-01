//go:build testhooks

package api

import (
	"errors"
	"net/http"
	"time"

	"github.com/sjawhar/envoy/clock"
	"github.com/sjawhar/envoy/internal/dispatch/api/core"
	"github.com/sjawhar/envoy/internal/dispatch/checkins"
	"github.com/sjawhar/envoy/internal/dispatch/platform/routing"
)

func checkInClockOf(base clock.Clock) checkins.Clock {
	if base == nil {
		base = clock.Real()
	}
	return checkins.NewOffsetClock(base)
}

type checkInClockInput struct {
	OffsetSeconds int64 `json:"offset_seconds"`
}

func (s *server) setCheckInClock(w http.ResponseWriter, r *http.Request) {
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
