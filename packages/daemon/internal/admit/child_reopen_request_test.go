package admit

import (
	"context"
	"io"
	"log/slog"
	"testing"
	"time"

	"github.com/jackc/pgx/v5"

	"github.com/sjawhar/legion/daemon/internal/claim"
	"github.com/sjawhar/legion/daemon/internal/config"
	"github.com/sjawhar/legion/daemon/internal/intake"
	"github.com/sjawhar/legion/daemon/internal/phase"
	"github.com/sjawhar/legion/daemon/internal/record"
	"github.com/sjawhar/legion/daemon/internal/workflow"
	"github.com/sjawhar/legion/daemon/internal/workflow/workflowtest"
)

// TestATodoOnAVerifiedClosedChildStartsOneChangeInItsParentsTreeWithItsRequest moves a child that
// stands at its verified close back to todo, as a person and as the project's controller, under a
// parent whose tree is live. Each move starts the child's next generation once, under the same open
// parent and in the parent's tree, with one architect start, and records the request the move makes,
// carried by that generation, so the passes of the child's earlier work cannot close it again (R22:
// "Verified close needs ... no open defect or request." "Authorized reopen starts only the requested
// work."). A person's move of the done child to in_progress requests no next change, and a todo the
// person sends after it, before the child closes again, starts that change with its request, as a
// todo alone does. A child a person closed by hand stands at no verified close: its todo takes
// today's path and records no request.
func TestATodoOnAVerifiedClosedChildStartsOneChangeInItsParentsTreeWithItsRequest(t *testing.T) {
	t.Parallel()
	const root, child, artifact = "LEGION-1", "LEGION-2", "7d1e3a5c-9b2f-4c6e-8a40-3f5d7b9e1c26"
	type asked struct {
		role   claim.Role
		person string
		text   string
	}
	for _, tc := range []struct {
		name            string
		verified        bool
		inProgressFirst bool
		move            func(*intake.DispatchIssue)
		want            []asked
	}{
		{name: "a person's todo", verified: true, move: func(fact *intake.DispatchIssue) { fact.PersonActor = "alice" },
			want: []asked{{role: record.RequesterPerson, person: "alice", text: "person alice set LEGION-2 to todo (issue.updated, Dispatch sequence 3)"}}},
		{name: "the controller's todo", verified: true, move: func(fact *intake.DispatchIssue) {
			fact.ActorSession, fact.Requester = "ses-controller", claim.RoleController
		}, want: []asked{{role: claim.RoleController, text: "controller through session ses-controller set LEGION-2 to todo (issue.updated, Dispatch sequence 3)"}}},
		{name: "a person's in_progress, then a todo before the close", verified: true, inProgressFirst: true,
			move: func(fact *intake.DispatchIssue) { fact.PersonActor = "alice" },
			want: []asked{{role: record.RequesterPerson, person: "alice", text: "person alice set LEGION-2 to todo (issue.updated, Dispatch sequence 4)"}}},
		{name: "a person's todo after a close by hand", move: func(fact *intake.DispatchIssue) { fact.PersonActor = "alice" }},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			pool := migratedPool(t)
			admission := newAdmission(t, 2, slog.New(slog.NewTextHandler(io.Discard, nil)))
			engine := workflow.New(record.NewStore(), workflow.Config{Project: testProject, Repositories: testRepositories,
				Steps: config.DesignGateRootIssues.Steps(), Linger: time.Hour, Clock: func() time.Time { return fixedNow }}, nil, workflowtest.Core)
			approved := 1
			seedSlotted(t, pool, root, "A")
			parent := root
			closed := record.Issue{Key: child, Repo: "acme/widgets", DefaultBranch: "main", GitHubRepo: "acme/widgets", Tree: root,
				Project: testProject, Title: "child", Parent: &parent, Phase: phase.Done, Generation: 1, Status: record.DoneStatus,
				DispatchStatus: record.DoneStatus, Rank: "B", LastDispatchSeq: 2}
			if tc.verified {
				closed.ClosedOnChecksAt = new(fixedNow.Add(-time.Hour))
			}
			inTx(t, pool, func(tx pgx.Tx) {
				records, ctx := record.NewStore(), context.Background()
				rootIssue, err := records.Issue(ctx, tx, root)
				if err != nil {
					t.Fatalf("read root: %v", err)
				}
				rootIssue.Phase = phase.Implementing
				for _, put := range []error{
					seedPut(ctx, tx, records, *rootIssue),
					records.PutGate(ctx, tx, record.DesignGate{Issue: root, ArtifactID: artifact, LatestVersion: 1, ApprovedVersion: &approved}),
					seedPut(ctx, tx, records, closed),
				} {
					if put != nil {
						t.Fatalf("seed: %v", put)
					}
				}
			})
			confirmNeverMerged(t, pool, child)
			if got := issue(t, pool, child); (got.ClosedOnChecksAt != nil) != tc.verified || got.Status != record.DoneStatus {
				t.Fatalf("premise: %s stands at %s, closed on checks at %v; want done, at its verified close %t", child, got.Status, got.ClosedOnChecksAt, tc.verified)
			}

			seq := int64(3)
			if tc.inProgressFirst {
				apply(t, pool, admission, "child-in-progress", intake.DispatchIssue{Key: child, ResolvedRepo: "acme/widgets", Seq: seq,
					Type: "issue.updated", Status: "in_progress", StatusChanged: true, Title: "child", Parent: root, Rank: "B", PersonActor: "alice"}, engine)
				var open []record.Defect
				inTx(t, pool, func(tx pgx.Tx) {
					var err error
					if open, err = record.NewStore().OpenDefects(context.Background(), tx, child); err != nil {
						t.Fatalf("read the open defects of %s: %v", child, err)
					}
				})
				if got := issue(t, pool, child); got.Generation != 1 || len(open) != 0 {
					t.Fatalf("after a person's in_progress %s stands at generation %d with the open defects %+v; want generation 1 and no request",
						child, got.Generation, open)
				}
				seq++
			}
			todo := intake.DispatchIssue{Key: child, ResolvedRepo: "acme/widgets", Seq: seq, Type: "issue.updated", Status: "todo",
				StatusChanged: true, Title: "child", Parent: root, Rank: "B"}
			tc.move(&todo)
			apply(t, pool, admission, "child-todo", todo, engine)
			tickWithChildAdmissions(t, pool, admission, "current-child-admission", childAdmissionFixture{child, root, seq})

			reopened := issue(t, pool, child)
			architectStarts := 0
			for _, got := range effects(t, pool) {
				if request, ok := got.payload.(record.SuperviseRequest); ok && got.issue == child && request.Op == "start" && request.Role == claim.RoleArchitect {
					architectStarts++
				}
			}
			if reopened.Tree != root || reopened.Parent == nil || *reopened.Parent != root || reopened.Generation != 2 || architectStarts != 1 {
				t.Fatalf("after the todo %s stands in tree %s under %v at generation %d with %d architect starts; want generation 2 under %s in its tree, started once",
					child, reopened.Tree, reopened.Parent, reopened.Generation, architectStarts, root)
			}
			if reopened.ReadmittedGeneration != 2 || reopened.ReadmittedSeq != seq {
				t.Fatalf("after the todo %s was re-admitted at generation %d on Dispatch sequence %d; want generation 2 on the todo at %d",
					child, reopened.ReadmittedGeneration, reopened.ReadmittedSeq, seq)
			}
			var got []asked
			inTx(t, pool, func(tx pgx.Tx) {
				open, err := record.NewStore().OpenDefects(context.Background(), tx, child)
				if err != nil {
					t.Fatalf("read the open defects of %s: %v", child, err)
				}
				for _, defect := range open {
					if defect.Kind != record.DefectKindRequest || defect.Generation != 1 || defect.CarriedBy != 2 {
						t.Fatalf("%s holds the open %s defect %+v, want only requests made at generation 1 and carried by generation 2", child, defect.Kind, defect)
					}
					got = append(got, asked{role: defect.Role, person: defect.Person, text: defect.Text})
				}
			})
			if len(got) != len(tc.want) || len(got) == 1 && got[0] != tc.want[0] {
				t.Fatalf("%s holds the open requests %+v after the todo, want %+v", child, got, tc.want)
			}
		})
	}
}
