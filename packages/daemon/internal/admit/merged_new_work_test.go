package admit

import (
	"context"
	"encoding/json"
	"fmt"
	"reflect"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgxpool"

	"github.com/sjawhar/legion/daemon/internal/claim"
	"github.com/sjawhar/legion/daemon/internal/dispatch"
	"github.com/sjawhar/legion/daemon/internal/intake"
	"github.com/sjawhar/legion/daemon/internal/phase"
	"github.com/sjawhar/legion/daemon/internal/record"
	"github.com/sjawhar/legion/daemon/internal/record/recordtest"
	"github.com/sjawhar/legion/daemon/internal/store"
	"github.com/sjawhar/legion/daemon/internal/testpg"
	"github.com/sjawhar/legion/daemon/internal/treelifecycle"
	"github.com/sjawhar/legion/daemon/internal/treelock"
	"github.com/sjawhar/legion/daemon/internal/workflow"
)

const (
	mnwRoot   = "LEGION-700"
	mnwChild  = "LEGION-701"
	mnwMember = "LEGION-702"
	mnwLeaf   = "LEGION-703"
	mnwMiddle = "LEGION-704"
	// mnwSeq is the Dispatch sequence every seeded record stands at; a request comes after it.
	mnwSeq = 5
)

var mnwMerged = record.Merge{Number: 11, Head: "1111111111111111111111111111111111111111",
	SHA: "2222222222222222222222222222222222222222", Base: "release/v7", Repo: "acme/widgets", MergedAt: fixedNow.Add(-24 * time.Hour)}

var mnwFrom = record.BranchFrom{Base: "release/v7", MergedHead: "1111111111111111111111111111111111111111"}

func mnwIssue(key, tree string, parent *string, at phase.Phase, status string, generation uint64) record.Issue {
	issue := record.Issue{Key: key, Tree: tree, Parent: parent, Repo: "acme/widgets", DefaultBranch: "main", GitHubRepo: "acme/widgets",
		Project: testProject, Title: key, Phase: at, Generation: generation, TreeGeneration: generation, Status: status, DispatchStatus: status,
		Rank: "B", HandedOver: true, LastDispatchSeq: mnwSeq}
	if at == phase.Verifying {
		// These fixtures take the merge when it happens, before any seeded check read.
		entry, err := json.Marshal(record.StoredWait{Entered: mnwMerged.MergedAt, EnteredGeneration: generation})
		if err != nil {
			panic(err)
		}
		issue.CloseWait = entry
	}
	return issue
}

// mnwSnapshot records mnwMerged as key's merge snapshot (ANSWERED).
func mnwSnapshot(t *testing.T, pool *pgxpool.Pool, key string) {
	t.Helper()
	inTx(t, pool, func(tx pgx.Tx) {
		if _, err := record.NewStore().PutMergeSnapshot(context.Background(), tx, key, mnwMerged); err != nil {
			t.Fatalf("record the merge of %s: %v", key, err)
		}
	})
}

// mnwGate records key's spec approved at version 3, its gate opened.
func mnwGate(t *testing.T, pool *pgxpool.Pool, key string) {
	t.Helper()
	seedGate(t, pool, record.DesignGate{Issue: key, ArtifactID: "spec-" + key, LatestVersion: 3, ApprovedVersion: new(3), EverOpened: true})
}

// mnwGates is every gate row key holds, by step.
func mnwGates(t *testing.T, pool *pgxpool.Pool, key string) map[record.DesignStep]record.DesignGate {
	t.Helper()
	var gates map[record.DesignStep]record.DesignGate
	inTx(t, pool, func(tx pgx.Tx) {
		var err error
		if gates, err = record.NewStore().GatesOf(context.Background(), tx, key); err != nil {
			t.Fatalf("read the gates of %s: %v", key, err)
		}
	})
	return gates
}

// mnwGateIdentity compares the approved designs without comparing their bookkeeping.
func mnwGateIdentity(gates map[record.DesignStep]record.DesignGate) map[record.DesignStep]string {
	identity := map[record.DesignStep]string{}
	for step, gate := range gates {
		approved := "none"
		if gate.ApprovedVersion != nil {
			approved = fmt.Sprint(*gate.ApprovedVersion)
		}
		identity[step] = gate.ArtifactID + "@" + approved
	}
	return identity
}

// mnwOutcome is the earlier production check a case's issue holds: none, an open one, or one that
// closed with an outcome.
type mnwOutcome struct {
	name    string
	none    bool
	outcome record.CheckOutcome
}

var mnwOutcomes = []mnwOutcome{{name: "no earlier check", none: true}, {name: "an open earlier check"},
	{name: "an earlier check passed", outcome: record.CheckRecorded}, {name: "an earlier check not run", outcome: record.CheckNotRun},
	{name: "an earlier check that found a defect", outcome: record.CheckDefect}}

// seed records the earlier production check o of key in tree at generation.
func (o mnwOutcome) seed(t *testing.T, pool *pgxpool.Pool, key, tree string, generation uint64) {
	t.Helper()
	if o.none {
		return
	}
	opened := fixedNow.Add(-20 * time.Hour).Truncate(time.Microsecond)
	check := record.ProductionCheck{Issue: key, Project: testProject, Tree: tree, Repo: "acme/widgets", Number: mnwMerged.Number, MergeSHA: mnwMerged.SHA,
		OpenedAt: opened, BoundAt: opened.Add(48 * time.Hour), Role: claim.RoleTester, Looks: 1, Generation: generation}
	if o.outcome != "" {
		closed := opened.Add(time.Hour)
		check.ClosedAt, check.Outcome = &closed, o.outcome
	} else {
		check.LookOpen = true
	}
	inTx(t, pool, func(tx pgx.Tx) {
		if err := record.NewStore().PutProductionCheck(context.Background(), tx, check); err != nil {
			t.Fatalf("record the production check of %s: %v", key, err)
		}
	})
}

func (o mnwOutcome) holds(t *testing.T, pool *pgxpool.Pool, key string, generation uint64, accepted bool) {
	t.Helper()
	var check *record.ProductionCheck
	inTx(t, pool, func(tx pgx.Tx) {
		var err error
		if check, err = record.NewStore().NewestProductionCheck(context.Background(), tx, key); err != nil {
			t.Fatalf("read the production check of %s: %v", key, err)
		}
	})
	switch {
	case o.none && check != nil:
		t.Fatalf("the production check of %s = %+v, want none", key, check)
	case o.none:
	case check == nil:
		t.Fatalf("the production check of %s is gone, want the earlier one", key)
	case check.Generation != generation || check.Number != mnwMerged.Number || check.MergeSHA != mnwMerged.SHA:
		t.Fatalf("the production check of %s = %+v, want the earlier check at generation %d", key, check, generation)
	default:
		want := o.outcome
		if want == "" && accepted {
			want = record.CheckNotRun
		}
		if check.Outcome != want || check.Open() != (want == "") {
			t.Fatalf("the earlier check of %s = %+v, want outcome %q", key, check, want)
		}
	}
}

// mnwRequest is one request row (kind request) as these tests read it.
type mnwRequest struct {
	id        int64
	role      claim.Role
	carriedBy uint64
	// person is the person who asked, merged whether a merge ended the request, and withdrawn the
	// reason a withdrawal ended it with, empty where none did.
	person    string
	merged    bool
	withdrawn string
}

// mnwRequests is every request row of key, oldest first.
func mnwRequests(t *testing.T, pool *pgxpool.Pool, key string) []mnwRequest {
	t.Helper()
	rows, err := pool.Query(context.Background(), `select id, role, coalesce(carried_by, 0), person, merged_at is not null,
		coalesce(withdraw_reason, '') from defects where issue = $1 and kind = 'request' order by id`, key)
	if err != nil {
		t.Fatalf("read the requests of %s: %v", key, err)
	}
	defer rows.Close()
	var got []mnwRequest
	for rows.Next() {
		var row mnwRequest
		var role string
		var carried int64
		if err := rows.Scan(&row.id, &role, &carried, &row.person, &row.merged, &row.withdrawn); err != nil {
			t.Fatalf("scan a request of %s: %v", key, err)
		}
		row.role, row.carriedBy = claim.Role(role), uint64(carried)
		got = append(got, row)
	}
	if err := rows.Err(); err != nil {
		t.Fatalf("read the requests of %s: %v", key, err)
	}
	return got
}

// mnwOneRequest is key's one request row (mnwRequests). It fails the test unless key holds one.
func mnwOneRequest(t *testing.T, pool *pgxpool.Pool, key string) mnwRequest {
	t.Helper()
	requests := mnwRequests(t, pool, key)
	if len(requests) != 1 {
		t.Fatalf("the requests of %s = %+v, want one", key, requests)
	}
	return requests[0]
}

// mnwPending is key's standing merge_read row, and whether one stands; more than one fails.
func mnwPending(t *testing.T, pool *pgxpool.Pool, key string) (record.MergeRead, bool) {
	t.Helper()
	rows, err := pool.Query(context.Background(), `select payload from outbox where issue = $1 and kind = 'merge_read' order by id`, key)
	if err != nil {
		t.Fatalf("read the merge reads of %s: %v", key, err)
	}
	defer rows.Close()
	var reads []record.MergeRead
	for rows.Next() {
		var payload []byte
		if err := rows.Scan(&payload); err != nil {
			t.Fatal(err)
		}
		var read record.MergeRead
		if err := json.Unmarshal(payload, &read); err != nil {
			t.Fatalf("decode a merge read of %s: %v", key, err)
		}
		reads = append(reads, read)
	}
	if err := rows.Err(); err != nil {
		t.Fatal(err)
	}
	switch len(reads) {
	case 0:
		return record.MergeRead{}, false
	case 1:
		return reads[0], true
	}
	t.Fatalf("%s holds %d merge_read rows, want at most one", key, len(reads))
	return record.MergeRead{}, false
}

// mnwCount is the number of outbox rows of kind on key whose payload's kind is notice.
func mnwCount(t *testing.T, pool *pgxpool.Pool, key, kind, notice string) int {
	t.Helper()
	var count int
	if err := pool.QueryRow(context.Background(), `select count(*) from outbox where issue = $1 and kind = $2 and payload->>'kind' = $3`,
		key, kind, notice).Scan(&count); err != nil {
		t.Fatalf("count %s's %s rows of %s: %v", key, kind, notice, err)
	}
	return count
}

// mnwBranches is every issue_branch row of key, oldest first.
func mnwBranches(t *testing.T, pool *pgxpool.Pool, key string) []record.IssueBranch {
	t.Helper()
	rows, err := pool.Query(context.Background(), `select payload from outbox where issue = $1 and kind = 'issue_branch' order by id`, key)
	if err != nil {
		t.Fatalf("read the branch rows of %s: %v", key, err)
	}
	defer rows.Close()
	var got []record.IssueBranch
	for rows.Next() {
		var payload []byte
		if err := rows.Scan(&payload); err != nil {
			t.Fatal(err)
		}
		var branch record.IssueBranch
		if err := json.Unmarshal(payload, &branch); err != nil {
			t.Fatalf("decode a branch row of %s: %v", key, err)
		}
		got = append(got, branch)
	}
	if err := rows.Err(); err != nil {
		t.Fatal(err)
	}
	return got
}

// mnwBranchedFrom fails the test unless each issue_branch row of key at generation starts from
// mnwMerged's origin, and answers those rows: a row of the change's generation with no origin asks
// for the branch from the default branch, whatever row follows it, so the last row alone proves
// nothing.
func mnwBranchedFrom(t *testing.T, pool *pgxpool.Pool, key string, generation uint64) []record.IssueBranch {
	t.Helper()
	rows := mnwBranches(t, pool, key)
	var current []record.IssueBranch
	for _, row := range rows {
		if row.Generation == generation {
			current = append(current, row)
		}
	}
	for i, row := range current {
		if row.From == nil || *row.From != mnwFrom {
			t.Fatalf("%s's branch row %d of %d at generation %d starts from %+v, want %+v", key, i+1, len(current), generation, row.From, mnwFrom)
		}
	}
	return current
}

// mnwState is key's record, with the moment it last moved taken off, and the state of each claim of
// it, as one string: what a request must leave as it stands on another member.
func mnwState(t *testing.T, pool *pgxpool.Pool, key string) string {
	t.Helper()
	got := maybeIssue(t, pool, key)
	if got == nil {
		return key + " unrecorded"
	}
	rows, err := pool.Query(context.Background(), `select token, state from claims where issue = $1 order by token`, key)
	if err != nil {
		t.Fatalf("read the claims of %s: %v", key, err)
	}
	defer rows.Close()
	var claims []string
	for rows.Next() {
		var token, state string
		if err := rows.Scan(&token, &state); err != nil {
			t.Fatal(err)
		}
		claims = append(claims, token+"="+state)
	}
	if err := rows.Err(); err != nil {
		t.Fatal(err)
	}
	parent := deref(got.Parent)
	got.Parent = nil
	got.TreeReopenedEpoch = 0
	return fmt.Sprintf("%+v under %q %v", withoutMovement(*got), parent, claims)
}

func mnwMove(key, parent, status string, seq int64, who string) intake.DispatchIssue {
	fact := intake.DispatchIssue{Key: key, Seq: seq, Type: "issue.updated", Status: status, Title: key, Parent: parent, Rank: "B",
		HandedOver: true, ResolvedRepo: "acme/widgets"}
	if status == "done" {
		fact.Type = "issue.closed"
	}
	switch who {
	case "person":
		fact.PersonActor = "a-person"
	case "controller":
		fact.ActorSession, fact.Requester, fact.StatusRights, fact.StatusChanged = controllerStatusActor.ID, claim.RoleController, parent != "", true
	case "architect":
		fact.ActorSession, fact.StatusRights, fact.StatusChanged = "ses-architect", true, true
	case "session":
		fact.ActorSession = "ses-elsewhere"
	}
	return fact
}

// mnwMoves applies each move in order, each under an event id of its own.
func mnwMoves(t *testing.T, pool *pgxpool.Pool, admission *Admission, moves ...intake.DispatchIssue) {
	t.Helper()
	for _, move := range moves {
		apply(t, pool, admission, fmt.Sprintf("mnw-%s-%d-%s", move.Key, move.Seq, move.Status), move, admission.engine)
	}
}

// mnwListed applies summary as the boot listing does once the consumer has caught up with it, so
// the listing's move is taken and not held behind the stream.
func mnwListed(t *testing.T, pool *pgxpool.Pool, admission *Admission, summary dispatch.IssueSummary) {
	t.Helper()
	reconcileWithPosition(t, pool, admission, []dispatch.IssueSummary{summary}, summary.LastSeq, summary.LastSeq, true)
}

// mnwStarted fails the test unless key's one next change started at generation, waiting at
// admitted or promoted into its first phase, in tree under parent, carrying one request of role, with the branch
// origin of mnwMerged in its record and in each issue_branch row of generation queued so far (a
// change that still waits at admitted may have none yet). It answers the record.
func mnwStarted(t *testing.T, pool *pgxpool.Pool, key string, generation uint64, tree string, parent *string, role claim.Role) record.Issue {
	t.Helper()
	got := issue(t, pool, key)
	if got.Generation != generation || got.NextChange != generation || got.NextChanges != 1 {
		t.Fatalf("%s stands at generation %d in %s with status %s, change %d of %d; want its next change %d, the first",
			key, got.Generation, got.Phase, got.Status, got.NextChange, got.NextChanges, generation)
	}
	// The change waits at admitted, or a free slot has already promoted it into its first phase.
	if got.Phase == phase.Done || got.Phase == phase.Verifying {
		t.Fatalf("%s's next change %d stands in %s, want it at admitted or in its first phase", key, generation, got.Phase)
	}
	if got.Tree != tree || !sameParent(got.Parent, parent) {
		t.Fatalf("%s's next change runs in tree %s under %v, want tree %s under %v", key, got.Tree, deref(got.Parent), tree, deref(parent))
	}
	if from := record.IssueBranchOf(got).From; from == nil || *from != mnwFrom {
		t.Fatalf("%s's branch row would start from %+v, want %+v", key, from, mnwFrom)
	}
	mnwBranchedFrom(t, pool, key, generation)
	requests := mnwRequests(t, pool, key)
	if len(requests) != 1 || requests[0].carriedBy != generation || requests[0].role != role {
		t.Fatalf("the requests of %s = %+v, want one of %s carried by generation %d", key, requests, role, generation)
	}
	if _, standing := mnwPending(t, pool, key); standing {
		t.Fatalf("%s holds a merge read, want none: its record holds its merge", key)
	}
	return got
}

// mnwWaits fails the test unless the request on key waits for its merge read: the record stands at
// generation at done with the status todo and no change, and one merge_read row of that generation
// stands, asked by requester.
func mnwWaits(t *testing.T, pool *pgxpool.Pool, key string, generation uint64, requester claim.Role) record.MergeRead {
	t.Helper()
	got := issue(t, pool, key)
	if got.Generation != generation || got.Phase != phase.Done || got.Status != "todo" || got.NextChange != 0 {
		t.Fatalf("%s stands at generation %d in %s with status %s and change %d, want generation %d at done with todo and no change",
			key, got.Generation, got.Phase, got.Status, got.NextChange, generation)
	}
	read, standing := mnwPending(t, pool, key)
	if !standing || read.Generation != generation || read.Requester != requester {
		t.Fatalf("%s's merge read = %+v (standing %t), want one of generation %d asked by %s", key, read, standing, generation, requester)
	}
	if requests := mnwRequests(t, pool, key); len(requests) != 0 {
		t.Fatalf("the requests of %s = %+v, want none before its merge is read", key, requests)
	}
	return read
}

// mnwRerun fails the test unless key ran again as today, at generation: no next change, no request
// and no merge read.
func mnwRerun(t *testing.T, pool *pgxpool.Pool, key string, generation uint64) record.Issue {
	t.Helper()
	got := issue(t, pool, key)
	if got.Generation != generation || got.NextChange != 0 || got.NextChanges != 0 || got.Phase != phase.Admitted {
		t.Fatalf("%s stands at generation %d in %s with change %d of %d, want today's rerun at generation %d at admitted and no next change",
			key, got.Generation, got.Phase, got.NextChange, got.NextChanges, generation)
	}
	if requests := mnwRequests(t, pool, key); len(requests) != 0 {
		t.Fatalf("the requests of %s = %+v, want none on a rerun", key, requests)
	}
	if _, standing := mnwPending(t, pool, key); standing {
		t.Fatalf("%s holds a merge read, want none on a rerun", key)
	}
	// The ordinary rerun does not reset the branch against a last-reviewed head.
	for _, row := range mnwBranches(t, pool, key) {
		if row.Generation == generation && row.From != nil {
			t.Fatalf("the never-merged rerun has a continuation branch origin: %+v", row.From)
		}
	}
	return got
}

type mnwPlacement struct {
	name            string
	subject         string
	generation      uint64
	seed            func(t *testing.T, pool *pgxpool.Pool, members bool)
	tree            string
	parent          *string
	root            string
	others          []string
	ancestors       []string
	parked, reopens bool
}

func mnwClosedRoot(t *testing.T, pool *pgxpool.Pool, closePending, members bool) {
	t.Helper()
	mnwRootAtDone(t, pool, "done", closePending, members)
}

func mnwRootAtDone(t *testing.T, pool *pgxpool.Pool, status string, closePending, members bool) {
	t.Helper()
	root := mnwIssue(mnwRoot, mnwRoot, nil, phase.Done, status, 1)
	claimState := "retired"
	if closePending {
		claimState = "suspended"
	}
	putIssue(t, pool, root)
	mnwSnapshot(t, pool, mnwRoot)
	mnwGate(t, pool, mnwRoot)
	seedLifecycle(t, pool, mnwRoot)
	if !closePending {
		inTx(t, pool, func(tx pgx.Tx) {
			ctx := testpg.Held(t, context.Background())
			reserved, err := treelifecycle.ReserveCleanup(ctx, tx, "legion", mnwRoot, treelifecycle.AuthorityWorkflow)
			if err != nil {
				t.Fatalf("reserve the cleanup of %s's tree: %v", mnwRoot, err)
			}
			if err := treelifecycle.ConfirmCleanup(ctx, tx, "legion", mnwRoot, reserved.Epoch); err != nil {
				t.Fatalf("confirm the cleanup of %s's tree: %v", mnwRoot, err)
			}
		})
	}
	putClaimRow(t, pool, mnwRoot, mnwRoot, "", claim.RoleArchitect, 1, claimState)
	switch {
	case members && closePending:
		midPhaseChild(t, pool, mnwRoot, mnwMember, phase.Implementing, "in_progress")
	case members:
		putIssue(t, pool, mnwIssue(mnwMember, mnwRoot, new(mnwRoot), phase.Done, "backlog", 1))
		putClaimRow(t, pool, mnwRoot, mnwMember, "", claim.RoleImplementer, 1, "retired")
	}
}

func mnwLifecycle(t *testing.T, pool *pgxpool.Pool) treelifecycle.Lifecycle {
	t.Helper()
	var lifecycle treelifecycle.Lifecycle
	inTx(t, pool, func(tx pgx.Tx) {
		var found bool
		var err error
		lifecycle, found, err = treelifecycle.Read(t.Context(), tx, "legion", mnwRoot)
		if err != nil || !found {
			t.Fatalf("read the tree lifecycle of %s: found %t, %v", mnwRoot, found, err)
		}
	})
	return lifecycle
}

func mnwConfirmCleanup(t *testing.T, pool *pgxpool.Pool, admission *Admission, epoch uint64) {
	t.Helper()
	if err := store.TransactScoped(t.Context(), testpg.ForProject(pool), "confirm the tree cleanup", treelock.Exclusive(), func(ctx context.Context, tx pgx.Tx) error {
		if err := treelifecycle.ConfirmCleanup(ctx, tx, "legion", mnwRoot, epoch); err != nil {
			return err
		}
		return intake.ResumeAfterCleanup(ctx, tx, mnwRoot, admission.engine)
	}); err != nil {
		t.Fatalf("confirm the tree cleanup and resume its requests: %v", err)
	}
}

func mnwPlacements() []mnwPlacement {
	return []mnwPlacement{
		{
			name: "root with resources still held", subject: mnwRoot, generation: 1,
			seed: func(t *testing.T, pool *pgxpool.Pool, members bool) { mnwClosedRoot(t, pool, true, members) },
			tree: mnwRoot, root: mnwRoot, others: []string{mnwMember},
		},
		{
			name: "root after cleanup", subject: mnwRoot, generation: 1,
			seed: func(t *testing.T, pool *pgxpool.Pool, members bool) { mnwClosedRoot(t, pool, false, members) },
			tree: mnwRoot, root: mnwRoot, others: []string{mnwMember},
		},
		{
			name: "child of a running parent", subject: mnwChild, generation: 1,
			seed: func(t *testing.T, pool *pgxpool.Pool, members bool) {
				seedSlottedInPhase(t, pool, testProject, mnwRoot, "A", phase.Implementing, func(root *record.Issue) { root.LastDispatchSeq = mnwSeq })
				mnwGate(t, pool, mnwRoot)
				putIssue(t, pool, mnwIssue(mnwChild, mnwRoot, new(mnwRoot), phase.Done, "done", 1))
				mnwSnapshot(t, pool, mnwChild)
				mnwGate(t, pool, mnwChild)
				if members {
					midPhaseChild(t, pool, mnwRoot, mnwMember, phase.Implementing, "in_progress")
				}
			},
			tree: mnwRoot, parent: new(mnwRoot), root: mnwRoot, others: []string{mnwRoot, mnwMember},
		},
		{
			name: "child of a backlogged parent", subject: mnwChild, generation: 1,
			seed: func(t *testing.T, pool *pgxpool.Pool, members bool) {
				mnwRootAtDone(t, pool, "backlog", false, members)
				child := mnwIssue(mnwChild, mnwRoot, new(mnwRoot), phase.Done, "done", 1)
				child.HandedOver = false
				putIssue(t, pool, child)
				mnwSnapshot(t, pool, mnwChild)
				mnwGate(t, pool, mnwChild)
			},
			tree: mnwRoot, parent: new(mnwRoot), root: mnwRoot, others: []string{mnwRoot, mnwMember}, parked: true,
		},
		{
			name: "legacy child that is a root", subject: mnwChild, generation: 2,
			seed: func(t *testing.T, pool *pgxpool.Pool, members bool) {
				left := mnwIssue(mnwRoot, mnwRoot, nil, phase.Done, "backlog", 1)
				putIssue(t, pool, left)
				mnwGate(t, pool, mnwRoot)
				handed := mnwIssue(mnwChild, mnwChild, new(mnwRoot), phase.Done, "done", 2)
				putIssue(t, pool, handed)
				mnwSnapshot(t, pool, mnwChild)
				mnwGate(t, pool, mnwChild)
				seedLifecycle(t, pool, mnwChild)
				inTx(t, pool, func(tx pgx.Tx) {
					if err := recordtest.SeedHandedOverRoot(t.Context(), tx, record.HandedOverRoot{Issue: mnwChild, Generation: 2, GateCarried: true}); err != nil {
						t.Fatal(err)
					}
				})
				putClaimRow(t, pool, mnwChild, mnwChild, "", claim.RoleArchitect, 2, "suspended")
				if members {
					midPhaseChild(t, pool, mnwChild, mnwLeaf, phase.Implementing, "in_progress")
				}
			},
			tree: mnwChild, parent: new(mnwRoot), root: mnwChild, others: []string{mnwRoot, mnwLeaf},
		},
		{
			name: "child of a closed parent", subject: mnwChild, generation: 1,
			seed: func(t *testing.T, pool *pgxpool.Pool, members bool) {
				mnwClosedRoot(t, pool, false, members)
				putIssue(t, pool, mnwIssue(mnwChild, mnwRoot, new(mnwRoot), phase.Done, "done", 1))
				mnwSnapshot(t, pool, mnwChild)
				mnwGate(t, pool, mnwChild)
			},
			tree: mnwRoot, parent: new(mnwRoot), root: mnwRoot, others: []string{mnwMember},
			ancestors: []string{mnwRoot}, reopens: true,
		},
		{
			name: "child below two closed ancestors", subject: mnwChild, generation: 1,
			seed: func(t *testing.T, pool *pgxpool.Pool, members bool) {
				mnwClosedRoot(t, pool, false, members)
				putIssue(t, pool, mnwIssue(mnwMiddle, mnwRoot, new(mnwRoot), phase.Done, "done", 1))
				mnwGate(t, pool, mnwMiddle)
				mnwSnapshot(t, pool, mnwMiddle)
				putIssue(t, pool, mnwIssue(mnwChild, mnwRoot, new(mnwMiddle), phase.Done, "done", 1))
				mnwGate(t, pool, mnwChild)
				mnwSnapshot(t, pool, mnwChild)
			},
			tree: mnwRoot, parent: new(mnwMiddle), root: mnwRoot, others: []string{mnwMember},
			ancestors: []string{mnwRoot, mnwMiddle}, reopens: true,
		},
	}
}

func mnwEvent(t *testing.T, key, parent, status string, seq int64, labels []string, actor dispatch.Actor, rights bool, role string) []byte {
	t.Helper()
	raw, err := json.Marshal(map[string]any{
		"id": seq, "issue_key": key, "seq": seq, "type": "issue.updated", "notify": false,
		"actor": map[string]string{"kind": actor.Kind, "id": actor.ID},
		"payload": map[string]any{
			"key": key, "title": key, "status": status, "parent": record.ParentOf(parent), "rank": "B",
			"changed": []string{"status"}, "labels": labels, "resolved_repo": "acme/widgets", "claim": nil,
			"status_rights": rights, "status_role": role,
		},
	})
	if err != nil {
		t.Fatal(err)
	}
	return raw
}

func mnwDecode(t *testing.T, key string, raw []byte) intake.DispatchIssue {
	t.Helper()
	fact, unread, err := intake.DecodeDispatchEvent(testProject, key, raw)
	move, ok := fact.(intake.DispatchIssue)
	if err != nil || !ok || len(unread) != 0 {
		t.Fatalf("decode the status event of %s: fact %T, unread %v, err %v", key, fact, unread, err)
	}
	return move
}

func mnwListMove(t *testing.T, pool *pgxpool.Pool, admission *Admission, move intake.DispatchIssue, raw []byte) {
	t.Helper()
	listed := intake.ListedIssue(dispatch.IssueSummary{
		Key: move.Key, Title: move.Title, Parent: record.ParentOf(move.Parent), Status: move.Status,
		Rank: move.Rank, ResolvedRepo: move.ResolvedRepo, HandedOver: move.HandedOver, LastSeq: move.Seq,
	})
	source, err := intake.StatusChangeOf(raw)
	if err != nil || !source.Changed {
		t.Fatalf("the listing has no readable status move at its sequence: %+v, %v", source, err)
	}
	listed.TakeStatusSource(source)
	if err := store.TransactScoped(t.Context(), testpg.ForProject(pool), "reconcile the boot listing", treelock.Exclusive(), func(ctx context.Context, tx pgx.Tx) error {
		ctx, settle := intake.OpenSettlers(ctx, admission)
		if _, err := admission.Reconcile(ctx, tx, []intake.DispatchIssue{listed}, 1, intake.DispatchConsumerPosition{Idle: true}); err != nil {
			return err
		}
		return settle(ctx, tx)
	}); err != nil {
		t.Fatalf("reconcile from boot listing: %v", err)
	}
	drainRank(t, pool, admission)
}

func mnwPendingRoot(t *testing.T, pool *pgxpool.Pool, admission *Admission, place mnwPlacement, req workflow.Request) {
	t.Helper()
	root := issue(t, pool, place.subject)
	inTx(t, pool, func(tx pgx.Tx) {
		root.Status, root.DispatchStatus, root.LastDispatchSeq = "todo", "todo", mnwSeq+1
		if err := admission.engine.WriteIssue(t.Context(), tx, root); err != nil {
			t.Fatal(err)
		}
		queued, err := record.NewStore().QueueMergeRead(t.Context(), tx, record.MergeRead{
			Issue: root.Key, Generation: root.Generation, Requester: req.Requester, Request: req.Text, Person: req.Person,
		}, fixedNow)
		if err != nil || !queued {
			t.Fatalf("seed the root's pending request: queued %t, %v", queued, err)
		}
	})
	mnwWaits(t, pool, place.subject, place.generation, req.Requester)
	applyFact(t, pool, admission, "mnw-admission", intake.MergeRead{Issue: place.subject, Generation: place.generation, Merge: mnwMerged})
}

func mnwTreeKeys(t *testing.T, pool *pgxpool.Pool) string {
	t.Helper()
	var keys string
	if err := pool.QueryRow(t.Context(), `select coalesce(string_agg(tree, ',' order by tree), '') from tree_lifecycles`).Scan(&keys); err != nil {
		t.Fatal(err)
	}
	return keys
}

func mnwWork(t *testing.T, pool *pgxpool.Pool, key string) string {
	t.Helper()
	var work string
	if err := pool.QueryRow(t.Context(), `select jsonb_build_array(
		(select jsonb_agg(to_jsonb(p) order by p.generation, p.task) from plan_tasks p where p.issue = $1),
		(select jsonb_agg(to_jsonb(p) order by p.repo, p.number) from pull_requests p where p.issue = $1),
		(select jsonb_agg(to_jsonb(c) order by c.token) from claims c where c.issue = $1))::text`, key).Scan(&work); err != nil {
		t.Fatalf("read work of %s: %v", key, err)
	}
	return work
}

func mnwRunPlacement(t *testing.T, place mnwPlacement, door, writer string, members bool, outcome mnwOutcome) {
	t.Helper()
	pool := migratedPool(t)
	admission := quiet(t, 4)
	place.seed(t, pool, members)
	seedGate(t, pool, record.DesignGate{Issue: place.subject, ArtifactID: "spec-" + place.subject,
		LatestVersion: 4, ApprovedVersion: new(3), EverOpened: true})
	outcome.seed(t, pool, place.subject, place.tree, place.generation)
	gates := mnwGateIdentity(mnwGates(t, pool, place.subject))
	rootBefore := issue(t, pool, place.root)
	trees := mnwTreeKeys(t, pool)
	others := map[string]string{}
	for _, key := range place.others {
		others[key] = mnwState(t, pool, key)
	}
	membersBefore := map[string]string{}
	if members {
		for _, key := range []string{mnwMember, mnwLeaf} {
			if maybeIssue(t, pool, key) != nil {
				inTx(t, pool, func(tx pgx.Tx) {
					if err := record.NewStore().PutPullRequest(t.Context(), tx, record.PullRequest{
						Issue: key, Repo: "acme/widgets", Number: 12, Branch: "legion/" + key,
						Base: "main", HeadSHA: "3333333333333333333333333333333333333333", State: record.PullRequestOpen, Failing: []string{},
					}); err != nil {
						t.Fatal(err)
					}
				})
				membersBefore[key] = mnwWork(t, pool, key)
			}
		}
		if len(membersBefore) != 1 {
			t.Fatalf("the fixture holds %d unrelated working members, want one", len(membersBefore))
		}
	}
	authorized := writer != "architect"
	ancestors := map[string]record.Issue{}
	completed := map[string]string{}
	ancestorStarts := map[string]int{}
	for _, key := range place.ancestors {
		ancestor := issue(t, pool, key)
		if ancestor.Status != "done" || ancestor.Phase != phase.Done {
			t.Fatalf("ancestor %s starts at %s/%s, want done/done", key, ancestor.Status, ancestor.Phase)
		}
		seedOwnersPlan(t, pool, key, place.root, ancestor.Generation, record.PlanTask{State: record.TaskDone, Place: record.TaskPlace{Kind: record.PlaceMerge}})
		ancestors[key], completed[key] = ancestor, mnwWork(t, pool, key)
		ancestorStarts[key] = mnwSuperviseStarts(t, pool, key)
		if authorized {
			raw := mnwEvent(t, key, deref(ancestor.Parent), "in_progress", mnwSeq+1, []string{dispatch.LegionLabel},
				dispatch.Actor{Kind: "system", ID: "parent-status-rule"}, false, "")
			mnwMoves(t, pool, admission, mnwDecode(t, key, raw))
		}
	}
	var epoch uint64
	if place.parked || place.reopens {
		epoch = mnwLifecycle(t, pool).Epoch
	}
	var actor dispatch.Actor
	var statusRole string
	var labels []string
	if place.subject == place.tree {
		labels = []string{dispatch.LegionLabel}
	}
	wantRole, wantPerson := record.RequesterPerson, "a-person"
	switch writer {
	case "person":
		actor = dispatch.Actor{Kind: "user", ID: "a-person"}
	case "controller":
		actor = controllerStatusActor
		statusRole = "controller"
		wantRole, wantPerson = claim.RoleController, ""
	case "architect":
		actor = dispatch.Actor{Kind: "session", ID: "ses-architect"}
	}
	raw := mnwEvent(t, place.subject, deref(place.parent), "todo", mnwSeq+1, labels, actor, authorized && place.parent != nil, statusRole)
	move := mnwDecode(t, place.subject, raw)
	switch door {
	case "live":
		mnwMoves(t, pool, admission, move)
	case "boot listing":
		mnwListMove(t, pool, admission, move, raw)
	case "admission of pending request":
		mnwPendingRoot(t, pool, admission, place, workflow.Request{Requester: wantRole, Person: wantPerson, Text: "Inspect the newly reported fault."})
	}

	if authorized {
		started := mnwStarted(t, pool, place.subject, place.generation+1, place.tree, place.parent, wantRole)
		request := mnwOneRequest(t, pool, place.subject)
		if request.person != wantPerson || request.withdrawn != "" || request.merged {
			t.Fatalf("%s's new request = %+v, want an open request of %q", place.subject, request, wantPerson)
		}
		if started.NextChangeRequestID != request.id {
			t.Fatalf("%s's change names initiating request %d, want %d", place.subject, started.NextChangeRequestID, request.id)
		}
		if place.reopens || place.parked {
			if lifecycle := mnwLifecycle(t, pool); !lifecycle.OpenUnderWorkflow() || lifecycle.Epoch != epoch+1 {
				t.Fatalf("reopened lifecycle = %+v, want open at epoch %d", lifecycle, epoch+1)
			}
		}
	} else {
		got := issue(t, pool, place.subject)
		if got.Generation != place.generation || got.NextChange != 0 || got.NextChanges != 0 ||
			got.Status != "done" || got.Phase != phase.Done || got.Tree != place.tree || !sameParent(got.Parent, place.parent) {
			t.Fatalf("unauthorized architect's todo changed %s: %+v", place.subject, got)
		}
		if requests := mnwRequests(t, pool, place.subject); len(requests) != 0 {
			t.Fatalf("unauthorized architect's todo recorded requests: %+v", requests)
		}
		if _, pending := mnwPending(t, pool, place.subject); pending {
			t.Fatal("unauthorized architect's todo queued a merge read")
		}
		if place.parked || place.reopens {
			if lifecycle := mnwLifecycle(t, pool); lifecycle.OpenUnderWorkflow() || lifecycle.Epoch != epoch {
				t.Fatalf("unauthorized architect's todo reopened the lifecycle: %+v", lifecycle)
			}
		}
	}
	for key, before := range ancestors {
		after := issue(t, pool, key)
		want := "done"
		if authorized {
			want = "in_progress"
		}
		if after.Status != want || after.DispatchStatus != want || after.Phase != phase.Done ||
			after.Generation != before.Generation || after.TreeRun() != before.TreeRun() || !sameParent(after.Parent, before.Parent) {
			t.Fatalf("ancestor %s after child's request = %+v, want %s/done with generation %d and tree run %d",
				key, after, want, before.Generation, before.TreeRun())
		}
		if mnwWork(t, pool, key) != completed[key] || mnwSuperviseStarts(t, pool, key) != ancestorStarts[key] {
			t.Fatalf("child's request changed or started completed work of ancestor %s", key)
		}
	}
	for key, before := range others {
		if after := mnwState(t, pool, key); after != before {
			t.Fatalf("%s after the request = %s, want its work unchanged: %s", key, after, before)
		}
	}
	for key, before := range membersBefore {
		if after := mnwWork(t, pool, key); after != before {
			t.Fatalf("%s's tasks, pull requests or claims changed: before %s, after %s", key, before, after)
		}
	}
	if after := mnwGateIdentity(mnwGates(t, pool, place.subject)); !reflect.DeepEqual(after, gates) {
		t.Fatalf("%s's gate after the request = %v, want the approved design %v", place.subject, after, gates)
	}
	if root := issue(t, pool, place.root); root.TreeRun() != rootBefore.TreeRun() {
		t.Fatalf("the tree run of %s after the request = %d, want %d", place.root, root.TreeRun(), rootBefore.TreeRun())
	}
	if place.parked && (mnwSuperviseStarts(t, pool, place.root) != 0 || issue(t, pool, place.root).Generation != rootBefore.Generation) {
		t.Fatalf("the child's request started work on its backlogged root %s", place.root)
	}
	if after := mnwTreeKeys(t, pool); after != trees {
		t.Fatalf("tree lifecycles after the request = %q, want the same trees %q", after, trees)
	}
	var delayed int
	if err := pool.QueryRow(t.Context(), `select count(*) from outbox
		where (kind = 'linger_close' and next_at > $1) or (kind = 'dispatch_status' and payload->>'kind' = 'hand-over')`,
		fixedNow).Scan(&delayed); err != nil || delayed != 0 {
		t.Fatalf("request queued %d delayed tree closes or hand-overs (read error %v), want none", delayed, err)
	}
	if told := mnwCount(t, pool, place.subject, "notice", "next-change"); (authorized && told != 1) || (!authorized && told != 0) {
		t.Fatalf("next-change notices of %s = %d, accepted request = %t; want exactly one only on acceptance", place.subject, told, authorized)
	}
	outcome.holds(t, pool, place.subject, place.generation, authorized)
}

func mnwSuperviseStarts(t *testing.T, pool *pgxpool.Pool, key string) int {
	t.Helper()
	var starts int
	if err := pool.QueryRow(t.Context(), `select count(*) from outbox where issue = $1 and kind = 'supervise' and payload->>'op' = 'start'`, key).Scan(&starts); err != nil {
		t.Fatal(err)
	}
	return starts
}

func TestMergedNewWorkUsesOneContinuationFromEveryDoor(t *testing.T) {
	t.Parallel()
	for _, place := range mnwPlacements() {
		t.Run(place.name, func(t *testing.T) {
			t.Parallel()
			for _, door := range []struct{ name, writer string }{
				{"live", "person"}, {"boot listing", "person"},
				{"live", "controller"}, {"boot listing", "controller"},
				{"live", "architect"}, {"boot listing", "architect"},
				{"admission of pending request", "person"},
				{"admission of pending request", "controller"},
			} {
				isRoot := place.subject == place.tree
				if (door.writer == "architect" && place.parent == nil) || (door.name == "admission of pending request" && !isRoot) {
					continue
				}
				for _, members := range []bool{false, true} {
					for _, outcome := range mnwOutcomes {
						t.Run(fmt.Sprintf("%s/%s/member work %t/%s", door.name, door.writer, members, outcome.name), func(t *testing.T) {
							mnwRunPlacement(t, place, door.name, door.writer, members, outcome)
						})
					}
				}
			}
		})
	}

	t.Run("a root in verifying", func(t *testing.T) {
		pool := migratedPool(t)
		admission := quiet(t, 4)
		root := mnwIssue(mnwRoot, mnwRoot, nil, phase.Verifying, "testing", 1)
		putIssue(t, pool, root)
		mnwSnapshot(t, pool, mnwRoot)
		mnwGate(t, pool, mnwRoot)
		seedLifecycle(t, pool, mnwRoot)
		mnwMoves(t, pool, admission, mnwMove(mnwRoot, "", "todo", mnwSeq+1, "controller"))
		mnwStarted(t, pool, mnwRoot, 2, mnwRoot, nil, claim.RoleController)
	})

	t.Run("a child in verifying", func(t *testing.T) {
		pool := migratedPool(t)
		admission := quiet(t, 4)
		seedSlottedInPhase(t, pool, testProject, mnwRoot, "A", phase.Implementing, func(root *record.Issue) { root.LastDispatchSeq = mnwSeq })
		putIssue(t, pool, mnwIssue(mnwChild, mnwRoot, new(mnwRoot), phase.Verifying, "testing", 1))
		mnwSnapshot(t, pool, mnwChild)
		mnwGate(t, pool, mnwChild)
		mnwMoves(t, pool, admission, mnwMove(mnwChild, mnwRoot, "todo", mnwSeq+1, "controller"))
		mnwStarted(t, pool, mnwChild, 2, mnwRoot, new(mnwRoot), claim.RoleController)
	})

	// Parking does not discard the child's merge. The todo can therefore start new
	// work in place rather than rerun unmerged work.
	t.Run("the controller's Dispatch todo for a parked merged child", func(t *testing.T) {
		pool := migratedPool(t)
		admission := quiet(t, 4)
		seedSlottedInPhase(t, pool, testProject, mnwRoot, "A", phase.Implementing, func(root *record.Issue) { root.LastDispatchSeq = mnwSeq })
		putIssue(t, pool, mnwIssue(mnwChild, mnwRoot, new(mnwRoot), phase.Done, "backlog", 1))
		mnwSnapshot(t, pool, mnwChild)
		mnwGate(t, pool, mnwChild)
		midPhaseChild(t, pool, mnwRoot, mnwMember, phase.Implementing, "in_progress")
		gates := mnwGateIdentity(mnwGates(t, pool, mnwChild))
		treeRun := issue(t, pool, mnwRoot).TreeRun()
		others := map[string]string{mnwRoot: mnwState(t, pool, mnwRoot), mnwMember: mnwState(t, pool, mnwMember)}

		fact := mnwMove(mnwChild, mnwRoot, "todo", mnwSeq+1, "")
		fact.ActorSession, fact.Requester = controllerStatusActor.ID, claim.RoleController
		fact.StatusChanged, fact.StatusRights = true, true
		mnwMoves(t, pool, admission, fact)

		mnwStarted(t, pool, mnwChild, 2, mnwRoot, new(mnwRoot), claim.RoleController)
		if after := mnwGateIdentity(mnwGates(t, pool, mnwChild)); !reflect.DeepEqual(after, gates) {
			t.Fatalf("%s's gate after the todo = %v, want the approved design %v", mnwChild, after, gates)
		}
		if root := issue(t, pool, mnwRoot); root.TreeRun() != treeRun {
			t.Fatalf("the tree run of %s after the todo = %d, want %d", mnwRoot, root.TreeRun(), treeRun)
		}
		for key, before := range others {
			if after := mnwState(t, pool, key); after != before {
				t.Fatalf("%s after the todo = %s, want it as it stood: %s", key, after, before)
			}
		}
		if told := mnwCount(t, pool, mnwChild, "notice", "next-change"); told != 1 {
			t.Fatalf("next-change notices of %s = %d, want one", mnwChild, told)
		}
	})

	// A person's approval of a parked root's spec: a closed root whose work merged, parked in
	// backlog, so its tree is not live, with its spec revised past the version a person approved.
	// The person's approval of the newer version is their handover of the root
	// (workflow's personHandover), which queues the root's todo. That write's echo, the daemon's own
	// todo naming no actor, reaches admission's door, which starts the root's next change carrying a
	// person's request that names no person, with the design the approval left.
	t.Run("a person's approval of a parked root's spec", func(t *testing.T) {
		pool := migratedPool(t)
		admission := quiet(t, 4)
		root := mnwIssue(mnwRoot, mnwRoot, nil, phase.Done, "backlog", 1)
		putIssue(t, pool, root)
		mnwSnapshot(t, pool, mnwRoot)
		seedGate(t, pool, record.DesignGate{Issue: mnwRoot, ArtifactID: "spec-" + mnwRoot, LatestVersion: 4, ApprovedVersion: new(3), EverOpened: true})
		seedLifecycle(t, pool, mnwRoot)
		treeRun := issue(t, pool, mnwRoot).TreeRun()

		view := &dispatch.Issue{Key: mnwRoot, Project: testProject, Title: mnwRoot, Status: "backlog", Labels: []string{dispatch.LegionLabel},
			HandedOver: true, PrimaryArtifactID: "spec-" + mnwRoot}
		applyFact(t, pool, admission, "mnw-approval", intake.DispatchArtifact{Key: mnwRoot, ArtifactID: "spec-" + mnwRoot,
			Kind: intake.DispatchArtifactApproved, Version: 4, Mark: record.EventMark{Seq: mnwSeq + 1, At: fixedNow}, Actor: alice, Issue: view})
		want := []record.StatusWrite{record.PersonHandoverStatusWrite("todo", "backlog")}
		if writes := statusWritesOf(t, pool, mnwRoot); !reflect.DeepEqual(writes, want) {
			t.Fatalf("the status writes of %s after the approval = %#v, want the person's handover %#v", mnwRoot, writes, want)
		}
		gates := mnwGateIdentity(mnwGates(t, pool, mnwRoot))

		echo := mnwMove(mnwRoot, "", "todo", mnwSeq+2, "")
		echo.DaemonActor = true
		mnwMoves(t, pool, admission, echo)

		got := mnwStarted(t, pool, mnwRoot, 2, mnwRoot, nil, record.RequesterPerson)
		if asked := mnwOneRequest(t, pool, mnwRoot); asked.person != "" {
			t.Fatalf("the request of %s names the person %q, want none: the handover's echo names no actor", mnwRoot, asked.person)
		}
		if after := mnwGateIdentity(mnwGates(t, pool, mnwRoot)); !reflect.DeepEqual(after, gates) {
			t.Fatalf("%s's gate after the echo = %v, want the design the approval left %v", mnwRoot, after, gates)
		}
		if got.TreeRun() != treeRun {
			t.Fatalf("the tree run of %s after the echo = %d, want its own run %d as it stood", mnwRoot, got.TreeRun(), treeRun)
		}
		if told := mnwCount(t, pool, mnwRoot, "notice", "next-change"); told != 1 {
			t.Fatalf("next-change notices of %s = %d, want one", mnwRoot, told)
		}
	})

	t.Run("live then boot replay", func(t *testing.T) {
		pool := migratedPool(t)
		admission := quiet(t, 4)
		mnwClosedRoot(t, pool, true, false)
		raw := mnwEvent(t, mnwRoot, "", "todo", mnwSeq+1, []string{dispatch.LegionLabel},
			dispatch.Actor{Kind: "user", ID: "a-person"}, false, "")
		move := mnwDecode(t, mnwRoot, raw)
		apply(t, pool, admission, "mnw-live", move, admission.engine)
		mnwStarted(t, pool, mnwRoot, 2, mnwRoot, nil, record.RequesterPerson)
		first := mnwOneRequest(t, pool, mnwRoot)

		restarted := quiet(t, 4)
		apply(t, pool, restarted, "mnw-live", move, restarted.engine)
		apply(t, pool, restarted, "mnw-live-redelivered-under-another-id", move, restarted.engine)
		mnwListMove(t, pool, restarted, move, raw)
		if got := issue(t, pool, mnwRoot); got.Generation != 2 {
			t.Fatalf("boot re-read raised the root's generation to %d, want 2", got.Generation)
		}
		mnwStarted(t, pool, mnwRoot, 2, mnwRoot, nil, record.RequesterPerson)
		if got := mnwOneRequest(t, pool, mnwRoot); got != first {
			t.Fatalf("boot re-read replaced request %+v with %+v", first, got)
		}
	})

	t.Run("child rerun then Dispatch echo", func(t *testing.T) {
		pool := migratedPool(t)
		admission := quiet(t, 4)
		mnwPlacements()[2].seed(t, pool, true)
		written := dispatch.Issue{Key: mnwChild, Parent: new(mnwRoot), Title: mnwChild, Status: "todo",
			Rank: "B", LastSeq: mnwSeq + 1, ResolvedRepo: "acme/widgets"}
		reply := intake.ObservedIssue(written)
		reopened := intake.OwnStatusWrite(written, claim.RoleController)
		reply.Delivered = &reopened
		if result, err := applyRankedFact(t, t.Context(), pool, "api", "mnw-child-rerun-reply", reply, admission.engine, admission); err != nil || result.Refusal != nil {
			t.Fatalf("the child rerun's accepted reply did not apply: %+v, %v", result.Refusal, err)
		}
		mnwStarted(t, pool, mnwChild, 2, mnwRoot, new(mnwRoot), claim.RoleController)
		first := mnwOneRequest(t, pool, mnwChild)
		tick(t, pool, admission, "mnw-child-rerun-promote")
		mnwAssertBranchStart(t, pool, mnwChild, 2)

		raw := mnwEvent(t, mnwChild, mnwRoot, "todo", written.LastSeq, nil,
			dispatch.Actor{Kind: "session", ID: dispatch.DaemonSession(mnwChild)}, true, "")
		echo := mnwDecode(t, mnwChild, raw)
		restarted := quiet(t, 4)
		apply(t, pool, restarted, "mnw-child-rerun-echo", echo, restarted.engine)
		if got := issue(t, pool, mnwChild); got.Generation != 2 {
			t.Fatalf("the rerun's Dispatch echo raised the child's generation to %d, want 2", got.Generation)
		}
		mnwStarted(t, pool, mnwChild, 2, mnwRoot, new(mnwRoot), claim.RoleController)
		if got := mnwOneRequest(t, pool, mnwChild); got != first {
			t.Fatalf("the rerun's Dispatch echo replaced request %+v with %+v", first, got)
		}
	})

	t.Run("a person moves a never-merged root through backlog, then todo", func(t *testing.T) {
		pool := migratedPool(t)
		admission := quiet(t, 4)
		putIssue(t, pool, mnwIssue(mnwRoot, mnwRoot, nil, phase.Done, "done", 1))
		mnwGate(t, pool, mnwRoot)
		seedLifecycle(t, pool, mnwRoot)
		mnwMoves(t, pool, admission, mnwMove(mnwRoot, "", "backlog", mnwSeq+1, "person"), mnwMove(mnwRoot, "", "todo", mnwSeq+2, "person"))
		got := mnwRerun(t, pool, mnwRoot, 2)
		if got.TreeRun() != 2 {
			t.Fatalf("the tree run of the rerun = %d, want 2: a whole-tree rerun raises it", got.TreeRun())
		}
		if gates := mnwGates(t, pool, mnwRoot); len(gates) != 0 {
			t.Fatalf("the gate after the rerun = %+v, want it cleared with the tree's generation", gates)
		}
	})

	t.Run("a person moves a never-merged child through backlog, then todo", func(t *testing.T) {
		pool := migratedPool(t)
		admission := quiet(t, 4)
		seedSlottedInPhase(t, pool, testProject, mnwRoot, "A", phase.Implementing, func(root *record.Issue) { root.LastDispatchSeq = mnwSeq })
		putIssue(t, pool, mnwIssue(mnwChild, mnwRoot, new(mnwRoot), phase.Done, "done", 1))
		mnwGate(t, pool, mnwChild)
		mnwMoves(t, pool, admission, mnwMove(mnwChild, mnwRoot, "backlog", mnwSeq+1, "person"), mnwMove(mnwChild, mnwRoot, "todo", mnwSeq+2, "person"))
		got := mnwRerun(t, pool, mnwChild, 2)
		if got.Tree != mnwRoot || !sameParent(got.Parent, new(mnwRoot)) || issue(t, pool, mnwRoot).TreeRun() != 1 {
			t.Fatalf("the child's rerun changed its tree, parent, or the tree run: %+v", got)
		}
		if gates := mnwGates(t, pool, mnwChild); len(gates) != 0 {
			t.Fatalf("the child's gate after the rerun = %+v, want it cleared with its generation", gates)
		}
	})
}

func mnwAssertBranchStart(t *testing.T, pool *pgxpool.Pool, key string, generation uint64) {
	t.Helper()
	if len(mnwBranchedFrom(t, pool, key, generation)) == 0 {
		t.Fatalf("%s's next change queued no branch setup for generation %d", key, generation)
	}
	want := record.StartAt{Bookmark: "legion/" + key, Base: mnwFrom.Base, MergedHead: mnwFrom.MergedHead}
	for _, effect := range effects(t, pool) {
		start, ok := effect.payload.(record.SuperviseRequest)
		if !ok || effect.issue != key || start.Op != "start" || start.Role == claim.RoleArchitect || start.Generation != generation || start.Task == "" {
			continue
		}
		if start.StartAt == nil || *start.StartAt != want {
			t.Fatalf("%s's worker start names branch origin %+v, want %+v", key, start.StartAt, want)
		}
		return
	}
	t.Fatalf("%s's change queued no task-carrying phase worker start for generation %d", key, generation)
}

// mnwClosedChild records a closed child of a running tree at generation 1 with its approved gate
// and no merge snapshot. With partial set it keeps a retained pull request row that never merged
// (PARTIAL); without it the record holds no row that bears on its merge (NONE).
func mnwClosedChild(t *testing.T, pool *pgxpool.Pool, partial bool) {
	t.Helper()
	seedSlottedInPhase(t, pool, testProject, mnwRoot, "A", phase.Implementing, func(root *record.Issue) { root.LastDispatchSeq = mnwSeq })
	putIssue(t, pool, mnwIssue(mnwChild, mnwRoot, new(mnwRoot), phase.Done, "done", 1))
	mnwGate(t, pool, mnwChild)
	if partial {
		inTx(t, pool, func(tx pgx.Tx) {
			if err := record.NewStore().PutPullRequest(context.Background(), tx, record.PullRequest{Issue: mnwChild, Repo: "acme/widgets", Number: 12,
				Branch: claim.IssueBranch(mnwChild), Base: "main", HeadSHA: "head-12", State: record.PullRequestClosed, Failing: []string{}}); err != nil {
				t.Fatalf("record the closed pull request of %s: %v", mnwChild, err)
			}
		})
	}
}

// mnwClass is key's merge history class as the record derives it.
func mnwClass(t *testing.T, pool *pgxpool.Pool, key string) record.MergeHistoryClass {
	t.Helper()
	var class record.MergeHistoryClass
	inTx(t, pool, func(tx pgx.Tx) {
		row, err := record.NewStore().MergeHistoryOf(context.Background(), tx, key)
		if err != nil {
			t.Fatalf("read the merge history of %s: %v", key, err)
		}
		class = row.Class
	})
	return class
}

// mnwUnread is the merge read's report that its search of key's merge ended with no answering
// candidate (intake.MergeUnread), as the outbox's executor posts it, under an event id of its own
// for each attempt, so a second report is a second fact and not a redelivery of the first.
func mnwUnread(t *testing.T, pool *pgxpool.Pool, admission *Admission, key string, generation uint64, attempt int) {
	t.Helper()
	applyFact(t, pool, admission, fmt.Sprintf("mnw-unread-%s-%d", key, attempt), intake.MergeUnread{Issue: key, Generation: generation, Cause: "no candidate answered"})
}

// A closed root and a closed child at generation 1, on the repository Dispatch resolves them to,
// with no rename configured and no row that bears on their merge: their class is NONE. A todo on
// each queues the merge read and starts nothing: no generation rises, nothing of the tree clears,
// and the gate stands. A read that ends with no answering candidate tells the controller
// (merge-unread), once. A closed root whose design gate never opened waits the same way with a slot
// free: the waiting line offers no root a slot while its request waits for its merge read, so no
// promotion opens its tree at done.
func TestAnIssueWithNoEvidenceWaitsUnread(t *testing.T) {
	t.Parallel()
	t.Run("a root", func(t *testing.T) {
		pool := migratedPool(t)
		admission := quiet(t, 4)
		putIssue(t, pool, mnwIssue(mnwRoot, mnwRoot, nil, phase.Done, "done", 1))
		mnwGate(t, pool, mnwRoot)
		seedLifecycle(t, pool, mnwRoot)
		midPhaseChild(t, pool, mnwRoot, mnwMember, phase.Implementing, "in_progress")
		if class := mnwClass(t, pool, mnwRoot); class != record.MergeHistoryNone {
			t.Fatalf("the class of %s = %s, want NONE", mnwRoot, class)
		}
		gates, member := mnwGates(t, pool, mnwRoot), mnwState(t, pool, mnwMember)
		mnwMoves(t, pool, admission, mnwMove(mnwRoot, "", "todo", mnwSeq+1, "controller"))
		mnwWaits(t, pool, mnwRoot, 1, claim.RoleController)
		if after := mnwGates(t, pool, mnwRoot); !reflect.DeepEqual(after, gates) {
			t.Fatalf("the gate of %s while it waits = %+v, want %+v", mnwRoot, after, gates)
		}
		if after := mnwState(t, pool, mnwMember); after != member {
			t.Fatalf("%s while its root waits = %s, want %s", mnwMember, after, member)
		}
		mnwUnread(t, pool, admission, mnwRoot, 1, 1)
		if told := mnwCount(t, pool, mnwRoot, "controller_notice", "merge-unread"); told != 1 {
			t.Fatalf("merge-unread notices of %s = %d, want one", mnwRoot, told)
		}
	})

	t.Run("a root whose gate never opened, with a slot free", func(t *testing.T) {
		pool := migratedPool(t)
		admission := quiet(t, 4)
		putIssue(t, pool, mnwIssue(mnwRoot, mnwRoot, nil, phase.Done, "done", 1))
		mnwMoves(t, pool, admission, mnwMove(mnwRoot, "", "todo", mnwSeq+1, "person"))
		mnwWaits(t, pool, mnwRoot, 1, record.RequesterPerson)
		assertSlots(t, pool, nil)
		if starts := architectStarts(t, pool, mnwRoot); starts != 0 {
			t.Fatalf("architect starts of %s = %d, want none: nothing promotes a root whose request waits for its merge read", mnwRoot, starts)
		}
	})

	t.Run("a child", func(t *testing.T) {
		pool := migratedPool(t)
		admission := quiet(t, 4)
		mnwClosedChild(t, pool, false)
		if class := mnwClass(t, pool, mnwChild); class != record.MergeHistoryNone {
			t.Fatalf("the class of %s = %s, want NONE", mnwChild, class)
		}
		gates := mnwGates(t, pool, mnwChild)
		mnwMoves(t, pool, admission, mnwMove(mnwChild, mnwRoot, "todo", mnwSeq+1, "controller"))
		mnwWaits(t, pool, mnwChild, 1, claim.RoleController)
		if after := mnwGates(t, pool, mnwChild); !reflect.DeepEqual(after, gates) {
			t.Fatalf("the gate of %s while it waits = %+v, want %+v", mnwChild, after, gates)
		}
		if told := mnwCount(t, pool, mnwChild, "notice", "child-status"); told != 0 {
			t.Fatalf("child-status notices of %s = %d, want none: nothing re-entered it", mnwChild, told)
		}
		mnwUnread(t, pool, admission, mnwChild, 1, 1)
		mnwUnread(t, pool, admission, mnwChild, 1, 2)
		if told := mnwCount(t, pool, mnwChild, "controller_notice", "merge-unread"); told != 1 {
			t.Fatalf("merge-unread notices of %s = %d, want one", mnwChild, told)
		}
	})
}

// A managing architect cannot park a child, so its row is the controller's backlog and then the
// architect's todo, whose request waits as the architect's.
func TestOnlyAPersonCanConfirmNeverMergedWork(t *testing.T) {
	t.Parallel()
	for _, partial := range []bool{false, true} {
		class := map[bool]record.MergeHistoryClass{false: record.MergeHistoryNone, true: record.MergeHistoryPartial}[partial]
		for _, who := range []string{"person", "controller", "architect", "boot listing", "unknown"} {
			t.Run(fmt.Sprintf("%s, %s", class, who), func(t *testing.T) {
				pool := migratedPool(t)
				admission := quiet(t, 4)
				mnwClosedChild(t, pool, partial)
				if got := mnwClass(t, pool, mnwChild); got != class {
					t.Fatalf("the class of %s = %s, want %s", mnwChild, got, class)
				}
				switch who {
				case "boot listing":
					mnwListed(t, pool, admission, dispatch.IssueSummary{Key: mnwChild, Title: mnwChild, Status: "backlog", Parent: new(mnwRoot),
						Rank: "B", HandedOver: true, LastSeq: mnwSeq + 1, ResolvedRepo: "acme/widgets"})
					if got := issue(t, pool, mnwChild); got.Status != "done" {
						t.Fatalf("%s's record status after the listing's backlog = %s, want done: no person confirmed anything", mnwChild, got.Status)
					}
					mnwListed(t, pool, admission, dispatch.IssueSummary{Key: mnwChild, Title: mnwChild, Status: "todo", Parent: new(mnwRoot),
						Rank: "B", HandedOver: true, LastSeq: mnwSeq + 2, ResolvedRepo: "acme/widgets"})
				default:
					parker := who
					if who == "architect" {
						parker = "controller"
					}
					mnwMoves(t, pool, admission, mnwMove(mnwChild, mnwRoot, "backlog", mnwSeq+1, parker))
					if got := mnwClass(t, pool, mnwChild); got != class {
						t.Fatalf("the class of %s after the backlog = %s, want %s: a confirmation is no evidence", mnwChild, got, class)
					}
					mnwMoves(t, pool, admission, mnwMove(mnwChild, mnwRoot, "todo", mnwSeq+2, who))
				}
				switch who {
				case "person":
					mnwRerun(t, pool, mnwChild, 2)
				default:
					requester := map[string]claim.Role{"controller": claim.RoleController, "architect": claim.RoleArchitect}[who]
					if requester == "" {
						requester = record.RequesterPerson
					}
					mnwWaits(t, pool, mnwChild, 1, requester)
				}
			})
		}
	}

	t.Run("a rank and a label edit at backlog confirm nothing", func(t *testing.T) {
		pool := migratedPool(t)
		admission := quiet(t, 4)
		mnwClosedChild(t, pool, false)
		backlog := mnwMove(mnwChild, mnwRoot, "backlog", mnwSeq+1, "controller")
		rank := mnwMove(mnwChild, mnwRoot, "backlog", mnwSeq+2, "person")
		rank.Rank = "C"
		label := mnwMove(mnwChild, mnwRoot, "backlog", mnwSeq+3, "person")
		label.Rank, label.Labels = "C", []string{"legion", "ops"}
		mnwMoves(t, pool, admission, backlog, rank, label, mnwMove(mnwChild, mnwRoot, "todo", mnwSeq+4, "controller"))
		mnwWaits(t, pool, mnwChild, 1, claim.RoleController)
	})

	// One rerun is held in two places, both kept: the request takes the confirmation
	// (record.Store.ConsumeNeverMergedConfirmation), and every clear of a generation resets it
	// (clearNeverMergedConfirmations). The take is the rule for a request; the reset also covers a
	// clear that no request of the issue made, as a re-admission of its tree. With either gone the
	// other still holds this case, so its control (flag-kept) takes out both.
	t.Run("a confirmation allows one rerun", func(t *testing.T) {
		pool := migratedPool(t)
		admission := quiet(t, 4)
		mnwClosedChild(t, pool, false)
		mnwMoves(t, pool, admission, mnwMove(mnwChild, mnwRoot, "backlog", mnwSeq+1, "person"), mnwMove(mnwChild, mnwRoot, "todo", mnwSeq+2, "person"))
		mnwRerun(t, pool, mnwChild, 2)
		mnwMoves(t, pool, admission, mnwMove(mnwChild, mnwRoot, "done", mnwSeq+3, "person"), mnwMove(mnwChild, mnwRoot, "todo", mnwSeq+4, "controller"))
		mnwWaits(t, pool, mnwChild, 2, claim.RoleController)
	})

	t.Run("a merge before the todo beats a confirmation", func(t *testing.T) {
		pool := migratedPool(t)
		admission := quiet(t, 4)
		mnwClosedChild(t, pool, false)
		mnwMoves(t, pool, admission, mnwMove(mnwChild, mnwRoot, "backlog", mnwSeq+1, "person"))
		mnwSnapshot(t, pool, mnwChild)
		mnwMoves(t, pool, admission, mnwMove(mnwChild, mnwRoot, "todo", mnwSeq+2, "person"))
		mnwStarted(t, pool, mnwChild, 2, mnwRoot, new(mnwRoot), record.RequesterPerson)
		var confirmed bool
		if err := pool.QueryRow(context.Background(), `select never_merged_confirmed from issues where key = $1`, mnwChild).Scan(&confirmed); err != nil {
			t.Fatal(err)
		}
		if confirmed {
			t.Fatalf("%s's confirmation stands after its merge started a next change, want it cleared", mnwChild)
		}
	})

	// A merge that is a merged pull request row: nothing writes a snapshot before the todo, so
	// nothing takes the confirmation before the record's decision. The snapshot case above is held
	// twice, since PutMergeSnapshot also takes the confirmation; this one is held only by the order of
	// that decision (RouteRequest reads the evidence before the confirmation).
	t.Run("a merged pull request row before the todo beats a confirmation", func(t *testing.T) {
		pool := migratedPool(t)
		admission := quiet(t, 4)
		mnwClosedChild(t, pool, false)
		mnwMoves(t, pool, admission, mnwMove(mnwChild, mnwRoot, "backlog", mnwSeq+1, "person"))
		inTx(t, pool, func(tx pgx.Tx) {
			if err := record.NewStore().PutPullRequest(context.Background(), tx, record.PullRequest{Issue: mnwChild, Repo: "acme/widgets",
				Number: mnwMerged.Number, Branch: claim.IssueBranch(mnwChild), Base: mnwMerged.Base, HeadSHA: mnwMerged.Head,
				MergeSHA: mnwMerged.SHA, State: record.PullRequestMerged, Failing: []string{}}); err != nil {
				t.Fatalf("record the merged pull request of %s: %v", mnwChild, err)
			}
		})
		if class := mnwClass(t, pool, mnwChild); class != record.MergeHistoryAnswered {
			t.Fatalf("the class of %s with its merged pull request row = %s, want ANSWERED", mnwChild, class)
		}
		mnwMoves(t, pool, admission, mnwMove(mnwChild, mnwRoot, "todo", mnwSeq+2, "person"))
		mnwStarted(t, pool, mnwChild, 2, mnwRoot, new(mnwRoot), record.RequesterPerson)
	})

	t.Run("a child parked while it ran, which never closed, runs as today", func(t *testing.T) {
		pool := migratedPool(t)
		admission := quiet(t, 4)
		seedSlottedInPhase(t, pool, testProject, mnwRoot, "A", phase.Implementing, func(root *record.Issue) { root.LastDispatchSeq = mnwSeq })
		midPhaseChild(t, pool, mnwRoot, mnwChild, phase.Implementing, "in_progress")
		mnwMoves(t, pool, admission, mnwMove(mnwChild, mnwRoot, "backlog", mnwSeq+1, "controller"), mnwMove(mnwChild, mnwRoot, "todo", mnwSeq+2, "controller"))
		mnwRerun(t, pool, mnwChild, 2)
	})
}

// A closed child whose one evidence of its merge is a production check of #11, which holds no base
// and no final head (ANSWERED, its metadata missing), waits on a todo for one read of #11. Where
// GitHub cannot confirm that merge, the outbox's executor ends the read unread (a 404, or #11 names
// another issue), and the controller is told which pull request lacks what. A person's backlog in
// Dispatch, then a todo, confirms that the work never merged, and the child runs again as today,
// once, as v-merge-unread requires. A controller's backlog confirms nothing: the record keeps the
// child closed, and its next todo waits for the read again. Without the rule (workflow's
// unconfirmedMerge, and RouteRequest's take of a confirmation on such a merge), a backlog of any
// actor leaves the record as today, and the person's todo waits again.
func TestAPersonConfirmsAMergeItsReadCannotConfirm(t *testing.T) {
	t.Parallel()
	waitsUnread := func(t *testing.T, pool *pgxpool.Pool, admission *Admission) {
		t.Helper()
		mnwClosedChild(t, pool, false)
		mnwOutcome{name: "an earlier check recorded", outcome: record.CheckRecorded}.seed(t, pool, mnwChild, mnwRoot, 1)
		inTx(t, pool, func(tx pgx.Tx) {
			history, err := record.NewStore().MergeHistoryOf(context.Background(), tx, mnwChild)
			if err != nil || history.Class != record.MergeHistoryAnswered || !history.MissingMetadata {
				t.Fatalf("the merge history of %s = %+v, %v, want ANSWERED by its check alone, with no base and no final head", mnwChild, history, err)
			}
		})
		mnwMoves(t, pool, admission, mnwMove(mnwChild, mnwRoot, "todo", mnwSeq+1, "controller"))
		mnwWaits(t, pool, mnwChild, 1, claim.RoleController)
		// The executor's end of a read that could not confirm #11 (nextMergeRequest).
		if _, err := pool.Exec(context.Background(), `update outbox set payload = jsonb_set(payload, '{progress}',
			'{"stage": "candidates", "state": "unread", "metadataReads": 1, "candidates": [{"repo": "acme/widgets", "number": 11,
			"source": "production", "answer": {"merged": false, "names": false}}]}'::jsonb) where issue = $1 and kind = 'merge_read'`, mnwChild); err != nil {
			t.Fatalf("end the merge read of %s unread: %v", mnwChild, err)
		}
		mnwUnread(t, pool, admission, mnwChild, 1, 1)
	}

	t.Run("the controller is told which pull request lacks what", func(t *testing.T) {
		pool := migratedPool(t)
		admission := quiet(t, 4)
		waitsUnread(t, pool, admission)
		var reasons []string
		for _, effect := range effects(t, pool) {
			if notice, ok := effect.payload.(record.ControllerNotice); ok && effect.issue == mnwChild && notice.Kind == record.MergeUnreadNotice {
				reasons = append(reasons, notice.Reason)
			}
		}
		if len(reasons) != 1 || !strings.Contains(reasons[0], "acme/widgets#11") || !strings.Contains(reasons[0], "lacks its base and final head") {
			t.Fatalf("the merge-unread notices of %s = %q, want one that names acme/widgets#11 and the base and final head its record lacks", mnwChild, reasons)
		}
	})

	t.Run("a person's backlog, then todo, runs it again as today", func(t *testing.T) {
		pool := migratedPool(t)
		admission := quiet(t, 4)
		waitsUnread(t, pool, admission)
		mnwMoves(t, pool, admission, mnwMove(mnwChild, mnwRoot, "backlog", mnwSeq+2, "person"), mnwMove(mnwChild, mnwRoot, "todo", mnwSeq+3, "person"))
		mnwRerun(t, pool, mnwChild, 2)
	})

	t.Run("a controller's backlog confirms nothing", func(t *testing.T) {
		pool := migratedPool(t)
		admission := quiet(t, 4)
		waitsUnread(t, pool, admission)
		mnwMoves(t, pool, admission, mnwMove(mnwChild, mnwRoot, "backlog", mnwSeq+2, "controller"))
		if got := issue(t, pool, mnwChild); got.Status != record.DoneStatus {
			t.Fatalf("%s's record status after the controller's backlog = %s, want done: no person confirmed anything", mnwChild, got.Status)
		}
		mnwMoves(t, pool, admission, mnwMove(mnwChild, mnwRoot, "todo", mnwSeq+3, "controller"))
		mnwWaits(t, pool, mnwChild, 1, claim.RoleController)
	})
}

// Without positive evidence of its merge, no repository fact decides that a closed issue's work
// never merged: an issue whose GitHub spelling differs from the repository its record and its merge
// history name, one whose record names another repository than Dispatch resolves it to, and one
// whose names match with no rename configured each wait for the merge read. So do a retained pull
// request that never merged (PARTIAL), and an issue whose one cleared clock a rename gave to another
// issue (NONE). Each read that ends with no answering candidate names the issue to the controller
// (merge-unread).
func TestAMergeDecisionRejectsPossibleRenameLoss(t *testing.T) {
	t.Parallel()
	for _, tc := range []struct {
		name     string
		recorded string
		// github is GitHub's spelling of the record's repository where it differs from recorded. The
		// record allows only a difference of case (PutIssue), and the merge history is read under the
		// record's spelling, so GitHub's spelling is not the repository the history names.
		github   string
		resolved string
		seed     func(t *testing.T, pool *pgxpool.Pool)
		class    record.MergeHistoryClass
	}{
		{name: "GitHub's spelling differs from the history's repository", recorded: "acme/widgets", github: "Acme/Widgets", resolved: "acme/widgets", class: record.MergeHistoryNone},
		{name: "a repository other than Dispatch resolves it to", recorded: "acme/tools", resolved: "acme/widgets", class: record.MergeHistoryNone},
		{name: "matching names with no rename configured", recorded: "acme/widgets", resolved: "acme/widgets", class: record.MergeHistoryNone},
		{name: "a retained pull request that never merged", recorded: "acme/widgets", resolved: "acme/widgets", class: record.MergeHistoryPartial,
			seed: func(t *testing.T, pool *pgxpool.Pool) {
				inTx(t, pool, func(tx pgx.Tx) {
					if err := record.NewStore().PutPullRequest(context.Background(), tx, record.PullRequest{Issue: mnwChild, Repo: "acme/widgets", Number: 12,
						Branch: claim.IssueBranch(mnwChild), Base: "main", HeadSHA: "head-12", State: record.PullRequestClosed, Failing: []string{}}); err != nil {
						t.Fatal(err)
					}
				})
			}},
		{name: "a cleared clock a rename gave to another issue", recorded: "acme/widgets", resolved: "acme/widgets", class: record.MergeHistoryNone,
			seed: func(t *testing.T, pool *pgxpool.Pool) {
				if _, err := pool.Exec(context.Background(), `insert into cleared_pull_requests (repo, number, issue, head_updated_at, cleared_at)
					values ('acme/widgets', 42, $1, now(), now())`, mnwMember); err != nil {
					t.Fatal(err)
				}
			}},
	} {
		t.Run(tc.name, func(t *testing.T) {
			pool := migratedPool(t)
			admission := quiet(t, 4)
			seedSlottedInPhase(t, pool, testProject, mnwRoot, "A", phase.Implementing, func(root *record.Issue) { root.LastDispatchSeq = mnwSeq })
			child := mnwIssue(mnwChild, mnwRoot, new(mnwRoot), phase.Done, "done", 1)
			child.Repo, child.GitHubRepo = tc.recorded, tc.recorded
			if tc.github != "" {
				child.GitHubRepo = tc.github
			}
			putIssue(t, pool, child)
			mnwGate(t, pool, mnwChild)
			if tc.seed != nil {
				tc.seed(t, pool)
			}
			if class := mnwClass(t, pool, mnwChild); class != tc.class {
				t.Fatalf("the class of %s = %s, want %s", mnwChild, class, tc.class)
			}
			move := mnwMove(mnwChild, mnwRoot, "todo", mnwSeq+1, "controller")
			move.ResolvedRepo = tc.resolved
			mnwMoves(t, pool, admission, move)
			mnwWaits(t, pool, mnwChild, 1, claim.RoleController)
			mnwUnread(t, pool, admission, mnwChild, 1, 1)
			if told := mnwCount(t, pool, mnwChild, "controller_notice", "merge-unread"); told != 1 {
				t.Fatalf("merge-unread notices of %s = %d, want one", mnwChild, told)
			}
		})
	}
}

// A closed root whose tree holds an unfinished member and whose architect stands mid-task: the
// member's queued idle release, its suspension and its design-news credit, the architect's phase
// entry and its pending task, and a gate request in flight. A request starts the root's next change
// in place of today's re-admission, and each stays valid under its own fence: the tree's run does
// not rise, the architect's entry stands, and no start supersedes its task.
func TestARootContinuationKeepsMemberWorkAndArchitectTask(t *testing.T) {
	t.Parallel()
	pool := migratedPool(t)
	admission := quiet(t, 4)
	mnwClosedRoot(t, pool, true, true)
	inTx(t, pool, func(tx pgx.Tx) {
		if err := record.NewStore().PutPhase(context.Background(), tx, record.PhaseRow{Issue: mnwRoot, Role: claim.RoleArchitect,
			Claim: architectToken(t, mnwRoot), Entry: 2, EntryTask: "Work the tree."}); err != nil {
			t.Fatal(err)
		}
	})
	if _, err := pool.Exec(context.Background(), `insert into issue_releases
		(project, issue, generation, first_row, boundary_row, last_row, started_row, role, suspended, marked_at)
		values ('legion', $1, 1, 5, 6, 10, 0, 'implementer', '{}', now())`, mnwMember); err != nil {
		t.Fatalf("mark the release of %s: %v", mnwMember, err)
	}
	before := issue(t, pool, mnwRoot)
	member := mnwState(t, pool, mnwMember)

	mnwMoves(t, pool, admission, mnwMove(mnwRoot, "", "todo", mnwSeq+1, "person"))

	root := mnwStarted(t, pool, mnwRoot, 2, mnwRoot, nil, record.RequesterPerson)
	if root.TreeRun() != before.TreeRun() {
		t.Fatalf("the tree run after the request = %d, want %d", root.TreeRun(), before.TreeRun())
	}
	if after := mnwState(t, pool, mnwMember); after != member {
		t.Fatalf("%s after the request = %s, want %s", mnwMember, after, member)
	}
	var marked int
	if err := pool.QueryRow(context.Background(), `select count(*) from issue_releases where issue = $1 and generation = 1`, mnwMember).Scan(&marked); err != nil {
		t.Fatal(err)
	}
	if marked != 1 {
		t.Fatalf("the idle release marks of %s = %d, want its one", mnwMember, marked)
	}
	var row record.PhaseRow
	inTx(t, pool, func(tx pgx.Tx) {
		rows, err := record.NewStore().Phases(context.Background(), tx, mnwRoot)
		if err != nil {
			t.Fatalf("read the phases rows of %s: %v", mnwRoot, err)
		}
		row = record.ArchitectRow(rows)
	})
	// The promotion resumes the standing run and raises no entry: the row still names entry 2.
	if row.Entry != 2 || row.EntryTask == "" {
		t.Fatalf("the architect's row after the request = %+v, want its entry 2 kept", row)
	}
	// No start supersedes the pending task: each architect start that carries a task is a send of
	// entry 2 itself. A send derives its text from the record at the send (SendArchitectStart), so
	// the entry it names is compared, not its text.
	entries, err := pool.Query(context.Background(), `select coalesce((payload->>'entry')::bigint, 0) from outbox
		where issue = $1 and kind = 'supervise' and payload->>'op' = 'start' and payload->>'role' = $2
		and coalesce(payload->>'task', '') <> '' order by id`, mnwRoot, string(claim.RoleArchitect))
	if err != nil {
		t.Fatalf("read the architect starts of %s: %v", mnwRoot, err)
	}
	var sent []int64
	for entries.Next() {
		var entry int64
		if err := entries.Scan(&entry); err != nil {
			t.Fatalf("scan an architect start of %s: %v", mnwRoot, err)
		}
		sent = append(sent, entry)
	}
	if err := entries.Err(); err != nil {
		t.Fatalf("read the architect starts of %s: %v", mnwRoot, err)
	}
	entries.Close()
	// The architect's claim stands suspended with the work of entry 2 still to take, so the
	// promotion resumes its standing run (workflow's startArchitect): one start that only launches
	// the claim, with no task and no entry. While it is queued it holds the sweep's send
	// of entry 2 back (workflow.ArchitectStartPending), and the pass after a lane runs it sends that
	// entry's work.
	var resumes int
	if err := pool.QueryRow(context.Background(), `select count(*) from outbox where issue = $1 and kind = 'supervise'
		and payload->>'op' = 'start' and payload->>'role' = $2 and coalesce(payload->>'task', '') = ''
		and coalesce((payload->>'entry')::bigint, 0) = 0`,
		mnwRoot, string(claim.RoleArchitect)).Scan(&resumes); err != nil {
		t.Fatalf("read the architect starts of %s: %v", mnwRoot, err)
	}
	if resumes != 1 {
		t.Fatalf("launch-only architect starts of %s after the request = %d, want one: the promotion resumes its suspended architect on its standing entry %d",
			mnwRoot, resumes, row.Entry)
	}
	for _, entry := range sent {
		if entry != row.Entry {
			t.Fatalf("the architect starts of %s that carry a task name entries %v, want each entry %d: a start of another entry would supersede the pending task",
				mnwRoot, sent, row.Entry)
		}
	}
	applyFact(t, pool, admission, "mnw-gate-request", intake.GateRequestFound{Issue: mnwRoot, Generation: root.TreeRun(), ArtifactID: "spec-" + mnwRoot,
		RequestAsk: "ask-700", Since: 2})
	var mirrored *record.RootAsk
	inTx(t, pool, func(tx pgx.Tx) {
		var err error
		mirrored, err = record.NewStore().RootAsk(context.Background(), tx, mnwRoot, "ask-700")
		if err != nil {
			t.Fatal(err)
		}
	})
	if mirrored == nil {
		t.Fatalf("the gate request's fact at the tree's run %d mirrored nothing, want it taken", root.TreeRun())
	}
}

// A closed root whose leave suspended its architect after that architect was given all its work
// (its phases row's entry), its tree's lifecycle still open: the tree's close is still to come, or
// its row applied and queued the tree's close before any tree_close row reserved the cleanup. A
// person's todo starts the root's next change, and that change's promotion starts the suspended
// architect with the request's task. The design gate the change keeps says nothing of the change's
// own generation (record's ran), so the root waits in the line for its promotion: without it
// nothing starts the architect, and the slot sweep has no entry left to send.
func TestAClosedRootsNextChangeStartsItsSuspendedArchitect(t *testing.T) {
	t.Parallel()
	for _, closed := range []bool{false, true} {
		t.Run(fmt.Sprintf("tree close applied %t", closed), func(t *testing.T) {
			pool := migratedPool(t)
			admission := quiet(t, 4)
			mnwClosedRoot(t, pool, true, false)
			token := architectToken(t, mnwRoot)
			inTx(t, pool, func(tx pgx.Tx) {
				if err := record.NewStore().PutPhase(context.Background(), tx, record.PhaseRow{Issue: mnwRoot, Role: claim.RoleArchitect,
					Claim: token, Entry: 2, EntryTask: "Work the tree."}); err != nil {
					t.Fatal(err)
				}
			})
			markGivenEntry(t, pool, token, 2)
			if closed {
				applyFact(t, pool, admission, "mnw-tree-close", intake.TreeCloseDue{Issue: mnwRoot, Generation: 1})
				var closes int
				if err := pool.QueryRow(context.Background(), `select count(*) from outbox where issue = $1 and kind = 'supervise'
					and payload->>'op' = 'tree_close'`, mnwRoot).Scan(&closes); err != nil {
					t.Fatal(err)
				}
				if closes == 0 {
					t.Fatalf("tree_close rows of %s after its tree's close = 0, want the tree's close queued", mnwRoot)
				}
			}

			mnwMoves(t, pool, admission, mnwMove(mnwRoot, "", "todo", mnwSeq+1, "person"))
			tick(t, pool, admission, "mnw-architect-pass")

			mnwStarted(t, pool, mnwRoot, 2, mnwRoot, nil, record.RequesterPerson)
			if task := mnwArchitectTask(t, pool, mnwRoot); !strings.Contains(task, workflow.RequestInstructionLabel) {
				t.Fatalf("the architect start task of %s = %q, want its suspended architect started with the request's instruction", mnwRoot, task)
			}
		})
	}
}

// An unfinished cleanup keeps the request until its tree opens again.
func TestStrandedMergedChildrenUseTheContinuation(t *testing.T) {
	t.Parallel()
	seed := func(t *testing.T, pool *pgxpool.Pool) {
		t.Helper()
		mnwRootAtDone(t, pool, "backlog", true, false)
		child := mnwIssue(mnwChild, mnwRoot, new(mnwRoot), phase.Done, "done", 1)
		child.HandedOver = false
		putIssue(t, pool, child)
		mnwSnapshot(t, pool, mnwChild)
	}
	childTodo := mnwMove(mnwChild, mnwRoot, "todo", mnwSeq+1, "person")
	childTodo.HandedOver = false
	rootTodo := mnwMove(mnwRoot, "", "todo", mnwSeq+1, "person")
	entered := func(t *testing.T, pool *pgxpool.Pool) {
		t.Helper()
		mnwStarted(t, pool, mnwChild, 2, mnwRoot, new(mnwRoot), record.RequesterPerson)
		// One child-status stands: the start of the change's first phase (workflow.ChildStartedNotice),
		// which every child that takes a slot is told with. A re-entry adds its own beside it.
		if told := mnwCount(t, pool, mnwChild, "notice", "child-status"); told != 1 {
			t.Fatalf("child-status notices of %s = %d, want one, the start of its change's first phase: a re-entry adds another", mnwChild, told)
		}
	}
	t.Run("the child's todo, then the root's", func(t *testing.T) {
		pool := migratedPool(t)
		admission := quiet(t, 4)
		seed(t, pool)
		mnwMoves(t, pool, admission, childTodo)
		if got := issue(t, pool, mnwChild); got.Generation != 1 || got.Status != "todo" {
			t.Fatalf("%s after its todo in a tree that is not live = generation %d with %s, want it recorded todo at generation 1", mnwChild, got.Generation, got.Status)
		}
		mnwMoves(t, pool, admission, rootTodo)
		tick(t, pool, admission, "mnw-stranded-pass")
		entered(t, pool)
	})
	t.Run("the root's todo, then the child's", func(t *testing.T) {
		pool := migratedPool(t)
		admission := quiet(t, 4)
		seed(t, pool)
		mnwMoves(t, pool, admission, rootTodo, childTodo)
		tick(t, pool, admission, "mnw-stranded-pass")
		entered(t, pool)
	})
	t.Run("the boot listing alone shows the child's todo", func(t *testing.T) {
		pool := migratedPool(t)
		admission := quiet(t, 4)
		seed(t, pool)
		mnwListed(t, pool, admission, dispatch.IssueSummary{Key: mnwChild, Title: mnwChild, Status: "todo", Parent: new(mnwRoot), Rank: "B",
			LastSeq: mnwSeq + 1, ResolvedRepo: "acme/widgets"})
		mnwMoves(t, pool, admission, rootTodo)
		tick(t, pool, admission, "mnw-stranded-pass")
		entered(t, pool)
	})
}

// A request kept while the tree is closed must retain the controller as its asker. Otherwise
// the owner cannot withdraw it when the next change carries it.
func TestAStrandedChildsChangeCarriesTheRequestItsDoorTook(t *testing.T) {
	t.Parallel()
	// kept fails the test unless key holds one request, the controller's, that no change carries,
	// and no merge read, and answers that request.
	kept := func(t *testing.T, pool *pgxpool.Pool, key string) mnwRequest {
		t.Helper()
		requests := mnwRequests(t, pool, key)
		if len(requests) != 1 || requests[0].role != claim.RoleController || requests[0].carriedBy != 0 {
			t.Fatalf("the requests of %s = %+v, want the controller's one, carried by no change", key, requests)
		}
		if read, standing := mnwPending(t, pool, key); standing {
			t.Fatalf("%s holds the merge read %+v, want none: its request is kept", key, read)
		}
		return requests[0]
	}
	controllerTodo := mnwMove(mnwChild, mnwRoot, "todo", mnwSeq+1, "controller")
	controllerTodo.HandedOver = false
	rootTodo := mnwMove(mnwRoot, "", "todo", mnwSeq+1, "person")

	for _, merged := range []bool{true, false} {
		t.Run(fmt.Sprintf("at done, its merge known at the todo %t", merged), func(t *testing.T) {
			pool := migratedPool(t)
			admission := quiet(t, 4)
			mnwRootAtDone(t, pool, "backlog", true, false)
			child := mnwIssue(mnwChild, mnwRoot, new(mnwRoot), phase.Done, "done", 1)
			child.HandedOver = false
			putIssue(t, pool, child)
			if merged {
				mnwSnapshot(t, pool, mnwChild)
			}

			mnwMoves(t, pool, admission, controllerTodo)
			if !merged {
				mnwWaits(t, pool, mnwChild, 1, claim.RoleController)
				applyFact(t, pool, admission, "mnw-stranded-merge-read", intake.MergeRead{Issue: mnwChild, Generation: 1, Merge: mnwMerged})
			}
			if got := issue(t, pool, mnwChild); got.Phase != phase.Done || got.Generation != 1 || got.NextChange != 0 || got.Tree != mnwRoot {
				t.Fatalf("%s before its root's promotion = tree %s in %s at generation %d with change %d, want it at done in %s at generation 1 with no change",
					mnwChild, got.Tree, got.Phase, got.Generation, got.NextChange, mnwRoot)
			}
			request := kept(t, pool, mnwChild)

			mnwMoves(t, pool, admission, rootTodo)
			tick(t, pool, admission, "mnw-stranded-request-pass")

			mnwStarted(t, pool, mnwChild, 2, mnwRoot, new(mnwRoot), claim.RoleController)
			result := rcApply(t, pool, admission, "mnw-stranded-request-withdrawn", intake.DefectWithdrawal{Issue: mnwChild, Defect: request.id,
				Reason: "the controller asked for this work by mistake", By: architectToken(t, mnwRoot)})
			if result.Refusal != nil || result.Defect == nil || result.Defect.State != intake.DefectWithdrawn {
				t.Fatalf("the owner's withdrawal of the controller's request = %+v, want it withdrawn: a request of the controller is no person's", result)
			}
			var withdrawn bool
			if err := pool.QueryRow(context.Background(), `select withdrawn_at is not null from defects where id = $1`, request.id).Scan(&withdrawn); err != nil {
				t.Fatalf("read the request %d of %s: %v", request.id, mnwChild, err)
			}
			if !withdrawn {
				t.Fatalf("the request %d of %s after the owner's withdrawal stands open, want it withdrawn", request.id, mnwChild)
			}
		})
	}

	t.Run("in verifying, its tree closed", func(t *testing.T) {
		pool := migratedPool(t)
		admission := quiet(t, 4)
		mnwClosedRoot(t, pool, true, false)
		child := mnwIssue(mnwChild, mnwRoot, new(mnwRoot), phase.Verifying, "testing", 1)
		child.HandedOver = false
		putIssue(t, pool, child)
		mnwSnapshot(t, pool, mnwChild)

		mnwMoves(t, pool, admission, controllerTodo)

		if got := issue(t, pool, mnwChild); got.Phase != phase.Verifying || got.Generation != 1 || got.NextChange != 0 || got.Tree != mnwRoot {
			t.Fatalf("%s in its closed tree = tree %s in %s at generation %d with change %d, want it in verifying in %s at generation 1 with no change",
				mnwChild, got.Tree, got.Phase, got.Generation, got.NextChange, mnwRoot)
		}
		kept(t, pool, mnwChild)

		mnwMoves(t, pool, admission, rootTodo)
		tick(t, pool, admission, "mnw-verifying-request-pass")
		check := rcCheck(mnwChild, mnwMerged.Number, "")
		check.ComparedWith = []dispatch.CheckBasis{{Kind: dispatch.CheckBasisBranch, Branch: mnwMerged.Base, MergeCommit: mnwMerged.SHA}}
		rcRead(t, pool, admission, mnwChild, 1, time.Second, check)

		mnwStarted(t, pool, mnwChild, 2, mnwRoot, new(mnwRoot), claim.RoleController)
	})
}

// A stranded child's controller request that waits for its merge read keeps its asker where the
// record learns the merge outside the read: a late GitHub merge event writes the child's pull
// request row merged, which ends no merge_read row, and the root's promotion then reaches the
// child's todo with the request its record shows (workflow.RecordedRequest). The change the
// promotion starts carries the controller's request, which the end of its read kept, and the
// owner's withdrawal of it is taken. Without the keep (workflow's endPendingRead for a request that
// reaches a todo the record took), the controller's request ends with the read, and the change
// carries a person's request that names no person, which the owner cannot withdraw.
func TestAStrandedChildsWaitingRequestKeepsItsAskerAtALateMerge(t *testing.T) {
	t.Parallel()
	pool := migratedPool(t)
	admission := quiet(t, 4)
	mnwRootAtDone(t, pool, "backlog", true, false)
	child := mnwIssue(mnwChild, mnwRoot, new(mnwRoot), phase.Done, "done", 1)
	child.HandedOver = false
	putIssue(t, pool, child)
	inTx(t, pool, func(tx pgx.Tx) {
		if err := record.NewStore().PutPullRequest(context.Background(), tx, record.PullRequest{Issue: mnwChild, Repo: "acme/widgets",
			Number: mnwMerged.Number, Branch: claim.IssueBranch(mnwChild), Base: mnwMerged.Base, HeadSHA: mnwMerged.Head,
			State: record.PullRequestOpen, Failing: []string{}}); err != nil {
			t.Fatalf("record the open pull request of %s: %v", mnwChild, err)
		}
	})
	controllerTodo := mnwMove(mnwChild, mnwRoot, "todo", mnwSeq+1, "controller")
	controllerTodo.HandedOver = false
	mnwMoves(t, pool, admission, controllerTodo)
	mnwWaits(t, pool, mnwChild, 1, claim.RoleController)

	rcApply(t, pool, admission, "mnw-late-merge", intake.PullRequestMerged{Repo: "acme/widgets", Number: mnwMerged.Number,
		MergeSHA: mnwMerged.SHA, HeadSHA: mnwMerged.Head, Base: mnwMerged.Base})
	if class := mnwClass(t, pool, mnwChild); class != record.MergeHistoryAnswered {
		t.Fatalf("the class of %s after the late merge = %s, want ANSWERED", mnwChild, class)
	}
	if read, standing := mnwPending(t, pool, mnwChild); !standing || read.Requester != claim.RoleController {
		t.Fatalf("%s's merge read after the late merge = %+v (standing %t), want the controller's, still waiting", mnwChild, read, standing)
	}

	mnwMoves(t, pool, admission, mnwMove(mnwRoot, "", "todo", mnwSeq+1, "person"))
	tick(t, pool, admission, "mnw-late-merge-pass")

	mnwStarted(t, pool, mnwChild, 2, mnwRoot, new(mnwRoot), claim.RoleController)
	request := mnwOneRequest(t, pool, mnwChild)
	result := rcApply(t, pool, admission, "mnw-late-merge-withdrawn", intake.DefectWithdrawal{Issue: mnwChild, Defect: request.id,
		Reason: "the controller asked for this work by mistake", By: architectToken(t, mnwRoot)})
	if result.Refusal != nil || result.Defect == nil || result.Defect.State != intake.DefectWithdrawn {
		t.Fatalf("the owner's withdrawal of the controller's request = %+v, want it withdrawn: a request of the controller is no person's", result)
	}
}

func TestEveryMergedContinuationSetsItsBranchOrigin(t *testing.T) {
	t.Parallel()
	// branched holds every issue_branch row of key's current generation to the merge's origin
	// (mnwBranchedFrom), and at least one such row stands: its next change's.
	branched := func(t *testing.T, pool *pgxpool.Pool, key string) {
		t.Helper()
		generation := issue(t, pool, key).Generation
		if current := mnwBranchedFrom(t, pool, key, generation); len(current) == 0 {
			t.Fatalf("%s holds the branch rows %+v and none of generation %d, want its next change's", key, mnwBranches(t, pool, key), generation)
		}
	}
	t.Run("the ordinary root", func(t *testing.T) {
		pool := migratedPool(t)
		admission := quiet(t, 4)
		mnwClosedRoot(t, pool, false, false)
		mnwMoves(t, pool, admission, mnwMove(mnwRoot, "", "todo", mnwSeq+1, "person"))
		tick(t, pool, admission, "mnw-branch-pass")
		branched(t, pool, mnwRoot)
		if task := mnwArchitectTask(t, pool, mnwRoot); !strings.Contains(task, workflow.RequestInstructionLabel) {
			t.Fatalf("the promoted architect's start task = %q, want the request's instruction", task)
		}
	})
	t.Run("the handed root", func(t *testing.T) {
		pool := migratedPool(t)
		admission := quiet(t, 4)
		mnwPlacements()[4].seed(t, pool, false)
		mnwMoves(t, pool, admission, mnwMove(mnwChild, mnwRoot, "todo", mnwSeq+1, "person"))
		tick(t, pool, admission, "mnw-branch-pass")
		branched(t, pool, mnwChild)
	})
	t.Run("the stranded child", func(t *testing.T) {
		pool := migratedPool(t)
		admission := quiet(t, 4)
		mnwClosedRoot(t, pool, false, false)
		child := mnwIssue(mnwChild, mnwRoot, new(mnwRoot), phase.Done, "done", 1)
		child.HandedOver = false
		putIssue(t, pool, child)
		mnwSnapshot(t, pool, mnwChild)
		todo := mnwMove(mnwChild, mnwRoot, "todo", mnwSeq+1, "person")
		todo.HandedOver = false
		mnwMoves(t, pool, admission, todo, mnwMove(mnwRoot, "", "todo", mnwSeq+1, "person"))
		tick(t, pool, admission, "mnw-branch-pass")
		tick(t, pool, admission, "mnw-branch-pass-2")
		branched(t, pool, mnwChild)
	})
	t.Run("a member on its own next change in the promotion's member loop", func(t *testing.T) {
		pool := migratedPool(t)
		admission := quiet(t, 4)
		mnwClosedRoot(t, pool, true, false)
		member := mnwIssue(mnwMember, mnwRoot, new(mnwRoot), phase.Implementing, "in_progress", 2)
		member.NextChange, member.NextChanges = 2, 1
		// The merge its next change starts its branch from, which the change's start keeps on the
		// issue (record.Issue.NextChangeStart, workflow's StartNextChange): PutIssue writes it on the
		// insert of a new record alone, and the branch row reads it, never the merge snapshot.
		member.NextChangeStart = record.Merge{Number: mnwMerged.Number, Base: mnwMerged.Base, Head: mnwMerged.Head}
		putIssue(t, pool, member)
		mnwSnapshot(t, pool, mnwMember)
		mnwMoves(t, pool, admission, mnwMove(mnwRoot, "", "todo", mnwSeq+1, "person"))
		tick(t, pool, admission, "mnw-branch-pass")
		branched(t, pool, mnwMember)
	})
}

// mnwArchitectTask is the task of the last start of key's architect that carries one, "" for none.
func mnwArchitectTask(t *testing.T, pool *pgxpool.Pool, key string) string {
	t.Helper()
	task := ""
	for _, start := range startsOf(t, pool, key) {
		if start.role == claim.RoleArchitect && start.task != "" {
			task = start.task
		}
	}
	return task
}

func TestAPersonConfirmedNeverMergedRootRerunsItsWholeTree(t *testing.T) {
	t.Parallel()
	pool := migratedPool(t)
	admission := quiet(t, 4)
	putIssue(t, pool, mnwIssue(mnwRoot, mnwRoot, nil, phase.Done, "done", 1))
	mnwGate(t, pool, mnwRoot)
	seedLifecycle(t, pool, mnwRoot)
	mnwMoves(t, pool, admission, mnwMove(mnwRoot, "", "backlog", mnwSeq+1, "person"), mnwMove(mnwRoot, "", "todo", mnwSeq+2, "person"))
	got := mnwRerun(t, pool, mnwRoot, 2)
	if got.TreeRun() != 2 {
		t.Fatalf("the tree run of the rerun = %d, want it raised to 2", got.TreeRun())
	}
}

// A closed root whose tree's close is still to come takes a request: its next change moves it to a
// new generation, and the close's row at the old generation tears nothing of the resumed tree
// down, neither now nor after a later close of the same tree run, which closes the tree itself.
func TestAnEarlierTreeCloseCannotCloseAReopenedTree(t *testing.T) {
	t.Parallel()
	pool := migratedPool(t)
	admission := quiet(t, 4)
	mnwClosedRoot(t, pool, true, true)
	mnwMoves(t, pool, admission, mnwMove(mnwRoot, "", "todo", mnwSeq+1, "person"))
	root := mnwStarted(t, pool, mnwRoot, 2, mnwRoot, nil, record.RequesterPerson)
	member := mnwState(t, pool, mnwMember)
	closes := func() int {
		var count int
		if err := pool.QueryRow(context.Background(), `select count(*) from outbox where kind = 'supervise' and payload->>'op' = 'tree_close'`).Scan(&count); err != nil {
			t.Fatal(err)
		}
		return count
	}

	applyFact(t, pool, admission, "mnw-old-close", intake.TreeCloseDue{Issue: mnwRoot, Generation: 1})
	if got := closes(); got != 0 {
		t.Fatalf("tree_close rows after the old close's row = %d, want none", got)
	}
	if after := mnwState(t, pool, mnwMember); after != member {
		t.Fatalf("%s after the old close's row = %s, want %s", mnwMember, after, member)
	}

	mnwMoves(t, pool, admission, mnwMove(mnwRoot, "", "backlog", mnwSeq+2, "person"))
	if again := issue(t, pool, mnwRoot); !again.TreeClosedAt(2) || again.TreeRun() != root.TreeRun() {
		t.Fatalf("%s after its backlog = %#v at tree run %d, want its tree closed at generation 2 of tree run %d", mnwRoot, again, again.TreeRun(), root.TreeRun())
	}
	later := closes()
	if later == 0 {
		t.Fatalf("tree_close rows after the later close = 0, want its close")
	}
	applyFact(t, pool, admission, "mnw-old-close-again", intake.TreeCloseDue{Issue: mnwRoot, Generation: 1})
	if got := closes(); got != later {
		t.Fatalf("tree_close rows after the old close's row in the later close = %d, want the later close's %d alone", got, later)
	}
}

// A request on a merged issue at done whose record still names its own generation as an open
// change starts one next change. A person's done on an issue whose next change was open left that
// record where the done ended no change, and a person's backlog during a change leaves it still:
// no leave ends a change. StartNextChange's one guard would read the record as a change still open
// and start nothing, while the door had already taken the request, so the issue would stand at done
// with the status todo, and no change would start. Each door starts the
// change on such a record: a person's todo and the boot listing's todo on a closed root, and a
// person's todo on a closed child of a live tree, which is the engine's door. Through the doors, a
// person's done or backlog on a root's open change and a later todo start the root's second change.
func TestARequestAfterAPersonClosedAnOpenChangeStartsANewOne(t *testing.T) {
	t.Parallel()
	// openChange writes key's record as a person's done on its open change left it where the done
	// ended no change: its own generation is its open change (record.OnNextChange).
	openChange := func(t *testing.T, pool *pgxpool.Pool, key string) {
		t.Helper()
		if _, err := pool.Exec(context.Background(), `update issues set next_change = generation where key = $1`, key); err != nil {
			t.Fatalf("record the open change of %s: %v", key, err)
		}
	}
	t.Run("a person's todo on a closed root", func(t *testing.T) {
		pool := migratedPool(t)
		admission := quiet(t, 4)
		mnwClosedRoot(t, pool, true, false)
		openChange(t, pool, mnwRoot)
		mnwMoves(t, pool, admission, mnwMove(mnwRoot, "", "todo", mnwSeq+1, "person"))
		mnwStarted(t, pool, mnwRoot, 2, mnwRoot, nil, record.RequesterPerson)
	})
	t.Run("the boot listing's todo on a closed root", func(t *testing.T) {
		pool := migratedPool(t)
		admission := quiet(t, 4)
		mnwClosedRoot(t, pool, true, false)
		openChange(t, pool, mnwRoot)
		mnwListed(t, pool, admission, dispatch.IssueSummary{Key: mnwRoot, Title: mnwRoot, Status: "todo", Rank: "B", HandedOver: true,
			LastSeq: mnwSeq + 1, ResolvedRepo: "acme/widgets"})
		mnwStarted(t, pool, mnwRoot, 2, mnwRoot, nil, record.RequesterPerson)
	})
	t.Run("a person's todo on a closed child of a live tree", func(t *testing.T) {
		pool := migratedPool(t)
		admission := quiet(t, 4)
		mnwPlacements()[2].seed(t, pool, false)
		openChange(t, pool, mnwChild)
		mnwMoves(t, pool, admission, mnwMove(mnwChild, mnwRoot, "todo", mnwSeq+1, "person"))
		mnwStarted(t, pool, mnwChild, 2, mnwRoot, new(mnwRoot), record.RequesterPerson)
	})
	for _, end := range []string{"done", "backlog"} {
		t.Run(fmt.Sprintf("a person's %s on a root's open change, then todo", end), func(t *testing.T) {
			pool := migratedPool(t)
			admission := quiet(t, 4)
			mnwClosedRoot(t, pool, true, false)
			mnwMoves(t, pool, admission, mnwMove(mnwRoot, "", "todo", mnwSeq+1, "person"))
			mnwStarted(t, pool, mnwRoot, 2, mnwRoot, nil, record.RequesterPerson)
			mnwMoves(t, pool, admission, mnwMove(mnwRoot, "", end, mnwSeq+2, "person"))
			if got := issue(t, pool, mnwRoot); got.Phase != phase.Done || !got.TreeClosedAt(2) {
				t.Fatalf("%s after the person's %s = %#v; want done, its tree closed at generation 2", mnwRoot, end, got)
			}
			mnwMoves(t, pool, admission, mnwMove(mnwRoot, "", "todo", mnwSeq+3, "person"))
			got := issue(t, pool, mnwRoot)
			if got.Generation != 3 || got.NextChange != 3 || got.NextChanges != 2 || got.Phase == phase.Done || got.Phase == phase.Verifying {
				t.Fatalf("%s after the later todo stands at generation %d in %s with status %s, change %d of %d; want its second change 3 started",
					mnwRoot, got.Generation, got.Phase, got.Status, got.NextChange, got.NextChanges)
			}
			if requests := mnwRequests(t, pool, mnwRoot); len(requests) != 2 || requests[1].carriedBy != 3 || requests[1].role != record.RequesterPerson {
				t.Fatalf("the requests of %s = %+v, want the later one a person's, carried by generation 3", mnwRoot, requests)
			}
			mnwBranchedFrom(t, pool, mnwRoot, 3)
		})
	}
}

// A request after a park of the run an earlier request started leaves no request behind. In the
// first row a person's todo on a closed root whose work merged starts its change 2, carrying that
// person's request. The person parks the root during that change (backlog), and the person's later
// todo starts change 3. A park ends no request: only the person's done ends a person's request with
// no pull request (R1). So change 3 must answer the parked change's request too, and its merge with
// its check passing ends both requests and starts no third change. Carried by the parked change 2
// alone, which never merges, the first request would be a reason again once change 3 merged
// (record.CarriedNow), and the judge of the close would start change 4 on it with nobody asking: the
// owner cannot withdraw a person's request, so only another pull request or the person's done would
// end it. A controller's park also keeps all carried reasons.
//
// The last row holds the same rule in a rerun on today's path. A person's todo on a closed root
// with no proof of its merge waits for the merge read; the person's backlog keeps the request and
// confirms that the work never merged, and the todo after it reruns the work at generation 2, which
// carries the request. That rerun is parked and asked again, so the second rerun at generation 3
// must carry the request too, whatever earlier run carried it: its merge then ends the request and
// starts no change. Carried by the parked rerun alone, the request would be a reason again once
// the second rerun merged, and the judge would start a change on it with nobody asking.
func TestARequestAfterAParkedChangeLeavesNoRequestBehind(t *testing.T) {
	t.Parallel()
	t.Run("parked by the person", func(t *testing.T) {
		pool := migratedPool(t)
		admission := quiet(t, 4)
		mnwClosedRoot(t, pool, true, false)
		mnwMoves(t, pool, admission, mnwMove(mnwRoot, "", "todo", mnwSeq+1, "person"))
		mnwStarted(t, pool, mnwRoot, 2, mnwRoot, nil, record.RequesterPerson)
		mnwMoves(t, pool, admission, mnwMove(mnwRoot, "", "backlog", mnwSeq+2, "person"), mnwMove(mnwRoot, "", "todo", mnwSeq+3, "person"))
		if got := issue(t, pool, mnwRoot); got.Generation != 3 || got.NextChange != 3 || got.NextChanges != 2 {
			t.Fatalf("%s after the park and the later todo stands at generation %d in %s, change %d of %d; want its change 3 open, the second",
				mnwRoot, got.Generation, got.Phase, got.NextChange, got.NextChanges)
		}

		rcMerging(t, pool, mnwRoot, 30)
		rcMerge(t, pool, admission, mnwRoot, 30)
		rcRead(t, pool, admission, mnwRoot, 3, time.Second, rcCheck(mnwRoot, 30, ""))

		if got := issue(t, pool, mnwRoot); got.Generation != 3 || got.NextChange != 0 || got.NextChanges != 2 {
			t.Fatalf("%s after change 3 merged with its check passing stands at generation %d in %s, change %d of %d; want generation 3 with no change open and no third started",
				mnwRoot, got.Generation, got.Phase, got.NextChange, got.NextChanges)
		}
		requests := mnwRequests(t, pool, mnwRoot)
		if len(requests) != 2 || slices.ContainsFunc(requests, func(r mnwRequest) bool { return !r.merged || r.withdrawn != "" }) {
			t.Fatalf("the requests of %s after change 3 merged = %+v; want both ended by that merge, none withdrawn: a park ends no request", mnwRoot, requests)
		}
	})

	t.Run("the controller's park keeps the running change's reasons", func(t *testing.T) {
		pool := migratedPool(t)
		admission := quiet(t, 4)
		mnwClosedRoot(t, pool, true, false)
		mnwMoves(t, pool, admission, mnwMove(mnwRoot, "", "todo", mnwSeq+1, "person"))
		mnwStarted(t, pool, mnwRoot, 2, mnwRoot, nil, record.RequesterPerson)
		original := mnwOneRequest(t, pool, mnwRoot)
		mnwMoves(t, pool, admission, mnwMove(mnwRoot, "", "backlog", mnwSeq+2, "controller"))
		got := issue(t, pool, mnwRoot)
		if got.Generation != 2 || got.NextChange != 2 || got.NextChanges != 1 || got.Phase != phase.Done || got.Status != "backlog" {
			t.Fatalf("%s after the controller's backlog = generation %d, phase %s, status %s, change %d; want change 2 parked at backlog",
				mnwRoot, got.Generation, got.Phase, got.Status, got.NextChange)
		}
		if requests := mnwRequests(t, pool, mnwRoot); len(requests) != 1 || requests[0] != original {
			t.Fatalf("the requests of %s after the controller's backlog = %+v, want the person's one, open", mnwRoot, requests)
		}
		mnwMoves(t, pool, admission, mnwMove(mnwRoot, "", "todo", mnwSeq+3, "controller"))
		resumed := issue(t, pool, mnwRoot)
		if resumed.Generation != 3 || resumed.NextChange != 3 || resumed.NextChanges != 2 {
			t.Fatalf("%s resumed at generation %d with change %d of %d, want the next generation carrying the parked reasons",
				mnwRoot, resumed.Generation, resumed.NextChange, resumed.NextChanges)
		}
		requests := mnwRequests(t, pool, mnwRoot)
		if len(requests) != 2 || requests[0].id != original.id || requests[0].role != record.RequesterPerson ||
			requests[0].carriedBy != 3 || requests[0].withdrawn != "" || requests[0].merged {
			t.Fatalf("the restart's carried requests = %+v, want the original person's request open in generation 3", requests)
		}
		if request := requests[1]; request.role != claim.RoleController || request.id != resumed.NextChangeRequestID || request.carriedBy != 3 {
			t.Fatalf("the restart's initiating request = %d, requests = %+v; want the controller's new request", resumed.NextChangeRequestID, requests)
		}

		rcMerging(t, pool, mnwRoot, 30)
		rcMerge(t, pool, admission, mnwRoot, 30)
		rcRead(t, pool, admission, mnwRoot, 3, time.Second, rcCheck(mnwRoot, 30, ""))
		if got := issue(t, pool, mnwRoot); got.Generation != 3 || got.NextChange != 0 || got.NextChangeRequestID != 0 || got.NextChanges != 2 {
			t.Fatalf("%s after the matching merge and check: generation %d, change %d of %d, initiating request %d; want only the two started changes and none open",
				mnwRoot, got.Generation, got.NextChange, got.NextChanges, got.NextChangeRequestID)
		}
		if requests := mnwRequests(t, pool, mnwRoot); len(requests) != 2 || slices.ContainsFunc(requests, func(r mnwRequest) bool { return !r.merged || r.withdrawn != "" }) {
			t.Fatalf("the requests of %s after change 3 merged = %+v; want both ended by that merge, none withdrawn", mnwRoot, requests)
		}
	})

	t.Run("a person's rerun on today's path, parked and asked again", func(t *testing.T) {
		pool := migratedPool(t)
		admission := quiet(t, 4)
		putIssue(t, pool, mnwIssue(mnwRoot, mnwRoot, nil, phase.Done, "done", 1))
		mnwGate(t, pool, mnwRoot)
		seedLifecycle(t, pool, mnwRoot)
		mnwMoves(t, pool, admission, mnwMove(mnwRoot, "", "todo", mnwSeq+1, "person"))
		mnwWaits(t, pool, mnwRoot, 1, record.RequesterPerson)
		rerun := func(generation uint64, seq int64) {
			t.Helper()
			mnwMoves(t, pool, admission, mnwMove(mnwRoot, "", "backlog", seq, "person"), mnwMove(mnwRoot, "", "todo", seq+1, "person"))
			if got := issue(t, pool, mnwRoot); got.Generation != generation || got.NextChange != 0 || got.NextChanges != 0 ||
				got.Phase == phase.Done || got.Phase == phase.Verifying {
				t.Fatalf("%s after a-person's backlog and todo stands at generation %d in %s, change %d of %d; want today's rerun at generation %d, no change",
					mnwRoot, got.Generation, got.Phase, got.NextChange, got.NextChanges, generation)
			}
			if got := mnwOneRequest(t, pool, mnwRoot); got.person != "a-person" || got.carriedBy != generation || got.merged || got.withdrawn != "" {
				t.Errorf("a-person's request after the rerun at generation %d started = %+v; want it open and carried by that rerun", generation, got)
			}
		}
		rerun(2, mnwSeq+2)
		rerun(3, mnwSeq+4)

		rcMerging(t, pool, mnwRoot, 30)
		rcMerge(t, pool, admission, mnwRoot, 30)
		rcRead(t, pool, admission, mnwRoot, 3, time.Second, rcCheck(mnwRoot, 30, ""))

		if got := issue(t, pool, mnwRoot); got.Generation != 3 || got.NextChange != 0 || got.NextChanges != 0 {
			t.Fatalf("%s after the second rerun merged with its check passing stands at generation %d in %s, change %d of %d; want generation 3, no change open and none started",
				mnwRoot, got.Generation, got.Phase, got.NextChange, got.NextChanges)
		}
		if got := mnwOneRequest(t, pool, mnwRoot); !got.merged || got.withdrawn != "" {
			t.Fatalf("a-person's request after the second rerun merged = %+v; want it ended by that merge", got)
		}
	})
}

// A person's request its asker's backlog kept rides the rerun the asker's todo takes as today. A
// person's todo on a closed root with no proof of its merge waits for the merge read. The asker's
// backlog ends the read, keeps the request as its row with its asker and confirms that the work
// never merged, so the asker's todo re-admits the root (readmit). The re-admission carries the kept
// request at its new generation, so the rerun's merge ends it and the judge of the close starts no
// change for it. Left carried by no change, it would be a reason once the rerun merged, and the
// judge would start a change on it with nobody asking.
func TestAKeptRequestEndsWithTheMergeOfTheRerunItsAskersTodoTakes(t *testing.T) {
	t.Parallel()
	pool := migratedPool(t)
	admission := quiet(t, 4)
	putIssue(t, pool, mnwIssue(mnwRoot, mnwRoot, nil, phase.Done, "done", 1))
	mnwGate(t, pool, mnwRoot)
	seedLifecycle(t, pool, mnwRoot)
	mnwMoves(t, pool, admission, mnwMove(mnwRoot, "", "todo", mnwSeq+1, "person"))
	mnwWaits(t, pool, mnwRoot, 1, record.RequesterPerson)
	mnwMoves(t, pool, admission, mnwMove(mnwRoot, "", "backlog", mnwSeq+2, "person"), mnwMove(mnwRoot, "", "todo", mnwSeq+3, "person"))
	if got := issue(t, pool, mnwRoot); got.Generation != 2 || got.NextChange != 0 || got.NextChanges != 0 || got.Phase == phase.Done ||
		got.Phase == phase.Verifying {
		t.Fatalf("%s after a-person's backlog and todo stands at generation %d in %s, change %d of %d; want today's rerun at generation 2, no change",
			mnwRoot, got.Generation, got.Phase, got.NextChange, got.NextChanges)
	}
	if requests := mnwRequests(t, pool, mnwRoot); len(requests) != 1 || requests[0].role != record.RequesterPerson || requests[0].carriedBy != 2 {
		t.Errorf("the requests of %s after the rerun started = %+v, want a-person's, carried by the rerun 2", mnwRoot, requests)
	}

	rcMerging(t, pool, mnwRoot, 30)
	rcMerge(t, pool, admission, mnwRoot, 30)
	rcRead(t, pool, admission, mnwRoot, 2, time.Second, rcCheck(mnwRoot, 30, ""))

	if got := issue(t, pool, mnwRoot); got.Generation != 2 || got.NextChange != 0 || got.NextChanges != 0 {
		t.Fatalf("%s after the rerun merged with its check passing stands at generation %d in %s, change %d of %d; want generation 2 and no change",
			mnwRoot, got.Generation, got.Phase, got.NextChange, got.NextChanges)
	}
	if got := mnwOneRequest(t, pool, mnwRoot); got.person != "a-person" || !got.merged || got.withdrawn != "" {
		t.Fatalf("a-person's request after the rerun merged = %+v; want it ended by the rerun's merge", got)
	}
}

// A person's request that waits for its merge read outlives a door that finds the merge on the
// record. a-person's todo on a closed root with no proof of its merge waits for the read; then the
// record learns the merge (a merge snapshot, as a merge event leaves it), and a later todo reaches
// the door, which answers that the work merged (RouteRequest) and ends the read. The door keeps
// a-person's request as its row before it ends the read, as a move out of todo does
// (closedHistoryMove), so the change it starts carries it beside the later request, each once.
// Dropped with the read, a-person's request would exist nowhere: no change would carry it and no
// message would name it.
func TestAWaitingRequestOfAPersonOutlivesTheMergeTheRecordFinds(t *testing.T) {
	t.Parallel()
	for _, tc := range []struct {
		name  string
		later func(t *testing.T, pool *pgxpool.Pool, admission *Admission)
	}{
		{name: "the boot listing's todo", later: func(t *testing.T, pool *pgxpool.Pool, admission *Admission) {
			mnwListed(t, pool, admission, dispatch.IssueSummary{Key: mnwRoot, Title: mnwRoot, Status: "todo", Rank: "B", HandedOver: true,
				LastSeq: mnwSeq + 2, ResolvedRepo: "acme/widgets"})
		}},
	} {
		t.Run(tc.name, func(t *testing.T) {
			pool := migratedPool(t)
			admission := quiet(t, 4)
			putIssue(t, pool, mnwIssue(mnwRoot, mnwRoot, nil, phase.Done, "done", 1))
			mnwGate(t, pool, mnwRoot)
			seedLifecycle(t, pool, mnwRoot)
			mnwMoves(t, pool, admission, mnwMove(mnwRoot, "", "todo", mnwSeq+1, "person"))
			mnwWaits(t, pool, mnwRoot, 1, record.RequesterPerson)
			mnwSnapshot(t, pool, mnwRoot)
			tc.later(t, pool, admission)

			if got := issue(t, pool, mnwRoot); got.Generation != 2 || got.NextChange != 2 || got.NextChanges != 1 {
				t.Fatalf("%s after the later todo stands at generation %d in %s, change %d of %d; want its next change 2, the first",
					mnwRoot, got.Generation, got.Phase, got.NextChange, got.NextChanges)
			}
			if read, standing := mnwPending(t, pool, mnwRoot); standing {
				t.Fatalf("%s holds the merge read %+v after the door found the merge, want none", mnwRoot, read)
			}
			requests := mnwRequests(t, pool, mnwRoot)
			asker := slices.IndexFunc(requests, func(r mnwRequest) bool { return r.person == "a-person" })
			if len(requests) != 2 || asker < 0 || slices.ContainsFunc(requests, func(r mnwRequest) bool { return r.carriedBy != 2 }) {
				t.Fatalf("the requests of %s after the change started = %+v; want two, a-person's and the later one, each once and carried by change 2",
					mnwRoot, requests)
			}
		})
	}
}

// A person's request another person's done left open ends on the asker's icebox, then done, as
// the close's message says, with the admission recording each move after the engine as the daemon
// does. Another person's done leaves it open in two places: the change a person's request started
// on a closed child of a running tree, and a person's request that waits for its merge read, which
// that done keeps as its row. The asker's icebox ends nothing, and the asker's done ends the
// request: no change starts, no merge read stands, and nothing confirms that the work never merged.
func TestTheAskersIceboxThenDoneEndsARequestLeftOpen(t *testing.T) {
	t.Parallel()
	for _, tc := range []struct {
		name   string
		merged bool
		// generation and changes are where the child stands once another person's done closed it.
		generation uint64
		changes    int
	}{
		{name: "the change a person's request started", merged: true, generation: 2, changes: 1},
		{name: "a person's request that waited for its merge read", generation: 1},
	} {
		t.Run(tc.name, func(t *testing.T) {
			pool := migratedPool(t)
			admission := quiet(t, 4)
			mnwClosedChild(t, pool, false)
			if tc.merged {
				mnwSnapshot(t, pool, mnwChild)
			}
			mnwMoves(t, pool, admission, mnwMove(mnwChild, mnwRoot, "todo", mnwSeq+1, "person"))
			closed := mnwMove(mnwChild, mnwRoot, "done", mnwSeq+2, "")
			closed.PersonActor = "b-person"
			mnwMoves(t, pool, admission, closed)
			if got := mnwOneRequest(t, pool, mnwChild); got.person != "a-person" || got.merged || got.withdrawn != "" {
				t.Fatalf("a-person's request after b-person's done = %+v; want it open: only a-person's own done ends it", got)
			}

			mnwMoves(t, pool, admission, mnwMove(mnwChild, mnwRoot, "icebox", mnwSeq+3, "person"))
			if withdrawn := mnwOneRequest(t, pool, mnwChild).withdrawn; withdrawn != "" {
				t.Fatalf("a-person's request after a-person's icebox is withdrawn %q, want it open: a park ends no request", withdrawn)
			}
			mnwMoves(t, pool, admission, mnwMove(mnwChild, mnwRoot, "done", mnwSeq+4, "person"))

			if withdrawn := mnwOneRequest(t, pool, mnwChild).withdrawn; withdrawn != record.DefectClosedByPerson {
				t.Fatalf("a-person's request after a-person's icebox and done is withdrawn %q, want %s", withdrawn, record.DefectClosedByPerson)
			}
			if got := issue(t, pool, mnwChild); got.Phase != phase.Done || got.Generation != tc.generation || got.NextChange != 0 || got.NextChanges != tc.changes {
				t.Fatalf("%s after a-person's icebox and done stands in %s at generation %d, change %d of %d; want done at %d with %d changes: none started",
					mnwChild, got.Phase, got.Generation, got.NextChange, got.NextChanges, tc.generation, tc.changes)
			}
			if read, standing := mnwPending(t, pool, mnwChild); standing {
				t.Fatalf("%s holds the merge read %+v after a-person's done, want none", mnwChild, read)
			}
			var confirmed bool
			if err := pool.QueryRow(context.Background(), `select never_merged_confirmed from issues where key = $1`, mnwChild).Scan(&confirmed); err != nil {
				t.Fatal(err)
			}
			if confirmed {
				t.Fatalf("%s holds a confirmation that its work never merged after a-person's icebox and done, want none", mnwChild)
			}
		})
	}
}
