package outbox

import "time"

const (
	GiveUpFailures = 21
	GiveUpAge      = time.Hour
)

// GiveUpDue requires both the counted-failure limit and an hour of failing.
func GiveUpDue(failuresBefore int, failingFor, contribution time.Duration) bool {
	return failuresBefore+1 >= GiveUpFailures && failingFor+contribution >= GiveUpAge
}
