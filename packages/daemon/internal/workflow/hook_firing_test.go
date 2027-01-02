package workflow

import (
	"context"
	"encoding/json"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"testing"

	"github.com/jackc/pgx/v5/pgxpool"

	"github.com/sjawhar/legion/daemon/internal/claim"
	"github.com/sjawhar/legion/daemon/internal/config"
	"github.com/sjawhar/legion/daemon/internal/intake"
	"github.com/sjawhar/legion/daemon/internal/phase"
	"github.com/sjawhar/legion/daemon/internal/plan"
	"github.com/sjawhar/legion/daemon/internal/record"
)

func hookPrompts(t *testing.T, pool *pgxpool.Pool) []record.HookPrompt {
	t.Helper()
	rows, err := pool.Query(context.Background(), "select payload from outbox where kind = 'hook_prompt' order by id")
	if err != nil {
		t.Fatalf("read the hook prompts: %v", err)
	}
	defer rows.Close()
	prompts := []record.HookPrompt{}
	for rows.Next() {
		var payload []byte
		if err := rows.Scan(&payload); err != nil {
			t.Fatalf("scan a hook prompt: %v", err)
		}
		prompt := record.HookPrompt{}
		if err := json.Unmarshal(payload, &prompt); err != nil {
			t.Fatalf("decode the hook prompt %s: %v", payload, err)
		}
		prompts = append(prompts, prompt)
	}
	if err := rows.Err(); err != nil {
		t.Fatalf("iterate the hook prompts: %v", err)
	}
	return prompts
}

func firingMessages(t *testing.T, pool *pgxpool.Pool) []string {
	t.Helper()
	posted := []string{}
	for _, body := range messageBodies(t, pool) {
		if strings.HasPrefix(body, "Legion hook ") {
			posted = append(posted, body)
		}
	}
	return posted
}

func promptRoles(prompts []record.HookPrompt) []string {
	roles := make([]string, 0, len(prompts))
	for _, prompt := range prompts {
		roles = append(roles, string(prompt.Role))
	}
	return roles
}

const (
	readTheThreads = "Read the review threads of this pull request again, and say what the round keeps missing."
	saySoFar       = "Say what you have done so far and what is in your way."
)

func TestAFiringReachesEachRoleItNames(t *testing.T) {
	t.Parallel()
	oneFiring := Hook{Name: "work-back", On: HookEventWorkBack, Every: 1,
		Roles:  []claim.Role{claim.RoleImplementer, claim.RoleTester, claim.RoleReviewer, claim.RoleImplementer},
		Prompt: saySoFar}

	t.Run("one role message for each role the hook names", func(t *testing.T) {
		pool := migratedPool(t)
		engine := workBackEngine(oneFiring)
		seedWorkBackIssue(t, pool, "h0")

		testerFails(t, pool, engine, "1")

		prompts := hookPrompts(t, pool)
		if want := []string{"implementer", "tester", "reviewer"}; !sameStrings(promptRoles(prompts), want) {
			t.Fatalf("the firing addressed %v, want %v: one message for each role the hook names, in the hook's own order, and the role it names twice reached once",
				promptRoles(prompts), want)
		}
		for _, prompt := range prompts {
			if prompt.Hook != "work-back" || prompt.From != phase.Testing || prompt.To != phase.Implementing ||
				prompt.Count != 1 || prompt.PullRequest != "sjawhar/legion#42" || !strings.Contains(prompt.Prompt, saySoFar) {
				t.Fatalf("the %s's message = %+v, want the work-back hook's firing at 1 move back from testing to implementing, naming pull request sjawhar/legion#42 and carrying the hook's own words",
					prompt.Role, prompt)
			}
			if count := prompt.Counts["testing-implementing"]; count != 1 || len(prompt.Counts) != 1 {
				t.Fatalf("the %s's message carries the counts %v, want the one move back the issue has made, under testing-implementing", prompt.Role, prompt.Counts)
			}
		}
	})

	t.Run("an issue with no pull request recorded", func(t *testing.T) {
		pool := migratedPool(t)
		engine := workBackEngine(oneFiring)
		standsIn(t, pool, phase.Implementing, "in_progress")
		seedPhase(t, pool, record.PhaseRow{Issue: "LEGION-208", Role: claim.RoleImplementer, Claim: wakeTokenOf(t, "LEGION-208", claim.RoleImplementer)})

		architectMovesBack(t, pool, engine, phase.Planning)

		prompts := hookPrompts(t, pool)
		if len(prompts) != 3 {
			t.Fatalf("the firing wrote %d role messages, want the 3 roles the hook names", len(prompts))
		}
		for _, prompt := range prompts {
			if prompt.PullRequest != "" {
				t.Fatalf("the %s's message names pull request %q, want none: the issue has no pull request recorded", prompt.Role, prompt.PullRequest)
			}
			if message := prompt.Message("LEGION-208"); strings.Contains(message, "Pull request") {
				t.Fatalf("the %s reads %q, want no pull-request sentence in it", prompt.Role, message)
			}
		}
	})

	t.Run("each hook that fires writes its own message, not Legion's shipped words", func(t *testing.T) {
		pool := migratedPool(t)
		engine := workBackEngine(
			Hook{Name: "work-back", On: HookEventWorkBack, Every: 1, Roles: []claim.Role{claim.RoleImplementer}, Prompt: saySoFar},
			Hook{Name: "review-loop", On: HookEventWorkBack, Every: 1, Roles: []claim.Role{claim.RoleReviewer}, Prompt: readTheThreads})
		seedWorkBackIssue(t, pool, "h0")

		testerFails(t, pool, engine, "1")

		prompts := hookPrompts(t, pool)
		if len(prompts) != 2 {
			t.Fatalf("the two hooks wrote %d role messages, want one each: %+v", len(prompts), prompts)
		}
		for _, prompt := range prompts {
			words, other := saySoFar, readTheThreads
			switch prompt.Hook {
			case "work-back":
			case "review-loop":
				words, other = readTheThreads, saySoFar
			default:
				t.Fatalf("a message names hook %q, which no hook of this engine is called", prompt.Hook)
			}
			if !strings.Contains(prompt.Prompt, words) || strings.Contains(prompt.Prompt, other) {
				t.Fatalf("the %s's message from hook %s carries %q, want its own hook's words %q and not the other hook's %q",
					prompt.Role, prompt.Hook, prompt.Prompt, words, other)
			}
			if message := prompt.Message("LEGION-208"); strings.Contains(message, config.DefaultWorkBackPrompt) {
				t.Fatalf("the %s reads %q, want the words of hook %s and not the ones Legion ships with no hooks configured", prompt.Role, message, prompt.Hook)
			}
		}
		if hooks := []string{prompts[0].Hook, prompts[1].Hook}; !slices.Contains(hooks, "work-back") || !slices.Contains(hooks, "review-loop") {
			t.Fatalf("the messages came from hooks %v, want one from each of the two hooks that fired", hooks)
		}
	})
}

func TestAWorkBackHookPromptsOnlyTheRolesOfItsTasksLine(t *testing.T) {
	t.Parallel()
	pool := migratedPool(t)
	engine := stepEngine(nil)
	engine.cfg.Hooks = []Hook{{Name: "work-back", On: HookEventWorkBack, Every: 1,
		Roles: []claim.Role{claim.RoleImplementer, claim.RoleTester, claim.RoleReviewer}, Prompt: saySoFar}}
	root := stepRoot(t, pool, phase.Admitted)
	seedStepsPlan(t, pool, root.Key, root.Generation, "implementer", "reviewer")
	move(t, pool, engine, root.Key, TriggerGateOpened, record.TaskPlace{}, record.PhaseRow{})
	move(t, pool, engine, root.Key, TriggerImplementationReady, record.TaskPlace{}, record.PhaseRow{})
	move(t, pool, engine, root.Key, TriggerReviewRejected, record.TaskPlace{}, record.PhaseRow{})

	if got := issueAt(t, pool, root.Key); got != phase.Implementing {
		t.Fatalf("%s stands in %s after the review's request for changes, want implementing: the return fires the hook", root.Key, got)
	}
	prompts := hookPrompts(t, pool)
	if want := []string{"implementer", "reviewer"}; !sameStrings(promptRoles(prompts), want) {
		t.Fatalf("the hook prompted %v, want %v: the roles of task a's line, and not the tester, whom the hook names and the line does not",
			promptRoles(prompts), want)
	}
	posted := firingMessages(t, pool)
	if len(posted) != 1 || !strings.Contains(posted[0], "Prompted: implementer, reviewer.") {
		t.Fatalf("the hook's comments on the issue = %q, want one naming the implementer and the reviewer as the roles it prompted", posted)
	}
}

func TestAWorkBackHookReachesTheNumberedImplementerBeforeItsNextRunStarts(t *testing.T) {
	t.Parallel()
	pool := migratedPool(t)
	engine := stepEngine(nil)
	engine.cfg.Hooks = []Hook{{Name: "work-back", On: HookEventWorkBack, Every: 1,
		Roles: []claim.Role{claim.RoleImplementer}, Prompt: saySoFar}}
	root, implemented, tester := numberedImplementerAtTesting(t, pool, engine)

	applyRefusingNothing(t, pool, engine, intake.HandoffComplete{Issue: root.Key, Generation: root.Generation,
		Task: "a", Role: claim.RoleTester, Claim: tester.Claim, Entry: tester.Entry.Entry, Commit: "head",
		Verdict: "fail", Summary: "the implementation needs a fix", HandoffRecord: "numbered-test", HandoffVersion: 1})

	prompts := hookPrompts(t, pool)
	if len(prompts) != 1 || prompts[0].Role != claim.RoleImplementer || prompts[0].Claim != implemented.Claim {
		t.Fatalf("the return's hook recipients = %+v, want only the ended implementation run's numbered claim %s", prompts, implemented.Claim)
	}
	next := entryOf(t, pool, root.Key, claim.RoleImplementer)
	if next.Ref.Task() != implemented.Ref.Task() || next.Ref.Position() != implemented.Ref.Position() ||
		next.Ref.Starts() <= implemented.Ref.Starts() || next.Claim != implemented.Claim || next.Mark != record.RunOpen {
		t.Fatalf("the run started after the hook = %+v, want the same numbered worker on a newer run of %+v", next, implemented.Ref)
	}
}

func TestAFiringPassesOverARoleThePlanOfTheIssueDefines(t *testing.T) {
	t.Parallel()
	pool := migratedPool(t)
	engine := stepEngine(nil)
	engine.cfg.Hooks = []Hook{
		{Name: "work-back", On: HookEventWorkBack, Every: 1, Roles: []claim.Role{claim.RoleImplementer, "prober"}, Prompt: saySoFar},
		{Name: "probe-back", On: HookEventWorkBack, Every: 1, Roles: []claim.Role{"prober"}, Prompt: readTheThreads},
	}
	root := stepRoot(t, pool, phase.Admitted)
	seedPhase(t, pool, record.PhaseRow{Issue: root.Key, Role: claim.RoleImplementer, Claim: countedClaim(t, root.Key)})
	seedStepsPlanDefining(t, pool, root.Key, root.Generation, map[string]plan.Type{"prober": plan.TypeTesting}, "implementer", "tester", "reviewer")
	move(t, pool, engine, root.Key, TriggerGateOpened, record.TaskPlace{}, record.PhaseRow{})

	testsFail(t, pool, engine, root.Key, 1)

	if roles := promptRoles(hookPrompts(t, pool)); !sameStrings(roles, []string{"implementer"}) {
		t.Fatalf("the firings addressed %v, want the implementer alone: the plan of %s defines prober", roles, root.Key)
	}
	posted := firingMessages(t, pool)
	if len(posted) != 1 || !strings.HasPrefix(posted[0], "Legion hook work-back ") {
		t.Fatalf("the firings posted %q on the issue, want one, of work-back: probe-back reached nobody", posted)
	}
	if _, said, _ := strings.Cut(posted[0], " Prompted: "); !strings.HasPrefix(said, "implementer.") {
		t.Fatalf("the firing posted %q on the issue, want it to say it prompted the implementer alone", posted[0])
	}
}

// hooksOfTheFile loads a legion.yaml that ends with hooks, as the daemon does at its boot, and
// returns the hooks the daemon hands the engine for it.
func hooksOfTheFile(t *testing.T, hooks string) []Hook {
	t.Helper()
	path := filepath.Join(t.TempDir(), "legion.yaml")
	if err := os.WriteFile(path, []byte(modelsFile("[m-a]")+hooks), 0o600); err != nil {
		t.Fatal(err)
	}
	cfg, err := config.Load(path, func(string) string { return "" })
	if err != nil {
		t.Fatalf("Load of a file that ends with %q: %v", hooks, err)
	}
	running := []Hook{}
	for _, hook := range cfg.Hooks {
		running = append(running, Hook{Name: hook.Name, On: hook.On, Moves: hook.Moves, Every: hook.Every, Roles: hook.Roles, Prompt: hook.Prompt})
	}
	return running
}

func TestADeploymentThatNamesNoHookPromptsNoRoleAtItsMovesBack(t *testing.T) {
	t.Parallel()
	for _, tc := range []struct {
		name, hooks string
		prompted    []string
		posted      string
	}{
		{name: "a file with no hooks key"},
		{
			name: "a file that names the hook, the control that the same moves fire a hook the file names",
			hooks: "hooks:\n  - name: work-back\n    on: work_back\n    every: 5\n" +
				"    roles: [implementer, tester, reviewer]\n    prompt: " + saySoFar + "\n",
			prompted: []string{"implementer", "tester", "reviewer"},
			posted:   "Legion hook work-back fired at 5 moves back: testing to implementing.",
		},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			pool := migratedPool(t)
			engine := stepEngine(nil)
			engine.cfg.Hooks = hooksOfTheFile(t, tc.hooks)
			root := stepRoot(t, pool, phase.Admitted)
			seedStepsPlan(t, pool, root.Key, root.Generation, "implementer", "tester", "reviewer")
			move(t, pool, engine, root.Key, TriggerGateOpened, record.TaskPlace{}, record.PhaseRow{})
			for range 3 {
				move(t, pool, engine, root.Key, TriggerImplementationReady, record.TaskPlace{}, record.PhaseRow{})
				move(t, pool, engine, root.Key, TriggerTesterPassed, record.TaskPlace{}, record.PhaseRow{})
				reviewRequestsChanges(t, pool, engine, root.Key)
			}
			testsFail(t, pool, engine, root.Key, 2)

			moves := 0
			for _, count := range taskCounts(t, pool, engine, root.Key, root.Generation).BackwardMoves {
				moves += count
			}
			if moves != 5 {
				t.Fatalf("task a counts %d moves back, want 5: three rejected reviews and two failed tests", moves)
			}
			if roles := promptRoles(hookPrompts(t, pool)); !sameStrings(roles, tc.prompted) {
				t.Fatalf("the five moves back prompted %v, want %v", roles, tc.prompted)
			}
			posted := firingMessages(t, pool)
			switch {
			case tc.posted == "" && len(posted) != 0:
				t.Fatalf("the five moves back posted %q on the issue, want no hook's line: the file names no hook", posted)
			case tc.posted != "" && (len(posted) != 1 || !strings.HasPrefix(posted[0], tc.posted)):
				t.Fatalf("the five moves back posted %q on the issue, want one line that starts %q", posted, tc.posted)
			}
		})
	}
}
