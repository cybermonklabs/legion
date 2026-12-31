//go:build testhooks

package asks

import "time"

type suggestionScheduleTestHooks struct {
	waiting func(at time.Time, ok bool)
}

func (h *suggestionScheduleTestHooks) beforeWait() func(at time.Time, ok bool) { return h.waiting }
