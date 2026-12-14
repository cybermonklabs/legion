package workflow

import (
	"reflect"
	"slices"
	"testing"
	"time"

	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgxpool"

	"github.com/sjawhar/legion/daemon/internal/claim"
	"github.com/sjawhar/legion/daemon/internal/config"
	"github.com/sjawhar/legion/daemon/internal/intake"
	"github.com/sjawhar/legion/daemon/internal/phase"
	"github.com/sjawhar/legion/daemon/internal/plan"
	"github.com/sjawhar/legion/daemon/internal/record"
)

// holderRecords is every holder record of issue in tree as every reader reads them
// (record.Store.TreeTold), by the agent whose record each is (record.DesignTold.Agent): "" for the
// issue's own, the key owner's.
func holderRecords(t *testing.T, pool *pgxpool.Pool, tree, issue string) map[claim.Agent]record.DesignTold {
	t.Helper()
	records := map[claim.Agent]record.DesignTold{}
	seedRecord(t, pool, func(tx pgx.Tx) error {
		rows, err := record.NewStore().TreeTold(t.Context(), tx, tree)
		for _, row := range rows {
			if row.Issue == issue && row.Audience == record.AudienceHolder {
				records[row.Agent] = row
			}
		}
		return err
	})
	return records
}

// The architect of an accepting step holds the issue in the holder form, so the move into
// accepting writes the record of that step's agent by the fresh agent's rule (startNamedStep,
// Engine.baselineTold), under the name agentOf gives the agent of the accepting step's place: the
// claim name the stored run carries. On the default plan, seedAt writes the key owner's
// acceptance step. Its unnamed agent keeps the issue's own record at version 3. Its open run
// names the issue's architect claim. No separate architect-agent record is written.
func TestAMoveIntoAcceptingWritesTheRecordOfTheAcceptingStepsAgent(t *testing.T) {
	t.Parallel()
	const key = "LEGION-208"
	pool := migratedPool(t)
	seedAt(t, pool, record.Issue{Key: key, Repo: "sjawhar/legion", DefaultBranch: "main", GitHubRepo: "sjawhar/legion", Tree: key,
		Project: "LEGION", Title: "root", Phase: phase.Reviewing, Generation: 1, Status: "needs_review", Rank: "U"}, phase.Reviewing)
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
	if accepting := issue.RunningAt(phase.Accepting); len(accepting) != 1 || accepting[0].RunsAsAgent != "" || len(issue.Running) != 1 {
		t.Fatalf("%s's accepting steps are %+v and its running steps are %+v, want the key owner's step alone, which names no agent",
			key, accepting, issue.Running)
	}
	owner, err := record.OwnerClaim(*issue)
	if err != nil {
		t.Fatal(err)
	}
	var accepting []record.Run
	seedRecord(t, pool, func(tx pgx.Tx) error {
		open, err := record.NewStore().OpenRuns(t.Context(), tx, []string{key})
		for _, run := range open {
			if at, ok := run.Phase(); ok && at == phase.Accepting {
				accepting = append(accepting, run)
			}
		}
		return err
	})
	if len(accepting) != 1 || accepting[0].Claim != owner || accepting[0].Role != claim.RoleArchitect {
		t.Fatalf("%s's open accepting runs = %+v, want one run of its own architect's claim %s", key, accepting, owner)
	}
	records := holderRecords(t, pool, key, key)
	if got, held := records[""]; !held || !reflect.DeepEqual(got.Versions, took3) {
		t.Fatalf("the issue's own record of %s after the move into accepting = %v (held %t), want it at %v", key, got.Versions, held, took3)
	}
	if got, held := records[claim.Agent(claim.RoleArchitect)]; held {
		t.Fatalf("%s holds a record of the architect's name %+v beside its own, want none: the key owner's step keeps the issue's own", key, got)
	}
}

// One key on two roles runs each of its steps on the claim of that step's role, and the entry of
// each keeps its worker's design news on the record of that claim's name, for that claim's
// session. The owner's plan `implementer:a tester:a reviewer` names key a implementer, the role of
// its first step, and the tree's spec stands approved at version 3. The implementer's entry writes
// the record implementer for the session of the implementer's claim; the implementer's completion
// starts the tester on the tester's claim, whose entry writes the record tester for that claim's
// session, from the implementer's before it, and leaves the implementer's record to the
// implementer's own session. The fault: both entries name key a's name implementer, so the
// tester's finds the record implementer held by another session and writes it again for the
// tester's, and the tester has no record of its own.
func TestOneKeyOnTwoRolesKeepsEachStepsNewsOnTheRecordOfItsOwnClaim(t *testing.T) {
	t.Parallel()
	pool := migratedPool(t)
	engine := returnEngine()
	apply := applyFacts(t, pool, engine)
	root := stepRoot(t, pool, phase.Admitted)
	key, gen := root.Key, root.Generation
	seedApproval(t, pool, key, record.DesignStepSpec, gateDoc, 3)
	claims := []struct {
		role    claim.Role
		session string
	}{{claim.RoleImplementer, "ses-implementer"}, {claim.RoleTester, "ses-tester"}}
	for _, c := range claims {
		seedClaimSession(t, pool, seedPhaseWorker(t, pool, key, c.role, ""), c.session)
	}
	mustTake(t, "the owner's plan", apply(planID(key, gen, 1), ownersPlan(t, key, gen, 1, givenTask(t, "Build the widget.", "implementer:a", "tester:a", "reviewer"))))
	if got := storedAgentNames(t, planStandingOf(t, pool, engine, key, gen).plan, "a"); !slices.Equal(got, []claim.Agent{"implementer", "implementer", "reviewer"}) {
		t.Fatalf("premise: the agents of the plan are named %q, want key a named implementer at steps 1 and 2", got)
	}

	move(t, pool, engine, key, TriggerFirstPhase, record.TaskPlace{}, record.PhaseRow{})
	move(t, pool, engine, key, TriggerImplementationReady, record.TaskPlace{}, record.PhaseRow{})
	assertWalksAt(t, pool, engine, key, phase.Testing, record.TaskPlace{Kind: record.PlaceStep, Position: 2})

	records := holderRecords(t, pool, key, key)
	took3 := map[record.DesignStep]int{record.DesignStepSpec: 3}
	for _, c := range claims {
		if got, held := records[claim.Agent(c.role)]; !held || got.Session != c.session || !reflect.DeepEqual(got.Versions, took3) {
			t.Fatalf("the record %s after the tester's entry = %+v (held %t), want its own for the session %s at %v; the holder records are %+v",
				c.role, got, held, c.session, took3, records)
		}
	}
}

// The entry of a step on a claim whose session is another agent's writes the step's agent's record
// fresh (Engine.baselineTold): the step's start leaves that session behind for one of its agent's
// own, so a record kept for it is what the other agent took. Key a's record implementer was
// written for session ses-a while the tree's spec stood approved at 2. The spec stands approved at
// 3 when the owner's plan names key b at the implementer's step 1, which starts on the implementer's
// claim (record.StepRunClaim). Only then does that claim record ses-a as the session of key a
// (claims.session_agent, supervise.Claim.SessionAgent): a claim that holds key a's session when the
// plan is named keeps the name implementer for key a (record.NameAgents), so the claim's session
// moves to key a after the naming, as a resume of key a would move it. The move into implementing
// enters key b: its record implementer is written from the approval at 3, for no session. The
// control: the plan names key a there, the agent of the claim's session, whose entry keeps its
// record for ses-a at 2. The fault: the entry names the claim's session whatever agent it is, so
// key b keeps the record written for ses-a and takes what key a took.
func TestAnEntryOnAClaimWhoseSessionIsAnotherAgentsWritesItsRecordFresh(t *testing.T) {
	t.Parallel()
	const session = "ses-a"
	implementer := claim.Agent(claim.RoleImplementer)
	for _, tc := range []struct {
		name    string
		key     string
		session string
		took    int
	}{
		{name: "another agent's session", key: "b", session: "", took: 3},
		{name: "the step's own agent's session", key: "a", session: session, took: 2},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			pool := migratedPool(t)
			engine := returnEngine()
			apply := applyFacts(t, pool, engine)
			root := stepRoot(t, pool, phase.Admitted)
			key, gen := root.Key, root.Generation
			token := seedPhaseWorker(t, pool, key, claim.RoleImplementer, "")
			seedClaimSession(t, pool, token, session)
			seedApproval(t, pool, key, record.DesignStepSpec, gateDoc, 2)
			seedRecord(t, pool, func(tx pgx.Tx) error {
				return record.NewStore().BaselineAgentTold(t.Context(), tx, key, record.ToldAgent{Name: implementer, Session: session}, key, time.Now())
			})
			seedApproval(t, pool, key, record.DesignStepSpec, gateDoc, 3)
			mustTake(t, "the owner's plan", apply(planID(key, gen, 1), ownersPlan(t, key, gen, 1, givenTask(t, "Build the widget.", "implementer:"+tc.key, "reviewer"))))
			if got := storedAgentNames(t, planStandingOf(t, pool, engine, key, gen).plan, "a"); !slices.Equal(got, []claim.Agent{implementer, "reviewer"}) {
				t.Fatalf("premise: the agents of the plan are named %q, want key %s named implementer at step 1", got, tc.key)
			}
			if _, err := pool.Exec(t.Context(), "update claims set session_agent = $2 where token = $1",
				string(token), string(plan.Agent{Key: "a"}.ID())); err != nil {
				t.Fatalf("record key a as the agent of %s's session: %v", token, err)
			}

			move(t, pool, engine, key, TriggerFirstPhase, record.TaskPlace{}, record.PhaseRow{})
			assertWalksAt(t, pool, engine, key, phase.Implementing, record.TaskPlace{Kind: record.PlaceStep, Position: 1})

			records := holderRecords(t, pool, key, key)
			want := map[record.DesignStep]int{record.DesignStepSpec: tc.took}
			if got, held := records[implementer]; !held || got.Session != tc.session || !reflect.DeepEqual(got.Versions, want) {
				t.Fatalf("the record implementer after key %s's entry = %+v (held %t), want it for the session %q at %v; the holder records are %+v",
					tc.key, got, held, tc.session, want, records)
			}
		})
	}
}
