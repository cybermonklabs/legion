//go:build !legion_worker

package main

import (
	"strconv"
	"time"
)

const ghDeadlineVar = "LEGION_GH_DEADLINE"

func ghCallerDeadline(env map[string]string, now time.Time) (time.Time, bool) {
	ms, err := strconv.ParseUint(env[ghDeadlineVar], 10, 63)
	if err != nil {
		return time.Time{}, false
	}
	deadline := time.UnixMilli(int64(ms))
	if !deadline.After(now) {
		return time.Time{}, false
	}
	return deadline, true
}
