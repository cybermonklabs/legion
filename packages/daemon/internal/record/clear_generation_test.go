package record

import (
	"context"
	"encoding/json"
	"maps"
	"reflect"
	"slices"
	"testing"
	"time"

	"github.com/jackc/pgx/v5"

	"github.com/sjawhar/legion/daemon/internal/claim"
	"github.com/sjawhar/legion/daemon/internal/phase"
)

func TestAClearHandedNoForgetForTheKeptDecisionsIsRefusedAndClearsNothing(t *testing.T) {
	t.Parallel()
	ctx := context.Background()
	records := NewStore()
	const task = "Continue the change. Issue: LEGION-288. Phase: implementing."
	for _, tc := range []struct {
		name  string
		clear func(tx pgx.Tx, issue Issue) ([]string, error)
	}{
		{name: "the clear of one issue", clear: func(tx pgx.Tx, issue Issue) ([]string, error) {
			return records.ClearGeneration(ctx, tx, issue, nil)
		}},
		{name: "the clear of a tree", clear: func(tx pgx.Tx, issue Issue) ([]string, error) {
			return records.ClearTreeGeneration(ctx, tx, issue.Tree, issue.Generation, nil)
		}},
	} {
		t.Run(tc.name, func(t *testing.T) {
			st := migratedStore(t)
			issue := issueFixture("LEGION-288")
			approved := 2
			inTx(t, st, func(tx pgx.Tx) {
				seedAt(t, tx, issue, issue.Phase)
				must(t, records.PutPhase(ctx, tx, PhaseRow{Issue: issue.Key, Role: claim.RoleImplementer, Claim: "implementer",
					HandoffCommit: "head", Pass: 2}))
				seedEntry(t, tx, issue.Key, claim.RoleImplementer, RunEntry{Entry: 3, Task: task}, time.Time{})
				must(t, records.PutGate(ctx, tx, DesignGate{Issue: issue.Key, ArtifactID: "artifact-288", LatestVersion: 2, ApprovedVersion: &approved}))
			})
			inTx(t, st, func(tx pgx.Tx) {
				emptied, err := tc.clear(tx, issue)
				if err == nil {
					t.Fatalf("%s handed no forget for the kept decisions answered nil, want it refused: the clear deletes the gates "+
						"the forget's rule reads, so a clear that skips it leaves a superseded decision to read as the person's word", tc.name)
				}
				if len(emptied) != 0 {
					t.Fatalf("%s was refused and answers %v emptied, want none: its caller would publish an empty set of gates the issue still holds",
						tc.name, emptied)
				}
			})
			inTx(t, st, func(tx pgx.Tx) {
				rows, err := records.Phases(ctx, tx, issue.Key)
				must(t, err)
				if len(rows) != 1 || rows[0].HandoffCommit != "head" || rows[0].Pass != 2 {
					t.Fatalf("phases after %s was refused = %#v, want the implementer's row as it was put: handoff head, two passes",
						tc.name, rows)
				}
				runs, err := records.EntryRuns(ctx, tx, []string{issue.Key})
				must(t, err)
				if run, ran := RoleEntryRun(runs, issue.Key, claim.RoleImplementer); !ran || run.Entry.Entry != 3 || run.Entry.Task != task {
					t.Fatalf("the implementer's entry after %s was refused = %+v, want entry 3 carrying its task %q as it was raised",
						tc.name, run.Entry, task)
				}
				gates, err := records.GatesOf(ctx, tx, issue.Key)
				must(t, err)
				if len(gates) != 1 {
					t.Fatalf("gates after %s was refused = %#v, want the one gate put", tc.name, gates)
				}
			})
		})
	}
}

func TestAClearHandsItsForgetTheChangesRequestsOfTheIssuesItClears(t *testing.T) {
	t.Parallel()
	ctx := context.Background()
	records := NewStore()
	at := time.Date(2026, 11, 2, 9, 0, 0, 0, time.UTC)
	const root, child, other = "LEGION-300", "LEGION-301", "LEGION-302"
	parent := root
	issues := []Issue{
		{Key: root, Repo: "acme/widgets", DefaultBranch: "main", GitHubRepo: "acme/widgets", Tree: root, Project: "LEGION",
			Title: "Root", Phase: phase.Implementing, Generation: 2, Status: "in_progress", Rank: "U"},
		{Key: child, Repo: "acme/widgets", DefaultBranch: "main", GitHubRepo: "acme/widgets", Tree: root, Project: "LEGION",
			Title: "Child", Parent: &parent, Phase: phase.Implementing, Generation: 2, Status: "in_progress", Rank: "V"},
		{Key: other, Repo: "acme/widgets", DefaultBranch: "main", GitHubRepo: "acme/widgets", Tree: other, Project: "LEGION",
			Title: "Another tree", Phase: phase.Implementing, Generation: 2, Status: "in_progress", Rank: "W"},
	}
	changes := func(issue Issue) Notice {
		return Notice{Kind: "design-changes-requested", Version: 3, Reason: "name the rollback path",
			Actor: "user:alice", Ref: "dispatch://" + issue.Key + "/spec",
			Review: EventMark{Seq: 11, At: at.Add(time.Hour)}, Artifact: "artifact-" + issue.Key}
	}
	queuedOn := func(keys ...string) map[string]Notice {
		want := map[string]Notice{}
		for _, issue := range issues {
			if slices.Contains(keys, issue.Key) {
				want[string(OutboxKindNotice)+" "+issue.Key] = changes(issue)
			}
		}
		return want
	}
	for _, tc := range []struct {
		name   string
		clear  func(tx pgx.Tx, forget KeptForget) ([]string, error)
		queued map[string]Notice
	}{
		{name: "the clear of the child", clear: func(tx pgx.Tx, forget KeptForget) ([]string, error) {
			return records.ClearGeneration(ctx, tx, issues[1], forget)
		}, queued: queuedOn(child)},
		{name: "the clear of the tree", clear: func(tx pgx.Tx, forget KeptForget) ([]string, error) {
			return records.ClearTreeGeneration(ctx, tx, root, issues[0].Generation, forget)
		}, queued: queuedOn(root, child)},
	} {
		t.Run(tc.name, func(t *testing.T) {
			st := migratedStore(t)
			approved := 2
			inTx(t, st, func(tx pgx.Tx) {
				for _, issue := range issues {
					seedAt(t, tx, issue, issue.Phase)
					must(t, records.PutGate(ctx, tx, DesignGate{Issue: issue.Key, ArtifactID: "artifact-" + issue.Key, LatestVersion: 3,
						ApprovedVersion: &approved}))
					request := changes(issue)
					approval := request
					approval.Kind, approval.Reason = "design-approved", ""
					for _, payload := range []OutboxPayload{request, approval} {
						row, err := NewOutboxRow(issue.Key, payload, at)
						must(t, err)
						must(t, records.Enqueue(ctx, tx, row))
					}
				}
				must(t, records.KeepReadmittedApproval(ctx, tx, root, KeptApproval{Step: DesignStepSpec, Approved: 2, Latest: 3}))
			})
			var runs int
			var tree string
			var requests []QueuedChanges
			var ungated []string
			forget := func(ctx context.Context, tx pgx.Tx, owedTo string, queued []QueuedChanges) error {
				runs++
				tree, requests = owedTo, queued
				var asked []string
				for _, request := range queued {
					asked = append(asked, request.Issue)
				}
				for _, issue := range asked {
					gates, err := records.GatesOf(ctx, tx, issue)
					if err != nil {
						return err
					}
					if len(gates) == 0 {
						ungated = append(ungated, issue)
					}
				}
				return nil
			}
			inTx(t, st, func(tx pgx.Tx) {
				_, err := tc.clear(tx, forget)
				must(t, err)
			})
			if runs != 1 || tree != root {
				t.Fatalf("%s ran its forget %d times, last for tree %q, want once for %s, the tree the cleared issues stand in",
					tc.name, runs, tree, root)
			}
			got := map[string]Notice{}
			for _, request := range requests {
				got[string(request.Kind)+" "+request.Issue] = request.Notice
			}
			if len(requests) != len(tc.queued) || !reflect.DeepEqual(got, tc.queued) {
				t.Fatalf("%s handed its forget the queued requests %#v, want %#v: the changes requests queued on the issues it clears, "+
					"and no other", tc.name, requests, tc.queued)
			}
			if len(ungated) != 0 {
				t.Fatalf("%s ran its forget after the gates of %v went, want it run while they stand: the forget's rule reads them",
					tc.name, ungated)
			}
		})
	}
}

func TestTheClearsSelectOfChangesRequestsNamesTheRowsChangesRequestAccepts(t *testing.T) {
	t.Parallel()
	ctx := context.Background()
	records := NewStore()
	st := migratedStore(t)
	at := time.Date(2026, 11, 21, 9, 0, 0, 0, time.UTC)
	const key = "LEGION-310"
	ref := "dispatch://" + key + "/spec"
	var payloads []OutboxPayload
	for _, kind := range validNoticeKinds {
		notice := Notice{Kind: kind}
		if _, spec := SpecDecision(kind); spec {
			notice.Version, notice.Actor, notice.Ref = 3, "user:alice", ref
		}
		if kind == GoalCheckNotice {
			notice.Role = claim.RoleArchitect
			notice.GoalCheck = &NoticeGoalCheck{Opening: key + ":1:1000000"}
		}
		payloads = append(payloads, notice, ControllerNotice{Kind: kind})
	}
	var retiredCopy ControllerNotice
	must(t, json.Unmarshal([]byte(`{"kind":"parked-decision","decision":"design-changes-requested","root":"LEGION-310",
		"ref":"dispatch://LEGION-310/spec","actor":"user:alice","version":3}`), &retiredCopy))
	payloads = append(payloads, retiredCopy, ControllerNotice{Kind: TickNotice}, MessagePost{Body: "a message"})
	accepted := map[int64]OutboxKind{}
	queued := 0
	controllerQueued := false
	var selected []QueuedChanges
	inTx(t, st, func(tx pgx.Tx) {
		for _, payload := range payloads {
			row, err := NewOutboxRow(key, payload, at)
			if err != nil {
				continue
			}
			id, err := records.EnqueueID(ctx, tx, row)
			must(t, err)
			queued++
			controllerQueued = controllerQueued || row.Kind == OutboxKindControllerNotice
			if _, asks := ChangesRequest(payload); asks {
				accepted[id] = row.Kind
			}
		}
		var err error
		selected, err = queuedChanges(ctx, tx, clearedIssue, key)
		must(t, err)
	})
	if !controllerQueued || len(accepted) == 0 || len(accepted) == queued {
		t.Fatalf("of %d queued rows ChangesRequest accepts %v, with a controller notice queued: %t; "+
			"want both accepted and rejected rows and a controller notice", queued, accepted, controllerQueued)
	}
	if slices.Contains(slices.Collect(maps.Values(accepted)), OutboxKindControllerNotice) {
		t.Fatalf("ChangesRequest accepts %v, want no controller notice", accepted)
	}
	named := map[int64]OutboxKind{}
	for _, request := range selected {
		named[request.Row] = request.Kind
	}
	if !maps.Equal(named, accepted) {
		t.Fatalf("the clear's select names the rows %v and ChangesRequest accepts %v of the %d queued, "+
			"want the same rows: one rule says which rows hold a changes request", named, accepted, queued)
	}
}
