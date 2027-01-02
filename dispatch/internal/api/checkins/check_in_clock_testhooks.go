//go:build testhooks

package checkins

import (
	"errors"
	"net/http"
	"time"

	"github.com/cybermonklabs/legion/dispatch/internal/api/core"
	"github.com/cybermonklabs/legion/dispatch/internal/checkins"
	"github.com/cybermonklabs/legion/dispatch/internal/platform/routing"
)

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
