//go:build legion_prepush_fixture

package programbound

import "time"

func SetPrepushFixtureDeadline(end time.Time, within time.Duration) {
	setDeadline(end, within)
}
