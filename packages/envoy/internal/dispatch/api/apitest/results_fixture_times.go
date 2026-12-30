//go:build testhooks

package apitest

import (
	"regexp"
	"time"
)

var (
	fixtureTimestamp = regexp.MustCompile(`^\d{4}-\d{2}-\d{2}T\d{2}:\d{2}:\d{2}(\.\d+)?(Z|[+-]\d{2}:\d{2})$`)
)

func ResultsFixtureTime(value string) (time.Time, bool) {
	if !fixtureTimestamp.MatchString(value) {
		return time.Time{}, false
	}
	at, err := time.Parse(time.RFC3339Nano, value)
	return at, err == nil
}
