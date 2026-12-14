package leancopy

import (
	"math/rand/v2"

	"github.com/sjawhar/legion/daemon/internal/core"
	"github.com/sjawhar/legion/daemon/internal/core/sessions"
)

// SomeLimits is sessions.Defaults with each limit the step's branches read varied by seed, so a
// sequence meets both sides of each limit's test: the start bucket and the replacement gate on and
// off, a failure limit of 1 to 3, a plugin floor the generated plugins meet or miss, and bounds short
// enough for the generated time steps to pass them.
func SomeLimits(seed uint64) sessions.Limits {
	r := rand.New(rand.NewPCG(seed, 36))
	pick := func(xs ...int64) int64 { return xs[r.IntN(len(xs))] }
	l := sessions.Defaults()
	if seed == 0 {
		return l
	}
	short := func(t core.Time) core.Time { return core.Time(pick(int64(t), int64(t)/10, 1000)) }
	l.RegisterBound = short(l.RegisterBound)
	l.ReadyBound = short(l.ReadyBound)
	l.StopBound = short(l.StopBound)
	l.LaunchWindow = short(l.LaunchWindow)
	l.ControllerSessionMaxAge = core.Time(pick(0, int64(l.ControllerSessionMaxAge), 10_000))
	l.ControllerSessionEnds = pick(1, 2)
	l.LaunchFailureLimit = pick(1, 2, 3)
	l.PluginFloor = pick(0, 2, 46)
	l.RatePerMinute = pick(0, 0, 1, 6)
	l.RateBurst = pick(1, 2)
	l.DrainBound = short(l.DrainBound)
	l.ReplaceMaxOpen = pick(0, 1)
	l.ReplacePerMinute = pick(0, 1, 2)
	return l
}
