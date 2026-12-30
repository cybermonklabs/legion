package api

import (
	"net/http"

	"github.com/sjawhar/envoy/internal/dispatch/api/core"
	"github.com/sjawhar/envoy/internal/dispatch/store"
)

var _ = core.DeclareRow(func(s *core.Server) core.RouteRow {
	return core.RouteRow{
		Method: http.MethodGet, Pattern: "/merge-window/decisions", Caller: core.CallerRule{Kind: core.CallerSignedInForAPI}, Versions: core.OnlyV2ForAPI,
		OwnerRules: []store.OwnerRule{store.OwnerReadsRepositoryReferences},
		Sight:      core.SightOpenOnlyForAPI,
		Resource:   "decisions", Kind: core.KindReportForAPI, Read: core.ReadNoHistory,
		Description: "The merge window's decision journal for repo (owner/name, read in lower case) on day (YYYY-MM-DD, UTC): " +
			"each event that can change a pull request's verdict whose event_at falls in that day, oldest first (by event_at, then as recorded). " +
			"An event gives the pull request's number (0 for main_push) and head, its kind, source and source_id, and event_at. " +
			"Source github is an event GitHub sent, at GitHub's own time: " +
			"push (opened or synchronize; source_id the new head sha; event_at pull_request.updated_at); " +
			"closed, reopened, convert_to_draft and ready_for_review (event_at pull_request.updated_at); " +
			"approved (a review submitted approved; source_id the review id; event_at its submitted_at); " +
			"changes_requested (a review submitted asking for changes, which takes that reviewer's approval away; source_id the review id; event_at its submitted_at); " +
			"review_dismissed (source_id the review id; event_at the time Dispatch recorded it, since the payload carries no time of the dismissal); " +
			"added_to_merge_queue and removed_from_merge_queue (event_at the created_at of the pull request's newest timeline event of that move, read as the event arrives; a move whose read fails is not journalled); " +
			"base_ref_changed (a change of base branch); " +
			"main_push (a push to the default branch; head and source_id the pushed sha; event_at repository.pushed_at, or the time Dispatch recorded it where the listener forwarded none); " +
			"check_run (a completed run of a required check at an open pull request's head; source_id the check run id; event_at its completed_at, or the time Dispatch recorded it where its CI record of the head could not be read); " +
			"labeled and unlabeled (event_at pull_request.updated_at). " +
			"To a caller who does not see every project, an event of a pull request that the caller cannot read is omitted, a holder that the caller cannot read is omitted without changing the verdict, " +
			"and the source_id of a group_started or group_ended event is empty when its staging is hidden or missing; every other kind keeps its source_id. " +
			"A repository hidden from the caller answers as an unknown repository, with an empty list. " +
			"Every other github kind has an empty source_id. " +
			"Source dispatch is a change Dispatch made, at Dispatch's time: rank, issue_link, result, design_gate, group_started and group_ended, " +
			"with source_id the Dispatch event's id, the design-gate change's id (GET /api/v2/design-gate-changes) or the merge bot staging's id. " +
			"decided_at is when the pass of the window that judged a snapshot holding the event decided, null until one has. " +
			"verdict is held, free or unread, and empty where the event names no pull request that pass judged (a closed or draft pull request, or number 0). " +
			"changed says the verdict differs from that pull request's previous decided verdict, where no previous decision, or an empty verdict, counts as free. " +
			"mergeable is the window's mergeable reading at that pass, and holders each pull request a held verdict names, with its head, an empty list for none. " +
			"A day with no event returns an empty list. " +
			"A repo that is not owner/name returns 400 INVALID_REPOSITORY. A day that is not a date returns 400 INVALID_QUERY. " +
			"This route reads stored events and makes no GitHub request.",
		Handler:  (&server{Server: s}).getMergeWindowDecisions,
		Query:    mergeBotDayQuery{},
		Shape:    core.RouteShape{Status: http.StatusOK, Response: mergeWindowDecisionsV2{}},
		Refusals: mergeWindowDecisionsRefusals,
	}
})
