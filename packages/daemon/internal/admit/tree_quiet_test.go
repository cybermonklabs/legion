package admit

import (
	"context"
	"testing"
	"time"

	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgxpool"

	"github.com/sjawhar/legion/daemon/internal/claim"
	"github.com/sjawhar/legion/daemon/internal/phase"
	"github.com/sjawhar/legion/daemon/internal/record"
	"github.com/sjawhar/legion/daemon/internal/supervise"
	"github.com/sjawhar/legion/daemon/internal/testpg"
)

const (
	quietRoot  = "LEGION-208"
	quietChild = "LEGION-209"
	quietDone  = "LEGION-210"
)

// A tree's quiet time is measured from the facts of its members and from the steps of their
// claims (record.QuietTrees), and nothing else moves it. It is read here through the admission
// pass's own method (Admission.quietTrees), so the store read behind it
// (record.Store.ProjectClaims) and the measure over it are held to together, exactly as a pass
// takes them.
//
// This test reads the tree's quiet time rather than the issue's record, which is what
// TestTheRecordKeepsWhenAnIssueLastMoved holds to: between them, one says what a fact writes on
// an issue and this one says what a tree's stillness is made of. The clock every measure below
// is read at is the admission's own (Admission.now), set far past every fact, so each quiet time
// is a value only the fact it names could have given.
func TestAQuietTreeIsMeasuredFromItsFactsAndItsSteps(t *testing.T) {
	t.Parallel()
	ctx := context.Background()
	pool := migratedPool(t)
	admission := newAdmission(t, 1, nil)

	seedSlotted(t, pool, quietRoot, "U")
	putIssue(t, pool, record.Issue{Key: quietChild, Tree: quietRoot, Project: testProject, Title: quietChild,
		Phase: phase.Implementing, Generation: 1, Status: "in_progress", Rank: "V",
		Repo: "acme/widgets", DefaultBranch: "main", GitHubRepo: "acme/widgets"})
	putIssue(t, pool, record.Issue{Key: quietDone, Tree: quietRoot, Project: testProject, Title: quietDone,
		Phase: phase.Done, Generation: 1, Status: record.DoneStatus, Rank: "W",
		Repo: "acme/widgets", DefaultBranch: "main", GitHubRepo: "acme/widgets"})
	if record.InWorkflow(issue(t, pool, quietDone)) {
		t.Fatalf("%s is in the workflow: the fixture's third issue must be one the record shows as done, or it proves nothing about a tree's membership", quietDone)
	}

	base := movedAt(t, pool, quietDone).Add(time.Minute)
	at := func(minutes int) time.Time { return base.Add(time.Duration(minutes) * time.Minute) }
	measuredAt := at(600)
	admission.now = func() time.Time { return measuredAt }

	records, err := testpg.OpenStore(ctx, pool.Config().ConnString())
	if err != nil {
		t.Fatalf("open the store: %v", err)
	}
	defer records.Close()
	project, err := claim.ProjectToken(testProject)
	if err != nil {
		t.Fatalf("project token of %s: %v", testProject, err)
	}
	implementer, err := claim.NewToken(project, quietChild, claim.RoleImplementer)
	if err != nil {
		t.Fatalf("implementer token of %s: %v", quietChild, err)
	}
	putClaim := func(token claim.Token, issue, tree string, role claim.Role, state supervise.ClaimState) {
		t.Helper()
		if err := records.PutClaim(ctx, supervise.Claim{Token: token, Project: project, Tree: tree, Issue: issue,
			Role: role, TreeEpoch: 1, Generation: 1, State: state}); err != nil {
			t.Fatalf("record the %s claim of %q in state %s: %v", role, issue, state, err)
		}
	}
	putClaim(awaitingArchitect(t, quietRoot), quietRoot, quietRoot, claim.RoleArchitect, supervise.StateIdle)
	putClaim(implementer, quietChild, quietRoot, claim.RoleImplementer, supervise.StateIdle)
	putClaim(claim.ControllerToken(project), "", "", claim.RoleController, supervise.StateWorking)

	measure := func(what string) record.TreeQuiet {
		t.Helper()
		var trees map[string]record.TreeQuiet
		inTx(t, pool, func(tx pgx.Tx) {
			issues, err := record.NewStore().TreeIssues(ctx, tx, quietRoot)
			if err != nil {
				t.Fatalf("read the issues of %s after %s: %v", quietRoot, what, err)
			}
			if trees, _, err = admission.quietTrees(ctx, tx, issues, admission.now()); err != nil {
				t.Fatalf("measure the trees after %s: %v", what, err)
			}
		})
		quiet, measured := trees[quietRoot]
		if !measured {
			t.Fatalf("the measure after %s names no tree %s, only %v", what, quietRoot, trees)
		}
		return quiet
	}
	assertQuiet := func(what string, got record.TreeQuiet, movement time.Time, atWork bool) {
		t.Helper()
		if !got.MovedAt.Equal(movement) || got.Quiet != measuredAt.Sub(movement) || got.AtWork != atWork {
			t.Fatalf("after %s the tree %s last moved at %s and was quiet for %s, at work = %t; want the movement %s, the quiet %s and at work = %t",
				what, quietRoot, got.MovedAt.Format(time.RFC3339Nano), got.Quiet, got.AtWork,
				movement.Format(time.RFC3339Nano), measuredAt.Sub(movement), atWork)
		}
	}

	recorded := movedAt(t, pool, quietChild)
	assertQuiet("the records alone", measure("the records alone"), recorded, false)

	reported := claim.SessionActivity{At: at(1), BackgroundWork: claim.BackgroundWork{Running: true, Kinds: []string{"subagent"}}}
	if known, err := records.PutClaimActivity(ctx, implementer, 1, reported); err != nil || !known {
		t.Fatalf("report the activity of the implementer claim of %s = %t, %v", quietChild, known, err)
	}
	if landed := activityAt(t, pool, implementer); !landed.After(recorded) {
		t.Fatalf("the activity report of %s landed at %s, which is not after the tree's movement %s: the report must be the newest fact of the tree for this to prove anything",
			quietChild, landed.Format(time.RFC3339Nano), recorded.Format(time.RFC3339Nano))
	}
	assertQuiet("a claim's session activity report", measure("a claim's session activity report"), recorded, false)

	stepped := supervise.StepRecord{At: at(3), TurnStartedAt: at(2), Tool: "read", CallID: "call-7"}
	if known, err := records.PutClaimStep(ctx, implementer, stepped); err != nil || !known {
		t.Fatalf("record the step of the implementer claim of %s = %t, %v", quietChild, known, err)
	}
	assertQuiet("a claim's step", measure("a claim's step"), at(3), false)
	if got := movedAt(t, pool, quietChild); !got.Equal(recorded) {
		t.Fatalf("the record of %s says it last moved at %s after its claim stepped, want %s unchanged: a step writes the claim and never the issue",
			quietChild, got.Format(time.RFC3339Nano), recorded.Format(time.RFC3339Nano))
	}

	putClaim(implementer, quietChild, quietRoot, claim.RoleImplementer, supervise.StateWorking)
	assertQuiet("a claim moved to working", measure("a claim moved to working"), at(3), true)
	putClaim(implementer, quietChild, quietRoot, claim.RoleImplementer, supervise.StateIdle)
	assertQuiet("a claim moved back to idle", measure("a claim moved back to idle"), at(3), false)

	markMoved(t, pool, quietDone, at(5))
	assertQuiet("a GitHub event on the done child's pull request", measure("a GitHub event on the done child's pull request"), at(3), false)

	markMoved(t, pool, quietChild, measuredAt)
	moved := measure("the child's own movement")
	assertQuiet("the child's own movement", moved, measuredAt, false)
	if moved.Quiet != 0 {
		t.Fatalf("the tree %s is quiet for %s at the moment its child moved, want no time at all", quietRoot, moved.Quiet)
	}
}

func activityAt(t *testing.T, pool *pgxpool.Pool, token claim.Token) time.Time {
	t.Helper()
	var at *time.Time
	if err := pool.QueryRow(context.Background(), "select activity_at from claims where token = $1", string(token)).Scan(&at); err != nil {
		t.Fatalf("read the activity of claim %s: %v", token, err)
	}
	if at == nil {
		t.Fatalf("claim %s holds no activity report", token)
	}
	return *at
}

func markMoved(t *testing.T, pool *pgxpool.Pool, key string, at time.Time) {
	t.Helper()
	inTx(t, pool, func(tx pgx.Tx) {
		if err := record.NewStore().MarkIssueMoved(context.Background(), tx, key, at); err != nil {
			t.Fatalf("mark %s moved at %s: %v", key, at.Format(time.RFC3339Nano), err)
		}
	})
	if got := movedAt(t, pool, key); !got.Equal(at) {
		t.Fatalf("the record of %s says it last moved at %s, want %s, the moment of the fact",
			key, got.Format(time.RFC3339Nano), at.Format(time.RFC3339Nano))
	}
}
