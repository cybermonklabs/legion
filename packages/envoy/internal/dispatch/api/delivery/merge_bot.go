package delivery

import (
	"fmt"
	"net/http"
	"slices"
	"time"

	"github.com/sjawhar/envoy/internal/dispatch/api/apicode"
	"github.com/sjawhar/envoy/internal/dispatch/api/core"
	"github.com/sjawhar/envoy/internal/dispatch/delivery"
	"github.com/sjawhar/envoy/internal/dispatch/deliveryrank"
	"github.com/sjawhar/envoy/internal/dispatch/mergebot"
	"github.com/sjawhar/envoy/internal/dispatch/mergewindow"
	"github.com/sjawhar/envoy/internal/dispatch/model"
	"github.com/sjawhar/envoy/internal/dispatch/reponame"
)

type mergeBotDayQuery struct {
	Repo string `query:"repo" required:"true"`
	Day  string `query:"day" required:"true"`
}

type mergeBotGroupsV2 struct {
	Groups []mergeBotGroupV2 `json:"groups" nullable:"false"`
}

var mergeBotDayRefusals = []apicode.Refusal{
	core.UndeclaredKeyRefusal, core.RepositoryPathInvalidRefusal,
	{Condition: apicode.MergeBotDayInvalid, Code: apicode.InvalidQuery},
	{Condition: apicode.MergeBotUnconfigured, Code: apicode.FeatureOff},
}

var mergeBotGroupDayRefusals = append(slices.Clone(mergeBotDayRefusals),
	apicode.Refusal{Condition: apicode.MergeBotDayBeforeRetention, Code: apicode.MergeBotDayNotKept})

func parseMergeBotDay(w http.ResponseWriter, r *http.Request) (repo string, day time.Time, ok bool) {
	return parseMergeBotDayQuery(w, r, core.V2Query[mergeBotDayQuery](r))
}

func parseReportRepo(w http.ResponseWriter, r *http.Request, raw string) (repo string, ok bool) {
	owner, name, err := reponame.Key(raw)
	if err != nil {
		core.WriteError(w, r, apicode.InvalidRepository, err.Error())
		return "", false
	}
	return owner + "/" + name, true
}

func parseMergeBotDayQuery(w http.ResponseWriter, r *http.Request, query mergeBotDayQuery) (repo string, day time.Time, ok bool) {
	repo, day, refused := mergeBotDayOf(query.Repo, query.Day)
	if refused != nil {
		core.WriteError(w, r, refused.Code, refused.Message)
		return "", time.Time{}, false
	}
	return repo, day, true
}

func mergeBotDayOf(rawRepo, rawDay string) (repo string, day time.Time, refused *apicode.Refused) {
	owner, name, err := reponame.Key(rawRepo)
	if err != nil {
		return "", time.Time{}, apicode.Refuse(apicode.InvalidRepository, "%s", err)
	}
	day, err = time.Parse(time.DateOnly, rawDay)
	if err != nil {
		return "", time.Time{}, apicode.Refuse(apicode.InvalidQuery, "day must be a UTC date, YYYY-MM-DD (got %q)", rawDay)
	}
	return owner + "/" + name, day, nil
}

func mergeBotDayNotKept(day, now time.Time) *apicode.Refused {
	if day.AddDate(0, 0, 1).After(now.UTC().Add(-delivery.MergeBotRecordRetention)) {
		return nil
	}
	return apicode.Refuse(apicode.MergeBotDayNotKept, "merge bot groups for %s are not kept", day.Format(time.DateOnly))
}

func mergeBotGroupV2Of(group mergebot.Group, sight mergeBotSight) mergeBotGroupV2 {
	members := make([]mergeBotMemberV2, 0, len(group.Members))
	for _, member := range group.Members {
		members = append(members, mergeBotMemberV2Of(member, sight))
	}
	leftOut := make([]mergeBotLeftOutV2, 0, len(group.LeftOut))
	for _, left := range group.LeftOut {
		answer := mergeBotLeftOutV2{Number: left.Number, Head: left.Head, Rank: mergeBotRankV2Of(left.Number, left.Rank, sight),
			Reason: string(left.Reason), Behind: left.Behind, Fact: left.Fact, OwnReadiness: left.OwnReadiness}
		if !sight.hidden[left.Number] {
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

func mergeBotMemberV2Of(member mergebot.Member, sight mergeBotSight) mergeBotMemberV2 {
	return mergeBotMemberV2{Number: member.Number, Head: member.Head, Rank: mergeBotRankV2Of(member.Number, member.Rank, sight)}
}

func mergeBotRankV2Of(number int, rank mergewindow.DeliveryRank, sight mergeBotSight) mergeBotRankV2 {
	if sight.hidden[number] {
		return mergeBotRankV2{Known: rank.Known, HasIssue: rank.HasIssue}
	}
	return mergeBotRankV2{
		Known: rank.Known, Unread: rank.Unread, HasIssue: rank.HasIssue, IssueKey: rank.IssueKey,
		Project: rank.Project, ResolvedPriority: rank.Priority, BoardRank: rank.BoardRank,
		Ranked: mergeBotRankedV2Of(rank, sight.viewer),
	}
}

func mergeBotRankedV2Of(rank mergewindow.DeliveryRank, viewer model.Viewer) *mergeBotRankedV2 {
	own, effective := rank.Ranked.Own, rank.Ranked.Effective
	if !rank.Known || !rank.HasIssue || own.Issue == "" || effective.Issue == "" || !viewer.Reads(effective.Project) {
		return nil
	}
	base := func(b deliveryrank.Base) mergeBotRankBaseV2 {
		return mergeBotRankBaseV2{Issue: b.Issue, Project: b.Project, Board: b.Board, CreatedAt: b.CreatedAt.UTC()}
	}
	return &mergeBotRankedV2{Own: base(own), Effective: base(effective)}
}
