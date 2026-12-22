package api

import (
	"fmt"
	"net/http"
	"strings"

	"github.com/sjawhar/envoy/internal/dispatch/api/apicode"
	"github.com/sjawhar/envoy/internal/dispatch/legion"
)

// firstPayloadBound is the compressed byte limit for the initial board response.
const firstPayloadBound = 300 * 1024

var legionBoardColumnsText = func() string {
	var text strings.Builder
	text.WriteString(countInWords(len(legion.Columns), "column"))
	text.WriteString(": ")
	for i, column := range legion.Columns {
		if i > 0 {
			text.WriteString(", ")
		}
		text.WriteString(column.ID)
	}
	return text.String()
}()

var _ = declareRow(func(s *server) routeRow {
	return routeRow{
		Method: http.MethodGet, Pattern: "/projects/{key}/legion/board", Auth: authAny,
		Sight: sightPath,
		Read:  readNoHistory,
		Description: "The Legion board of the project its path names, from what Dispatch recorded of that project's daemon and the stored per-issue Legion facts. " +
			"The legion view on /ws/live sends the same body and pushes changes. The dashboard does not display the board. " +
			"The board has " + legionBoardColumnsText + ". The step column holds an issue at a step of a role the deployment defines, " +
			"and the verifying column a merged issue whose close waits for the checks of its Verification document. " +
			"Each card gives its issue key, title, priority, resolved_priority (its own priority, else that of the nearest ancestor with a priority), " +
			"priority_from (the key of that ancestor, or null for its own priority), phase, phase start time, slot, and roles now in a turn. " +
			"slot_use is working, between_turns, held_children, held_person, or held_idle. It is null for an issue without its own slot. " +
			"The card gives blockers, under blocked_by and needs, each the same list, and what the issue waits on from a person. " +
			"waiting identifies ready, slot, blocked, or person, with the time since waiting began and the blocking issues, under " +
			"blocked_by and needs too. For a parent in awaiting_children, blocked_by and needs list the open " +
			"children named by the daemon, not blocker links. The card gives waiting_place, the tree root, and " +
			"children, the number of unstarted descendants without their own card for which this is the nearest ancestor card. " +
			"The Legion package defines these rules and the waiting line in SlotUse, CardWaiting, and WaitingLine. The facts consumer uses the same rules. " +
			"The response has an issues map carrying, by issue key, the stored facts of every open issue with Legion phase work and of every issue the board shows " +
			"(each card's issue and every issue of a tree a card stands in), a closed issue being in the map only through its tree. " +
			"Each issue entry gives hours per column, including retro, work time, review rounds, tree root and " +
			"depth, slot hours, the reason for waiting, and update time. The response grows moving values, " +
			"including work hours and the last moment of work, from the latest stored input to read time. For an " +
			"entry with moving values, as_of is the read time. growth gives hours per hour for work_hours, " +
			"slot_hours, and moving hours_by_phase columns. work_last_at has rate 1 while work remains open, " +
			"otherwise 0. To advance a value to another time, add its rate times the hours since as_of. as_of and " +
			"growth are null when the entry has no moving value. A closed issue can still accrue slot hours if it " +
			"never released its slot. Omitting timestamps and rates for fixed entries reduces the compressed size " +
			"of the initial board response. Distinct timestamps in closed rows compress poorly. " +
			fmt.Sprintf("In a large project, sending as_of and growth for every entry pushed the initial response above the %d KiB compressed limit. ", firstPayloadBound>>10) +
			"The live legion " +
			"view sends an entire issues entry when a stored value changes. The revision excludes as_of and " +
			"values changed only by elapsed time. A new entry uses values as of the recompute. Three index reads " +
			"take disjoint sets from the stored facts. issue_facts_closed finds open rows. issue_facts_root finds " +
			"closed rows in shown trees. The primary key finds other closed rows with cards. The database uses a " +
			"cached generic plan with plan_cache_mode = force_generic_plan. The open-row read checks no list of " +
			"cards or tree roots. The header gives slots in use, the slot cap, queue length, the last daemon read " +
			"and its error. facts_updated_at is the oldest update time of the returned facts, not of all project " +
			"facts. The header also gives facts_cursor_age_seconds. facts_cursor_age_seconds measures the " +
			"deployment-wide facts consumer and is null when it has not committed a cursor. If the consumer holds " +
			"an observation with a timestamp ahead of its pass, the observation cursor's stamp does not advance. " +
			"The age grows from the last pass that held no such observation, and from the last pass that read a " +
			"page: a pass that finds every feed at its head writes no stamp. " +
			"The header gives p0_holders, the daemon's count of P0 holders, whose slots do not count toward the cap. " +
			"It is null, not zero, when the daemon's newest recorded state gives no count. " +
			"404 LEGION_NOT_CONFIGURED when the project names no daemon, 400 INVALID_PROJECT for a key that is not a project key, " +
			"404 PROJECT_NOT_FOUND for a project that does not exist.",
		Handler:  s.getLegionBoard,
		Refusals: []apicode.Refusal{pathProjectMalformedRefusal, projectMissingRefusal, legionUnconfiguredRefusal},
		Shape: routeShape{
			Status: http.StatusOK, Response: legionBoardResponse{},
			NoETag: "Its computed_at is the clock (getLegionBoard).",
		},
		OfINFRA979: true,
	}
})
