package delivery

import (
	"net/http"

	"github.com/cybermonklabs/legion/dispatch/internal/api/core"
	"github.com/cybermonklabs/legion/dispatch/internal/platform/routing"
)

var _ = core.DeclareRow(func(s *core.Server) core.RouteRow {
	return core.RouteRow{
		Method: http.MethodGet, Pattern: "/merge-window/decisions", Caller: routing.Caller{Kind: routing.CallerSignedIn}, Versions: routing.OnlyV2,
		Sight:    routing.SightOpenOnly,
		Resource: "decisions", Kind: routing.KindReport, Read: core.ReadNoHistory,
		Description: "The merge window's decision journal for repo (owner/name, read in lower case) on day (YYYY-MM-DD, UTC): " +
			"each event that can change a pull request's verdict whose event_at falls in that day, oldest first (by event_at, then as recorded). " +
			"An event gives the pull request's number (0 for main_push and ruleset_changed) and head, its kind, source and source_id, and event_at. " +
			"Source github is an event GitHub sent, at GitHub's own time: " +
			"push (opened or synchronize; source_id the new head sha; event_at pull_request.updated_at); " +
			"closed, reopened, convert_to_draft and ready_for_review (event_at pull_request.updated_at); " +
			"approved (a review submitted approved; source_id the review id; event_at its submitted_at); " +
			"changes_requested (a review submitted asking for changes, which takes that reviewer's approval away; source_id the review id; event_at its submitted_at); " +
			"review_dismissed (source_id the review id; event_at the time Dispatch recorded it, since the payload carries no time of the dismissal); " +
			"added_to_merge_queue and removed_from_merge_queue (event_at the created_at of the pull request's newest timeline event of that move, read as the event arrives, or the time Dispatch recorded it where that read fails); " +
			"base_ref_changed (a change of base branch); " +
			"main_push (a push to the default branch; head and source_id the pushed sha; event_at repository.pushed_at, or the time Dispatch recorded it where the listener forwarded none); " +
			"ruleset_changed (a repository_ruleset delivery of the window's App, of the repository or of its organization, that woke the repository's decisions and readiness reads; head empty; source_id the delivery's GUID, one event for each delivery however often it is redelivered; event_at the time Dispatch recorded it); " +
			"check_run (a completed run of a required check at an open pull request's head; source_id the check run id; event_at its completed_at, or the time Dispatch recorded it where its CI record of the head could not be read); " +
			"labeled and unlabeled (event_at pull_request.updated_at). " +
			"Every other github kind has an empty source_id. " +
			"Source dispatch is a change Dispatch made, at Dispatch's time: rank, issue_link, result, design_gate, group_started and group_ended, " +
			"with source_id the Dispatch event's id, the design-gate change's id (GET /api/v2/design-gate-changes) or the merge bot staging's id. " +
			"decided_at is when the pass of the window that judged a snapshot holding the event decided, null until one has. " +
			"verdict is held, free or unread, and empty where the event names no pull request that pass judged (a closed or draft pull request, or number 0). " +
			"changed says the verdict differs from that pull request's previous decided verdict, where no previous decision, or an empty verdict, counts as free. " +
			"mergeable is the window's mergeable reading at that pass, and holders each pull request a held verdict names, with its head, an empty list for none. " +
			"repository_reads gives three times of the window's reads of repo, whatever day is asked: " +
			"read_at, up to when its facts of the repository are current, by a read from GitHub or by the events that GitHub sent; " +
			"complete_read_at, when its newest whole read of the repository began; " +
			"and github_readiness_complete_at, when the newest sweep of the open pull requests' readiness that ended its full read began. " +
			"Either read can have left single pull requests or checks unread. " +
			"Each is null where none is recorded, and a repository that the window no longer serves keeps its last times. " +
			"A day with no event returns an empty list. " +
			"A repo that is not owner/name returns 400 INVALID_REPOSITORY. A day that is not a date returns 400 INVALID_QUERY. " +
			"This route reads what the window stored and makes no GitHub request.",
		Handler:  (&Server{Server: s}).getMergeWindowDecisions,
		Query:    mergeBotDayQuery{},
		Shape:    core.RouteShape{Status: http.StatusOK, Response: mergeWindowDecisionsV2{}},
		Refusals: mergeWindowDecisionsRefusals,
	}
})
