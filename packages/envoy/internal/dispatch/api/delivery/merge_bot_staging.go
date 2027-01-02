package delivery

import (
	"cmp"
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
	"github.com/sjawhar/envoy/internal/dispatch/platform/routing"
	"github.com/sjawhar/envoy/internal/dispatch/store"
)

type mergeBotStagingsV2 struct {
	Stagings []mergeBotStagingV2 `json:"stagings" nullable:"false"`
}

// mergeBotStagingV2 is one staging. TestedAt is merge_bot_stagings.tested_at as stored: the
// database time at which the bot stored a passed or lands verdict, null where it stored none,
// including a passed or lands staging that an earlier build ended without it.
type mergeBotStagingV2 struct {
	ID        string                    `json:"id"`
	GroupID   string                    `json:"group_id"`
	HalfOf    *string                   `json:"half_of"`
	BaseSHA   string                    `json:"base_sha"`
	SHA       string                    `json:"sha"`
	Tree      string                    `json:"tree"`
	StartedAt time.Time                 `json:"started_at"`
	EndedAt   *time.Time                `json:"ended_at"`
	TestedAt  *time.Time                `json:"tested_at"`
	Verdict   string                    `json:"verdict"`
	Members   []mergeBotMemberV2        `json:"members" nullable:"false"`
	Pushes    []mergeBotStagingPushV2   `json:"pushes" nullable:"false"`
	Cancels   []mergeBotStagingCancelV2 `json:"cancels" nullable:"false"`
	Retried   []string                  `json:"retried" nullable:"false"`
	Left      []mergeBotStagingLeftV2   `json:"left" nullable:"false"`
	Tester    string                    `json:"tester" enum:"github,build"`
	MainRuns  []mergeBotMainRunV2       `json:"main_runs,omitzero" nullable:"false"`
}

// mergeBotStagingPushV2 is one push of a staging. CompletedAt is the database time at which the bot
// first saw the push's GitHub run end, null before that, for a push whose lost work the bot stored
// first, and for a build-service push, whose end is its build result's recorded_at. TimedOut is the
// jobs of the run that GitHub ended at their time limit, stored with the run's end, empty where the
// bot stored none. Cancel is the push's stored lost work, null where the bot stored none.
type mergeBotStagingPushV2 struct {
	N           int                          `json:"n"`
	Ref         string                       `json:"ref"`
	Reason      string                       `json:"reason" enum:"first,outside_cancel,runs_again,retry"`
	IntendedAt  time.Time                    `json:"intended_at"`
	SentAt      *time.Time                   `json:"sent_at"`
	CompletedAt *time.Time                   `json:"completed_at"`
	Run         int64                        `json:"run"`
	RunURL      string                       `json:"run_url"`
	Retry       []mergeBotRetryPairV2        `json:"retry" nullable:"false"`
	BaseRuns    []mergebot.BaseRun           `json:"base_runs" nullable:"false"`
	TimedOut    []string                     `json:"timed_out" nullable:"false"`
	Cancel      *mergeBotStagingPushCancelV2 `json:"cancel"`
	Build       *mergeBotBuildRunV2          `json:"build,omitempty"`
}

// mergeBotStagingPushCancelV2 is the lost work the bot stored for a push. Reason is the reason of
// the push after it as stored, null where an earlier build stored the lost work with no reason.
// Named is the pull requests that the departures of a third such end name, as stored: null where
// Dispatch stored none (not known), empty where it stored an empty list (names none). Works is each
// lost work, ordered by work.
type mergeBotStagingPushCancelV2 struct {
	Reason *string                           `json:"reason"`
	Named  []int                             `json:"named"`
	Works  []mergeBotStagingPushCancelWorkV2 `json:"works" nullable:"false"`
}

// mergeBotStagingPushCancelWorkV2 is one work the bot stored as lost: the run it was lost from and
// the database time of that store.
type mergeBotStagingPushCancelWorkV2 struct {
	Work       string    `json:"work"`
	Run        int64     `json:"run"`
	ObservedAt time.Time `json:"observed_at"`
}

type mergeBotMainRunV2 struct {
	Commit     string             `json:"commit"`
	IntendedAt time.Time          `json:"intended_at"`
	Build      mergeBotBuildRunV2 `json:"build"`
}

type mergeBotBuildRunV2 struct {
	Jobs   []mergeBotBuildJobV2   `json:"jobs" nullable:"false"`
	Result *mergeBotBuildResultV2 `json:"result"`
}

type mergeBotBuildJobV2 struct {
	// Name is the name the API server gave the Job, empty until the journal binds it (the create's
	// answer, or the Job's loss); Run is its run key: its generateName prefix, its RT_RUN and its
	// objects' directory.
	Name           string                    `json:"name"`
	Run            string                    `json:"run"`
	Role           string                    `json:"role" enum:"plan,part"`
	Part           int                       `json:"part"`
	Arch           string                    `json:"arch"`
	Token          string                    `json:"token"`
	ManagerUID     string                    `json:"manager_uid"`
	Worker         string                    `json:"worker"`
	WorkerUID      string                    `json:"worker_uid"`
	End            string                    `json:"end" enum:"running,complete,lost"`
	LostReason     string                    `json:"lost_reason"`
	Pods           []mergeBotBuildPodV2      `json:"pods" nullable:"false"`
	ManifestDigest string                    `json:"manifest_digest"`
	GroupExit      string                    `json:"group_exit"`
	Objects        []mergebot.BuildObjectRef `json:"objects" nullable:"false"`
}

type mergeBotBuildPodV2 struct {
	Name     string                       `json:"name"`
	UID      string                       `json:"uid"`
	OwnerUID string                       `json:"owner_uid"`
	Phase    string                       `json:"phase"`
	Ended    []mergebot.BuildContainerEnd `json:"ended" nullable:"false"`
	EndedAt  *time.Time                   `json:"ended_at"`
}

type mergeBotBuildResultV2 struct {
	Outcome    string                   `json:"outcome" enum:"passed,failed,none"`
	Reason     string                   `json:"reason"`
	RecordedAt time.Time                `json:"recorded_at"`
	BaseRuns   []mergeBotBuildBaseRunV2 `json:"base_runs,omitempty"`
}

type mergeBotBuildBaseRunV2 struct {
	Staging string `json:"staging"`
	Push    int    `json:"push"`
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
	Reason  string `json:"reason" enum:"own_failure,cancelled_three_times,conflict,stale_stack,not_ready,failed_alone,layer_below_left,check_not_proven"`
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
	routing.WriteJSON(w, http.StatusOK, answer)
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
	rows, err := mergeBotStagingRows(ctx, q, reads, stagings, left, viewer, repo)
	if err != nil {
		return mergeBotStagingsV2{}, err
	}
	return mergeBotStagingsV2{Stagings: rows}, nil
}

func mergeBotStagingRows(ctx context.Context, q store.Queryer, reads core.MergeBotStagingReads, stagings []mergebot.Staging, left []mergebot.StagingLeftTold, viewer model.Viewer, repo string) ([]mergeBotStagingV2, error) {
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
			StartedAt: staging.StartedAt.UTC(), EndedAt: mergeBotTime(staging.EndedAt), TestedAt: mergeBotTime(staging.TestRecordedAt), Verdict: string(staging.Verdict),
			Members: make([]mergeBotMemberV2, len(staging.Members)),
			Pushes:  make([]mergeBotStagingPushV2, len(staging.Pushes)),
			Cancels: make([]mergeBotStagingCancelV2, 0, len(staging.Cancels)),
			Retried: staging.Retried,
			Left:    make([]mergeBotStagingLeftV2, 0, len(byStaging[staging.ID])),
			Tester:  staging.Tester,
		}
		if row.Tester == "" {
			row.Tester = mergebot.TesterGitHub
		}
		if row.Retried == nil {
			row.Retried = []string{}
		}
		for j, member := range staging.Members {
			row.Members[j] = mergeBotMemberV2Of(member, sight)
		}
		for j, push := range staging.Pushes {
			p := mergeBotStagingPushV2{N: push.N, Ref: push.Ref, Reason: push.Reason, IntendedAt: push.IntendedAt.UTC(), SentAt: mergeBotTime(push.SentAt),
				CompletedAt: mergeBotTime(push.CompletedAt), Run: push.Run, Retry: make([]mergeBotRetryPairV2, len(push.Retry)),
				TimedOut: append([]string{}, push.TimedOut...), Cancel: mergeBotStagingPushCancelOf(push)}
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
			if staging.Tester == mergebot.TesterBuild {
				events, err := reads.BuildEvents(ctx, repo, staging.ID, push.N)
				if err != nil {
					return nil, err
				}
				build := mergeBotBuildRunOf(events, nil)
				p.Build = &build
			}
			row.Pushes[j] = p
		}
		if staging.Tester == mergebot.TesterBuild {
			intents, err := reads.MainBuildIntents(ctx, repo, staging.ID)
			if err != nil {
				return nil, err
			}
			row.MainRuns = make([]mergeBotMainRunV2, len(intents))
			for j := range intents {
				intent := &intents[j]
				events, err := reads.BuildEvents(ctx, repo, staging.ID, intent.Push)
				if err != nil {
					return nil, err
				}
				row.MainRuns[j] = mergeBotMainRunV2{
					Commit: intent.MainCommit, IntendedAt: intent.At.UTC(), Build: mergeBotBuildRunOf(events, intent),
				}
			}
		}
		for _, work := range slices.Sorted(maps.Keys(staging.Cancels)) {
			row.Cancels = append(row.Cancels, mergeBotStagingCancelV2{Work: work, Count: staging.Cancels[work]})
		}
		for _, l := range byStaging[staging.ID] {
			entry := mergeBotStagingLeftV2{Number: l.Number, Head: l.Head, Reason: l.Reason, Run: l.Run, Told: l.Told}
			if mergeBotDepartureVisible(viewer, l, staging.Members) {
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

// mergeBotStagingPushCancelOf is the lost work the bot stored for push, nil where it stored none.
// Its reason and names are as stored, so a stored null stays null and a stored empty list empty.
func mergeBotStagingPushCancelOf(push mergebot.StagingPush) *mergeBotStagingPushCancelV2 {
	if len(push.CancelWorks) == 0 {
		return nil
	}
	cancel := &mergeBotStagingPushCancelV2{
		Reason: push.StoredCancelReason, Named: push.CancelNamed,
		Works: make([]mergeBotStagingPushCancelWorkV2, len(push.CancelWorks)),
	}
	for i, work := range push.CancelWorks {
		cancel.Works[i] = mergeBotStagingPushCancelWorkV2{Work: work.Work, Run: work.Run, ObservedAt: work.ObservedAt.UTC()}
	}
	return cancel
}

func mergeBotDepartureVisible(viewer model.Viewer, l mergebot.StagingLeftTold, members []mergebot.Member) bool {
	if l.IssueKey != "" {
		return l.IssueProject != "" && viewer.Reads(l.IssueProject)
	}
	for _, member := range members {
		if member.Number == l.Number && member.Head == l.Head {
			return mergeBotSees(viewer, member.Rank)
		}
	}
	return true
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

func mergeBotMainBuildMatches(e, intent *mergebot.BuildEvent) bool {
	return intent.MainCommit != "" && intent.MainBase != "" && intent.MainTree != "" && intent.MainCommit != intent.MainBase &&
		e.Job == "" && e.Repo == intent.Repo && e.Staging == intent.Staging && e.Push == intent.Push &&
		e.MainCommit == intent.MainCommit && e.MainBase == intent.MainBase && e.MainTree == intent.MainTree
}

func mergeBotBuildRunOf(events []mergebot.BuildEvent, main *mergebot.BuildEvent) mergeBotBuildRunV2 {
	run := mergeBotBuildRunV2{Jobs: []mergeBotBuildJobV2{}}
	jobs, deleted, refused, names := map[string]int{}, map[string]bool{}, map[string]string{}, map[string]string{}
	resultAt := slices.IndexFunc(events, func(e mergebot.BuildEvent) bool { return e.Kind == mergebot.BuildResult })
	var cause *mergebot.Cause
	var sawMainIntent bool
	for i := range events {
		e := &events[i]
		switch e.Kind {
		case mergebot.BuildMainIntent:
			if main != nil && mergeBotMainBuildMatches(e, main) {
				sawMainIntent = true
			}
			continue
		case mergebot.BuildResult:
			if i != resultAt {
				continue
			}
			if main != nil && (!sawMainIntent || !mergeBotMainBuildMatches(e, main)) {
				continue
			}
			run.Result = &mergeBotBuildResultV2{Outcome: e.Result, Reason: e.Reason, RecordedAt: e.RecordedAt.UTC()}
			continue
		}
		if e.Kind == mergebot.BuildEvidence && e.Job == "" {
			if i > resultAt && cause == nil {
				cause = e.Cause
			}
			continue
		}
		key := e.Job
		if _, known := jobs[key]; !known && e.Kind == mergebot.BuildRefusal {
			key = cmp.Or(names[key], key)
		}
		i, ok := jobs[key]
		if !ok {
			if e.Kind != mergebot.BuildJobIntent {
				continue
			}
			i = len(run.Jobs)
			jobs[e.Job] = i
			run.Jobs = append(run.Jobs, mergeBotBuildJobV2{Run: e.Job, Role: e.Role, Part: e.Part, Arch: e.Arch, Token: e.Token, End: "running",
				Pods: []mergeBotBuildPodV2{}, Objects: []mergebot.BuildObjectRef{}})
		}
		j := &run.Jobs[i]
		switch e.Kind {
		case mergebot.BuildJobCreated:
			j.Name, j.ManagerUID = e.Name, e.UID
			names[e.Name] = key
		case mergebot.BuildJobAdmitted:
			j.Worker = e.Worker
		case mergebot.BuildJobUnknown:
			if j.End != "complete" {
				j.End, j.LostReason = "lost", e.Reason
			}
		case mergebot.BuildJobLost, mergebot.BuildJobRefused:
			if j.End != "complete" && j.LostReason == "" {
				j.End, j.LostReason = "lost", e.Reason
			}
			if e.Kind == mergebot.BuildJobLost && j.Name == "" && e.Name != "" && e.UID != "" {
				j.Name, j.ManagerUID = e.Name, e.UID
				names[e.Name] = key
			}
		case mergebot.BuildJobDeleted:
			deleted[e.Job] = true
		case mergebot.BuildRefusal:
			if _, ok := refused[key]; !ok {
				refused[key] = e.Reason
			}
		case mergebot.BuildEvidence:
			j.End, j.LostReason, j.ManifestDigest, j.GroupExit, j.Objects = "complete", "", e.Digest, e.GroupExit, e.Objects
		}
	}
	for i := range run.Jobs {
		j := &run.Jobs[i]
		refusal, wasRefused := refused[j.Run]
		switch {
		case j.End != "running":
		case run.Result != nil && run.Result.Outcome == "none":
			j.End, j.LostReason = "lost", cmp.Or(run.Result.Reason, "the run had no result")
		case deleted[j.Run]:
			j.End, j.LostReason = "lost", "the bot deleted the Job"
		case wasRefused:
			j.End, j.LostReason = "lost", refusal
		}
	}
	projectMergeBotWorkerPods(run.Jobs, jobs, events)
	if run.Result != nil && cause != nil {
		for _, ref := range cause.BaseBuilds {
			run.Result.BaseRuns = append(run.Result.BaseRuns, mergeBotBuildBaseRunV2{Staging: ref.Staging.String(), Push: ref.Push})
		}
	}
	return run
}

func projectMergeBotWorkerPods(jobs []mergeBotBuildJobV2, indices map[string]int, events []mergebot.BuildEvent) {
	ambiguous := make([]bool, len(jobs))
	for _, e := range events {
		i, ok := indices[e.Job]
		if !ok || e.Kind != mergebot.BuildJobWorker || e.Worker == "" || e.Name == "" || e.UID == "" {
			continue
		}
		j := &jobs[i]
		if j.Worker != e.Worker || j.Name != e.Name || ambiguous[i] {
			continue
		}
		if j.WorkerUID != "" && j.WorkerUID != e.UID {
			j.WorkerUID, ambiguous[i] = "", true
		} else {
			j.WorkerUID = e.UID
		}
	}
	type observation struct {
		index int
		ended bool
	}
	pods := map[[2]string]observation{}
	for _, e := range events {
		i, ok := indices[e.Job]
		ended := e.Kind == mergebot.BuildPodEnd
		if !ok || (!ended && e.Kind != mergebot.BuildPodSeen) || e.Pod == nil || e.Pod.UID == "" {
			continue
		}
		j := &jobs[i]
		if e.Worker != j.Worker || j.WorkerUID == "" || e.Pod.OwnerUID != j.WorkerUID {
			continue
		}
		key := [2]string{e.Job, e.Pod.UID}
		prior, seen := pods[key]
		if seen && prior.ended && !ended {
			continue
		}
		pod := mergeBotBuildPodV2{Name: e.Pod.Name, UID: e.Pod.UID, OwnerUID: e.Pod.OwnerUID, Phase: e.Pod.Phase, Ended: e.Pod.Ended}
		if pod.Ended == nil {
			pod.Ended = []mergebot.BuildContainerEnd{}
		}
		if ended {
			pod.EndedAt = mergeBotTime(e.RecordedAt)
		}
		if !seen {
			prior.index = len(j.Pods)
			j.Pods = append(j.Pods, pod)
		} else {
			j.Pods[prior.index] = pod
		}
		pods[key] = observation{index: prior.index, ended: ended}
	}
}
