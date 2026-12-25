package workflow

import (
	"context"
	"reflect"
	"testing"
	"time"

	"github.com/jackc/pgx/v5"

	"github.com/sjawhar/legion/daemon/internal/claim"
	"github.com/sjawhar/legion/daemon/internal/phase"
	"github.com/sjawhar/legion/daemon/internal/record"
)

// If this test fails because it is brittle, delete it.
func TestAnAdoptionQueuesTheOldTreesStopOfEachClaimItLeavesThere(t *testing.T) {
	t.Parallel()
	const queuedRoot, member, liveRoot = "LEGION-207", "LEGION-208", "LEGION-300"
	pool := migratedPool(t)
	now := time.Date(2026, 11, 18, 23, 0, 0, 0, time.UTC)
	engine := New(record.NewStore(), Config{Project: "LEGION", Linger: time.Hour, Clock: func() time.Time { return now }}, nil, testCore)
	root := liveRootOf(t, pool, liveRoot, 0)
	queued := record.Issue{Key: queuedRoot, Repo: "sjawhar/legion", DefaultBranch: "main", GitHubRepo: "sjawhar/legion",
		Tree: queuedRoot, Parent: &root.Key, Project: "LEGION", Title: "queued root", Phase: phase.Admitted,
		Generation: 1, Status: "todo", Rank: "S", HandedOver: true, LastDispatchSeq: 1}
	seedAt(t, pool, queued, phase.Admitted)
	parent := queuedRoot
	seedAt(t, pool, record.Issue{Key: member, Repo: "sjawhar/legion", DefaultBranch: "main", GitHubRepo: "sjawhar/legion", Tree: queuedRoot,
		Parent: &parent, Project: "LEGION", Title: "member", Phase: phase.Done, Generation: 3, Status: "done", Rank: "U", LastDispatchSeq: 1}, phase.Done)
	for _, seeded := range []struct {
		role        claim.Role
		tree, state string
	}{
		{claim.RoleTester, queuedRoot, "working"},
		{claim.RoleArchitect, queuedRoot, "queued"},
		{claim.RoleImplementer, queuedRoot, "failed"},
		{claim.RoleReviewer, "LEGION-999", "ready"},
	} {
		token, err := claim.NewToken("legion", member, seeded.role)
		if err != nil {
			t.Fatal(err)
		}
		if _, err := pool.Exec(t.Context(), `insert into claims (token, project, tree, issue, role, generation, session, session_file,
			state, launch_failures, prompt_failures, prompt_retires, uncertain_streak)
			values ($1, 'legion', $2, $3, $4, 3, 'ses', '/sessions/ses.jsonl', $5, 0, 0, 0, 0)`,
			string(token), seeded.tree, member, string(seeded.role), seeded.state); err != nil {
			t.Fatalf("seed the %s claim of %s: %v", seeded.role, member, err)
		}
	}

	applyInTx(t, pool, engine, func(ctx context.Context, tx pgx.Tx) error {
		return engine.Adopt(ctx, tx, queued, root)
	})
	if got := issueRecord(t, pool, member); got.Tree != liveRoot || got.Generation != 4 {
		t.Fatalf("the adopted member stands in tree %s at generation %d, want %s at generation 4", got.Tree, got.Generation, liveRoot)
	}

	rows := issueOutboxOf(t, pool, member, "supervise")
	got := make([]record.SuperviseRequest, 0, len(rows))
	for _, row := range rows {
		got = append(got, decodeSupervise(t, row))
	}
	reason := member + " left tree " + queuedRoot
	want := []record.SuperviseRequest{
		{Op: "end_session", Tree: queuedRoot, Role: claim.RoleArchitect, Generation: 3, Reason: reason},
		{Op: "end_session", Tree: queuedRoot, Role: claim.RoleImplementer, Generation: 3, Reason: reason},
		{Op: "end_session", Tree: queuedRoot, Role: claim.RoleReviewer, Generation: 3, Reason: reason},
		{Op: "end_session", Tree: queuedRoot, Role: claim.RoleTester, Generation: 3, Reason: reason},
		{Op: "end_session", Tree: queuedRoot, Role: claim.RolePlanner, Generation: 3, Reason: reason},
		{Op: "end_session", Tree: queuedRoot, Role: claim.RoleMerger, Generation: 3, Reason: reason},
	}
	if !reflect.DeepEqual(got, want) {
		t.Fatalf("the adoption queued supervise rows %+v for %s; want the old tree's suspend of every stored claim, the reviewer already in another tree included, and of each other role: %+v",
			got, member, want)
	}
}
