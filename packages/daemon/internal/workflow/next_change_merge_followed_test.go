package workflow

import (
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/sjawhar/legion/daemon/internal/dispatch"
	"github.com/sjawhar/legion/daemon/internal/phase"
	"github.com/sjawhar/legion/daemon/internal/record"
)

func inRepository(block dispatch.CheckBlock, repo string) dispatch.CheckBlock {
	block.ComparedWith = slices.Clone(block.ComparedWith)
	for at := range block.ComparedWith {
		block.ComparedWith[at].Repo = repo
	}
	return block
}

func TestANextChangeKeepsTheNewestMergeOfTheSetAsItsSnapshot(t *testing.T) {
	t.Parallel()
	for _, tc := range []struct {
		name     string
		linkedAt time.Time
		want     record.Merge
	}{
		{name: "the linked pull request merged last", linkedAt: waitMergedAt.Add(30 * time.Second),
			want: record.Merge{Number: deployLink.Number, SHA: deployMerged.MergeSHA, Repo: deployLink.Repo}},
		{name: "the own pull request merged last", linkedAt: waitMergedAt.Add(-30 * time.Minute),
			want: record.Merge{Number: waitRootNumber, SHA: waitRootMerge, Repo: waitRepo}},
	} {
		t.Run(tc.name, func(t *testing.T) {
			rig := newWaitRig(t, "")
			rig.seedRoot(phase.Merging, "retro")
			rig.fact(linksOf(waitRoot, 2, "retro", deployLink))
			rig.fact(linkRead(waitRoot, deployLink.Repo, deployLink.Number, record.PullRequestOpen, "fix/deploy"))
			linked := deployMerged
			linked.MergedAt = tc.linkedAt
			rig.fact(linked)
			rig.mergeRoot()
			snapshotIs := func(when string, want record.Merge) {
				t.Helper()
				if got := rig.issue(waitRoot).Merge; got.Number != want.Number || !strings.EqualFold(got.Repo, want.Repo) || got.SHA != want.SHA {
					t.Fatalf("the merge snapshot of %s %s = %s#%d at %s, want %s#%d at %s, the newest merge of its set",
						waitRoot, when, got.Repo, got.Number, got.SHA, want.Repo, want.Number, want.SHA)
				}
			}
			rig.stands(waitRoot, phase.Verifying, "testing")
			snapshotIs("in verifying", tc.want)

			rig.read(waitRoot, answerOf(waitRoot, nil, inRepository(failing("c-after", tc.want.SHA), tc.want.Repo)))
			rig.started(waitRoot, changeGeneration, 1)
			for _, pr := range []struct {
				repo   string
				number int
			}{{waitRepo, waitRootNumber}, {deployLink.Repo, deployLink.Number}} {
				if row := storedPullRequest(t, rig.pool, pr.repo, pr.number); row != nil {
					t.Fatalf("premise: after the next change's start %s#%d is %+v, want its row deleted with the generation before", pr.repo, pr.number, row)
				}
			}
			snapshotIs("after its next change's clear", tc.want)
		})
	}
}
