package daemon

import (
	"context"
	"fmt"
	"testing"
	"time"

	"github.com/sjawhar/legion/daemon/internal/admit"
	"github.com/sjawhar/legion/daemon/internal/blockers"
	"github.com/sjawhar/legion/daemon/internal/config"
	"github.com/sjawhar/legion/daemon/internal/dispatch"
	"github.com/sjawhar/legion/daemon/internal/ghbranch"
	"github.com/sjawhar/legion/daemon/internal/ghrepo"
	"github.com/sjawhar/legion/daemon/internal/intake"
	"github.com/sjawhar/legion/daemon/internal/record"
	"github.com/sjawhar/legion/daemon/internal/workflow"
	"github.com/sjawhar/legion/daemon/internal/workflow/workflowtest"
)

func TestAnApprovalAppliedAfterThePersonParkedTheRootAgainQueuesNoHandover(t *testing.T) {
	t.Parallel()
	const key = "LEGION-755"
	person := dispatch.Actor{Kind: "user", ID: "sami"}
	approved := time.Date(2026, 11, 20, 12, 0, 0, 0, time.UTC)
	event := func(seq int64, status string) intake.DispatchIssue {
		return intake.DispatchIssue{Key: key, Seq: seq, Type: "issue.updated", Status: status, Title: key, Rank: "A", HandedOver: true,
			Labels: []string{dispatch.LegionLabel}, ResolvedRepo: "acme/widgets"}
	}
	approval := intake.DispatchArtifact{Key: key, ArtifactID: "art-1", Kind: intake.DispatchArtifactApproved, Version: 1, Actor: person,
		Mark: record.EventMark{Seq: 9, At: approved}}
	for _, tc := range []struct {
		name      string
		order     []intake.Fact
		statusSeq int64
		want      int
	}{
		// Dispatch's row: the status last moved at 5, before the approval at 9, and a rename at 11 moved no status.
		{name: "no change of status after the approval queues the handover",
			order: []intake.Fact{event(5, "icebox"), approval}, statusSeq: 5, want: 1},
		// Dispatch's row: the person set todo at 10 and parked the root again at 11, after the approval.
		{name: "the todo applies after the second park, then the approval",
			order: []intake.Fact{event(5, "icebox"), event(11, "icebox"), event(10, "todo"), approval}, statusSeq: 11},
		{name: "the replay applies the approval, then the todo",
			order: []intake.Fact{event(5, "icebox"), event(11, "icebox"), approval, event(10, "todo")}, statusSeq: 11},
	} {
		t.Run(tc.name, func(t *testing.T) {
			ctx := context.Background()
			pool := isolatedOutboxPool(t)
			records := record.NewStore()
			repos := newRepositories("LEGION", ghrepo.Renames{})
			repos.fill(ghrepo.MustParse("acme/widgets"))
			branches := newDefaultBranches(roleTokens{}, repos, "", defaultBranchTTL, time.Now)
			branches.read["acme/widgets"] = defaultBranchRead{repository: ghbranch.Repository{Name: ghrepo.MustParse("acme/widgets"), DefaultBranch: "main"}, at: time.Now()}
			shown := shownUnder(key, "icebox", "", true)
			shown.PrimaryArtifactID, shown.LastSeq, shown.StatusSeq = "art-1", 11, tc.statusSeq
			client := &eventLogDispatch{}
			client.issues = map[string]dispatch.Issue{key: shown}
			w := &workflowRuntime{pool: pool, records: records, dispatch: client, repositories: repos, defaultBranches: branches, log: quietLogger()}
			engine := workflow.New(records, workflow.Config{Project: "LEGION", Repositories: testRepositories, Steps: config.DesignGateRootIssues.Steps()}, quietLogger(), workflowtest.Core)
			admission := admit.New(records, engine, 1, "LEGION", quietLogger())
			mirror := blockers.NewMirror(records, "LEGION")

			var preparedApproval intake.DispatchArtifact
			for i, fact := range tc.order {
				var prepared intake.Fact
				var err error
				switch fact := fact.(type) {
				case intake.DispatchIssue:
					prepared, err = w.prepareRepository(ctx, fact)
				case intake.DispatchArtifact:
					preparedApproval, err = w.prepareArtifact(ctx, fact)
					prepared = preparedApproval
				}
				if err != nil {
					t.Fatalf("prepare fact %d (%T): %v", i, fact, err)
				}
				if _, err := intake.ApplyFact(ctx, pool, "dispatch", fmt.Sprintf("event-%d", i), prepared, mirror, engine, admission); err != nil {
					t.Fatalf("apply fact %d (%T): %v", i, fact, err)
				}
				settleOwedPasses(t, pool, mirror, engine, admission)
			}

			var handovers int
			if err := pool.QueryRow(ctx, `select count(*) from outbox where kind = 'dispatch_status' and issue = $1 and payload->>'kind' = 'person-handover'`,
				key).Scan(&handovers); err != nil {
				t.Fatalf("read the status writes of %s: %v", key, err)
			}
			if handovers != tc.want {
				t.Fatalf("the approval at sequence 9 queued %d person's handovers of %s, want %d (the prepared approval's read shows the status last moved at %d)",
					handovers, key, tc.want, preparedApproval.Issue.StatusSeq)
			}
		})
	}
}
