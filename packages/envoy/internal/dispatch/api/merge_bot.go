package api

import (
	"fmt"
	"net/http"
	"slices"
	"time"

	"github.com/sjawhar/envoy/internal/dispatch/api/apicode"
	"github.com/sjawhar/envoy/internal/dispatch/deliveryrank"
	"github.com/sjawhar/envoy/internal/dispatch/mergebot"
	"github.com/sjawhar/envoy/internal/dispatch/mergewindow"
	"github.com/sjawhar/envoy/internal/dispatch/model"
)

// The merge bot's reads of one repository's day: GET
// /api/v2/merge-bot/groups, the groups the bot recorded (merge_bot_groups.go), and GET
// /api/v2/merge-bot/shadow, the bot's print-only day beside GitHub's merge-group runs
// (merge_bot_shadow.go). The answers below are the records the bot keeps (mergebot.Group,
// mergebot.QueueRead, mergebot.Outcome) as JSON, which both reads share.

// mergeBotDayQuery is the query of both reads: the repository and the UTC day they read.
type mergeBotDayQuery struct {
	// Repo is the repository, owner/name, as DISPATCH_MERGE_WINDOW_REPOS names it.
	Repo string `query:"repo" required:"true"`
	// Day is the UTC day, YYYY-MM-DD: the records whose time falls in it.
	Day string `query:"day" required:"true"`
}

// MergeBotRecords combines the read-only dependencies of the four merge-bot reports.
// Each report helper takes only its own reader.
type MergeBotRecords interface {
	mergeBotShadowReads
	mergeBotStagingReads
	mergeBotTreeCheckReads
	mergeBotJournalReads
}

// mergeBotGroupsV2 is GET /api/v2/merge-bot/groups's answer: the groups the bot recorded for the
// repository on the day, oldest first.
type mergeBotGroupsV2 struct {
	Groups []mergeBotGroupV2 `json:"groups" nullable:"false"`
}

// mergeBotShadowV2 is GET /api/v2/merge-bot/shadow's answer: the day's groups, the queue reads
// that hold which pull requests each of GitHub's merge groups held, and the outcome of each
// pull-request head that ended, each oldest first; GitHub's merge-group runs of the day beside
// them, and the CI runs the bot started, oldest first. Failures decide whether the print-only
// record stands; diagnostics describe comparison coverage without changing that decision.
type mergeBotShadowV2 struct {
	Groups      []mergeBotGroupV2            `json:"groups" nullable:"false"`
	QueueReads  []mergeBotQueueReadV2        `json:"queue_reads" nullable:"false"`
	Outcomes    []mergeBotOutcomeV2          `json:"outcomes" nullable:"false"`
	Runs        []mergeBotShadowRunV2        `json:"runs" nullable:"false"`
	BotRuns     []mergeBotRunV2              `json:"bot_runs" nullable:"false"`
	Failures    []mergeBotShadowFailureV2    `json:"failures" nullable:"false"`
	Diagnostics []mergeBotShadowDiagnosticV2 `json:"diagnostics" nullable:"false"`
}

// mergeBotGroupV2 is one mergebot.Group: the group the bot chose at one pass of the merge window.
// Judgement is the database-issued number of the pass that judged it (mergebot.Group.Judgement):
// Dispatch orders a day's groups by it, then by pass_at and id (DayGroups), and so does the latest
// group at or before a time (GroupAtOrBefore). A recheck of the same judgement that changed the
// group has its judgement and a later pass_at. Waits is why the group, once its staging passes,
// does not land yet:
// ruleset_not_cut_over while the rules GitHub applies to the default branch do not require
// merge-bot from the bot's App or still hold a merge_queue rule; null where nothing holds it back.
type mergeBotGroupV2 struct {
	ID        string              `json:"id"`
	PassAt    time.Time           `json:"pass_at"`
	Judgement int64               `json:"judgement"`
	BaseSHA   string              `json:"base_sha"`
	Members   []mergeBotMemberV2  `json:"members" nullable:"false"`
	Size      int                 `json:"size"`
	LeftOut   []mergeBotLeftOutV2 `json:"left_out" nullable:"false"`
	Mode      string              `json:"mode"`
	Waits     *string             `json:"waits" enum:"ruleset_not_cut_over"`
}

// mergeBotMemberV2 is one mergebot.Member: a pull request of a group, at the head the group holds
// it at, with its delivery rank.
type mergeBotMemberV2 struct {
	Number int            `json:"number"`
	Head   string         `json:"head"`
	Rank   mergeBotRankV2 `json:"rank"`
}

// mergeBotRankV2 is the delivery rank (mergewindow.DeliveryRank) of a member or a left-out pull
// request. known is false where the issue could not be read, and unread says what was not read.
// has_issue is false for a pull request with no Dispatch issue. resolved_priority and board_rank
// retain issue metadata. ranked holds the ordering inputs for mergewindow.CompareRank, or null
// if there is no issue, the inputs were not read or recorded, or the caller cannot see them.
type mergeBotRankV2 struct {
	Known            bool              `json:"known"`
	Unread           string            `json:"unread"`
	HasIssue         bool              `json:"has_issue"`
	IssueKey         string            `json:"issue_key"`
	Project          string            `json:"project"`
	ResolvedPriority *int              `json:"resolved_priority"`
	BoardRank        string            `json:"board_rank"`
	Ranked           *mergeBotRankedV2 `json:"ranked"`
}

// mergeBotRankedV2 is a rank's ordering inputs (deliveryrank.Ranked): the issue's own rank and its
// effective rank, the highest of its own and each rank it inherits.
type mergeBotRankedV2 struct {
	Own       mergeBotRankBaseV2 `json:"own"`
	Effective mergeBotRankBaseV2 `json:"effective"`
}

// mergeBotRankBaseV2 is one issue's own rank (deliveryrank.Base): its key, its project, its board
// rank and its creation time, which order it in that sequence.
type mergeBotRankBaseV2 struct {
	Issue     string    `json:"issue"`
	Project   string    `json:"project"`
	Board     string    `json:"board"`
	CreatedAt time.Time `json:"created_at"`
}

// mergeBotLeftOutV2 is one omitted pull request, its judged head, its delivery rank, and its
// reason code. On a stack_not_proven row, OwnReadiness gives ready or the layer's readiness reason.
// Check names a failed check and is empty when the caller cannot see the issue. Behind names a
// lower pull request and Fact names an unread fact.
type mergeBotLeftOutV2 struct {
	Number       int            `json:"number"`
	Head         string         `json:"head"`
	Rank         mergeBotRankV2 `json:"rank"`
	Reason       string         `json:"reason" enum:"not_approved,ci_ok_not_passed,check_not_passed,not_mergeable,held,draft,dispatch_claim_unknown_issue,issue_results_not_passed,issue_acceptance_not_passed,design_gate_not_open,beyond_size,waits_for_layer,stack_not_proven,waits_for_cap,not_judged,fact_not_read,left_staging"`
	Check        string         `json:"check"`
	Behind       int            `json:"behind"`
	Fact         string         `json:"fact"`
	OwnReadiness string         `json:"own_readiness,omitempty"`
}

// mergeBotQueueReadV2 is one mergebot.QueueRead: a read of the merge queue, begun at read_at, with
// its entries by merge group.
type mergeBotQueueReadV2 struct {
	ReadAt time.Time              `json:"read_at"`
	Groups []mergeBotQueueGroupV2 `json:"groups" nullable:"false"`
}

// mergeBotQueueGroupV2 is one mergebot.QueueGroup: the entries the merge group with head commit
// group_sha holds, front first, group_sha empty for those GitHub builds no merge group for.
type mergeBotQueueGroupV2 struct {
	GroupSHA string                 `json:"group_sha"`
	Entries  []mergeBotQueueEntryV2 `json:"entries" nullable:"false"`
}

// mergeBotQueueEntryV2 is one mergebot.QueueEntry: the pull request an entry names, at the head it
// names, and its place in the queue.
type mergeBotQueueEntryV2 struct {
	Number   int    `json:"number"`
	Head     string `json:"head"`
	Position int    `json:"position"`
}

// mergeBotOutcomeV2 is one mergebot.Outcome: how one pull-request head ended, and when (ended_at).
// group_sha, group_id, run and test are null for none.
type mergeBotOutcomeV2 struct {
	Number   int       `json:"number"`
	Head     string    `json:"head"`
	Kind     string    `json:"kind" enum:"landed,left_own_failure,left_other"`
	EndedAt  time.Time `json:"ended_at"`
	GroupSHA *string   `json:"group_sha"`
	GroupID  *string   `json:"group_id"`
	Run      *int64    `json:"run"`
	Test     *string   `json:"test"`
}

// mergeBotDayRefusals are the refusals of both reads' query (parseMergeBotDay) and of a Dispatch
// that holds no merge bot records.
var mergeBotDayRefusals = []apicode.Refusal{
	undeclaredKeyRefusal, repositoryPathInvalidRefusal,
	{Condition: apicode.MergeBotDayInvalid, Code: apicode.InvalidQuery},
	{Condition: apicode.MergeBotUnconfigured, Code: apicode.FeatureOff},
}

// parseMergeBotDay reads both reads' query: repo, an owner/name GitHub allows, and day, a UTC date
// YYYY-MM-DD, as the start of that day. A repo GitHub allows no such name for is 400
// INVALID_REPOSITORY and a day that is no date 400 INVALID_QUERY, written to w, and ok is false.
func parseMergeBotDay(w http.ResponseWriter, r *http.Request) (repo string, day time.Time, ok bool) {
	return parseMergeBotDayQuery(w, r, v2Query[mergeBotDayQuery](r))
}

// parseMergeBotDayQuery is parseMergeBotDay of a route whose query embeds mergeBotDayQuery.
func parseMergeBotDayQuery(w http.ResponseWriter, r *http.Request, query mergeBotDayQuery) (repo string, day time.Time, ok bool) {
	owner, name, err := parseSourceRepo(query.Repo)
	if err != nil {
		writeError(w, r, apicode.InvalidRepository, fmt.Sprintf(`repo must name a repository "owner/name" (got %q)`, query.Repo))
		return "", time.Time{}, false
	}
	day, err = time.Parse(time.DateOnly, query.Day)
	if err != nil {
		writeError(w, r, apicode.InvalidQuery, fmt.Sprintf("day must be a UTC date, YYYY-MM-DD (got %q)", query.Day))
		return "", time.Time{}, false
	}
	return owner + "/" + name, day, true
}

// mergeBotGroupV2Of answers one group to viewer. An invisible issue retains the pull request's
// number and judged head but redacts the omitted row's check and each rank's details.
func mergeBotGroupV2Of(group mergebot.Group, viewer model.Viewer) mergeBotGroupV2 {
	members := make([]mergeBotMemberV2, 0, len(group.Members))
	for _, member := range group.Members {
		members = append(members, mergeBotMemberV2Of(member, viewer))
	}
	leftOut := make([]mergeBotLeftOutV2, 0, len(group.LeftOut))
	for _, left := range group.LeftOut {
		answer := mergeBotLeftOutV2{Number: left.Number, Head: left.Head, Rank: mergeBotRankV2Of(left.Rank, viewer),
			Reason: string(left.Reason), Behind: left.Behind, Fact: left.Fact, OwnReadiness: left.OwnReadiness}
		if mergeBotSees(viewer, left.Rank) {
			answer.Check = left.Check
		}
		leftOut = append(leftOut, answer)
	}
	var waits *string
	if group.Waits != "" {
		waits = new(string(group.Waits))
	}
	return mergeBotGroupV2{
		ID: group.ID.String(), PassAt: group.PassAt.UTC(), Judgement: group.Judgement, BaseSHA: group.BaseSHA, Members: members,
		Size: group.Size, LeftOut: leftOut, Mode: group.Mode, Waits: waits,
	}
}

// mergeBotMemberV2Of preserves the public head and redacts ranks of unseen projects.
func mergeBotMemberV2Of(member mergebot.Member, viewer model.Viewer) mergeBotMemberV2 {
	return mergeBotMemberV2{Number: member.Number, Head: member.Head, Rank: mergeBotRankV2Of(member.Rank, viewer)}
}

// mergeBotRankV2Of answers rank to viewer only where the issue is visible (mergeBotSees).
// Only whether the rank is known and whether the pull request has an issue are always visible.
func mergeBotRankV2Of(rank mergewindow.DeliveryRank, viewer model.Viewer) mergeBotRankV2 {
	if !mergeBotSees(viewer, rank) {
		return mergeBotRankV2{Known: rank.Known, HasIssue: rank.HasIssue}
	}
	return mergeBotRankV2{
		Known: rank.Known, Unread: rank.Unread, HasIssue: rank.HasIssue, IssueKey: rank.IssueKey,
		Project: rank.Project, ResolvedPriority: rank.Priority, BoardRank: rank.BoardRank,
		Ranked: mergeBotRankedV2Of(rank, viewer),
	}
}

// mergeBotRankedV2Of is rank's ordering inputs as viewer may read them: none for a rank with no
// issue, not read, or recorded with none, and none where viewer does not see the project of the
// issue that lends the effective rank, since its key and board rank are that issue's.
func mergeBotRankedV2Of(rank mergewindow.DeliveryRank, viewer model.Viewer) *mergeBotRankedV2 {
	own, effective := rank.Ranked.Own, rank.Ranked.Effective
	if !rank.Known || !rank.HasIssue || own.Issue == "" || effective.Issue == "" || !viewerReads(viewer, effective.Project) {
		return nil
	}
	base := func(b deliveryrank.Base) mergeBotRankBaseV2 {
		return mergeBotRankBaseV2{Issue: b.Issue, Project: b.Project, Board: b.Board, CreatedAt: b.CreatedAt.UTC()}
	}
	return &mergeBotRankedV2{Own: base(own), Effective: base(effective)}
}

// mergeBotSees reports whether viewer may read what rank names of a pull request's issue: a rank
// that names no issue, or one whose project viewer sees (model.Viewer.Sees, or every project for
// the server's own viewer).
func mergeBotSees(viewer model.Viewer, rank mergewindow.DeliveryRank) bool {
	if rank.IssueKey == "" && rank.Project == "" {
		return true
	}
	return viewer.All || slices.Contains(viewer.Sees, rank.Project)
}
