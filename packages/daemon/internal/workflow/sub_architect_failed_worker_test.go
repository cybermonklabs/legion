package workflow

import (
	"cmp"
	"context"
	"encoding/json"
	"reflect"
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
	"github.com/sjawhar/legion/daemon/internal/supervise"
	"github.com/sjawhar/legion/daemon/internal/testpg"
)

type failedOwnerWorker struct {
	role       claim.Role
	state      supervise.ClaimState
	launchOf   int64 // the generation of the claim the launch was made in; the claim is in generation 2
	ended      bool  // the launch ended
	processEnd bool  // the process of the claim's generation ended
	noSession  bool
	settled    bool // its report was accepted, and the process stays
	delivery   workerDelivery
	team       string // the issue it stands on, where that is not the child
	taskOf     string // the issue of its task, where its team took it from another one
}

type workerDelivery string

const (
	itsTask       workerDelivery = "the task"
	itsRelaunch   workerDelivery = "the notice of its relaunch"
	readByCommand workerDelivery = ""
)

func liveWorker(role claim.Role, state supervise.ClaimState) failedOwnerWorker {
	return failedOwnerWorker{role: role, state: state, launchOf: 2, delivery: itsTask}
}

func TestAFailedSubArchitectTellsTheWorkersOfItsOpenTasksWhoAnswers(t *testing.T) {
	t.Parallel()
	const root, child, other = "LEGION-208", "LEGION-209", "LEGION-300"
	const told = "LEGION-209's own architect failed. Until it runs again, send what you would ask it to notifications.role."
	for _, tc := range []struct {
		name    string
		at      phase.Phase
		workers []failedOwnerWorker
		told    []claim.Role
	}{
		{name: "one worker in its turn", workers: []failedOwnerWorker{liveWorker(claim.RoleTester, supervise.StateWorking)}, told: []claim.Role{claim.RoleTester}},
		{name: "two workers, each once", workers: []failedOwnerWorker{liveWorker(claim.RoleImplementer, supervise.StateIdle), liveWorker(claim.RoleTester, supervise.StateReady)},
			told: []claim.Role{claim.RoleImplementer, claim.RoleTester}},
		{name: "one live worker beside a failed one", workers: []failedOwnerWorker{liveWorker(claim.RoleImplementer, supervise.StateFailed), liveWorker(claim.RoleTester, supervise.StateWorking)},
			told: []claim.Role{claim.RoleTester}},
		{name: "no worker"},
		{name: "a worker whose launch ended", workers: []failedOwnerWorker{{role: claim.RoleTester, state: supervise.StateIdle, launchOf: 2, ended: true}}},
		{name: "a failed worker", workers: []failedOwnerWorker{liveWorker(claim.RoleTester, supervise.StateFailed)}},
		{name: "a worker that waits for its start", workers: []failedOwnerWorker{liveWorker(claim.RoleTester, supervise.StateQueued)}},
		{name: "a worker of an older process", workers: []failedOwnerWorker{{role: claim.RoleTester, state: supervise.StateWorking, launchOf: 1}}},
		{name: "a worker whose process ended", workers: []failedOwnerWorker{{role: claim.RoleTester, state: supervise.StateWorking, launchOf: 2, processEnd: true}}},
		{name: "a worker with no session", workers: []failedOwnerWorker{{role: claim.RoleTester, state: supervise.StateWorking, launchOf: 2, noSession: true}}},
		{name: "a worker that read its task by command", workers: []failedOwnerWorker{{role: claim.RoleTester, state: supervise.StateWorking, launchOf: 2, delivery: readByCommand}},
			told: []claim.Role{claim.RoleTester}},
		{name: "a worker that was started again and reads that notice first", workers: []failedOwnerWorker{{role: claim.RoleTester, state: supervise.StateWorking, launchOf: 2, delivery: itsRelaunch}},
			told: []claim.Role{claim.RoleTester}},
		{name: "a worker whose report was accepted, in a process that stays", workers: []failedOwnerWorker{{role: claim.RoleTester, state: supervise.StateIdle, launchOf: 2, settled: true}}},
		{name: "a worker whose report was accepted before its turn ended", workers: []failedOwnerWorker{{role: claim.RoleTester, state: supervise.StateWorking, launchOf: 2, settled: true, delivery: itsTask}}},
		{name: "a worker that waits for an answer beside one whose report was accepted", workers: []failedOwnerWorker{
			{role: claim.RoleImplementer, state: supervise.StateIdle, launchOf: 2, settled: true}, liveWorker(claim.RoleTester, supervise.StateIdle)},
			told: []claim.Role{claim.RoleTester}},
		{name: "a worker with a task that its team took from another issue", workers: []failedOwnerWorker{
			{role: claim.RoleTester, state: supervise.StateWorking, launchOf: 2, delivery: itsTask, taskOf: other}}, told: []claim.Role{claim.RoleTester}},
		{name: "a worker of another team with a task of the child, which asks its own architect", workers: []failedOwnerWorker{
			{role: claim.RoleTester, state: supervise.StateWorking, launchOf: 2, delivery: itsTask, team: other}}},
		{name: "a live worker at the acceptance, which only the architect is told", at: phase.Accepting,
			workers: []failedOwnerWorker{liveWorker(claim.RoleTester, supervise.StateWorking)}},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			pool := migratedPool(t)
			at, status := tc.at, "needs_review"
			if at == "" {
				at, status = phase.Testing, "testing"
			}
			seedRootWithChild(t, pool, root, child, at, status)
			seedAt(t, pool, record.Issue{Key: other, Repo: "acme/widgets", DefaultBranch: "main", GitHubRepo: "acme/widgets", Tree: other,
				Project: "LEGION", Title: "another tree", Phase: phase.Testing, Generation: 1, Status: "testing", Rank: "X"}, phase.Testing)
			for _, worker := range tc.workers {
				seedFailedOwnerWorker(t, pool, root, child, worker)
			}

			seedTreeArchitect(t, pool, root, child, supervise.StateFailed)
			failed := intake.ClaimFailed{Issue: child, Role: claim.RoleArchitect, Launch: 1, Reason: "its relaunches ran out", Cause: supervise.CauseDied}
			if _, err := intake.ApplyFact(context.Background(), testpg.ForProject(pool), "supervise", "sub-architect-failed", failed,
				testEngine(config.DesignGateRootIssues, nil), admissionStub{}); err != nil {
				t.Fatalf("ApplyFact the child architect's failed claim: %v", err)
			}

			want := map[string]string{}
			for _, role := range tc.told {
				want[string(taskWorkerToken(t, child, role))] = told + string(taskWorkerToken(t, root, claim.RoleArchitect)) + "."
			}
			if got := roleMessagesOn(t, pool, child); !reflect.DeepEqual(got, want) {
				t.Errorf("the messages to roles = %q, want %q", got, want)
			}
			if starts := architectStartsOf(t, pool, child); len(starts) != 1 || starts[0].RetryFailedLaunch == nil || *starts[0].RetryFailedLaunch != 1 {
				t.Errorf("the child's architect starts = %+v, want one retry of launch 1", starts)
			}
			if got := roleMessagesOn(t, pool, other); len(got) != 0 {
				t.Errorf("the messages to the roles of another team = %q, want none", got)
			}
			notices := noticesOfKind(t, pool, child, "worker-died")
			switch {
			case len(tc.told) > 0 && len(notices) != 0:
				t.Errorf("the architect above was told %+v too, want nothing: the workers were told who answers", notices)
			case len(tc.told) == 0 && (len(notices) != 1 || notices[0].Role != claim.RoleArchitect || !strings.HasPrefix(notices[0].Reason, child+"'s own architect failed")):
				t.Errorf("the architect above was told %+v, want one worker-died of the child's architect: no live worker would hear of it", notices)
			}
		})
	}
}

func seedRootWithChild(t *testing.T, pool *pgxpool.Pool, root, child string, at phase.Phase, status string) {
	t.Helper()
	seedAt(t, pool, record.Issue{Key: root, Repo: "acme/widgets", DefaultBranch: "main", GitHubRepo: "acme/widgets", Tree: root,
		Project: "LEGION", Title: "root", Phase: phase.Implementing, Generation: 1, Status: "in_progress", Rank: "U"}, phase.Implementing)
	seedAt(t, pool, record.Issue{Key: child, Repo: "acme/widgets", DefaultBranch: "main", GitHubRepo: "acme/widgets", Tree: root, Parent: &root,
		Project: "LEGION", Title: "child", Phase: at, Generation: 1, Status: status, Rank: "V"}, at)
}

func taskWorkerToken(t *testing.T, issue string, role claim.Role) claim.Token {
	t.Helper()
	project, err := claim.ProjectToken("LEGION")
	if err != nil {
		t.Fatalf("project token: %v", err)
	}
	token, err := claim.NewToken(project, issue, role)
	if err != nil {
		t.Fatalf("%s token of %s: %v", role, issue, err)
	}
	return token
}

func seedFailedOwnerWorker(t *testing.T, pool *pgxpool.Pool, tree, issue string, worker failedOwnerWorker) {
	t.Helper()
	taskOf := cmp.Or(worker.taskOf, issue)
	if worker.team != "" {
		tree, issue = worker.team, worker.team
	}
	token := string(taskWorkerToken(t, issue, worker.role))
	session, processEnd := "session-"+string(worker.role), int64(0)
	if worker.noSession {
		session = ""
	}
	if worker.processEnd {
		processEnd = 2
	}
	var ended *time.Time
	if worker.ended {
		ended = new(time.Date(2026, 9, 23, 0, 0, 0, 0, time.UTC))
	}
	seedRecord(t, pool, func(tx pgx.Tx) error {
		if _, err := tx.Exec(t.Context(), `insert into claims (token, project, tree, issue, role, generation, session, session_file,
			state, launch_failures, prompt_failures, prompt_retires, uncertain_streak, process_ended_generation)
			values ($1, 'legion', $2, $3, $4, 2, $5, '', $6, 0, 0, 0, 0, $7)`,
			token, tree, issue, string(worker.role), session, string(worker.state), processEnd); err != nil {
			return err
		}
		if _, err := tx.Exec(t.Context(), `insert into task_issue_custody (issue) values ($1) on conflict (issue) do nothing`, taskOf); err != nil {
			return err
		}
		task, attempt := "task-of-the-"+string(worker.role), ""
		if err := tx.QueryRow(t.Context(), `insert into task_agent_launches (issue, task_key, attempt, launch, claim_token, team_run, session, process_generation, ended_at, settled)
			select issue, $2, gen_random_uuid(), 1, $3, team_run, $4, $5, $6, $7 from task_issue_custody where issue = $1 returning attempt::text`,
			taskOf, task, token, session, worker.launchOf, ended, worker.settled).Scan(&attempt); err != nil {
			return err
		}
		switch worker.delivery {
		case readByCommand:
			return nil
		case itsRelaunch:
			_, err := tx.Exec(t.Context(), `insert into pending_task_deliveries (claim_token, delivery_id, task, queued_at)
				values ($1, $2, 'You were started again.', now())`, token, "relaunch:"+token)
			return err
		}
		stored, err := json.Marshal(claim.TaskLaunch{Issue: taskOf, Task: task, Attempt: attempt, Launch: 1})
		if err != nil {
			return err
		}
		_, err = tx.Exec(t.Context(), `insert into pending_task_deliveries (claim_token, delivery_id, task, queued_at, confirmed_at, task_launch)
			values ($1, $2, 'Do the task.', now(), now(), $3::jsonb)`, token, "delivery-of-"+token, stored)
		return err
	})
}

// TestAFailedArchitectTellsTheWorkersItAnsweredForBelowItsOwnIssue runs three levels: the root, a child and a grandchild.
// The architect of the child answers for the grandchild's workers while the grandchild's own does not run.
func TestAFailedArchitectTellsTheWorkersItAnsweredForBelowItsOwnIssue(t *testing.T) {
	t.Parallel()
	const root, child, grandchild = "LEGION-208", "LEGION-209", "LEGION-210"
	architect := func(issue string) string { return string(taskWorkerToken(t, issue, claim.RoleArchitect)) }
	tester := func(issue string) string { return string(taskWorkerToken(t, issue, claim.RoleTester)) }
	message := func(failed, owner string) string {
		return failed + "'s own architect failed. Until it runs again, send what you would ask it to notifications.role." + architect(owner) + "."
	}
	for _, tc := range []struct {
		name    string
		own     supervise.ClaimState
		workers []string
		fails   []string
		told    map[string][]string
		above   map[string]int // the notices to the architect above, by the issue whose architect failed
	}{
		{name: "the grandchild's architect fails, then the child's, before the first message goes out", own: supervise.StateFailed, workers: []string{grandchild},
			fails: []string{grandchild, child}, told: map[string][]string{tester(grandchild): {message(grandchild, child), message(child, root)}}},
		{name: "the grandchild never had an architect of its own", workers: []string{grandchild},
			fails: []string{child}, told: map[string][]string{tester(grandchild): {message(child, root)}}},
		{name: "a worker on each of the two issues", workers: []string{child, grandchild},
			fails: []string{child}, told: map[string][]string{tester(child): {message(child, root)}, tester(grandchild): {message(child, root)}}},
		{name: "the grandchild's own architect runs", own: supervise.StateIdle, workers: []string{grandchild},
			fails: []string{child}, above: map[string]int{child: 1}},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			pool := migratedPool(t)
			parents := map[string]*string{child: new(root), grandchild: new(child)}
			ranks := map[string]string{root: "U", child: "V", grandchild: "W"}
			for _, key := range []string{root, child, grandchild} {
				seedAt(t, pool, record.Issue{Key: key, Repo: "acme/widgets", DefaultBranch: "main", GitHubRepo: "acme/widgets", Tree: root, Parent: parents[key],
					Project: "LEGION", Title: key, Phase: phase.Testing, Generation: 1, Status: "testing", Rank: ranks[key]}, phase.Testing)
			}
			own := map[string]supervise.ClaimState{root: supervise.StateIdle, child: supervise.StateIdle, grandchild: tc.own}
			for _, key := range []string{root, child, grandchild} {
				if own[key] != "" {
					seedTreeArchitect(t, pool, root, key, own[key])
				}
			}
			for _, key := range tc.workers {
				seedFailedOwnerWorker(t, pool, root, key, liveWorker(claim.RoleTester, supervise.StateIdle))
			}
			for _, key := range tc.fails {
				if _, err := pool.Exec(t.Context(), `update claims set state = 'failed' where token = $1`, architect(key)); err != nil {
					t.Fatalf("fail the architect of %s: %v", key, err)
				}
				failed := intake.ClaimFailed{Issue: key, Role: claim.RoleArchitect, Launch: 1, Reason: "its relaunches ran out", Cause: supervise.CauseDied}
				if _, err := intake.ApplyFact(t.Context(), testpg.ForProject(pool), "supervise", "architect-failed-"+key, failed,
					testEngine(config.DesignGateRootIssues, nil), admissionStub{}); err != nil {
					t.Fatalf("ApplyFact the failed architect of %s: %v", key, err)
				}
			}
			got := map[string][]string{}
			for _, key := range []string{child, grandchild} {
				for _, payload := range outboxStrings(t, pool, `select payload::text from outbox where kind = 'role_message' and issue = $1 order by id`, key) {
					var sent record.RoleMessage
					if err := json.Unmarshal([]byte(payload), &sent); err != nil {
						t.Fatalf("decode the role message %s: %v", payload, err)
					}
					if sent.Role != tester(key) {
						t.Errorf("a message to %s is queued on %s: the outbox keeps the order of a role's messages by the issue", sent.Role, key)
					}
					got[sent.Role] = append(got[sent.Role], sent.Body)
				}
			}
			want := tc.told
			if want == nil {
				want = map[string][]string{}
			}
			if !reflect.DeepEqual(got, want) {
				t.Errorf("the messages to roles, oldest first = %q, want %q", got, want)
			}
			for _, key := range tc.fails {
				if starts := architectStartsOf(t, pool, key); len(starts) != 1 || starts[0].RetryFailedLaunch == nil || *starts[0].RetryFailedLaunch != 1 {
					t.Errorf("the architect starts of %s = %+v, want one retry of launch 1", key, starts)
				}
				if notices := noticesOfKind(t, pool, key, "worker-died"); len(notices) != tc.above[key] {
					t.Errorf("the architect above %s was told %+v, want %d", key, notices, tc.above[key])
				}
			}
		})
	}
}

func seedTreeArchitect(t *testing.T, pool *pgxpool.Pool, tree, issue string, state supervise.ClaimState) {
	t.Helper()
	if _, err := pool.Exec(t.Context(), `insert into claims (token, project, tree, issue, role, generation, session, session_file,
		state, launch_failures, prompt_failures, prompt_retires, uncertain_streak, process_ended_generation)
		values ($1, 'legion', $2, $3, 'architect', 1, $4, '', $5, 0, 0, 0, 0, 0)`,
		string(taskWorkerToken(t, issue, claim.RoleArchitect)), tree, issue, "session-of-the-architect-of-"+issue, string(state)); err != nil {
		t.Fatalf("seed the architect of %s: %v", issue, err)
	}
}

func roleMessagesOn(t *testing.T, pool *pgxpool.Pool, issue string) map[string]string {
	t.Helper()
	got := map[string]string{}
	for _, payload := range outboxStrings(t, pool, `select payload::text from outbox where kind = 'role_message' and issue = $1 order by id`, issue) {
		var message record.RoleMessage
		if err := json.Unmarshal([]byte(payload), &message); err != nil {
			t.Fatalf("decode the role message %s: %v", payload, err)
		}
		if _, twice := got[message.Role]; twice {
			t.Fatalf("%s is told twice", message.Role)
		}
		got[message.Role] = message.Body
	}
	return got
}

func TestAStoppedChildArchitectTellsTheWorkersOfItsOpenTasksWhoAnswers(t *testing.T) {
	t.Parallel()
	const root, child = "LEGION-208", "LEGION-209"
	architect := taskWorkerToken(t, child, claim.RoleArchitect)
	worker := string(taskWorkerToken(t, child, claim.RoleTester))
	told := map[string]string{worker: child + "'s own architect was stopped. Until it runs again, send what you would ask it to notifications.role." +
		string(taskWorkerToken(t, root, claim.RoleArchitect)) + "."}
	live := []failedOwnerWorker{liveWorker(claim.RoleTester, supervise.StateWorking)}
	for _, tc := range []struct {
		name    string
		at      phase.Phase
		status  string
		state   supervise.ClaimState // the child's own architect when the fact is applied; queued, with its stop, where empty
		starts  bool                 // a start of the architect from before the stop is still queued
		fresh   bool                 // the architect was stopped before it had a session
		closing bool
		workers []failedOwnerWorker
		want    map[string]string
	}{
		{name: "a live worker", workers: live, want: told},
		{name: "a start of the architect from before the stop is still queued, which the stop refuses", starts: true, workers: live, want: told},
		{name: "the architect was stopped before it had a session", fresh: true, workers: live, want: told},
		{name: "no worker, and the architect above is told nothing either"},
		{name: "a worker whose report was accepted", workers: []failedOwnerWorker{{role: claim.RoleTester, state: supervise.StateIdle, launchOf: 2, settled: true}}},
		{name: "the architect runs again before the fact is applied", state: supervise.StateReady, workers: live},
		{name: "a tree whose cleanup runs, which stops its workers too", closing: true, workers: live},
		{name: "a child that left the workflow", at: phase.Done, status: "done", workers: live},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			pool := migratedPool(t)
			if tc.at == "" {
				tc.at, tc.status = phase.Testing, "testing"
			}
			stops := tc.state == ""
			if stops {
				tc.state = supervise.StateQueued
			}
			seedRootWithChild(t, pool, root, child, tc.at, tc.status)
			seedTreeArchitect(t, pool, root, root, supervise.StateIdle)
			seedTreeArchitect(t, pool, root, child, tc.state)
			if tc.starts {
				seedOutboxRow(t, pool, child, record.SuperviseRequest{Op: "start", Tree: root, Role: claim.RoleArchitect, Generation: 1, Task: "Continue the child."})
			}
			if stops {
				if _, err := pool.Exec(t.Context(), `update claims set stopped_start_row = (select coalesce(max(id), 0) + 1 from outbox),
					session = case when $2 then '' else session end where token = $1`, string(architect), tc.fresh); err != nil {
					t.Fatalf("stop the child's architect: %v", err)
				}
			}
			for _, worker := range tc.workers {
				seedFailedOwnerWorker(t, pool, root, child, worker)
			}
			if tc.closing {
				if _, err := pool.Exec(t.Context(), `insert into tree_lifecycles (project, tree, epoch, authority, cleanup_started)
					values ('legion', $1, 1, 'workflow', true)`, root); err != nil {
					t.Fatalf("begin the tree's cleanup: %v", err)
				}
			}
			stopped := intake.ChildArchitectStopped{Issue: child, Claim: architect, Generation: 1}
			if _, err := intake.ApplyFact(t.Context(), testpg.ForProject(pool), "supervise", "child-architect-stopped", stopped,
				testEngine(config.DesignGateRootIssues, nil), admissionStub{}); err != nil {
				t.Fatalf("ApplyFact the stop of the child's architect: %v", err)
			}
			want := tc.want
			if want == nil {
				want = map[string]string{}
			}
			if got := roleMessagesOn(t, pool, child); !reflect.DeepEqual(got, want) {
				t.Errorf("the messages to roles = %q, want %q", got, want)
			}
			if notices := noticeRows(t, pool); len(notices) != 0 {
				t.Errorf("notice rows = %+v, want none: a stop asks nothing of the architect above", notices)
			}
		})
	}
}
