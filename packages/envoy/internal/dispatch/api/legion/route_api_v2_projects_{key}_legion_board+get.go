package legion

import (
	"net/http"
	"strings"

	"github.com/sjawhar/envoy/internal/dispatch/api/apicode"
	"github.com/sjawhar/envoy/internal/dispatch/api/core"
	"github.com/sjawhar/envoy/internal/dispatch/legion"
	"github.com/sjawhar/envoy/internal/dispatch/platform/routing"
)

var legionBoardColumnsText = func() string {
	var text strings.Builder
	text.WriteString(core.CountInWords(len(legion.Columns), "column"))
	text.WriteString(": ")
	for i, column := range legion.Columns {
		if i > 0 {
			text.WriteString(", ")
		}
		text.WriteString(column.ID)
	}
	return text.String()
}()

var _ = core.DeclareRow(func(s *core.Server) core.RouteRow {
	return core.RouteRow{
		Method: http.MethodGet, Pattern: "/projects/{key}/legion/board", Caller: routing.Caller{Kind: routing.CallerSignedIn},
		Sight: routing.SightPath, FullMembersOnly: true,
		Read: core.ReadNoHistory,
		Description: "The Legion board of the project its path names, from what Dispatch recorded of that project's daemon, with the flow numbers of the telemetry store's views. " +
			"The legion view on /ws/live sends the same body and pushes changes. The dashboard does not display the board. " +
			"The board has " + legionBoardColumnsText + ". The step column holds an issue at a step of a role its plan defines, " +
			"and the verifying column a merged issue whose close waits for the checks of its Verification document. " +
			"Each card gives its issue key, title, priority, resolved_priority (its own priority, else that of the nearest ancestor with a priority), " +
			"priority_from (the key of that ancestor, or null for its own priority), phase, slot, and roles now in a turn. " +
			"phase_since is when the issue entered its phase: when Dispatch recorded the phase changing, or when it first recorded the phase where it recorded no change. " +
			"slot_use is working, between_turns, held_children, held_person, or held_idle. It is null for an issue without its own slot. " +
			"The card gives blockers, under blocked_by and needs, each the same list, and what the issue waits on from a person. " +
			"waiting identifies ready, slot, blocked, or person, with the time since waiting began and the blocking issues, under " +
			"blocked_by and needs too. For a parent in awaiting_children, blocked_by and needs list the open " +
			"children named by the daemon, not blocker links. The card gives waiting_place, the tree root, and " +
			"children, the number of unstarted descendants without their own card for which this is the nearest ancestor card. " +
			"The Legion package defines these rules and the waiting line in SlotUse, CardWaiting, and WaitingLine. " +
			"The header gives slots in use, the slot cap, queue length, and the last daemon read and its error. " +
			"A caller who does not see every project gets the last read that is about projects they see, and one fixed sentence for its error. " +
			"The header gives p0_holders, the daemon's count of P0 holders, whose slots do not count toward the cap. " +
			"It is null, not zero, when the daemon's newest recorded state gives no count. " +
			"telemetry carries every flow number, each a row of a telemetry store view as the store answered it; Dispatch computes none. " +
			"segments and stages are the rows of events.issue_segment_figures and events.issue_stage_figures for each card's issue, " +
			"read one project at a time and only for the projects the caller sees. stage_stats and type_summaries are the rows of " +
			"events.stage_stats and events.issue_type_summaries for the project over window, the seven days up to the read. " +
			"All four leave out each step that the daemon of another project started, so they give every caller the same numbers. " +
			"telemetry.state is configured when the store answered, not_configured when the deployment sets no telemetry reader, " +
			"with the note \"telemetry not configured\", or while the project is private, when Dispatch sends the store no query and the note gives that reason, " +
			"and failed when a read failed, with the error in the note, " +
			"which for a caller who does not see every project says only that the read failed; " +
			"the four lists are then empty and the rest of the board is served. " +
			"A public project's board can hold a card of a private project: Dispatch sends the store no query about that card's issue, " +
			"the lists hold no row of it, and the note of the configured state says so. " +
			"A time that the store's answer leaves out is null, never 0. " +
			"404 LEGION_NOT_CONFIGURED when the project names no daemon, 400 INVALID_PROJECT for a key that is not a project key, " +
			"404 PROJECT_NOT_FOUND for a project that does not exist or that the caller does not see.",
		Handler:  (&Server{Server: s}).getLegionBoard,
		Refusals: []apicode.Refusal{pathProjectMalformedRefusal, core.ProjectMissingRefusal, legionUnconfiguredRefusal},
		Shape: core.RouteShape{
			Status: http.StatusOK, Response: core.LegionBoardResponse{},
			NoETag: "Its computed_at is the clock (getLegionBoard).",
		},
		Undecoded: true,
	}
})
