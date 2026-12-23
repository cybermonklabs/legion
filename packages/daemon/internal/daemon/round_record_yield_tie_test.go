package daemon

import (
	"encoding/json"
	"strings"
	"testing"

	"github.com/sjawhar/legion/daemon/internal/ghrepo"
	"github.com/sjawhar/legion/daemon/internal/record"
)

func TestARoundsCallThatYieldsGivesATieToTheNewestRecord(t *testing.T) {
	t.Parallel()
	for _, tc := range []struct {
		name       string
		roundFirst bool
		says, not  string
		repository string
	}{
		{name: "the_round's_record_is_the_newer", says: passedOverCommit, not: launchReadCommit, repository: podUpdateRepo},
		{name: "control:_the_launch's_record_is_the_newer", roundFirst: true, says: launchReadCommit, not: passedOverCommit, repository: "example/launch-read"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			rig := podlessKeptVolumeRound(t)
			taken := withPodTaken(rig, "launch-volume-1")
			taken.Repository = "example/launch-read"
			read := workspaceRead{round: podUpdateRound, by: viaIssue, at: rig.clock.Now(), work: roundUnpushed, origin: ghrepo.MustParse(podUpdateRepo)}
			var round string
			recordRound := func() {
				recorded, err := rig.s.recordRoundReplacement(rig.ctx, podUpdateIssue, podUpdateRound, podUpdatePod, roundBreakingDrift, read)
				if err != nil {
					t.Fatalf("record the round's replacement by issue: %v", err)
				}
				round = recorded.Operation
			}
			if tc.roundFirst {
				recordRound()
			}
			if err := rig.s.recordLaunchTakes(rig.ctx, taken); err != nil {
				t.Fatalf("record the launch's act: %v", err)
			}
			if !tc.roundFirst {
				recordRound()
			}

			finish, err := rig.s.finishReplacement(rig.ctx, round, podUpdateIssue, podUpdatePod, true, func(recordedRead) string { return "the round's own words" })
			if err != nil || !finish.Yielded {
				t.Fatalf("the round's finish = %+v, %v; want it to yield to the launch's record", finish, err)
			}
			standing, err := rig.s.supervisor.store.PodReplacements(rig.ctx, podUpdateProject)
			if err != nil {
				t.Fatal(err)
			}
			if len(standing) != 1 || standing[0].Operation != taken.Operation {
				t.Fatalf("the records standing once the round's call yielded = %+v, want the launch's alone", standing)
			}
			var held replacementRecord
			if err := json.Unmarshal(standing[0].Record, &held); err != nil {
				t.Fatal(err)
			}
			if len(held.Commits) != 1 || held.Commits[0] != tc.says {
				t.Errorf("the launch's record holds the read of commits %v, want the newer record's, %s", held.Commits, tc.says)
			}

			if _, err := rig.s.finishReplacement(rig.ctx, taken.Operation, podUpdateIssue, podUpdatePod, false, launchMessage(taken)); err != nil {
				t.Fatalf("finish the launch's record: %v", err)
			}
			told := rig.architectNotices(record.WorkspaceTakenNotice)
			if len(told) != 1 || !strings.Contains(told[0].Reason, tc.says) || strings.Contains(told[0].Reason, tc.not) {
				t.Fatalf("the architect was told %+v, want one workspace-taken notice naming %s, the newer record's commit, and not %s", told, tc.says, tc.not)
			}
			if !strings.Contains(told[0].Reason, "look on the branches of the repository `"+tc.repository+"`. Fetch each task's assigned branch and any recovery branch") {
				t.Fatalf("the notice does not point to the selected read's repository %s: %s", tc.repository, told[0].Reason)
			}
		})
	}
}
