package core

import (
	"fmt"

	"github.com/sjawhar/envoy/internal/contracts"
	"github.com/sjawhar/envoy/internal/dispatch/api/apicode"
	"github.com/sjawhar/envoy/internal/dispatch/platform/threadpage"
)

// ThreadPosition is the position of a log of an issue's threads.
var ThreadPosition = PositionFieldForAPI{Field: threadpage.PositionField, Type: PositionTimeAndID}

// ThreadList bounds a page of a log of an issue's threads.
var ThreadList = ListBoundsForAPI{Default: contracts.DefaultThreadPageLimit, Max: contracts.MaxThreadPageLimit}

// ThreadLogRefusals are what a log of an issue's threads refuses, and more.
func ThreadLogRefusals(more ...apicode.Refusal) []apicode.Refusal {
	return ListRefusals(append([]apicode.Refusal{
		PositionRefusal, IssueMissingRefusal, {Condition: apicode.ThreadAuthorEmpty, Code: apicode.InvalidQuery},
	}, more...)...)
}

// ThreadLogText describes a log of an issue's threads. entries says what a thread and an item of the
// log are, and filters what its query takes beside the page, the positions and the author.
func ThreadLogText(entries, filters string) string {
	return fmt.Sprintf("%[1]s last_activity_at is the newest time an entry of the thread was written, cut to whole microseconds and "+
		"written in UTC with six fractional digits, such as 2026-11-23T22:34:52.010780Z: a deleted entry counts and an edit does not. "+
		"The threads come newest last activity first, and of two with the same last activity the one with the larger id first. "+
		"Position: %[2]s, each bound <last_activity_at>,<id> as an item gives them. before keeps the threads below that position and "+
		"after those above it, both together a window; a thread written in during a walk moves above it. "+
		"author=<login or session id> keeps the threads that hold an entry of that actor: a login in any case, or a session id exactly; "+
		"an empty author is 400 INVALID_QUERY. %[3]s "+
		"limit 1 to %[4]d (default %[5]d) and offset; {items, total, limit, offset}, total the exact count of the threads that the "+
		"filters and the positions keep. A before or an after that is no such position, and an after above the issue's newest thread "+
		"whatever the filters, are 400 POSITION_INVALID naming the parameter and %[2]s. "+
		"404 ISSUE_NOT_FOUND for an issue that does not exist.",
		entries, threadpage.PositionField, filters, contracts.MaxThreadPageLimit, contracts.DefaultThreadPageLimit)
}
