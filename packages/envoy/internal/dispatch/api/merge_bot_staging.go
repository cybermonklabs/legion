package api

import (
	"context"
	"fmt"
	"maps"
	"net/http"
	"slices"
	"time"

	"github.com/google/uuid"
	"github.com/sjawhar/envoy/internal/dispatch/api/apicode"
	"github.com/sjawhar/envoy/internal/dispatch/mergebot"
	"github.com/sjawhar/envoy/internal/dispatch/mergebot/mergebotstore"
	"github.com/sjawhar/envoy/internal/dispatch/model"
)

type mergeBotStagingsV2 struct {
	Stagings []mergeBotStagingV2 `json:"stagings" nullable:"false"`
}

type mergeBotStagingV2 struct {
	ID        string                    `json:"id"`
	GroupID   string                    `json:"group_id" description:"The recorded group id; empty when the group is hidden or missing for a reader who does not see every project."`
	HalfOf    *string                   `json:"half_of" description:"The parent staging id, or null when absent, hidden or missing for a reader who does not see every project."`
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

type mergeBotDeparture struct {
	staging string
	number  int
	head    string
}

type mergeBotStagingReads interface {
	DayStagings(context.Context, string, time.Time) ([]mergebot.Staging, error)
	DayStagingLeft(context.Context, string, time.Time) ([]mergebot.StagingLeftTold, error)
	DayEndedStagings(context.Context, string, time.Time) ([]mergebot.Staging, error)
	DayEndedStagingLeft(context.Context, string, time.Time) ([]mergebot.StagingLeftTold, error)
}

type mergeBotStagingQuery struct {
	mergeBotDayQuery
	By string `query:"by" enum:"started,ended" default:"started"`
}

func (s *server) mergeBotDayViewer(w http.ResponseWriter, r *http.Request, query mergeBotDayQuery) (repo string, day time.Time, viewer model.Viewer, ok bool) {
	if s.deps.MergeBot == nil {
		writeError(w, r, apicode.FeatureOff, "this Dispatch holds no merge bot records")
		return
	}
	repo, day, ok = parseMergeBotDayQuery(w, r, query)
	if !ok {
		return
	}
	caller, _, ok := s.admittedCaller(w, r)
	if !ok {
		return
	}
	ok = false
	var err error
	if _, err = s.readyPool(); err != nil {
		s.writeHandlerError(w, r, err)
		return
	}
	viewer, err = s.viewerAt(r.Context(), caller)
	if err != nil {
		s.writeHandlerError(w, r, err)
		return
	}
	ok = true
	return
}

func (s *server) getMergeBotStaging(w http.ResponseWriter, r *http.Request) {
	query := v2Query[mergeBotStagingQuery](r)
	caller, _, ok := s.admittedCaller(w, r)
	if !ok {
		return
	}
	if legionPublisher(caller) && (query.Repo != "cybermonklabs/legion" || query.By != "started") {
		writeError(w, r, apicode.ReadOnlyToken, legionPublisherReadRefusal)
		return
	}
	repo, day, _, ok := s.mergeBotDayViewer(w, r, query.mergeBotDayQuery)
	if !ok {
		return
	}
	ctx, tx, viewer, err := s.beginItemRead(r.Context())
	if err != nil {
		s.writeHandlerError(w, r, err)
		return
	}
	defer tx.Rollback(ctx)
	open, err := s.readMergeBotRepositoryVisible(ctx, tx, viewer, repo)
	if err != nil {
		s.writeHandlerError(w, r, err)
		return
	}
	if !open {
		WriteJSON(w, http.StatusOK, mergeBotStagingsV2{Stagings: []mergeBotStagingV2{}})
		return
	}
	answer, named, err := mergeBotStagingDay(ctx, mergebotstore.NewReader(tx), viewer, repo, day, query.By == "ended")
	if err != nil {
		s.writeHandlerError(w, r, err)
		return
	}
	var numbers []int
	for _, staging := range answer.Stagings {
		for _, member := range staging.Members {
			numbers = append(numbers, member.Number)
		}
		for _, left := range staging.Left {
			numbers = append(numbers, left.Number)
		}
	}
	for _, others := range named {
		numbers = append(numbers, others...)
	}
	visible, err := s.readMergeBotVisibility(ctx, tx, viewer, repo, numbers)
	if err != nil {
		s.writeHandlerError(w, r, err)
		return
	}
	visible.staging(&answer, named)
	if err := projectMergeBotStagingPointers(ctx, tx, viewer, repo, &answer); err != nil {
		s.writeHandlerError(w, r, err)
		return
	}
	if err := s.withholdRelationshipText(ctx, tx, mergeBotStagingCauses(&answer, named)...); err != nil {
		s.writeHandlerError(w, r, err)
		return
	}
	if err := s.projectRelationshipText(ctx, tx, mergeBotStagingText(&answer)...); err != nil {
		s.writeHandlerError(w, r, err)
		return
	}
	WriteJSON(w, http.StatusOK, answer)
}

// mergeBotStagingDay answers the day's stagings and, of each departure whose test can name another pull request, the ones
// that it may name: nil where they are not known.
func mergeBotStagingDay(ctx context.Context, reads mergeBotStagingReads, viewer model.Viewer, repo string, day time.Time, byEnd bool) (mergeBotStagingsV2, map[mergeBotDeparture][]int, error) {
	read, readLeft := reads.DayStagings, reads.DayStagingLeft
	if byEnd {
		read, readLeft = reads.DayEndedStagings, reads.DayEndedStagingLeft
	}
	stagings, err := read(ctx, repo, day)
	if err != nil {
		return mergeBotStagingsV2{}, nil, err
	}
	left, err := readLeft(ctx, repo, day)
	if err != nil {
		return mergeBotStagingsV2{}, nil, err
	}
	byStaging := make(map[uuid.UUID][]mergebot.StagingLeftTold)
	for _, l := range left {
		byStaging[l.Staging] = append(byStaging[l.Staging], l)
	}
	answer := mergeBotStagingsV2{Stagings: make([]mergeBotStagingV2, len(stagings))}
	named := map[mergeBotDeparture][]int{}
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
			row.Members[j] = mergeBotMemberV2Of(member, viewer)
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
			visible := l.IssueKey == ""
			for _, member := range staging.Members {
				if member.Number == l.Number && member.Head == l.Head && member.Rank.IssueKey == l.IssueKey {
					visible = mergeBotSees(viewer, member.Rank)
					break
				}
			}
			if visible {
				entry.Test = l.Test
				if mergebot.NamesOthers(l.Reason) {
					named[mergeBotDeparture{row.ID, l.Number, l.Head}] = l.Named
				}
				if l.IssueKey != "" && l.CommentID != "" {
					entry.Comment = "dispatch://" + l.IssueKey + "/comment/" + l.CommentID
				}
			}
			row.Left = append(row.Left, entry)
		}
		answer.Stagings[i] = row
	}
	return answer, named, nil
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
