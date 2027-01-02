package mergebot

import (
	"net/http"

	"github.com/danielgtaylor/huma/v2"

	"github.com/sjawhar/envoy/dispatchwire"
	wire "github.com/sjawhar/envoy/dispatchwire/mergebot"
	"github.com/sjawhar/envoy/internal/dispatch/api/apicode"
	"github.com/sjawhar/envoy/internal/dispatch/platform/keyset"
	"github.com/sjawhar/envoy/internal/dispatch/platform/resource"
	"github.com/sjawhar/envoy/internal/dispatch/platform/routing"
)

// DecisionPaging pages a day's events of the merge window's decision journal.
var DecisionPaging = resource.PagedBy(keyset.Order{Name: "day", Fixed: true, Columns: []keyset.Column{
	{SQL: "event_at", Type: keyset.Time}, {SQL: "id", Type: keyset.Integer},
}})

var Decisions = routing.Declare(Operations, routing.Operation[DecisionsInput, DecisionsAnswer]{
	Huma: huma.Operation{
		Method: http.MethodGet,
		Path:   "/merge-window/decisions",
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
			"with source_id the Dispatch event's id, the design-gate change's id (GET /api/internal/design-gate-changes) or the merge bot staging's id. " +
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
			"A request without one of them, or with one of them twice, returns 400 INVALID_INPUT. " +
			"This route reads what the window stored and makes no GitHub request.",
	},
	Policy: recordList("decisions", DecisionPaging, windowPolicy),
})

type DecisionsInput struct {
	DayInput
	resource.TokenPage
}

type DecisionsAnswer struct {
	Body wire.MergeWindowDecisionListV2
}

// LabelWrites says what the writes of the held label are, at each address that answers them.
const LabelWrites = "The merge window's writes of the merge-window:held label for repo (owner/name, read in lower case) on day (YYYY-MM-DD, UTC): " +
	"each write written that day, oldest first (by written_at, then as recorded). " +
	"A write gives the pull request's number, the head the window judged, its action (add or remove), " +
	"when it was written, and its outcome: written, absent (a remove of a label the pull request did not hold), failed (GitHub refused it, or it was never sent) " +
	"or unknown (it ended with no answer, a server error or an unreadable answer, so it may have landed). " +
	"The window writes the label of a repository of DISPATCH_MERGE_WINDOW_CI_GATE after each decision, to match the verdict, " +
	"sending again at the next pass each label a failed write, or one of unknown outcome, left unmatched, " +
	"and removes its own adds, those of unknown outcome included, from the open pull requests of a repository that left that setting. " +
	"A day with no write returns an empty list."

// LabelPaging pages a day's writes of the merge window's held label.
var LabelPaging = resource.PagedBy(keyset.Order{Name: "day", Fixed: true, Columns: []keyset.Column{
	{SQL: "written_at", Type: keyset.Time}, {SQL: "id", Type: keyset.Integer},
}})

var Labels = routing.Declare(Operations, routing.Operation[LabelsInput, LabelsAnswer]{
	Huma: huma.Operation{
		Method: http.MethodGet,
		Path:   "/merge-window/labels",
		Description: LabelWrites +
			" A repo that is not owner/name returns 400 INVALID_REPOSITORY. A day that is not a date returns 400 INVALID_QUERY. " +
			"A request without one of them, or with one of them twice, returns 400 INVALID_INPUT. " +
			"This route reads stored writes and makes no GitHub request.",
	},
	Policy: recordList("labels", LabelPaging, windowPolicy),
})

type LabelsInput struct {
	DayInput
	resource.TokenPage
}

type LabelsAnswer struct {
	Body dispatchwire.List[wire.MergeWindowLabelWriteV2]
}

var windowPolicy = routing.Policy{
	Caller: signedIn, Sight: routing.SightOpenOnly, Read: noHistory,
	Programs: []routing.Program{routing.MergeBotCheck},
	Refusals: []apicode.Refusal{valueInvalid, repositoryInvalid, dayInvalid},
}
