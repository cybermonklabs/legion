package main

import (
	"fmt"
	"strconv"
	"time"
)

const ghDeadlineVar = "LEGION_GH_DEADLINE"

func ghCallerDeadline(env map[string]string, now time.Time) (time.Time, bool) {
	deadline, given, err := ghCallerBudget(env, now)
	if !given || err != nil {
		return time.Time{}, false
	}
	return deadline, true
}

// ghCallerBudget reads LEGION_GH_DEADLINE as the whole call's budget. A value that is set but
// does not parse, or names a time that has come, is an error rather than no budget: the caller
// asked for a bound, and a call run without one could outlast what the caller reserved for it.
func ghCallerBudget(env map[string]string, now time.Time) (deadline time.Time, given bool, err error) {
	written := env[ghDeadlineVar]
	if written == "" {
		return time.Time{}, false, nil
	}
	ms, err := strconv.ParseUint(written, 10, 63)
	if err != nil {
		return time.Time{}, true, fmt.Errorf("%s=%q is not a time in Unix milliseconds, so the call sends nothing", ghDeadlineVar, written)
	}
	deadline = time.UnixMilli(int64(ms))
	if !deadline.After(now) {
		return deadline, true, fmt.Errorf("%s passed %s before the call started, so it sends nothing", ghDeadlineVar, now.Sub(deadline).Round(time.Millisecond))
	}
	return deadline, true, nil
}
