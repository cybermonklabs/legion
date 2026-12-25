package admit

import (
	"context"
	"testing"

	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgxpool"

	"github.com/sjawhar/legion/daemon/internal/claim"
	"github.com/sjawhar/legion/daemon/internal/intake"
	"github.com/sjawhar/legion/daemon/internal/phase"
	"github.com/sjawhar/legion/daemon/internal/record"
	"github.com/sjawhar/legion/daemon/internal/record/recordtest"
	"github.com/sjawhar/legion/daemon/internal/supervise"
	"github.com/sjawhar/legion/daemon/internal/testpg"
)

const changeGeneration = 2

const changeBase = "release"

func firstEntryTask(key string) string { return "Take on the next change of " + key + "." }

func laterEntryTask(key string) string {
	return "Fix what the review of " + key + "'s next change found."
}

func branchStart(key string) record.StartAt {
	return record.StartAt{Bookmark: claim.IssueBranch(key), Base: changeBase}
}

func nextChangeRecord(t *testing.T, pool *pgxpool.Pool, key string, role claim.Role, token claim.Token) {
	t.Helper()
	recorded := issue(t, pool, key)
	recorded.NextChange, recorded.NextChanges = changeGeneration, 1
	putIssue(t, pool, recorded)
	inTx(t, pool, func(tx pgx.Tx) {
		ctx := context.Background()
		store := record.NewStore()
		if err := store.PutNextChangeStart(ctx, tx, key, record.Merge{Number: 41, Base: changeBase}); err != nil {
			t.Fatalf("record the merge %s's next change starts from: %v", key, err)
		}
		if written, err := store.PutMergeSnapshot(ctx, tx, key, record.Merge{Number: 41, Base: changeBase, Repo: "acme/widgets"}); err != nil || !written {
			t.Fatalf("record the merge %s's next change follows = %t, %v; want it written", key, written, err)
		}
		if err := store.PutPhase(ctx, tx, record.PhaseRow{Issue: key, Role: role, Claim: token}); err != nil {
			t.Fatalf("record the %s's phases row of %s: %v", role, key, err)
		}
	})
	seedEntryRun(t, pool, key, role, record.RunEntry{Entry: seededEntry, Task: firstEntryTask(key), Given: firstEntryTask(key)}, fixedNow)
	if got := issue(t, pool, key); !record.OnNextChange(got) || got.Generation != changeGeneration || got.Merge.Base != changeBase ||
		got.NextChangeStart.Base != changeBase {
		t.Fatalf("%s stands on next change %d of generation %d with the merge base %q and the start merge base %q, want its next change %d open from %s: the fixture's own premise",
			key, got.NextChange, got.Generation, got.Merge.Base, got.NextChangeStart.Base, changeGeneration, changeBase)
	}
}

func nextChangeMember(t *testing.T, pool *pgxpool.Pool, root, key string, stands phase.Phase, state supervise.ClaimState,
	by supervise.SuspendSource, given int64,
) claim.Token {
	t.Helper()
	seedTreeAndMember(t, pool, root, key, stands, changeGeneration, false)
	role := recordtest.LineRole(stands)
	token := putWorkerClaim(t, pool, root, key, role, changeGeneration, state, by)
	nextChangeRecord(t, pool, key, role, token)
	if given != 0 {
		markGivenEntry(t, pool, token, given)
	}
	return token
}

func nextChangeParent(t *testing.T, pool *pgxpool.Pool, key string, stands phase.Phase, slotted bool) {
	t.Helper()
	spSeedParent(t, pool, key, stands, slotted, func(issue *record.Issue) {
		issue.Generation, issue.TreeGeneration = changeGeneration, 1
	})
	nextChangeRecord(t, pool, key, recordtest.LineRole(stands), "")
}

func laterEntry(t *testing.T, pool *pgxpool.Pool, key string, role claim.Role, token claim.Token) {
	t.Helper()
	spSeedPhase(t, pool, record.PhaseRow{Issue: key, Role: role, Claim: token})
	seedEntryRun(t, pool, key, role, record.RunEntry{Entry: seededEntry + 1, Task: laterEntryTask(key), Given: laterEntryTask(key), MovedBack: true}, fixedNow)
}

func taskedStarts(t *testing.T, pool *pgxpool.Pool, key string) []record.SuperviseRequest {
	t.Helper()
	var starts []record.SuperviseRequest
	for _, request := range pwPayloads[record.SuperviseRequest](t, pool, key) {
		if request.Op == "start" && request.Task != "" {
			starts = append(starts, request)
		}
	}
	return starts
}

func TestTheOwedFirstEntryOfANextChangeStartsAtTheBranch(t *testing.T) {
	t.Parallel()
	const root, key = "LEGION-940", "LEGION-941"
	pool := migratedPool(t)
	token := nextChangeMember(t, pool, root, key, phase.Implementing, supervise.StateSuspended, supervise.SuspendedByDaemon, seededEntry-1)
	takeSlot(t, pool, key)
	putWorkerTask(t, pool, token, changeGeneration-1, phase.Implementing, true)
	if starts := taskedStarts(t, pool, key); len(starts) != 0 {
		t.Fatalf("the worker starts of %s before the pass = %+v, want none: the fixture's own premise", key, starts)
	}

	tick(t, pool, quiet(t, 1), "tick")

	starts := taskedStarts(t, pool, key)
	if len(starts) != 1 || starts[0].Task != firstEntryTask(key) || starts[0].Entry != seededEntry {
		t.Fatalf("the worker starts of %s after the pass = %+v, want the one the repair wrote, carrying the work %q of the entry %d its run stands on",
			key, starts, firstEntryTask(key), seededEntry)
	}
	if got, want := starts[0].StartAt, branchStart(key); got == nil || *got != want {
		t.Fatalf("the owed entry's start of %s starts its working copy at %+v, want %+v: no start that names the branch ever reached the claim", key, got, want)
	}
}

func TestALaterEntryOfTheSameRoleStartsAtTheBranchToo(t *testing.T) {
	t.Parallel()
	rows := []struct {
		name      string
		root, key string
		retried   bool
	}{
		{name: "an admission pass's send of the entry", root: "LEGION-950", key: "LEGION-951"},
		{name: "the operator's retry of the entry", root: "LEGION-960", key: "LEGION-961", retried: true},
	}
	pool := migratedPool(t)
	admission := quiet(t, 1)
	role := recordtest.LineRole(phase.Implementing)
	for _, row := range rows {
		state, by := supervise.StateSuspended, supervise.SuspendedByDaemon
		if row.retried {
			state, by = supervise.StateRetired, ""
		}
		token := nextChangeMember(t, pool, row.root, row.key, phase.Implementing, state, by, seededEntry)
		putWorkerTask(t, pool, token, changeGeneration, phase.Implementing, true)
		laterEntry(t, pool, row.key, role, token)
		if !row.retried {
			takeSlot(t, pool, row.key)
		}
		if starts := taskedStarts(t, pool, row.key); len(starts) != 0 {
			t.Fatalf("the worker starts of %s before the pass = %+v, want none: the row's own premise", row.key, starts)
		}
	}

	tick(t, pool, admission, "tick")

	for _, row := range rows {
		if !row.retried {
			continue
		}
		retry := intake.RestartPhase{Issue: row.key, Role: role}
		result, err := intake.ApplyFact(context.Background(), testpg.ForProject(pool), "api", "retry-"+row.key, retry, admission.engine, admission)
		if err != nil || result.Refusal != nil {
			t.Fatalf("the operator's retry of %s's %s = %+v, %v; want it applied", row.key, retry.Role, result.Refusal, err)
		}
		settleOwedPasses(t, pool, admission)
	}

	for _, row := range rows {
		t.Run(row.name, func(t *testing.T) {
			starts := taskedStarts(t, pool, row.key)
			if len(starts) != 1 || starts[0].Entry != seededEntry+1 || starts[0].Generation != changeGeneration ||
				starts[0].ResendEntry != row.retried {
				t.Fatalf("the worker starts of %s = %+v, want one of the second entry %d in generation %d, a resend %t",
					row.key, starts, seededEntry+1, changeGeneration, row.retried)
			}
			if !row.retried && starts[0].Task != laterEntryTask(row.key) {
				t.Fatalf("the send's start of %s carries %q, want the work %q of the entry its run stands on", row.key, starts[0].Task, laterEntryTask(row.key))
			}
			if got, want := starts[0].StartAt, branchStart(row.key); got == nil || *got != want {
				t.Fatalf("the start of %s's second entry starts its working copy at %+v, want %+v: every start of the change on the issue's own branch names the branch",
					row.key, got, want)
			}
		})
	}
}
