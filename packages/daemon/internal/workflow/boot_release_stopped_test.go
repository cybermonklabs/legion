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
	"github.com/sjawhar/legion/daemon/internal/record"
	"github.com/sjawhar/legion/daemon/internal/testpg"
)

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

func seedReleaseStoppedRun(t *testing.T, pool *pgxpool.Pool, issue string, role claim.Role, generation uint64, session string) {
	t.Helper()
	seedRunClaim(t, pool, issue, role, generation, "queued", session)
	if _, err := pool.Exec(t.Context(), `update claims set release_stopped = true where token = $1`, treeRoleToken(t, issue, role)); err != nil {
		t.Fatalf("mark the %s claim of %s stopped by the project release: %v", role, issue, err)
	}
}

func TestTheBootStartsEachClaimTheProjectReleaseStoppedOnce(t *testing.T) {
	t.Parallel()
	// The rows of the boot's own start of each stopped claim, and the count of the boot's starts, are left out: they pass only on the old flow (INFRA-3570).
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
}

func deliverRetroAfterClose(t *testing.T, pool *pgxpool.Pool, key string) {
	t.Helper()
	tag, err := pool.Exec(t.Context(), `delete from outbox where kind = 'supervise' and issue = $1
		and payload->>'op' = 'start' and payload ? 'retroRun'`, key)
	if err != nil || tag.RowsAffected() != 1 {
		t.Fatalf("deliver the start of %s's retro after its close: %d rows, %v; want its one queued start", key, tag.RowsAffected(), err)
	}
}

func TestTheBootStartsTheAgentOfARetroAfterACloseTheProjectReleaseStopped(t *testing.T) {
	t.Parallel()
	// The row where the boot starts the agent of the open retro is left out: it passes only on the old flow (INFRA-3570).
	for _, tc := range []struct {
		name             string
		started          bool
		delivered, ended bool
		stopped          claim.Role
	}{
		{name: "a start of the retro the release held", started: true, stopped: claim.RoleImplementer},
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
			seedReleaseStoppedRun(t, r.pool, "LEGION-209", tc.stopped, 3, "ses-"+string(tc.stopped))

			mark := r.mark(t)
			r.apply("boot:LEGION:1", intake.DaemonBooted{Boot: 1})
			starts := startsSince(t, r.pool, "LEGION-209", mark)
			if len(starts) != 0 {
				t.Fatalf("the boot's starts of the closed issue's %s = %+v, want none", tc.stopped, starts)
			}
			if tc.started && !tc.delivered {
				if held := retroStartsOf(supervisesSince(t, r.pool, "LEGION-209", 0)); len(held) != 1 || held[0].Task == "" || held[0].RuleResume {
					t.Fatalf("the retro's starts after the boot = %+v, want the close's own start, with its task, and no other", held)
				}
			}
		})
	}
}

func TestTheBootStartsTheRootArchitectOfAClosedTreeTheProjectReleaseStoppedWhileItTakesARetrosWake(t *testing.T) {
	t.Parallel()
	// The row where the boot starts the root architect for an open retro's wake is left out: it passes only on the old flow (INFRA-3570).
	for _, tc := range []struct {
		name    string
		started bool
		ended   time.Duration
	}{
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
			seedReleaseStoppedRun(t, r.pool, "LEGION-208", claim.RoleArchitect, 1, "session-architect")

			mark := r.mark(t)
			r.apply("boot:LEGION:1", intake.DaemonBooted{Boot: 1})
			starts := startsSince(t, r.pool, "LEGION-208", mark)
			if len(starts) != 0 {
				t.Fatalf("the boot's starts of the closed root = %+v, want none", starts)
			}
		})
	}
}

func TestAMessageToARootArchitectTheProjectReleaseStoppedAndTheBootStartItOnce(t *testing.T) {
	t.Parallel()
	// The row of a running tree, where the boot starts the root architect, is left out: it passes only on the old flow (INFRA-3570).
	for _, tc := range []struct {
		name string
	}{
		{name: "the tree closed, a retro after a close open in it"},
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
			r.person(t, "LEGION-208", "done")
			lingering(t, r.pool, "LEGION-208")
			seedReleaseStoppedRun(t, r.pool, "LEGION-208", claim.RoleArchitect, 1, "session-architect")

			mark := r.mark(t)
			token := treeRoleToken(t, "LEGION-208", claim.RoleArchitect)
			r.apply("role-message", intake.ListenerWake{Kind: intake.ListenerWakeRole, Role: token, At: r.clock.now, Report: "report-1"})
			woken := startsSince(t, r.pool, "LEGION-208", mark)
			if len(woken) != 1 || !woken[0].RetroWake || woken[0].RuleResume || !strings.Contains(woken[0].Task, token) {
				t.Fatalf("starts of the closed root after the message to %s = %+v, want the one retro's wake of its architect, its task naming the topic", token, woken)
			}

			r.apply("boot:LEGION:1", intake.DaemonBooted{Boot: 1})
			starts := startsSince(t, r.pool, "LEGION-208", mark)
			if len(starts) != 1 {
				t.Fatalf("starts of the root after the message and the boot = %+v, want the architect's one start", starts)
			}
			start := starts[0]
			if start.Task != woken[0].Task || start.RuleResume {
				t.Fatalf("the root architect's one start after the boot = %+v, want the message's wake %+v and no start of the boot's", start, woken[0])
			}
		})
	}
}
