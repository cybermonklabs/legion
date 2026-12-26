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

type mergeBotDayQuery struct {
	Repo string `query:"repo" required:"true"`
	Day  string `query:"day" required:"true"`
}

type MergeBotRecords interface {
	mergeBotShadowReads
	mergeBotStagingReads
	mergeBotTreeCheckReads
	mergeBotJournalReads
}

type mergeBotGroupsV2 struct {
	Groups []mergeBotGroupV2 `json:"groups" nullable:"false"`
}

type mergeBotShadowV2 struct {
	Groups      []mergeBotGroupV2            `json:"groups" nullable:"false"`
	QueueReads  []mergeBotQueueReadV2        `json:"queue_reads" nullable:"false"`
	Outcomes    []mergeBotOutcomeV2          `json:"outcomes" nullable:"false"`
	Runs        []mergeBotShadowRunV2        `json:"runs" nullable:"false"`
	BotRuns     []mergeBotRunV2              `json:"bot_runs" nullable:"false"`
	Failures    []mergeBotShadowFailureV2    `json:"failures" nullable:"false"`
	Diagnostics []mergeBotShadowDiagnosticV2 `json:"diagnostics" nullable:"false"`
}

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

type mergeBotMemberV2 struct {
	Number int            `json:"number"`
	Head   string         `json:"head"`
	Rank   mergeBotRankV2 `json:"rank"`
}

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

type mergeBotRankedV2 struct {
	Own       mergeBotRankBaseV2 `json:"own"`
	Effective mergeBotRankBaseV2 `json:"effective"`
}

type mergeBotRankBaseV2 struct {
	Issue     string    `json:"issue"`
	Project   string    `json:"project"`
	Board     string    `json:"board"`
	CreatedAt time.Time `json:"created_at"`
}

type mergeBotLeftOutV2 struct {
	Number       int            `json:"number"`
	Head         string         `json:"head"`
	Rank         mergeBotRankV2 `json:"rank"`
	Reason       string         `json:"reason" enum:"not_approved,ci_ok_not_passed,check_not_passed,not_mergeable,held,draft,from_fork,dispatch_claim_unknown_issue,issue_results_not_passed,issue_acceptance_not_passed,design_gate_not_open,beyond_size,waits_for_layer,stack_not_proven,waits_for_cap,not_judged,fact_not_read,left_staging"`
	Check        string         `json:"check"`
	Behind       int            `json:"behind"`
	Fact         string         `json:"fact"`
	OwnReadiness string         `json:"own_readiness,omitempty"`
}

type mergeBotQueueReadV2 struct {
	ReadAt time.Time              `json:"read_at"`
	Groups []mergeBotQueueGroupV2 `json:"groups" nullable:"false"`
}

type mergeBotQueueGroupV2 struct {
	GroupSHA string                 `json:"group_sha"`
	Entries  []mergeBotQueueEntryV2 `json:"entries" nullable:"false"`
}

type mergeBotQueueEntryV2 struct {
	Number   int    `json:"number"`
	Head     string `json:"head"`
	Position int    `json:"position"`
}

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

var mergeBotDayRefusals = []apicode.Refusal{
	undeclaredKeyRefusal, repositoryPathInvalidRefusal,
	{Condition: apicode.MergeBotDayInvalid, Code: apicode.InvalidQuery},
	{Condition: apicode.MergeBotUnconfigured, Code: apicode.FeatureOff},
}

func parseMergeBotDay(w http.ResponseWriter, r *http.Request) (repo string, day time.Time, ok bool) {
	return parseMergeBotDayQuery(w, r, v2Query[mergeBotDayQuery](r))
}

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

func mergeBotGroupV2Of(group mergebot.Group, viewer model.Viewer) mergeBotGroupV2 {
	members := make([]mergeBotMemberV2, 0, len(group.Members))
	for _, member := range group.Members {
		if mergeBotSees(viewer, member.Rank) {
			members = append(members, mergeBotMemberV2Of(member, viewer))
		}
	}
	leftOut := make([]mergeBotLeftOutV2, 0, len(group.LeftOut))
	for _, left := range group.LeftOut {
		if !mergeBotSees(viewer, left.Rank) {
			continue
		}
		answer := mergeBotLeftOutV2{Number: left.Number, Head: left.Head, Rank: mergeBotRankV2Of(left.Rank, viewer),
			Reason: string(left.Reason), Behind: left.Behind, Fact: left.Fact, OwnReadiness: left.OwnReadiness}
		answer.Check = left.Check
		if left.Behind != 0 && !mergeBotGroupSeesNumber(group, viewer, left.Behind) {
			answer.Behind = 0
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

func mergeBotMemberV2Of(member mergebot.Member, viewer model.Viewer) mergeBotMemberV2 {
	return mergeBotMemberV2{Number: member.Number, Head: member.Head, Rank: mergeBotRankV2Of(member.Rank, viewer)}
}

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

// mergeBotSeesUnplaced is whether the viewer reads a record whose project cannot be told. Such a record can be
// about any project, so only a viewer of every project reads it.
func mergeBotSeesUnplaced(viewer model.Viewer) bool {
	return viewer.All || viewer.EveryProject
}

func mergeBotSees(viewer model.Viewer, rank mergewindow.DeliveryRank) bool {
	if viewer.All {
		return true
	}
	if rank.Project != "" {
		return slices.Contains(viewer.Sees, rank.Project)
	}
	if rank.IssueKey != "" || !rank.Known {
		return mergeBotSeesUnplaced(viewer)
	}
	return true
}

func mergeBotGroupSeesNumber(group mergebot.Group, viewer model.Viewer, number int) bool {
	for _, member := range group.Members {
		if member.Number == number {
			return mergeBotSees(viewer, member.Rank)
		}
	}
	for _, left := range group.LeftOut {
		if left.Number == number {
			return mergeBotSees(viewer, left.Rank)
		}
	}
	return mergeBotSeesUnplaced(viewer)
}
