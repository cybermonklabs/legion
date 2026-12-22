package workflow

import (
	"strings"
	"testing"
	"time"

	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgxpool"

	"github.com/sjawhar/legion/daemon/internal/claim"
	"github.com/sjawhar/legion/daemon/internal/config"
	"github.com/sjawhar/legion/daemon/internal/intake"
	"github.com/sjawhar/legion/daemon/internal/phase"
	"github.com/sjawhar/legion/daemon/internal/pods"
	"github.com/sjawhar/legion/daemon/internal/record"
	"github.com/sjawhar/legion/daemon/internal/supervise"
	"github.com/sjawhar/legion/daemon/internal/testpg"
)

// seedReleaseStopped seeds the claim of role on issue, a member of LEGION-208's tree, as the
// project release leaves it: queued with the release mark, its session kept and at given entry.
// The controller's claim is on no issue and no tree.
func seedReleaseStopped(t *testing.T, pool *pgxpool.Pool, issue string, role claim.Role, given int64) claim.Token {
	t.Helper()
	project, err := claim.ProjectToken("LEGION")
	if err != nil {
		t.Fatal(err)
	}
	token, tree := claim.ControllerToken(project), ""
	if role != claim.RoleController {
		if token, err = claim.NewToken(project, issue, role); err != nil {
			t.Fatal(err)
		}
		tree = "LEGION-208"
	}
	seedReleaseStoppedToken(t, pool, issue, tree, token, role, given)
	return token
}

// seedReleaseStoppedToken is seedReleaseStopped of the claim token on issue, in tree, stored on
// role: a keyed agent's claim among them.
func seedReleaseStoppedToken(t *testing.T, pool *pgxpool.Pool, issue, tree string, token claim.Token, role claim.Role, given int64) {
	t.Helper()
	project, err := claim.ProjectToken("LEGION")
	if err != nil {
		t.Fatal(err)
	}
	if _, err := pool.Exec(t.Context(), `insert into claims (token, project, tree, issue, role, generation, session, session_file,
		state, launch_failures, prompt_failures, prompt_retires, uncertain_streak, release_stopped, given_entry)
		values ($1, $2, $3, $4, $5, 1, $6, '/sessions/ses.jsonl', 'queued', 0, 0, 0, 0, true, $7)`,
		string(token), project, tree, issue, string(role), "ses-"+string(token), given); err != nil {
		t.Fatalf("seed the %s %s the project release stopped: %v", issue, role, err)
	}
}

func seedReleaseStoppedRunClaim(t *testing.T, pool *pgxpool.Pool, issue string, role claim.Role, generation uint64, session string) {
	t.Helper()
	seedRunClaim(t, pool, issue, role, generation, "queued", session)
	token := treeRoleToken(t, issue, role)
	tag, err := pool.Exec(t.Context(), `update claims set release_stopped = true where token = $1`, token)
	if err != nil || tag.RowsAffected() != 1 {
		t.Fatalf("mark one queued claim %s as stopped by release: %s, %v", token, tag, err)
	}
}

// The daemon's next boot starts again each claim the project release stopped, whatever its role,
// one start each, at its wake pace, on the session the claim kept; a claim one of the boot's
// other steps already started gets none, and the controller's
// claim is left to its keeper. Each case is one role kind of the tree, read off one boot:
//
//   - the tree's architect, which the resume by rule never starts: a start with no task and no
//     phase, so no phase fence ends it while it waits its turn;
//   - a phase owner level with the entry its run names, and one whose turn the release
//     cut, holding that turn's task: a start of its phase carrying the phase's resume task, so its
//     ready writes no second start (readyWorkerTask); the outbox sends a claim that still holds
//     its cut turn's task that task and not this one, and the release's ask is no task;
//   - a phase owner behind its entry: that entry's work at that entry, as admission's pass sends
//     it;
//   - a role of an earlier phase: a start with no task and no phase;
//   - the role of an open look of a closed issue's production check: that look's start again,
//     with the look's own id, no task and no second look opened;
//   - a claim admission's first pass already started, behind its entry: that start and no other;
//   - the controller: nothing.
//
// The claim's durable release mark identifies these starts; the starts themselves carry no RuleResume.
func TestTheBootStartsEachClaimTheProjectReleaseStoppedOnce(t *testing.T) {
	t.Parallel()
	pool := migratedPool(t)
	ctx := t.Context()
	root := "LEGION-208"
	seedAt(t, pool, record.Issue{Key: root, Repo: "acme/widgets", DefaultBranch: "main", GitHubRepo: "acme/widgets", Tree: root,
		Project: "LEGION", Title: "root", Phase: phase.Implementing, Generation: 1, Status: "in_progress", Rank: "U", HandedOver: true}, phase.Implementing)
	seedSlot(t, pool, record.Slot{Issue: root, Index: 0})
	child := func(key string, p phase.Phase, status string) {
		issue := record.Issue{Key: key, Repo: "acme/widgets", DefaultBranch: "main", GitHubRepo: "acme/widgets", Tree: root,
			Parent: &root, Project: "LEGION", Title: key, Phase: p, Generation: 1, Status: status, Rank: "V"}
		if p == phase.Done {
			seedIssue(t, pool, issue)
		} else {
			seedAt(t, pool, issue, p)
		}
	}
	child("LEGION-209", phase.Testing, "in_progress")
	child("LEGION-210", phase.Implementing, "in_progress")
	child("LEGION-211", phase.Implementing, "in_progress")
	child("LEGION-212", phase.Done, "done")

	seedReleaseStopped(t, pool, root, claim.RoleArchitect, 0)
	levelOwner := seedReleaseStopped(t, pool, root, claim.RoleImplementer, seededEntry)
	seedPhase(t, pool, record.PhaseRow{Issue: root, Role: claim.RoleImplementer, Claim: levelOwner})
	seedEntry(t, pool, root, claim.RoleImplementer, record.RunEntry{Entry: seededEntry, Task: "Implement the root."}, seededRaisedAt)
	seedReleaseStopped(t, pool, root, claim.RolePlanner, 0)

	behindOwner := seedReleaseStopped(t, pool, "LEGION-209", claim.RoleTester, seededEntry-1)
	behindTask := "Test LEGION-209 again: the implementer pushed a fix."
	seedPhase(t, pool, record.PhaseRow{Issue: "LEGION-209", Role: claim.RoleTester, Claim: behindOwner})
	seedEntry(t, pool, "LEGION-209", claim.RoleTester, record.RunEntry{Entry: seededEntry, Task: behindTask}, seededRaisedAt)

	cutTurn := seedReleaseStopped(t, pool, "LEGION-210", claim.RoleImplementer, 0)
	if _, err := pool.Exec(ctx, `insert into pending_task_deliveries (claim_token, delivery_id, task, phase, generation, queued_at)
		values ($1, 'outbox:7', 'Implement LEGION-210.', 'implementing', 1, now())`, string(cutTurn)); err != nil {
		t.Fatalf("seed the task of the turn the release cut: %v", err)
	}

	started := seedReleaseStopped(t, pool, "LEGION-211", claim.RoleImplementer, seededEntry-1)
	startedTask := "Implement LEGION-211 on entry 4."
	seedPhase(t, pool, record.PhaseRow{Issue: "LEGION-211", Role: claim.RoleImplementer, Claim: started})
	seedEntry(t, pool, "LEGION-211", claim.RoleImplementer, record.RunEntry{Entry: seededEntry, Task: startedTask}, seededRaisedAt)
	seedRecord(t, pool, func(tx pgx.Tx) error {
		row, err := record.NewOutboxRow("LEGION-211", record.SuperviseRequest{Op: "start", Tree: root, Role: claim.RoleImplementer,
			Task: startedTask, Generation: 1, Phase: phase.Implementing, Entry: seededEntry}, time.Now())
		if err != nil {
			return err
		}
		return record.NewStore().Enqueue(ctx, tx, row)
	})

	lookOpened := time.Date(2026, 9, 22, 0, 0, 0, 0, time.UTC)
	const lookID = "LOOKIDOFLEGION212LOOKTWO00"
	seedReleaseStopped(t, pool, "LEGION-212", claim.RoleTester, 0)
	seedRecord(t, pool, func(tx pgx.Tx) error {
		return record.NewStore().PutProductionCheck(ctx, tx, record.ProductionCheck{
			Issue: "LEGION-212", Project: "LEGION", Tree: root, Repo: "acme/widgets", Number: 12, MergeSHA: "merge-12",
			OpenedAt: lookOpened, BoundAt: lookOpened.Add(24 * time.Hour), Role: claim.RoleTester, Looks: 2, LookOpen: true,
			LookWakeAt: &lookOpened, LastWakeKind: wakeMerge, LastWakeDetail: "merge-12", LastWakeAt: &lookOpened,
			LookID: lookID, LookIDLook: 2, LookIDOpenedAt: lookOpened,
		})
	})

	seedReleaseStopped(t, pool, "", claim.RoleController, 0)

	if _, err := intake.ApplyFact(ctx, testpg.ForProject(pool), "daemon", "boot:LEGION:1", intake.DaemonBooted{Boot: 1},
		testEngine(config.DesignGateRootIssues, nil), admissionStub{}); err != nil {
		t.Fatalf("apply the boot: %v", err)
	}

	one := func(t *testing.T, issue string, role claim.Role) record.SuperviseRequest {
		t.Helper()
		starts := roleStartsOf(t, pool, issue, role)
		if len(starts) != 1 {
			t.Fatalf("the boot left %s's %s the starts %+v, want exactly one", issue, role, starts)
		}
		return starts[0]
	}
	taskless := func(t *testing.T, start record.SuperviseRequest, wantPhase phase.Phase) {
		t.Helper()
		if start.Task != "" || start.Entry != 0 || start.Phase != wantPhase || start.RuleResume || start.NeedsSlot || start.CheckLook != 0 {
			t.Fatalf("the boot's start = %+v, want no task, no entry, phase %q, no RuleResume and no slot", start, wantPhase)
		}
	}
	resuming := func(t *testing.T, start record.SuperviseRequest, issue record.Issue, entry int64) {
		t.Helper()
		if want := phaseResumeTask(t, pool, testEngine(config.DesignGateRootIssues, nil), issue.Key); start.Task != want || !start.ResumeTask ||
			start.Entry != entry || !start.ResendEntry || start.Phase != issue.Phase || start.RuleResume || start.NeedsSlot || start.CheckLook != 0 {
			t.Fatalf("the boot's start = %+v, want phase %q carrying the resume task %q, marked ResumeTask, a level resume of entry %d, no RuleResume and no slot",
				start, issue.Phase, want, entry)
		}
	}

	t.Run("the tree's architect", func(t *testing.T) {
		taskless(t, one(t, root, claim.RoleArchitect), "")
	})
	t.Run("a phase owner level with its entry", func(t *testing.T) {
		resuming(t, one(t, root, claim.RoleImplementer), record.Issue{Key: root, Title: "root", Phase: phase.Implementing}, seededEntry)
	})
	t.Run("a phase owner behind its entry", func(t *testing.T) {
		start := one(t, "LEGION-209", claim.RoleTester)
		if start.Task != behindTask || start.Entry != seededEntry || start.Phase != phase.Testing || start.RuleResume {
			t.Fatalf("the boot's start of the tester behind its entry = %+v, want entry %d's work %q at that entry, in testing, without RuleResume",
				start, seededEntry, behindTask)
		}
	})
	t.Run("a role of an earlier phase", func(t *testing.T) {
		taskless(t, one(t, root, claim.RolePlanner), "")
	})
	t.Run("a cut turn holding its task", func(t *testing.T) {
		resuming(t, one(t, "LEGION-210", claim.RoleImplementer), record.Issue{Key: "LEGION-210", Title: "LEGION-210", Phase: phase.Implementing}, 0)
	})
	t.Run("the role of an open production check look", func(t *testing.T) {
		start := one(t, "LEGION-212", claim.RoleTester)
		if start.CheckLook != 2 || !start.CheckOpenedAt.Equal(lookOpened) || start.LookID != lookID || start.Task != "" || start.Phase != "" || start.RuleResume {
			t.Fatalf("the boot's start of the check's tester = %+v, want look 2 of the check opened %s again with the look's own id, with no task, phase or RuleResume",
				start, lookOpened)
		}
		if check := productionCheck(t, pool, "LEGION-212"); check.Looks != 2 || !check.LookOpen {
			t.Fatalf("the check after the boot = %+v, want it still at look 2, open: the boot opens no next look", check)
		}
	})
	t.Run("a claim admission's pass already started", func(t *testing.T) {
		start := one(t, "LEGION-211", claim.RoleImplementer)
		if start.Task != startedTask || start.RuleResume {
			t.Fatalf("the start of the implementer admission started = %+v, want admission's own and no second", start)
		}
	})
	t.Run("the controller", func(t *testing.T) {
		if got := superviseRequests(t, pool, "start"); got["/"+string(claim.RoleController)] != 0 {
			t.Fatalf("the boot queued starts %v, want none of the controller, which its keeper resumes", got)
		}
	})
	if got, want := superviseRequests(t, pool, "start"), map[string]int{
		root + "/architect": 1, root + "/implementer": 1, root + "/planner": 1, "LEGION-209/tester": 1,
		"LEGION-210/implementer": 1, "LEGION-211/implementer": 1, "LEGION-212/tester": 1,
	}; !sameCounts(got, want) {
		t.Fatalf("the boot queued starts %v, want %v", got, want)
	}
}

func makeQueuedReleaseStartUnreadable(t *testing.T, pool *pgxpool.Pool, issue string, role claim.Role, retroRun string) {
	t.Helper()
	tag, err := pool.Exec(t.Context(), `update outbox set payload = payload || '{"crit":["probe-unknown"]}'::jsonb
		where issue = $1 and kind = 'supervise' and payload->>'op' = 'start' and payload->>'role' = $2
		  and coalesce(payload->>'retroRun', '') = $3`, issue, string(role), retroRun)
	if err != nil || tag.RowsAffected() != 1 {
		t.Fatalf("make %s's queued %s start unreadable: %d rows, %v; want one", issue, role, tag.RowsAffected(), err)
	}
}

func TestTheBootKeepsTheQueuedStartOfAReleaseStoppedClaim(t *testing.T) {
	t.Parallel()
	for _, tc := range []struct {
		name             string
		look, unreadable bool
	}{
		{name: "ordinary readable"},
		{name: "ordinary unreadable", unreadable: true},
		{name: "look readable", look: true},
		{name: "look unreadable", look: true, unreadable: true},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			ctx, pool := t.Context(), migratedPool(t)
			const root = "LEGION-208"
			const role = claim.RoleTester
			engine := testEngine(config.DesignGateRootIssues, nil)
			seedIssue(t, pool, record.Issue{Key: root, Repo: "acme/widgets", DefaultBranch: "main", GitHubRepo: "acme/widgets",
				Tree: root, Project: "LEGION", Title: "root", Phase: phase.Implementing, Generation: 1, Status: "in_progress", Rank: "U", HandedOver: true})
			seedSlot(t, pool, record.Slot{Issue: root, Index: 0})
			issue := root
			start := record.ReleaseStoppedStart(root, role, "", 1)
			if tc.look {
				issue = "LEGION-212"
				seedIssue(t, pool, record.Issue{Key: issue, Repo: "acme/widgets", DefaultBranch: "main", GitHubRepo: "acme/widgets",
					Tree: root, Project: "LEGION", Title: "closed", Phase: phase.Done, Generation: 1, Status: "done", Rank: "V"})
				opened := engine.now().Add(-time.Hour)
				const lookID = "LOOKIDOFLEGION212LOOKTWO00"
				putProductionCheck(t, pool, record.ProductionCheck{
					Issue: issue, Project: "LEGION", Tree: root, Repo: "acme/widgets", Number: 12, MergeSHA: "merge-12",
					OpenedAt: opened, BoundAt: opened.Add(24 * time.Hour), Role: role, Looks: 2, LookOpen: true,
					LookWakeAt: &opened, LastWakeKind: wakeMerge, LastWakeDetail: "merge-12", LastWakeAt: &opened,
					LookID: lookID, LookIDLook: 2, LookIDOpenedAt: opened,
				})
				start.CheckLook, start.CheckOpenedAt, start.LookID = 2, opened, lookID
			}
			seedReleaseStopped(t, pool, issue, role, 0)
			seedRecord(t, pool, func(tx pgx.Tx) error {
				row, err := record.NewOutboxRow(issue, start, time.Now())
				if err != nil {
					return err
				}
				return record.NewStore().Enqueue(ctx, tx, row)
			})
			if tc.unreadable {
				makeQueuedReleaseStartUnreadable(t, pool, issue, role, "")
			}
			readStart := func() (id int64, payload string) {
				t.Helper()
				if err := pool.QueryRow(ctx, `select id, payload::text from outbox
					where issue = $1 and kind = 'supervise' and payload->>'op' = 'start' and payload->>'role' = $2`, issue, string(role)).
					Scan(&id, &payload); err != nil {
					t.Fatalf("read the queued start: %v", err)
				}
				return id, payload
			}
			id, payload := readStart()
			if _, err := intake.ApplyFact(ctx, testpg.ForProject(pool), "daemon", "boot:LEGION:1", intake.DaemonBooted{Boot: 1}, engine, admissionStub{}); err != nil {
				t.Fatalf("apply the boot: %v", err)
			}
			if n := len(roleStartsOf(t, pool, issue, role)); n != 1 {
				t.Errorf("the boot left %d tester start rows, want 1: the queued start covers the claim", n)
			}
			if nextID, nextPayload := readStart(); nextID != id || nextPayload != payload {
				t.Errorf("boot replaced or changed queued start %d: got %d with %s; want %s", id, nextID, nextPayload, payload)
			}
		})
	}
}

// A root's architect the project release stopped at admitted comes back as it does in every other
// phase: one start with no task, no entry and no phase, though phase.RoleFor
// answers the architect for admitted and its phases row names an entry
// above the one its claim was given. startStoppedClaim reads no architect as a phase owner, so the
// boot sends it no entry's work and names no phase the outbox's phase fence could end the start
// on; the work of its entry is admission's sweep's to send, as for an architect the resume by rule
// leaves alone (TestTheBootsResumeReadsRoleForAndStartsNoArchitectAtAdmittedOrAccepting).
func TestTheBootStartsAnArchitectTheProjectReleaseStoppedAtAdmittedWithNoTask(t *testing.T) {
	t.Parallel()
	pool := migratedPool(t)
	root := "LEGION-208"
	seedIssue(t, pool, record.Issue{Key: root, Repo: "acme/widgets", DefaultBranch: "main", GitHubRepo: "acme/widgets", Tree: root,
		Project: "LEGION", Title: "root", Phase: phase.Admitted, Generation: 1, Status: "in_progress", Rank: "U"})
	seedTreeLifecycle(t, pool, root)
	architect := seedReleaseStopped(t, pool, root, claim.RoleArchitect, seededEntry-1)
	seedPhase(t, pool, record.PhaseRow{Issue: root, Role: claim.RoleArchitect, Claim: architect, Entry: seededEntry,
		EntryTask: "Write the root's spec.", EntryRaisedAt: seededRaisedAt})

	if _, err := intake.ApplyFact(t.Context(), testpg.ForProject(pool), "daemon", "boot:LEGION:1", intake.DaemonBooted{Boot: 1},
		testEngine(config.DesignGateRootIssues, nil), admissionStub{}); err != nil {
		t.Fatalf("apply the boot: %v", err)
	}

	starts := roleStartsOf(t, pool, root, claim.RoleArchitect)
	if len(starts) != 1 {
		t.Fatalf("the boot left the architect stopped at admitted the starts %+v, want exactly one", starts)
	}
	if start := starts[0]; start.Task != "" || start.Entry != 0 || start.Phase != "" || start.RuleResume || start.NeedsSlot {
		t.Fatalf("the boot's start of the architect stopped at admitted = %+v, want no task, entry, phase, RuleResume or slot",
			start)
	}
}

// A root's architect the project release stopped after the root's next change is started at the
// tree's run, the generation a start of the tree's architect serves (record.Issue.GenerationOf),
// and not at the root's own generation, which the next change raised: the outbox's generation
// fence holds the architect's start to the tree's run, and the claim's run (record.RunKey), which
// reads whether a queued start already covers the claim (StartFor), reads its starts there. The
// root here stands at generation 2 on its tree's run 1.
func TestTheBootStartsARootArchitectTheProjectReleaseStoppedAtTheTreesRun(t *testing.T) {
	t.Parallel()
	pool := migratedPool(t)
	root := "LEGION-208"
	seedIssue(t, pool, record.Issue{Key: root, Repo: "acme/widgets", DefaultBranch: "main", GitHubRepo: "acme/widgets", Tree: root,
		Project: "LEGION", Title: "root", Phase: phase.Implementing, Generation: 2, TreeGeneration: 1, Status: "in_progress", Rank: "U",
		HandedOver: true})
	seedSlot(t, pool, record.Slot{Issue: root, Index: 0})
	seedReleaseStopped(t, pool, root, claim.RoleArchitect, 0)
	stored := storedIssue(t, pool, root)
	if stored.GenerationOf("start", claim.RoleArchitect) != 1 || stored.Generation != 2 {
		t.Fatalf("the root as stored = generation %d, tree's run %d; want 2 and 1: the case's premise", stored.Generation, stored.TreeGeneration)
	}

	if _, err := intake.ApplyFact(t.Context(), testpg.ForProject(pool), "daemon", "boot:LEGION:1", intake.DaemonBooted{Boot: 1},
		testEngine(config.DesignGateRootIssues, nil), admissionStub{}); err != nil {
		t.Fatalf("apply the boot: %v", err)
	}

	starts := roleStartsOf(t, pool, root, claim.RoleArchitect)
	if len(starts) != 1 {
		t.Fatalf("the boot left the root's architect the starts %+v, want exactly one", starts)
	}
	if start := starts[0]; start.Generation != 1 || start.Task != "" || start.Phase != "" || start.RuleResume || start.NeedsSlot {
		t.Fatalf("the boot's start of the root's architect = %+v, want the tree's run 1 with no task, phase, RuleResume or slot",
			start)
	}
}

// deliverRetroAfterClose stands for the outbox having run the start of key's retro after its
// close, which the close queued: the start's row is gone, as the outbox deletes a row it ran.
func deliverRetroAfterClose(t *testing.T, pool *pgxpool.Pool, key string) {
	t.Helper()
	tag, err := pool.Exec(t.Context(), `delete from outbox where kind = 'supervise' and issue = $1
		and payload->>'op' = 'start' and payload ? 'retroRun'`, key)
	if err != nil || tag.RowsAffected() != 1 {
		t.Fatalf("deliver the start of %s's retro after its close: %d rows, %v; want its one queued start", key, tag.RowsAffected(), err)
	}
}

// The project release stops the agent of a retro after a close as it stops every live claim,
// though the issue that retro serves has left the workflow. The next boot
// starts that agent again all the same, since the retro is what the closed issue still runs
// (OutOfWorkflowStartOf): one start naming the retro's run and no phase, with no task, no entry
// and no look, so the claim starts and sends the retro's task it kept. A start of that retro
// the release held in the outbox is the claim's
// one start. The boot starts no other claim of the closed issue: not the agent once the retro has
// ended, not a claim of another role, and not the implementer of an issue whose close owed no
// retro.
func TestTheBootStartsTheAgentOfARetroAfterACloseTheProjectReleaseStopped(t *testing.T) {
	t.Parallel()
	for _, tc := range []struct {
		name string
		// started runs the child into implementing before its close, so the close opens its
		// retro; a child closed before its first phase owes none.
		started bool
		// delivered stands for the outbox having run the retro's start before the release, and
		// ended for the retro's report before the boot.
		delivered, ended bool
		unreadable       bool
		stopped          claim.Role
		starts           bool
	}{
		{name: "the agent of the open retro", started: true, delivered: true, stopped: claim.RoleImplementer, starts: true},
		{name: "a start of the retro the release held", started: true, stopped: claim.RoleImplementer},
		{name: "an unreadable start of the retro the release held", started: true, stopped: claim.RoleImplementer, unreadable: true},
		{name: "the retro ended", started: true, delivered: true, ended: true, stopped: claim.RoleImplementer},
		{name: "a claim of another role than the retro's agent", started: true, delivered: true, stopped: claim.RoleTester},
		{name: "no retro of the issue", stopped: claim.RoleImplementer},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			r := newRetroRig(t)
			r.root(t, phase.Implementing)
			r.member(t, "LEGION-209", "LEGION-208", phase.Admitted, 43)
			if tc.started {
				r.runTo(t, "LEGION-209", phase.Implementing)
			}
			r.person(t, "LEGION-209", "done")
			if tc.delivered {
				deliverRetroAfterClose(t, r.pool, "LEGION-209")
			}
			if tc.ended {
				if result := r.report(t, "LEGION-209", 3); result.Refusal != nil {
					t.Fatalf("the report of the retro was refused: %+v", result.Refusal)
				}
			}
			seedReleaseStoppedRunClaim(t, r.pool, "LEGION-209", tc.stopped, 3, "ses-"+string(tc.stopped))
			if tc.unreadable {
				makeQueuedReleaseStartUnreadable(t, r.pool, "LEGION-209", tc.stopped, "3")
			}

			mark := r.mark(t)
			r.apply("boot:LEGION:1", intake.DaemonBooted{Boot: 1})
			starts := startsSince(t, r.pool, "LEGION-209", mark)
			if !tc.starts {
				if len(starts) != 0 {
					t.Fatalf("the boot's starts of the closed issue's %s = %+v, want none", tc.stopped, starts)
				}
				if tc.started && !tc.delivered {
					if held := retroStartsOf(supervisesSince(t, r.pool, "LEGION-209", 0)); len(held) != 1 || held[0].Task == "" || held[0].RuleResume {
						t.Fatalf("the retro's starts after the boot = %+v, want the close's own start, with its task, and no other", held)
					}
				}
				return
			}
			if len(starts) != 1 {
				t.Fatalf("the boot's starts of the retro's agent = %+v, want exactly one", starts)
			}
			if start := starts[0]; start.Role != claim.RoleImplementer || start.RetroRun != 3 || start.RuleResume || start.Task != "" ||
				start.Phase != "" || start.Entry != 0 || start.CheckLook != 0 || start.RetroWake || start.WakeKind != "" || start.NeedsSlot ||
				start.Generation != 3 || start.Tree != "LEGION-208" {
				t.Fatalf("the boot's start of the retro's agent = %+v, want the implementer's of run 3 at generation 3 of LEGION-208, with no task, phase, entry, look, wake, slot or RuleResume",
					start)
			}
		})
	}
}

// One claim can be both the role of the open look of a closed issue's production check and the
// agent of the issue's open retro after its close (a check whose role is the implementer, which
// only a check opened before its role was recorded holds, since `production_check` takes only
// `off` or `tester`), and the project release stops it once. The next boot gives it both starts
// (OutOfWorkflowStartOf): the look's start the release held in the outbox, whose look id the look
// holds (record.LookHolds), stays the look's one start, and the boot writes the retro's start
// beside it, naming the retro's run and no phase, with no task. With the look's start alone,
// the claim would stay stopped if the look ends before that start runs, since the
// outbox then finishes it unrun (its checkLookHolds) and nothing else starts the retro's agent. A
// second boot writes no further start.
func TestTheBootStartsTheRetroBesideTheHeldLookOfAClaimTheProjectReleaseStoppedThatServesBoth(t *testing.T) {
	t.Parallel()
	r := newRetroRig(t)
	r.root(t, phase.Implementing)
	r.member(t, "LEGION-209", "LEGION-208", phase.Admitted, 43)
	r.runTo(t, "LEGION-209", phase.Implementing)
	r.person(t, "LEGION-209", "done")
	deliverRetroAfterClose(t, r.pool, "LEGION-209")

	lookOpened := retroOpened.Add(-time.Hour)
	const lookID = "LOOKIDOFLEGION209LOOKTWO00"
	putProductionCheck(t, r.pool, record.ProductionCheck{
		Issue: "LEGION-209", Project: "LEGION", Tree: "LEGION-208", Repo: "sjawhar/legion", Number: 43, MergeSHA: "merge-43",
		OpenedAt: lookOpened, BoundAt: lookOpened.Add(24 * time.Hour), Role: claim.RoleImplementer, Looks: 2, LookOpen: true,
		LookWakeAt: &lookOpened, LastWakeKind: wakeMerge, LastWakeDetail: "merge-43", LastWakeAt: &lookOpened,
		LookID: lookID, LookIDLook: 2, LookIDOpenedAt: lookOpened,
	})
	held := record.SuperviseRequest{Op: "start", Tree: "LEGION-208", Role: claim.RoleImplementer, Generation: 3, CheckLook: 2,
		CheckOpenedAt: lookOpened, LookID: lookID, Task: "Production check of LEGION-209."}
	seedRecord(t, r.pool, func(tx pgx.Tx) error {
		row, err := record.NewOutboxRow("LEGION-209", held, time.Now())
		if err != nil {
			return err
		}
		return record.NewStore().Enqueue(t.Context(), tx, row)
	})
	if look := (supervise.CheckLook{Look: held.CheckLook, OpenedAt: held.CheckOpenedAt}); !record.LookHolds(issueRecord(t, r.pool, "LEGION-209"),
		productionCheck(t, r.pool, "LEGION-209"), look, held.LookID) {
		t.Fatalf("the held start of the look %+v does not hold against the closed issue's check, want one the outbox's fence lets run", held)
	}
	seedReleaseStoppedRunClaim(t, r.pool, "LEGION-209", claim.RoleImplementer, 3, "ses-implementer")

	mark := r.mark(t)
	r.apply("boot:LEGION:1", intake.DaemonBooted{Boot: 1})
	starts := startsSince(t, r.pool, "LEGION-209", mark)
	if len(starts) != 1 {
		t.Fatalf("the boot's starts of the claim of both the look and the retro = %+v, want exactly one, the retro's", starts)
	}
	if start := starts[0]; start.Role != claim.RoleImplementer || start.RetroRun != 3 || start.RuleResume || start.Task != "" ||
		start.Phase != "" || start.Entry != 0 || start.CheckLook != 0 || start.LookID != "" || start.RetroWake || start.WakeKind != "" ||
		start.NeedsSlot || start.Generation != 3 || start.Tree != "LEGION-208" {
		t.Fatalf("the boot's start of the claim of both the look and the retro = %+v, want the implementer's of run 3 at generation 3 of LEGION-208, with no task, phase, entry, look, wake, slot or RuleResume",
			start)
	}
	if looks := checkStartsOf(supervisesSince(t, r.pool, "LEGION-209", 0)); len(looks) != 1 || looks[0].Task != held.Task || looks[0].RuleResume {
		t.Fatalf("the look's starts after the boot = %+v, want the one the release held and no second", looks)
	}

	r.apply("boot:LEGION:2", intake.DaemonBooted{Boot: 2})
	if again := startsSince(t, r.pool, "LEGION-209", mark); len(again) != 1 {
		t.Fatalf("the starts of the claim after a second boot = %+v, want the first boot's one start and no other", again)
	}
}

// The project release stops the architect of a closed tree's root while a retro after a close in
// that tree is open, a finding of which woke it (retroWake). The next boot starts it again while
// its tree still takes a retro's wake (OutOfWorkflowStartOf, RetroWakeOf): one start of the
// architect of the wake's kind, marked RetroWake, with no task, since the
// architect kept the task of the wake it was serving. It starts none once the tree's last retro
// ended over an hour ago, nor in a tree that ran no retro after a close.
func TestTheBootStartsTheRootArchitectOfAClosedTreeTheProjectReleaseStoppedWhileItTakesARetrosWake(t *testing.T) {
	t.Parallel()
	for _, tc := range []struct {
		name string
		// started runs the child into implementing before its close, so the close opens its
		// retro, and the root's close opens the root's own, whose run started with the child's.
		started bool
		// ended, when not zero, reports both retros and moves the clock that far past them.
		ended              time.Duration
		queued, unreadable bool
		starts             bool
	}{
		{name: "a retro after a close of the tree is open", started: true, starts: true},
		{name: "the release held a readable start of the architect's wake", started: true, queued: true},
		{name: "the release held an unreadable start of the architect's wake", started: true, queued: true, unreadable: true},
		{name: "the tree's last retro ended over an hour ago", started: true, ended: time.Hour + time.Minute},
		{name: "no retro after a close in the tree"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			r := newRetroRig(t)
			r.root(t, phase.Implementing)
			r.member(t, "LEGION-209", "LEGION-208", phase.Admitted, 43)
			if tc.started {
				r.runTo(t, "LEGION-209", phase.Implementing)
			}
			r.person(t, "LEGION-209", "done")
			r.person(t, "LEGION-208", "done")
			lingering(t, r.pool, "LEGION-208")
			if tc.ended != 0 {
				for _, retro := range []struct {
					key string
					run uint64
				}{{"LEGION-209", 3}, {"LEGION-208", 1}} {
					if result := r.report(t, retro.key, retro.run); result.Refusal != nil {
						t.Fatalf("the report of %s's retro was refused: %+v", retro.key, result.Refusal)
					}
				}
				r.at(tc.ended)
			}
			seedReleaseStoppedRunClaim(t, r.pool, "LEGION-208", claim.RoleArchitect, 1, "session-architect")
			if tc.queued {
				root := *issueRecord(t, r.pool, "LEGION-208")
				wake := wakeRow(root, claim.RoleArchitect, pods.WakeRoleMessage, string(treeRoleToken(t, root.Key, claim.RoleArchitect)), "")
				wake.RetroWake = true
				seedRecord(t, r.pool, func(tx pgx.Tx) error {
					row, err := record.NewOutboxRow(root.Key, wake, r.clock.now)
					if err != nil {
						return err
					}
					return record.NewStore().Enqueue(t.Context(), tx, row)
				})
				if tc.unreadable {
					makeQueuedReleaseStartUnreadable(t, r.pool, root.Key, claim.RoleArchitect, "")
				}
			}

			mark := r.mark(t)
			r.apply("boot:LEGION:1", intake.DaemonBooted{Boot: 1})
			starts := startsSince(t, r.pool, "LEGION-208", mark)
			if !tc.starts {
				if len(starts) != 0 {
					t.Fatalf("the boot's starts of the closed root = %+v, want none", starts)
				}
				return
			}
			token := treeRoleToken(t, "LEGION-208", claim.RoleArchitect)
			if len(starts) != 1 {
				t.Fatalf("the boot's starts of the closed root = %+v, want the one start of its architect for the retro's wake", starts)
			}
			if start := starts[0]; start.Role != claim.RoleArchitect || !start.RetroWake || start.WakeKind != pods.WakeRoleMessage ||
				start.WakeDetail != token || start.Task != "" || start.RuleResume || start.Phase != "" || start.RetroRun != 0 ||
				start.Entry != 0 || start.Generation != 1 || start.Tree != "LEGION-208" {
				t.Fatalf("the boot's start of the root architect = %+v, want its start at generation 1 marked RetroWake, of kind %s naming %s, with no task, phase, run, entry or RuleResume",
					start, pods.WakeRoleMessage, token)
			}
		})
	}
}

// A message to the role topic of a root architect the project release stopped, while a retro after
// a close is open in its tree, and the boot after it give that architect one start in all, which
// resumes it:
//
//   - in a tree that still runs, a retro after the close of a child open in it: the message wakes
//     nothing, since the root stands in the workflow and its architect is the boot's to start
//     (retroWake, startStoppedClaim), and the boot writes the start it gives every architect of a
//     running tree, with no task, entry, phase, run or wake. A retro's wake
//     queued at the message would be the start the boot counts as covering the claim (StartFor),
//     and the outbox would finish it without acting, since the tree runs (RetroWakeStands), so
//     the architect would stay stopped. Negative control: retroWake taking a claim the release
//     stopped without asking whether its root is out of the workflow queues that wake.
//   - in a closed tree: the message queues the retro's wake of the architect, carrying its task,
//     which the release holds until the boot, and the boot finds it queued and writes no start of
//     its own (startStoppedRetroWake). Negative control: that start written without the read of a
//     queued wake (retroWakeQueued) is a second start.
func TestAMessageToARootArchitectTheProjectReleaseStoppedAndTheBootStartItOnce(t *testing.T) {
	t.Parallel()
	for _, tc := range []struct {
		name string
		// closed moves the root to done once the child closed, which closes the tree; the tree
		// runs on where it is false.
		closed bool
	}{
		{name: "the tree runs, a retro after the close of a child open in it"},
		{name: "the tree closed, a retro after a close open in it", closed: true},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			r := newRetroRig(t)
			r.engine.cfg.Pods = wakePods(t, r.pool)
			r.root(t, phase.Implementing)
			r.member(t, "LEGION-209", "LEGION-208", phase.Admitted, 43)
			r.runTo(t, "LEGION-209", phase.Implementing)
			r.person(t, "LEGION-209", "done")
			if row, found := runRetroOf(t, r.pool, "LEGION-209", 3); !found || !row.open() {
				t.Fatalf("LEGION-209's run_retros row of run 3 after its close = %+v (found %t), want its retro after the close open", row, found)
			}
			if tc.closed {
				r.person(t, "LEGION-208", "done")
				lingering(t, r.pool, "LEGION-208")
			}
			seedReleaseStoppedRunClaim(t, r.pool, "LEGION-208", claim.RoleArchitect, 1, "session-architect")

			mark := r.mark(t)
			token := treeRoleToken(t, "LEGION-208", claim.RoleArchitect)
			r.apply("role-message", intake.ListenerWake{Kind: intake.ListenerWakeRole, Role: token, At: r.clock.now, Report: "report-1"})
			woken := startsSince(t, r.pool, "LEGION-208", mark)
			if !tc.closed && len(woken) != 0 {
				t.Fatalf("starts of the running root after the message to %s = %+v, want none: its architect is the boot's to start", token, woken)
			}
			if tc.closed && (len(woken) != 1 || !woken[0].RetroWake || woken[0].RuleResume || !strings.Contains(woken[0].Task, token)) {
				t.Fatalf("starts of the closed root after the message to %s = %+v, want the one retro's wake of its architect, its task naming the topic", token, woken)
			}

			r.apply("boot:LEGION:1", intake.DaemonBooted{Boot: 1})
			starts := startsSince(t, r.pool, "LEGION-208", mark)
			if len(starts) != 1 {
				t.Fatalf("starts of the root after the message and the boot = %+v, want the architect's one start", starts)
			}
			start := starts[0]
			if tc.closed {
				if start.Task != woken[0].Task || start.RuleResume {
					t.Fatalf("the root architect's one start after the boot = %+v, want the message's wake %+v and no start of the boot's", start, woken[0])
				}
				return
			}
			if start.Role != claim.RoleArchitect || start.Task != "" || start.Entry != 0 || start.Phase != "" || start.RetroRun != 0 || start.RetroWake ||
				start.WakeKind != "" || start.RuleResume || start.NeedsSlot || start.Generation != 1 || start.Tree != "LEGION-208" {
				t.Fatalf("the boot's start of the running root's architect = %+v, want its start at generation 1 with no task, entry, phase, run, wake, RuleResume or slot",
					start)
			}
		})
	}
}

// A phase owner the project release stopped is started by the next boot from the run of its entry
// where its task stands (entryRunOn, record.EntryRunAt), the run the resume by rule reads, and not
// from its entry now (record.RoleEntryRun), the run of the highest entry that a reader with no walk
// reads. The implementer keeps two runs, its step's and its retro's, and the two rules give one run
// only while the role works where the task stands and its runs stand on two entries. Here the
// issue stands in its retro and the implementer's two runs stand level on one entry, which the
// entry now tells apart by their place, the step's run first. The claim was given the entry before,
// so the boot sends it the retro run's work at that run's entry, where the step's run would hand it
// the implementation again. The run walks the line whose retro comes before the merge (its row of
// run_retros holds retro_beside_merge false, as migration 20261201090000 left every run it found),
// the one line on which the implementer owns a phase after its step: on the line a run of this
// release walks, the retro runs beside the merge and the merger owns the phase.
func TestTheBootStartsAClaimTheProjectReleaseStoppedFromTheRowWhereItsTaskStands(t *testing.T) {
	t.Parallel()
	pool := migratedPool(t)
	engine := textEngine()
	root := stepRoot(t, pool, phase.Admitted)
	seedStepsPlan(t, pool, root.Key, root.Generation, "implementer", "reviewer")
	move(t, pool, engine, root.Key, TriggerGateOpened, record.TaskPlace{}, record.PhaseRow{})
	walksTodaysLine(t, pool, root.Key, root.Generation)
	completes(t, pool, engine, claim.RoleImplementer, "implement", 1)
	completes(t, pool, engine, claim.RoleReviewer, "review", 1)
	move(t, pool, engine, root.Key, TriggerReviewApproved, record.TaskPlace{}, record.PhaseRow{})
	assertWalksAt(t, pool, engine, root.Key, phase.Retro, record.TaskPlace{Kind: record.PlaceRetro})

	runs := roleEntryRuns(t, pool, root.Key, claim.RoleImplementer)
	step, stepOK := runs[rowStep{"a", 1}]
	retro, retroOK := runs[rowStep{"a", 0}]
	if len(runs) != 2 || !stepOK || !retroOK || step.Entry.Task == "" || retro.Entry.Task == "" || step.Entry.Task == retro.Entry.Task ||
		retro.Entry.Entry <= step.Entry.Entry {
		t.Fatalf("the implementer's entry runs in the retro = %+v, want its step's and its retro's, each with its own work, the retro's on the higher entry", runs)
	}
	if _, err := pool.Exec(t.Context(), `update step_starts set entry = $3 where issue = $1 and generation = $2 and task = 'a' and kind = 'step'
		and place = 1 and entry = $4`, root.Key, int64(root.Generation), retro.Entry.Entry, step.Entry.Entry); err != nil {
		t.Fatalf("level the implementer's step run with its retro run: %v", err)
	}
	if now := entryOf(t, pool, root.Key, claim.RoleImplementer); runStep(now) != (rowStep{"a", 1}) || now.Entry.Entry != retro.Entry.Entry {
		t.Fatalf("the implementer's entry now = %+v, want its step's run, level with its retro run on entry %d", now, retro.Entry.Entry)
	}
	// The outbox ran the starts the moves queued, and the release stopped the implementer before
	// the retro's task reached it.
	if _, err := pool.Exec(t.Context(), `delete from outbox where kind = 'supervise' and issue = $1 and payload->>'op' = 'start'`, root.Key); err != nil {
		t.Fatalf("delete the starts the moves queued: %v", err)
	}
	seedReleaseStopped(t, pool, root.Key, claim.RoleImplementer, step.Entry.Entry)

	if _, err := intake.ApplyFact(t.Context(), testpg.ForProject(pool), "daemon", "boot:LEGION:1", intake.DaemonBooted{Boot: 1}, engine, admissionStub{}); err != nil {
		t.Fatalf("apply the boot: %v", err)
	}
	starts := roleStartsOf(t, pool, root.Key, claim.RoleImplementer)
	if len(starts) != 1 {
		t.Fatalf("the boot left the implementer the starts %+v, want exactly one", starts)
	}
	if start := starts[0]; start.Task != retro.Entry.Task || start.Entry != retro.Entry.Entry || start.Phase != phase.Retro || start.RuleResume {
		t.Fatalf("the boot's start of the implementer behind its retro's entry = %+v, want the retro run's work %q at entry %d, in retro, without RuleResume",
			start, retro.Entry.Task, retro.Entry.Entry)
	}
}

// A claim of a role the deployment defines, which the project release stopped while its step ran,
// is started by the next boot as the owner of its issue's phase. Every such role runs as the phase
// step, which no role of Legion's works (phase.RoleFor), so the boot takes the phase's owner from
// queuedPhaseOwners (OpenStepsOf and StepWorker, by token): the claim level with the entry its
// step's run names starts with the phase's resume task, and the claim behind that entry is sent
// the entry's work, as a phase owner of Legion's own role is.
func TestTheBootStartsADeploymentRolesClaimTheProjectReleaseStopped(t *testing.T) {
	t.Parallel()
	const work = "Check the widget against its spec."
	for _, tc := range []struct {
		name  string
		given int64
		level bool
	}{
		{name: "a claim level with its step's entry", given: seededEntry, level: true},
		{name: "a claim behind its step's entry", given: seededEntry - 1},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			pool := migratedPool(t)
			const key = "LEGION-208"
			standAtStep(t, pool, record.Issue{Key: key, Repo: "sjawhar/legion", DefaultBranch: "main", GitHubRepo: "sjawhar/legion",
				Tree: key, Project: "LEGION", Title: "root", Generation: 1, Status: "in_progress", Rank: "U"}, false)
			seedTreeLifecycle(t, pool, key)
			token := seedReleaseStopped(t, pool, key, deploymentChecker, tc.given)
			seedPhase(t, pool, record.PhaseRow{Issue: key, Role: deploymentChecker, Claim: token, StepTask: "a", StepPlace: 2})
			seedEntry(t, pool, key, deploymentChecker, record.RunEntry{Entry: seededEntry, Task: work}, seededRaisedAt)
			engine := withDeployment(testEngine(config.DesignGateRootIssues, nil))

			if _, err := intake.ApplyFact(t.Context(), testpg.ForProject(pool), "daemon", "boot:LEGION:1", intake.DaemonBooted{Boot: 1}, engine, admissionStub{}); err != nil {
				t.Fatalf("apply the boot: %v", err)
			}
			starts := roleStartsOf(t, pool, key, deploymentChecker)
			if len(starts) != 1 {
				t.Fatalf("the boot left the checker the starts %+v, want exactly one", starts)
			}
			start := starts[0]
			if start.Phase != phase.Step || start.RuleResume {
				t.Fatalf("the boot's start of the checker = %+v, want a start of its phase, step, without RuleResume", start)
			}
			if tc.level {
				if resume := phaseResumeTask(t, pool, engine, key); start.Task != resume || !start.ResumeTask || start.Entry != seededEntry || !start.ResendEntry || start.NeedsSlot {
					t.Fatalf("the boot's start of the checker level with its entry = %+v, want the phase's resume task %q, marked ResumeTask, a level resume of entry %d and no slot",
						start, resume, seededEntry)
				}
				return
			}
			if start.Task != work || start.Entry != seededEntry || start.ResumeTask {
				t.Fatalf("the boot's start of the checker behind its entry = %+v, want entry %d's work %q at that entry", start, seededEntry, work)
			}
		})
	}
}

// A keyed agent the project release stopped is decided by whether its claim token works an open
// step of its issue (OpenStepsOf, StepWorker: the claim of the step's open run), as the boot's
// resume by rule decides it: a keyed agent working a step of another role starts behind that
// step's entry with that step's work, and a claim that works no open step — even one whose stored
// role matches the open step's role — starts as a member with no phase and no task.
func TestTheBootStartsAKeyedAgentTheProjectReleaseStoppedBehindTheStepItWorks(t *testing.T) {
	t.Parallel()
	const (
		key  = "LEGION-208"
		work = "Test the widget against its spec."
	)
	seedKeyedPlan := func(t *testing.T, pool *pgxpool.Pool, worker claim.Token, agent claim.Agent) {
		t.Helper()
		seedIssue(t, pool, record.Issue{Key: key, Repo: "sjawhar/legion", DefaultBranch: "main", GitHubRepo: "sjawhar/legion",
			Tree: key, Project: "LEGION", Title: "root", Phase: phase.Testing, Generation: 1, Status: "in_progress", Rank: "U"})
		seedTreeLifecycle(t, pool, key)
		v := record.PlanVersion{Issue: key, Generation: 1, Version: 1, ArtifactID: "plan-artifact", Source: record.PlanSourceOwner,
			GivenBy: claim.Token(treeRoleToken(t, key, claim.RoleArchitect)), GivenAt: stepClock}
		task := record.PlanTask{Issue: key, Generation: 1, Task: "a", PlanVersion: 1, BlockText: "Build and test the widget.",
			State: record.TaskRunning, Place: record.TaskPlace{Kind: record.PlaceStep, Position: 2}}
		steps := []record.PlanStep{
			{Issue: key, Generation: 1, Task: "a", Position: 1, Role: string(claim.RoleImplementer), Type: "implementation", Agent: agent},
			{Issue: key, Generation: 1, Task: "a", Position: 2, Role: string(claim.RoleTester), Type: "testing", Agent: agent},
		}
		seedRecord(t, pool, func(tx pgx.Tx) error {
			return record.NewStore().PutPlan(t.Context(), tx, v, []record.PlanTask{task}, steps)
		})
		seedPhase(t, pool, record.PhaseRow{Issue: key, Role: claim.RoleTester, Claim: worker, StepTask: "a", StepPlace: 2})
		// The keyed agent works the tester's step on its open run, which carries the step's entry.
		seedRunAt(t, pool, key, 1, record.StepPlace{Task: "a", Kind: record.PlaceStep, Place: 2}, worker,
			record.RunEntry{Entry: seededEntry, Task: work}, seededRaisedAt, true)
		standAsRows(t, pool, key)
	}
	seedStopped := func(t *testing.T, pool *pgxpool.Pool, token claim.Token, role claim.Role, given int64) {
		t.Helper()
		if _, err := pool.Exec(t.Context(), `insert into claims (token, project, tree, issue, role, generation, session, session_file,
			state, launch_failures, prompt_failures, prompt_retires, uncertain_streak, release_stopped, given_entry, role_entries)
			values ($1, 'legion', $2, $2, $3, 1, $4, '/sessions/ses.jsonl', 'queued', 0, 0, 0, 0, true, $5,
			jsonb_build_object('tester', jsonb_build_object('given', $5::bigint, 'served', 0)))`,
			string(token), key, string(role), "ses-"+string(token), given); err != nil {
			t.Fatalf("seed stopped claim %s: %v", token, err)
		}
	}

	t.Run("a keyed agent working a step of another role starts behind that step's entry", func(t *testing.T) {
		t.Parallel()
		pool := migratedPool(t)
		worker, err := claim.AgentToken("legion", key, claim.Agent("worker-a"))
		if err != nil {
			t.Fatal(err)
		}
		seedKeyedPlan(t, pool, worker, claim.Agent("worker-a"))
		// The claim's stored role is its earlier step's (implementer), while its token works the
		// open tester step.
		seedStopped(t, pool, worker, claim.RoleImplementer, seededEntry-1)
		engine := testEngine(config.DesignGateRootIssues, nil)

		if _, err := intake.ApplyFact(t.Context(), testpg.ForProject(pool), "daemon", "boot:LEGION:1", intake.DaemonBooted{Boot: 1}, engine, admissionStub{}); err != nil {
			t.Fatalf("apply the boot: %v", err)
		}
		starts := roleStartsOf(t, pool, key, claim.RoleTester)
		if len(starts) != 1 {
			t.Fatalf("the boot left the tester step the starts %+v (implementer starts: %+v), want one start on the step it works",
				starts, roleStartsOf(t, pool, key, claim.RoleImplementer))
		}
		if start := starts[0]; start.Claim != worker || start.Phase != phase.Testing || start.Entry != seededEntry || start.Task != work || start.RuleResume || start.ResumeTask {
			t.Fatalf("the boot's start = %+v, want claim %s on entry %d's work %q in testing, without RuleResume or ResumeTask", start, worker, seededEntry, work)
		}
		if implStarts := roleStartsOf(t, pool, key, claim.RoleImplementer); len(implStarts) != 0 {
			t.Fatalf("the boot also wrote member starts %+v for the earlier role, want none", implStarts)
		}
	})

	t.Run("a keyed agent working a step of another role starts level with that step's entry", func(t *testing.T) {
		t.Parallel()
		pool := migratedPool(t)
		worker, err := claim.AgentToken("legion", key, claim.Agent("worker-a"))
		if err != nil {
			t.Fatal(err)
		}
		seedKeyedPlan(t, pool, worker, claim.Agent("worker-a"))
		seedStopped(t, pool, worker, claim.RoleImplementer, seededEntry)
		engine := testEngine(config.DesignGateRootIssues, nil)

		if _, err := intake.ApplyFact(t.Context(), testpg.ForProject(pool), "daemon", "boot:LEGION:1", intake.DaemonBooted{Boot: 1}, engine, admissionStub{}); err != nil {
			t.Fatalf("apply the boot: %v", err)
		}
		starts := roleStartsOf(t, pool, key, claim.RoleTester)
		if len(starts) != 1 {
			t.Fatalf("the boot left the tester step the starts %+v, want one resume start on the step it works", starts)
		}
		if start := starts[0]; start.Claim != worker || start.Phase != phase.Testing || start.Entry != seededEntry || !start.ResendEntry || start.RuleResume || !start.ResumeTask || start.NeedsSlot {
			t.Fatalf("the boot's start = %+v, want claim %s in testing with ResumeTask, a level resume of entry %d and no RuleResume or slot", start, worker, seededEntry)
		}
	})

	// The keyed agent's run of the tester's step is read apart from its run of its stored role,
	// and narrowed to the rows that stand for its claim (ofClaim) as that run is: a queued start
	// of the tester's own token, which names no claim, stands for that token alone. Its control:
	// that run read whole, which counts the own token's start as the keyed agent's and leaves the
	// keyed agent no start.
	t.Run("a keyed agent working a step of another role starts beside a queued start of that role's own token", func(t *testing.T) {
		t.Parallel()
		pool := migratedPool(t)
		worker, err := claim.AgentToken("legion", key, claim.Agent("worker-a"))
		if err != nil {
			t.Fatal(err)
		}
		seedKeyedPlan(t, pool, worker, claim.Agent("worker-a"))
		seedStopped(t, pool, worker, claim.RoleImplementer, seededEntry)
		seedRecord(t, pool, func(tx pgx.Tx) error {
			row, err := record.NewOutboxRow(key, record.SuperviseRequest{Op: "start", Tree: key, Role: claim.RoleTester,
				Generation: 1, Phase: phase.Testing, Task: work, Entry: seededEntry}, stepClock)
			if err != nil {
				return err
			}
			return record.NewStore().Enqueue(t.Context(), tx, row)
		})
		engine := testEngine(config.DesignGateRootIssues, nil)

		if _, err := intake.ApplyFact(t.Context(), testpg.ForProject(pool), "daemon", "boot:LEGION:1", intake.DaemonBooted{Boot: 1}, engine, admissionStub{}); err != nil {
			t.Fatalf("apply the boot: %v", err)
		}
		var own, ofWorker []record.SuperviseRequest
		for _, start := range roleStartsOf(t, pool, key, claim.RoleTester) {
			switch start.Claim {
			case "":
				own = append(own, start)
			case worker:
				ofWorker = append(ofWorker, start)
			default:
				t.Fatalf("the boot left a tester start naming %s, want only the tester's own and %s", start.Claim, worker)
			}
		}
		if len(own) != 1 {
			t.Errorf("the tester's own token has the starts %+v, want only the one queued before the boot", own)
		}
		if len(ofWorker) != 1 {
			t.Fatalf("the keyed agent %s has the tester starts %+v, want one: the start of the tester's own token does not cover it", worker, ofWorker)
		}
		if start := ofWorker[0]; start.Phase != phase.Testing || start.Entry != seededEntry || !start.ResendEntry || start.RuleResume || !start.ResumeTask || start.NeedsSlot {
			t.Fatalf("the boot's start of %s = %+v, want one in testing with ResumeTask, a level resume of entry %d and no RuleResume or slot", worker, start, seededEntry)
		}
	})

	t.Run("a claim that works no open step starts as a member", func(t *testing.T) {
		t.Parallel()
		pool := migratedPool(t)
		worker, err := claim.AgentToken("legion", key, claim.Agent("worker-a"))
		if err != nil {
			t.Fatal(err)
		}
		other, err := claim.AgentToken("legion", key, claim.Agent("tester-2"))
		if err != nil {
			t.Fatal(err)
		}
		seedKeyedPlan(t, pool, worker, claim.Agent("worker-a"))
		// tester-2's stored role matches the open step's role (tester), yet worker-a works that
		// step, so tester-2 works no open step and starts as a member.
		seedStopped(t, pool, other, claim.RoleTester, seededEntry-1)
		engine := testEngine(config.DesignGateRootIssues, nil)

		if _, err := intake.ApplyFact(t.Context(), testpg.ForProject(pool), "daemon", "boot:LEGION:1", intake.DaemonBooted{Boot: 1}, engine, admissionStub{}); err != nil {
			t.Fatalf("apply the boot: %v", err)
		}
		starts := roleStartsOf(t, pool, key, claim.RoleTester)
		if len(starts) != 1 {
			t.Fatalf("the boot left tester-2 the starts %+v, want one member start", starts)
		}
		if start := starts[0]; start.Claim != other || start.Phase != "" || start.Task != "" || start.Entry != 0 || start.RuleResume || start.NeedsSlot {
			t.Fatalf("the boot's start of a claim working no open step = %+v, want claim %s as a member start with no phase, task, entry, RuleResume or slot", start, other)
		}
	})
}

// A start queued for a role's own token covers that claim alone, not a keyed agent the project
// release stopped on the same role (`…-tester-2`), since the outbox acts on the claim a row stands
// for (record.SuperviseRequest.ClaimOf) and a row that names no claim stands for the role's own
// token. Here both claims of the tester stand stopped beside one queued member start of the
// tester's own token: the boot writes the keyed agent its member start, naming it, and the
// tester's own claim, which that queued start covers, none. Negative controls: the boot's cover
// checks read without ofClaim leave the keyed agent no start, and RoleRuns giving one identity's
// rows to its last key alone leaves the tester's own claim none of them, so it gets a second start.
func TestTheBootStartsAKeyedAgentTheProjectReleaseStoppedBesideAQueuedStartOfItsRolesOwnClaim(t *testing.T) {
	t.Parallel()
	pool := migratedPool(t)
	ctx := t.Context()
	root := "LEGION-208"
	seedIssue(t, pool, record.Issue{Key: root, Repo: "acme/widgets", DefaultBranch: "main", GitHubRepo: "acme/widgets", Tree: root,
		Project: "LEGION", Title: "root", Phase: phase.Implementing, Generation: 1, Status: "in_progress", Rank: "U", HandedOver: true})
	seedSlot(t, pool, record.Slot{Issue: root, Index: 0})
	seedReleaseStopped(t, pool, root, claim.RoleTester, 0)
	keyed, err := claim.AgentToken("legion", root, claim.Agent("tester-2"))
	if err != nil {
		t.Fatal(err)
	}
	seedReleaseStoppedToken(t, pool, root, root, keyed, claim.RoleTester, 0)
	seedRecord(t, pool, func(tx pgx.Tx) error {
		row, err := record.NewOutboxRow(root, record.ReleaseStoppedStart(root, claim.RoleTester, "", 1), time.Now())
		if err != nil {
			return err
		}
		return record.NewStore().Enqueue(ctx, tx, row)
	})

	if _, err := intake.ApplyFact(ctx, testpg.ForProject(pool), "daemon", "boot:LEGION:1", intake.DaemonBooted{Boot: 1},
		testEngine(config.DesignGateRootIssues, nil), admissionStub{}); err != nil {
		t.Fatalf("apply the boot: %v", err)
	}
	var own, ofKeyed []record.SuperviseRequest
	for _, start := range roleStartsOf(t, pool, root, claim.RoleTester) {
		switch start.Claim {
		case "":
			own = append(own, start)
		case keyed:
			ofKeyed = append(ofKeyed, start)
		default:
			t.Fatalf("the boot left a tester start naming %s, want only the tester's own and %s", start.Claim, keyed)
		}
	}
	if len(own) != 1 {
		t.Errorf("the tester's own claim has the starts %+v, want only the one queued before the boot, which covers it", own)
	}
	if len(ofKeyed) != 1 {
		t.Fatalf("the keyed agent %s has the starts %+v, want one: the start of the tester's own token does not cover it", keyed, ofKeyed)
	}
	if start := ofKeyed[0]; start.Phase != "" || start.Task != "" || start.Entry != 0 || start.RuleResume || start.NeedsSlot {
		t.Fatalf("the boot's start of %s = %+v, want a member start with no phase, task, entry, RuleResume or slot", keyed, start)
	}
}

// A claim the project release stopped on the step of a task the task's stop holds is left to the
// task's restart (LeftToTaskRestart): that step's role starts again only when its task does, so
// the boot writes no start of it, whatever stopped the task: its architect's stop_task, before the
// boot or while the release ran, or the boot itself, whose deployment no longer defines the step's
// role (stopLostRoles). LEGION-208 stands at step 2 of `implementer checker`, and the release
// stopped its checker and its implementer. After the boot the issue is held from step for the
// stopped task, whose stop stopped the checker (step_stop); the checker has no start, and the
// implementer, the role of no stopped step, gets the member start every other claim gets.
func TestTheBootLeavesAClaimTheProjectReleaseStoppedOnAStoppedTasksStepToTheTasksRestart(t *testing.T) {
	t.Parallel()
	for _, tc := range []struct {
		name   string
		engine func() *Engine
		// stop is whether the architect stops the task before the boot; the boot stops it otherwise.
		stop bool
	}{
		{name: "a task its architect stopped", engine: deploymentEngine, stop: true},
		{name: "a task the boot stops for a role the deployment lost", engine: lostChecker},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			pool := migratedPool(t)
			engine := tc.engine()
			root := checkerAtStep2(t, pool)
			seedReleaseStopped(t, pool, root.Key, deploymentChecker, seededEntry)
			seedReleaseStopped(t, pool, root.Key, claim.RoleImplementer, seededEntry)
			if tc.stop {
				mustTake(t, "the architect's stop of task a", applyFacts(t, pool, engine)("stop", ownersStop(t, root, "a")))
			}

			applyRefusingNothing(t, pool, engine, intake.DaemonBooted{Boot: 1})

			if issue := issueOf(t, pool, engine, root.Key); !record.HeldFor(issue, record.HoldTaskStopped) || issue.Hold.From != phase.Step {
				t.Fatalf("the premise: %s after the boot stands in %s with hold %+v, want it held from step for its stopped task", root.Key, issue.Phase, issue.Hold)
			}
			if stops := superviseRequests(t, pool, "step_stop"); stops[root.Key+"/"+string(deploymentChecker)] != 1 {
				t.Fatalf("the premise: step_stop rows %v, want one of the checker, the stopped step's role", stops)
			}
			if starts := roleStartsOf(t, pool, root.Key, deploymentChecker); len(starts) != 0 {
				t.Fatalf("the boot started the checker %+v, want no start: the restart of its stopped task starts it", starts)
			}
			starts := roleStartsOf(t, pool, root.Key, claim.RoleImplementer)
			if len(starts) != 1 || starts[0].Phase != "" || starts[0].Task != "" || starts[0].RuleResume {
				t.Fatalf("the boot's starts of the implementer = %+v, want one member start with no phase, task or RuleResume", starts)
			}
		})
	}
}
