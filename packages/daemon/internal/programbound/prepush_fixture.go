//go:build legion_prepush_fixture

package programbound

import "time"

// SetPrepushFixtureDeadline gives the pre-push fixture the outer test's deadline. This entry point
// is not compiled into release builds. The fixture calls it once, before starting the command.
func SetPrepushFixtureDeadline(end time.Time) {
	setDeadline(end)
}
