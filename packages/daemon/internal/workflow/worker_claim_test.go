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
	"github.com/sjawhar/legion/daemon/internal/pods"
	"github.com/sjawhar/legion/daemon/internal/record"
	"github.com/sjawhar/legion/daemon/internal/record/recordtest"
	"github.com/sjawhar/legion/daemon/internal/store"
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
		if err := recordtest.PutPlan(t.Context(), tx, records, v, []record.PlanTask{task}, steps); err != nil {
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
// claim: the boot's resume of a suspended phase owner starts it, the silence watch reads its run,
// and the catch-up of its ready sends it the work of the entry it stands behind. A token derived
// from the role names `…-tester`, a claim that does not exist, so none of the three finds a run.
// The boot's resume of a claim the daemon suspended by rule names that claim on its start, behind
// its entry as level with it (startSuspendedOwner), since the outbox acts on the claim a row names
// and a start that names none reaches the tester's own token.
func TestASuspendedAgentOnItsSecondRoleIsResumedAndWatched(t *testing.T) {
	t.Parallel()
	issue := record.Issue{Key: entryIssue, Repo: "sjawhar/legion", DefaultBranch: "main", GitHubRepo: "sjawhar/legion",
		Tree: entryIssue, Project: "LEGION", Title: "root", Phase: phase.Testing, Generation: 1, Status: "testing", Rank: "U", HandedOver: true}
	keyed := wakeTokenOf(t, entryIssue, claim.RoleImplementer)
	seed := func(t *testing.T, state, suspendedBy string) *pgxpool.Pool {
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
			state, launch_failures, prompt_failures, prompt_retires, uncertain_streak, suspended_by, step_at)
			values ($1, 'legion', $2, $2, 'tester', 1, 'ses', '/sessions/ses.jsonl', $3, 0, 0, 0, 0, $4, $5)`,
			string(keyed), entryIssue, state, suspendedBy, silenceStep()); err != nil {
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

	t.Run("the boot resumes it", func(t *testing.T) {
		pool := seed(t, "suspended", "daemon")
		engine := testEngine(config.DesignGateRootIssues, nil)
		applyInTx(t, pool, engine, func(ctx context.Context, tx pgx.Tx) error {
			owners, err := engine.suspendedPhaseOwners(ctx, tx)
			if err != nil {
				return err
			}
			if len(owners.suspended) != 1 || owners.suspended[0].token != keyed {
				t.Errorf("the suspended phase owners = %+v, want the tester's step's agent %s", owners.suspended, keyed)
			}
			return nil
		})
		if _, err := intake.ApplyFact(t.Context(), testpg.ForProject(pool), "daemon", "boot:LEGION:1", intake.DaemonBooted{Boot: 1}, engine, admissionStub{}); err != nil {
			t.Fatalf("apply the boot: %v", err)
		}
		sentTheEntry(t, pool, "the boot")
		if start := superviseRowsOf(t, pool, entryIssue, "start")[0]; start.Claim != keyed {
			t.Fatalf("the boot's start names the claim %q, want %s, the tester's step's agent", start.Claim, keyed)
		}
	})

	t.Run("the boot resumes it level with its entry", func(t *testing.T) {
		pool := seed(t, "suspended", "daemon")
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
		pool := seed(t, "ready", "")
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
			pool := seed(t, "ready", "")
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
		pool := seed(t, "ready", "")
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
		pool := seed(t, "ready", "")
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

// The reviewer's open run names the claim that works its step, `…-tester`, with the stored role
// reviewer, beside the reviewer's own claim `…-reviewer`, which stands released and sorts first. A
// CI settlement wakes the reviewer only where the claim that works the step is the one released:
// while that claim runs, the settlement wakes nothing, though another claim of the role stands
// released. A wake that took the first released claim of the role would start the role with the
// settlement's task while its worker is in a turn.
func TestAWakeStartsTheWorkerOfTheRolesStep(t *testing.T) {
	t.Parallel()
	agent := wakeToken(t, claim.RoleTester)
	seed := func(t *testing.T, agentState string) wakeRig {
		t.Helper()
		rig := newWakeRigOn(t, func(pool *pgxpool.Pool) {
			seedStepRun(t, pool, "LEGION-208", wakeIssueGeneration, []claim.Role{claim.RoleImplementer, claim.RoleTester, claim.RoleReviewer}, 3, agent)
		})
		seedReleasedClaim(t, rig.pool, claim.RoleReviewer, "session-reviewer")
		suspendedBy := "released"
		if agentState != "suspended" {
			suspendedBy = ""
		}
		if _, err := rig.pool.Exec(context.Background(), `insert into claims (token, project, tree, issue, role, generation,
			session, session_file, state, suspended_by, serving_generation, launch_failures, prompt_failures, prompt_retires, uncertain_streak)
			values ($1, $2, 'LEGION-208', 'LEGION-208', 'reviewer', 1, 'session-tester', '', $3, $4, $5, 0, 0, 0, 0)`,
			string(agent), wakeProjectToken(t), agentState, suspendedBy, int64(wakeIssueGeneration)); err != nil {
			t.Fatalf("seed the claim on the reviewer's step: %v", err)
		}
		seedPhase(t, rig.pool, record.PhaseRow{Issue: "LEGION-208", Role: claim.RoleReviewer, Claim: agent, StepTask: "a", StepPlace: 3})
		seedEntry(t, rig.pool, "LEGION-208", claim.RoleReviewer, record.RunEntry{Entry: 1}, seededRaisedAt)
		return rig
	}

	t.Run("a settlement while the step's agent is released", func(t *testing.T) {
		rig := seed(t, "suspended")
		rig.apply("settled", settlement("head1", "build"))
		if starts := superviseRowsOf(t, rig.pool, "LEGION-208", "start"); len(starts) != 1 || starts[0].Role != claim.RoleReviewer || starts[0].Claim != agent {
			t.Fatalf("the settlement queued %+v, want the one start of the reviewer's step, naming the claim that works it, %s", starts, agent)
		}
		if resumes := wakeResumes(t, rig.pool); len(resumes) != 1 || resumes[0] != [2]string{string(claim.RoleReviewer), pods.WakeChecks} {
			t.Fatalf("pod resumes = %v, want the one %s wake of the reviewer", resumes, pods.WakeChecks)
		}
	})

	t.Run("a settlement while the step's agent runs", func(t *testing.T) {
		rig := seed(t, "working")
		rig.apply("settled", settlement("head1", "build"))
		if starts := superviseRowsOf(t, rig.pool, "LEGION-208", "start"); len(starts) != 0 {
			t.Fatalf("the settlement queued %+v, want no wake: the reviewer's step's agent runs", starts)
		}
		if resumes := wakeResumes(t, rig.pool); len(resumes) != 0 {
			t.Fatalf("pod resumes = %v, want none", resumes)
		}
	})
}

// A settlement wakes the claim of the worker on each released step's role and tells the rest of
// its recipients, each resolved to its claim first (tellChecks): a claim the settlement woke is told
// nothing, whichever recipient role it works. Here the implementer's claim, released, works the
// tester's step too, so the settlement wakes it once, as the tester's worker, and the implementer,
// a recipient of every settlement outside merging, is that same claim and is told nothing; the
// architect alone gets the role message. The control is the tester's own claim, which holds no
// claim the wake could bring back: the architect, the tester and the released implementer are each
// told once.
func TestASettlementTellsNoRecipientWhoseClaimItWoke(t *testing.T) {
	t.Parallel()
	implementer := wakeToken(t, claim.RoleImplementer)
	for _, tc := range []struct {
		name string
		one  bool
		want []string
	}{
		{name: "the implementer's claim on the tester's step", one: true, want: []string{string(wakeToken(t, claim.RoleArchitect))}},
		{name: "the tester's own claim", want: []string{string(wakeToken(t, claim.RoleArchitect)), string(wakeToken(t, claim.RoleTester)), string(implementer)}},
	} {
		t.Run(tc.name, func(t *testing.T) {
			var rig wakeRig
			if tc.one {
				rig = newWakeRigOn(t, func(pool *pgxpool.Pool) {
					seedStepRun(t, pool, "LEGION-208", wakeIssueGeneration, []claim.Role{claim.RoleImplementer, claim.RoleTester}, 2, implementer)
				})
				seedPhase(t, rig.pool, record.PhaseRow{Issue: "LEGION-208", Role: claim.RoleTester, Claim: implementer, StepTask: "a", StepPlace: 2})
				seedEntry(t, rig.pool, "LEGION-208", claim.RoleTester, record.RunEntry{Entry: 1}, seededRaisedAt)
			} else {
				rig = newWakeRig(t)
				setWakeIssuePhase(t, rig.pool, phase.Testing)
			}
			rig.apply("settled", settlement("head1", "build"))
			if got := roleMessageTokens(t, rig.pool); !slices.Equal(got, tc.want) {
				t.Fatalf("the settlement told %v, want %v", got, tc.want)
			}
		})
	}
}

// The stored idle view gives each claim the run it serves by its own row, joined by token: here two
// claims of the reviewer's role, the old `…-reviewer`, which served an earlier run, and `…-tester`,
// whose open run on the reviewer's step names it and which serves the issue's run. Sorted by token
// the old claim comes first, and a join by role would give the step's worker the earlier run, so
// its phase reminder would hold no pod (idlePhaseOpen). Read through the store, the worker serves
// its own run and its reminder holds, and the old claim's holds nothing.
func TestTheStoredIdleViewGivesEachClaimOfARoleItsOwnServingRun(t *testing.T) {
	t.Parallel()
	ctx := context.Background()
	old, worker := wakeToken(t, claim.RoleReviewer), wakeToken(t, claim.RoleTester)
	rig := newWakeRigOn(t, func(pool *pgxpool.Pool) {
		seedStepRun(t, pool, "LEGION-208", wakeIssueGeneration, []claim.Role{claim.RoleImplementer, claim.RoleTester, claim.RoleReviewer}, 3, worker)
	})
	for _, c := range []struct {
		token   claim.Token
		serving int64
	}{{old, wakeIssueGeneration - 1}, {worker, wakeIssueGeneration}} {
		if _, err := rig.pool.Exec(ctx, `insert into claims (token, project, tree, issue, role, generation, session, session_file, state,
			serving_generation, launch_failures, prompt_failures, prompt_retires, uncertain_streak)
			values ($1, $2, 'LEGION-208', 'LEGION-208', 'reviewer', 1, '', '', 'idle', $3, 0, 0, 0, 0)`,
			string(c.token), wakeProjectToken(t), c.serving); err != nil {
			t.Fatalf("seed the claim %s: %v", c.token, err)
		}
	}
	seedPhase(t, rig.pool, record.PhaseRow{Issue: "LEGION-208", Role: claim.RoleReviewer, Claim: worker, StepTask: "a", StepPlace: 3})
	seedEntry(t, rig.pool, "LEGION-208", claim.RoleReviewer, record.RunEntry{Entry: 1}, seededRaisedAt)
	st, err := testpg.OpenStore(ctx, rig.pool.Config().ConnString())
	if err != nil {
		t.Fatalf("open the store over the test pool: %v", err)
	}
	t.Cleanup(st.Close)
	st.ReadIdleRecordsWith(func(ctx context.Context, tx pgx.Tx, issue string, generation uint64, standing pods.StepStanding, claims []pods.IdleClaim) error {
		return record.FillIdleClaims(ctx, record.NewStore(), tx, issue, generation, standing, claims)
	})
	var view pods.IdleView
	if _, err := st.ReleaseIdleIssue(ctx, wakeProjectToken(t), "LEGION-208", func(read pods.IdleView) (store.IdleReleaseMark, error) {
		view = read
		return store.IdleReleaseMark{}, nil
	}, nil); err != nil {
		t.Fatalf("read the idle view: %v", err)
	}
	read := 0
	for _, c := range view.Claims {
		if c.Token != old && c.Token != worker {
			continue
		}
		read++
		want := c.Token == worker
		if serves := c.ServingGeneration == wakeIssueGeneration; serves != want {
			t.Errorf("the claim %s serves run %d, want the issue's run %t", c.Token, c.ServingGeneration, want)
		}
		if holds := idlePhaseOpen(view, IdleOpenSteps(view), c); holds != want {
			t.Errorf("the claim %s holds the pod on its phase reminder %t, want %t", c.Token, holds, want)
		}
	}
	if read != 2 {
		t.Fatalf("the idle view holds %d of the two claims of the reviewer's role: %+v", read, view.Claims)
	}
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
				return engine.everyClaim(ctx, tx, root, "suspend", "a test", tc.except...)
			})
			var got []everyClaimRow
			for _, request := range superviseRowsOf(t, pool, root.Key, "suspend") {
				got = append(got, everyClaimRow{role: request.Role, claim: request.Claim})
			}
			if !slices.Equal(got, tc.want) {
				t.Fatalf("the request left out %v and wrote %+v, want %+v", tc.except, got, tc.want)
			}
		})
	}
}
