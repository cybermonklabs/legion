package api

import (
	"fmt"
	"net/http"

	"github.com/sjawhar/envoy/internal/dispatch/legion"
)

// firstPayloadBound is the compressed byte limit for the initial board response.
// See dispatch://INFRA-979/spec#b-r14.
const firstPayloadBound = 300 * 1024

var legionBoardColumnCount = countWord(len(legion.Columns))

var _ = declareRow(func(s *server) routeRow {
	return routeRow{
		Method: http.MethodGet, Pattern: "/projects/{key}/legion/board", Auth: authAny,
		Read: readNoHistory,
		Description: "The Legion board of the project its path names, from what Dispatch recorded of that project's daemon and the stored per-issue Legion facts: " + legionBoardColumnCount + " columns (queue, design, planning, implementing, testing, reviewing, step, accepting, retro, merging, awaiting_children, awaiting_person, held, where step holds an issue at a step of a role the deployment defines), each card naming its issue's key, title, own priority, the priority it resolves to (resolved_priority: its own, else that of the nearest issue above it that has one) with the key of the issue that comes from (priority_from, null where it is the issue's own), phase and when that phase began, the slot it holds and what it uses it for (slot_use), the roles in a turn now, the issues a blocker link holds it on (for a parent in awaiting_children, the open children the daemon lists it as blocked on), what it waits on from a person, why it waits and since when (waiting) and its place in the daemon's waiting line (waiting_place), its tree root and how many issues of its tree that have not started, on no card of their own, have it as the nearest card above them (children); an issues map carrying, by issue key, the stored facts of every open issue with Legion phase work and of every issue the board shows (each card's issue and every issue of a tree a card stands in), a closed issue being in the map only through its tree; and a header with the slots in use, the slot cap, the daemon's own number of P0 holders (p0_holders, which hold their slots outside the cap; null, never 0, where the daemon's newest recorded state gives none), the queue's length, the last read of the daemon with its failure, and how fresh the stored facts it serves are. 404 LEGION_NOT_CONFIGURED when the project names no daemon, 400 INVALID_PROJECT for a key that is not a project key, 404 PROJECT_NOT_FOUND for a project that does not exist." +
			" The legion view on /ws/live sends the same body and pushes changes. The dashboard does not display " +
			"the board. The board has " + legionBoardColumnCount + " columns: queue, design, planning, implementing, testing, " +
			"reviewing, step, accepting, retro, merging, awaiting_children, awaiting_person, and held. Each card " +
			"gives its issue key, title, priority, resolved_priority, priority_from, phase, phase start time, " +
			"slot, and roles now in a turn. slot_use is working, between_turns, held_children, held_person, or " +
			"held_idle. It is null for an issue without its own slot. The card gives blockers and what the issue " +
			"waits on from a person. waiting identifies ready, slot, blocked, or person, with the time since " +
			"waiting began and the blocking issues. For a parent in awaiting_children, blocked_by lists the open " +
			"children named by the daemon, not blocker links. The card gives waiting_place, the tree root, and " +
			"the number of unstarted descendants assigned to the card. The Legion package defines these rules and " +
			"the waiting line in SlotUse, CardWaiting, and WaitingLine. The facts consumer uses the same rules. " +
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
			"The age grows from the last pass that held no such observation.",
		Handler:    s.getLegionBoard,
		Shape:      routeShape{Status: http.StatusOK, Response: legionBoardResponse{}},
		OfINFRA979: true,
	}
})
