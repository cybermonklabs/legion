package delivery

import (
	"context"
	"fmt"
	"maps"
	"net/http"
	"slices"
	"time"

	"github.com/google/uuid"

	"github.com/sjawhar/envoy/internal/dispatch/api/apicode"
	"github.com/sjawhar/envoy/internal/dispatch/api/core"
	"github.com/sjawhar/envoy/internal/dispatch/mergebot"
	"github.com/sjawhar/envoy/internal/dispatch/model"
	"github.com/sjawhar/envoy/internal/dispatch/store"
)

type mergeBotStagingsV2 struct {
	Stagings []mergeBotStagingV2 `json:"stagings" nullable:"false"`
}

type mergeBotStagingV2 struct {
	ID        string                    `json:"id"`
	GroupID   string                    `json:"group_id"`
	HalfOf    *string                   `json:"half_of"`
	BaseSHA   string                    `json:"base_sha"`
	SHA       string                    `json:"sha"`
	Tree      string                    `json:"tree"`
	StartedAt time.Time                 `json:"started_at"`
	EndedAt   *time.Time                `json:"ended_at"`
	Verdict   string                    `json:"verdict"`
	Members   []mergeBotMemberV2        `json:"members" nullable:"false"`
	Pushes    []mergeBotStagingPushV2   `json:"pushes" nullable:"false"`
	Cancels   []mergeBotStagingCancelV2 `json:"cancels" nullable:"false"`
	Retried   []string                  `json:"retried" nullable:"false"`
	Left      []mergeBotStagingLeftV2   `json:"left" nullable:"false"`
}

type mergeBotStagingPushV2 struct {
	N          int                   `json:"n"`
	Ref        string                `json:"ref"`
	Reason     string                `json:"reason" enum:"first,outside_cancel,runs_again,retry"`
	IntendedAt time.Time             `json:"intended_at"`
	SentAt     *time.Time            `json:"sent_at"`
	Run        int64                 `json:"run"`
	RunURL     string                `json:"run_url"`
	Retry      []mergeBotRetryPairV2 `json:"retry" nullable:"false"`
	BaseRuns   []mergebot.BaseRun    `json:"base_runs" nullable:"false"`
}

type mergeBotRetryPairV2 struct {
	Target string `json:"target"`
	Key    string `json:"key"`
}

type mergeBotStagingCancelV2 struct {
	Work  string `json:"work"`
	Count int    `json:"count"`
}

type mergeBotStagingLeftV2 struct {
	Number  int    `json:"number"`
	Head    string `json:"head"`
	Reason  string `json:"reason" enum:"own_failure,cancelled_three_times,conflict,stale_stack,not_ready,failed_alone,layer_below_left"`
	Run     int64  `json:"run"`
	Test    string `json:"test"`
	Told    bool   `json:"told"`
	Comment string `json:"comment"`
}

type mergeBotStagingQuery struct {
	mergeBotDayQuery
	By string `query:"by" enum:"started,ended" default:"started"`
}

func (s *Server) mergeBotDayViewer(w http.ResponseWriter, r *http.Request, query mergeBotDayQuery) (repo string, day time.Time, viewer model.Viewer, ok bool) {
	if s.Deps.MergeBot == nil {
		core.WriteError(w, r, apicode.FeatureOff, "this Dispatch holds no merge bot records")
		return
	}
	repo, day, ok = parseMergeBotDayQuery(w, r, query)
	if !ok {
		return
	}
	caller, _, ok := s.AdmittedCaller(w, r)
	if !ok {
		return
	}
	ok = false
	var err error
	if _, err = s.ReadyPool(); err != nil {
		s.WriteHandlerError(w, r, err)
		return
	}
	viewer, err = s.ViewerAt(r.Context(), caller)
	if err != nil {
		s.WriteHandlerError(w, r, err)
		return
	}
	ok = true
	return
}

func (s *Server) getMergeBotStaging(w http.ResponseWriter, r *http.Request) {
	query := core.V2Query[mergeBotStagingQuery](r)
	caller, _, ok := s.AdmittedCaller(w, r)
	if !ok {
		return
	}
	if core.LegionPublisher(caller) && (query.Repo != LegionPublisherStagingRepo || query.By != LegionPublisherStagingBy) {
		core.WriteError(w, r, apicode.ReadOnlyToken, s.PublisherRefusal)
		return
	}
	repo, day, viewer, ok := s.mergeBotDayViewer(w, r, query.mergeBotDayQuery)
	if !ok {
		return
	}
	answer, err := mergeBotStagingDay(r.Context(), s.Deps.Store.Pool, s.Deps.MergeBot, viewer, repo, day, query.By == "ended")
	if err != nil {
		s.WriteHandlerError(w, r, err)
		return
	}
	core.WriteJSON(w, http.StatusOK, answer)
}

func mergeBotStagingDay(ctx context.Context, q store.Queryer, reads core.MergeBotStagingReads, viewer model.Viewer, repo string, day time.Time, byEnd bool) (mergeBotStagingsV2, error) {
	read, readLeft := reads.DayStagings, reads.DayStagingLeft
	if byEnd {
		read, readLeft = reads.DayEndedStagings, reads.DayEndedStagingLeft
	}
	stagings, err := read(ctx, repo, day)
	if err != nil {
		return mergeBotStagingsV2{}, err
	}
	left, err := readLeft(ctx, repo, day)
	if err != nil {
		return mergeBotStagingsV2{}, err
	}
	rows, err := mergeBotStagingRows(ctx, q, stagings, left, viewer, repo)
	if err != nil {
		return mergeBotStagingsV2{}, err
	}
	return mergeBotStagingsV2{Stagings: rows}, nil
}

func mergeBotStagingRows(ctx context.Context, q store.Queryer, stagings []mergebot.Staging, left []mergebot.StagingLeftTold, viewer model.Viewer, repo string) ([]mergeBotStagingV2, error) {
	byStaging := make(map[uuid.UUID][]mergebot.StagingLeftTold)
	numbers := make([]int, 0, len(left))
	for _, l := range left {
		byStaging[l.Staging] = append(byStaging[l.Staging], l)
		numbers = append(numbers, l.Number)
	}
	var members []mergebot.Member
	for _, staging := range stagings {
		members = append(members, staging.Members...)
	}
	sight, err := readMergeBotBatchSight(ctx, q, viewer, repo, members, numbers)
	if err != nil {
		return nil, err
	}
	answer := make([]mergeBotStagingV2, len(stagings))
	for i, staging := range stagings {
		row := mergeBotStagingV2{
			ID: staging.ID.String(), GroupID: staging.Group.String(), HalfOf: mergeBotID(staging.HalfOf),
			BaseSHA: staging.BaseSHA, SHA: staging.SHA, Tree: staging.Tree,
			StartedAt: staging.StartedAt.UTC(), EndedAt: mergeBotTime(staging.EndedAt), Verdict: string(staging.Verdict),
			Members: make([]mergeBotMemberV2, len(staging.Members)),
			Pushes:  make([]mergeBotStagingPushV2, len(staging.Pushes)),
			Cancels: make([]mergeBotStagingCancelV2, 0, len(staging.Cancels)),
			Retried: staging.Retried,
			Left:    make([]mergeBotStagingLeftV2, 0, len(byStaging[staging.ID])),
		}
		if row.Retried == nil {
			row.Retried = []string{}
		}
		for j, member := range staging.Members {
			row.Members[j] = mergeBotMemberV2Of(member, sight)
		}
		for j, push := range staging.Pushes {
			p := mergeBotStagingPushV2{N: push.N, Ref: push.Ref, Reason: push.Reason, IntendedAt: push.IntendedAt.UTC(), SentAt: mergeBotTime(push.SentAt), Run: push.Run, Retry: make([]mergeBotRetryPairV2, len(push.Retry))}
			p.BaseRuns = push.BaseRuns
			if p.BaseRuns == nil {
				p.BaseRuns = []mergebot.BaseRun{}
			}
			if push.Run != 0 {
				p.RunURL = fmt.Sprintf("https://github.com/%s/actions/runs/%d", repo, push.Run)
			}
			for k, pair := range push.Retry {
				p.Retry[k] = mergeBotRetryPairV2{Target: pair.Target, Key: pair.Key}
			}
			row.Pushes[j] = p
		}
		for _, work := range slices.Sorted(maps.Keys(staging.Cancels)) {
			row.Cancels = append(row.Cancels, mergeBotStagingCancelV2{Work: work, Count: staging.Cancels[work]})
		}
		for _, l := range byStaging[staging.ID] {
			entry := mergeBotStagingLeftV2{Number: l.Number, Head: l.Head, Reason: l.Reason, Run: l.Run, Told: l.Told}
			named := l.IssueKey == "" || slices.ContainsFunc(staging.Members, func(member mergebot.Member) bool {
				return member.Number == l.Number && member.Head == l.Head && member.Rank.IssueKey == l.IssueKey
			})
			if named {
				entry.Test = l.Test
				if l.IssueKey != "" && l.CommentID != "" {
					entry.Comment = "dispatch://" + l.IssueKey + "/comment/" + l.CommentID
				}
			}
			row.Left = append(row.Left, entry)
		}
		sight.blankStaging(&row)
		answer[i] = row
	}
	return answer, nil
}

func mergeBotTime(at time.Time) *time.Time {
	if at.IsZero() {
		return nil
	}
	utc := at.UTC()
	return &utc
}

func mergeBotID(id uuid.UUID) *string {
	if id == uuid.Nil {
		return nil
	}
	value := id.String()
	return &value
}
