package workflow

import (
	"fmt"
	"reflect"
	"testing"
	"time"

	"github.com/sjawhar/legion/daemon/internal/claim"
	"github.com/sjawhar/legion/daemon/internal/intake"
	"github.com/sjawhar/legion/daemon/internal/phase"
	"github.com/sjawhar/legion/daemon/internal/record"
)

func TestConfirmedConflictTellsTheCurrentRoleOncePerHead(t *testing.T) {
	t.Parallel()
	const key = "LEGION-208"
	for _, tc := range []struct {
		phase phase.Phase
		role  claim.Role
	}{
		{phase.Admitted, claim.RoleArchitect},
		{phase.Implementing, claim.RoleImplementer},
		{phase.Planning, claim.RolePlanner},
		{phase.Testing, claim.RoleTester},
		{phase.Reviewing, claim.RoleReviewer},
		{phase.Accepting, claim.RoleArchitect},
		{phase.Retro, claim.RoleImplementer},
	} {
		t.Run(string(tc.phase), func(t *testing.T) {
			status := PhaseStatus(tc.phase)
			if tc.phase == phase.Admitted {
				status = "in_progress"
			}
			pool := seedConflictIssue(t, tc.phase, status, settledGreen("ci"))
			var reads []string
			applyRefusingNothing(t, pool, readingEngine(&reads), basePushOntoMain)
			if !reflect.DeepEqual(reads, []string{key}) {
				t.Errorf("base push in %s queued reads for %v, want [%s]", tc.phase, reads, key)
			}
			rules := &record.BaseRules{Required: []string{"ci"}}
			applyRefusingNothing(t, pool, readsAfter(0), conflictingRead(rules))
			assertRoleMessages(t, pool, key, nil)
			applyRefusingNothing(t, pool, readsAfter(conflictConfirmWait), conflictingRead(rules))
			pr := recordedPR(t, pool, key)
			if pr.MergeState != record.MergeStateDirty || pr.ConflictingHead != conflictHead || pr.MergeForward != nil {
				t.Fatalf("after confirmation, merge state = %s, conflict = %q, ask = %+v; want a confirmed conflict with no ask", pr.MergeState, pr.ConflictingHead, pr.MergeForward)
			}
			notice := func(head string) record.RoleMessage {
				return record.RoleMessage{Role: treeRoleToken(t, key, tc.role),
					Body: fmt.Sprintf("Pull request https://github.com/sjawhar/legion/pull/42 at %s conflicts with main. No merge forward was requested.", head)}
			}
			assertRoleMessages(t, pool, key, []record.RoleMessage{notice(conflictHead)})

			// A repeated read and a clean answer followed by another conflict on the same head
			// do not tell the role again, even though the latter needs its own two reads.
			applyRefusingNothing(t, pool, readsAfter(2*time.Minute), conflictingRead(rules))
			applyRefusingNothing(t, pool, readsAfter(3*time.Minute), intake.PullRequestMergeability{
				Repo: pr.Repo, Number: pr.Number, Base: pr.Base, HeadSHA: conflictHead,
				Mergeable: record.MergeabilityMergeable, MergeState: record.MergeStateClean})
			push := basePushOntoMain
			push.After = "base-3"
			applyRefusingNothing(t, pool, readsAfter(4*time.Minute), push, conflictingRead(rules))
			applyRefusingNothing(t, pool, readsAfter(4*time.Minute+conflictConfirmWait), conflictingRead(rules))
			assertRoleMessages(t, pool, key, []record.RoleMessage{notice(conflictHead)})

			// With no required checks on this base, the new head also needs no merge forward.
			applyRefusingNothing(t, pool, readsAfter(6*time.Minute), intake.PullRequestSynchronized{
				Repo: pr.Repo, Number: pr.Number, Branch: pr.Branch, Base: pr.Base, HeadSHA: forwardHead})
			next := conflictingRead(&record.BaseRules{})
			next.HeadSHA = forwardHead
			applyRefusingNothing(t, pool, readsAfter(6*time.Minute), next)
			applyRefusingNothing(t, pool, readsAfter(6*time.Minute+conflictConfirmWait), next)
			assertRoleMessages(t, pool, key, []record.RoleMessage{notice(conflictHead), notice(forwardHead)})
			if got := issuePhase(t, pool); got != tc.phase {
				t.Fatalf("after both conflicting heads, phase = %s, want %s", got, tc.phase)
			}
		})
	}
}
