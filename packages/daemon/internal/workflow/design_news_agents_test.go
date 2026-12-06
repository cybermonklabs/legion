package workflow

import (
	"context"
	"reflect"
	"slices"
	"testing"
	"time"

	"github.com/jackc/pgx/v5"

	"github.com/sjawhar/legion/daemon/internal/claim"
	"github.com/sjawhar/legion/daemon/internal/config"
	"github.com/sjawhar/legion/daemon/internal/intake"
	"github.com/sjawhar/legion/daemon/internal/phase"
	"github.com/sjawhar/legion/daemon/internal/record"
	"github.com/sjawhar/legion/daemon/internal/store"
)

// The architect of an accepting step holds the issue in the holder form, so the move into
// accepting writes the record of that step's agent by the fresh agent's rule (startNamedStep,
// Engine.baselineTold), under the name agentOf gives the agent of the accepting step's place: the
// name the issue's running step there carries (record.RunningStep.Agent) and the one the gate's
// opening settles for it (acceptingStepAgent). On an issue with no plan rows that is the
// architect's own name, the role phase.RoleFor answers at accepting, and its record is written from
// the issue's own record at version 3, since no step of the task ran before it under an agent with
// a record of its own. agentOf is never asked at admitted, where no step stands
// (TestAnIssueAtAdmittedRunsNoStep). A record written under the accepting step's own role,
// acceptance, would leave the architect's step reading the issue's own record, which every agent
// with no record of its own reads and credits too.
func TestAMoveIntoAcceptingWritesTheRecordOfTheAcceptingStepsAgent(t *testing.T) {
	t.Parallel()
	const key = "LEGION-208"
	pool := migratedPool(t)
	seedIssue(t, pool, record.Issue{Key: key, Repo: "sjawhar/legion", DefaultBranch: "main", GitHubRepo: "sjawhar/legion", Tree: key,
		Project: "LEGION", Title: "root", Phase: phase.Reviewing, Generation: 1, Status: "needs_review", Rank: "U"})
	seedPhase(t, pool, record.PhaseRow{Issue: key, Role: claim.RoleReviewer, Claim: "review-claim", HandoffRecord: "review-1", HandoffVersion: 1,
		Summary: "looks right"})
	seedClaimSession(t, pool, reviewClaim, "ses-reviewer")
	seedPR(t, pool, record.PullRequest{State: record.PullRequestOpen, Issue: key, Repo: "sjawhar/legion", Number: 42, Branch: "legion/" + key,
		HeadSHA: headOne, CheckedHead: headOne, Failing: []string{}})
	took3 := map[record.DesignStep]int{record.DesignStepSpec: 3}
	seedTold(t, pool, key, record.AudienceHolder, took3)

	applyRefusingNothing(t, pool, testEngine(config.DesignGateRootIssues, nil),
		intake.PullRequestReview{Repo: "sjawhar/legion", Number: 42, State: "approved", CommitID: headOne, HeadSHA: headOne, Author: testReviewApp,
			Body: reviewBody("ship it", headOne)})
	assertPhase(t, pool, phase.Accepting)

	var issue *record.Issue
	seedRecord(t, pool, func(tx pgx.Tx) error {
		var err error
		issue, err = record.NewStore().Issue(t.Context(), tx, key)
		return err
	})
	architect := claim.Agent(claim.RoleArchitect)
	if agent := acceptingStepAgent(*issue); agent != architect || len(issue.Running) != 1 || issue.Running[0].Agent != architect {
		t.Fatalf("%s's accepting step names the agent %q and its running steps are %+v, want the architect's step of agent %q",
			key, agent, issue.Running, architect)
	}
	if got, held := agentVersions(t, pool, key, key, architect); !held || !reflect.DeepEqual(got, took3) {
		t.Fatalf("the record of %s's architect after the move into accepting = %v (held %t), want its own at %v: the issue's own record",
			key, got, held, took3)
	}
}

// Each open step settles the opening of its own agent. LEGION-208, the root of its tree, runs task
// a at the implementer's step 1, worked by implementer-a, and task b at the reviewer's step 2,
// worked by reviewer-b (twoRunningTasks). The issue's own record took version 2 of the spec, each
// agent's entry wrote its own record from it, and reviewer-b's record has since taken version 3,
// which the gate stands approved at. The gate's opening of version 3 reaches each open step's agent
// on that agent's own record (tellGateMoved): implementer-a, owed 2 to 3, is told the opening by the
// task that carries that news, so its record owes the opening and it is sent no role message;
// reviewer-b, owed nothing, is sent the opened message, and its record owes none. Each record takes
// the next opening number of its own and keeps its own versions. With one record for the issue,
// both settlements land on one row the two agents read alike, and the implementer's record could
// not owe the opening while the reviewer's owes none.
func TestEachOpenStepSettlesTheOpeningOfItsOwnAgent(t *testing.T) {
	t.Parallel()
	const implementer, reviewer = claim.Agent("implementer-a"), claim.Agent("reviewer-b")
	pool := migratedPool(t)
	seedIssue(t, pool, record.Issue{Key: gatedRoot, Repo: "sjawhar/legion", DefaultBranch: "main", GitHubRepo: "sjawhar/legion",
		Tree: gatedRoot, Project: "LEGION", Title: "root", Phase: phase.Implementing, Generation: 4, Status: "in_progress", Rank: "U"})
	twoRunningTasks(t, pool, gatedRoot, 4)
	seedGate(t, pool, record.DesignGate{Issue: gatedRoot, Step: record.DesignStepSpec, ArtifactID: "artifact-208", LatestVersion: 3,
		ApprovedVersion: new(3), EverOpened: true})
	seedSlot(t, pool, record.Slot{Issue: gatedRoot, Index: 0, AdmittedAt: time.Date(2026, 9, 23, 0, 0, 0, 0, time.UTC)})
	took2 := map[record.DesignStep]int{record.DesignStepSpec: 2}
	seedTold(t, pool, gatedRoot, record.AudienceHolder, took2)
	seedTold(t, pool, gatedRoot, record.AudienceArchitect, took2)
	at := time.Date(2026, 9, 22, 1, 0, 0, 0, time.UTC)
	seedRecord(t, pool, func(tx pgx.Tx) error {
		records := record.NewStore()
		for _, agent := range []claim.Agent{implementer, reviewer} {
			if err := records.BaselineAgentTold(t.Context(), tx, gatedRoot, record.ToldAgent{Name: agent}, gatedRoot, at); err != nil {
				return err
			}
		}
		return records.RaiseTold(t.Context(), tx, gatedRoot, record.AudienceHolder, reviewer,
			[]record.NewsItem{{Step: record.DesignStepSpec, ArtifactID: "artifact-208", From: new(2), To: 3}}, at)
	})
	engine := testEngine(config.DesignGateRootIssues, nil)

	if err := store.Transact(engine.OpenFact(t.Context()), pool, func(ctx context.Context, tx pgx.Tx) error {
		tree, err := engine.readGatedTree(ctx, tx, gatedRoot)
		if err != nil {
			return err
		}
		gates, err := engine.store.GatesOf(ctx, tx, gatedRoot)
		if err != nil {
			return err
		}
		opening, err := engine.readGateOpening(ctx, tx, tree, gates, nil)
		if err != nil {
			return err
		}
		return engine.tellGateMoved(ctx, tx, tree, record.DesignStepSpec, "artifact-208", 3, 3, true, opening, nil)
	}); err != nil {
		t.Fatalf("tell the opening of version 3: %v", err)
	}

	var rows []record.DesignTold
	seedRecord(t, pool, func(tx pgx.Tx) error {
		var err error
		rows, err = record.NewStore().TreeTold(t.Context(), tx, gatedRoot)
		return err
	})
	for _, want := range []struct {
		agent claim.Agent
		took  int
		owed  bool
	}{{implementer, 2, true}, {reviewer, 3, false}} {
		told := record.ToldRow(rows, gatedRoot, record.AudienceHolder, want.agent)
		if took, _ := told.Took(record.DesignStepSpec); told.Agent != want.agent || took != want.took || told.OpeningOwed != want.owed || told.Opening != 1 {
			t.Fatalf("the record %s reads after the opening is %+v, want its own at version %d, owing the opening %t under its first number",
				want.agent, told, want.took, want.owed)
		}
	}
	var told []string
	seedRecord(t, pool, func(tx pgx.Tx) error {
		messages, err := tx.Query(t.Context(), "select payload->>'role' from outbox where kind = 'role_message' and issue = $1 order by id", gatedRoot)
		if err != nil {
			return err
		}
		defer messages.Close()
		for messages.Next() {
			var role string
			if err := messages.Scan(&role); err != nil {
				return err
			}
			told = append(told, role)
		}
		return messages.Err()
	})
	if want := []string{treeRoleToken(t, gatedRoot, claim.RoleReviewer)}; !slices.Equal(told, want) {
		t.Fatalf("the role messages of the opening go to %v, want %v alone: the implementer and the architect are told by the task of their news", told, want)
	}
}
