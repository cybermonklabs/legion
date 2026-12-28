package admit

import (
	"context"
	"reflect"
	"testing"

	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgxpool"

	"github.com/cybermonklabs/legion/packages/daemon/internal/claim"
	"github.com/cybermonklabs/legion/packages/daemon/internal/phase"
	"github.com/cybermonklabs/legion/packages/daemon/internal/record"
	"github.com/cybermonklabs/legion/packages/daemon/internal/supervise"
	"github.com/cybermonklabs/legion/packages/daemon/internal/workflow"
)

type releaseFenceRow struct {
	name       string
	root, key  string
	generation uint64
	lingers    bool
	status     string
	released   bool
	started    bool
	why        string
}

func markReleaseStopped(t *testing.T, pool *pgxpool.Pool, token claim.Token) {
	t.Helper()
	if _, err := pool.Exec(context.Background(), `update claims set state = $2, release_stopped = true where token = $1`,
		string(token), string(supervise.StateQueued)); err != nil {
		t.Fatalf("mark the claim %s stopped by the project release: %v", token, err)
	}
}

func seedReleaseFenceRow(t *testing.T, pool *pgxpool.Pool, row releaseFenceRow) {
	t.Helper()
	seedTreeAndMember(t, pool, row.root, row.key, phase.Testing, row.generation, row.lingers)
	member := issue(t, pool, row.key)
	member.Phase, member.Hold = phase.Held, &record.Hold{From: phase.Testing, Reason: record.HoldTaskStopped}
	if row.status != "" {
		member.Status, member.DispatchStatus = row.status, row.status
	}
	putIssue(t, pool, member)
	tester := putWorkerClaim(t, pool, row.root, row.key, claim.RoleTester, 1, supervise.StateQueued)
	if row.released {
		markReleaseStopped(t, pool, tester)
	}
	inTx(t, pool, func(tx pgx.Tx) {
		if err := workflow.StartOrOwe(context.Background(), tx, record.NewStore(), row.key, record.SuperviseRequest{Op: "start",
			Tree: row.root, Role: claim.RoleTester, Generation: 1, Phase: phase.Testing, Task: "Test the change at its head.",
			Entry: seededEntry}, fixedNow); err != nil {
			t.Fatalf("owe %s its tester's start through the workflow's own writer: %v", row.key, err)
		}
	})
	if owed := owedStarts(t, pool, row.key); len(owed) != 1 {
		t.Fatalf("the starts %s owes before the pass = %+v, want the one its fixture wrote: the row's own premise", row.key, owed)
	}
}

func startRequests(t *testing.T, pool *pgxpool.Pool, issue string) []record.SuperviseRequest {
	t.Helper()
	var starts []record.SuperviseRequest
	inTx(t, pool, func(tx pgx.Tx) {
		rows, err := tx.Query(context.Background(), `select payload from outbox
			where issue = $1 and kind = 'supervise' and payload->>'op' = 'start' order by id`, issue)
		if err != nil {
			t.Fatalf("list the starts of %s: %v", issue, err)
		}
		payloads, err := pgx.CollectRows(rows, pgx.RowTo[[]byte])
		if err != nil {
			t.Fatalf("read the starts of %s: %v", issue, err)
		}
		for _, payload := range payloads {
			decoded, err := record.DecodeOutboxPayload(record.OutboxRow{Kind: record.OutboxKindSupervise, Issue: issue, Payload: payload})
			if err != nil {
				t.Fatalf("decode a start of %s: %v", issue, err)
			}
			request, ok := decoded.(record.SuperviseRequest)
			if !ok {
				t.Fatalf("a start of %s decodes to %T", issue, decoded)
			}
			starts = append(starts, request)
		}
	})
	return starts
}

func TestAHeldStartWhosePhaseOrGenerationTheIssueLeftStillStartsTheClaimTheProjectReleaseStopped(t *testing.T) {
	t.Parallel()
	rows := []releaseFenceRow{
		{name: "a tester the project release stopped", root: "LEGION-910", key: "LEGION-911", generation: 1,
			released: true, started: true,
			why: "the held start was the stopped tester's one start, which the outbox's phase fence would have run as a start with no task"},
		{name: "a tester whose session the daemon ended", root: "LEGION-920", key: "LEGION-921", generation: 1,
			why: "this row changes the claim's release mark alone: the outbox's phase fence finishes the start of a claim no project release stopped"},
		{name: "a tester of a tree that lingers", root: "LEGION-930", key: "LEGION-931", generation: 1, lingers: true,
			released: true,
			why:      "this row changes the root's own record alone, to the one a park left: the boot leaves a lingering tree's claims to the first run after its re-admission, which starts every role of a mid-phase member (returnOwedMembers)"},
		{name: "a tester of an issue that left the workflow", root: "LEGION-940", key: "LEGION-941", generation: 1, status: "backlog",
			released: true,
			why:      "this row changes the member's status alone: the boot leaves the claims of an issue out of the workflow to its close, and the outbox starts nothing for such an issue"},
		{name: "a tester's start of an earlier generation", root: "LEGION-950", key: "LEGION-951", generation: 2,
			released: true, started: true,
			why: "this row changes the member's generation alone: a next change left the stopped tester's start of the generation before it its one start, which the outbox's generation fence would have run as a start with no task"},
		{name: "a tester's start of an earlier generation, of a tree that lingers", root: "LEGION-980", key: "LEGION-981", generation: 2,
			lingers: true, released: true,
			why: "this row changes the root's own record alone, to the one a park left: the boot leaves a lingering tree's claims to its re-admission, whatever the row's generation"},
		{name: "a tester's start of an earlier generation, whose session the daemon ended", root: "LEGION-990", key: "LEGION-991",
			generation: 2,
			why:        "this row changes the claim's release mark alone: the outbox's generation fence finishes the start of a claim no project release stopped"},
	}
	pool := migratedPool(t)
	capFiller(t, pool, "LEGION-900", "LEGION-901")
	for _, row := range rows {
		seedReleaseFenceRow(t, pool, row)
	}
	tick(t, pool, quiet(t, 1), "tick")

	for _, row := range rows {
		t.Run(row.name, func(t *testing.T) {
			if owed := owedStarts(t, pool, row.key); len(owed) != 0 {
				t.Fatalf("the starts %s owes after the pass = %+v, want none: the repair ends a held start whose phase or generation the issue has left", row.key, owed)
			}
			starts := startRequests(t, pool, row.key)
			if !row.started {
				if len(starts) != 0 {
					t.Fatalf("the starts of %s after the pass = %+v, want none: %s", row.key, starts, row.why)
				}
				return
			}
			want := record.ReleaseStoppedStart(row.root, claim.RoleTester, "", row.generation)
			if len(starts) != 1 || !reflect.DeepEqual(starts[0], want) {
				t.Fatalf("the starts of %s after the pass = %+v, want the one start %+v, resumed by rule and naming no phase, task, entry or slot mark: %s",
					row.key, starts, want, row.why)
			}
			if got := startsOf(t, pool, row.key); len(got) != 1 || !got[0].claimable {
				t.Fatalf("the starts of %s after the pass = %+v, want the tester's start claimable now: it waits for no slot", row.key, got)
			}
		})
	}
}

func TestAHeldStartOfAKeyedAgentWhosePhaseLeftNamesThatClaim(t *testing.T) {
	t.Parallel()
	pool := migratedPool(t)
	const root, key = "LEGION-960", "LEGION-961"
	capFiller(t, pool, "LEGION-900", "LEGION-901")
	seedTreeAndMember(t, pool, root, key, phase.Testing, 1, false)
	member := issue(t, pool, key)
	member.Phase, member.Hold = phase.Held, &record.Hold{From: phase.Testing, Reason: record.HoldTaskStopped}
	putIssue(t, pool, member)
	worker := agentToken(t, key, "worker-a")
	seedStoredClaim(t, pool, root, key, worker, claim.RoleImplementer, string(supervise.StateQueued))
	markReleaseStopped(t, pool, worker)
	inTx(t, pool, func(tx pgx.Tx) {
		if err := record.NewStore().PutPhase(context.Background(), tx,
			record.PhaseRow{Issue: key, Role: claim.RoleTester, Claim: worker, StepTask: "a", StepPlace: 2, Entry: seededEntry}); err != nil {
			t.Fatalf("seed the tester's row: %v", err)
		}
		if err := workflow.StartOrOwe(context.Background(), tx, record.NewStore(), key, record.SuperviseRequest{Op: "start",
			Tree: root, Role: claim.RoleTester, Claim: worker, Generation: 1, Phase: phase.Testing, Task: "Test the change at its head.",
			Entry: seededEntry}, fixedNow); err != nil {
			t.Fatalf("owe %s its tester's start: %v", key, err)
		}
	})
	tick(t, pool, quiet(t, 1), "tick")

	starts := startRequests(t, pool, key)
	want := record.ReleaseStoppedStart(root, claim.RoleTester, worker, 1)
	if len(starts) != 1 || !reflect.DeepEqual(starts[0], want) {
		t.Fatalf("the starts of %s after the pass = %+v, want %+v", key, starts, want)
	}
}

func TestAHeldStartThatNamesNoClaimStartsItsRolesOwnClaimBesideAKeyedWorker(t *testing.T) {
	t.Parallel()
	pool := migratedPool(t)
	const root, key = "LEGION-970", "LEGION-971"
	capFiller(t, pool, "LEGION-900", "LEGION-901")
	seedTreeAndMember(t, pool, root, key, phase.Testing, 1, false)
	member := issue(t, pool, key)
	member.Phase, member.Hold = phase.Held, &record.Hold{From: phase.Testing, Reason: record.HoldTaskStopped}
	putIssue(t, pool, member)
	tester := putWorkerClaim(t, pool, root, key, claim.RoleTester, 1, supervise.StateQueued)
	markReleaseStopped(t, pool, tester)
	worker := agentToken(t, key, "worker-a")
	seedStoredClaim(t, pool, root, key, worker, claim.RoleImplementer, string(supervise.StateQueued))
	markReleaseStopped(t, pool, worker)
	inTx(t, pool, func(tx pgx.Tx) {
		if err := record.NewStore().PutPhase(context.Background(), tx,
			record.PhaseRow{Issue: key, Role: claim.RoleTester, Claim: worker, StepTask: "a", StepPlace: 2, Entry: seededEntry}); err != nil {
			t.Fatalf("seed the tester's row: %v", err)
		}
		if err := workflow.StartOrOwe(context.Background(), tx, record.NewStore(), key, record.SuperviseRequest{Op: "start",
			Tree: root, Role: claim.RoleTester, Generation: 1, Phase: phase.Testing, Task: "Test the change at its head.",
			Entry: seededEntry}, fixedNow); err != nil {
			t.Fatalf("owe %s its tester's start: %v", key, err)
		}
	})
	tick(t, pool, quiet(t, 1), "tick")

	starts := startRequests(t, pool, key)
	want := record.ReleaseStoppedStart(root, claim.RoleTester, "", 1)
	if len(starts) != 1 || !reflect.DeepEqual(starts[0], want) {
		t.Fatalf("the starts of %s after the pass = %+v, want %+v: the held start names no claim, so it stands for the tester's own", key, starts, want)
	}
}
