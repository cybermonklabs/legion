package workflow

import (
	"encoding/json"
	"reflect"
	"slices"
	"strconv"
	"testing"
	"time"

	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgxpool"

	"github.com/sjawhar/legion/daemon/internal/claim"
	"github.com/sjawhar/legion/daemon/internal/notify"
	"github.com/sjawhar/legion/daemon/internal/phase"
	"github.com/sjawhar/legion/daemon/internal/plan"
	"github.com/sjawhar/legion/daemon/internal/record"
	"github.com/sjawhar/legion/daemon/internal/texts"
)

// capPromptedOnDefault is the sentence the cap's message adds on a run of the default steps with no
// plan rows: the three agents the review round cap prompted, with no task named, as the message's
// task sentence names none on such a run (capPrompted, taskSentence). Each agent's prompt still
// names its task (defaultCapPrompt).
const capPromptedOnDefault = " Legion prompted the implementer, the tester and the reviewer to agree on one list" +
	" of every finding still open, which the implementer records on the issue and closes with one final patch."

// capTopicOf gives the role and role topic the cap prompt records for one agent.
func capTopicOf(t *testing.T, key string, role claim.Role) texts.CapPromptAgent {
	t.Helper()
	return texts.CapPromptAgent{Role: role, Topic: notify.RoleTopicPrefix + treeRoleToken(t, key, role)}
}

// capPromptFacts spells out every fact of a cap of 3 at 3 counted rounds.
func capPromptFacts(key, task string, agents []texts.CapPromptAgent, writer claim.Role) record.CapPrompt {
	return record.CapPrompt{Issue: key, Task: task, Cap: 3, Counted: 3, Agents: agents, Writers: []claim.Role{writer}}
}

func defaultCapPrompt(t *testing.T, key string) record.CapPrompt {
	t.Helper()
	agents := []texts.CapPromptAgent{capTopicOf(t, key, claim.RoleImplementer),
		capTopicOf(t, key, claim.RoleTester), capTopicOf(t, key, claim.RoleReviewer)}
	return capPromptFacts(key, "default", agents, claim.RoleImplementer)
}

// promptsTo gives each recipient its own address with the same cap facts.
func promptsTo(t *testing.T, key string, facts record.CapPrompt, roles ...claim.Role) []record.CapPrompt {
	t.Helper()
	prompts := make([]record.CapPrompt, len(roles))
	for i, role := range roles {
		prompts[i] = facts
		prompts[i].Role, prompts[i].Claim = role, claim.Token(treeRoleToken(t, key, role))
	}
	return prompts
}

// assertCapPrompts holds the review round cap's prompts the outbox has queued for key, the rows of
// their kind (record.OutboxKindCapPrompt), in order, to want.
func assertCapPrompts(t *testing.T, pool *pgxpool.Pool, key string, want []record.CapPrompt) {
	t.Helper()
	rows, err := pool.Query(t.Context(), `select payload from outbox
		where kind = $1 and issue = $2 order by id`, string(record.OutboxKindCapPrompt), key)
	if err != nil {
		t.Fatalf("read the cap's prompts: %v", err)
	}
	got, err := pgx.CollectRows(rows, func(row pgx.CollectableRow) (record.CapPrompt, error) {
		var prompt record.CapPrompt
		var payload []byte
		if err := row.Scan(&payload); err != nil {
			return prompt, err
		}
		err := json.Unmarshal(payload, &prompt)
		return prompt, err
	})
	if err != nil {
		t.Fatalf("scan the cap's prompts: %v", err)
	}
	if len(got) != len(want) || len(got) > 0 && !reflect.DeepEqual(got, want) {
		t.Fatalf("the cap's prompts of %s = %+v, want %+v", key, got, want)
	}
}

func assertCapNotice(t *testing.T, pool *pgxpool.Pool, key, task string, conflicts int, prompted, writers []claim.Role) {
	t.Helper()
	notices := noticesOf(t, pool, key, "pr-blocked")
	if len(notices) != 1 || notices[0].Issue != key || notices[0].Task != task ||
		notices[0].Cap != 3 || notices[0].Counted != 3 || notices[0].ConflictRounds == nil ||
		*notices[0].ConflictRounds != conflicts || !slices.Equal(notices[0].Prompted, prompted) ||
		!slices.Equal(notices[0].Writers, writers) || notices[0].Reason != "" {
		t.Fatalf("pr-blocked notices = %+v, want task %q, cap 3, counted 3, conflicts %d, prompted %v and writers %v",
			notices, task, conflicts, prompted, writers)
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

// The round that reaches review_round_cap prompts each agent of the task's implementation, testing
// and review steps, in a row of its own (record.CapPrompt) that the outbox publishes with keep to
// that agent's role topic, in the move's own transaction, once for each value the cap holds, as the
// architect's pr-blocked notice goes (recordRound, capAgents, CapPrompt).
//
// On the default steps the agents are the implementer, the tester and the reviewer: the planner's
// step is of the type planning, and the owner's acceptance, of the type review, is the owner's,
// which the notice tells. Each prompt names the issue, the task, the count and the three role
// topics, and asks for one list of every open finding and one final patch. The cap's message on
// the issue names the agents it prompted, and the notice names them (prompted) with the writers.
// The prompt moves nothing: the issue goes to implementing, and no step is held. The outbox holds
// no cap prompt but the three, and no role message, so none goes to the architect, whose word is
// the pr-blocked notice. The fourth request for changes prompts nobody and tells the architect
// nothing.
//
// A round with an open merge request at the head is a conflict round, and prompts nobody, though
// the rounds behind it are one short of the cap; the counted round after it reaches the cap and
// prompts. A deployment's own role of the type testing is prompted as the tester is, and the
// owner's acceptance is not. A deployment's own role of the type implementation is the agent that
// records the list and writes the patch, and is not told that it reads that patch.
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
		prompts := promptsTo(t, "LEGION-208", defaultCapPrompt(t, "LEGION-208"), claim.RoleImplementer, claim.RoleTester, claim.RoleReviewer)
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

		want := "Issue reached review_round_cap=3: 3 rounds counted, 0 conflict rounds not counted." + capPromptedOnDefault
		if messages, blocked := capPosts(t, pool); len(messages) != 1 || messages[0] != want || blocked != 1 {
			t.Fatalf("the cap posted %q and %d pr-blocked notices, want one message %q and one notice", messages, blocked, want)
		}
		assertCapNotice(t, pool, "LEGION-208", "", 0,
			[]claim.Role{claim.RoleImplementer, claim.RoleTester, claim.RoleReviewer}, []claim.Role{claim.RoleImplementer})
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
		if messages, blocked := capPosts(t, pool); len(messages) != 1 || messages[0] != want || blocked != 1 {
			t.Fatalf("after the fourth request for changes the cap posted %q and %d pr-blocked notices, want still the one message %q and the one notice: the cap prompts and tells once for each value it holds",
				messages, blocked, want)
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
		assertCapPrompts(t, pool, "LEGION-208", promptsTo(t, "LEGION-208", defaultCapPrompt(t, "LEGION-208"), claim.RoleImplementer, claim.RoleTester, claim.RoleReviewer))
		want := "Issue reached review_round_cap=3: 3 rounds counted, 1 conflict rounds not counted." + capPromptedOnDefault
		if messages, blocked := capPosts(t, pool); len(messages) != 1 || messages[0] != want || blocked != 1 {
			t.Fatalf("the counted round after the conflict round posted %q and %d pr-blocked notices, want one message %q and one notice", messages, blocked, want)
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

		topics := []texts.CapPromptAgent{capTopicOf(t, root.Key, claim.RoleImplementer),
			capTopicOf(t, root.Key, "checker"), capTopicOf(t, root.Key, claim.RoleReviewer)}
		body := capPromptFacts(root.Key, "a", topics, claim.RoleImplementer)
		assertCapPrompts(t, pool, root.Key, promptsTo(t, root.Key, body, claim.RoleImplementer, "checker", claim.RoleReviewer))
		assertCapNotice(t, pool, root.Key, "a", 0,
			[]claim.Role{claim.RoleImplementer, "checker", claim.RoleReviewer}, []claim.Role{claim.RoleImplementer})
	})

	t.Run("a deployment's own role of the type implementation writes the patch and reads none", func(t *testing.T) {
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

		topics := []texts.CapPromptAgent{capTopicOf(t, root.Key, "coder"), capTopicOf(t, root.Key, claim.RoleReviewer)}
		body := capPromptFacts(root.Key, "a", topics, "coder")
		assertCapPrompts(t, pool, root.Key, promptsTo(t, root.Key, body, "coder", claim.RoleReviewer))
		assertCapNotice(t, pool, root.Key, "a", 0,
			[]claim.Role{"coder", claim.RoleReviewer}, []claim.Role{"coder"})
	})
}
