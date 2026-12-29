package api

import (
	"net/http"

	"github.com/sjawhar/envoy/internal/dispatch/store"
)

var _ = declareRow(func(s *server) routeRow {
	return routeRow{
		OwnerRules: []store.OwnerRule{store.OwnerReadsRepositoryReferences, store.OwnerReadsMergeReports},
		Method:     http.MethodGet, Pattern: "/merge-window/decisions", Caller: callerRule{Kind: callerSignedIn}, Versions: onlyV2,
		Sight:    sightOpenOnly,
		Resource: "decisions", Kind: kindReport, Read: readNoHistory,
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
			"labeled and unlabeled (event_at pull_request.updated_at). Their label_name, actor_login and actor_app_id come from the label webhook where supplied. " +
			"Every other github kind has an empty source_id. " +
			"Source dispatch is a change Dispatch made, at Dispatch's time: rank, issue_link, result, design_gate, group_started and group_ended, " +
			"with source_id the Dispatch event's id, the design-gate change's id (GET /api/v2/design-gate-changes) or the merge bot staging's id. " +
			"decided_at is when the pass of the window that judged a snapshot holding the event decided, null until one has. " +
			"verdict is held, free or unread, and empty where the event names no pull request that pass judged (a closed or draft pull request, or number 0). " +
			"changed says the verdict differs from that pull request's previous decided verdict, where no previous decision, or an empty verdict, counts as free. " +
			"mergeable is the window's mergeable reading at that pass, and holders each pull request a held verdict names, with its head, an empty list for none. " +
			"A day with no event returns an empty list. " +
			"Only readers who see every project receive latest_committed_input, the most recent input with its process decided_at, judgement and pass_id where its pass was recorded. " +
			"For those readers, pull_request makes events empty and pass_history instead gives at most 100 retained passes in ascending pass_id, with a decision for that pull request where present. " +
			"Each pass carries its predecessor where known and its full decision count. A missing decision proves absence from that pass only with complete=true. " +
			"Copy next_after_pass_id to after_pass_id and repeat through_pass_id to continue on the original tip. A missing through_pass_id means the tip or continuation was unavailable. " +
			"recorded_at is measured in the decision transaction before commit. observed_at is the database clock sampled while answering from the read snapshot. " +
			"Pass history covers only the contiguous recorded decision transactions that the returned predecessor links prove. " +
			"Other full members receive only visible events, even with pull_request and pass bounds; hidden holders are omitted without changing the verdict. " +
			"For them, the source_id of a group_started or group_ended event is empty when its staging is hidden or missing; every other kind keeps its source_id. " +
			"They receive neither proof object, and omitted proof is not a zero count or evidence of no decision. A hidden repository answers as an unknown one. " +
			"A repo that is not owner/name returns 400 INVALID_REPOSITORY. A day that is not a date returns 400 INVALID_QUERY. " +
			"This route reads stored events and makes no GitHub request.",
		Handler:  s.getMergeWindowDecisions,
		Query:    mergeWindowDecisionsQuery{},
		Shape:    routeShape{Status: http.StatusOK, Response: mergeWindowDecisionsV2{}},
		Refusals: mergeWindowDecisionsRefusals,
	}
})
