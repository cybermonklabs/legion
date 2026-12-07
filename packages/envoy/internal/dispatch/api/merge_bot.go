package api

import (
	"fmt"
	"net/http"
	"slices"
	"time"

	"github.com/sjawhar/envoy/internal/dispatch/api/apicode"
	"github.com/sjawhar/envoy/internal/dispatch/mergebot"
	"github.com/sjawhar/envoy/internal/dispatch/mergewindow"
	"github.com/sjawhar/envoy/internal/dispatch/model"
)

// The merge bot's reads of one repository's day (dispatch://INFRA-7964): GET
// /api/v2/merge-bot/groups and GET /api/v2/merge-bot/shadow. Neither is built yet: each
// authenticated request is answered 501 NOT_BUILT and reads nothing. The answers below are the
// records the bot keeps (mergebot.Group, mergebot.QueueRead, mergebot.Outcome) as JSON; the change
// that builds each read writes its handler and adds what else its answer carries.

// mergeBotNotBuiltRefusal is the one refusal both reads answer while they are not built.
var mergeBotNotBuiltRefusal = apicode.Refusal{Condition: apicode.RouteNotBuilt, Code: apicode.NotBuilt}

// mergeBotNotBuiltAnswers are both reads' answers beside their success while they are not built:
// the 501 that NOT_BUILT writes, in writeError's plain body, which the document then declares
// (routeShape.Also; routeShape.Refusals is for a body richer than that one).
var mergeBotNotBuiltAnswers = []routeAnswer{{Status: http.StatusNotImplemented}}

// mergeBotDayQuery is the query of both reads: the repository and the UTC day they read.
type mergeBotDayQuery struct {
	// Repo is the repository, owner/name, as DISPATCH_MERGE_WINDOW_REPOS names it.
	Repo string `query:"repo" required:"true"`
	// Day is the UTC day, YYYY-MM-DD: the records whose time falls in it.
	Day string `query:"day" required:"true"`
}

// mergeBotGroupsV2 is GET /api/v2/merge-bot/groups's answer: the groups the bot recorded for the
// repository on the day, oldest first.
type mergeBotGroupsV2 struct {
	Groups []mergeBotGroupV2 `json:"groups" nullable:"false"`
}

// mergeBotShadowV2 is GET /api/v2/merge-bot/shadow's answer: the day's groups, the queue reads
// that hold which pull requests each of GitHub's merge groups held, and the outcome of each
// pull-request head that ended, each oldest first; GitHub's merge-group runs of the day beside
// them, and the CI runs the bot started, oldest first; and each reason the day fails as the bot's
// print-only day, none where it stands.
type mergeBotShadowV2 struct {
	Groups     []mergeBotGroupV2         `json:"groups" nullable:"false"`
	QueueReads []mergeBotQueueReadV2     `json:"queue_reads" nullable:"false"`
	Outcomes   []mergeBotOutcomeV2       `json:"outcomes" nullable:"false"`
	Runs       []mergeBotShadowRunV2     `json:"runs" nullable:"false"`
	BotRuns    []mergeBotRunV2           `json:"bot_runs" nullable:"false"`
	Failures   []mergeBotShadowFailureV2 `json:"failures" nullable:"false"`
}

// mergeBotGroupV2 is one mergebot.Group: the group the bot chose at one pass of the merge window.
type mergeBotGroupV2 struct {
	ID          string              `json:"id"`
	PassAt      time.Time           `json:"pass_at"`
	BaseSHA     string              `json:"base_sha"`
	Members     []mergeBotMemberV2  `json:"members" nullable:"false"`
	Size        int                 `json:"size"`
	FailureRate float64             `json:"failure_rate"`
	Sample      int                 `json:"sample"`
	LeftOut     []mergeBotLeftOutV2 `json:"left_out" nullable:"false"`
	Mode        string              `json:"mode"`
}

// mergeBotMemberV2 is one mergebot.Member: a pull request of a group, at the head the group holds
// it at, with its delivery rank.
type mergeBotMemberV2 struct {
	Number int            `json:"number"`
	Head   string         `json:"head"`
	Rank   mergeBotRankV2 `json:"rank"`
}

// mergeBotRankV2 is a member's delivery rank (mergewindow.DeliveryRank): known is false where its
// issue could not be read, and unread then says what was not read; has_issue is false for a pull
// request with no Dispatch issue; resolved_priority is the priority the issue resolves to, which
// the rank orders by, null for none.
type mergeBotRankV2 struct {
	Known            bool   `json:"known"`
	Unread           string `json:"unread"`
	HasIssue         bool   `json:"has_issue"`
	IssueKey         string `json:"issue_key"`
	Project          string `json:"project"`
	ResolvedPriority *int   `json:"resolved_priority"`
	BoardRank        string `json:"board_rank"`
}

// mergeBotLeftOutV2 is one mergebot.LeftOut: a pull request of the admission list a group does not
// hold, why as a code (mergebot.LeftOutReason), and the detail of three codes: the check that has
// not passed for check_not_passed, the lower pull request it waits for for waits_for_layer, and
// the fact not read for fact_not_read, each empty or zero for every other code. check is empty too
// for a caller who does not see the pull request's issue.
type mergeBotLeftOutV2 struct {
	Number int    `json:"number"`
	Reason string `json:"reason" enum:"not_approved,ci_ok_not_passed,check_not_passed,not_mergeable,held,draft,issue_results_not_passed,beyond_size,waits_for_layer,waits_for_cap,not_judged,fact_not_read"`
	Check  string `json:"check"`
	Behind int    `json:"behind"`
	Fact   string `json:"fact"`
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

// mergeBotNotBuilt answers both merge bot reads while they are not built: an unauthenticated
// request as every authenticated route answers it, and any other 501 NOT_BUILT. It reads nothing
// and writes nothing.
func (s *server) mergeBotNotBuilt(w http.ResponseWriter, r *http.Request) {
	if !s.requireAuthenticated(w, r) {
		return
	}
	writeError(w, r, apicode.NotBuilt, "not built yet")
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
	query := v2Query[mergeBotDayQuery](r)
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

// mergeBotGroupV2Of is one group as both reads answer it to viewer. A pull request whose issue is
// in a project viewer does not see (mergeBotSees) is answered with nothing of that issue: a
// member's rank as known and holding an issue alone, and a left-out pull request with its check
// empty, its number, code, lower pull request and unread fact kept.
func mergeBotGroupV2Of(group mergebot.Group, viewer model.Viewer) mergeBotGroupV2 {
	members := make([]mergeBotMemberV2, 0, len(group.Members))
	for _, member := range group.Members {
		rank := member.Rank
		answer := mergeBotRankV2{Known: rank.Known, HasIssue: rank.HasIssue}
		if mergeBotSees(viewer, rank) {
			answer = mergeBotRankV2{
				Known: rank.Known, Unread: rank.Unread, HasIssue: rank.HasIssue, IssueKey: rank.IssueKey,
				Project: rank.Project, ResolvedPriority: rank.Priority, BoardRank: rank.BoardRank,
			}
		}
		members = append(members, mergeBotMemberV2{Number: member.Number, Head: member.Head, Rank: answer})
	}
	leftOut := make([]mergeBotLeftOutV2, 0, len(group.LeftOut))
	for _, left := range group.LeftOut {
		answer := mergeBotLeftOutV2{Number: left.Number, Reason: string(left.Reason), Behind: left.Behind, Fact: left.Fact}
		if mergeBotSees(viewer, left.Rank) {
			answer.Check = left.Check
		}
		leftOut = append(leftOut, answer)
	}
	return mergeBotGroupV2{
		ID: group.ID.String(), PassAt: group.PassAt.UTC(), BaseSHA: group.BaseSHA, Members: members, Size: group.Size,
		FailureRate: group.FailureRate, Sample: group.Sample, LeftOut: leftOut, Mode: group.Mode,
	}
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
