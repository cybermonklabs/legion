//go:build testhooks

package main

import (
	"errors"
	"fmt"
	"strings"
	"testing"
	"time"

	"github.com/google/uuid"
	"github.com/sjawhar/envoy/internal/dispatch/mergebot"
	"github.com/sjawhar/envoy/internal/dispatch/mergebot/mergebotstore"
	"github.com/sjawhar/envoy/internal/testwait"
)

func TestMergeBotRehearsalBuildJournal(t *testing.T) {
	if *mergeBotRehearsalLive == "" {
		t.Skip("set LEGION_MERGE_BOT_REHEARSAL_LIVE through run-live.sh")
	}
	runtimeLiveRequireDatabase(t)
	h := startMergeBotRuntime(t, mergebot.ModeStage, runtimeScenario{Name: "started-build-journal", Pulls: 1, OneCIJob: true})
	records := mergebotstore.New(h.database.Pool)
	testwait.Until(t, "the live pull to have readable rules before storing the build fixture", func() (withOutput[mergebot.Group], bool) {
		group, found, err := records.LastGroup(t.Context(), runtimeRepo)
		if err != nil {
			t.Fatal(err)
		}
		return readWith(group, h.process.Output), found && len(group.Members) == 1 && group.Members[0].Head == h.pulls[0].Head
	})
	appendEvent := func(id uuid.UUID, e mergebot.BuildEvent) {
		e.Repo, e.Staging, e.Push = runtimeRepo, id, 1
		if err := records.AppendBuildEvent(t.Context(), e); err != nil {
			t.Fatalf("append %s for %s/%s: %v", e.Kind, id, e.Job, err)
		}
	}
	var examples []mergebot.Staging
	for i, outcome := range []string{"passed", "failed"} {
		started := time.Now()
		s := seedStartedBuild(h, records, i)
		examples = append(examples, s)
		appendEvent(s.ID, mergebot.BuildEvent{Kind: mergebot.BuildResult, Result: outcome, TargetReportsDigest: strings.Repeat("a", 64)})
		const missingTester = "the bot has no build-service tester"
		before := strings.Count(h.process.Output.String(), missingTester)
		startedSQL(t, h, `update merge_bot_marks set claimed_at=now()-interval '1 minute' where repo=$1 and kind='staging'`, runtimeRepo)
		waitStartedRow(h, s.ID, "a bot without a tester to reach the started build with a "+outcome+" journal result", func(row mergebot.Staging) bool {
			return strings.Count(h.process.Output.String(), missingTester) > before || len(row.Pushes[0].Cancelled) != 0
		})
		stillOnlyStartedPush(h, s.ID, "no build tester with a "+outcome+" journal result")
		events, err := records.BuildEvents(t.Context(), runtimeRepo, s.ID, 1)
		if err != nil || len(events) != 4 || events[3].Kind != mergebot.BuildResult || events[3].Result != outcome {
			t.Fatalf("build journal after a bot pass: %v %+v", err, events)
		}
		t.Logf("PROXY staging %s/1 kept its %s journal result with no tester after aging the push (%s)", s.ID, outcome, time.Since(started))
		startedSQL(t, h, `update merge_bot_marks set claimed_at=now()+interval '1 hour' where repo=$1 and kind='staging'`, runtimeRepo)
		appendEvent(s.ID, mergebot.BuildEvent{Kind: mergebot.BuildJobIntent, Job: "late", Role: mergebot.BuildRolePart})
		verdict := mergebot.StagingPassed
		if outcome == "failed" {
			verdict = mergebot.StagingUnknown
		}
		if ok, err := records.EndStaging(t.Context(), runtimeRepo, s.ID, 1, 0, verdict, nil, nil, mergebot.ModeStage); err != nil || !ok {
			t.Fatalf("store fixture verdict %s: %t %v", verdict, ok, err)
		}
		create := mergebot.BuildEvent{Repo: runtimeRepo, Staging: s.ID, Push: 1, Kind: mergebot.BuildJobCreated, Job: "late", Name: "late-manager-job", UID: "late-manager-uid"}
		if err := records.AppendBuildEvent(t.Context(), create); !errors.Is(err, mergebot.ErrBuildRunEnded) {
			t.Fatalf("after verdict %s, append Job create: %v, want %v", verdict, err, mergebot.ErrBuildRunEnded)
		}
		t.Logf("PROXY staging %s/1 rejected Job create after verdict %s: %v", s.ID, verdict, mergebot.ErrBuildRunEnded)
	}

	started := time.Now()
	deleteReason := examples[0]
	appendEvent(deleteReason.ID, mergebot.BuildEvent{Kind: mergebot.BuildJobDeleted, Job: "plan"})
	journalReason := examples[1]
	appendEvent(journalReason.ID, mergebot.BuildEvent{Kind: mergebot.BuildJobDeleted, Job: "plan"})
	appendEvent(journalReason.ID, mergebot.BuildEvent{Kind: mergebot.BuildJobLost, Job: "plan", Reason: "manager could not see the Job"})
	noneReason := seedStartedBuild(h, records, 2)
	appendEvent(noneReason.ID, mergebot.BuildEvent{Kind: mergebot.BuildJobDeleted, Job: "plan"})
	appendEvent(noneReason.ID, mergebot.BuildEvent{Kind: mergebot.BuildResult, Result: "none", Reason: "the build had no result within its test limit"})
	want := func(id uuid.UUID, end, reason string) {
		t.Helper()
		var reply struct {
			Stagings []struct {
				ID     string `json:"id"`
				Pushes []struct {
					Build struct {
						Jobs []struct {
							Run        string `json:"run"`
							End        string `json:"end"`
							LostReason string `json:"lost_reason"`
						} `json:"jobs"`
					} `json:"build"`
				} `json:"pushes"`
			} `json:"stagings"`
		}
		readStartedAPI(t, h.process, startedRow(h, id).StartedAt, &reply)
		for _, s := range reply.Stagings {
			if s.ID != id.String() || len(s.Pushes) != 1 {
				continue
			}
			for _, job := range s.Pushes[0].Build.Jobs {
				if job.Run != "plan" {
					continue
				}
				t.Logf("curl staging %s/1 Job %q returned end=%q lost_reason=%q (%s)", id, job.Run, job.End, job.LostReason, time.Since(started))
				if job.End != end || job.LostReason != reason {
					t.Errorf("staging %s/1 Job plan: want end=%q lost_reason=%q", id, end, reason)
				}
				return
			}
		}
		t.Fatalf("curl staging API returned no plan Job for staging %s: %+v", id, reply)
	}
	want(deleteReason.ID, "lost", "the bot deleted the Job")
	want(journalReason.ID, "lost", "manager could not see the Job")
	want(noneReason.ID, "lost", "the build had no result within its test limit")
	appendEvent(noneReason.ID, mergebot.BuildEvent{Kind: mergebot.BuildJobLost, Job: "plan", Reason: "worker stopped reporting"})
	want(noneReason.ID, "lost", "worker stopped reporting")
	appendEvent(noneReason.ID, mergebot.BuildEvent{Kind: mergebot.BuildEvidence, Job: "plan", Digest: strings.Repeat("a", 64), GroupExit: "0"})
	want(noneReason.ID, "complete", "")
}

func seedStartedBuild(h *mergeBotRuntime, records *mergebotstore.Store, fixture int) mergebot.Staging {
	t := h.t
	t.Helper()
	id := uuid.Must(uuid.NewV7())
	p := h.pulls[0]
	base := fmt.Sprintf("%040x", fixture+1)
	s := mergebot.Staging{Repo: runtimeRepo, ID: id, Group: id, BaseSHA: base, Tester: mergebot.TesterBuild, StartedMode: mergebot.ModeStage,
		Members: []mergebot.Member{{Number: p.Number, Head: p.Head}}}
	if ok, err := records.StartStaging(t.Context(), s, nil); err != nil || !ok {
		t.Fatalf("start fixture build staging: %t %v", ok, err)
	}
	tree := h.origin.Git(t, h.bare, "rev-parse", p.Head+"^{tree}")
	if ok, err := records.RecordStagingBuild(t.Context(), s.Repo, id, p.Head, tree, []string{p.Head}); err != nil || !ok {
		t.Fatalf("record fixture build tree: %t %v", ok, err)
	}
	ref := fmt.Sprintf("%s%s/1", mergebot.StagingRefPrefix(mergebot.TesterBuild), id)
	if ok, err := records.IntendPush(t.Context(), s.Repo, id, 0, 0, mergebot.StagingPush{N: 1, Ref: ref, Reason: mergebot.PushFirst}); err != nil || !ok {
		t.Fatalf("record fixture build push intent: %t %v", ok, err)
	}
	if ok, err := records.MarkPushSent(t.Context(), s.Repo, id, 1); err != nil || !ok {
		t.Fatalf("record fixture build push send: %t %v", ok, err)
	}
	for _, e := range []mergebot.BuildEvent{
		{Kind: mergebot.BuildJobIntent, Job: "plan", Role: mergebot.BuildRolePlan, Arch: "amd64"},
		{Kind: mergebot.BuildJobCreated, Job: "plan", Name: "manager-job", UID: "manager-uid"},
		{Kind: mergebot.BuildJobAdmitted, Job: "plan", Worker: "dispatch", At: time.Now().Add(-10 * time.Hour)},
	} {
		e.Repo, e.Staging, e.Push = s.Repo, id, 1
		if err := records.AppendBuildEvent(t.Context(), e); err != nil {
			t.Fatalf("record build journal fixture %s: %v", e.Kind, err)
		}
	}
	ageStartedPush(h, id, 1, "10 hours", "31 minutes")
	return s
}
