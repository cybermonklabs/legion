package workflow

import (
	"slices"
	"strconv"
	"strings"
	"testing"
	"time"

	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgxpool"

	"github.com/sjawhar/legion/daemon/internal/claim"
	"github.com/sjawhar/legion/daemon/internal/notify"
	"github.com/sjawhar/legion/daemon/internal/phase"
	"github.com/sjawhar/legion/daemon/internal/plan"
	"github.com/sjawhar/legion/daemon/internal/record"
)

// defaultCapAgents are the roles whose agents the review round cap prompts on the default steps,
// in the order of the steps: the planner, the implementer, the tester and the reviewer. The owner's
// acceptance is the owner's, which the pr-blocked notice tells.
var defaultCapAgents = []claim.Role{claim.RolePlanner, claim.RoleImplementer, claim.RoleTester, claim.RoleReviewer}

// promptsTo is the cap prompt to the agent of each of roles of key, in order: the role and the claim
// of the row the review round cap writes for each agent it prompts (record.CapPrompt), the claim of
// that role's own agent. assertCapPrompts reads the bodies apart.
func promptsTo(t *testing.T, key string, roles ...claim.Role) []record.CapPrompt {
	t.Helper()
	prompts := make([]record.CapPrompt, len(roles))
	for i, role := range roles {
		prompts[i] = record.CapPrompt{Role: role, Claim: claim.Token(treeRoleToken(t, key, role))}
	}
	return prompts
}

// One agent that works both a planning step and a testing step of the task is one agent: the cap's
// prompt gives it the architect's choice of remedy once and has it revise the plan once
// (capRemedy), and an agent of neither step is in neither list. On a task with no planning step the
// architect revises the plan with the agents of its testing steps.
func TestTheCapNamesAnAgentOfThePlanningAndTheTestingStepOnce(t *testing.T) {
	t.Parallel()
	both := capAgent{addressedRole: addressedRole{token: claim.Token(treeRoleToken(t, "LEGION-208", claim.RoleTester)), role: claim.RoleTester, issue: "LEGION-208"},
		types: []plan.Type{plan.TypePlanning, plan.TypeTesting}}
	implementer := capAgent{addressedRole: addressedRole{token: claim.Token(treeRoleToken(t, "LEGION-208", claim.RoleImplementer)), role: claim.RoleImplementer, issue: "LEGION-208"},
		types: []plan.Type{plan.TypeImplementation}}
	planned := Walk{Task: "default", Steps: []record.PlanStep{{Type: plan.TypePlanning}, {Type: plan.TypeImplementation}, {Type: plan.TypeTesting}}}
	given, revisers, hasPlanning := capRemedy(planned, []capAgent{both, implementer})
	if !hasPlanning || !slices.Equal(given, []string{"the tester"}) || !slices.Equal(revisers, []string{"the tester"}) {
		t.Errorf("capRemedy of one agent on the planning and the testing step = %q, %q, %v; want that agent once in each list", given, revisers, hasPlanning)
	}
	unplanned := Walk{Task: "default", Steps: []record.PlanStep{{Type: plan.TypeImplementation}, {Type: plan.TypeTesting}}}
	tester := both
	tester.types = []plan.Type{plan.TypeTesting}
	given, revisers, hasPlanning = capRemedy(unplanned, []capAgent{implementer, tester})
	if hasPlanning || !slices.Equal(given, []string{"the tester"}) || !slices.Equal(revisers, []string{"the architect", "the tester"}) {
		t.Errorf("capRemedy of a task with no planning step = %q, %q, %v; want the tester given the remedy and revising with the architect", given, revisers, hasPlanning)
	}
}

// assertCapPrompts holds the review round cap's prompts the outbox has queued for key, the rows of
// their kind (record.OutboxKindCapPrompt), in order, to want: each row's role and the claim it is
// published to. Every agent is sent the one text, and that text names the role topic of each agent
// prompted, so each of them can reach the others on Envoy.
func assertCapPrompts(t *testing.T, pool *pgxpool.Pool, key string, want []record.CapPrompt) {
	t.Helper()
	rows, err := pool.Query(t.Context(), `select payload->>'role', payload->>'claim', payload->>'body' from outbox
		where kind = $1 and issue = $2 order by id`, string(record.OutboxKindCapPrompt), key)
	if err != nil {
		t.Fatalf("read the cap's prompts: %v", err)
	}
	got, err := pgx.CollectRows(rows, func(row pgx.CollectableRow) (record.CapPrompt, error) {
		var prompt record.CapPrompt
		err := row.Scan(&prompt.Role, &prompt.Claim, &prompt.Body)
		return prompt, err
	})
	if err != nil {
		t.Fatalf("scan the cap's prompts: %v", err)
	}
	addressed := make([]record.CapPrompt, len(got))
	for i, prompt := range got {
		addressed[i] = record.CapPrompt{Role: prompt.Role, Claim: prompt.Claim}
	}
	if !slices.Equal(addressed, want) {
		t.Fatalf("the cap's prompts of %s go to %+v, want %+v", key, addressed, want)
	}
	for _, prompt := range got {
		if prompt.Body != got[0].Body {
			t.Fatalf("the cap's prompt to the %s reads %q and its prompt to the %s %q, want one text for every agent", prompt.Role, prompt.Body, got[0].Role, got[0].Body)
		}
		for _, to := range want {
			if topic := notify.RoleTopicPrefix + string(to.Claim); !strings.Contains(prompt.Body, topic) {
				t.Fatalf("the cap's prompt %q names no role topic %s of the %s, want the topic of each agent it prompts", prompt.Body, topic, to.Role)
			}
		}
	}
}

// writers is the transactions that wrote the rows query reads, each named once: a row's xmin, which
// the insert of the row gives it, and each later update anew.
func writers(t *testing.T, pool *pgxpool.Pool, query string, args ...any) []string {
	t.Helper()
	rows, err := pool.Query(t.Context(), query, args...)
	if err != nil {
		t.Fatalf("read the writers of %q: %v", query, err)
	}
	named, err := pgx.CollectRows(rows, pgx.RowTo[string])
	if err != nil {
		t.Fatalf("scan the writers of %q: %v", query, err)
	}
	return named
}

// assertCapNotice holds the review round cap's pr-blocked notices of key to one, to the architect,
// whose reason opens with label and the cap's counts (taskLabel, capCounts) and ends naming the
// stalled-work skill (stalledWorkWords).
func assertCapNotice(t *testing.T, pool *pgxpool.Pool, key, label, counts string) {
	t.Helper()
	notices := noticesOf(t, pool, key, "pr-blocked")
	if len(notices) != 1 || notices[0].Role != claim.RoleArchitect || !strings.HasPrefix(notices[0].Reason, label+counts) ||
		!strings.HasSuffix(notices[0].Reason, " "+stalledWorkWords) {
		t.Fatalf("the pr-blocked notices = %+v, want the architect's one, opening with %q and ending with %q", notices, label+counts, stalledWorkWords)
	}
}

// The round that reaches review_round_cap prompts each agent of the task's planning,
// implementation, testing and review steps, in a row of its own (record.CapPrompt) that the outbox
// publishes with keep to that agent's role topic, in the move's own transaction, once for each
// value the cap holds, as the cap's message on the issue goes (recordRound, capAgents, capPrompt).
//
// On the default steps the agents are the planner, the implementer, the tester and the reviewer:
// the owner's acceptance, of the type review, is the owner's, which the notice tells. Every agent
// is sent one prompt, which names the role topic of each of them. The cap's message opens with its
// counts, and the notice carries it. The prompt moves nothing: the issue goes to implementing, and
// no step is held. The outbox holds no cap prompt but the four, and no role message, so none goes
// to the architect, whose word is the pr-blocked notice. The fourth request for changes prompts
// nobody and posts no message: it sends the architect a second pr-blocked notice, one for each
// counted round at or above the cap, whose reason is the counts and the stalled-work skill alone.
//
// A round with an open merge request at the head is a conflict round, and prompts nobody, though
// the rounds behind it are one short of the cap; the counted round after it reaches the cap and
// prompts. On a plan with no planner step, the agents of its other steps are prompted: a
// deployment's own role of the type testing is prompted as the tester is, one of the type
// implementation as the implementer is, and the owner's acceptance is not.
func TestTheReviewRoundCapPromptsTheAgentsOfTheTask(t *testing.T) {
	t.Parallel()
	t.Run("the third request for changes prompts each agent once, in the move's transaction, and the fourth prompts none", func(t *testing.T) {
		pool := migratedPool(t)
		engine := workBackEngine(3)
		seedWorkBackIssue(t, pool, headOne)

		for round := 1; round <= 2; round++ {
			reviewerRequestsChanges(t, pool, engine, strconv.Itoa(round), headOne)
		}
		assertCapPrompts(t, pool, "LEGION-208", nil)
		if messages, blocked := capPosts(t, pool); len(messages) != 0 || blocked != 0 {
			t.Fatalf("two counted rounds posted %q and %d pr-blocked notices, want neither: the cap is 3", messages, blocked)
		}

		reviewerRequestsChanges(t, pool, engine, "3", headOne)
		prompts := promptsTo(t, "LEGION-208", defaultCapAgents...)
		assertCapPrompts(t, pool, "LEGION-208", prompts)
		var all, messages int
		if err := pool.QueryRow(t.Context(), "select count(*) filter (where kind = $1), count(*) filter (where kind = $2) from outbox",
			string(record.OutboxKindCapPrompt), string(record.OutboxKindRoleMessage)).Scan(&all, &messages); err != nil {
			t.Fatalf("count the messages to roles: %v", err)
		}
		if all != len(prompts) || messages != 0 {
			t.Fatalf("the outbox holds %d cap prompts and %d role messages, want the %d prompts and no other message to a role: the architect's word is the pr-blocked notice",
				all, messages, len(prompts))
		}
		prompted := writers(t, pool, "select distinct xmin::text from outbox where issue = $1 and kind = $2", "LEGION-208", string(record.OutboxKindCapPrompt))
		told := writers(t, pool, "select distinct xmin::text from outbox where issue = $1 and kind = 'notice' and payload->>'kind' = 'pr-blocked'", "LEGION-208")
		moved := writers(t, pool, "select xmin::text from issues where key = $1", "LEGION-208")
		if len(prompted) != 1 || len(told) != 1 || len(moved) != 1 || prompted[0] != moved[0] || told[0] != moved[0] {
			t.Fatalf("the prompts were written by transactions %v, the pr-blocked notice by %v and the move into implementing by %v, want one transaction for all three: the prompt goes in the move's own transaction",
				prompted, told, moved)
		}

		counts := capCounts(3, 3, 0)
		posted, blocked := capPosts(t, pool)
		if len(posted) != 1 || !strings.HasPrefix(posted[0], counts) || blocked != 1 {
			t.Fatalf("the cap posted %q and %d pr-blocked notices, want one message opening with %q and one notice", posted, blocked, counts)
		}
		if notices := noticesOf(t, pool, "LEGION-208", "pr-blocked"); len(notices) != 1 || notices[0].Role != claim.RoleArchitect || notices[0].Reason != posted[0]+" "+stalledWorkWords {
			t.Fatalf("the pr-blocked notices = %+v, want the architect's one, carrying the cap's message %q and then %q", notices, posted[0], stalledWorkWords)
		}
		issue := storedIssue(t, pool, "LEGION-208")
		if issue.Phase != phase.Implementing || issue.Hold != nil {
			t.Fatalf("the third request for changes left the issue in %s with hold %+v, want implementing and no hold: the prompt moves nothing and holds no step", issue.Phase, issue.Hold)
		}
		if task := startTask(t, pool, claim.RoleImplementer); task == "" {
			t.Fatalf("the third request for changes started no implementer, want its start")
		}
		if rounds := implementerRounds(t, pool); rounds != 3 {
			t.Fatalf("the implementer's row counts %d review rounds, want 3", rounds)
		}

		reviewerRequestsChanges(t, pool, engine, "4", headOne)
		assertCapPrompts(t, pool, "LEGION-208", prompts)
		if after, blocked := capPosts(t, pool); !slices.Equal(after, posted) || blocked != 2 {
			t.Fatalf("after the fourth request for changes the cap posted %q and %d pr-blocked notices, want still the one message %q and a second notice: the cap prompts and posts once for each value it holds, and tells the architect at each counted round at or above it",
				after, blocked, posted)
		}
		fourth := capCounts(3, 4, 0) + " " + stalledWorkWords
		if notices := noticesOf(t, pool, "LEGION-208", "pr-blocked"); len(notices) != 2 || notices[1].Role != claim.RoleArchitect || notices[1].Reason != fourth {
			t.Fatalf("the pr-blocked notices = %+v, want the fourth round's second one to the architect, carrying %q and naming no prompt, since the round prompted nobody", notices, fourth)
		}
		if rounds := implementerRounds(t, pool); rounds != 4 {
			t.Fatalf("the implementer's row counts %d review rounds after the fourth request, want 4", rounds)
		}
	})

	t.Run("a conflict round prompts nobody, and the counted round after it prompts", func(t *testing.T) {
		pool := migratedPool(t)
		engine := workBackEngine(3)
		seedWorkBackIssue(t, pool, conflictedHead)
		// Two counted rounds stand behind the issue, so one more counted round reaches the cap.
		seedPhase(t, pool, record.PhaseRow{Issue: "LEGION-208", Role: claim.RoleImplementer, Claim: "implement-claim", Rounds: 2})

		marksConflicting(t, pool, engine, conflictedHead)
		asksMergeAfterTechnicalReview(t, pool, engine, "1", conflictedHead)
		reviewAppRequestsChanges(t, pool, engine, "1", conflictedHead)
		if rounds, conflicts := implementerRounds(t, pool), implementerConflictRounds(t, pool); rounds != 3 || conflicts != 1 {
			t.Fatalf("rounds = %d of which %d conflict rounds, want 3 and 1: the request for changes under the open merge request is a conflict round", rounds, conflicts)
		}
		assertCapPrompts(t, pool, "LEGION-208", nil)
		if messages, blocked := capPosts(t, pool); len(messages) != 0 || blocked != 0 {
			t.Fatalf("the conflict round posted %q and %d pr-blocked notices, want neither", messages, blocked)
		}

		mergesForward(t, pool, engine, conflictedHead, mergedHead, time.Date(2026, 9, 24, 0, 0, 0, 0, time.UTC))
		reviewerRequestsChanges(t, pool, engine, "2", mergedHead)
		assertCapPrompts(t, pool, "LEGION-208", promptsTo(t, "LEGION-208", defaultCapAgents...))
		counts := capCounts(3, 3, 1)
		if messages, blocked := capPosts(t, pool); len(messages) != 1 || !strings.HasPrefix(messages[0], counts) || blocked != 1 {
			t.Fatalf("the counted round after the conflict round posted %q and %d pr-blocked notices, want one message opening with %q and one notice", messages, blocked, counts)
		}
	})

	t.Run("a deployment's own role of the type testing is prompted, and the owner's acceptance is not", func(t *testing.T) {
		pool := migratedPool(t)
		// The deployment defines the checker (deploymentRoles), as a plan of a role the deployment
		// does not define stops its task at that step (stopLostRole).
		engine := withDeployment(stepEngine(nil))
		root := stepRoot(t, pool, phase.Admitted)
		seedStepsPlan(t, pool, root.Key, root.Generation, "implementer", "checker", "reviewer", "acceptance:owner")
		if _, err := pool.Exec(t.Context(), "update plan_steps set type = 'testing' where issue = $1 and task = 'a' and role = 'checker'", root.Key); err != nil {
			t.Fatalf("store the type of the checker: %v", err)
		}
		move(t, pool, engine, root.Key, TriggerGateOpened, record.TaskPlace{}, record.PhaseRow{})
		for round := 1; round <= 3; round++ {
			move(t, pool, engine, root.Key, TriggerImplementationReady, record.TaskPlace{}, record.PhaseRow{})
			move(t, pool, engine, root.Key, TriggerStepPassed, record.TaskPlace{}, record.PhaseRow{})
			reviewRequestsChanges(t, pool, engine, root.Key)
		}

		assertCapPrompts(t, pool, root.Key, promptsTo(t, root.Key, claim.RoleImplementer, "checker", claim.RoleReviewer))
		// The notice names the task before its reason, as every notice of a task's returns does on a
		// run with plan rows (taskLabel).
		assertCapNotice(t, pool, root.Key, "task a: ", capCounts(3, 3, 0))
	})

	t.Run("a deployment's own role of the type implementation is prompted", func(t *testing.T) {
		pool := migratedPool(t)
		// The deployment defines the coder as a role of the type implementation, as a plan of a role
		// the deployment does not define stops its task at that step (stopLostRole).
		engine := stepEngine(nil)
		coder := deploymentRoles()
		coder.Roles["coder"] = plan.RoleDef{Name: "coder", Type: plan.TypeImplementation}
		engine.cfg.Deployment = coder
		root := stepRoot(t, pool, phase.Admitted)
		seedStepsPlan(t, pool, root.Key, root.Generation, "coder", "reviewer", "acceptance:owner")
		if _, err := pool.Exec(t.Context(), "update plan_steps set type = 'implementation' where issue = $1 and task = 'a' and role = 'coder'", root.Key); err != nil {
			t.Fatalf("store the type of the coder: %v", err)
		}
		move(t, pool, engine, root.Key, TriggerGateOpened, record.TaskPlace{}, record.PhaseRow{})
		for round := 1; round <= 3; round++ {
			move(t, pool, engine, root.Key, TriggerStepPassed, record.TaskPlace{}, record.PhaseRow{})
			reviewRequestsChanges(t, pool, engine, root.Key)
		}

		assertCapPrompts(t, pool, root.Key, promptsTo(t, root.Key, "coder", claim.RoleReviewer))
		assertCapNotice(t, pool, root.Key, "task a: ", capCounts(3, 3, 0))
	})
}
