package api

import (
	"regexp"
	"time"
)

// fixtureTimestamp is the times a server makes, which a fixture writes as a placeholder.
var fixtureTimestamp = regexp.MustCompile(`^\d{4}-\d{2}-\d{2}T\d{2}:\d{2}:\d{2}(\.\d+)?(Z|[+-]\d{2}:\d{2})$`)

// resultsFixtureTime is value as a time a server makes, and whether it is one.
func resultsFixtureTime(value string) (time.Time, bool) {
	if !fixtureTimestamp.MatchString(value) {
		return time.Time{}, false
	}
	at, err := time.Parse(time.RFC3339Nano, value)
	return at, err == nil
}
