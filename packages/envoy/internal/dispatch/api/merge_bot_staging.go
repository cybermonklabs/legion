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
	"github.com/sjawhar/envoy/internal/dispatch/api/core"
	"github.com/sjawhar/envoy/internal/dispatch/mergebot"
	"github.com/sjawhar/envoy/internal/dispatch/mergebot/mergebotstore"
	"github.com/sjawhar/envoy/internal/dispatch/model"
	"github.com/sjawhar/envoy/internal/dispatch/store"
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
	Cancels   []mergeBotStagingCancelV2 `json:"cancels" nullable:"false" description:"The cancelled work by its name, with a count. Always empty for a reader who does not see every project, since no record says which pull requests a name of work names."`
	Retried   []string                  `json:"retried" nullable:"false" description:"The labels of the tests that a push retried. Always empty for a reader who does not see every project, since no record says which pull requests a label names."`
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
	Retry      []mergeBotRetryPairV2 `json:"retry" nullable:"false" description:"The tests that this push retries. Always empty for a reader who does not see every project, since no record says which pull requests a label names."`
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
	Test    string `json:"test" description:"What the departure rests on: a test, files, cancelled work or a cause. For a reader who does not see every project it is empty when it names an issue or a pull request that the reader cannot read, or when nothing says which pull requests it names. A test, a file and cancelled work are judged by the staging: the reader can read each of its pull requests, and the text names none outside it, by its number after #, pr or pull or by its address."`
	Told    bool   `json:"told"`
	Comment string `json:"comment"`
}

type mergeBotDeparture struct {
	staging string
	number  int
	head    string
}

type mergeBotStagingQuery struct {
	mergeBotDayQuery
	By string `query:"by" enum:"started,ended" default:"started"`
}

func (s *server) mergeBotDayCaller(w http.ResponseWriter, r *http.Request, query mergeBotDayQuery) (repo string, day time.Time, caller model.Actor, ok bool) {
	if s.Deps.MergeBot == nil {
		core.WriteError(w, r, apicode.FeatureOff, "this Dispatch holds no merge bot records")
		return
	}
	repo, day, ok = parseMergeBotDayQuery(w, r, query)
	if !ok {
		return
	}
	caller, _, ok = s.AdmittedCaller(w, r)
	return
}

func (s *server) getMergeBotStaging(w http.ResponseWriter, r *http.Request) {
	query := core.V2Query[mergeBotStagingQuery](r)
	caller, _, ok := s.AdmittedCaller(w, r)
	if !ok {
		return
	}
	if core.LegionPublisher(caller) && (query.Repo != legionPublisherStagingRepo || query.By != legionPublisherStagingBy) {
		core.WriteError(w, r, apicode.ReadOnlyToken, s.PublisherRefusal)
		return
	}
	repo, day, caller, ok := s.mergeBotDayCaller(w, r, query.mergeBotDayQuery)
	if !ok {
		return
	}
	ctx, tx, viewer, err := s.BeginItemRead(core.WithRequestViewer(r.Context(), caller))
	if err != nil {
		s.WriteHandlerError(w, r, err)
		return
	}
	defer tx.Rollback(ctx)
	open, err := s.readMergeBotRepositoryVisible(ctx, tx, viewer, repo)
	if err != nil {
		s.WriteHandlerError(w, r, err)
		return
	}
	if !open {
		core.WriteJSON(w, http.StatusOK, mergeBotStagingsV2{Stagings: []mergeBotStagingV2{}})
		return
	}
	answer, causes, err := mergeBotStagingDay(ctx, mergebotstore.NewReader(tx), viewer, repo, day, query.By == "ended")
	if err != nil {
		s.WriteHandlerError(w, r, err)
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
	for _, cause := range causes {
		numbers = append(numbers, cause.names...)
	}
	visible, err := s.readMergeBotVisibility(ctx, tx, viewer, repo, numbers)
	if err != nil {
		s.WriteHandlerError(w, r, err)
		return
	}
	visible.staging(&answer)
	if err := projectMergeBotStagingPointers(ctx, tx, viewer, repo, &answer); err != nil {
		s.WriteHandlerError(w, r, err)
		return
	}
	if err := s.withholdMergeBotDepartures(ctx, tx, visible, &answer, causes); err != nil {
		s.WriteHandlerError(w, r, err)
		return
	}
	if err := s.ProjectRelationshipText(ctx, tx, mergeBotStagingText(&answer), nil); err != nil {
		s.WriteHandlerError(w, r, err)
		return
	}
	core.WriteJSON(w, http.StatusOK, answer)
}

func (s *server) withholdMergeBotDepartures(ctx context.Context, q store.Queryer, visible mergeBotVisibility, report *mergeBotStagingsV2, causes map[mergeBotDeparture]mergeBotCause) error {
	var tests []*string
	var judged []mergeBotCause
	for i := range report.Stagings {
		row := &report.Stagings[i]
		for j := range row.Left {
			left := &row.Left[j]
			if cause, may := causes[mergeBotDeparture{row.ID, left.Number, left.Head}]; may {
				tests, judged = append(tests, &left.Test), append(judged, cause)
			}
		}
	}
	told, err := s.mergeBotTextsTold(ctx, q, visible, judged)
	if err != nil {
		return err
	}
	for i, test := range tests {
		if !told[i] {
			*test = ""
		}
	}
	return nil
}

func mergeBotStagingDay(ctx context.Context, reads core.MergeBotStagingReads, viewer model.Viewer, repo string, day time.Time, byEnd bool) (mergeBotStagingsV2, map[mergeBotDeparture]mergeBotCause, error) {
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
	causes := map[mergeBotDeparture]mergeBotCause{}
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
		numbers := make([]int, len(staging.Members))
		for j, member := range staging.Members {
			row.Members[j], numbers[j] = mergeBotMemberV2Of(member, viewer), member.Number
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
					causes[mergeBotDeparture{row.ID, l.Number, l.Head}] = mergeBotCauseOf(l.StagingLeft, numbers)
				}
				if l.IssueKey != "" && l.CommentID != "" {
					entry.Comment = "dispatch://" + l.IssueKey + "/comment/" + l.CommentID
				}
			}
			row.Left = append(row.Left, entry)
		}
		answer.Stagings[i] = row
	}
	return answer, causes, nil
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
