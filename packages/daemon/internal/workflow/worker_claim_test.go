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
	"github.com/sjawhar/legion/daemon/internal/pods"
	"github.com/sjawhar/legion/daemon/internal/record"
	"github.com/sjawhar/legion/daemon/internal/store"
	"github.com/sjawhar/legion/daemon/internal/texts"
)

// While the reviewer's step runs, the reviewer's phases row names the claim that works it, here
// `…-tester`, an agent that started as the tester. What the engine tells the reviewer reaches that
// claim: a role message the engine addresses to the reviewer is addressed to it, the stuck message
// of a round GitHub will not merge from is a role message to it, the stuck notice names its topic,
// and the session a review-App review is judged by is its session. A reviewer's token derived from
// the role names `…-reviewer`, which is not the claim on the step.
func TestAReviewStuckNoticeNamesTheReviewersAgent(t *testing.T) {
	t.Parallel()
	ctx := context.Background()
	pool := migratedPool(t)
	engine := returnEngine()
	root := stepRoot(t, pool, phase.Reviewing)
	keyed := wakeTokenOf(t, root.Key, claim.RoleTester)
	reviewer := record.PhaseRow{Issue: root.Key, Role: claim.RoleReviewer, Claim: keyed, StepTask: "a", StepPlace: 3, Entry: 2,
		Decision: &record.ReviewDecision{State: "approved", Head: "head-42"}}
	seedPhase(t, pool, reviewer)
	pr := record.PullRequest{Issue: root.Key, Repo: root.GitHubRepo, Number: 42, HeadSHA: "head-42", MergeState: record.MergeStateBlocked}
	stuck := round{outcome: roundStuck, cause: stuckMergeState, head: "head-42", state: record.MergeStateBlocked}

	applyInTx(t, pool, engine, func(ctx context.Context, tx pgx.Tx) error {
		addressed, err := engine.addressRoles(ctx, tx, root.Project, []roleRecipient{{issue: root.Key, role: claim.RoleReviewer, row: root.Key}}, nil, nil)
		if err != nil {
			return err
		}
		if len(addressed) != 1 || addressed[0].token != keyed || addressed[0].role() != claim.RoleReviewer {
			t.Errorf("a role message to the reviewer is addressed to %+v, want %s as the reviewer", addressed, keyed)
		}
		held, _, err := engine.reviewersClaim(ctx, tx, root)
		if err != nil {
			return err
		}
		if held != keyed {
			t.Errorf("the reviewer's claim is read as %s, want %s", held, keyed)
		}
		if err := engine.tellStuckReview(ctx, tx, root, reviewer, &pr, stuck, "the reviewer"); err != nil {
			return err
		}
		return engine.tellStuckMergeState(ctx, tx, root, reviewer, pr, stuck, "the reviewer")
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

// While the tester's step runs, the tester's phases row names the claim that works it, here
// `…-implementer`, whose stored role is tester. The three reads of a phase worker's claim by the
// engine reach that claim: the boot's resume of a suspended phase owner starts it, the silence
// watch reads its run, and the catch-up of its ready sends it the work of the entry it stands
// behind. A token derived from the role names `…-tester`, a claim that does not exist, so none of
// the three finds a run.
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
		seedPhase(t, pool, record.PhaseRow{Issue: entryIssue, Role: claim.RoleImplementer, Claim: keyed, StepTask: "a", StepPlace: 1, Entry: 1})
		seedPhase(t, pool, record.PhaseRow{Issue: entryIssue, Role: claim.RoleTester, Claim: keyed, StepTask: "a", StepPlace: 2,
			Entry: seededEntry, EntryTask: seededEntryTask, EntryRaisedAt: seededRaisedAt})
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
		if _, err := intake.ApplyFact(t.Context(), pool, "daemon", "boot:LEGION:1", intake.DaemonBooted{Boot: 1}, engine, admissionStub{}); err != nil {
			t.Fatalf("apply the boot: %v", err)
		}
		sentTheEntry(t, pool, "the boot")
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
			if _, err := intake.ApplyFact(t.Context(), pool, "supervise", "silence:"+string(tc.swept), fact,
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
		if _, err := intake.ApplyFact(t.Context(), pool, "supervise", "supervise:tester:2:ready",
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
		if _, err := intake.ApplyFact(t.Context(), pool, "supervise", "supervise:tester-own:2:ready",
			intake.ClaimReady{Issue: entryIssue, Role: claim.RoleTester, Launch: 2},
			testEngine(config.DesignGateRootIssues, nil), admissionStub{}); err != nil {
			t.Fatalf("apply the ready: %v", err)
		}
		if starts := superviseRowsOf(t, pool, entryIssue, "start"); len(starts) != 0 {
			t.Fatalf("the ready of the tester's own claim queued %+v, want nothing: %s works the step", starts, keyed)
		}
	})
}

// The reviewer's phases row names the claim that works its step, `…-tester`, with the stored role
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
		rig := newWakeRig(t)
		setWakeIssuePhase(t, rig.pool, phase.Reviewing)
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
		seedPhase(t, rig.pool, record.PhaseRow{Issue: "LEGION-208", Role: claim.RoleReviewer, Claim: agent, StepTask: "a", StepPlace: 3, Entry: 1})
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
			rig := newWakeRig(t)
			setWakeIssuePhase(t, rig.pool, phase.Testing)
			if tc.one {
				seedPhase(t, rig.pool, record.PhaseRow{Issue: "LEGION-208", Role: claim.RoleTester, Claim: implementer, StepTask: "a", StepPlace: 2, Entry: 1})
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
// which the reviewer's phases row names on its step and which serves the issue's run. Sorted by
// token the old claim comes first, and a join by role would give the step's worker the earlier run,
// so its phase reminder would hold no pod (idlePhaseOpen). Read through the store, the worker
// serves its own run and its reminder holds, and the old claim's holds nothing.
func TestTheStoredIdleViewGivesEachClaimOfARoleItsOwnServingRun(t *testing.T) {
	t.Parallel()
	ctx := context.Background()
	rig := newWakeRig(t)
	setWakeIssuePhase(t, rig.pool, phase.Reviewing)
	old, worker := wakeToken(t, claim.RoleReviewer), wakeToken(t, claim.RoleTester)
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
	seedPhase(t, rig.pool, record.PhaseRow{Issue: "LEGION-208", Role: claim.RoleReviewer, Claim: worker, StepTask: "a", StepPlace: 3, Entry: 1})
	st, err := store.Open(ctx, rig.pool.Config().ConnString())
	if err != nil {
		t.Fatalf("open the store over the test pool: %v", err)
	}
	t.Cleanup(st.Close)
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
// step's worker is none of those and none of the claims left out. Here the tester's row names
// `…-checker`, a stored claim of the tester's role, on its step. Leaving that claim out leaves out
// its row and the tester's by role; leaving out the tester's own claim, which is no stored claim
// here, still queues the row that names `…-checker` and no row by the tester's role, which stands
// for the tester's own token, the claim left out. Where the tester's row runs no step, the tester's
// own claim is its worker, so leaving it out leaves out the row by role and `…-checker` still gets
// its own row. The test proves which rows are queued; the executor acts on the claim each row reads
// back as (record.SuperviseRequest.ClaimOf).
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
	onStep := record.PhaseRow{Claim: keyed, StepTask: "a", StepPlace: 2}
	for _, tc := range []struct {
		name   string
		row    record.PhaseRow
		except []claim.Token
		want   []everyClaimRow
	}{
		{"the claim the tester's row names on its step", onStep, []claim.Token{keyed}, butTester},
		{"the tester's own claim, which works no step", onStep, []claim.Token{own}, withKeyed},
		{"the tester's own claim where its row runs no step", record.PhaseRow{Claim: keyed}, []claim.Token{own}, withKeyed},
		{"no claim", onStep, nil, withKeyed},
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
			row := tc.row
			row.Issue, row.Role, row.Entry = root.Key, claim.RoleTester, 1
			seedPhase(t, pool, row)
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

// Where one claim token is addressed under more than one role (record.WorkerClaim), addressRoles
// sends it one copy whose urgency is the highest urgency any of those roles gets (texts.Med beats
// texts.Low). For a CI settlement (tellChecks), the architect is addressed first and gets low while
// a worker holds the phase, while the worker of the phase gets med; keeping only the first role's
// urgency would send the shared claim low instead of med.
//
// The first two cases put the architect's claim on the phase worker's step (a built-in tester in
// testing, and a deployment-defined checker at step), where the architect is first (low) and the
// phase worker is second (med), so both fail without the fix. The third puts the implementer's
// claim on the deployment-defined checker's step, where the two roles also have differing urgencies
// (med for the checker, low for the implementer) and the one copy it receives is med.
func TestASettlementOnASharedClaimTakesTheHighestUrgency(t *testing.T) {
	t.Parallel()
	t.Run("architect and phase worker on one claim", func(t *testing.T) {
		pool := migratedPool(t)
		root := stepRoot(t, pool, phase.Testing)
		architect := wakeTokenOf(t, root.Key, claim.RoleArchitect)
		seedPhase(t, pool, record.PhaseRow{Issue: root.Key, Role: claim.RoleTester, Claim: architect, StepTask: "a", StepPlace: 2, Entry: 1})

		applyRefusingNothing(t, pool, mergingEngine(), settledAt("head", 1, "unit"))

		told := settledTold(t, []claim.Role{claim.RoleArchitect, claim.RoleImplementer}, phase.Testing, "head", 1, failed("unit"))
		told[0].Urgency = texts.Med
		told[1].Urgency = texts.Low
		assertRoleMessages(t, pool, root.Key, told)
	})

	t.Run("architect and deployment step worker on one claim", func(t *testing.T) {
		pool := migratedPool(t)
		root := stepRoot(t, pool, phase.Step)
		seedStepsAt(t, pool, root.Key, root.Generation, 2, map[string]string{"checker": "testing"}, "implementer", "checker")
		architect := wakeTokenOf(t, root.Key, claim.RoleArchitect)
		seedPhase(t, pool, record.PhaseRow{Issue: root.Key, Role: claim.RoleImplementer, Claim: "implement-claim"})
		seedPhase(t, pool, record.PhaseRow{Issue: root.Key, Role: "checker", Claim: architect, StepTask: "a", StepPlace: 2, Entry: 1})

		applyRefusingNothing(t, pool, mergingEngine(), settledAt("head", 1, "unit"))

		told := settledTold(t, []claim.Role{claim.RoleArchitect, claim.RoleImplementer}, phase.Step, "head", 1, failed("unit"))
		told[0].Urgency = texts.Med
		told[1].Urgency = texts.Low
		assertRoleMessages(t, pool, root.Key, told)
	})

	t.Run("implementer and deployment step worker on one claim", func(t *testing.T) {
		pool := migratedPool(t)
		root := stepRoot(t, pool, phase.Step)
		seedStepsAt(t, pool, root.Key, root.Generation, 2, map[string]string{"checker": "testing"}, "implementer", "checker")
		implementer := wakeTokenOf(t, root.Key, claim.RoleImplementer)
		seedPhase(t, pool, record.PhaseRow{Issue: root.Key, Role: claim.RoleImplementer, Claim: implementer})
		seedPhase(t, pool, record.PhaseRow{Issue: root.Key, Role: "checker", Claim: implementer, StepTask: "a", StepPlace: 2, Entry: 1})

		applyRefusingNothing(t, pool, mergingEngine(), settledAt("head", 1, "unit"))

		told := settledTold(t, []claim.Role{claim.RoleArchitect, claim.RoleImplementer}, phase.Step, "head", 1, failed("unit"))
		told[0].Urgency = texts.Low
		told[1].Urgency = texts.Med
		assertRoleMessages(t, pool, root.Key, told)
	})
}

// tellGateMoved is the other caller of addressRoles that computes urgency across multiple
// recipients (every running step worker of the tree plus the root's architect) and sends
// roleMessages directly. Here a running implementer step names the root architect's claim token,
// so addressRoles deduplicates [implementer, architect] to one copy on that token. GateMoved has
// no per-role urgency rule in texts/kinds.go, so its urgencies agree on med for every role
// (CISettled is the only RoleMessage kind whose urgency varies by reader).
func TestAGateMovedMessageOnASharedClaimAddressesEveryRoleOnce(t *testing.T) {
	t.Parallel()
	pool := migratedPool(t)
	engine := testEngine(config.DesignGateRootIssues, nil)
	root := stepRoot(t, pool, phase.Implementing)
	seedStepsAt(t, pool, root.Key, root.Generation, 1, nil, "implementer", "tester")
	architect := wakeTokenOf(t, root.Key, claim.RoleArchitect)
	seedPhase(t, pool, record.PhaseRow{Issue: root.Key, Role: claim.RoleImplementer, Claim: architect, StepTask: "a", StepPlace: 1, Entry: 1})

	applyInTx(t, pool, engine, func(ctx context.Context, tx pgx.Tx) error {
		return engine.tellGateMoved(ctx, tx, root.Key, record.DesignStepSpec, root.Key, "artifact-208", 2, 2, false, nil, nil)
	})

	assertRoleMessages(t, pool, root.Key, []roleTold{{
		Role:    string(architect),
		Urgency: texts.Med,
		Record:  gateMoved(record.DesignStepSpec, "artifact-208", 2, false),
	}})
}
