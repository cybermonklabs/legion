package main

import (
	"context"
	"encoding/json"
	"fmt"
	"net/url"
	"strconv"
	"time"
)

// The Dispatch shapes mirror the producer's JSON fields, optionality and closed objects.

type dispatchStagings struct {
	closedObject
	Stagings []dispatchStaging `json:"stagings"`
}

type dispatchStaging struct {
	closedObject
	ID        string                  `json:"id"`
	GroupID   string                  `json:"group_id"`
	HalfOf    *string                 `json:"half_of"`
	BaseSHA   string                  `json:"base_sha"`
	SHA       string                  `json:"sha"`
	Tree      string                  `json:"tree"`
	StartedAt time.Time               `json:"started_at"`
	EndedAt   *time.Time              `json:"ended_at"`
	TestedAt  *time.Time              `json:"tested_at"`
	Verdict   string                  `json:"verdict"`
	Members   []dispatchStagingMember `json:"members"`
	Pushes    []dispatchStagingPush   `json:"pushes"`
	Cancels   []dispatchStagingCancel `json:"cancels"`
	Retried   []string                `json:"retried"`
	Left      []dispatchStagingLeft   `json:"left"`
	Tester    string                  `json:"tester" enum:"github|build"`
	MainRuns  []dispatchMainRun       `json:"main_runs,omitempty"`
}

type dispatchStagingMember struct {
	closedObject
	Number int                `json:"number"`
	Head   string             `json:"head"`
	Rank   dispatchMemberRank `json:"rank"`
}

// dispatchMemberRank is a member's delivery rank as the staging route serves it: MergeBotRankV2.
type dispatchMemberRank struct {
	closedObject
	Known            bool                  `json:"known"`
	Unread           string                `json:"unread"`
	HasIssue         bool                  `json:"has_issue"`
	IssueKey         string                `json:"issue_key"`
	Project          string                `json:"project"`
	ResolvedPriority *int                  `json:"resolved_priority"`
	BoardRank        string                `json:"board_rank"`
	Ranked           *dispatchMemberRanked `json:"ranked"`
}

type dispatchMemberRanked struct {
	closedObject
	Own       dispatchRankBase `json:"own"`
	Effective dispatchRankBase `json:"effective"`
}

type dispatchRankBase struct {
	closedObject
	Issue     string    `json:"issue"`
	Project   string    `json:"project"`
	Board     string    `json:"board"`
	CreatedAt time.Time `json:"created_at"`
}

type dispatchStagingPush struct {
	closedObject
	N           int                        `json:"n"`
	Ref         string                     `json:"ref"`
	Reason      string                     `json:"reason" enum:"first|outside_cancel|runs_again|retry"`
	IntendedAt  time.Time                  `json:"intended_at"`
	SentAt      *time.Time                 `json:"sent_at"`
	CompletedAt *time.Time                 `json:"completed_at"`
	Run         int64                      `json:"run"`
	RunURL      string                     `json:"run_url"`
	Retry       []dispatchRetryPair        `json:"retry"`
	BaseRuns    []dispatchBaseRun          `json:"base_runs"`
	TimedOut    []string                   `json:"timed_out"`
	Cancel      *dispatchStagingPushCancel `json:"cancel"`
	Build       *dispatchBuildRun          `json:"build,omitempty"`
}

// A dispatchStagingPushCancel is the lost work Dispatch stored for a push: the reason of the push
// after it, the pull requests its departures name, and each lost work, ordered by work. The reason
// and the names are as stored: null where an earlier build stored the lost work without them (not
// known), and an empty Named list where the bot stored no names (names none).
type dispatchStagingPushCancel struct {
	closedObject
	Reason *string                         `json:"reason"`
	Named  *[]int                          `json:"named"`
	Works  []dispatchStagingPushCancelWork `json:"works"`
}

type dispatchStagingPushCancelWork struct {
	closedObject
	Work       string    `json:"work"`
	Run        int64     `json:"run"`
	ObservedAt time.Time `json:"observed_at"`
}

type dispatchMainRun struct {
	closedObject
	Commit     string           `json:"commit"`
	IntendedAt time.Time        `json:"intended_at"`
	Build      dispatchBuildRun `json:"build"`
}

type dispatchRetryPair struct {
	closedObject
	Target string `json:"target"`
	Key    string `json:"key"`
}

type dispatchBaseRun struct {
	closedObject
	Run     int64 `json:"run"`
	Attempt int   `json:"attempt"`
}

type dispatchStagingCancel struct {
	closedObject
	Work  string `json:"work"`
	Count int    `json:"count"`
}

type dispatchStagingLeft struct {
	closedObject
	Number  int    `json:"number"`
	Head    string `json:"head"`
	Reason  string `json:"reason"`
	Run     int64  `json:"run"`
	Test    string `json:"test"`
	Told    bool   `json:"told"`
	Comment string `json:"comment"`
}

type dispatchBuildRun struct {
	closedObject
	Jobs   []dispatchBuildJob   `json:"jobs"`
	Result *dispatchBuildResult `json:"result"`
	Held   *dispatchBuildHeld   `json:"held,omitempty"`
}

// A dispatchBuildHeld says that the build run holds part Jobs back for max_running_parts.
type dispatchBuildHeld struct {
	closedObject
	At              time.Time `json:"at"`
	Running         int       `json:"running"`
	MaxRunningParts int       `json:"max_running_parts"`
	Waiting         int       `json:"waiting"`
}

type dispatchBuildJob struct {
	closedObject
	Name           string                `json:"name"`
	Run            string                `json:"run"`
	Role           string                `json:"role" enum:"plan|inventory|part"`
	Part           int                   `json:"part"`
	Arch           string                `json:"arch"`
	Token          string                `json:"token"`
	ManagerUID     string                `json:"manager_uid"`
	Worker         string                `json:"worker"`
	WorkerUID      string                `json:"worker_uid"`
	End            string                `json:"end" enum:"running|complete|lost|deleted"`
	LostReason     string                `json:"lost_reason"`
	Pods           []dispatchBuildPod    `json:"pods"`
	ManifestDigest string                `json:"manifest_digest"`
	GroupExit      string                `json:"group_exit"`
	Objects        []dispatchBuildObject `json:"objects"`
}

type dispatchBuildPod struct {
	closedObject
	Name     string                      `json:"name"`
	UID      string                      `json:"uid"`
	OwnerUID string                      `json:"owner_uid"`
	Phase    string                      `json:"phase"`
	Ended    []dispatchBuildContainerEnd `json:"ended"`
	EndedAt  *time.Time                  `json:"ended_at"`
}

type dispatchBuildContainerEnd struct {
	closedObject
	Name     string `json:"name"`
	ExitCode int    `json:"exit_code"`
	Message  string `json:"message"`
}

type dispatchBuildObject struct {
	closedObject
	Name       string `json:"name"`
	Generation int64  `json:"generation"`
	Size       int64  `json:"size"`
	SHA256     string `json:"sha256"`
}

type dispatchBuildResult struct {
	closedObject
	Outcome    string                 `json:"outcome" enum:"passed|failed|none"`
	Reason     string                 `json:"reason"`
	RecordedAt time.Time              `json:"recorded_at"`
	BaseRuns   []dispatchBuildBaseRun `json:"base_runs,omitempty"`
}

// A dispatchBuildBaseRun names the build comparison a recorded cause used. The producer omits the
// list when the cause named none, so its absence is not a gap.
type dispatchBuildBaseRun struct {
	closedObject
	Staging string `json:"staging"`
	Push    int    `json:"push"`
}

// readDispatchStagings reads the staging route whole: the shape, then the identities a verdict
// joins on. A repeated staging, push, Job run key or object name is a gap scoped to that key, so
// it makes UNKNOWN only the conclusions about it.
func readDispatchStagings(source string, raw []byte) ([]dispatchStaging, gaps) {
	view, g := decodeStrict[dispatchStagings](source, raw, true)
	_, repeated := uniqueBy("stagings", view.Stagings, func(s dispatchStaging) string { return s.ID })
	g = append(g, repeated.from(source)...)
	for i, staging := range view.Stagings {
		at := fmt.Sprintf("stagings[%d]", i)
		_, pushes := uniqueBy(at+".pushes", staging.Pushes, func(p dispatchStagingPush) int { return p.N })
		g = append(g, pushes.under("").from(source)...)
		for j, push := range staging.Pushes {
			if push.Build != nil {
				g = append(g, buildRunRepeats(source, fmt.Sprintf("%s.pushes[%d].build", at, j), *push.Build)...)
			}
		}
		for j, run := range staging.MainRuns {
			g = append(g, buildRunRepeats(source, fmt.Sprintf("%s.main_runs[%d].build", at, j), run.Build)...)
		}
	}
	return view.Stagings, g
}

// buildRunRepeats reports a Job run key, or an object name of one Job, that a build-service run
// names twice.
func buildRunRepeats(source, at string, run dispatchBuildRun) gaps {
	_, g := uniqueBy(at+".jobs", run.Jobs, func(job dispatchBuildJob) string { return job.Run })
	g = g.from(source)
	for k, job := range run.Jobs {
		_, objects := uniqueBy(fmt.Sprintf("%s.jobs[%d].objects", at, k), job.Objects, func(o dispatchBuildObject) string { return o.Name })
		g = append(g, objects.from(source)...)
	}
	return g
}

type dispatchJournal struct {
	closedObject
	Entries []dispatchJournalEntry `json:"entries"`
}

type dispatchJournalEntry struct {
	closedObject
	ID              int64                  `json:"id"`
	Staging         string                 `json:"staging"`
	Action          string                 `json:"action"`
	DrainID         string                 `json:"drain_id,omitempty"`
	MainBefore      string                 `json:"main_before"`
	Layers          []dispatchJournalLayer `json:"layers"`
	RefusedKind     string                 `json:"refused_kind"`
	RefusedReason   string                 `json:"refused_reason"`
	IntendedAt      time.Time              `json:"intended_at"`
	PostedAt        *time.Time             `json:"posted_at"`
	ConfirmedAt     *time.Time             `json:"confirmed_at"`
	RefusedAt       *time.Time             `json:"refused_at"`
	FailurePostedAt *time.Time             `json:"failure_posted_at"`
}

type dispatchJournalLayer struct {
	closedObject
	Number   int        `json:"number"`
	Head     string     `json:"head"`
	Commit   string     `json:"commit"`
	LandedAt *time.Time `json:"landed_at"`
}

func readDispatchJournal(source string, raw []byte) ([]dispatchJournalEntry, gaps) {
	journal, g := decodeStrict[dispatchJournal](source, raw, true)
	_, repeated := uniqueBy("entries", journal.Entries, func(e dispatchJournalEntry) int64 { return e.ID })
	return journal.Entries, append(g, repeated.from(source)...)
}

type dispatchTargetReports struct {
	closedObject
	Batches []dispatchTargetBatch `json:"batches"`
}

type dispatchTargetBatch struct {
	closedObject
	Run       string                   `json:"run"`
	Commit    string                   `json:"commit"`
	Reports   []dispatchTargetReport   `json:"reports"`
	Selection *dispatchTargetSelection `json:"selection"`
}

type dispatchTargetReport struct {
	closedObject
	Target        string                 `json:"target"`
	Result        string                 `json:"result"`
	Cached        bool                   `json:"cached"`
	External      bool                   `json:"external"`
	Cases         []dispatchTestCase     `json:"cases"`
	Members       []dispatchReportMember `json:"members"`
	Failure       string                 `json:"failure,omitempty"`
	MissingOutput bool                   `json:"missing_output,omitempty"`
}

type dispatchTargetSelection struct {
	closedObject
	Commit      string                 `json:"commit"`
	Base        string                 `json:"base"`
	Reached     []string               `json:"reached"`
	Universe    []string               `json:"universe"`
	NotSelected []string               `json:"not_selected"`
	Members     []dispatchReportMember `json:"members"`
}

type dispatchTestCase struct {
	closedObject
	Name   string `json:"name"`
	Status string `json:"status"`
}

type dispatchReportMember struct {
	closedObject
	Number int    `json:"number"`
	Head   string `json:"head"`
}

func readTargetReports(source string, raw []byte) ([]dispatchTargetBatch, gaps) {
	reports, g := decodeStrict[dispatchTargetReports](source, raw, true)
	for i, batch := range reports.Batches {
		_, repeated := uniqueBy(fmt.Sprintf("batches[%d].reports", i), batch.Reports, func(r dispatchTargetReport) string { return r.Target })
		g = append(g, repeated.from(source)...)
	}
	return reports.Batches, g
}

// dispatchRaw reads a Dispatch route and keeps the bytes. A record of the bytes holds what the
// read saw, so the strict decode happens where the verdict is made and not before the recording.
func (c *apiClient) dispatchRaw(ctx context.Context, path string, query url.Values) (json.RawMessage, error) {
	var raw json.RawMessage
	err := c.dispatchRead(ctx, path, query, &raw)
	return raw, err
}

func (c *apiClient) dispatchDayRaw(ctx context.Context, path, repo, day string) (json.RawMessage, error) {
	return c.dispatchRaw(ctx, "merge-bot/"+path, url.Values{"repo": {repo}, "day": {day}})
}

func (c *apiClient) dispatchTargetReportsRaw(ctx context.Context, repo, commit string) (json.RawMessage, error) {
	return c.dispatchRaw(ctx, "merge-bot/target-reports", url.Values{"repo": {repo}, "commit": {commit}})
}

// buildExit reads a part's Bazel exit from group_exit, which holds the trimmed text of the part's
// group.exit object and can hold more than one field. The first field is the exit; an empty or
// non-integer first field says nothing, so it is a gap scoped to the part's run key.
func buildExit(job dispatchBuildJob, path string) (int, gaps) {
	var g gaps
	first, _, _ := cutField(job.GroupExit)
	if first == "" {
		g.item(path, job.Run, "holds no exit")
		return 0, g
	}
	exit, err := strconv.Atoi(first)
	if err != nil {
		g.item(path, job.Run, "holds %q, which is no exit", first)
		return 0, g
	}
	return exit, g
}

func cutField(text string) (field, rest string, found bool) {
	for i, r := range text {
		if r == ' ' || r == '\t' || r == '\n' || r == '\r' {
			return text[:i], text[i+1:], true
		}
	}
	return text, "", false
}
