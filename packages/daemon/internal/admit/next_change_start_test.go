package admit

import (
	"context"
	"encoding/json"
	"strings"
	"testing"

	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgxpool"

	"github.com/sjawhar/legion/daemon/internal/claim"
	"github.com/sjawhar/legion/daemon/internal/intake"
	"github.com/sjawhar/legion/daemon/internal/phase"
	"github.com/sjawhar/legion/daemon/internal/record"
	"github.com/sjawhar/legion/daemon/internal/supervise"
	"github.com/sjawhar/legion/daemon/internal/workflow"
)

// changeGeneration is the generation the next change of every fixture here runs at: a check that
// failed after the issue's first generation merged started it (workflow's StartNextChange), which
// raised the issue's own generation to this one.
const changeGeneration = 2

// changeBase is the branch the issue's last pull request merged into, as its merge snapshot
// records it (record.Merge.Base). It is not the issue's default branch, so a start that names it
// names the snapshot's base and not the default branch a snapshot without one falls back to
// (workflow's firstStartAt).
const changeBase = "release"

// firstEntryTask is the task the next change's first start handed key's worker, which that start
// wrote on the role's phases row as the work of the entry it raised and as the task given for that
// entry in the change's generation (record.PhaseRow.EntryTask and Given, workflow's enter).
func firstEntryTask(key string) string { return "Take on the next change of " + key + "." }

// branchStart is where the working copy of key's next change starts (record.StartAt): the issue's
// branch, legion/<KEY>, from changeBase.
func branchStart(key string) record.StartAt {
	return record.StartAt{Bookmark: claim.IssueBranch(key), Base: changeBase}
}

// nextChangeMember records key as the one member of root's tree, standing in stands on the first
// worker entry of its next change, with the claim of the role that works it in state, suspended by
// by. The issue's record carries the change (record.OnNextChange: the next change it names is its
// own generation) and the merge snapshot the change follows, whose base is changeBase. The role's
// phases row is on seededEntry, the entry the change's first start raised, and holds that start's
// task as the work of the entry and as the task given for it in the change's generation, which is
// what the start writes (workflow's enter); the change's start emptied every other row's given task
// with the rest of the generation it cleared (record.Store.ClearChangeGeneration), so no other
// row holds one. given is the entry the claim was last queued a task of (markGivenEntry), 0 for
// none: one below seededEntry is a claim the change's first start never reached, since the claim
// was last given an entry of the generation before. It answers the claim's token.
func nextChangeMember(t *testing.T, pool *pgxpool.Pool, root, key string, stands phase.Phase, state supervise.ClaimState,
	by supervise.SuspendSource, given int64,
) claim.Token {
	t.Helper()
	seedTreeAndMember(t, pool, root, key, stands, changeGeneration, false)
	member := issue(t, pool, key)
	member.NextChange, member.NextChanges = changeGeneration, 1
	putIssue(t, pool, member)
	role := phase.RoleFor(stands)
	token := putWorkerClaim(t, pool, root, key, role, changeGeneration, state, by)
	inTx(t, pool, func(tx pgx.Tx) {
		ctx := context.Background()
		store := record.NewStore()
		if written, err := store.PutMergeSnapshot(ctx, tx, key, record.Merge{Number: 41, Base: changeBase, Repo: "acme/widgets"}); err != nil || !written {
			t.Fatalf("record the merge %s's next change follows = %t, %v; want it written", key, written, err)
		}
		if err := store.PutPhase(ctx, tx, record.PhaseRow{Issue: key, Role: role, Claim: token, Entry: seededEntry,
			EntryTask: firstEntryTask(key), EntryRaisedAt: fixedNow,
			Given: record.GivenTask{Task: firstEntryTask(key), Entry: seededEntry, Generation: changeGeneration}}); err != nil {
			t.Fatalf("record the %s's phases row of %s: %v", role, key, err)
		}
	})
	if given != 0 {
		markGivenEntry(t, pool, token, given)
	}
	if got := issue(t, pool, key); !record.OnNextChange(got) || got.Merge.Base != changeBase {
		t.Fatalf("%s stands on next change %d of generation %d with the merge base %q, want its next change %d open from %s: the fixture's own premise",
			key, got.NextChange, got.Generation, got.Merge.Base, changeGeneration, changeBase)
	}
	return token
}

// giveAnotherRoleATask records the planner's phases row of key as the change's planning left it:
// on an entry of its own, holding the task it was given for that entry in the change's generation.
// The planner is a worker of the issue, and its row holding a task of the change's generation says
// the change has had a worker's entry before the one the fixture's role stands on.
func giveAnotherRoleATask(t *testing.T, pool *pgxpool.Pool, key string) {
	t.Helper()
	const planned = "Plan the next change."
	inTx(t, pool, func(tx pgx.Tx) {
		if err := record.NewStore().PutPhase(context.Background(), tx, record.PhaseRow{Issue: key, Role: claim.RolePlanner,
			Entry: 1, EntryTask: planned, EntryRaisedAt: fixedNow,
			Given: record.GivenTask{Task: planned, Entry: 1, Generation: changeGeneration}}); err != nil {
			t.Fatalf("record the planner's phases row of %s: %v", key, err)
		}
	})
}

// taskedStarts is every start row of key's issue that carries a task, oldest first, each as the
// request the outbox holds (record.SuperviseRequest): the row a worker's delivery is made from,
// and so where its working copy starts (record.SuperviseRequest.StartAt).
func taskedStarts(t *testing.T, pool *pgxpool.Pool, key string) []record.SuperviseRequest {
	t.Helper()
	rows, err := pool.Query(context.Background(), `select payload from outbox where issue = $1 and kind = 'supervise'
		and payload->>'op' = 'start' and coalesce(payload->>'task', '') <> '' order by id`, key)
	if err != nil {
		t.Fatalf("list the worker starts of %s: %v", key, err)
	}
	defer rows.Close()
	var starts []record.SuperviseRequest
	for rows.Next() {
		var payload []byte
		if err := rows.Scan(&payload); err != nil {
			t.Fatalf("scan a worker start of %s: %v", key, err)
		}
		var start record.SuperviseRequest
		if err := json.Unmarshal(payload, &start); err != nil {
			t.Fatalf("decode a worker start of %s: %v", key, err)
		}
		starts = append(starts, start)
	}
	if err := rows.Err(); err != nil {
		t.Fatalf("read the worker starts of %s: %v", key, err)
	}
	return starts
}

// nextChangeRetryRow is one row of the operator's retry of a next change's first worker, stopped
// while its start waited for a slot. Every row is the same fixture — a member on the first worker
// entry of its next change, owing its worker the start that entry raised, which names the branch
// (record.StartAt), with the worker's claim retired after that row was written — and each row
// changes the one thing it is about, which why names.
type nextChangeRetryRow struct {
	name string
	// root and key are the tree's root and the member on its next change.
	root, key string
	// given is the entry the claim was last queued a task of (record.RoleClaim.GivenEntry).
	given int64
	// anotherRoleGiven gives the planner's phases row a task of the change's generation
	// (giveAnotherRoleATask).
	anotherRoleGiven bool
	// startsAtBranch is whether the retry's start starts the working copy at the branch
	// (branchStart), and nowhere where it is false.
	startsAtBranch bool
	// why is what this row reads, and for a row whose start names no place, the one field it
	// changes.
	why string
}

// An operator's `legion claims stop` of a next change's first worker while its start waits for an
// admission slot, then an admission pass, then the operator's `legion claims retry`, leaves the
// worker's start naming the issue's branch for its working copy (record.StartAt), as the start the
// stop cost it did.
//
// The pass ends the waiting start, because the stop outlived it (admit's stopOutlivedStart), so
// the issue owes no row when the retry comes, and the retry's start is no replacement of the first
// one that could carry its place over (record.Store.EnqueueStart): it is a row of its own, which
// the retry (workflow's restart) built. Built naming no place, it started the worker on whatever
// working copy it held — the generation that merged — though nothing had ever moved that working
// copy to the branch the merge moved, since the one start that would have never ran.
//
// The two other rows hold the rule to the first worker entry of the change and to a claim that
// entry never reached. A claim that was given the entry ran the start that names the place, so its
// working copy stands there; and a change whose other worker already holds a task of the
// generation is past its first entry, so the retried role's start is not the change's first. Each
// is the case's own fixture but for the one field its why names.
//
// Every row is one pool, one capped slot another tree holds, so the pass promotes none of these
// issues and each start stays in the outbox where this reads it, and one pass, the controller
// tick, between the fixture and the retries.
func TestTheRetryOfANextChangesStoppedFirstWorkerStartsAtTheBranch(t *testing.T) {
	rows := []nextChangeRetryRow{
		{name: "a retry after the pass ended the start the stop outlived", root: "LEGION-910", key: "LEGION-911",
			given: seededEntry - 1, startsAtBranch: true,
			why: "the pass ended the change's first start, which never ran, so the retry's start is the change's first start to run and must move the working copy to the branch the merge moved"},
		{name: "a claim that was given the entry", root: "LEGION-920", key: "LEGION-921",
			given: seededEntry,
			why:   "this row changes the entry the claim was given alone, to the entry its row stands on: the start that names the branch reached the claim, so its working copy already stands there"},
		{name: "a change another worker of the generation was given a task of", root: "LEGION-930", key: "LEGION-931",
			given: seededEntry - 1, anotherRoleGiven: true,
			why: "this row gives the planner's row a task of the change's generation alone: the change had a worker's entry before this one, so the retried role's start is not the change's first"},
	}
	pool := migratedPool(t)
	admission := quiet(t, 1)
	// One slot, taken, so the pass promotes none of these issues: each owes a start and would
	// otherwise take the slot, and its worker's start would leave the outbox.
	capFiller(t, pool, "LEGION-900", "LEGION-901")
	role := phase.RoleFor(phase.Implementing)
	for _, row := range rows {
		token := nextChangeMember(t, pool, row.root, row.key, phase.Implementing, supervise.StateRetired, "", row.given)
		if row.anotherRoleGiven {
			giveAnotherRoleATask(t, pool, row.key)
		}
		// The change's first start, as the gate's opening wrote it (workflow's firstStartAt): of
		// the entry the role's row stands on, carrying the task given for it, held for the slot,
		// and starting the working copy at the branch. The stop is marked after it, so it stood in
		// the outbox when the operator stopped the worker.
		place := branchStart(row.key)
		first := record.SuperviseRequest{Op: "start", Tree: row.root, Role: role, Generation: changeGeneration, Phase: phase.Implementing,
			Task: firstEntryTask(row.key), Entry: seededEntry, StartAt: &place}
		inTx(t, pool, func(tx pgx.Tx) {
			if err := workflow.StartOrOwe(context.Background(), tx, record.NewStore(), row.key, first, fixedNow); err != nil {
				t.Fatalf("owe %s the change's first start through the workflow's own writer: %v", row.key, err)
			}
		})
		markStopAfterTheRow(t, pool, row.key, token)
		if owed := owedStarts(t, pool, row.key); len(owed) != 1 {
			t.Fatalf("the starts %s owes before the pass = %+v, want the change's first start: the row's own premise", row.key, owed)
		}
	}

	tick(t, pool, admission, "tick")

	for _, row := range rows {
		if owed := owedStarts(t, pool, row.key); len(owed) != 0 {
			t.Fatalf("the starts %s owes after the pass = %+v, want none: the pass ends a start the stop of its worker outlived, which is the row's own premise", row.key, owed)
		}
		retry := intake.RestartPhase{Issue: row.key, Role: role}
		result, err := intake.ApplyFact(context.Background(), pool, "api", "retry-"+row.key, retry, admission.engine, admission)
		if err != nil || result.Refusal != nil {
			t.Fatalf("the operator's retry of %s's %s = %+v, %v; want it applied", row.key, retry.Role, result.Refusal, err)
		}
	}

	for _, row := range rows {
		t.Run(row.name, func(t *testing.T) {
			starts := taskedStarts(t, pool, row.key)
			if len(starts) != 1 || !strings.Contains(starts[0].Task, "the operator retried this phase's worker") ||
				starts[0].Entry != seededEntry || starts[0].Generation != changeGeneration {
				t.Fatalf("the worker starts of %s after the retry = %+v, want the one the retry wrote, of the entry %d its row names in generation %d",
					row.key, starts, seededEntry, changeGeneration)
			}
			got := starts[0].StartAt
			if !row.startsAtBranch {
				if got != nil {
					t.Fatalf("the retry's start of %s starts its working copy at %+v, want nowhere: %s", row.key, *got, row.why)
				}
				return
			}
			if want := branchStart(row.key); got == nil || *got != want {
				t.Fatalf("the retry's start of %s starts its working copy at %+v, want %+v: %s", row.key, got, want, row.why)
			}
		})
	}
}

// An admission pass that sends a claim behind its entry the work of the first worker entry of its
// issue's next change starts the worker's working copy at the issue's branch (record.StartAt), as
// the change's first start does.
//
// The claim the fixture holds was last given an entry of the generation before and holds a task of
// it alone, and the issue holds its slot with no start queued, so the pass's repair of a slot
// whose worker has no task sends the role the work its phases row names (workflow's
// SendOwedEntry). That entry is the change's first worker entry and the claim was never given it,
// so no start that named the branch ever reached the worker, and the working copy it would work on
// is the generation that merged.
func TestTheOwedFirstEntryOfANextChangeStartsAtTheBranch(t *testing.T) {
	const root, key = "LEGION-940", "LEGION-941"
	pool := migratedPool(t)
	token := nextChangeMember(t, pool, root, key, phase.Implementing, supervise.StateSuspended, supervise.SuspendedByDaemon, seededEntry-1)
	takeSlot(t, pool, key)
	putWorkerTask(t, pool, token, changeGeneration-1, phase.Implementing, true)
	if starts := taskedStarts(t, pool, key); len(starts) != 0 {
		t.Fatalf("the worker starts of %s before the pass = %+v, want none: the fixture's own premise", key, starts)
	}

	// The cap is the one slot the member holds, so the pass promotes nothing and the start it
	// writes is the repair's own.
	tick(t, pool, quiet(t, 1), "tick")

	starts := taskedStarts(t, pool, key)
	if len(starts) != 1 || starts[0].Task != firstEntryTask(key) || starts[0].Entry != seededEntry {
		t.Fatalf("the worker starts of %s after the pass = %+v, want the one the repair wrote, carrying the work %q of the entry %d its row names",
			key, starts, firstEntryTask(key), seededEntry)
	}
	if got, want := starts[0].StartAt, branchStart(key); got == nil || *got != want {
		t.Fatalf("the owed entry's start of %s starts its working copy at %+v, want %+v: no start that names the branch ever reached the claim", key, got, want)
	}
}
