package workflow

import (
	"context"
	"encoding/json"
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

// hookPrompts is every role message a hook firing wrote, oldest first, decoded as the outbox
// runner decodes one before it publishes it (record.HookPrompt).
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

// firingMessages is every message a firing posted on the issue, oldest first: the one line a
// reader of a fleet greps the firings out by (fireHook).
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

// promptRoles is the roles the firing's role messages are addressed to, in the order they were
// written.
func promptRoles(prompts []record.HookPrompt) []string {
	roles := make([]string, 0, len(prompts))
	for _, prompt := range prompts {
		roles = append(roles, string(prompt.Role))
	}
	return roles
}

// firingPrompt is the words of one hook of these proofs, written out so that a message can be
// read against the hook that fired it rather than against the words Legion ships
// (config.DefaultWorkBackPrompt).
const (
	readTheThreads = "Read the review threads of this pull request again, and say what the round keeps missing."
	saySoFar       = "Say what you have done so far and what is in your way."
)

// A firing reaches each role the hook names, and says the same thing on the issue.
//
// The four cases hold the whole of what a firing writes: one role message for each role the hook
// names, addressed to that role and carrying the hook's own words; one message on the issue
// naming the hook, the move, the count and the roles it reached; the pull request named where the
// issue has one and left out where it has none; and the words of each message the hook's own,
// never Legion's shipped default. The run walks the default plan an issue that ran with no plan
// rows takes at the upgrade (seedAt), so each prompt names its task first (`task default: `,
// taskLabel) and the message on the issue ends naming it (` Task: default.`, taskSentence).
func TestAFiringReachesEachRoleItNames(t *testing.T) {
	t.Parallel()
	// The hook of the first three cases: one role named twice, which reaches that role once, and
	// an every of 1, so the first move back of the issue fires it.
	oneFiring := Hook{Name: "work-back", On: HookEventWorkBack, Every: 1,
		Roles:  []claim.Role{claim.RoleImplementer, claim.RoleTester, claim.RoleReviewer, claim.RoleImplementer},
		Prompt: saySoFar}

	t.Run("one role message for each role the hook names, and one message on the issue", func(t *testing.T) {
		pool := migratedPool(t)
		engine := workBackEngine(50, oneFiring)
		seedWorkBackIssue(t, pool, "h0")

		testerFails(t, pool, engine, "1")

		prompts := hookPrompts(t, pool)
		if want := []string{"implementer", "tester", "reviewer"}; !sameStrings(promptRoles(prompts), want) {
			t.Fatalf("the firing addressed %v, want %v: one message for each role the hook names, in the hook's own order, and the role it names twice reached once",
				promptRoles(prompts), want)
		}
		for _, prompt := range prompts {
			if prompt.Hook != "work-back" || prompt.From != phase.Testing || prompt.To != phase.Implementing ||
				prompt.Count != 1 || prompt.PullRequest != "sjawhar/legion#42" || prompt.Prompt != "task default: "+saySoFar {
				t.Fatalf("the %s's message = %+v, want the work-back hook's firing at 1 move back from testing to implementing, naming pull request sjawhar/legion#42 and carrying the hook's own words",
					prompt.Role, prompt)
			}
			if count := prompt.Counts["testing-implementing"]; count != 1 || len(prompt.Counts) != 1 {
				t.Fatalf("the %s's message carries the counts %v, want the one move back the issue has made, under testing-implementing", prompt.Role, prompt.Counts)
			}
		}
		want := "Legion hook work-back fired at 1 moves back: testing to implementing. Prompted: implementer, tester, reviewer. Task: default."
		if posted := firingMessages(t, pool); !sameStrings(posted, []string{want}) {
			t.Fatalf("the firing posted %q on the issue, want the one message %q", posted, want)
		}
	})

	t.Run("an issue whose reviewer has never started", func(t *testing.T) {
		pool := migratedPool(t)
		engine := workBackEngine(50, oneFiring)
		seedWorkBackIssue(t, pool, "h0")

		// The move is the tester's, so no fact of this run writes the reviewer a phases row: the
		// reviewer has run no phase, holds no claim and no session, and the hook names it all the
		// same.
		testerFails(t, pool, engine, "1")

		var reviewerRows int
		if err := pool.QueryRow(context.Background(),
			"select count(*) from phases where issue = 'LEGION-208' and role = 'reviewer'").Scan(&reviewerRows); err != nil {
			t.Fatalf("count the reviewer's phase rows: %v", err)
		}
		if reviewerRows != 0 {
			t.Fatalf("the issue holds %d reviewer phase rows, want none: this case is of an issue whose reviewer has never started", reviewerRows)
		}
		prompts := hookPrompts(t, pool)
		if want := []string{"implementer", "tester", "reviewer"}; !sameStrings(promptRoles(prompts), want) {
			t.Fatalf("the firing addressed %v, want %v: the firing addresses the roles the hook names, and the outbox decides later what it can deliver",
				promptRoles(prompts), want)
		}
		want := "Legion hook work-back fired at 1 moves back: testing to implementing. Prompted: implementer, tester, reviewer. Task: default."
		if posted := firingMessages(t, pool); !sameStrings(posted, []string{want}) {
			t.Fatalf("the firing posted %q on the issue, want the one message %q, naming the three roles the hook names", posted, want)
		}
	})

	t.Run("an issue with no pull request recorded", func(t *testing.T) {
		pool := migratedPool(t)
		engine := workBackEngine(50, oneFiring)
		// No pull request is recorded: a hook can fire on a move made before the implementer has
		// opened one.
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

	t.Run("the words of each message are its own hook's", func(t *testing.T) {
		pool := migratedPool(t)
		// Two hooks fire on the one move, each with words of its own, so a message is read
		// against the hook that wrote it and not against the words Legion ships.
		engine := workBackEngine(50,
			Hook{Name: "work-back", On: HookEventWorkBack, Every: 1, Roles: []claim.Role{claim.RoleImplementer}, Prompt: saySoFar},
			Hook{Name: "review-loop", On: HookEventWorkBack, Every: 1, Roles: []claim.Role{claim.RoleReviewer}, Prompt: readTheThreads})
		seedWorkBackIssue(t, pool, "h0")

		testerFails(t, pool, engine, "1")

		prompts := hookPrompts(t, pool)
		if len(prompts) != 2 {
			t.Fatalf("the two hooks wrote %d role messages, want one each: %+v", len(prompts), prompts)
		}
		for _, prompt := range prompts {
			words := map[string]string{"work-back": saySoFar, "review-loop": readTheThreads}[prompt.Hook]
			if words == "" {
				t.Fatalf("a message names hook %q, which no hook of this engine is called", prompt.Hook)
			}
			if prompt.Prompt != "task default: "+words {
				t.Fatalf("the %s's message from hook %s carries %q, want its own hook's words %q", prompt.Role, prompt.Hook, prompt.Prompt, "task default: "+words)
			}
			message := prompt.Message("LEGION-208")
			// The words stand between the daemon's header and the daemon's counts, each marked
			// off by a blank line, so the counts the shipped words point at are below them.
			if !strings.Contains(message, "\n\ntask default: "+words+"\n\nMoves back this hook counts:") {
				t.Fatalf("the %s reads %q, want its own hook's words %q between the header and the counts", prompt.Role, message, "task default: "+words)
			}
			if strings.Contains(message, config.DefaultWorkBackPrompt) {
				t.Fatalf("the %s reads %q, want the words of hook %s and not the ones Legion ships with no hooks configured", prompt.Role, message, prompt.Hook)
			}
		}
		if hooks := []string{prompts[0].Hook, prompts[1].Hook}; !slices.Contains(hooks, "work-back") || !slices.Contains(hooks, "review-loop") {
			t.Fatalf("the messages came from hooks %v, want one from each of the two hooks that fired", hooks)
		}
	})
}

// A work-back hook prompts the roles of the line of the task whose return fired it, and no other:
// task a of a plan of one, `implementer reviewer`, has no tester's step, so a hook that names the
// implementer, the tester and the reviewer, fired by the review's request for changes, prompts the
// implementer and the reviewer and not the tester, and its message on the issue names the two it
// reached. It is the one change of behavior the step-run row makes: before it, a plan of one task
// prompted every role the hook names.
//
// The fault it catches is a hook that prompts a role with no step on its task's line (its control:
// fireHook's `if !taskWorks(s.walk, role)` read as `if false && !taskWorks(s.walk, role)`, under
// which the tester is prompted too).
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
		t.Fatalf("the hook's messages on the issue = %q, want one naming the implementer and the reviewer as the roles it prompted", posted)
	}
}

// The return fires its hook before the new implementation run starts. The prior numbered
// implementer's ended run, not the role's own token, owns that task/place's work.
// Negative control: restore fireHook's OpenRuns read and taskWorkerNamedIn selection; the claim
// assertion below receives "" (the role's own token) instead of the completed numbered claim.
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

// unkeyedLineAt gives LEGION-208 the owner's plan of one task a whose steps are words, none of them
// keyed, so the second step of a role is a second agent of that role on a claim of its own,
// `<role>-2` (record.NameAgents). It opens the gate and completes each step before step n as the
// agent its run was started on, a review by its approval and a test by its pass, so the task stands
// at step n, whose run is open, and answers the root.
func unkeyedLineAt(t *testing.T, pool *pgxpool.Pool, engine *Engine, n int, words ...string) record.Issue {
	t.Helper()
	root := stepRoot(t, pool, phase.Admitted)
	mustTake(t, "the owner's plan", applyFacts(t, pool, engine)(planID(root.Key, root.Generation, 1), ownersPlan(t, root.Key, root.Generation, 1,
		givenTask(t, "Build the widget.", words...))))
	move(t, pool, engine, root.Key, TriggerGateOpened, record.TaskPlace{}, record.PhaseRow{})
	reports := map[claim.Role]int{}
	for _, word := range words[:n-1] {
		role := claim.Role(word)
		reports[role]++
		completesAs(t, pool, engine, role, entryOf(t, pool, root.Key, role).Claim, word, reports[role], "head")
		if role == claim.RoleReviewer {
			move(t, pool, engine, root.Key, TriggerReviewApproved, record.TaskPlace{}, record.PhaseRow{})
		}
	}
	return root
}

// A move back between two steps of one phase prompts the agent of the step it goes back to. The
// owner's line `implementer reviewer implementer tester` names no key, so step 1's agent is the
// implementer and step 3's a second agent of the role, implementer-2, on a claim of its own
// (record.NameAgents). implementer-2's move back to implementing from step 3 returns the task to
// step 1, and the hook it fires reaches the claim the next run at step 1 starts on, the
// implementer's, and not implementer-2, whose step the move leaves.
//
// Negative control: fireHook reads the workers at the place the move leaves (its line
// `next.walk.Place = s.walk.nextRunPlace(role, row.ToPlace)` read as
// `next.walk.Place = s.walk.Place`), and the prompt reaches implementer-2's claim.
func TestAMoveBackWithinOnePhasePromptsTheAgentOfTheStepItReturnsTo(t *testing.T) {
	t.Parallel()
	pool := migratedPool(t)
	engine := stepEngine(nil)
	engine.cfg.Hooks = []Hook{{Name: "work-back", On: HookEventWorkBack, Every: 1,
		Roles: []claim.Role{claim.RoleImplementer}, Prompt: saySoFar}}
	root := unkeyedLineAt(t, pool, engine, 3, "implementer", "reviewer", "implementer", "tester")
	first := roleEntryRuns(t, pool, root.Key, claim.RoleImplementer)[rowStep{"a", 1}]
	second := entryOf(t, pool, root.Key, claim.RoleImplementer)
	if first.Claim != agentClaim(t, root.Key, "implementer") || first.Ref.Position() != 1 ||
		second.Claim != agentClaim(t, root.Key, "implementer-2") || second.Ref.Position() != 3 || second.Mark != record.RunOpen {
		t.Fatalf("the implementer's runs = %+v at step 1 and %+v at step 3, want the implementer's ended run at step 1 and implementer-2's open run at step 3", first, second)
	}

	applyRefusingNothing(t, pool, engine, intake.BackwardMove{Issue: root.Key, Requester: claim.RoleImplementer, To: phase.Implementing,
		Reason: "step 1's schema needs changing", By: second.Claim})

	assertWalksAt(t, pool, engine, root.Key, phase.Implementing, stepPlace(1))
	prompts := hookPrompts(t, pool)
	if len(prompts) != 1 {
		t.Fatalf("the move back wrote the hook prompts %+v, want one", prompts)
	}
	reached, err := record.ClaimOrOwn("legion", root.Key, prompts[0].Role, prompts[0].Claim)
	if err != nil || prompts[0].Role != claim.RoleImplementer || reached != first.Claim {
		t.Fatalf("the hook prompt %+v reaches %q (%v), want step 1's claim %q, where the work goes back to", prompts[0], reached, err, first.Claim)
	}
	next := entryOf(t, pool, root.Key, claim.RoleImplementer)
	if next.Ref.Position() != 1 || next.Ref.Starts() <= first.Ref.Starts() || next.Claim != first.Claim || next.Mark != record.RunOpen {
		t.Fatalf("the run started after the hook = %+v, want a newer run of step 1 %+v on the claim the prompt reached", next, first.Ref)
	}
}

// A move back prompts each role its hook names at that role's next run after the return: from the
// place the move goes to, the task runs each of its steps again in order, so the role's first step
// at or after that place, else its latest step before it (Walk.nextRunPlace). Each line names no
// key, so the second step of a role is that role's second agent, `<role>-2` (record.NameAgents),
// and a role whose two steps stand on both sides of the place is told at the later one:
//
//   - `implementer reviewer implementer reviewer`: reviewer-2's move back to implementing from
//     step 4 returns the task to step 3, and reaches implementer-2 and reviewer-2;
//   - `implementer tester implementer tester`: tester-2's fail naming step 3 reaches
//     implementer-2 and tester-2;
//   - `implementer reviewer implementer tester reviewer`: the tester's fail naming step 3 reaches
//     reviewer-2 at step 5, which no run has started yet, by the claim its planned step names
//     (entryWorker);
//   - the same line, reviewer-2's move back to testing from step 5: the implementer has no step at
//     or after step 4, so it is told at its latest step before it, implementer-2's step 3.
//
// Each row reads every prompt's claim through record.ClaimOrOwn, and the next run of the role of
// the step the work goes back to starts there on the claim its prompt named.
//
// Negative controls: fireHook's line `next.walk.Place = s.walk.nextRunPlace(role, row.ToPlace)`
// read as `next.walk.Place = row.ToPlace`, the role's row rule at the place the move goes to,
// prompts step 2's reviewer or tester in every row; and its claim of a step no run has started
// read at that place (`entryWorker(next, role, run)` handed s standing at row.ToPlace) prompts step
// 2's reviewer in the third row.
func TestAWorkBackHookPromptsEachRoleAtItsNextRunAfterTheReturn(t *testing.T) {
	t.Parallel()
	type told struct {
		role  claim.Role
		agent claim.Agent
	}
	type back func(t *testing.T, pool *pgxpool.Pool, engine *Engine, root record.Issue)
	movesBack := func(role claim.Role, agent claim.Agent, to phase.Phase) back {
		return func(t *testing.T, pool *pgxpool.Pool, engine *Engine, root record.Issue) {
			t.Helper()
			applyRefusingNothing(t, pool, engine, intake.BackwardMove{Issue: root.Key, Requester: role, To: to,
				Reason: "the change needs another pass", By: agentClaim(t, root.Key, agent)})
		}
	}
	failsNaming := func(step int) back {
		return func(t *testing.T, pool *pgxpool.Pool, engine *Engine, root record.Issue) {
			t.Helper()
			tester := entryOf(t, pool, root.Key, claim.RoleTester)
			applyRefusingNothing(t, pool, engine, intake.HandoffComplete{Issue: root.Key, Generation: root.Generation,
				Task: "a", Role: claim.RoleTester, Claim: tester.Claim, Entry: tester.Entry.Entry, Commit: "head",
				Verdict: "fail", ReturnTo: step, Summary: "the implementation needs changing",
				HandoffRecord: "tester-return", HandoffVersion: 1})
		}
	}
	fiveSteps := []string{"implementer", "reviewer", "implementer", "tester", "reviewer"}
	for _, tc := range []struct {
		name  string
		words []string
		at    int
		back  back
		to    int
		stand phase.Phase
		want  []told
	}{
		{name: "a review's move back between the reviewer's two steps", words: []string{"implementer", "reviewer", "implementer", "reviewer"},
			at: 4, back: movesBack(claim.RoleReviewer, "reviewer-2", phase.Implementing), to: 3, stand: phase.Implementing,
			want: []told{{claim.RoleImplementer, "implementer-2"}, {claim.RoleReviewer, "reviewer-2"}}},
		{name: "a test's fail between the tester's two steps", words: []string{"implementer", "tester", "implementer", "tester"},
			at: 4, back: failsNaming(3), to: 3, stand: phase.Implementing,
			want: []told{{claim.RoleImplementer, "implementer-2"}, {claim.RoleTester, "tester-2"}}},
		{name: "a role whose next step has not started", words: fiveSteps,
			at: 4, back: failsNaming(3), to: 3, stand: phase.Implementing,
			want: []told{{claim.RoleImplementer, "implementer-2"}, {claim.RoleTester, "tester"}, {claim.RoleReviewer, "reviewer-2"}}},
		{name: "a role with no step at or after the place", words: fiveSteps,
			at: 5, back: movesBack(claim.RoleReviewer, "reviewer-2", phase.Testing), to: 4, stand: phase.Testing,
			want: []told{{claim.RoleImplementer, "implementer-2"}, {claim.RoleTester, "tester"}, {claim.RoleReviewer, "reviewer-2"}}},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			pool := migratedPool(t)
			engine := stepEngine(nil)
			engine.cfg.Hooks = []Hook{{Name: "work-back", On: HookEventWorkBack, Every: 1,
				Roles: []claim.Role{claim.RoleImplementer, claim.RoleTester, claim.RoleReviewer}, Prompt: saySoFar}}
			root := unkeyedLineAt(t, pool, engine, tc.at, tc.words...)
			returnsTo := claim.Role(tc.words[tc.to-1])
			ended := roleEntryRuns(t, pool, root.Key, returnsTo)[rowStep{"a", tc.to}]

			tc.back(t, pool, engine, root)

			assertWalksAt(t, pool, engine, root.Key, tc.stand, stepPlace(tc.to))
			prompts := hookPrompts(t, pool)
			if len(prompts) != len(tc.want) {
				t.Fatalf("the move back wrote the hook prompts %+v, want one to each of %+v", prompts, tc.want)
			}
			var named claim.Token
			for i, want := range tc.want {
				reached, err := record.ClaimOrOwn("legion", root.Key, prompts[i].Role, prompts[i].Claim)
				if err != nil || prompts[i].Role != want.role || reached != agentClaim(t, root.Key, want.agent) {
					t.Fatalf("hook prompt %d = %+v reaches %q (%v), want the %s's next run after the return, on %s's claim",
						i, prompts[i], reached, err, want.role, want.agent)
				}
				if want.role == returnsTo {
					named = reached
				}
			}
			next := entryOf(t, pool, root.Key, returnsTo)
			if next.Ref.Position() != tc.to || next.Ref.Starts() <= ended.Ref.Starts() || next.Claim != named || next.Mark != record.RunOpen {
				t.Fatalf("the %s's run after the return = %+v, want a newer open run of step %d than %+v, on the claim its prompt named, %q",
					returnsTo, next, tc.to, ended.Ref, named)
			}
		})
	}
}

// A hook names deployment roles, and a role the issue's plan defines takes none of that role's
// settings, a hook's prompt among them. The plan defines prober; the hook naming the implementer
// and prober reaches the implementer alone, and a hook naming prober alone writes nothing.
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
