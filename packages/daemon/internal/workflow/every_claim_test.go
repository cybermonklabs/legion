package workflow

import (
	"context"
	"encoding/json"
	"slices"
	"testing"

	"github.com/jackc/pgx/v5"

	"github.com/sjawhar/legion/daemon/internal/claim"
	"github.com/sjawhar/legion/daemon/internal/phase"
	"github.com/sjawhar/legion/daemon/internal/record"
	"github.com/sjawhar/legion/daemon/internal/record/recordtest"
)

// An issue can hold two stored claims of one role: `…-implementer` works the tester's step in the
// claim it started as implementer, and the tester's own claim, `…-tester`, which ran and was
// stopped, still holds its own. A walk over every claim of the issue queues one row for each
// stored claim with its stored role, where rows by role queued one for the tester and none that
// stands for `…-implementer` as the tester's step's worker. A row names its claim only where it
// is not its role's own token: the row of `…-implementer` names it, and the row of `…-tester`
// carries no `claim` key and reads back as the tester's own token (record.SuperviseRequest.ClaimOf).
// Each role whose step's claim is none of those gets one row for that claim, named only where it
// is not the role's own token, which reaches a claim that comes up after the walk. A walk that
// leaves out the claim the production check's own close reaches, which names that check's role,
// leaves it out by name and by role: the leave hands it the claim of the worker on the role's step
// (RoleWorker, the claim of its open run), here `…-implementer`. The test proves which rows are
// queued and what each reads back as, the claim the executor acts on.
func TestEveryClaimWritesARowForEachStoredClaim(t *testing.T) {
	t.Parallel()
	ctx := context.Background()
	pool := migratedPool(t)
	store := record.NewStore()
	engine := New(store, Config{Project: "LEGION"}, nil, testCore)
	issue := record.Issue{Key: "LEGION-208", Repo: "acme/widgets", DefaultBranch: "main", GitHubRepo: "acme/widgets", Project: "LEGION",
		Title: "Workflow", Tree: "LEGION-208", Phase: phase.Reviewing, Generation: 1, Status: "needs_review", Rank: "U", LastDispatchSeq: 1}
	const keyed, fresh claim.Token = "legion-legion-legion-208-implementer", "legion-legion-legion-208-tester"
	for _, seed := range []struct {
		token claim.Token
		state string
	}{{keyed, "idle"}, {fresh, "queued"}} {
		if _, err := pool.Exec(ctx, `insert into claims (token, project, tree, issue, role, generation, session, session_file,
			state, launch_failures, prompt_failures, prompt_retires, uncertain_streak)
			values ($1, 'legion', $2, $3, 'tester', 1, '', '', $4, 0, 0, 0, 0)`, string(seed.token), issue.Tree, issue.Key, seed.state); err != nil {
			t.Fatalf("seed the claim %s: %v", seed.token, err)
		}
	}
	if err := pgx.BeginFunc(ctx, pool, func(tx pgx.Tx) error {
		if err := recordtest.WriteIssue(ctx, tx, store, issue); err != nil {
			return err
		}
		return store.PutPhase(ctx, tx, record.PhaseRow{Issue: issue.Key, Role: claim.RoleTester, Claim: keyed, StepTask: "a", StepPlace: 2})
	}); err != nil {
		t.Fatalf("write the tester's phases row: %v", err)
	}
	seedStepRun(t, pool, issue.Key, issue.Generation, []claim.Role{claim.RoleImplementer, claim.RoleTester}, 2, keyed)
	// The tester's run of its step raised entry 1 (record.RunEntry).
	seedEntry(t, pool, issue.Key, claim.RoleTester, record.RunEntry{Entry: 1}, stepClock)
	walk := func(op record.SuperviseOp, except ...claim.Token) []everyClaimRow {
		t.Helper()
		if _, err := pool.Exec(ctx, `delete from outbox where issue = $1`, issue.Key); err != nil {
			t.Fatal(err)
		}
		if err := pgx.BeginFunc(ctx, pool, func(tx pgx.Tx) error {
			return engine.everyClaim(ctx, tx, issue, op, "the issue is done", except...)
		}); err != nil {
			t.Fatalf("walk every claim of %s: %v", issue.Key, err)
		}
		var rows []everyClaimRow
		for _, request := range superviseRowsOf(t, pool, issue.Key, string(op)) {
			rows = append(rows, everyClaimRow{role: request.Role, claim: request.Claim})
		}
		return rows
	}
	others := []everyClaimRow{{role: claim.RoleArchitect}, {role: claim.RolePlanner}, {role: claim.RoleReviewer}, {role: claim.RoleMerger}}

	want := append([]everyClaimRow{{claim.RoleTester, keyed}, {role: claim.RoleTester}}, others...)
	if got := walk("issue_close"); !slices.Equal(got, want) {
		t.Fatalf("the issue's close wrote %+v, want %+v: one row for each stored claim, naming it where it is not its role's own, and one for each other role", got, want)
	}
	// Each row as encoded: whether it carries the `claim` key, and the claim it reads back as.
	type encodedRow struct {
		role    claim.Role
		carried bool
		reads   claim.Token
	}
	own := func(role claim.Role) claim.Token { return claim.Token(treeRoleToken(t, issue.Key, role)) }
	wantEncoded := []encodedRow{{claim.RoleTester, true, keyed}, {claim.RoleTester, false, fresh}}
	for _, row := range others {
		wantEncoded = append(wantEncoded, encodedRow{row.role, false, own(row.role)})
	}
	var encoded []encodedRow
	for _, row := range issueOutboxOf(t, pool, issue.Key, "supervise") {
		var keys map[string]json.RawMessage
		if err := json.Unmarshal(row.payload, &keys); err != nil {
			t.Fatalf("read the keys of supervise row %d: %v", row.id, err)
		}
		_, carried := keys["claim"]
		decoded, unreadable := record.DecodeOutboxPayload(record.OutboxRow{ID: row.id, Kind: record.OutboxKindSupervise, Issue: issue.Key, Payload: row.payload})
		if unreadable != nil {
			t.Fatalf("decode supervise row %d: %v", row.id, unreadable)
		}
		request := decoded.(record.SuperviseRequest)
		reads, err := request.ClaimOf("legion", issue.Key)
		if err != nil {
			t.Fatalf("read the claim of supervise row %d: %v", row.id, err)
		}
		encoded = append(encoded, encodedRow{request.Role, carried, reads})
	}
	if !slices.Equal(encoded, wantEncoded) {
		t.Fatalf("the close's rows carry and read back %+v, want %+v: the `claim` key only where the claim is not its role's own token", encoded, wantEncoded)
	}
	want = append([]everyClaimRow{{role: claim.RoleTester}}, others...)
	if got := walk("end_session", keyed); !slices.Equal(got, want) {
		t.Fatalf("the walk that leaves out the check's role wrote %+v, want %+v: the claim that role's close reaches left out, by name and by role", got, want)
	}
}

// A role whose step's worker is no stored claim gets one row for that worker, a claim that comes
// up after the walk: here the open run of the tester's step is under the claim of key a's agent,
// `…-a`, which holds no stored claim yet. The row names it, since it is not the tester's own token,
// and reads back as it (record.SuperviseRequest.ClaimOf). A row naming none would reach the
// tester's own token, which works no step, and leave the agent's claim running once it comes up.
func TestEveryClaimNamesTheWorkerOfARoleThatNoStoredClaimIs(t *testing.T) {
	t.Parallel()
	ctx := context.Background()
	pool := migratedPool(t)
	store := record.NewStore()
	engine := New(store, Config{Project: "LEGION"}, nil, testCore)
	issue := record.Issue{Key: "LEGION-208", Repo: "acme/widgets", DefaultBranch: "main", GitHubRepo: "acme/widgets", Project: "LEGION",
		Title: "Workflow", Tree: "LEGION-208", Phase: phase.Testing, Generation: 1, Status: "testing", Rank: "U", LastDispatchSeq: 1}
	const agent claim.Token = "legion-legion-legion-208-a"
	if err := pgx.BeginFunc(ctx, pool, func(tx pgx.Tx) error { return recordtest.WriteIssue(ctx, tx, store, issue) }); err != nil {
		t.Fatalf("write %s: %v", issue.Key, err)
	}
	seedStepRun(t, pool, issue.Key, issue.Generation, []claim.Role{claim.RoleImplementer, claim.RoleTester}, 2, agent)
	// The tester's run of its step raised entry 1 (record.RunEntry), under the run's claim.
	seedEntry(t, pool, issue.Key, claim.RoleTester, record.RunEntry{Entry: 1}, stepClock)
	if err := pgx.BeginFunc(ctx, pool, func(tx pgx.Tx) error {
		return engine.everyClaim(ctx, tx, issue, "issue_close", "the issue is done")
	}); err != nil {
		t.Fatalf("walk every claim of %s: %v", issue.Key, err)
	}
	var testers []record.SuperviseRequest
	for _, request := range superviseRowsOf(t, pool, issue.Key, "issue_close") {
		if request.Role == claim.RoleTester {
			testers = append(testers, request)
		}
	}
	if len(testers) != 1 || testers[0].Claim != agent {
		t.Fatalf("the close's rows of the tester = %+v, want one naming the claim its step's worker is, %s", testers, agent)
	}
	if reads, err := testers[0].ClaimOf("legion", issue.Key); err != nil || reads != agent {
		t.Fatalf("the tester's row reads back as %s (%v), want %s", reads, err, agent)
	}
}
