package api

import (
	"net/http"
)

var _ = declareRow(func(s *server) routeRow {
	return routeRow{
		Method: http.MethodGet, Pattern: "/projects/{key}/legion/board", Auth: authAny,
		Read:        readNoHistory,
		Description: "The Legion board of the project its path names, from what Dispatch recorded of that project's daemon and the stored per-issue Legion facts: fourteen columns (queue, design, planning, implementing, testing, reviewing, step, accepting, retro, merging, verifying, awaiting_children, awaiting_person, held, where step holds an issue at a step of a role the deployment defines and verifying a merged issue whose close waits for the checks of its Verification document), each card naming its issue's key, title, own priority, the priority it resolves to (resolved_priority: its own, else that of the nearest issue above it that has one) with the key of the issue that comes from (priority_from, null where it is the issue's own), phase and when that phase began, the slot it holds and what it uses it for (slot_use), the roles in a turn now, the issues a blocker link holds it on (for a parent in awaiting_children, the open children the daemon lists it as blocked on), what it waits on from a person, why it waits and since when (waiting) and its place in the daemon's waiting line (waiting_place), its tree root and how many issues of its tree that have not started, on no card of their own, have it as the nearest card above them (children); an issues map carrying, by issue key, the stored facts of every open issue with Legion phase work and of every issue the board shows (each card's issue and every issue of a tree a card stands in), a closed issue being in the map only through its tree; and a header with the slots in use, the slot cap, the daemon's legacy P0-holder count (p0_holders, copied without capacity arithmetic; null, never an invented 0, where the newest recorded state omits it, as current daemons do), the queue's length, the last read of the daemon with its failure, and how fresh the stored facts it serves are. 404 LEGION_NOT_CONFIGURED when the project names no daemon, 400 INVALID_PROJECT for a key that is not a project key, 404 PROJECT_NOT_FOUND for a project that does not exist.",
		Handler:     s.getLegionBoard,
		Shape: routeShape{
			Status: http.StatusOK, Response: legionBoardResponse{},
			NoETag: "Its computed_at is the clock (getLegionBoard).",
		},
		OfINFRA979: true,
	}
})
