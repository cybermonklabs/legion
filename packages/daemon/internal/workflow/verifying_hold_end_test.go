package workflow

import (
	"testing"

	"github.com/sjawhar/legion/daemon/internal/claim"
	"github.com/sjawhar/legion/daemon/internal/phase"
	"github.com/sjawhar/legion/daemon/internal/record"
)

// When the last pull request that holds the close of an issue in verifying stops holding it, with
// no newer merge of the set, the checks are read again at once (dispatch://INFRA-5910 D4, D6;
// decision dispatch://INFRA-5910/comment/4247e846-a1ee-4a26-98d5-7ea34578bc64, part (b)): the read
// made while the pull request held the close opened no production check (openCheckAtRead), so a
// read due at the end of the hold is queued, and applying it opens the check of the snapshot's
// merge. LEGION-208, whose project checks production, enters verifying at its own #42's merge, and
// a person links acme/deploy#6990, open, which holds its close. A read of its checks passes every
// check and opens nothing. Two rows end the hold: the removal of the link, and the close of #6990
// without a merge, which the read of the issue's branch decides.
//
// The fault it catches: an end of the hold that only judges the close again (judgeVerifyingSet),
// under which the check opens at the next read something unrelated asks for, a day's tick or a
// result's event, and not at the end of the hold.
func TestAHoldThatEndsInVerifyingReadsTheChecksAtOnce(t *testing.T) {
	t.Parallel()
	for _, tc := range []struct {
		name string
		end  func(t *testing.T, rig *waitRig)
	}{
		{
			name: "the link of the holding pull request is removed",
			end: func(t *testing.T, rig *waitRig) {
				rig.fact(linksOf(waitRoot, 3, "testing"))
			},
		},
		{
			name: "the holding pull request closes unmerged",
			end: func(t *testing.T, rig *waitRig) {
				rig.fact(deployClosed)
				readBranches(t, rig.pool, rig.apply, waitRoot)
			},
		},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			rig := newWaitRig(t, claim.RoleTester)
			mergedRoot(t, rig)
			rig.stands(waitRoot, phase.Verifying, "testing")
			rig.fact(linksOf(waitRoot, 2, "testing", deployLink))
			rig.fact(linkRead(waitRoot, deployLink.Repo, deployLink.Number, record.PullRequestOpen, "fix/deploy"))
			rig.read(waitRoot, answerOf(waitRoot, nil, passing("c-after", waitRootMerge)))
			if held := rig.stored(waitRoot).PullRequests; len(held) != 1 || held[0].Repo != deployLink.Repo || held[0].Number != deployLink.Number {
				t.Fatalf("premise: after a passing read the stored wait of %s holds the pull requests %+v, want %s alone", waitRoot, held, linkedPR)
			}
			if check := productionCheck(t, rig.pool, waitRoot); check != nil {
				t.Fatalf("premise: after a passing read while %s holds the close of %s its check = %+v, want none", linkedPR, waitRoot, check)
			}
			// The read the entry queued ran: the rows of the issue's reads are its executor's to finish.
			rig.ranOut(waitRoot, string(record.OutboxKindCloseRead))

			tc.end(t, rig)
			ended := rig.now
			rig.stands(waitRoot, phase.Verifying, "testing")
			if held := rig.stored(waitRoot).PullRequests; len(held) != 0 {
				t.Fatalf("after the end of the hold the stored wait of %s holds the pull requests %+v, want none", waitRoot, held)
			}
			rows := issueOutboxOf(t, rig.pool, waitRoot, string(record.OutboxKindCloseRead))
			if len(rows) != 1 || !rows[0].nextAt.Equal(ended) {
				t.Fatalf("after the end of the hold at %s the reads of %s's checks queued are %+v, want one due at %s: the read made while %s held the close opened no check",
					ended, waitRoot, rows, ended, linkedPR)
			}
			payload, err := record.DecodeOutboxPayload(record.OutboxRow{ID: rows[0].id, Kind: record.OutboxKindCloseRead, Issue: waitRoot, Payload: rows[0].payload})
			if err != nil {
				t.Fatalf("decode the read row %d of %s: %v", rows[0].id, waitRoot, err)
			}
			if read := payload.(record.CloseRead); read.Generation != waitGeneration {
				t.Fatalf("the read queued at the end of the hold is %+v, want one of generation %d", read, waitGeneration)
			}

			rig.read(waitRoot, answerOf(waitRoot, nil, passing("c-after", waitRootMerge)))
			check := productionCheck(t, rig.pool, waitRoot)
			if check == nil || !check.Open() || check.Repo != waitRepo || check.Number != waitRootNumber || check.MergeSHA != waitRootMerge ||
				check.Generation != waitGeneration {
				t.Fatalf("after the read the end of the hold queued, the production check of %s = %+v, want the open check of #%d at %s, generation %d",
					waitRoot, check, waitRootNumber, waitRootMerge, waitGeneration)
			}
		})
	}
}
