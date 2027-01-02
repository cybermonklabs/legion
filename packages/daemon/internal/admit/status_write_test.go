package admit

import (
	"context"
	"io"
	"log/slog"
	"reflect"
	"strconv"
	"testing"
	"time"

	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgxpool"

	"github.com/cybermonklabs/legion/packages/daemon/internal/claim"
	"github.com/cybermonklabs/legion/packages/daemon/internal/config"
	"github.com/cybermonklabs/legion/packages/daemon/internal/intake"
	"github.com/cybermonklabs/legion/packages/daemon/internal/phase"
	"github.com/cybermonklabs/legion/packages/daemon/internal/record"
	"github.com/cybermonklabs/legion/packages/daemon/internal/supervise"
	"github.com/cybermonklabs/legion/packages/daemon/internal/workflow"
	"github.com/cybermonklabs/legion/packages/daemon/internal/workflow/workflowtest"
)

// TestAnOutsideSessionsWriteWhereNoTreeRunsIsAPersonsMove: a status write by a session that claims no
// role in the issue's tree, on an issue that is not the root of a running tree, does what the same
// write by a person does. R36 makes an accepted move to Backlog stop the issue's local team and the
// teams of its open descendants, and it excludes no writer (dispatch://INFRA-3570/spec#b-w-backlog-stop),
// so a session's park and a person's park stop the same work. The person's write names its person,
// as each event that a person makes does.
func TestAnOutsideSessionsWriteWhereNoTreeRunsIsAPersonsMove(t *testing.T) {
	t.Parallel()
	until := fixedNow.Add(time.Hour)
	parent := "LEGION-1"
	for _, tc := range []struct {
		name        string
		issues      []record.Issue
		slots       []string
		key         string
		status      string
		actor       string
		claims      []ownerClaim
		taken       func(t *testing.T, pool *pgxpool.Pool)
		neverMerged []string
	}{
		{name: "a running tree's child parked", key: "LEGION-2", status: "backlog",
			issues: []record.Issue{
				{Key: "LEGION-1", Repo: "acme/widgets", DefaultBranch: "main", GitHubRepo: "acme/widgets", Project: testProject, Title: "LEGION-1", Tree: "LEGION-1", Phase: phase.Implementing, Generation: 1, Status: "in_progress", DispatchStatus: "in_progress", Rank: "A", HandedOver: true, LastDispatchSeq: 3},
				{Key: "LEGION-2", Repo: "acme/widgets", DefaultBranch: "main", GitHubRepo: "acme/widgets", Project: testProject, Title: "LEGION-2", Tree: "LEGION-1", Parent: &parent, Phase: phase.Implementing, Generation: 1, Status: "in_progress", DispatchStatus: "in_progress", Rank: "B", LastDispatchSeq: 3},
			},
			slots: []string{"LEGION-1"},
			taken: func(t *testing.T, pool *pgxpool.Pool) {
				if got := issue(t, pool, "LEGION-2"); got.Phase != phase.Done || got.Status != "backlog" {
					t.Fatalf("child after a person's backlog = %#v, want it parked", got)
				}
			}},
		{name: "a root waiting for its slot parked", key: "LEGION-5", status: "backlog",
			issues: []record.Issue{
				{Key: "LEGION-1", Repo: "acme/widgets", DefaultBranch: "main", GitHubRepo: "acme/widgets", Project: testProject, Title: "LEGION-1", Tree: "LEGION-1", Phase: phase.Implementing, Generation: 1, Status: "in_progress", DispatchStatus: "in_progress", Rank: "A", HandedOver: true, LastDispatchSeq: 3},
				{Key: "LEGION-5", Repo: "acme/widgets", DefaultBranch: "main", GitHubRepo: "acme/widgets", Project: testProject, Title: "LEGION-5", Tree: "LEGION-5", Phase: phase.Admitted, Generation: 1, Status: "todo", DispatchStatus: "todo", Rank: "B", HandedOver: true, LastDispatchSeq: 2},
			},
			slots: []string{"LEGION-1"},
			taken: func(t *testing.T, pool *pgxpool.Pool) { assertWaiting(t, pool, nil) }},
		{name: "a lingering root set back to todo", key: "LEGION-5", status: "todo",
			issues: []record.Issue{
				{Key: "LEGION-5", Repo: "acme/widgets", DefaultBranch: "main", GitHubRepo: "acme/widgets", Project: testProject, Title: "LEGION-5", Tree: "LEGION-5", Phase: phase.Done, Generation: 1, Status: "done", DispatchStatus: "done", Rank: "B", HandedOver: true, LingerUntil: &until, LastDispatchSeq: 4},
			},
			neverMerged: []string{"LEGION-5"},
			taken: func(t *testing.T, pool *pgxpool.Pool) {
				if got := issue(t, pool, "LEGION-5"); got.Generation != 2 || got.LingerUntil != nil {
					t.Fatalf("lingering root after a person's todo = %#v, want it re-admitted at generation 2", got)
				}
			}},
		{name: "another tree's architect closes a running tree's child", key: "LEGION-2", status: "done",
			issues: []record.Issue{
				{Key: "LEGION-1", Repo: "acme/widgets", DefaultBranch: "main", GitHubRepo: "acme/widgets", Project: testProject, Title: "LEGION-1", Tree: "LEGION-1", Phase: phase.Implementing, Generation: 1, Status: "in_progress", DispatchStatus: "in_progress", Rank: "A", HandedOver: true, LastDispatchSeq: 3},
				{Key: "LEGION-2", Repo: "acme/widgets", DefaultBranch: "main", GitHubRepo: "acme/widgets", Project: testProject, Title: "LEGION-2", Tree: "LEGION-1", Parent: &parent, Phase: phase.Implementing, Generation: 1, Status: "in_progress", DispatchStatus: "in_progress", Rank: "B", LastDispatchSeq: 3},
			},
			slots: []string{"LEGION-1"}, actor: "ses-architect-of-9",
			claims: []ownerClaim{{tree: "LEGION-9", issue: "LEGION-9", role: claim.RoleArchitect, session: "ses-architect-of-9", state: supervise.StateWorking}},
			taken: func(t *testing.T, pool *pgxpool.Pool) {
				if got := issue(t, pool, "LEGION-2"); got.Phase != phase.Done || got.Status != "done" {
					t.Fatalf("child after a person's done = %#v, want it closed", got)
				}
			}},
		{name: "an earlier session of the tree's architect closes its child", key: "LEGION-2", status: "done",
			issues: []record.Issue{
				{Key: "LEGION-1", Repo: "acme/widgets", DefaultBranch: "main", GitHubRepo: "acme/widgets", Project: testProject, Title: "LEGION-1", Tree: "LEGION-1", Phase: phase.Implementing, Generation: 1, Status: "in_progress", DispatchStatus: "in_progress", Rank: "A", HandedOver: true, LastDispatchSeq: 3},
				{Key: "LEGION-2", Repo: "acme/widgets", DefaultBranch: "main", GitHubRepo: "acme/widgets", Project: testProject, Title: "LEGION-2", Tree: "LEGION-1", Parent: &parent, Phase: phase.Implementing, Generation: 1, Status: "in_progress", DispatchStatus: "in_progress", Rank: "B", LastDispatchSeq: 3},
			},
			slots: []string{"LEGION-1"}, actor: "ses-architect-before",
			claims: []ownerClaim{{tree: "LEGION-1", issue: "LEGION-1", role: claim.RoleArchitect, session: "ses-architect-now", state: supervise.StateWorking}},
			taken: func(t *testing.T, pool *pgxpool.Pool) {
				if got := issue(t, pool, "LEGION-2"); got.Phase != phase.Done || got.Status != "done" {
					t.Fatalf("child after a person's done = %#v, want it closed", got)
				}
			}},
	} {
		t.Run(tc.name, func(t *testing.T) {
			type result struct {
				issues  []record.Issue
				slots   []record.Slot
				effects []effect
			}
			write := func(person, session string) (*pgxpool.Pool, result) {
				pool := migratedPool(t)
				admission := newAdmission(t, 1, slog.New(slog.NewTextHandler(io.Discard, nil)))
				engine := workflow.New(record.NewStore(), workflow.Config{Project: testProject, Repositories: testRepositories, Steps: config.DesignGateRootIssues.Steps(), Linger: time.Hour, Clock: func() time.Time { return fixedNow }}, nil, workflowtest.Core)
				for _, seeded := range tc.issues {
					putIssue(t, pool, seeded)
				}
				confirmNeverMerged(t, pool, tc.neverMerged...)
				inTx(t, pool, func(tx pgx.Tx) {
					for i, key := range tc.slots {
						if err := record.NewStore().PutSlot(context.Background(), tx, record.Slot{Issue: key, Index: i, AdmittedAt: fixedNow}); err != nil {
							t.Fatalf("seed slot: %v", err)
						}
					}
				})
				seedSessionClaims(t, pool, tc.claims...)
				var seen int64
				for _, seeded := range tc.issues {
					if seeded.Key == tc.key {
						seen = seeded.LastDispatchSeq
					}
				}
				written := intake.DispatchIssue{Key: tc.key, ResolvedRepo: "acme/widgets", Seq: seen + 1, Type: "issue.updated", Status: tc.status, Title: tc.key,
					Parent: deref(tc.issues[len(tc.issues)-1].Parent), Rank: "B", HandedOver: true, PersonActor: person, ActorSession: session, StatusChanged: true}
				if tc.status == record.DoneStatus {
					written.Type = "issue.closed"
				}
				apply(t, pool, admission, "written", written, engine)
				var got result
				for _, seeded := range tc.issues {
					got.issues = append(got.issues, withoutMovement(issue(t, pool, seeded.Key)))
				}
				got.slots, got.effects = slots(t, pool), effects(t, pool)
				return pool, got
			}
			personPool, byPerson := write("smoke", "")
			tc.taken(t, personPool)
			actor := tc.actor
			if actor == "" {
				actor = "ses-outsider"
			}
			_, bySession := write("", actor)
			if !reflect.DeepEqual(bySession, byPerson) {
				t.Fatalf("session %s's %s on %s = %+v, want what a person's did: %+v", actor, tc.status, tc.key, bySession, byPerson)
			}
		})
	}
}

// TestAStatusOfAWorkerStillInTheTreeItsIssueLeftKeepsTheIssueInTheLine: an issue that became the root of its own tree
// waits in the line at todo while its worker, whose claim names the old tree until its turn ends, writes another
// status on it. The worker is an agent of the issue, so the issue keeps its place; a session with no claim of it
// moves it out.
func TestAStatusOfAWorkerStillInTheTreeItsIssueLeftKeepsTheIssueInTheLine(t *testing.T) {
	t.Parallel()
	for _, tc := range []struct {
		name, session, status string
		waiting               []string
	}{
		{name: "its worker", session: "ses-worker", status: "todo", waiting: []string{"LEGION-5"}},
		{name: "a session with no claim of it", session: "ses-outsider", status: "needs_review"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			pool := migratedPool(t)
			admission := newAdmission(t, 1, slog.New(slog.NewTextHandler(io.Discard, nil)))
			engine := workflow.New(record.NewStore(), workflow.Config{Project: testProject, Repositories: testRepositories, Steps: config.DesignGateRootIssues.Steps(), Linger: time.Hour, Clock: func() time.Time { return fixedNow }}, nil, workflowtest.Core)
			seedOpenTree(t, pool, "LEGION-1")
			putIssue(t, pool, record.Issue{Key: "LEGION-5", Repo: "acme/widgets", DefaultBranch: "main", GitHubRepo: "acme/widgets", Project: testProject, Title: "LEGION-5", Tree: "LEGION-5", Phase: phase.Admitted, Generation: 1, Status: "todo", Rank: "B", HandedOver: true, LastDispatchSeq: 1})
			seedSessionClaims(t, pool, ownerClaim{tree: "LEGION-9", issue: "LEGION-5", role: claim.RoleImplementer, session: "ses-worker", state: supervise.StateWorking, turn: true})
			assertWaitingForSlot(t, pool, []string{"LEGION-5"})
			apply(t, pool, admission, "written", intake.DispatchIssue{Key: "LEGION-5", ResolvedRepo: "acme/widgets", Seq: 2, Type: "issue.updated",
				Status: "needs_review", Title: "LEGION-5", Rank: "B", HandedOver: true, ActorSession: tc.session, StatusChanged: true}, engine)
			assertWaitingForSlot(t, pool, tc.waiting)
			if got := issue(t, pool, "LEGION-5"); got.Status != tc.status || got.DispatchStatus != "needs_review" {
				t.Fatalf("after needs_review by %s the issue is at %s, with Dispatch's status %s; want %s and needs_review",
					tc.name, got.Status, got.DispatchStatus, tc.status)
			}
		})
	}
}

func TestOnlyAChangeFromTheStatusDispatchLastShowedIsAStatusWrite(t *testing.T) {
	t.Parallel()
	type step struct{ actor, status, title string }
	inFlightWrite := record.OrdinaryStatusWrite("testing", "in_progress", "")
	inFlight := &inFlightWrite
	for _, tc := range []struct {
		name     string
		queued   *record.StatusWrite
		finished bool
		steps    []step
		rows     []record.StatusWrite
	}{
		{name: "an outside session's rename while the daemon's testing is on its way to Dispatch", queued: inFlight,
			steps: []step{{"ses-outsider", "in_progress", "renamed"}}, rows: []record.StatusWrite{*inFlight}},
		{name: "an outside session's rename sent before the daemon's testing landed and applied after the write finished", queued: inFlight, finished: true,
			steps: []step{{"ses-outsider", "in_progress", "renamed"}}},
	} {
		t.Run(tc.name, func(t *testing.T) {
			pool := migratedPool(t)
			admission := newAdmission(t, 1, slog.New(slog.NewTextHandler(io.Discard, nil)))
			engine := workflow.New(record.NewStore(), workflow.Config{Project: testProject, Repositories: testRepositories, Steps: config.DesignGateRootIssues.Steps(), Linger: time.Hour, Clock: func() time.Time { return fixedNow }}, nil, workflowtest.Core)
			seedSlotted(t, pool, "LEGION-1", "A")
			event := func(seq int64, actor, status, title string) {
				apply(t, pool, admission, "event-"+strconv.FormatInt(seq, 10), intake.DispatchIssue{Key: "LEGION-1", ResolvedRepo: "acme/widgets", Seq: seq, Type: "issue.updated", Status: status,
					Title: title, Rank: "A", HandedOver: true, ActorSession: actor}, engine)
			}
			event(2, "", "in_progress", "LEGION-1")
			wantPhase, wantStatus := phase.Admitted, "in_progress"
			if tc.queued != nil {
				wantPhase, wantStatus = phase.Testing, tc.queued.Status
				inTx(t, pool, func(tx pgx.Tx) {
					records, ctx := record.NewStore(), context.Background()
					root, err := records.Issue(ctx, tx, "LEGION-1")
					if err != nil {
						t.Fatalf("read root: %v", err)
					}
					root.Phase, root.Status = wantPhase, wantStatus
					if err := seedPut(ctx, tx, records, *root); err != nil {
						t.Fatalf("put root: %v", err)
					}
					if tc.finished {
						return
					}
					row, err := record.NewOutboxRow("LEGION-1", *tc.queued, fixedNow)
					if err != nil {
						t.Fatalf("build the queued status write: %v", err)
					}
					if err := records.Enqueue(ctx, tx, row); err != nil {
						t.Fatalf("queue the status write: %v", err)
					}
				})
			}

			for i, s := range tc.steps {
				event(int64(i+3), s.actor, s.status, s.title)
			}
			got := issue(t, pool, "LEGION-1")
			var rows []record.StatusWrite
			for _, effect := range effects(t, pool) {
				if payload, ok := effect.payload.(record.StatusWrite); ok {
					rows = append(rows, payload)
				}
			}
			if !reflect.DeepEqual(rows, tc.rows) {
				t.Fatalf("queued status writes %+v, want %+v", rows, tc.rows)
			}
			last := tc.steps[len(tc.steps)-1]
			if got.Phase != wantPhase || got.LingerUntil != nil || got.Status != wantStatus || got.LastDispatchSeq != int64(len(tc.steps)+2) || got.Title != last.title {
				t.Fatalf("root after the events = %#v, want phase %s, not lingering, status %s kept, and the last event's seq and title", got, wantPhase, wantStatus)
			}
			assertSlots(t, pool, []record.Slot{{Issue: "LEGION-1", Index: 0, AdmittedAt: fixedNow}})
		})
	}
}
