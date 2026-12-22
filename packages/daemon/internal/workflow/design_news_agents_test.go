package workflow

import (
	"context"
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
	"github.com/sjawhar/legion/daemon/internal/store"
	"github.com/sjawhar/legion/daemon/internal/testpg"
	"github.com/sjawhar/legion/daemon/internal/treelock"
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
	seedGate(t, pool, record.DesignGate{Issue: key, ArtifactID: gateDoc, LatestVersion: 3, ApprovedVersion: new(3)})
	took3 := map[record.DesignStep]int{record.DesignStepSpec: 3}
	seedTold(t, pool, key, record.AudienceHolder, took3)

	applyRefusingNothing(t, pool, testEngine(config.DesignGateRootIssues, nil),
		intake.PullRequestReview{Repo: "sjawhar/legion", Number: 42, State: "approved", CommitID: headOne, HeadSHA: headOne, Author: testReviewApp,
			Body: "ship it", Submitted: reviewerSubmitted(headOne)})
	assertPhase(t, pool, phase.Accepting)

	var issue *record.Issue
	seedRecord(t, pool, func(tx pgx.Tx) error {
		var err error
		issue, err = record.NewStore().Issue(t.Context(), tx, key)
		return err
	})
	if agent := acceptingStepAgent(*issue); agent != "" || len(issue.Running) != 1 || issue.Running[0].RunsAsAgent != "" {
		t.Fatalf("%s's accepting step names the agent %q and its running steps are %+v, want the key owner's step, which names no agent",
			key, agent, issue.Running)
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

// Each open step settles the opening of its own agent. LEGION-208, the root of its tree, runs task
// a at the implementer's step 1, worked by implementer-a, and task b at the reviewer's step 2,
// worked by reviewer-b (twoRunningTasks). Each stored run names its own agent's claim. The
// issue's record took version 2, and reviewer-b's record then took version 3. The opening of
// version 3 reaches each worker's record: implementer-a owes it through its news task, while
// reviewer-b gets the opened message on its own claim. The two records settle independently.
func TestEachOpenStepSettlesTheOpeningOfItsOwnAgent(t *testing.T) {
	t.Parallel()
	const implementer, reviewer = claim.Agent("implementer-a"), claim.Agent("reviewer-b")
	pool := migratedPool(t)
	seedIssue(t, pool, record.Issue{Key: gatedRoot, Repo: "sjawhar/legion", DefaultBranch: "main", GitHubRepo: "sjawhar/legion",
		Tree: gatedRoot, Project: "LEGION", Title: "root", Phase: phase.Implementing, Generation: 4, Status: "in_progress", Rank: "U"})
	twoRunningTasks(t, pool, gatedRoot, 4)
	seedRun(t, pool, gatedRoot, 4, "a", 1, agentClaim(t, gatedRoot, implementer), true)
	seedRun(t, pool, gatedRoot, 4, "b", 2, agentClaim(t, gatedRoot, reviewer), true)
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

	if err := store.TransactScoped(engine.OpenFact(t.Context()), testpg.ForProject(pool), "the test's fact", treelock.Exclusive(), func(ctx context.Context, tx pgx.Tx) error {
		root, err := engine.store.Issue(ctx, tx, gatedRoot)
		if err != nil {
			return err
		}
		return engine.tellGateMoved(ctx, tx, root, record.DesignStepSpec, "artifact-208", 3, 3, true, nil, nil)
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
	if want := []string{string(agentClaim(t, gatedRoot, reviewer))}; !slices.Equal(told, want) {
		t.Fatalf("the role messages of the opening go to %v, want %v alone: reviewer-b's own claim, while the implementer and the architect are told by the task of their news", told, want)
	}
}

// Tasks a and b run implementer steps under distinct agents. The implementer's current row names
// b's claim. Agent a took version 3 and gets the opening message on its own claim; b took version
// 2 and owes the opening with its approved-news task. Both records advance their opening number,
// keep their own versions and record their different obligations. The next close tells both
// claims and clears both obligations. Task z, needing a and b and not started, is the plan's one
// task that no task needs, as intake requires (record.HoldPlanSinks).
//
// Negative control: build each gate recipient without the StepWorker lookup or its worker field.
// addressRoles then resolves both steps through the role's first stored run, so one claim loses
// its own opening message and its opening record stays at number 0.
func TestTwoTasksOfOneRoleAreEachToldTheOpeningOnTheirOwnClaim(t *testing.T) {
	t.Parallel()
	const implementerA, implementerB = claim.Agent("implementer-a"), claim.Agent("implementer-b")
	pool := migratedPool(t)
	seedIssue(t, pool, record.Issue{Key: gatedRoot, Repo: "sjawhar/legion", DefaultBranch: "main", GitHubRepo: "sjawhar/legion",
		Tree: gatedRoot, Project: "LEGION", Title: "root", Phase: phase.Implementing, Generation: 4, Status: "in_progress", Rank: "U"})
	seedTasks(t, pool, gatedRoot, 4,
		planTask{id: "a", steps: []string{"implementer"}, agents: []claim.Agent{implementerA}, state: record.TaskRunning, place: stepPlace(1)},
		planTask{id: "b", steps: []string{"implementer"}, agents: []claim.Agent{implementerB}, state: record.TaskRunning, place: stepPlace(1)},
		planTask{id: "z", steps: []string{"reviewer"}, agents: []claim.Agent{"reviewer-z"}, needs: []string{"a", "b"}, state: record.TaskWaiting})
	seedPhase(t, pool, record.PhaseRow{Issue: gatedRoot, Role: claim.RoleImplementer, Claim: agentClaim(t, gatedRoot, implementerB),
		StepTask: "b", StepPlace: 1, Entry: 1})
	seedRun(t, pool, gatedRoot, 4, "a", 1, agentClaim(t, gatedRoot, implementerA), true)
	seedRun(t, pool, gatedRoot, 4, "b", 1, agentClaim(t, gatedRoot, implementerB), true)
	seedGate(t, pool, record.DesignGate{Issue: gatedRoot, Step: record.DesignStepSpec, ArtifactID: "artifact-208", LatestVersion: 3,
		ApprovedVersion: new(3), EverOpened: true})
	seedSlot(t, pool, record.Slot{Issue: gatedRoot, Index: 0, AdmittedAt: time.Date(2026, 9, 23, 0, 0, 0, 0, time.UTC)})
	took2 := map[record.DesignStep]int{record.DesignStepSpec: 2}
	seedTold(t, pool, gatedRoot, record.AudienceHolder, took2)
	seedTold(t, pool, gatedRoot, record.AudienceArchitect, took2)
	at := time.Date(2026, 9, 22, 1, 0, 0, 0, time.UTC)
	var issue *record.Issue
	seedRecord(t, pool, func(tx pgx.Tx) error {
		records := record.NewStore()
		for _, agent := range []claim.Agent{implementerA, implementerB} {
			if err := records.BaselineAgentTold(t.Context(), tx, gatedRoot, record.ToldAgent{Name: agent}, gatedRoot, at); err != nil {
				return err
			}
		}
		if err := records.RaiseTold(t.Context(), tx, gatedRoot, record.AudienceHolder, implementerA,
			[]record.NewsItem{{Step: record.DesignStepSpec, ArtifactID: "artifact-208", From: new(2), To: 3}}, at); err != nil {
			return err
		}
		var err error
		issue, err = records.Issue(t.Context(), tx, gatedRoot)
		return err
	})
	var agents []claim.Agent
	for _, step := range OpenStepsOf(*issue) {
		if step.Role == claim.RoleImplementer {
			agents = append(agents, step.Agent)
		}
	}
	if want := []claim.Agent{implementerA, implementerB}; !slices.Equal(agents, want) {
		t.Fatalf("premise: the open implementer steps of %s are of the agents %v, want %v", gatedRoot, agents, want)
	}
	engine := testEngine(config.DesignGateRootIssues, nil)

	if err := store.TransactScoped(engine.OpenFact(t.Context()), testpg.ForProject(pool), "the test's fact", treelock.Exclusive(), func(ctx context.Context, tx pgx.Tx) error {
		return engine.tellGateMoved(ctx, tx, issue, record.DesignStepSpec, "artifact-208", 3, 3, true, nil, nil)
	}); err != nil {
		t.Fatalf("tell the opening of version 3: %v", err)
	}

	if told, want := roleMessageTokens(t, pool), []string{string(agentClaim(t, gatedRoot, implementerA))}; !slices.Equal(told, want) {
		t.Fatalf("the role messages of the opening go to %v, want %v alone: implementer-a's own claim, while implementer-b and the architect are told by the task of their news",
			told, want)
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
	}{{implementerA, 3, false}, {implementerB, 2, true}} {
		told := record.ToldRow(rows, gatedRoot, record.AudienceHolder, want.agent)
		if took, _ := told.Took(record.DesignStepSpec); told.Agent != want.agent || took != want.took || told.OpeningOwed != want.owed || told.Opening != 1 {
			t.Fatalf("the record %s reads after the opening is %+v, want its own at version %d, owing the opening %t under its first number",
				want.agent, told, want.took, want.owed)
		}
	}

	if err := store.TransactScoped(engine.OpenFact(t.Context()), testpg.ForProject(pool), "the test's fact", treelock.Exclusive(), func(ctx context.Context, tx pgx.Tx) error {
		return engine.tellGateMoved(ctx, tx, issue, record.DesignStepSpec, "artifact-208", 3, 4, false, nil, nil)
	}); err != nil {
		t.Fatalf("tell the close at version 4: %v", err)
	}
	want := []string{string(agentClaim(t, gatedRoot, implementerA)), string(agentClaim(t, gatedRoot, implementerA)),
		string(agentClaim(t, gatedRoot, implementerB)), treeRoleToken(t, gatedRoot, claim.RoleArchitect)}
	if told := roleMessageTokens(t, pool); !slices.Equal(told, want) {
		t.Fatalf("the opening followed by the close told %v, want %v: the close reaches both task claims and the architect", told, want)
	}
	afterClose := holderRecords(t, pool, gatedRoot, gatedRoot)
	for _, agent := range []claim.Agent{implementerA, implementerB} {
		told := afterClose[agent]
		if told.Opening != 2 || told.OpeningOwed {
			t.Fatalf("the record of %s after the close = %+v, want its second opening number with none owed", agent, told)
		}
	}
}

// Both tasks share keyed agent k. A gate close reaches k once, even when the role's newest row
// names an unrelated historical task. Removing addressRoles' token deduplication sends k twice.
// Task z, needing a and b and not started, is the plan's one task that no task needs, as intake
// requires (record.HoldPlanSinks).
func TestAGateMoveTellsASharedKeyedClaimOnce(t *testing.T) {
	t.Parallel()
	pool := migratedPool(t)
	root := stepRoot(t, pool, phase.Implementing)
	seedTasks(t, pool, root.Key, root.Generation,
		planTask{id: "a", steps: []string{"implementer:k"}, agents: []claim.Agent{"k"}, state: record.TaskRunning, place: stepPlace(1)},
		planTask{id: "b", steps: []string{"implementer:k"}, agents: []claim.Agent{"k"}, state: record.TaskRunning, place: stepPlace(1)},
		planTask{id: "z", steps: []string{"implementer"}, agents: []claim.Agent{"impl-z"}, needs: []string{"a", "b"}, state: record.TaskWaiting})
	seedPhase(t, pool, record.PhaseRow{Issue: root.Key, Role: claim.RoleImplementer, Claim: agentClaim(t, root.Key, "other"),
		StepTask: "historical", StepPlace: 1, Entry: 1})
	for _, task := range []string{"a", "b"} {
		seedRun(t, pool, root.Key, root.Generation, task, 1, agentClaim(t, root.Key, "k"), true)
	}
	engine := testEngine(config.DesignGateRootIssues, nil)

	if err := store.TransactScoped(engine.OpenFact(t.Context()), testpg.ForProject(pool), "the test's fact", treelock.Exclusive(), func(ctx context.Context, tx pgx.Tx) error {
		return engine.tellGateMoved(ctx, tx, &root, record.DesignStepSpec, "artifact-208", 3, 4, false, nil, nil)
	}); err != nil {
		t.Fatalf("tell the close at version 4: %v", err)
	}

	body := gateMovedBody(record.DesignStepSpec, "artifact-208", 4, false)
	assertRoleMessages(t, pool, root.Key, []record.RoleMessage{
		{Role: string(agentClaim(t, root.Key, "k")), Body: body},
		{Role: treeRoleToken(t, root.Key, claim.RoleArchitect), Body: body},
	})
}

// One key on two roles runs each of its steps on the claim of that step's role, and the entry of
// each keeps its worker's design news on the record of that claim's name, for that claim's
// session. The owner's plan `implementer:a tester:a reviewer` names key a implementer, the role of
// its first step, and the tree's gate stands approved at version 3. The implementer's entry writes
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
	seedGate(t, pool, record.DesignGate{Issue: key, ArtifactID: gateDoc, LatestVersion: 3, ApprovedVersion: new(3), EverOpened: true})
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

	move(t, pool, engine, key, TriggerGateOpened, record.TaskPlace{}, record.PhaseRow{})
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
// written for session ses-a while the tree's gate stood approved at 2. The gate stands approved at
// 3 when the owner's plan names key b at the implementer's step 1, which starts on the implementer's
// claim (record.StepRunClaim). Only then does that claim record ses-a as the session of key a
// (claims.session_agent, supervise.Claim.SessionAgent): a claim that holds key a's session when the
// plan is named keeps the name implementer for key a (record.NameAgents), so the claim's session
// moves to key a after the naming, as a resume of key a would move it. The move into implementing
// enters key b: its record implementer is written from the gate at 3, for no session. The control:
// the plan names key a there, the agent of the claim's session, whose entry keeps its record for
// ses-a at 2. The fault: the entry names the claim's session whatever agent it is, so key b keeps
// the record written for ses-a and takes what key a took.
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
			seedGate(t, pool, record.DesignGate{Issue: key, ArtifactID: gateDoc, LatestVersion: 2, ApprovedVersion: new(2), EverOpened: true})
			seedRecord(t, pool, func(tx pgx.Tx) error {
				return record.NewStore().BaselineAgentTold(t.Context(), tx, key, record.ToldAgent{Name: implementer, Session: session}, key, time.Now())
			})
			seedGate(t, pool, record.DesignGate{Issue: key, ArtifactID: gateDoc, LatestVersion: 3, ApprovedVersion: new(3), EverOpened: true})
			mustTake(t, "the owner's plan", apply(planID(key, gen, 1), ownersPlan(t, key, gen, 1, givenTask(t, "Build the widget.", "implementer:"+tc.key, "reviewer"))))
			if got := storedAgentNames(t, planStandingOf(t, pool, engine, key, gen).plan, "a"); !slices.Equal(got, []claim.Agent{implementer, "reviewer"}) {
				t.Fatalf("premise: the agents of the plan are named %q, want key %s named implementer at step 1", got, tc.key)
			}
			if _, err := pool.Exec(t.Context(), "update claims set session_agent = $2 where token = $1",
				string(token), string(plan.Agent{Key: "a"}.ID())); err != nil {
				t.Fatalf("record key a as the agent of %s's session: %v", token, err)
			}

			move(t, pool, engine, key, TriggerGateOpened, record.TaskPlace{}, record.PhaseRow{})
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
