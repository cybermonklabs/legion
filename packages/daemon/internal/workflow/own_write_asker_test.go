package workflow

import (
	"context"
	"fmt"
	"testing"

	"github.com/jackc/pgx/v5"

	"github.com/sjawhar/legion/daemon/internal/claim"
	"github.com/sjawhar/legion/daemon/internal/dispatch"
	"github.com/sjawhar/legion/daemon/internal/intake"
	"github.com/sjawhar/legion/daemon/internal/phase"
	"github.com/sjawhar/legion/daemon/internal/record"
	"github.com/sjawhar/legion/daemon/internal/testpg"
)

// takenFacts keeps each Dispatch issue fact as the handlers after the asker's take receive it.
type takenFacts struct{ facts []intake.DispatchIssue }

func (r *takenFacts) Apply(_ context.Context, _ pgx.Tx, fact intake.Fact) (intake.Result, error) {
	if issue, ok := fact.(intake.DispatchIssue); ok {
		r.facts = append(r.facts, issue)
	}
	return intake.Result{}, nil
}

// A sign-off whose fact did not take has its route write the root's status back in Dispatch
// (api's writeBack), asked by the architect: the record still holds needs_review, and Dispatch
// shows the retro the sign-off wrote. Whichever of the route's own fact and the write's event
// applies first carries the architect as its asker and its own sequence as the proof of its move,
// and takes the asker's row, so the other one, at the same sequence, finds none left.
func TestAWriteBacksEventTakesItsArchitectAskerAsTheRoutesOwnFactDoes(t *testing.T) {
	t.Parallel()
	for _, tc := range []struct {
		name      string
		echoFirst bool
	}{
		{name: "the route's own fact applies first"},
		{name: "the write's event applies first", echoFirst: true},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			rig := newWaitRig(t, "")
			rig.seedRoot(phase.Accepting, "needs_review")
			root := rig.issue(waitRoot)
			root.DispatchStatus, root.LastDispatchSeq = "retro", 2
			seedIssue(t, rig.pool, root)
			seedRecord(t, rig.pool, func(tx pgx.Tx) error {
				_, recorded, err := record.NewStore().RecordOwnWriteAsker(t.Context(), tx, record.OwnWriteAsker{Issue: waitRoot, ReadingSeq: 2,
					Status: "needs_review", Requester: claim.RoleArchitect, Operation: "legion:write_back:" + waitRoot})
				if err == nil && !recorded {
					err = fmt.Errorf("the asker of %s's write-back was not recorded", waitRoot)
				}
				return err
			})
			own := intake.OwnStatusWrite(dispatch.Issue{Key: waitRoot, Title: "root", Status: "needs_review", Rank: "U", LastSeq: 3,
				ResolvedRepo: waitRepo}, claim.RoleArchitect)
			echo := intake.DispatchIssue{Key: waitRoot, Seq: 3, Type: "issue.updated", Status: "needs_review", Title: "root", Rank: "U",
				ResolvedRepo: waitRepo, ClaimKnown: true, DaemonActor: true, StatusChanged: true}
			order := []intake.DispatchIssue{own, echo}
			if tc.echoFirst {
				order = []intake.DispatchIssue{echo, own}
			}
			seen := &takenFacts{}
			for i, fact := range order {
				bootBefore(t, rig.pool, rig.engine)
				if _, err := intake.ApplyFact(context.Background(), testpg.ForProject(rig.pool), "dispatch", fmt.Sprintf("write-back-%d", i), fact,
					rig.engine, admissionStub{}, seen); err != nil {
					t.Fatalf("apply fact %d: %v", i, err)
				}
			}
			if len(seen.facts) == 0 || seen.facts[0].Requester != claim.RoleArchitect || seen.facts[0].StatusMoveSeq != 3 {
				t.Fatalf("the handlers received %+v, want the first fact with the architect as its asker and its own sequence 3 as its move", seen.facts)
			}
			var left int
			if err := rig.pool.QueryRow(t.Context(), "select count(*) from own_write_askers where issue = $1", waitRoot).Scan(&left); err != nil || left != 0 {
				t.Fatalf("own_write_askers holds %d rows of %s after both facts (%v), want none: the first took it", left, waitRoot, err)
			}
			rig.stands(waitRoot, phase.Accepting, "needs_review")
			if got := rig.rows(waitRoot, "dispatch_status"); got != 0 {
				t.Fatalf("%s queued %d status writes after the write-back, want none: the record holds the status it wrote back", waitRoot, got)
			}
		})
	}
}
