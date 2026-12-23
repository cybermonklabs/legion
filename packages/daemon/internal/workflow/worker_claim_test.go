package workflow

import (
	"context"
	"slices"
	"testing"
	"time"

	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgxpool"

	"github.com/sjawhar/legion/daemon/internal/claim"
	"github.com/sjawhar/legion/daemon/internal/config"
	"github.com/sjawhar/legion/daemon/internal/intake"
	"github.com/sjawhar/legion/daemon/internal/notify"
	"github.com/sjawhar/legion/daemon/internal/phase"
	"github.com/sjawhar/legion/daemon/internal/plan"
	"github.com/sjawhar/legion/daemon/internal/record"
	"github.com/sjawhar/legion/daemon/internal/testpg"
)

// seedStepRun gives key, recorded already, at generation, a plan of one task a whose steps are
// line, the task running at the step place, and starts the run of that step under token as the
// daemon's start writes it (startStep: a run inserted at the place's next count, with the claim and
// the moment), then writes the copy of where those rows put key (standAsRows). The plan names the
// role of the step at place, so the record names token the claim of the open run that role works
// (record.Run.Role), a keyed agent's claim on a step of another role among them.
func seedStepRun(t *testing.T, pool *pgxpool.Pool, key string, generation uint64, line []claim.Role, place int, token claim.Token) {
	t.Helper()
	at := stepClock
	v := record.PlanVersion{Issue: key, Generation: generation, Version: 2, ArtifactID: "plan-artifact", Source: record.PlanSourceOwner,
		GivenBy: claim.Token(treeRoleToken(t, key, claim.RoleArchitect)), GivenAt: at}
	task := record.PlanTask{Issue: key, Generation: generation, Task: "a", PlanVersion: 2, BlockText: "Build the widget.",
		State: record.TaskRunning, Place: record.TaskPlace{Kind: record.PlaceStep, Position: place}}
	steps := make([]record.PlanStep, len(line))
	roles := plan.BuiltinRoles()
	for i, role := range line {
		steps[i] = record.PlanStep{Issue: key, Generation: generation, Task: "a", Position: i + 1, Role: string(role), Type: roles[string(role)].Type}
	}
	seedRecord(t, pool, func(tx pgx.Tx) error {
		records := record.NewStore()
		if err := records.PutPlan(t.Context(), tx, v, []record.PlanTask{task}, steps); err != nil {
			return err
		}
		id := storedTaskID(t, tx, records, key, generation, task.Task)
		run, err := records.StartRun(t.Context(), tx, id, task.Place, record.RunStart{Claim: token,
			StartedAt: at, Record: func(ref record.StepRef) record.StepRecord {
				return record.StepRecord{ID: StepID(key, generation, ref.Place(), ref.Starts()), Task: "a", Step: place, Kind: record.PlaceStep, Agent: string(token), Generation: generation, StartedAt: &at}
			}})
		if err == nil && run.Kept.ID != StepID(key, generation, run.Ref.Place(), run.Ref.Starts()) {
			t.Fatalf("the seeded run of %s at %+v keeps the record id %q, want the workflow's", key, run.Ref.Place(), run.Kept.ID)
		}
		return err
	})
	standAsRows(t, pool, key)
}

// seedRun starts the run of task's step at position on key, whose plan the test wrote, under token
// at generation, as the daemon's start writes it (startStep), and ends it unless open, as the move
// of the task off that step does: so token's run names task (record.Store.RunOfClaim), open or the
// latest that ended.
func seedRun(t *testing.T, pool *pgxpool.Pool, key string, generation uint64, task string, position int, token claim.Token, open bool) {
	t.Helper()
	at := stepClock
	seedRecord(t, pool, func(tx pgx.Tx) error {
		records := record.NewStore()
		id := storedTaskID(t, tx, records, key, generation, task)
		run, err := records.StartRun(t.Context(), tx, id, stepPlace(position), record.RunStart{Claim: token,
			StartedAt: at, Record: func(ref record.StepRef) record.StepRecord {
				return record.StepRecord{ID: StepID(key, generation, ref.Place(), ref.Starts()), Task: task, Step: position, Kind: record.PlaceStep, Agent: string(token), Generation: generation, StartedAt: &at}
			}})
		if err == nil && run.Kept.ID != StepID(key, generation, run.Ref.Place(), run.Ref.Starts()) {
			t.Fatalf("the seeded run of task %s of %s at %+v keeps the record id %q, want the workflow's", task, key, run.Ref.Place(), run.Kept.ID)
		}
		if err != nil || open {
			return err
		}
		_, _, err = records.EndRun(t.Context(), tx, run.Ref, "")
		return err
	})
}

// While the reviewer's step runs, its open run names the claim that works it, here `…-tester`, an
// agent that started as the tester. What the engine tells the reviewer reaches that claim: a role
// message the engine addresses to the reviewer is addressed to it, the stuck message of a round
// GitHub will not merge from is a role message to it, the stuck notice names its topic, and the
// session a review-App review is judged by is its session. A reviewer's token derived from the
// role names `…-reviewer`, which is not the claim on the step.
func TestAReviewStuckNoticeNamesTheReviewersAgent(t *testing.T) {
	t.Parallel()
	ctx := context.Background()
	pool := migratedPool(t)
	engine := returnEngine()
	root := stepRoot(t, pool, phase.Reviewing)
	keyed := wakeTokenOf(t, root.Key, claim.RoleTester)
	reviewer := record.PhaseRow{Issue: root.Key, Role: claim.RoleReviewer, Claim: keyed, StepTask: "a", StepPlace: 3,
		Decision: &record.ReviewDecision{State: "approved", Head: "head-42"}}
	seedPhase(t, pool, reviewer)
	seedStepRun(t, pool, root.Key, root.Generation, []claim.Role{claim.RoleImplementer, claim.RoleTester, claim.RoleReviewer}, 3, keyed)
	seedEntry(t, pool, root.Key, claim.RoleReviewer, record.RunEntry{Entry: 2}, seededRaisedAt)
	stuck := round{outcome: roundStuck, cause: stuckMergeState, head: "head-42", state: "blocked", reason: "GitHub answers blocked for head head-42"}

	onTask(t, pool, engine, root.Key, "a", func(ctx context.Context, tx pgx.Tx, scope TaskScope) error {
		addressed, err := engine.addressRoles(ctx, tx, root.Project, []roleRecipient{{issue: root.Key, role: claim.RoleReviewer, row: root.Key}}, nil, nil)
		if err != nil {
			return err
		}
		if len(addressed) != 1 || addressed[0].token != keyed || addressed[0].role != claim.RoleReviewer {
			t.Errorf("a role message to the reviewer is addressed to %+v, want %s as the reviewer", addressed, keyed)
		}
		held, err := engine.reviewersClaim(ctx, tx, scope)
		if err != nil {
			return err
		}
		if held != keyed {
			t.Errorf("the reviewer's claim is read as %s, want %s", held, keyed)
		}
		if err := engine.tellStuckReview(ctx, tx, scope, stuck, "the reviewer"); err != nil {
			return err
		}
		return engine.tellStuckMergeState(ctx, tx, scope, reviewer, stuck, "the reviewer")
	})

	var told string
	if err := pool.QueryRow(ctx, `select payload->>'role' from outbox where issue = $1 and kind = 'role_message'`, root.Key).Scan(&told); err != nil {
		t.Fatalf("read the stuck round's role message: %v", err)
	}
	if told != string(keyed) {
		t.Fatalf("the stuck round's role message went to %s, want the reviewer's agent %s", told, keyed)
	}
	var topic string
	if err := pool.QueryRow(ctx, `select payload->>'topic' from outbox where issue = $1 and kind = 'notice' and payload->>'topic' <> ''`, root.Key).Scan(&topic); err != nil {
		t.Fatalf("read the stuck round's notice: %v", err)
	}
	if want := notify.RoleTopicPrefix + string(keyed); topic != want {
		t.Fatalf("the stuck round's notice names the topic %s, want %s", topic, want)
	}
}

// While the tester's step runs, its open run names the claim that works it, here `…-implementer`,
// whose stored role is tester. The three reads of a phase worker's claim by the engine reach that
// claim: the boot's start of a queued phase owner starts it, the silence watch reads its run,
// and the catch-up of its ready sends it the work of the entry it stands behind. A token derived
// from the role names `…-tester`, a claim that does not exist, so none of the three finds a run.
// The boot's start of a queued phase owner names that claim on its start, behind its entry as level
// with it (startQueuedOwner), since the outbox acts on the claim a row names and a start that names
// none reaches the tester's own token.
func TestAQueuedAgentOnItsSecondRoleIsStartedAndWatched(t *testing.T) {
	t.Parallel()
	issue := record.Issue{Key: entryIssue, Repo: "sjawhar/legion", DefaultBranch: "main", GitHubRepo: "sjawhar/legion",
		Tree: entryIssue, Project: "LEGION", Title: "root", Phase: phase.Testing, Generation: 1, Status: "testing", Rank: "U", HandedOver: true}
	keyed := wakeTokenOf(t, entryIssue, claim.RoleImplementer)
	seed := func(t *testing.T, state string) *pgxpool.Pool {
		t.Helper()
		pool := migratedPool(t)
		seedIssue(t, pool, issue)
		seedSlot(t, pool, record.Slot{Issue: entryIssue, Index: 0})
		seedPhase(t, pool, record.PhaseRow{Issue: entryIssue, Role: claim.RoleImplementer, Claim: keyed, StepTask: "a", StepPlace: 1})
		seedPhase(t, pool, record.PhaseRow{Issue: entryIssue, Role: claim.RoleTester, Claim: keyed, StepTask: "a", StepPlace: 2})
		seedStepRun(t, pool, entryIssue, 1, []claim.Role{claim.RoleImplementer, claim.RoleTester}, 2, keyed)
		// The agent worked the implementer's step first, at entry 1, and stands on the tester's
		// entry, each on the run of its step (seedRunAt, seedEntry).
		seedRunAt(t, pool, entryIssue, 1, record.StepPlace{Task: "a", Kind: record.PlaceStep, Place: 1}, keyed, record.RunEntry{Entry: 1},
			seededRaisedAt.Add(-time.Hour), false)
		seedEntry(t, pool, entryIssue, claim.RoleTester, record.RunEntry{Entry: seededEntry, Task: seededEntryTask}, seededRaisedAt)
		if _, err := pool.Exec(t.Context(), `insert into claims (token, project, tree, issue, role, generation, session, session_file,
			state, launch_failures, prompt_failures, prompt_retires, uncertain_streak, step_at)
			values ($1, 'legion', $2, $2, 'tester', 1, 'ses', '/sessions/ses.jsonl', $3, 0, 0, 0, 0, $4)`,
			string(keyed), entryIssue, state, silenceStep()); err != nil {
			t.Fatalf("seed the claim on the tester's step: %v", err)
		}
		seedGivenEntry(t, pool, keyed, seededEntry-1)
		return pool
	}
	sentTheEntry := func(t *testing.T, pool *pgxpool.Pool, what string) {
		t.Helper()
		starts := superviseRowsOf(t, pool, entryIssue, "start")
		if len(starts) != 1 || starts[0].Role != claim.RoleTester || starts[0].Claim != keyed || starts[0].Task != seededEntryTask ||
			starts[0].Entry != seededEntry {
			t.Fatalf("%s queued %+v, want the one start of the tester's step on entry %d's work, naming %s, the claim that works it",
				what, starts, seededEntry, keyed)
		}
	}

	t.Run("the boot starts it", func(t *testing.T) {
		pool := seed(t, "queued")
		engine := testEngine(config.DesignGateRootIssues, nil)
		applyInTx(t, pool, engine, func(ctx context.Context, tx pgx.Tx) error {
			owners, err := engine.queuedPhaseOwners(ctx, tx)
			if err != nil {
				return err
			}
			if len(owners.queued) != 1 || owners.queued[0].token != keyed {
				t.Errorf("the queued phase owners = %+v, want the tester's step's agent %s", owners.queued, keyed)
			}
			return nil
		})
		if _, err := intake.ApplyFact(t.Context(), testpg.ForProject(pool), "daemon", "boot:LEGION:1", intake.DaemonBooted{Boot: 1}, engine, admissionStub{}); err != nil {
			t.Fatalf("apply the boot: %v", err)
		}
		sentTheEntry(t, pool, "the boot")
	})

	t.Run("the boot starts it level with its entry", func(t *testing.T) {
		pool := seed(t, "queued")
		seedGivenEntry(t, pool, keyed, seededEntry)
		engine := testEngine(config.DesignGateRootIssues, nil)
		if _, err := intake.ApplyFact(t.Context(), testpg.ForProject(pool), "daemon", "boot:LEGION:1", intake.DaemonBooted{Boot: 1}, engine, admissionStub{}); err != nil {
			t.Fatalf("apply the boot: %v", err)
		}
		starts := superviseRowsOf(t, pool, entryIssue, "start")
		if len(starts) != 1 || starts[0].Role != claim.RoleTester || starts[0].Claim != keyed || !starts[0].ResumeTask || starts[0].Entry != seededEntry || !starts[0].ResendEntry || !starts[0].RuleResume {
			t.Fatalf("the boot queued %+v, want the one resume start of the tester's step, naming %s, a level resume of entry %d, marked ruleResume", starts, keyed, seededEntry)
		}
	})

	t.Run("the silence watch reads its run", func(t *testing.T) {
		pool := seed(t, "ready")
		engine := testEngine(config.DesignGateRootIssues, nil)
		applyInTx(t, pool, engine, func(ctx context.Context, tx pgx.Tx) error {
			read, err := engine.phaseWorkerRecord(ctx, tx, entryIssue, 1, claim.RoleTester, keyed)
			if err != nil {
				return err
			}
			switch {
			case read == nil:
				t.Errorf("the silence watch read nothing, want the run of %s", keyed)
			case read.run.Claim == nil || read.run.Claim.State != "ready":
				t.Errorf("the silence watch read the run %+v, want the run of %s, ready", read.run, keyed)
			}
			return nil
		})
	})

	// Two claims of one issue can hold the tester's role, and a sweep's fact names the claim it
	// read, its token whole (intake.WorkerSilent.Claim): a fact of the tester's own claim, which
	// works no step, is passed over, so its silence sends key a's agent nothing; the same fact read
	// off key a's claim sends it the entry it stands behind.
	t.Run("a fact of another claim of the role is passed over", func(t *testing.T) {
		for _, tc := range []struct {
			swept claim.Token
			sends bool
		}{{wakeTokenOf(t, entryIssue, claim.RoleTester), false}, {keyed, true}} {
			pool := seed(t, "ready")
			fact := intake.WorkerSilent{Issue: entryIssue, Role: claim.RoleTester, Claim: tc.swept, Generation: 1,
				LastStep: silenceStep(), Bound: time.Minute}
			if _, err := intake.ApplyFact(t.Context(), testpg.ForProject(pool), "supervise", "silence:"+string(tc.swept), fact,
				testEngine(config.DesignGateRootIssues, nil), admissionStub{}); err != nil {
				t.Fatalf("apply the silence of %s: %v", tc.swept, err)
			}
			if !tc.sends {
				if starts := superviseRowsOf(t, pool, entryIssue, "start"); len(starts) != 0 {
					t.Fatalf("the silence of the tester's own claim queued %+v, want nothing: %s works the step", starts, keyed)
				}
				continue
			}
			sentTheEntry(t, pool, "the silence of key a's claim")
		}
	})

	t.Run("its ready is sent the entry it stands behind", func(t *testing.T) {
		pool := seed(t, "ready")
		if _, err := intake.ApplyFact(t.Context(), testpg.ForProject(pool), "supervise", "supervise:tester:2:ready",
			intake.ClaimReady{Issue: entryIssue, Role: claim.RoleTester, Claim: keyed, Launch: 2},
			testEngine(config.DesignGateRootIssues, nil), admissionStub{}); err != nil {
			t.Fatalf("apply the ready: %v", err)
		}
		sentTheEntry(t, pool, "the ready")
	})

	// The ready of the tester's own claim names no claim, and so stands for the tester's own token
	// (record.ClaimOrOwn), which works no step here: it is given no phase task. Read as no claim at
	// all, the ready would be taken as the step's worker's and sent the entry.
	t.Run("the ready of the tester's own claim is sent nothing", func(t *testing.T) {
		pool := seed(t, "ready")
		if _, err := intake.ApplyFact(t.Context(), testpg.ForProject(pool), "supervise", "supervise:tester-own:2:ready",
			intake.ClaimReady{Issue: entryIssue, Role: claim.RoleTester, Launch: 2},
			testEngine(config.DesignGateRootIssues, nil), admissionStub{}); err != nil {
			t.Fatalf("apply the ready: %v", err)
		}
		if starts := superviseRowsOf(t, pool, entryIssue, "start"); len(starts) != 0 {
			t.Fatalf("the ready of the tester's own claim queued %+v, want nothing: %s works the step", starts, keyed)
		}
	})
}

// everyClaimRow is one supervise row a request for every claim of an issue wrote: the role it
// names and the claim it names, "" for none.
type everyClaimRow struct {
	role  claim.Role
	claim claim.Token
}

// A request for every claim of an issue but some (everyClaim) queues one row for each stored claim
// it reaches, naming it where it is not its role's own token, and one by role for each role whose
// step's worker is none of those and none of the claims left out. Here the open run of the
// tester's step names `…-checker`, a stored claim of the tester's role. Leaving that claim out
// leaves out its row and the tester's by role; leaving out the tester's own claim, which is no
// stored claim here, still queues the row that names `…-checker` and no row by the tester's role,
// which stands for the tester's own token, the claim left out. Where the tester works no open run,
// the tester's own claim is its worker, so leaving it out leaves out the row by role and
// `…-checker` still gets its own row. The test proves which rows are queued; the executor acts on
// the claim each row reads back as (record.SuperviseRequest.ClaimOf).
func TestEveryClaimSparesTheRoleWhoseStepsWorkerIsExcepted(t *testing.T) {
	t.Parallel()
	const keyed = claim.Token("legion-legion-legion-208-checker")
	own := wakeToken(t, claim.RoleTester)
	byRole := func(roles ...claim.Role) []everyClaimRow {
		var rows []everyClaimRow
		for _, role := range roles {
			rows = append(rows, everyClaimRow{role: role})
		}
		return rows
	}
	butTester := byRole(claim.RoleArchitect, claim.RolePlanner, claim.RoleImplementer, claim.RoleReviewer, claim.RoleMerger)
	withKeyed := append([]everyClaimRow{{role: claim.RoleTester, claim: keyed}}, butTester...)
	for _, tc := range []struct {
		name   string
		onStep bool
		except []claim.Token
		want   []everyClaimRow
	}{
		{"the claim the tester's open run names", true, []claim.Token{keyed}, butTester},
		{"the tester's own claim, which works no step", true, []claim.Token{own}, withKeyed},
		{"the tester's own claim where the tester works no open run", false, []claim.Token{own}, withKeyed},
		{"no claim", true, nil, withKeyed},
	} {
		t.Run(tc.name, func(t *testing.T) {
			pool := migratedPool(t)
			engine := testEngine(config.DesignGateRootIssues, nil)
			root := stepRoot(t, pool, phase.Testing)
			if _, err := pool.Exec(t.Context(), `insert into claims (token, project, tree, issue, role, generation, session, session_file,
				state, launch_failures, prompt_failures, prompt_retires, uncertain_streak)
				values ($1, 'legion', $2, $2, 'tester', 1, '', '', 'idle', 0, 0, 0, 0)`, string(keyed), root.Key); err != nil {
				t.Fatalf("store the claim %s: %v", keyed, err)
			}
			seedPhase(t, pool, record.PhaseRow{Issue: root.Key, Role: claim.RoleTester, Claim: keyed})
			if tc.onStep {
				seedStepRun(t, pool, root.Key, root.Generation, []claim.Role{claim.RoleImplementer, claim.RoleTester}, 2, keyed)
				seedEntry(t, pool, root.Key, claim.RoleTester, record.RunEntry{Entry: 1}, seededRaisedAt)
			} else {
				// The issue stands in testing on today's plan, its tester's step started under the
				// release before, which counted no start of it and raised the tester's entry on its
				// row: the tester works no open run.
				seedAt(t, pool, root, phase.Testing)
				startedUncounted(t, pool, root.Key, placeOf("step", 3))
				releaseBeforeEntry(t, pool, root.Key, claim.RoleTester, 1, seededRaisedAt)
			}
			applyInTx(t, pool, engine, func(ctx context.Context, tx pgx.Tx) error {
				return engine.everyClaim(ctx, tx, root, "end_session", "a test", tc.except...)
			})
			var got []everyClaimRow
			for _, request := range superviseRowsOf(t, pool, root.Key, "end_session") {
				got = append(got, everyClaimRow{role: request.Role, claim: request.Claim})
			}
			if !slices.Equal(got, tc.want) {
				t.Fatalf("the request left out %v and wrote %+v, want %+v", tc.except, got, tc.want)
			}
		})
	}
}
