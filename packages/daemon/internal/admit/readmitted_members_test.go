package admit

import (
	"context"
	"log/slog"
	"reflect"
	"strings"
	"testing"

	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgxpool"

	"github.com/sjawhar/legion/daemon/internal/claim"
	"github.com/sjawhar/legion/daemon/internal/intake"
	"github.com/sjawhar/legion/daemon/internal/phase"
	"github.com/sjawhar/legion/daemon/internal/record"
)

const (
	rmRoot         = "LEGION-300"
	rmImplementing = "LEGION-301"
	rmMerging      = "LEGION-302"
	rmAccepting    = "LEGION-303"
	rmReopened     = "LEGION-304"
	rmAdmitted     = "LEGION-305"
	rmActive       = "LEGION-750"
)

var rmMembers = []string{rmImplementing, rmMerging, rmAccepting, rmReopened}

func putClaimRow(t *testing.T, pool *pgxpool.Pool, root, key string, token claim.Token, role claim.Role, generation int, state string) {
	t.Helper()
	project, err := claim.ProjectToken(testProject)
	if err != nil {
		t.Fatal(err)
	}
	if token == "" {
		if token, err = claim.NewToken(project, key, role); err != nil {
			t.Fatal(err)
		}
	}
	inTx(t, pool, func(tx pgx.Tx) {
		if _, err := tx.Exec(context.Background(), `insert into claims (token, project, tree, issue, role, generation, session, session_file, state,
			serving_generation, launch_failures, prompt_failures, prompt_retires, uncertain_streak)
			values ($1, $2, $3, $4, $5, $6, 'ses', '/sessions/ses.jsonl', $7, $6, 0, 0, 0, 0) on conflict (token) do nothing`,
			string(token), project, root, key, string(role), generation, state); err != nil {
			t.Fatalf("seed the %s of %s: %v", role, key, err)
		}
	})
}

func runningTree(t *testing.T, pool *pgxpool.Pool, cleaned bool) {
	t.Helper()
	seedSlottedInPhase(t, pool, testProject, rmRoot, "B", phase.Admitted, func(root *record.Issue) {
		root.Title, root.DispatchStatus, root.LastDispatchSeq = "root", "in_progress", 1
	})
	openRootGate(t, pool)
	seedWaiting(t, pool, rmActive, "A")
	midPhaseChild(t, pool, rmRoot, rmImplementing, phase.Implementing, "in_progress")
	midPhaseChild(t, pool, rmRoot, rmMerging, phase.Merging, "in_progress")
	midPhaseChild(t, pool, rmRoot, rmAccepting, phase.Accepting, "needs_review")
	putClaimRow(t, pool, rmRoot, rmAccepting, "", claim.RoleImplementer, 1, "queued")
	parent := rmRoot
	putIssue(t, pool, record.Issue{Key: rmReopened, Repo: "acme/widgets", DefaultBranch: "main", GitHubRepo: "acme/widgets", Project: testProject,
		Title: rmReopened, Tree: rmRoot, Parent: &parent, Phase: phase.Done, Generation: 1, Status: "todo", DispatchStatus: "todo", Rank: "B4", LastDispatchSeq: 1})
	if cleaned {
		putIssue(t, pool, record.Issue{Key: rmAdmitted, Repo: "acme/widgets", DefaultBranch: "main", GitHubRepo: "acme/widgets", Project: testProject,
			Title: rmAdmitted, Tree: rmRoot, Parent: &parent, Phase: phase.Admitted, Generation: 1, Status: "todo", DispatchStatus: "todo", Rank: "B5", LastDispatchSeq: 1})
	}
}

func openRootGate(t *testing.T, pool *pgxpool.Pool) {
	t.Helper()
	seedGate(t, pool, record.DesignGate{Issue: rmRoot, ArtifactID: "artifact-300", LatestVersion: 3, ApprovedVersion: new(3), EverOpened: true})
}

func registerApprovedSpec(t *testing.T, pool *pgxpool.Pool, admission *Admission, id string) {
	t.Helper()
	putClaimRow(t, pool, rmRoot, rmRoot, "", claim.RoleArchitect, 2, "ready")
	if states := claimStates(t, pool); states[string(architectToken(t, rmRoot))] != "ready" {
		t.Fatalf("the claims = %v, want %s's architect started before it registers its spec", states, rmRoot)
	}
	applyFact(t, pool, admission, id, intake.GateRegistered{Issue: rmRoot, ArtifactID: "artifact-300", Version: 3, ApprovedVersion: 3,
		ApprovedMark: record.EventMark{Seq: 9, At: reviewedAt}})
}

type memberStart struct {
	role      claim.Role
	withTask  bool
	needsSlot bool
}

func memberStarts(t *testing.T, pool *pgxpool.Pool, issue string) []memberStart {
	t.Helper()
	var got []memberStart
	for _, start := range startsOf(t, pool, issue) {
		if !start.news {
			got = append(got, memberStart{role: start.role, withTask: start.task != "", needsSlot: start.needsSlot})
		}
	}
	return got
}

func membersStarted(t *testing.T, pool *pgxpool.Pool) map[string]any {
	t.Helper()
	got := map[string]any{}
	for _, key := range rmMembers {
		got[key] = memberStarts(t, pool, key)
	}
	reopened := issue(t, pool, rmReopened)
	got["reopened"] = []any{reopened.Phase, reopened.Generation}
	return got
}

func readmittedAdmission(t *testing.T, cap int) (*Admission, *strings.Builder) {
	t.Helper()
	var lines strings.Builder
	return newAdmission(t, cap, slog.New(slog.NewTextHandler(&lines, nil))), &lines
}

// If this test fails because it is brittle, delete it.
func TestReadmittedMembersOfATreePromotedBeforeTheChangeStartNothing(t *testing.T) {
	t.Parallel()
	pool := migratedPool(t)
	admission := quiet(t, 2)
	seedSlottedInPhase(t, pool, testProject, rmRoot, "B", phase.Admitted, func(root *record.Issue) { root.Generation = 2 })
	openRootGate(t, pool)
	midPhaseChild(t, pool, rmRoot, rmImplementing, phase.Implementing, "in_progress")
	midPhaseChild(t, pool, rmRoot, rmMerging, phase.Merging, "in_progress")
	midPhaseChild(t, pool, rmRoot, rmAccepting, phase.Accepting, "needs_review")
	parent := rmRoot
	putIssue(t, pool, record.Issue{Key: rmReopened, Repo: "acme/widgets", DefaultBranch: "main", GitHubRepo: "acme/widgets", Project: testProject,
		Title: rmReopened, Tree: rmRoot, Parent: &parent, Phase: phase.Done, Generation: 1, Status: "todo", DispatchStatus: "todo", Rank: "B4", LastDispatchSeq: 1})
	if issue(t, pool, rmRoot).MembersOwed {
		t.Fatalf("the promoted %s owes its members their return, want the mark a promoted generation carries, none", rmRoot)
	}
	before := membersStarted(t, pool)

	applyFact(t, pool, admission, "first-pass", intake.ControllerTick{})
	if got := membersStarted(t, pool); !reflect.DeepEqual(got, before) {
		t.Fatalf("the members after the first pass = %#v, want them as they stood, %#v: its root's promotion before the change brought them back", got, before)
	}
}
