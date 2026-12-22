package workflow

import (
	"context"
	"reflect"
	"testing"
	"time"

	"github.com/jackc/pgx/v5"

	"github.com/sjawhar/legion/daemon/internal/claim"
	"github.com/sjawhar/legion/daemon/internal/intake"
	"github.com/sjawhar/legion/daemon/internal/phase"
	"github.com/sjawhar/legion/daemon/internal/record"
)

// An adoption moves a member of a closed tree into a live one. The move queues the old tree's
// suspend of every stored claim of the member at its old generation, one row for each claim
// (everyClaim), whatever tree or state it holds — at work, its session ended and kept (queued), or
// failed, a claim that never holds its role again (record.ClaimEnded) — first in the order of their
// tokens, and one row for each role whose step's claim is none of those, which reaches a claim that
// comes up after the move. Each stored claim here is its role's own token, so no row names a claim:
// a row of a role's own claim carries none (record.SuperviseClaimNamed). The outbox decides whether
// each claim still stands in that tree when its row runs.
func TestAnAdoptionQueuesTheOldTreesStopOfEachClaimItLeavesThere(t *testing.T) {
	t.Parallel()
	const closedRoot, member, liveRoot = "LEGION-207", "LEGION-208", "LEGION-300"
	pool := migratedPool(t)
	now := time.Date(2026, 11, 18, 23, 0, 0, 0, time.UTC)
	engine := New(record.NewStore(), Config{Project: "LEGION", Linger: time.Hour, Clock: func() time.Time { return now }}, nil, testCore)
	parent := closedRoot
	seedAt(t, pool, record.Issue{Key: closedRoot, Repo: "sjawhar/legion", DefaultBranch: "main", GitHubRepo: "sjawhar/legion", Tree: closedRoot,
		Project: "LEGION", Title: "closed root", Phase: phase.Done, Generation: 1, Status: "done", Rank: "S", LastDispatchSeq: 1}, phase.Done)
	seedAt(t, pool, record.Issue{Key: member, Repo: "sjawhar/legion", DefaultBranch: "main", GitHubRepo: "sjawhar/legion", Tree: closedRoot,
		Parent: &parent, Project: "LEGION", Title: "member", Phase: phase.Done, Generation: 3, Status: "done", Rank: "U", LastDispatchSeq: 1}, phase.Done)
	root := liveRootOf(t, pool, liveRoot, 0)
	for _, seeded := range []struct {
		role        claim.Role
		tree, state string
	}{
		{claim.RoleTester, closedRoot, "working"},
		{claim.RoleArchitect, closedRoot, "queued"},
		{claim.RoleImplementer, closedRoot, "failed"},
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

	stored := issueRecord(t, pool, member)
	applyInTx(t, pool, engine, func(ctx context.Context, tx pgx.Tx) error {
		return engine.AdoptMember(ctx, tx, *stored, root, intake.AdoptedChild{Issue: member, Parent: liveRoot, Status: "done"})
	})
	if got := issueRecord(t, pool, member); got.Tree != liveRoot || got.Generation != 4 {
		t.Fatalf("the adopted member stands in tree %s at generation %d, want %s at generation 4", got.Tree, got.Generation, liveRoot)
	}

	rows := issueOutboxOf(t, pool, member, "supervise")
	got := make([]record.SuperviseRequest, 0, len(rows))
	for _, row := range rows {
		got = append(got, decodeSupervise(t, row))
	}
	reason := member + " left tree " + closedRoot
	want := []record.SuperviseRequest{
		{Op: "end_session", Tree: closedRoot, Role: claim.RoleArchitect, Generation: 3, Reason: reason},
		{Op: "end_session", Tree: closedRoot, Role: claim.RoleImplementer, Generation: 3, Reason: reason},
		{Op: "end_session", Tree: closedRoot, Role: claim.RoleReviewer, Generation: 3, Reason: reason},
		{Op: "end_session", Tree: closedRoot, Role: claim.RoleTester, Generation: 3, Reason: reason},
		{Op: "end_session", Tree: closedRoot, Role: claim.RolePlanner, Generation: 3, Reason: reason},
		{Op: "end_session", Tree: closedRoot, Role: claim.RoleMerger, Generation: 3, Reason: reason},
	}
	if !reflect.DeepEqual(got, want) {
		t.Fatalf("the adoption queued supervise rows %+v for %s; want the old tree's suspend of every stored claim, the reviewer already in another tree included, and of each other role: %+v",
			got, member, want)
	}
}
