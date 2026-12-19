package admit

import (
	"context"
	"fmt"
	"testing"
	"time"

	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgxpool"

	"github.com/sjawhar/legion/daemon/internal/claim"
	"github.com/sjawhar/legion/daemon/internal/intake"
	"github.com/sjawhar/legion/daemon/internal/phase"
	"github.com/sjawhar/legion/daemon/internal/record"
)

// The tree of the tree-clear case: tcRoot runs with tcMember mid-merge. tcMember's own pull request
// is acme/widgets#42 at tcHead. tcWaiting is a root of its own that waits in the line.
const (
	tcRoot    = "LEGION-660"
	tcMember  = "LEGION-661"
	tcWaiting = "LEGION-750"
	tcPull    = 42
	tcHead    = "head-42"
)

// ProgressProof's kernel probe treeClear_reaches (infra-6532-progress-c, scratch/CloseG2/Probe1.lean)
// as an engine test, through admission's real re-admission. A member stands at its merge: its merger
// called handoff_complete at the head of its own pull request #42, as its role does before it merges
// (prompts/roles/merger.md, step 2), so its merger's row is completed. Then GitHub's close of #42
// arrives in the run. It is the last open pull request of the member's set, so the daemon reads the
// member's branches, finds none open, and tells the architect `pr-closed-unmerged` (workflow's
// lastClosed). The record holds #42 closed.
//
//   - Control: the root is not reset. The closed row stands, the architect is told, and the member
//     stays at its merge.
//   - The reset: a person moves the root to backlog, so its tree lingers (workflow's beginLinger
//     queues the suspend of the member's claims, which the outbox runs), and back to todo inside the
//     linger. Admission re-admits the root (admit's readmit), whose ClearTreeGeneration deletes every
//     row of the tree that is not open (record's clearGeneration, clearPullRequests(notOpen(where))),
//     #42 among them.
//
// After the reset the member must have a next move: a merger start queued, a notice, or the root's
// mark that its members are still owed their return (record.Issue.MembersOwed). A member standing
// at its merge with #42 gone and none of them stalls. Where the root waits in the line for a slot
// another issue took at the park, the mark is the move, and the root's promotion must then start
// the member's merger.
func TestAMemberAtItsMergeWhoseOwnPullRequestClosedHasANextMoveAfterItsRootsReset(t *testing.T) {
	t.Parallel()
	for _, tc := range []struct {
		name  string
		reset bool
		// waits has tcWaiting take the cap's one slot at the park, so the re-admitted root waits
		// in the line until tcWaiting is done.
		waits bool
	}{
		{name: "control: the root is not reset"},
		{name: "the root set back to todo inside its linger", reset: true},
		{name: "the root set back to todo inside its linger waits for a slot", reset: true, waits: true},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			pool := migratedPool(t)
			admission := newAdmission(t, 1, nil)
			if tc.waits {
				seedWaiting(t, pool, tcWaiting, "A")
			}
			treeClearMemberClosed(t, pool, admission)
			if !tc.reset {
				_, held := treeClearPullState(t, pool)
				told := treeClearNotices(t, pool, 0)
				member := issue(t, pool, tcMember)
				t.Logf("control: #%d held %t; member in %s; notices %v; merger row completed %t",
					tcPull, held, member.Phase, told, treeClearMergerCompleted(t, pool))
				if !held || !treeClearTold(told, "pr-closed-unmerged") || member.Phase != phase.Merging {
					t.Fatalf("control: #%d held %t, notices %v, member in %s; want the closed row held, the architect told and the member at its merge",
						tcPull, held, told, member.Phase)
				}
				return
			}

			applyFact(t, pool, admission, "root-backlog", intake.DispatchIssue{Key: tcRoot, ResolvedRepo: "acme/widgets", Seq: 2,
				Type: "issue.updated", Status: "backlog", Title: "root", Rank: "B", HandedOver: handed})
			if root := issue(t, pool, tcRoot); !root.Lingers() || root.Status != "backlog" {
				t.Fatalf("premise: the parked %s = %+v, want it lingering in backlog", tcRoot, root)
			}
			// The outbox runs the suspend the linger queued for the member's merger.
			if _, err := pool.Exec(context.Background(), `update claims set state = 'suspended', suspended_by = 'daemon' where token = $1`,
				string(roleToken(t, tcMember, claim.RoleMerger))); err != nil {
				t.Fatalf("suspend the merger's claim of %s as the outbox does: %v", tcMember, err)
			}
			top := treeClearOutboxTop(t, pool)
			mergerStartsBefore := treeClearMergerStarts(t, pool, 0)
			applyFact(t, pool, admission, "root-todo", intake.DispatchIssue{Key: tcRoot, ResolvedRepo: "acme/widgets", Seq: 3,
				Type: "issue.updated", Status: "todo", Title: "root", Rank: "B", HandedOver: handed})

			root := issue(t, pool, tcRoot)
			if root.Generation != 2 {
				t.Fatalf("premise: the re-admitted %s = %+v, want generation 2: the todo did not re-admit the root", tcRoot, root)
			}
			state, held := treeClearPullState(t, pool)
			member := issue(t, pool, tcMember)
			starts := treeClearMergerStarts(t, pool, top)
			told := treeClearNotices(t, pool, top)
			completed := treeClearMergerCompleted(t, pool)
			t.Logf("after the reset: root generation %d in %s, slot %t, members owed %t; #%d held %t (%s); member %s in %s at generation %d, status %s; "+
				"merger row completed %t; merger starts before the todo %d, queued by it %+v; notices queued by it %v",
				root.Generation, root.Phase, holdsSlot(t, pool, tcRoot), root.MembersOwed, tcPull, held, state, member.Key, member.Phase,
				member.Generation, member.Status, completed, len(mergerStartsBefore), starts, told)
			if member.Phase == phase.Merging && !held && len(starts) == 0 && len(told) == 0 && !root.MembersOwed {
				t.Fatalf("%s stands at its merge with #%d gone, its merger's row completed %t and nothing owed: no merger start, no notice, no members' return",
					tcMember, tcPull, completed)
			}
			if !tc.waits {
				return
			}
			if holdsSlot(t, pool, tcRoot) || !root.MembersOwed || len(starts) != 0 {
				t.Fatalf("premise: the re-admitted %s holds a slot %t, owes its members %t, with merger starts %+v; want it waiting in the line, owing them, none started",
					tcRoot, holdsSlot(t, pool, tcRoot), root.MembersOwed, starts)
			}
			applyFact(t, pool, admission, "waiting-done", intake.DispatchIssue{Key: tcWaiting, ResolvedRepo: "acme/widgets", Seq: 2,
				Type: "issue.updated", Status: "done", Title: tcWaiting, Rank: "A"})
			root = issue(t, pool, tcRoot)
			starts = treeClearMergerStarts(t, pool, top)
			t.Logf("after %s's done: root slot %t, members owed %t; merger starts queued since the todo %+v",
				tcWaiting, holdsSlot(t, pool, tcRoot), root.MembersOwed, starts)
			if !holdsSlot(t, pool, tcRoot) || root.MembersOwed || len(starts) == 0 {
				t.Fatalf("after %s's done the root holds a slot %t and owes its members %t, with merger starts %+v; want it promoted and %s's merger started",
					tcWaiting, holdsSlot(t, pool, tcRoot), root.MembersOwed, starts, tcMember)
			}
		})
	}
}

// treeClearMemberClosed records the running tree and applies the close of the member's own pull
// request. tcRoot holds the cap's one slot at admitted with its design gate opened (as
// readmitted_members_test.go's runningTree records its root). tcMember stands in merging at
// generation 1, its run started two hours before the close. Its merger's claim is at work, and its
// merger's row is completed at tcHead, as its handoff_complete before the merge leaves it. #42 is
// open at tcHead. Then GitHub closes #42 an hour before fixedNow, after the run's start, and the
// daemon's read of the member's branches finds none open.
func treeClearMemberClosed(t *testing.T, pool *pgxpool.Pool, admission *Admission) {
	t.Helper()
	seedSlottedInPhase(t, pool, testProject, tcRoot, "B", phase.Admitted, func(root *record.Issue) {
		root.Title, root.DispatchStatus, root.LastDispatchSeq = "root", "in_progress", 1
	})
	approved := 3
	seedGate(t, pool, record.DesignGate{Issue: tcRoot, ArtifactID: "artifact-660", LatestVersion: 3, ApprovedVersion: &approved, EverOpened: true})
	parent := tcRoot
	putIssue(t, pool, record.Issue{Key: tcMember, Repo: "acme/widgets", DefaultBranch: "main", GitHubRepo: "acme/widgets", Project: testProject,
		Title: tcMember, Tree: tcRoot, Parent: &parent, Phase: phase.Merging, Generation: 1, Status: "in_progress", DispatchStatus: "in_progress",
		Rank: "B1", LastDispatchSeq: 1})
	putClaimRow(t, pool, tcRoot, tcMember, "", claim.RoleMerger, 1, "working")
	inTx(t, pool, func(tx pgx.Tx) {
		ctx, records := context.Background(), record.NewStore()
		if err := records.MarkRunStarted(ctx, tx, tcMember, 1, tcRoot, fixedNow.Add(-2*time.Hour), false); err != nil {
			t.Fatalf("start the run of %s: %v", tcMember, err)
		}
		if err := records.PutPullRequest(ctx, tx, record.PullRequest{Issue: tcMember, Repo: "acme/widgets", Number: tcPull,
			Branch: "legion/" + tcMember, Base: "main", HeadSHA: tcHead, Generation: 1, State: record.PullRequestOpen, Failing: []string{}}); err != nil {
			t.Fatalf("seed #%d of %s: %v", tcPull, tcMember, err)
		}
		if err := records.PutPhase(ctx, tx, record.PhaseRow{Issue: tcMember, Role: claim.RoleMerger, Claim: roleToken(t, tcMember, claim.RoleMerger),
			HandoffCommit: tcHead, HandoffRecord: "merger-661", HandoffVersion: 1,
			Summary: fmt.Sprintf("Merging acme/widgets#%d at %s.", tcPull, tcHead), CompletedAt: fixedNow.Add(-90 * time.Minute)}); err != nil {
			t.Fatalf("seed the merger's handoff_complete of %s: %v", tcMember, err)
		}
	})
	if !treeClearMergerCompleted(t, pool) {
		t.Fatalf("premise: the merger's row of %s is not completed", tcMember)
	}
	made := fixedNow.Add(-time.Hour)
	if _, err := applyRankedFact(t, context.Background(), pool, "github", "closed-42", intake.PullRequestClosed{Repo: "acme/widgets", Number: tcPull,
		HeadSHA: tcHead, UpdatedAt: made, ClosedAt: made}, admission.engine, admission); err != nil {
		t.Fatalf("apply the close of #%d: %v", tcPull, err)
	}
	var id int64
	var payload []byte
	if err := pool.QueryRow(context.Background(), `select id, payload from outbox where issue = $1 and kind = $2 order by id`,
		tcMember, string(record.OutboxKindPullRequestBranchRead)).Scan(&id, &payload); err != nil {
		t.Fatalf("premise: the close of #%d queued no read of %s's branches: %v", tcPull, tcMember, err)
	}
	decoded, err := record.DecodeOutboxPayload(record.OutboxRow{ID: id, Kind: record.OutboxKindPullRequestBranchRead, Issue: tcMember, Payload: payload})
	if err != nil {
		t.Fatalf("decode the branch read row %d of %s: %v", id, tcMember, err)
	}
	read := decoded.(record.PullRequestBranchRead)
	if _, err := pool.Exec(context.Background(), "delete from outbox where id = $1", id); err != nil {
		t.Fatalf("end the branch read row %d of %s: %v", id, tcMember, err)
	}
	if _, err := applyRankedFact(t, context.Background(), pool, "outbox", fmt.Sprintf("branch-read:%s:%d", tcMember, id),
		intake.PullRequestBranchReadDone{Issue: tcMember, Generation: read.Generation, Repo: read.Repo, Number: read.Number},
		admission.engine, admission); err != nil {
		t.Fatalf("apply the read of %s's branches: %v", tcMember, err)
	}
}

// treeClearPullState is the state the record holds of #42, and whether it holds a row of it.
func treeClearPullState(t *testing.T, pool *pgxpool.Pool) (string, bool) {
	t.Helper()
	var state string
	err := pool.QueryRow(context.Background(), `select state from pull_requests where repo = 'acme/widgets' and number = $1`, tcPull).Scan(&state)
	if err == pgx.ErrNoRows {
		return "", false
	}
	if err != nil {
		t.Fatalf("read #%d: %v", tcPull, err)
	}
	return state, true
}

// treeClearMergerCompleted says whether the merger's phases row of tcMember is completed.
func treeClearMergerCompleted(t *testing.T, pool *pgxpool.Pool) bool {
	t.Helper()
	var completed bool
	if err := pool.QueryRow(context.Background(), `select coalesce(bool_or(completed_at is not null), false) from phases
		where issue = $1 and role = $2`, tcMember, string(claim.RoleMerger)).Scan(&completed); err != nil {
		t.Fatalf("read the merger's row of %s: %v", tcMember, err)
	}
	return completed
}

// treeClearOutboxTop is the id of the outbox's newest row, 0 for none.
func treeClearOutboxTop(t *testing.T, pool *pgxpool.Pool) int64 {
	t.Helper()
	var top int64
	if err := pool.QueryRow(context.Background(), "select coalesce(max(id), 0) from outbox").Scan(&top); err != nil {
		t.Fatalf("read the newest outbox row: %v", err)
	}
	return top
}

// treeClearStart is a merger start of tcMember: its generation, phase and task, and whether it is a
// resume task and names a re-admission.
type treeClearStart struct {
	generation uint64
	phase      phase.Phase
	resume     bool
	readmitted bool
	task       string
}

// treeClearMergerStarts is each supervise start of tcMember's merger queued after the outbox row of
// id since that carries work (no news-only start), oldest first.
func treeClearMergerStarts(t *testing.T, pool *pgxpool.Pool, since int64) []treeClearStart {
	t.Helper()
	rows, err := pool.Query(context.Background(), `select id, payload from outbox where issue = $1 and kind = 'supervise' and id > $2
		and payload->>'op' = 'start' and payload->>'role' = $3 order by id`, tcMember, since, string(claim.RoleMerger))
	if err != nil {
		t.Fatalf("read the merger starts of %s: %v", tcMember, err)
	}
	defer rows.Close()
	var starts []treeClearStart
	for rows.Next() {
		var id int64
		var payload []byte
		if err := rows.Scan(&id, &payload); err != nil {
			t.Fatalf("scan a merger start of %s: %v", tcMember, err)
		}
		decoded, err := record.DecodeOutboxPayload(record.OutboxRow{ID: id, Kind: record.OutboxKindSupervise, Issue: tcMember, Payload: payload})
		if err != nil {
			t.Fatalf("decode the merger start %d of %s: %v", id, tcMember, err)
		}
		start := decoded.(record.SuperviseRequest)
		if start.News {
			continue
		}
		starts = append(starts, treeClearStart{generation: start.Generation, phase: start.Phase, resume: start.ResumeTask,
			readmitted: start.Readmission != nil, task: start.Task})
	}
	if err := rows.Err(); err != nil {
		t.Fatalf("read the merger starts of %s: %v", tcMember, err)
	}
	return starts
}

// treeClearNotices is the kind of each notice of tcMember queued after the outbox row of id since,
// oldest first.
func treeClearNotices(t *testing.T, pool *pgxpool.Pool, since int64) []string {
	t.Helper()
	rows, err := pool.Query(context.Background(), `select payload->>'kind' from outbox where issue = $1 and kind = $2 and id > $3 order by id`,
		tcMember, string(record.OutboxKindNotice), since)
	if err != nil {
		t.Fatalf("read the notices of %s: %v", tcMember, err)
	}
	kinds, err := pgx.CollectRows(rows, pgx.RowTo[string])
	if err != nil {
		t.Fatalf("read the notices of %s: %v", tcMember, err)
	}
	return kinds
}

// treeClearTold says whether kinds holds kind.
func treeClearTold(kinds []string, kind string) bool {
	for _, k := range kinds {
		if k == kind {
			return true
		}
	}
	return false
}
