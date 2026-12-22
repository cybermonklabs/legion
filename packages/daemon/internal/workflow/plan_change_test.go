package workflow

import (
	"context"
	"fmt"
	"net/http"
	"reflect"
	"slices"
	"strings"
	"testing"

	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgxpool"

	"github.com/sjawhar/legion/daemon/internal/claim"
	"github.com/sjawhar/legion/daemon/internal/config"
	"github.com/sjawhar/legion/daemon/internal/intake"
	"github.com/sjawhar/legion/daemon/internal/phase"
	"github.com/sjawhar/legion/daemon/internal/plan"
	"github.com/sjawhar/legion/daemon/internal/platform/pg"
	"github.com/sjawhar/legion/daemon/internal/record"
	"github.com/sjawhar/legion/daemon/internal/record/recordtest"
)

// planArtifact is the plan document every version of these tests is a version of.
const planArtifact = "6a1f0c3e-2b7d-4e5a-9c81-3d4f5e6a7b80"

// givenTask is the task block a of a version: its steps as words, `role` or `role:key` (none for
// a block that names no steps), and its text, as plan.FromBlocks reads such a block.
func givenTask(t *testing.T, text string, words ...string) plan.Task {
	t.Helper()
	steps, err := plan.ParseSteps(strings.Join(words, " "))
	if err != nil {
		t.Fatalf("the steps %q: %v", words, err)
	}
	task := plan.Task{ID: "a", Text: text}
	if len(steps) > 0 {
		task.Steps = steps
	}
	return task
}

// ownersPlan is register_plan's fact for key at generation: version of planArtifact, holding
// tasks, given by the architect of LEGION-208, the tree's root, as the route records it.
func ownersPlan(t *testing.T, key string, generation uint64, version int, tasks ...plan.Task) intake.PlanGiven {
	t.Helper()
	return intake.PlanGiven{Issue: key, Generation: generation, GivenBy: claim.Token(treeRoleToken(t, "LEGION-208", claim.RoleArchitect)),
		Plan: plan.Plan{ArtifactID: planArtifact, Version: version, Tasks: tasks}}
}

// planID is the id the route names that registration by (api's registerPlan).
func planID(key string, generation uint64, version int) string {
	return fmt.Sprintf("plan:%s:%d:%s:%d", key, generation, planArtifact, version)
}

// mustTake fails unless result, what applied what names, is taken: spent, with no refusal, and no
// duplicate of a fact applied before.
func mustTake(t *testing.T, what string, result intake.Result) {
	t.Helper()
	if result.Refusal != nil || result.Unspent || result.Duplicate {
		t.Fatalf("%s = %+v (refusal %+v), want it taken", what, result, result.Refusal)
	}
}

// planStanding is everything a plan given can change: the issue record (nil for none), the plan
// of the generation, every version stored there, and the number of outbox rows.
type planStanding struct {
	issue    *record.Issue
	plan     *record.StoredPlan
	versions []string
	outbox   int
}

func planStandingOf(t *testing.T, pool *pgxpool.Pool, engine *Engine, key string, generation uint64) planStanding {
	t.Helper()
	var now planStanding
	applyInTx(t, pool, engine, func(ctx context.Context, tx pgx.Tx) error {
		var err error
		if now.issue, err = engine.store.Issue(ctx, tx, key); err != nil {
			return err
		}
		now.plan, err = engine.store.Plan(ctx, tx, key, generation)
		return err
	})

	rows, err := pool.Query(t.Context(), "select version, source from issue_plans where issue = $1 and generation = $2 order by version", key, int64(generation))
	if err != nil {
		t.Fatalf("read the versions of %s: %v", key, err)
	}
	defer rows.Close()
	for rows.Next() {
		var version int
		var source string
		if err := rows.Scan(&version, &source); err != nil {
			t.Fatalf("read the versions of %s: %v", key, err)
		}
		now.versions = append(now.versions, fmt.Sprintf("%d %s", version, source))
	}
	if err := rows.Err(); err != nil {
		t.Fatalf("read the versions of %s: %v", key, err)
	}
	now.outbox = outboxRows(t, pool)
	return now
}

// task is the one task of the plan s holds, which the test fails without.
func (s planStanding) task(t *testing.T) record.PlanTask {
	t.Helper()
	if s.plan == nil || len(s.plan.Tasks) != 1 {
		t.Fatalf("the plan = %+v (versions %v), want one task", s.plan, s.versions)
	}
	return s.plan.Tasks[0]
}

// stepsOfTask is the stored steps of task, each as `role:key/type` (`role/type` with no key), with
// a leading `+` on a step that runs together with the step before it (record.PlanStep.Together).
func stepsOfTask(stored *record.StoredPlan, task string) []string {
	var words []string
	for _, step := range stored.Steps[task] {
		word := step.Role
		if step.AgentKey != "" {
			word += ":" + step.AgentKey
		}
		if step.Together {
			word = plan.JoinMark + word
		}
		words = append(words, word+"/"+string(step.Type))
	}
	return words
}

// processed says whether the fact id is marked applied. A release before answers a marked id given
// again as a duplicate; this one applies a PlanGiven whatever its mark (intake's factApplies).
func processed(t *testing.T, pool *pgxpool.Pool, id string) bool {
	t.Helper()
	var marked bool
	if err := pool.QueryRow(t.Context(), "select exists (select 1 from processed_events where source = 'api' and event_id = $1)", id).Scan(&marked); err != nil {
		t.Fatalf("read whether %s is processed: %v", id, err)
	}
	return marked
}

// assertPlanRefusal fails unless result is exactly want, left unspent with its processed mark gone,
// which only a release before reads (this one applies a PlanGiven whatever its mark, intake's
// factApplies), and key stands at generation as before stood.
func assertPlanRefusal(t *testing.T, pool *pgxpool.Pool, engine *Engine, key string, generation uint64, id string, result intake.Result, want *intake.Refusal, before planStanding) {
	t.Helper()
	if !reflect.DeepEqual(result.Refusal, want) {
		t.Fatalf("the plan = %+v, want the refusal %+v", result.Refusal, want)
	}
	if !result.Unspent || processed(t, pool, id) {
		t.Fatalf("the refused plan %s is spent (unspent %v), want it unspent and unmarked, so a release before applies the same version when given again", id, result.Unspent)
	}
	if after := planStandingOf(t, pool, engine, key, generation); !reflect.DeepEqual(after, before) {
		t.Fatalf("the refused plan changed %s:\n before %+v\n after  %+v", key, before, after)
	}
}

// architectOf is the claim of the architect of LEGION-208, which gives every plan of these tests.
func architectOf(t *testing.T) claim.Token {
	return claim.Token(treeRoleToken(t, "LEGION-208", claim.RoleArchitect))
}

func TestPlanGivenRefusesPullRequestBoundToAnotherIssue(t *testing.T) {
	t.Parallel()
	const pull = "SJAWHAR/Legion#84"
	for _, waiting := range []bool{false, true} {
		name := "recorded_issue"
		if waiting {
			name = "plan_waiting_for_issue"
		}
		t.Run(name, func(t *testing.T) {
			result, chosen := givePlanAcrossIssues(t, pull, waiting, nil)
			if result.Refusal == nil || result.Refusal.Code != "PLAN_REFUSED" || !result.Unspent ||
				!slices.ContainsFunc(result.Refusal.Reasons, func(reason plan.Refusal) bool {
					return reason.Task == "incoming" && strings.Contains(reason.Reason, pull) &&
						strings.Contains(reason.Reason, "LEGION-208/holder")
				}) || chosen != nil {
				t.Fatalf("second issue's plan for %s: refusal=%+v, unspent=%v, stored plan=%v; want refusal naming LEGION-208/holder and no plan stored",
					pull, result.Refusal, result.Unspent, chosen != nil)
			}
		})
	}
}

func TestPlanGivenRefusesAPullRequestAlreadyInAnImportedDefaultPlan(t *testing.T) {
	t.Parallel()
	pool := migratedPool(t)
	engine := engineRunningByDefault(t, "implementer", "reviewer")
	root := stepRoot(t, pool, phase.Admitted)
	pull := plan.MustParsePullRequest("sjawhar/legion#84")
	root.OpenedFor = pull
	seedIssue(t, pool, root)
	firstStepRaw(t, pool, engine, root.Key)
	held := planStandingOf(t, pool, engine, root.Key, root.Generation)
	if got := held.task(t); held.plan.Version.Source != record.PlanSourceDefault || got.Task != "default" || got.PullRequest != pull {
		t.Fatalf("the imported issue's plan = %+v, want its default task for %s", held.plan, pull)
	}

	const incoming = "LEGION-209"
	recordedAt(t, pool, incoming, root.Key)
	task := givenTask(t, "Review the existing pull request.", "reviewer")
	task.ID, task.PullRequest = "incoming", pull
	id := planID(incoming, 1, 1)
	before := planStandingOf(t, pool, engine, incoming, 1)

	result := applyFactsRaw(t, pool, engine)(id, ownersPlan(t, incoming, 1, 1, task))

	assertPullRequestHolderRefusal(t, result, task.ID, pull, root.Key+"/default")
	if !result.Unspent || processed(t, pool, id) {
		t.Fatalf("the refused registration = %+v, want it unspent and unmarked", result)
	}
	if after := planStandingOf(t, pool, engine, incoming, 1); !reflect.DeepEqual(after, before) {
		t.Fatalf("the refused registration changed %s: got %+v, want %+v", incoming, after, before)
	}
	if got := planStandingOf(t, pool, engine, root.Key, root.Generation).plan; !reflect.DeepEqual(got, held.plan) {
		t.Fatalf("the refused registration changed the imported plan: got %+v, want %+v", got, held.plan)
	}
}

func TestPlanGivenRefusesTheNativePullRequestOfAnotherTask(t *testing.T) {
	t.Parallel()
	for _, sameIssue := range []bool{true, false} {
		name := "another_issue"
		if sameIssue {
			name = "same_issue"
		}
		t.Run(name, func(t *testing.T) {
			pool := migratedPool(t)
			engine := returnEngine()
			root := stepRoot(t, pool, phase.Admitted)
			apply := applyFactsRaw(t, pool, engine)
			a := givenTask(t, "Implement the widget.", "implementer", "reviewer")
			mustTake(t, "the native task's plan", apply("native-plan", ownersPlan(t, root.Key, root.Generation, 1, a)))
			native := planStandingOf(t, pool, engine, root.Key, root.Generation).task(t)
			pull := plan.MustParsePullRequest(root.GitHubRepo + "#41")
			applyInTx(t, pool, engine, func(ctx context.Context, tx pgx.Tx) error {
				branch, err := engine.store.AssignTaskBranch(ctx, tx, native.ID)
				if err != nil {
					return err
				}
				return engine.store.PutPullRequest(ctx, tx, record.PullRequest{Issue: root.Key, Repo: root.GitHubRepo,
					Number: 41, Branch: branch, Base: "main", HeadSHA: "native-head", State: record.PullRequestOpen, Failing: []string{}})
			})
			applyInTx(t, pool, engine, func(ctx context.Context, tx pgx.Tx) error {
				pr, err := engine.store.PullRequestByNumber(ctx, tx, root.GitHubRepo, 41)
				if err == nil && (pr == nil || pr.Task != a.ID) {
					t.Fatalf("native row = %+v; want it owned by task a before the proposed plan", pr)
				}
				return err
			})
			b := givenTask(t, "Review existing work.", "reviewer")
			b.ID, b.PullRequest = "b", pull
			key, version, tasks := root.Key, 2, []plan.Task{a, b}
			if !sameIssue {
				key, version, tasks = "LEGION-209", 1, []plan.Task{b}
				recordedAt(t, pool, key, root.Key)
			}
			before := planStandingOf(t, pool, engine, key, root.Generation)
			result := apply("competing-plan", ownersPlan(t, key, root.Generation, version, tasks...))
			assertPullRequestHolderRefusal(t, result, b.ID, pull, root.Key+"/"+a.ID)
			if after := planStandingOf(t, pool, engine, key, root.Generation); !reflect.DeepEqual(after, before) {
				t.Fatalf("refused registration changed %s: before %+v, after %+v", key, before, after)
			}
		})
	}
}

func TestWritingAPlanVersionUnregistersARemovedPullRequestOnCommit(t *testing.T) {
	t.Parallel()
	pool := migratedPool(t)
	engine := returnEngine()
	root := stepRoot(t, pool, phase.Admitted)
	pull := plan.MustParsePullRequest(root.GitHubRepo + "#41")
	removed := givenTask(t, "Review the old pull request.", "reviewer")
	removed.PullRequest = pull
	kept := givenTask(t, "Implement the next task.", "implementer", "reviewer")
	kept.ID, kept.Needs = "b", []string{removed.ID}
	apply := applyFactsRaw(t, pool, engine)
	mustTake(t, "the old plan", apply("old-plan", ownersPlan(t, root.Key, root.Generation, 1, removed, kept)))
	firstStepRaw(t, pool, engine, root.Key)
	index := make(map[string]string)
	engine.cfg.BoundPullRequest = func(ctx context.Context, repo string, number int, branch string) {
		pg.OnCommit(ctx, func() {
			key := fmt.Sprintf("%s#%d", repo, number)
			if branch == "" {
				delete(index, key)
			} else {
				index[key] = branch
			}
		})
	}
	read := pullRequestObservation(root.GitHubRepo, 41, record.PullRequestClosed, "deps/widgets")
	apply("binding-answer", intake.TaskPullRequestReadDone{
		Issue: root.Key, PullRequestObservation: read, Generation: root.Generation, Task: removed.ID, PlanVersion: 1,
	})
	if got := index[pull.String()]; got != "deps/widgets" {
		t.Fatalf("the binding registered %q, want deps/widgets", got)
	}
	kept.Needs = nil
	fact := ownersPlan(t, root.Key, root.Generation, 2, kept)
	standing := planStandingOf(t, pool, engine, root.Key, root.Generation)
	// Exercise just the writer: which tasks a version may remove is a separate rule.
	given := givenVersion{issue: standing.issue, recorded: true, stored: standing.plan,
		source: record.PlanSourceOwner, changed: []string{removed.ID, kept.ID}}
	given.version, given.tasks, given.steps = givenRows(fact, given, engine.cfg.DefaultSteps, engine.cfg.Deployment, stepClock)
	applyInTx(t, pool, engine, func(ctx context.Context, tx pgx.Tx) error {
		_, err := engine.writeVersion(ctx, tx, fact, given)
		if got := index[pull.String()]; got != "deps/widgets" {
			t.Errorf("before commit the index has %q, want deps/widgets", got)
		}
		return err
	})
	if got := index[pull.String()]; got != "" {
		t.Fatalf("after commit the index still maps %s to %s", pull, got)
	}
	if now := planStandingOf(t, pool, engine, root.Key, root.Generation).task(t); now.Task != kept.ID {
		t.Fatalf("the new plan holds %+v, want only task %s", now, kept.ID)
	}
}

func TestStopTaskDoesNotStoreAConflictingImportedDefaultPlan(t *testing.T) {
	t.Parallel()
	pool := migratedPool(t)
	engine := engineRunningByDefault(t, "implementer", "reviewer")
	root := stepRoot(t, pool, phase.Admitted)
	pull := plan.MustParsePullRequest("sjawhar/legion#84")
	root.OpenedFor = pull
	seedIssue(t, pool, root)
	const holder = "LEGION-209"
	recordedAt(t, pool, holder, root.Key)
	task := givenTask(t, "Review the existing pull request.", "reviewer")
	task.ID, task.PullRequest = "holder", pull
	apply := applyFactsRaw(t, pool, engine)
	mustTake(t, "the child's plan", apply(planID(holder, 1, 1), ownersPlan(t, holder, 1, 1, task)))

	result := apply("stop-default", ownersStop(t, root, "default"))

	assertPullRequestHolderRefusal(t, result, "default", pull, holder+"/holder")
	assertFirstPlanDidNotStart(t, pool, engine, root)
}

func assertPullRequestHolderRefusal(t *testing.T, result intake.Result, task string, pull plan.PullRequest, holder string) {
	t.Helper()
	refusal := result.Refusal
	if refusal == nil || refusal.Status != http.StatusConflict || refusal.Code != "PLAN_REFUSED" ||
		!slices.ContainsFunc(refusal.Reasons, func(reason plan.Refusal) bool {
			return reason.Task == task && strings.Contains(reason.Reason, pull.String()) && strings.Contains(reason.Reason, holder)
		}) {
		t.Fatalf("refusal = %+v, want 409 PLAN_REFUSED for %s naming %s and its holder %s", refusal, task, pull, holder)
	}
}

func TestPlanGivenChecksThePullRequestOfAWaitingPlanEvenWithAnEarlierPlan(t *testing.T) {
	t.Parallel()
	const root, earlier, holder, incoming = "LEGION-208", "LEGION-209", "LEGION-210", "LEGION-211"
	const pull = "sjawhar/legion#84"
	for _, tc := range []struct {
		name    string
		settled bool
	}{
		{name: "waiting"},
		{name: "carried_and_finished", settled: true},
	} {
		t.Run(tc.name, func(t *testing.T) {
			pool := migratedPool(t)
			engine := returnEngine()
			recordedAt(t, pool, root, root)
			parent := root
			seedAt(t, pool, record.Issue{Key: earlier, Repo: "sjawhar/legion", DefaultBranch: "main", GitHubRepo: "sjawhar/legion",
				Tree: root, Parent: &parent, Project: "OTHER", Title: earlier, Phase: phase.Implementing, Generation: 1,
				Status: "in_progress", Rank: "U", LastDispatchSeq: 1}, phase.Implementing)
			recordedAt(t, pool, holder, root)
			second := stepRootOf(t, pool, incoming, phase.Admitted)
			apply := applyFactsRaw(t, pool, engine)

			old := ownersPlan(t, holder, 1, 1, givenTask(t, "Earlier proposed work.", "implementer", "reviewer"))
			old.GivenBy = claim.Token(treeRoleToken(t, earlier, claim.RoleArchitect))
			mustTake(t, "earlier owner's plan", apply(planID(holder, 1, 1), old))
			engine.store = projectScope{Store: engine.store, project: "LEGION"}

			task := givenTask(t, "Review the existing pull request.", "reviewer")
			task.ID = "holder"
			var err error
			if task.PullRequest, err = plan.ParsePullRequest(pull); err != nil {
				t.Fatal(err)
			}
			waiting := ownersPlan(t, holder, 0, 1, task)
			waiting.Plan.ArtifactID = "29507f73-eda9-4a00-b220-39e0e0a2f803"
			mustTake(t, "root's waiting plan", apply(planID(holder, 0, 1), waiting))
			if got := planStandingOf(t, pool, engine, holder, 0).task(t); got.PullRequest.String() != pull {
				t.Fatalf("waiting plan binds %s, want %s", got.PullRequest.String(), pull)
			}
			if tc.settled {
				firstStep(t, pool, engine, holder)
				if got := planStandingOf(t, pool, engine, holder, 1).task(t); got.PullRequest.String() != pull {
					t.Fatalf("carried plan binds %s, want %s", got.PullRequest.String(), pull)
				}
				seedRecord(t, pool, func(tx pgx.Tx) error {
					_, err := tx.Exec(t.Context(), "update issues set phase = 'done' where key = $1", holder)
					return err
				})
			}

			task.ID = "incoming"
			next := ownersPlan(t, incoming, second.Generation, 1, task)
			next.GivenBy = claim.Token(treeRoleToken(t, incoming, claim.RoleArchitect))
			next.Plan.ArtifactID = "8c3f2e5a-4d9f-4a7c-9ea3-5f6a7b8c9d83"
			result := apply(planID(incoming, second.Generation, 1), next)
			got := planStandingOf(t, pool, engine, incoming, second.Generation).plan
			if tc.settled {
				mustTake(t, "plan after the holder finished", result)
				if got == nil || got.Tasks[0].PullRequest.String() != pull {
					t.Fatalf("the plan after the holder finished = %+v, want a binding to %s", got, pull)
				}
			} else if result.Refusal == nil || !result.Unspent || !slices.ContainsFunc(result.Refusal.Reasons, func(reason plan.Refusal) bool {
				return reason.Task == "incoming" && strings.Contains(reason.Reason, pull) && strings.Contains(reason.Reason, holder+"/holder")
			}) || got != nil {
				t.Fatalf("a competing plan = %+v, stored=%v; want refusal naming %s/holder and no plan", result, got != nil, holder)
			}
		})
	}
}

func TestPlanGivenTakesPullRequestWithoutAnotherLiveHolder(t *testing.T) {
	t.Parallel()
	const pull = "sjawhar/legion#85"
	controls := []struct {
		name   string
		pull   string
		change string
	}{
		{name: "different pull request", pull: pull},
		{name: "finished issue", pull: "sjawhar/legion#84", change: "update issues set phase = 'done' where key = $1"},
		{name: "earlier generation", pull: "sjawhar/legion#84", change: "update issues set generation = generation + 1 where key = $1"},
		{name: "removed task", pull: "sjawhar/legion#84", change: "delete from plan_tasks where issue = $1"},
	}
	for _, control := range controls {
		t.Run(control.name, func(t *testing.T) {
			var changed func(pgx.Tx, string) error
			if control.change != "" {
				changed = func(tx pgx.Tx, issue string) error {
					_, err := tx.Exec(t.Context(), control.change, issue)
					return err
				}
			}
			result, chosen := givePlanAcrossIssues(t, control.pull, false, changed)
			mustTake(t, "second issue's plan", result)
			if chosen == nil || len(chosen.Tasks) != 1 || chosen.Tasks[0].PullRequest.String() != control.pull {
				t.Fatalf("second issue stored %+v, want one task bound to %s", chosen, control.pull)
			}
		})
	}
}

func givePlanAcrossIssues(t *testing.T, secondPull string, waiting bool, changeHolder func(pgx.Tx, string) error) (intake.Result, *record.StoredPlan) {
	t.Helper()
	pool := migratedPool(t)
	engine := returnEngine()
	first := record.Issue{Key: "LEGION-208"}
	if !waiting {
		first = stepRoot(t, pool, phase.Admitted)
	}
	second := stepRootOf(t, pool, "LEGION-209", phase.Admitted)

	apply := applyFactsRaw(t, pool, engine)
	give := func(issue record.Issue, doc, id, pull string) intake.Result {
		task := givenTask(t, "Review the existing pull request.", "reviewer")
		task.ID = id
		var err error
		if task.PullRequest, err = plan.ParsePullRequest(pull); err != nil {
			t.Fatal(err)
		}
		fact := intake.PlanGiven{
			Issue: issue.Key, Generation: issue.Generation,
			GivenBy: claim.Token(treeRoleToken(t, issue.Key, claim.RoleArchitect)),
			Plan:    plan.Plan{ArtifactID: doc, Version: 1, Tasks: []plan.Task{task}},
		}
		return apply(fmt.Sprintf("plan:%s:%d:%s:1", issue.Key, issue.Generation, doc), fact)
	}

	const firstPull = "sjawhar/legion#84"
	mustTake(t, "first issue's plan", give(first, planArtifact, "holder", firstPull))
	if task := planStandingOf(t, pool, engine, first.Key, first.Generation).task(t); task.Task != "holder" || task.PullRequest.String() != firstPull {
		t.Fatalf("first issue's stored task = %+v, want holder bound to %s", task, firstPull)
	}
	if changeHolder != nil {
		seedRecord(t, pool, func(tx pgx.Tx) error { return changeHolder(tx, first.Key) })
	}
	result := give(second, "8c3f2e5a-4d9f-4a7c-9ea3-5f6a7b8c9d83", "incoming", secondPull)
	return result, planStandingOf(t, pool, engine, second.Key, second.Generation).plan
}

// The owner's plan is stored where its task has not started: for a root the daemon
// recorded at admitted, at the root's generation, so that its gate opens to the plan's first step;
// for an issue the daemon has not recorded, at generation 0, where a later version replaces a
// waiting task's steps. The version is the owner's, of its document, by its giver, at the
// engine's clock, and each task waits at no act with the steps its block names, each with the type
// of its role. A block that names no steps runs the default steps, and given again it changes no
// task, also while the task runs: the held plan is read as its block was given, not from its steps.
// The version taken while the task runs queues one row, the run's plan node at that version.
// An issue that started its work before Legion took plans is refused and walks today's line, and
// so is a plan given at a generation the issue has left, and one given to a member of a lingering
// tree, which the linger keeps admitted; each refusal writes nothing and leaves the fact unspent.
func TestAPlanGivenIsStoredWhereItsTaskHasNotStarted(t *testing.T) {
	t.Parallel()
	t.Run("a root at admitted takes it, and its gate opens to the plan's first step", func(t *testing.T) {
		pool := migratedPool(t)
		engine := returnEngine()
		root := stepRoot(t, pool, phase.Admitted)
		before := planStandingOf(t, pool, engine, root.Key, root.Generation)

		mustTake(t, "version 1", applyFacts(t, pool, engine)(planID(root.Key, root.Generation, 1),
			ownersPlan(t, root.Key, root.Generation, 1, givenTask(t, "Build the widget.", "implementer", "reviewer"))))

		after := planStandingOf(t, pool, engine, root.Key, root.Generation)
		if !reflect.DeepEqual(after.versions, []string{"1 owner"}) || after.plan == nil {
			t.Fatalf("the versions of %s = %v, want the owner's version 1 alone", root.Key, after.versions)
		}
		got, want := after.plan.Version, record.PlanVersion{Issue: root.Key, Generation: root.Generation, Version: 1, ArtifactID: planArtifact,
			Source: record.PlanSourceOwner, GivenBy: architectOf(t), GivenAt: stepClock}
		if !got.GivenAt.Equal(want.GivenAt) {
			t.Fatalf("version 1 was given at %s, want the engine's clock %s", got.GivenAt, want.GivenAt)
		}
		if got.GivenAt = want.GivenAt; !reflect.DeepEqual(got, want) {
			t.Fatalf("the version in force = %+v, want %+v", got, want)
		}
		task := record.PlanTask{Issue: root.Key, Generation: root.Generation, Task: "a", PlanVersion: 1, BlockText: "Build the widget.", State: record.TaskWaiting}
		seedRecord(t, pool, func(tx pgx.Tx) error {
			task.ID = storedTaskID(t, tx, record.NewStore(), root.Key, root.Generation, "a")
			return nil
		})
		if len(after.plan.Tasks) != 1 || !reflect.DeepEqual(after.plan.Tasks[0], task) {
			t.Fatalf("the tasks = %+v, want the one %+v, waiting at no act", after.plan.Tasks, task)
		}
		if got := stepsOfTask(after.plan, "a"); !slices.Equal(got, []string{"implementer/implementation", "reviewer/review"}) {
			t.Fatalf("the steps of a = %v, want the implementer and the reviewer, each with its role's type", got)
		}
		if !reflect.DeepEqual(after.issue, before.issue) || after.outbox != before.outbox {
			t.Fatalf("the plan moved %s or queued %d outbox rows, want only the plan stored", root.Key, after.outbox-before.outbox)
		}

		move(t, pool, engine, root.Key, TriggerGateOpened, record.TaskPlace{}, record.PhaseRow{})
		if issue := issueOf(t, pool, engine, root.Key); issue.Phase != phase.Implementing {
			t.Fatalf("%s after its gate opened stands in %s, want implementing, the first step of its owner's plan", root.Key, issue.Phase)
		}
		if task := taskOf(t, pool, engine, root.Key); task.State != record.TaskRunning || task.Place != (record.TaskPlace{Kind: record.PlaceStep, Position: 1}) {
			t.Fatalf("task a after the gate opened is %s at %+v, want running at step 1", task.State, task.Place)
		}
		if planners, implementers := roleStartsOf(t, pool, root.Key, claim.RolePlanner), roleStartsOf(t, pool, root.Key, claim.RoleImplementer); len(planners) != 0 || len(implementers) != 1 {
			t.Fatalf("the gate started %d planners and %d implementers, want no planner and one implementer", len(planners), len(implementers))
		}
	})

	t.Run("an issue the daemon has not recorded takes it at generation 0, and a later version replaces its waiting task's steps", func(t *testing.T) {
		const child = "LEGION-500"
		pool := migratedPool(t)
		engine := returnEngine()

		mustTake(t, "version 1", applyFacts(t, pool, engine)(planID(child, 0, 1), ownersPlan(t, child, 0, 1, givenTask(t, "Build the widget.", "implementer", "reviewer"))))
		first := planStandingOf(t, pool, engine, child, 0)
		if first.issue != nil || !reflect.DeepEqual(first.versions, []string{"1 owner"}) || first.task(t).State != record.TaskWaiting {
			t.Fatalf("%s after version 1 = %+v, want no record and the owner's version 1 at generation 0, its task waiting", child, first)
		}

		mustTake(t, "version 2", applyFacts(t, pool, engine)(planID(child, 0, 2), ownersPlan(t, child, 0, 2, givenTask(t, "Build and test the widget.", "implementer", "tester"))))
		second := planStandingOf(t, pool, engine, child, 0)
		if !reflect.DeepEqual(second.versions, []string{"1 owner", "2 owner"}) || second.plan == nil || second.plan.Version.Version != 2 {
			t.Fatalf("the versions of %s = %v, want 1 and 2, 2 in force", child, second.versions)
		}
		want := record.PlanTask{Issue: child, Task: "a", PlanVersion: 2, BlockText: "Build and test the widget.", State: record.TaskWaiting}
		seedRecord(t, pool, func(tx pgx.Tx) error {
			want.ID = storedTaskID(t, tx, record.NewStore(), child, 0, "a")
			return nil
		})
		if len(second.plan.Tasks) != 1 || !reflect.DeepEqual(second.plan.Tasks[0], want) {
			t.Fatalf("the tasks after version 2 = %+v, want the one %+v", second.plan.Tasks, want)
		}
		if got := stepsOfTask(second.plan, "a"); !slices.Equal(got, []string{"implementer/implementation", "tester/testing"}) {
			t.Fatalf("the steps of a after version 2 = %v, want version 2's", got)
		}
	})

	t.Run("a block that names no steps runs the default steps and, given again, changes no task while it runs", func(t *testing.T) {
		pool := migratedPool(t)
		engine := returnEngine()
		root := stepRoot(t, pool, phase.Admitted)
		block := givenTask(t, "Build the widget.")

		mustTake(t, "version 1", applyFacts(t, pool, engine)(planID(root.Key, root.Generation, 1), ownersPlan(t, root.Key, root.Generation, 1, block)))
		given := planStandingOf(t, pool, engine, root.Key, root.Generation)
		if task := given.task(t); !task.StepsByDefault {
			t.Fatalf("task a, whose block names no steps, is stored with StepsByDefault false, want true")
		}
		if got := stepsOfTask(given.plan, "a"); !slices.Equal(got, todaysStoredSteps) {
			t.Fatalf("the steps of a, whose block names none, = %v, want the default steps", got)
		}
		move(t, pool, engine, root.Key, TriggerGateOpened, record.TaskPlace{}, record.PhaseRow{})
		if issue := issueOf(t, pool, engine, root.Key); issue.Phase != phase.Planning {
			t.Fatalf("%s after its gate opened stands in %s, want planning, the first of the default steps", root.Key, issue.Phase)
		}
		running := planStandingOf(t, pool, engine, root.Key, root.Generation)

		mustTake(t, "version 2 with the same block", applyFacts(t, pool, engine)(planID(root.Key, root.Generation, 2), ownersPlan(t, root.Key, root.Generation, 2, block)))

		after := planStandingOf(t, pool, engine, root.Key, root.Generation)
		if !reflect.DeepEqual(after.versions, []string{"1 owner", "2 owner"}) {
			t.Fatalf("the versions after the same block given again = %v, want 1 and 2", after.versions)
		}
		task, was := after.task(t), running.task(t)
		if task.State != record.TaskRunning || task.Place != was.Place || !task.StepsByDefault || !reflect.DeepEqual(after.plan.Steps, running.plan.Steps) {
			t.Fatalf("task a after the same block given again = %+v with steps %v, want it running at %+v on the same steps", task, stepsOfTask(after.plan, "a"), was.Place)
		}
		if !reflect.DeepEqual(after.issue, running.issue) || after.outbox != running.outbox+1 {
			t.Fatalf("the same block given again moved %s or queued %d outbox rows, want no move and one row, the plan node", root.Key, after.outbox-running.outbox)
		}
		node := record.PlanRecord{ID: PlanID(root.Key, root.Generation), Generation: root.Generation, Source: record.PlanSourceOwner,
			PlanDocument: &record.PlanDocument{ArtifactID: planArtifact, Version: 2},
			Tasks:        []record.PlanRecordTask{{ID: "a", Steps: []string{"planner", "implementer", "tester", "reviewer", "acceptance:owner"}, Needs: &[]string{}}}}
		if nodes := planWrites(t, pool, root.Key); len(nodes) == 0 || !reflect.DeepEqual(nodes[len(nodes)-1], node) {
			t.Fatalf("the plan nodes of %s after version 2 = %+v, want the newest %+v", root.Key, nodes, node)
		}
	})

	t.Run("a plan given at a generation the issue has left is refused", func(t *testing.T) {
		pool := migratedPool(t)
		engine := returnEngine()
		root := stepRoot(t, pool, phase.Admitted)
		root.Generation = 2
		applyInTx(t, pool, engine, func(ctx context.Context, tx pgx.Tx) error { return recordtest.WriteIssue(ctx, tx, engine.store, root) })
		id := planID(root.Key, 1, 1)
		before := planStandingOf(t, pool, engine, root.Key, 1)

		result := applyFacts(t, pool, engine)(id, ownersPlan(t, root.Key, 1, 1, givenTask(t, "Build the widget.", "implementer", "reviewer")))

		assertPlanRefusal(t, pool, engine, root.Key, 1, id, result, &intake.Refusal{Status: 409, Code: "PLAN_STALE_GENERATION",
			Message: "the plan was given for generation 1 of LEGION-208, and LEGION-208 is on generation 2 now. Give the plan again. This plan changed nothing."}, before)
		if now := planStandingOf(t, pool, engine, root.Key, 2); now.plan != nil {
			t.Fatalf("the refused plan wrote the plan %+v at generation 2, want none", now.plan)
		}
	})

	t.Run("a plan given to a member of a lingering tree is refused", func(t *testing.T) {
		pool := migratedPool(t)
		engine := returnEngine()
		root := stepRoot(t, pool, phase.Implementing)
		member := stepChild(t, pool, "LEGION-209", phase.Admitted, nil)
		// The root's leave as done begins the tree's linger (beginLinger), which writes the root
		// done and keeps the member admitted, where a plan of its own would be stored.
		leaveAs(t, pool, engine, root.Key, "done")
		id := planID(member.Key, member.Generation, 1)
		before := planStandingOf(t, pool, engine, member.Key, member.Generation)

		result := applyFacts(t, pool, engine)(id, ownersPlan(t, member.Key, member.Generation, 1, givenTask(t, "Build the widget.", "implementer", "reviewer")))

		assertPlanRefusal(t, pool, engine, member.Key, member.Generation, id, result, lingeringPlan(), before)
	})
}

// runningRefusal is the refusal of a version that removes task a while it runs, or changes its
// steps.
func runningRefusal() *intake.Refusal {
	return intake.PlanRefused([]plan.Refusal{plan.RunningTaskChanged("a")})
}

// A later version changes a task that waits or is stopped, and of a running task its text alone
// (TestALaterVersionChangesTheTextOfARunningTaskAlone). While task a runs, a version that changes
// its steps is refused naming a, and writes nothing. A version that leaves a's block as it is, and
// changes only the prose outside the task and role blocks, is taken, a goes on at its step, and
// the run's plan node is written again at that version. A version at or below the one in force,
// and a version of another document, are refused. A version given while a is stopped that leaves
// its block as it is
// is taken and a stays stopped; one with other steps is taken, and starts a again at its first
// step on the new steps: the hold is cleared, the issue stands in that step's phase, its role is
// started at a raised entry told why, the pass rises by one, and no pair, round or hook is counted.
// A version that changes a task that is done, or one whose issue left the workflow, is refused.
func TestALaterVersionChangesAWaitingOrStoppedTask(t *testing.T) {
	t.Parallel()
	t.Run("while a runs, then after it is stopped", func(t *testing.T) {
		pool := migratedPool(t)
		engine := returnEngine()
		apply := applyFacts(t, pool, engine)
		root := stepRoot(t, pool, phase.Admitted)
		key, gen := root.Key, root.Generation
		built := givenTask(t, "Build the widget.", "implementer", "tester", "reviewer")
		mustTake(t, "version 1", apply(planID(key, gen, 1), ownersPlan(t, key, gen, 1, built)))
		move(t, pool, engine, key, TriggerGateOpened, record.TaskPlace{}, record.PhaseRow{})

		before := planStandingOf(t, pool, engine, key, gen)
		id := planID(key, gen, 2)
		assertPlanRefusal(t, pool, engine, key, gen, id,
			apply(id, ownersPlan(t, key, gen, 2, givenTask(t, "Build the widget.", "implementer", "reviewer"))), runningRefusal(), before)

		// The control: the same block, with only the prose outside the task and role blocks
		// changed, which no plan.Plan holds, is taken, and a goes on at its step.
		mustTake(t, "version 4 with a's block as it is", apply(planID(key, gen, 4), ownersPlan(t, key, gen, 4, built)))
		kept := planStandingOf(t, pool, engine, key, gen)
		if !reflect.DeepEqual(kept.versions, []string{"1 owner", "4 owner"}) {
			t.Fatalf("the versions after version 4 = %v, want 1 and 4", kept.versions)
		}
		if task, was := kept.task(t), before.task(t); task.State != record.TaskRunning || task.Place != was.Place ||
			!reflect.DeepEqual(kept.plan.Steps, before.plan.Steps) || !sameReturnCounts(task.Counts, was.Counts) {
			t.Fatalf("task a after version 4 = %+v, want it running at %+v on its steps, its counts as they were", task, was.Place)
		}
		if !reflect.DeepEqual(kept.issue, before.issue) || kept.outbox != before.outbox+1 {
			t.Fatalf("version 4 moved %s or queued %d outbox rows, want no move and one row, the plan node", key, kept.outbox-before.outbox)
		}
		node := record.PlanRecord{ID: PlanID(key, gen), Generation: gen, Source: record.PlanSourceOwner,
			PlanDocument: &record.PlanDocument{ArtifactID: planArtifact, Version: 4},
			Tasks:        []record.PlanRecordTask{{ID: "a", Steps: []string{"implementer", "tester", "reviewer"}, Needs: &[]string{}}}}
		if nodes := planWrites(t, pool, key); len(nodes) == 0 || !reflect.DeepEqual(nodes[len(nodes)-1], node) {
			t.Fatalf("the plan nodes of %s after version 4 = %+v, want the newest %+v", key, nodes, node)
		}

		// Version 2, refused while a ran, is now below the version in force.
		id = planID(key, gen, 2)
		assertPlanRefusal(t, pool, engine, key, gen, id, apply(id, ownersPlan(t, key, gen, 2, givenTask(t, "Build the widget.", "implementer", "reviewer"))),
			&intake.Refusal{Status: 409, Code: "PLAN_VERSION_OLD",
				Message: "the plan in force of LEGION-208 is version 4, and Legion takes only a later version: version 2 changed nothing."}, kept)
		other := ownersPlan(t, key, gen, 5, built)
		other.Plan.ArtifactID = "0b6a2d4e-9f1c-4c3a-8e5d-7a6b5c4d3e2f"
		otherID := fmt.Sprintf("plan:%s:%d:%s:%d", key, gen, other.Plan.ArtifactID, 5)
		assertPlanRefusal(t, pool, engine, key, gen, otherID, apply(otherID, other), &intake.Refusal{Status: 409, Code: "PLAN_DOCUMENT_CHANGED",
			Message: "the plan in force of LEGION-208 is document " + planArtifact + "; give a later version of that document."}, kept)

		if result := apply("stop", ownersStop(t, root, "a")); result.Refusal != nil {
			t.Fatalf("the owner's stop was refused: %+v", result.Refusal)
		}
		stopped := planStandingOf(t, pool, engine, key, gen)
		entry := roleEntryOf(t, pool, engine, key, claim.RoleImplementer).Entry.Entry
		prompts := len(hookPrompts(t, pool))

		// A version that leaves the stopped task's block as it is changes no task: a stays stopped,
		// and the one row queued is the run's plan node at version 5.
		mustTake(t, "version 5 with a's block as it is", apply(planID(key, gen, 5), ownersPlan(t, key, gen, 5, built)))
		still := planStandingOf(t, pool, engine, key, gen)
		if task := still.task(t); task.State != record.TaskStopped || task.Place != stopped.task(t).Place || still.issue.Phase != phase.Held ||
			still.outbox != stopped.outbox+1 {
			t.Fatalf("task a after version 5 = %+v, %s %s, %d outbox rows queued, want it stopped where it stood, the issue held, one row, the plan node",
				task, key, still.issue.Phase, still.outbox-stopped.outbox)
		}
		node.Version = 5
		if nodes := planWrites(t, pool, key); len(nodes) == 0 || !reflect.DeepEqual(nodes[len(nodes)-1], node) {
			t.Fatalf("the plan nodes of %s after version 5 = %+v, want the newest %+v", key, nodes, node)
		}

		mustTake(t, "version 6 with other steps", apply(planID(key, gen, 6), ownersPlan(t, key, gen, 6, givenTask(t, "Build the widget.", "implementer", "reviewer"))))

		after := planStandingOf(t, pool, engine, key, gen)
		if after.issue.Phase != phase.Implementing || after.issue.Hold != nil {
			t.Fatalf("%s after version 6 stands in %s with hold %+v, want implementing, the phase of step 1, with no hold", key, after.issue.Phase, after.issue.Hold)
		}
		task := after.task(t)
		if task.State != record.TaskRunning || task.StoppedReason != "" || task.Place != (record.TaskPlace{Kind: record.PlaceStep, Position: 1}) || task.PlanVersion != 6 {
			t.Fatalf("task a after version 6 = %+v, want version 6's, running at step 1 with no stop reason", task)
		}
		if got := stepsOfTask(after.plan, "a"); !slices.Equal(got, []string{"implementer/implementation", "reviewer/review"}) {
			t.Fatalf("the steps of a after version 6 = %v, want version 6's", got)
		}
		want := stopped.task(t).Counts
		want.Pass++
		if !sameReturnCounts(task.Counts, want) {
			t.Fatalf("task a counts %+v after version 6, want %+v: the pass raised by one, no pair and no round", task.Counts, want)
		}
		if got := len(hookPrompts(t, pool)); got != prompts {
			t.Fatalf("version 6 fired %d hook prompts, want none", got-prompts)
		}
		run := roleEntryOf(t, pool, engine, key, claim.RoleImplementer)
		const told = "Reason: the owner gave version 6 of the plan while task a was stopped."
		if run.Entry.Entry != entry+1 || !run.Entry.MovedBack || !strings.Contains(run.Entry.Task, told) {
			t.Fatalf("the implementer's run has entry %d (moved back %v) and task %q, want entry %d, raised as a move back, whose task holds %q",
				run.Entry.Entry, run.Entry.MovedBack, run.Entry.Task, entry+1, told)
		}
		// The start of step 1 takes the place of the implementer's start the issue still owes,
		// since no outbox ran here (Store.EnqueueStart): the last start is the one at the new entry.
		starts := roleStartsOf(t, pool, key, claim.RoleImplementer)
		if len(starts) == 0 {
			t.Fatalf("version 6 left %s with no start of the implementer, want one at entry %d", key, run.Entry.Entry)
		}
		if start := starts[len(starts)-1]; start.Phase != phase.Implementing || start.Entry != run.Entry.Entry || start.Task != run.Entry.Task {
			t.Fatalf("the last start of the implementer = %+v, want the start of implementing at entry %d with its run's task", start, run.Entry.Entry)
		}
	})

	t.Run("a task that is done and a task that left are refused", func(t *testing.T) {
		// The issue's leave writes its task done at a close and left at any other status
		// (leaveState), and the issue done with it.
		for _, tc := range []struct {
			state           record.TaskState
			status, message string
		}{
			{record.TaskDone, "done", "task a of LEGION-208 is done, so nothing of it is left to change. This plan changed nothing."},
			{record.TaskLeft, "backlog", "task a of LEGION-208 left the workflow with its issue before it was done, so nothing of it is left to change. This plan changed nothing."},
		} {
			t.Run(string(tc.state), func(t *testing.T) {
				pool := migratedPool(t)
				engine := returnEngine()
				apply := applyFacts(t, pool, engine)
				root := stepRoot(t, pool, phase.Admitted)
				mustTake(t, "version 1", apply(planID(root.Key, root.Generation, 1), ownersPlan(t, root.Key, root.Generation, 1, givenTask(t, "Build the widget.", "implementer", "reviewer"))))
				leaveAs(t, pool, engine, root.Key, tc.status)
				before := planStandingOf(t, pool, engine, root.Key, root.Generation)
				id := planID(root.Key, root.Generation, 2)

				result := apply(id, ownersPlan(t, root.Key, root.Generation, 2, givenTask(t, "Build the widget.", "implementer", "tester")))

				assertPlanRefusal(t, pool, engine, root.Key, root.Generation, id, result, &intake.Refusal{Status: 409, Code: "TASK_DONE", Message: tc.message}, before)
			})
		}
	})
}

// A version refused because its task ran is judged again when the owner's same call comes after
// stop_task, which the route names by the same id (issue, generation, document, version): the
// workflow judges every PlanGiven whatever its id's mark (intake's factApplies), so it is taken,
// rather than answered as a duplicate that took nothing. The refusal leaves the id unmarked, which
// only a release before reads.
func TestARefusedVersionIsTakenWhenGivenAgainAfterTheStop(t *testing.T) {
	t.Parallel()
	pool := migratedPool(t)
	engine := returnEngine()
	apply := applyFacts(t, pool, engine)
	root := stepRoot(t, pool, phase.Admitted)
	key, gen := root.Key, root.Generation
	mustTake(t, "version 1", apply(planID(key, gen, 1), ownersPlan(t, key, gen, 1, givenTask(t, "Build the widget.", "implementer", "tester", "reviewer"))))
	move(t, pool, engine, key, TriggerGateOpened, record.TaskPlace{}, record.PhaseRow{})
	id, version2 := planID(key, gen, 2), ownersPlan(t, key, gen, 2, givenTask(t, "Build the widget.", "implementer", "reviewer"))

	if result := apply(id, version2); !reflect.DeepEqual(result.Refusal, runningRefusal()) || processed(t, pool, id) {
		t.Fatalf("version 2 while a runs = %+v (processed %v), want the running refusal, its id unmarked", result, processed(t, pool, id))
	}
	if result := apply("stop", ownersStop(t, root, "a")); result.Refusal != nil {
		t.Fatalf("the owner's stop was refused: %+v", result.Refusal)
	}

	mustTake(t, "version 2 given again after the stop", apply(id, version2))

	after := planStandingOf(t, pool, engine, key, gen)
	if !processed(t, pool, id) || !reflect.DeepEqual(after.versions, []string{"1 owner", "2 owner"}) || after.issue.Phase != phase.Implementing {
		t.Fatalf("version 2 given again left %s %s with versions %v (processed %v), want it taken: implementing on version 2, its id marked",
			key, after.issue.Phase, after.versions, processed(t, pool, id))
	}
	if got := stepsOfTask(after.plan, "a"); !slices.Equal(got, []string{"implementer/implementation", "reviewer/review"}) {
		t.Fatalf("the steps of a after version 2 = %v, want version 2's", got)
	}
}

// seedDefaultPlan writes the plan key's run holds at generation when its owner gave none: the
// default steps of a project that names none (config.Project.RunsByDefault) as version 0 of the
// source default, with no document and no giver, and one task default whose block names no steps
// and so runs the default steps, each with the type of its role, waiting at no act.
func seedDefaultPlan(t *testing.T, pool *pgxpool.Pool, key string, generation uint64) {
	t.Helper()
	defaults := config.Project{}.RunsByDefault()
	version := record.PlanVersion{Issue: key, Generation: generation, Version: 0, Source: record.PlanSourceDefault, GivenAt: stepClock}
	task := record.PlanTask{Issue: key, Generation: generation, Task: plan.DefaultTask, BlockText: "The project's default steps.",
		StepsByDefault: true, State: record.TaskWaiting}
	steps := make([]record.PlanStep, len(defaults))
	for i, step := range defaults {
		steps[i] = record.PlanStep{Issue: key, Generation: generation, Task: plan.DefaultTask, Position: i + 1, Role: step.Role,
			AgentKey: step.Key, Type: record.BuiltinDeployment.Roles[step.Role].Type, Together: step.Together}
	}
	seedRecord(t, pool, func(tx pgx.Tx) error {
		return record.NewStore().PutPlan(t.Context(), tx, version, []record.PlanTask{task}, steps)
	})
}

// walkStanding is where an issue's run stands after one move of its walk, as the store holds it:
// its phase, its one task's place and state, every version of its plan, and the task's steps
// (none where the run has no plan rows).
type walkStanding struct {
	phase    phase.Phase
	place    record.TaskPlace
	state    record.TaskState
	versions []string
	steps    []string
}

func walkStandingOf(t *testing.T, pool *pgxpool.Pool, engine *Engine, key string, generation uint64) walkStanding {
	t.Helper()
	now := planStandingOf(t, pool, engine, key, generation)
	at := walkStanding{phase: now.issue.Phase, versions: now.versions}
	if now.plan != nil {
		task := now.task(t)
		at.place, at.state, at.steps = task.Place, task.State, stepsOfTask(now.plan, task.Task)
	}
	return at
}

// The walk of the version an owner gave holds to its end, and holds the same across a boot. The
// issue walks the line of version 1, implementing, reviewing, merging, with the retro beside it,
// and, at its merge, verifying, where it waits for the checks of its goal with its task done; its
// run's plan holds version 1 alone at each move. With the daemon booted in the middle of the walk,
// the engine built again on the same store, the walk is the same. The control: version 2 given
// while the task waits, before its first step, is taken, and the walk starts planning. That a
// version Dispatch holds and nobody gave reaches no walk is the route's to prove, since the route
// alone reads Dispatch's versions: api's TestAVersionNobodyGaveChangesNothing,
// beside TestRegisterPlanTakesAPlanAndRefusesWithReasons.
func TestTheWalkOfAGivenVersionHoldsAcrossABoot(t *testing.T) {
	t.Parallel()
	const merged = "merge-42"
	versionOne := []string{"implementer/implementation", "reviewer/review"}
	want := []walkStanding{
		{phase.Implementing, record.TaskPlace{Kind: record.PlaceStep, Position: 1}, record.TaskRunning, []string{"1 owner"}, versionOne},
		{phase.Reviewing, record.TaskPlace{Kind: record.PlaceStep, Position: 2}, record.TaskRunning, []string{"1 owner"}, versionOne},
		{phase.Merging, record.TaskPlace{Kind: record.PlaceMerge}, record.TaskRunning, []string{"1 owner"}, versionOne},
		{phase.Verifying, record.TaskPlace{Kind: record.PlaceMerge}, record.TaskDone, []string{"1 owner"}, versionOne},
	}
	// walk gives version 1 and walks the issue to its merge, building the engine again after the
	// move bootAfter (none for -1). It answers where the run stood after each move.
	walk := func(t *testing.T, bootAfter int) []walkStanding {
		pool := migratedPool(t)
		engine := returnEngine()
		root := stepRoot(t, pool, phase.Admitted)
		key, gen := root.Key, root.Generation
		mustTake(t, "version 1", applyFacts(t, pool, engine)(planID(key, gen, 1),
			ownersPlan(t, key, gen, 1, givenTask(t, "Build the widget.", "implementer", "reviewer"))))
		moves := []func(){
			func() { move(t, pool, engine, key, TriggerGateOpened, record.TaskPlace{}, record.PhaseRow{}) },
			func() { move(t, pool, engine, key, TriggerImplementationReady, record.TaskPlace{}, record.PhaseRow{}) },
			func() { move(t, pool, engine, key, TriggerReviewApproved, record.TaskPlace{}, record.PhaseRow{}) },
			func() {
				if result := applyFacts(t, pool, engine)("merged", intake.PullRequestMerged{Repo: "sjawhar/legion", Number: 42, MergeSHA: merged}); result.Refusal != nil {
					t.Fatalf("the merge was refused: %+v", result.Refusal)
				}
			},
		}
		var walked []walkStanding
		for i, next := range moves {
			next()
			walked = append(walked, walkStandingOf(t, pool, engine, key, gen))
			if i == bootAfter {
				engine = returnEngine()
			}
		}
		// The run's plan node is version 1's, written once at the start.
		assertPlanNodes(t, pool, key, "after the walk", ownersNode(1))
		return walked
	}

	t.Run("the walk of version 1", func(t *testing.T) {
		if got := walk(t, -1); !reflect.DeepEqual(got, want) {
			t.Fatalf("the walk of version 1 =\n%+v\nwant\n%+v", got, want)
		}
	})

	t.Run("the walk of version 1 with the daemon booted in reviewing", func(t *testing.T) {
		if got := walk(t, 1); !reflect.DeepEqual(got, want) {
			t.Fatalf("the walk of version 1 with a boot in reviewing =\n%+v\nwant\n%+v", got, want)
		}
	})

	t.Run("control: version 2 given while the task waits is taken, and the walk starts planning", func(t *testing.T) {
		pool := migratedPool(t)
		engine := returnEngine()
		apply := applyFacts(t, pool, engine)
		root := stepRoot(t, pool, phase.Admitted)
		key, gen := root.Key, root.Generation
		mustTake(t, "version 1", apply(planID(key, gen, 1), ownersPlan(t, key, gen, 1, givenTask(t, "Build the widget.", "implementer", "reviewer"))))
		mustTake(t, "version 2", apply(planID(key, gen, 2), ownersPlan(t, key, gen, 2, givenTask(t, "Build the widget.", "planner", "implementer", "tester"))))
		move(t, pool, engine, key, TriggerGateOpened, record.TaskPlace{}, record.PhaseRow{})
		got := walkStandingOf(t, pool, engine, key, gen)
		if wantAt := (walkStanding{phase.Planning, record.TaskPlace{Kind: record.PlaceStep, Position: 1}, record.TaskRunning, []string{"1 owner", "2 owner"},
			[]string{"planner/planning", "implementer/implementation", "tester/testing"}}); !reflect.DeepEqual(got, wantAt) {
			t.Fatalf("after version 2 and the gate's opening %s stands at %+v, want %+v", key, got, wantAt)
		}
	})
}

// recordedAt records key at admitted in its first run in tree, a child of the tree's root where it
// is not that root.
func recordedAt(t *testing.T, pool *pgxpool.Pool, key, tree string) {
	t.Helper()
	issue := record.Issue{Key: key, Repo: "sjawhar/legion", DefaultBranch: "main", GitHubRepo: "sjawhar/legion", Tree: tree,
		Project: "LEGION", Title: key, Phase: phase.Admitted, Generation: 1, Status: "in_progress", Rank: "U", LastDispatchSeq: 1}
	if !claim.IsTreeRoot(key, tree) {
		parent := tree
		issue.Parent = &parent
	}
	seedIssue(t, pool, issue)
}

// firstStepRaw starts key's first phase as the waiting line does (StartFirstPhase, whose
// gateOpened reads the plans of the issue), on its record as the store holds it now. It ends no
// join: a test of the wait itself reads the plan as the start left it.
func firstStepRaw(t *testing.T, pool *pgxpool.Pool, engine *Engine, key string) {
	t.Helper()
	issue := issueOf(t, pool, engine, key)
	applyInTx(t, pool, engine, func(ctx context.Context, tx pgx.Tx) error { return engine.StartFirstPhase(ctx, tx, issue, nil) })
}

// firstStep is firstStepRaw, then the end of the join of each task whose step waits for one
// (joinsEnd), as the outbox's row of that join does: a task that starts on a branch of its own
// starts its step when its join ends, so the test reads the plan as the start left it once each
// join has ended.
func firstStep(t *testing.T, pool *pgxpool.Pool, engine *Engine, key string) {
	t.Helper()
	firstStepRaw(t, pool, engine, key)
	joinsEnd(t, pool, engine, key)
}

// planRowsOf counts issue_plans, plan_tasks and plan_steps across generations, excluding plan_roles.
func planRowsOf(t *testing.T, pool *pgxpool.Pool, key string) [3]int {
	t.Helper()
	var rows [3]int
	if err := pool.QueryRow(t.Context(), `select (select count(*) from issue_plans where issue = $1),
		(select count(*) from plan_tasks where issue = $1), (select count(*) from plan_steps where issue = $1)`, key).Scan(&rows[0], &rows[1], &rows[2]); err != nil {
		t.Fatalf("count the plan rows of %s: %v", key, err)
	}
	return rows
}

// The held plan a later version is compared with is the stored rows read back as task blocks
// (record.PlanTask.Block), each with what its block said: its merges, its parent and its owner. So
// a running task whose block says merges="true", names a parent and names an owner takes a later
// version that changes its text alone, as any running task does (plan.RunningChange).
//
// The fault it catches is a field lost on the way to the held plan, under which the held task
// differs from the later version beside its text and the version is refused as a change of the
// running task (its controls: Block without Merges, and heldPlan without the parent or the owner
// the fact's read of version 1 carries, intake.PlanGiven.Held).
func TestALaterVersionChangesTheTextOfARunningTaskThatSaysMoreThanItsSteps(t *testing.T) {
	t.Parallel()
	pool := migratedPool(t)
	engine, _ := loggedEngine()
	apply := applyFacts(t, pool, engine)
	root := stepRoot(t, pool, phase.Admitted)
	key, gen := root.Key, root.Generation
	task := func(text string) plan.Task {
		task := givenTask(t, text, "implementer", "tester", "reviewer")
		task.Merges, task.ParentRef, task.Owner = true, "dispatch://LEGION-208/spec#b-r1", "architect"
		return task
	}
	mustTake(t, "version 1", apply(planID(key, gen, 1), ownersPlan(t, key, gen, 1, task("Build the widget."))))
	move(t, pool, engine, key, TriggerGateOpened, record.TaskPlace{}, record.PhaseRow{})
	if running := planStandingOf(t, pool, engine, key, gen).task(t); running.State != record.TaskRunning {
		t.Fatalf("task a after the gate opened = %+v, want it running", running)
	}
	mustTake(t, "version 2 with a's text alone changed", apply(planID(key, gen, 2), ownersPlan(t, key, gen, 2, task("Build the widget, and its manual."))))
	if kept := planStandingOf(t, pool, engine, key, gen).task(t); kept.State != record.TaskRunning || kept.BlockText != "Build the widget, and its manual." ||
		!kept.Merges {
		t.Fatalf("task a after version 2 = %+v, want it running with version 2's text and its merges", kept)
	}
}
