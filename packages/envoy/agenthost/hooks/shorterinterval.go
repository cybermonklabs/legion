package hooks

import (
	"regexp"
	"strconv"
)

var wholeMilliseconds = regexp.MustCompile(`^[1-9][0-9]*$`)

// ShorterInterval is shorterInterval(env, variable, defaultMs, warnOnStderr): the variable's
// milliseconds when it names a whole number from 1 to defaultMs in digits, else defaultMs, with a
// warning on stderr when it is set to anything else.
func (r *Invocation) ShorterInterval(variable string, defaultMs int) int {
	raw, ok := r.Lookup(variable)
	if !ok || raw == "" {
		return defaultMs
	}
	if wholeMilliseconds.MatchString(raw) {
		if named, err := strconv.ParseFloat(raw, 64); err == nil && named <= float64(defaultMs) {
			return int(named)
		}
	}
	r.Warnf("%s=%s is no whole number of milliseconds from 1 to %d written in digits, so the wait stays %d ms", variable, raw, defaultMs, defaultMs)
	return defaultMs
}
