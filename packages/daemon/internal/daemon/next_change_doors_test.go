package daemon

import (
	"context"
	"reflect"
	"testing"
	"time"

	"github.com/jackc/pgx/v5"

	"github.com/cybermonklabs/legion/packages/daemon/internal/admit"
	"github.com/cybermonklabs/legion/packages/daemon/internal/claim"
	"github.com/cybermonklabs/legion/packages/daemon/internal/dispatch"
	"github.com/cybermonklabs/legion/packages/daemon/internal/intake"
	"github.com/cybermonklabs/legion/packages/daemon/internal/phase"
	"github.com/cybermonklabs/legion/packages/daemon/internal/platform/pg"
	"github.com/cybermonklabs/legion/packages/daemon/internal/record"
	"github.com/cybermonklabs/legion/packages/daemon/internal/store"
	"github.com/cybermonklabs/legion/packages/daemon/internal/workflow"
)

// A request for new work on a closed root starts one next change of that root, at each door that
// can take it and however often the door reads it, only where the root's work merged. The doors
// are a person's todo, the controller's todo and the daemon's startup snapshot of Dispatch's
// committed todo. The change is a new generation of the same issue in its own tree, its approved
// document keeps its approved version, and it follows the earlier merge. A request seen two times
// starts one change. A closed issue whose work never merged takes today's path and starts no next
// change. A merged child of a parent that runs or is in backlog starts its own next change the same way, under the
// same parent in the same tree, and its parent keeps its generation and phase.
//
// Each row gives the issue worker (taskIssueQueue) Dispatch's history of the root: its close at 15
// and the todo at 16 that clears it, written by a person or by the controller's session with
// status_role controller. The live event is the hint the intake consumer hands over for the todo;
// the startup snapshot is the roster's reload of the issue (offerRosterIssue). A merged root stands
// at its verified close of #43 with its primary document approved at version 2. Today's path, the
// re-admission of the root, clears the generation's gates and starts no next change.
func TestEachDoorOfARequestOnMergedWorkStartsOneNextChange(t *testing.T) {
	t.Parallel()
	const live, boot = "the live event", "the startup snapshot"
	for _, tc := range []struct {
		name       string
		controller bool
		merged     bool
		under      string
		reads      []string
		pending    bool
		replay     bool
		historical *record.CheckOutcome
	}{
		{name: "a person's todo", merged: true, reads: []string{live}},
		{name: "the controller's todo", controller: true, merged: true, reads: []string{live}},
		{name: "the startup snapshot of a person's todo with no earlier production check", merged: true, reads: []string{boot, live}},
		{name: "the startup snapshot with an open production check", merged: true, reads: []string{boot, live}, historical: new(record.CheckOutcome(""))},
		{name: "the startup snapshot with a passed production check", merged: true, reads: []string{boot, live}, historical: new(record.CheckRecorded)},
		{name: "the startup snapshot with a production check that did not run", merged: true, reads: []string{boot, live}, historical: new(record.CheckNotRun)},
		{name: "the startup snapshot with a production check that found a defect", merged: true, reads: []string{boot, live}, historical: new(record.CheckDefect)},
		{name: "the startup snapshot of the controller's todo", controller: true, merged: true, reads: []string{boot}},
		{name: "admission carries a pending request", merged: true, pending: true, reads: []string{live, boot}},
		{name: "a person's todo read by its event and then at the daemon's start", merged: true, reads: []string{live, boot}, replay: true},
		{name: "the controller's todo read at the daemon's start and then by its event", controller: true, merged: true, reads: []string{boot, live}},
		{name: "a person's todo on a merged child of a running parent", under: "running", merged: true, reads: []string{live}},
		{name: "the controller's rerun of a merged child of a running parent replayed by its echo and on boot",
			under: "running", controller: true, merged: true, reads: []string{live, live, boot}, replay: true},
		{name: "a person's todo on a merged child whose open parent is in backlog", under: "backlog", merged: true, reads: []string{live}},
		{name: "the controller's todo on a merged child whose open parent is in backlog", under: "backlog", controller: true, merged: true, reads: []string{live}},
		{name: "a person's todo on a legacy child already handed over as a root", under: "legacy root", merged: true, reads: []string{boot, live}},
		{name: "a person's todo on a closed child whose work never merged", under: "running", reads: []string{live, boot}},
		{name: "a person's todo on a closed root whose work never merged", reads: []string{live, boot}},
		{name: "the controller's todo on a closed root whose work never merged", controller: true, reads: []string{live, boot}},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			const key, mergeSHA = "LEGION-7350", "5be2a7d4c1f0e9b8a7d6c5b4a3f2e1d0c9b8a7f6"
			closedAt := time.Now().Add(-time.Hour).UTC().Truncate(time.Microsecond)
			closed := record.Issue{Key: key, Tree: key, Project: lateFailProject, Title: key, Rank: "B", HandedOver: true,
				Repo: "acme/widgets", DefaultBranch: "main", GitHubRepo: "acme/widgets", Phase: phase.Done, Generation: 3,
				Status: record.DoneStatus, DispatchStatus: record.DoneStatus, LastDispatchSeq: 15}
			merge := record.Merge{Number: 43, Head: "head-43", SHA: mergeSHA, Base: "main", Repo: "acme/widgets", MergedAt: closedAt.Add(-time.Hour)}
			close := lateFailVerifiedClose(key, "", closedAt)
			close.Seq, close.Payload["parent"] = 15, nil
			if tc.merged {
				closed.ClosedOnChecksAt = &closedAt
			} else {
				close.Actor = dispatch.Actor{Kind: "user", ID: "alice"}
				close.Payload["close"] = map[string]string{"disposition": "manual"}
			}
			todo := lateFailEvent{ID: 41, IssueKey: key, Seq: 16, Type: "issue.updated", Notify: true, CreatedAt: closedAt.Add(time.Minute),
				Actor: dispatch.Actor{Kind: "user", ID: "alice"},
				Payload: map[string]any{"key": key, "status": "todo", "title": key, "rank": "B", "labels": []string{"legion"}, "parent": nil,
					"resolved_repo": "acme/widgets", "changed": []string{"status", "closed_at"}, "closed_at": nil, "last_seq": 16}}
			requester := record.RequesterPerson
			if tc.controller {
				todo.Actor = dispatch.Actor{Kind: "session", ID: "0196f1d2-3c4b-7a8e-9f00-000000007350"}
				todo.Payload["status_role"] = "controller"
				requester = claim.RoleController
			}
			parentKey := "LEGION-7340"
			parent := record.Issue{Key: parentKey, Tree: parentKey, Project: lateFailProject, Title: parentKey, Rank: "A", HandedOver: true,
				Repo: "acme/widgets", DefaultBranch: "main", GitHubRepo: "acme/widgets", Phase: phase.Implementing, Generation: 3,
				Status: "in_progress", DispatchStatus: "in_progress", LastDispatchSeq: 10}
			if tc.under == "backlog" {
				parent.Phase, parent.Status, parent.DispatchStatus = phase.Admitted, "backlog", "backlog"
			}
			snapshot := dispatch.WorkflowSnapshot{Issue: key, Project: lateFailProject, Revision: todo.Seq, Status: "todo", Open: true, Labeled: true}
			issues := []record.Issue{closed}
			if tc.under != "" {
				closed.Tree, closed.Parent = parentKey, &parentKey
				close.Payload["parent"], todo.Payload["parent"] = parentKey, parentKey
				snapshot.Parent = &dispatch.WorkflowTaskReference{Issue: parentKey, TaskKey: "task-" + key}
				issues = []record.Issue{parent, closed}
				if tc.under == "legacy root" {
					closed.Tree, closed.Parent, closed.HandedOverFrom = key, nil, parentKey
					close.Payload["parent"], todo.Payload["parent"] = nil, nil
					snapshot.Parent = nil
					issues[1] = closed
				}
			}
			r := newLateFailRig(t, issues, []dispatch.WorkflowSnapshot{snapshot,
				{Issue: parentKey, Project: lateFailProject, Revision: parent.LastDispatchSeq, Status: parent.Status, Open: true, Labeled: true}},
				[]lateFailEvent{close, todo})
			if tc.under == "running" {
				if err := store.Transact(pg.InClass(t.Context(), pg.ClassFacts), r.pool, func(ctx context.Context, tx pgx.Tx) error {
					if err := r.records.PutSlot(ctx, tx, record.Slot{Issue: parentKey, Index: 0, AdmittedAt: closedAt}); err != nil {
						return err
					}
					return openTreeTx(ctx, tx, lateFailProject, parentKey)
				}); err != nil {
					t.Fatalf("give %s its slot and open its tree: %v", parentKey, err)
				}
			}
			approved := 2
			putOutboxGate(t, r.pool, r.records, record.DesignGate{Issue: key, Step: record.DesignStepSpec, ArtifactID: "spec-" + key,
				LatestVersion: approved, ApprovedVersion: &approved, ApprovedMark: record.EventMark{Seq: 9, At: closedAt.Add(-2 * time.Hour)}, EverOpened: true})
			if tc.merged {
				if err := store.Transact(t.Context(), r.pool, func(ctx context.Context, tx pgx.Tx) error {
					_, err := r.records.PutMergeSnapshot(ctx, tx, key, merge)
					return err
				}); err != nil {
					t.Fatalf("record the merge of %s: %v", key, err)
				}
			}
			var pendingID int64
			if tc.pending {
				if err := store.Transact(t.Context(), r.pool, func(ctx context.Context, tx pgx.Tx) error {
					var err error
					pendingID, err = r.records.PutDefect(ctx, tx, record.Defect{
						Issue: key, Generation: closed.Generation, Kind: record.DefectKindRequest,
						Role: record.RequesterPerson, Person: "alice", ReportedAt: closedAt,
						Text: "person alice set " + key + " to todo (issue.updated, Dispatch sequence 16)",
					})
					return err
				}); err != nil {
					t.Fatalf("record a pending request: %v", err)
				}
				held, _ := r.requestsAndGate(key)
				if len(held) != 1 || held[0].ID != pendingID || held[0].CarriedBy != 0 {
					t.Fatalf("before admission: requests = %+v, want pending request %d", held, pendingID)
				}
			}
			if tc.historical != nil {
				check := record.ProductionCheck{
					Issue: key, Project: closed.Project, Tree: closed.Tree, Repo: merge.Repo, Number: merge.Number, MergeSHA: merge.SHA,
					OpenedAt: merge.MergedAt, BoundAt: closedAt.Add(time.Hour), Generation: closed.Generation,
					Role: claim.RoleTester, Looks: 1, LookOpen: *tc.historical == "", Outcome: *tc.historical,
				}
				check.OpenedGeneration = closed.Generation
				if check.Outcome == record.CheckDefect {
					check.FailedLooks = 1
				}
				if !check.LookOpen {
					check.ClosedAt = &closedAt
				}
				if err := store.Transact(t.Context(), r.pool, func(ctx context.Context, tx pgx.Tx) error {
					return r.records.PutProductionCheck(ctx, tx, check)
				}); err != nil {
					t.Fatal(err)
				}
			}
			checksBefore := r.productionChecks(key)
			wantChecks := 0
			if tc.historical != nil {
				wantChecks = 1
			}
			if len(checksBefore) != wantChecks {
				t.Fatalf("before the request: got %d production checks, want %d", len(checksBefore), wantChecks)
			}
			if tc.historical != nil {
				check := checksBefore[0]
				open := *tc.historical == ""
				if check.Outcome != *tc.historical || check.Open() != open || check.LookOpen != open ||
					check.Generation != closed.Generation || check.Repo != merge.Repo || check.Number != merge.Number || check.MergeSHA != merge.SHA {
					t.Fatalf("invalid historical fixture for outcome %q, open %t: %+v", *tc.historical, open, check)
				}
			}
			lastRow := r.lastRow()
			admission := admit.New(r.records, r.engine, 0, lateFailProject, quietLogger())
			r.queue.lifecycleHandlers = admit.Handlers(r.records, lateFailProject, r.engine, admission)
			if got := r.issue(key); (got.Merge.Number == 43 && got.Merge.SHA == mergeSHA) != tc.merged || (got.ClosedOnChecksAt != nil) != tc.merged {
				t.Fatalf("premise: %s stands with merge %+v, closed on its checks at %v; want its work merged and closed on its checks %t",
					key, got.Merge, got.ClosedOnChecksAt, tc.merged)
			}

			firstRead := time.Now().Truncate(time.Microsecond)
			var original record.Defect
			for n, read := range tc.reads {
				hint := intake.IssueHint{Issue: key, Revision: todo.Seq, Reload: true}
				if read == live {
					hint = intake.IssueHint{Issue: key, Revision: todo.Seq, Event: todo.ID, Kind: todo.Type, Lifecycle: true}
				}
				if err := r.queue.reconcile(t.Context(), hint); err != nil {
					t.Fatalf("the issue worker could not take %s of the todo on %s: %v", read, key, err)
				}
				if !tc.replay {
					continue
				}
				got := r.issue(key)
				requests, _ := r.requestsAndGate(key)
				if got.NextChanges != 1 || got.Generation != 4 || len(requests) != 1 {
					t.Fatalf("after read %d (%s), %s has generation %d, %d changes and %d requests; want one change and one request at generation 4",
						n+1, read, key, got.Generation, got.NextChanges, len(requests))
				}
				if n == 0 {
					original = requests[0]
				} else if requests[0].ID != original.ID {
					t.Fatalf("read %d (%s) replaced request %d with %d", n+1, read, original.ID, requests[0].ID)
				}
			}
			if tc.replay {
				// Retry the same transition after the delivery guard, as a caller recovering an already applied request might.
				if err := store.Transact(pg.InClass(t.Context(), pg.ClassFacts), r.pool, func(ctx context.Context, tx pgx.Tx) error {
					_, err := r.engine.StartRequestedChange(ctx, tx, key, workflow.Request{
						Requester: original.Role, Text: original.Text, Person: original.Person,
					}, workflow.ChangePlace{})
					return err
				}); err != nil {
					t.Fatalf("reapply the recorded request: %v", err)
				}
				got := r.issue(key)
				requests, _ := r.requestsAndGate(key)
				if got.NextChanges != 1 || got.Generation != 4 || len(requests) != 1 || requests[0].ID != original.ID {
					t.Fatalf("after retrying request %d, %s has generation %d, %d changes and requests %+v; want the same change and request",
						original.ID, key, got.Generation, got.NextChanges, requests)
				}
			}

			got := r.issue(key)
			requests, gate := r.requestsAndGate(key)
			t.Logf("%s after %v: phase %s, status %s, tree %s, generation %d, re-admitted at %d, next change %d of %d following #%d, requests %+v, approved version %v",
				key, tc.reads, got.Phase, got.Status, got.Tree, got.Generation, got.ReadmittedGeneration, got.NextChange, got.NextChanges,
				got.NextChangeFollows, requests, gate.ApprovedVersion)
			wantTree, wantParent, gotParent := key, "", ""
			if tc.under != "" && tc.under != "legacy root" {
				wantTree, wantParent = parentKey, parentKey
			}
			if got.Parent != nil {
				gotParent = *got.Parent
			}
			if got.Generation != 4 || got.Tree != wantTree || gotParent != wantParent {
				t.Fatalf("%s after the todo = generation %d in tree %s under %q; want generation 4 in tree %s under %q",
					key, got.Generation, got.Tree, gotParent, wantTree, wantParent)
			}
			if !tc.merged {
				if got.NextChange != 0 || got.NextChanges != 0 || got.ReadmittedGeneration != 4 {
					t.Fatalf("%s, whose work never merged, after the todo = next change %d of %d, re-admitted at %d; want today's path: "+
						"re-admitted at generation 4 with no next change", key, got.NextChange, got.NextChanges, got.ReadmittedGeneration)
				}
				return
			}
			if got.NextChange != 4 || got.NextChanges != 1 {
				t.Fatalf("%s after %v = next change %d of %d; want one next change, at generation 4", key, tc.reads, got.NextChange, got.NextChanges)
			}
			checksAfter := r.productionChecks(key)
			if len(checksAfter) != len(checksBefore) {
				t.Fatalf("after the request: got %d production checks, want %d historical checks", len(checksAfter), len(checksBefore))
			}
			if len(checksBefore) == 1 && checksBefore[0].Open() {
				check := &checksAfter[0]
				if check.Open() || check.Outcome != record.CheckNotRun || check.LookOpen || check.ClosedAt.Before(firstRead) {
					t.Fatalf("the request did not retire the historical open check as not run: %+v", *check)
				}
				checksBefore[0].ClosedAt, checksBefore[0].Outcome, checksBefore[0].LookOpen = check.ClosedAt, record.CheckNotRun, false
			}
			if !reflect.DeepEqual(checksAfter, checksBefore) {
				t.Fatalf("the request changed the historical production checks: got %+v, want %+v", checksAfter, checksBefore)
			}
			if tc.historical != nil {
				check := checksBefore[0]
				applyFact(t, r.pool, "legacy-check", check.ID(), intake.CheckWakeDue{
					Issue: key, Look: check.Looks, OpenedAt: check.OpenedAt, WakeAt: firstRead, Reason: "The previous daemon queued a production check.",
				}, r.engine)
				if afterWake := r.productionChecks(key); !reflect.DeepEqual(afterWake, checksAfter) {
					t.Fatalf("the earlier daemon's wake changed historical production checks: got %+v, want %+v", afterWake, checksAfter)
				}
			}
			var starts, testers int
			if err := r.pool.QueryRow(t.Context(), `select
				(select count(*) from outbox where id > $2 and issue = $1 and kind = 'supervise' and payload->>'op' = 'start'
					and (payload->>'role' = 'tester' or payload ? 'checkLook')),
				(select count(*) from claims where issue = $1 and role = 'tester')`, key, lastRow).Scan(&starts, &testers); err != nil {
				t.Fatalf("read the historical tester's starts and claims: %v", err)
			}
			if starts != 0 || testers != 0 {
				t.Fatalf("the next change or legacy wake queued %d production starts and left %d tester claims, want neither", starts, testers)
			}
			if got.NextChangeFollows != 43 || got.NextChangeFollowsRepo != "acme/widgets" || got.Merge.Number != 43 || got.Merge.SHA != mergeSHA {
				t.Fatalf("%s's next change follows #%d of %q with merge %+v; want it to follow #43 of acme/widgets, whose merge %s it keeps",
					key, got.NextChangeFollows, got.NextChangeFollowsRepo, got.Merge, mergeSHA)
			}
			if gate.ArtifactID != "spec-"+key || gate.ApprovedVersion == nil || *gate.ApprovedVersion != approved {
				t.Fatalf("%s after its next change started has document %s approved at %v, want spec-%s at version %d",
					key, gate.ArtifactID, gate.ApprovedVersion, key, approved)
			}
			if got.LingerUntil != nil || got.TreeGeneration != 0 && got.TreeGeneration != closed.Generation {
				t.Fatalf("%s's continuation added a linger or changed its tree generation: %+v", key, got)
			}
			if tc.under == "legacy root" && got.HandedOverFrom != parentKey {
				t.Fatalf("%s lost its handover from %s: %+v", key, parentKey, got)
			}
			if tc.under != "" {
				if held := r.issue(parentKey); held.Generation != parent.Generation || held.Phase != parent.Phase || held.Status != parent.Status ||
					held.Tree != parentKey || held.Parent != nil || held.NextChanges != 0 {
					t.Fatalf("%s's parent after the request = generation %d, %s/%s in tree %s, next changes %d; want it as it was: generation %d, %s/%s in its own tree",
						key, held.Generation, held.Phase, held.Status, held.Tree, held.NextChanges, parent.Generation, parent.Phase, parent.Status)
				}
			}
			if len(requests) != 1 || requests[0].Role != requester || requests[0].CarriedBy != 4 {
				t.Fatalf("%s's next change carries the requests %+v; want one request of the %s, carried by generation 4", key, requests, requester)
			}
			if tc.pending && requests[0].ID != pendingID {
				t.Fatalf("admission replaced pending request %d with %+v", pendingID, requests)
			}
		})
	}
}

func (r *lateFailRig) productionChecks(key string) []record.ProductionCheck {
	r.t.Helper()
	var checks []record.ProductionCheck
	if err := store.Transact(r.t.Context(), r.pool, func(ctx context.Context, tx pgx.Tx) error {
		var err error
		checks, err = r.records.ProductionChecksOfIssue(ctx, tx, key)
		return err
	}); err != nil {
		r.t.Fatal(err)
	}
	return checks
}

func (r *lateFailRig) issue(key string) record.Issue {
	r.t.Helper()
	var issue *record.Issue
	if err := store.Transact(context.Background(), r.pool, func(ctx context.Context, tx pgx.Tx) error {
		var err error
		issue, err = r.records.Issue(ctx, tx, key)
		return err
	}); err != nil || issue == nil {
		r.t.Fatalf("read %s: %+v, %v", key, issue, err)
	}
	return *issue
}

func (r *lateFailRig) requestsAndGate(key string) ([]record.Defect, record.DesignGate) {
	r.t.Helper()
	var requests []record.Defect
	var gates map[record.DesignStep]record.DesignGate
	if err := store.Transact(context.Background(), r.pool, func(ctx context.Context, tx pgx.Tx) error {
		defects, err := r.records.Defects(ctx, tx, key)
		for _, defect := range defects {
			if defect.Kind == record.DefectKindRequest {
				requests = append(requests, defect)
			}
		}
		if err == nil {
			gates, err = r.records.GatesOf(ctx, tx, key)
		}
		return err
	}); err != nil {
		r.t.Fatalf("read the requests and gates of %s: %v", key, err)
	}
	return requests, gates[record.DesignStepSpec]
}
