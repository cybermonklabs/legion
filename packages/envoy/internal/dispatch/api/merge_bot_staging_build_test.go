package api

import (
	"context"
	"encoding/json"
	"strings"
	"testing"
	"time"

	"github.com/google/uuid"
	"github.com/sjawhar/envoy/internal/dispatch/mergebot"
	"github.com/sjawhar/envoy/internal/dispatch/model"
)

type buildStagingReads struct {
	stagings []mergebot.Staging
	events   map[int][]mergebot.BuildEvent
	asked    []int
}

func (r *buildStagingReads) DayStagings(context.Context, string, time.Time) ([]mergebot.Staging, error) {
	return r.stagings, nil
}
func (r *buildStagingReads) DayStagingLeft(context.Context, string, time.Time) ([]mergebot.StagingLeftTold, error) {
	return nil, nil
}
func (r *buildStagingReads) DayEndedStagings(context.Context, string, time.Time) ([]mergebot.Staging, error) {
	return r.stagings, nil
}
func (r *buildStagingReads) DayEndedStagingLeft(context.Context, string, time.Time) ([]mergebot.StagingLeftTold, error) {
	return nil, nil
}
func (r *buildStagingReads) BuildEvents(_ context.Context, _ string, _ uuid.UUID, push int) ([]mergebot.BuildEvent, error) {
	r.asked = append(r.asked, push)
	return r.events[push], nil
}

// TestMergeBotStagingShowsTheBuildServiceRun: a build staging's push shows its run from the
// tester's journal, and a GitHub staging's push shows none.
func TestMergeBotStagingShowsTheBuildServiceRun(t *testing.T) {
	t.Parallel()
	at := time.Date(2026, 12, 25, 12, 0, 0, 0, time.UTC)
	pod := &mergebot.BuildPod{Name: "p", UID: "uid-p", OwnerUID: "uid-w", Phase: "Succeeded",
		Ended: []mergebot.BuildContainerEnd{{Name: "test", Message: "LEGION_REMOTE_TEST_EXIT=0\nLEGION_REMOTE_TEST_MANIFEST_SHA256=" + strings.Repeat("a", 64) + "\n"}}}
	reads := &buildStagingReads{
		stagings: []mergebot.Staging{
			{ID: uuid.New(), Tester: mergebot.TesterBuild, Pushes: []mergebot.StagingPush{{N: 1, IntendedAt: at}, {N: 2, IntendedAt: at}}},
			{ID: uuid.New(), Pushes: []mergebot.StagingPush{{N: 1, IntendedAt: at, Run: 7}}},
		},
		events: map[int][]mergebot.BuildEvent{
			1: {
				{Kind: mergebot.BuildJobIntent, Job: "mbb-x-1-a-plan", Token: "t1", Role: mergebot.BuildRolePlan, Arch: "amd64"},
				{Kind: mergebot.BuildJobCreated, Job: "mbb-x-1-a-plan", UID: "uid-m"},
				{Kind: mergebot.BuildJobLost, Job: "mbb-x-1-a-plan", Reason: "the Job ended Failed (PodFailurePolicy)"},
				{Kind: mergebot.BuildResult, Result: "none", Reason: "job mbb-x-1-a-plan is lost", RecordedAt: at},
			},
			2: {
				{Kind: mergebot.BuildJobIntent, Job: "mbb-x-2-b-plan", Token: "t2", Role: mergebot.BuildRolePlan, Arch: "amd64"},
				{Kind: mergebot.BuildJobCreated, Job: "mbb-x-2-b-plan", Name: "mbb-x-2-b-plan-q7x2k", UID: "uid-m2"},
				{Kind: mergebot.BuildJobAdmitted, Job: "mbb-x-2-b-plan", Worker: "dispatch"},
				{Kind: mergebot.BuildJobWorker, Job: "mbb-x-2-b-plan", UID: "uid-w"},
				{Kind: mergebot.BuildPodSeen, Job: "mbb-x-2-b-plan", Pod: &mergebot.BuildPod{Name: "p", UID: "uid-p", OwnerUID: "uid-w", Phase: "Running"}},
				{Kind: mergebot.BuildPodEnd, Job: "mbb-x-2-b-plan", Pod: pod, RecordedAt: at},
				{Kind: mergebot.BuildEvidence, Job: "mbb-x-2-b-plan", Digest: strings.Repeat("a", 64), Objects: []mergebot.BuildObjectRef{{Name: "plan.json", Generation: 5, SHA256: "s"}}},
			},
		},
	}
	answer, err := mergeBotStagingDay(context.Background(), reads, model.Viewer{}, "acme/widgets", at, false)
	if err != nil {
		t.Fatal(err)
	}
	build, github := answer.Stagings[0], answer.Stagings[1]
	if build.Tester != mergebot.TesterBuild || github.Tester != mergebot.TesterGitHub || github.Pushes[0].Build != nil {
		t.Fatalf("testers %q and %q, GitHub push build %+v", build.Tester, github.Tester, github.Pushes[0].Build)
	}
	first, second := build.Pushes[0].Build, build.Pushes[1].Build
	if first == nil || first.Result == nil || first.Result.Outcome != "none" || !first.Result.RecordedAt.Equal(at) ||
		first.Jobs[0].End != "lost" || first.Jobs[0].ManagerUID != "uid-m" || first.Jobs[0].Token != "t1" {
		t.Fatalf("first push's run %+v", first)
	}
	if second == nil || second.Result != nil || len(second.Jobs) != 1 {
		t.Fatalf("second push's run %+v", second)
	}
	job := second.Jobs[0]
	if job.Name != "mbb-x-2-b-plan-q7x2k" || job.Run != "mbb-x-2-b-plan" || job.End != "complete" || job.Worker != "dispatch" || job.WorkerUID != "uid-w" || len(job.Pods) != 1 || job.Pods[0].Phase != "Succeeded" ||
		job.Pods[0].EndedAt == nil || job.ManifestDigest != strings.Repeat("a", 64) || job.Objects[0].Generation != 5 {
		t.Fatalf("second push's Job %+v", job)
	}
	data, _ := json.Marshal(job.Pods[0])
	if !strings.Contains(string(data), `"exit_code":0`) || !strings.Contains(string(data), `"owner_uid":"uid-w"`) {
		t.Fatalf("pod JSON %s", data)
	}
}

// TestMergeBotStagingNamesTheBaseBuildsInsideTheBuildResult: the staging and push pair of each base
// the cause compared rides in build.result.base_runs, and a push's base_runs, which names a GitHub
// run and attempt, stays empty for a build staging. The cause is seeded as the journal keeps it.
func TestMergeBotStagingNamesTheBaseBuildsInsideTheBuildResult(t *testing.T) {
	t.Parallel()
	at := time.Date(2026, 12, 25, 12, 0, 0, 0, time.UTC)
	baseStaging := uuid.New()
	var cause mergebot.Cause
	if err := json.Unmarshal([]byte(`{"Complete":true,"BaseBuilds":[{"staging":"`+baseStaging.String()+`","push":2}]}`), &cause); err != nil {
		t.Fatal(err)
	}
	reads := &buildStagingReads{
		stagings: []mergebot.Staging{{ID: uuid.New(), Tester: mergebot.TesterBuild, Pushes: []mergebot.StagingPush{{N: 1, IntendedAt: at}}}},
		events: map[int][]mergebot.BuildEvent{1: {
			{Kind: mergebot.BuildJobIntent, Job: "mbb-x-1-a-p1", Role: mergebot.BuildRolePart, Part: 1},
			{Kind: mergebot.BuildResult, Result: "failed", RecordedAt: at},
			{Kind: mergebot.BuildEvidence, Cause: &cause},
		}},
	}
	answer, err := mergeBotStagingDay(context.Background(), reads, model.Viewer{}, "acme/widgets", at, false)
	if err != nil {
		t.Fatal(err)
	}
	pushes := answer.Stagings[0].Pushes
	if len(pushes) != 1 || len(pushes[0].BaseRuns) != 0 {
		t.Fatalf("a build staging's pushes %+v, want one that names no GitHub base run", pushes)
	}
	data, err := json.Marshal(pushes[0])
	if err != nil {
		t.Fatal(err)
	}
	var answered struct {
		Build struct {
			Result struct {
				BaseRuns []struct {
					Staging string `json:"staging"`
					Push    int    `json:"push"`
				} `json:"base_runs"`
			} `json:"result"`
		} `json:"build"`
	}
	if err := json.Unmarshal(data, &answered); err != nil {
		t.Fatal(err)
	}
	base := answered.Build.Result.BaseRuns
	if len(base) != 1 || base[0].Staging != baseStaging.String() || base[0].Push != 2 {
		t.Fatalf("the push answered %s, which does not name the base build %s/2", data, baseStaging)
	}
}
