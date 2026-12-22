package daemon

import (
	"context"
	"fmt"
	"net/http"
	"net/http/httptest"
	"slices"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/jackc/pgx/v5"

	"github.com/sjawhar/legion/daemon/internal/claim"
	"github.com/sjawhar/legion/daemon/internal/githubtest"
	"github.com/sjawhar/legion/daemon/internal/phase"
	"github.com/sjawhar/legion/daemon/internal/record"
	"github.com/sjawhar/legion/daemon/internal/store"
	"github.com/sjawhar/legion/daemon/internal/testwait"
	"github.com/sjawhar/legion/daemon/internal/workflow"
)

// seedTasks records CAPTURE-1 in implementing with a plan of the tasks ids, each of an
// implementer's step and a reviewer's, on its fixed branch. The task reviewing stands at its
// review; the others stand at implementation. Task z remains unstarted: for a plan of several
// tasks, it gives the plan one task that no other task needs.
func seedTasks(t *testing.T, pool *store.Pool, ids []string, reviewing string, prs ...record.PullRequest) {
	t.Helper()
	ctx := context.Background()
	records := record.NewStore()
	v := record.PlanVersion{Issue: "CAPTURE-1", Generation: 1, Version: 1, ArtifactID: "plan-artifact", Source: record.PlanSourceOwner, GivenAt: time.Now()}
	var rows []record.PlanTask
	var steps []record.PlanStep
	for i, id := range ids {
		suffix := strings.Repeat("-2", i)
		rows = append(rows, record.PlanTask{Issue: "CAPTURE-1", Generation: 1, Task: id, PlanVersion: 1, BlockText: "Task " + id + ".", State: record.TaskWaiting})
		steps = append(steps,
			record.PlanStep{Issue: "CAPTURE-1", Generation: 1, Task: id, Position: 1, Role: "implementer", Type: "implementation", Agent: claim.Agent("implementer" + suffix)},
			record.PlanStep{Issue: "CAPTURE-1", Generation: 1, Task: id, Position: 2, Role: "reviewer", Type: "review", Agent: claim.Agent("reviewer" + suffix)})
	}
	if len(ids) > 1 {
		rows = append(rows, record.PlanTask{Issue: "CAPTURE-1", Generation: 1, Task: "z", PlanVersion: 1, BlockText: "Task z.", State: record.TaskWaiting,
			Needs: slices.Clone(ids)})
		steps = append(steps, record.PlanStep{Issue: "CAPTURE-1", Generation: 1, Task: "z", Position: 1, Role: "reviewer", Type: "review", Agent: "reviewer-z"})
	}
	if err := store.Transact(ctx, pool, func(ctx context.Context, tx pgx.Tx) error {
		if err := records.PutPlan(ctx, tx, v, rows, steps); err != nil {
			return err
		}
		stored, err := records.Plan(ctx, tx, "CAPTURE-1", 1)
		if err != nil {
			return err
		}
		implementing := ""
		for _, id := range ids {
			at := 1
			if id == reviewing {
				at = 2
			} else {
				implementing = id
			}
			if _, err := records.AssignTaskBranch(ctx, tx, storedTaskID(t, tx, records, "CAPTURE-1", 1, id)); err != nil {
				return err
			}
			task, found := stored.TaskOf(id)
			if !found {
				t.Fatalf("read task %s of CAPTURE-1 at generation 1: the plan holds no such task", id)
			}
			if err := records.MoveTask(ctx, tx, task.ID, record.TaskPlace{Kind: record.PlaceStep, Position: at}, record.TaskRunning); err != nil {
				return err
			}
		}
		// The issue stands in implementing over the tasks just placed (seedIssueAt): a task at an
		// implementer's step runs the least finished work.
		if _, err := seedIssueAt(ctx, tx, records, record.Issue{Key: "CAPTURE-1", Repo: "acme/widgets", DefaultBranch: "main", GitHubRepo: "acme/widgets", Tree: "CAPTURE-1",
			Project: "CAPTURE", Title: "root", Phase: phase.Implementing, Generation: 1, Status: "in_progress", Rank: "U"}, phase.Implementing); err != nil {
			return err
		}
		for _, pr := range prs {
			if err := records.PutPullRequest(ctx, tx, pr); err != nil {
				return err
			}
		}
		var completed record.Run
		for _, id := range ids {
			position := 1
			if id == reviewing {
				position = 2
			}
			place := record.TaskPlace{Kind: record.PlaceStep, Position: position}
			run, found, err := records.LatestRun(ctx, tx, "CAPTURE-1", place.StepPlace(id))
			if err != nil {
				return err
			}
			if !found {
				step, _ := record.StepAt(stored.Steps[id], place)
				role := record.PlaceRole(record.PlaceStep, step)
				token, err := record.StepRunClaim("CAPTURE", "CAPTURE-1", role, step, true)
				if err != nil {
					return err
				}
				at := v.GivenAt
				task, _ := stored.TaskOf(id)
				run, err = records.StartRun(ctx, tx, task.ID, place, record.RunStart{Claim: token, StartedAt: at,
					Record: func(ref record.StepRef) record.StepRecord {
						return record.StepRecord{ID: workflow.StepID(ref.Issue(), ref.Generation(), ref.Place(), ref.Starts()),
							Task: id, Kind: place.Kind, Step: position, Role: string(role), Type: string(step.Type),
							Agent: string(token), Generation: 1, StartedAt: &at}
					}})
				if err != nil {
					return err
				}
			}
			if id == implementing {
				completed = run
			}
		}
		return records.PutPhase(ctx, tx, record.PhaseRow{Issue: "CAPTURE-1", Role: claim.RoleImplementer, Claim: completed.Claim,
			HandoffCommit: "handoff-" + implementing, Summary: "implemented", StepTask: implementing, StepPlace: 1,
			CompletedAt: time.Now().UTC()})
	}); err != nil {
		t.Fatalf("seed CAPTURE-1 and its tasks %v: %v", ids, err)
	}
}

// openOn is pull request number of CAPTURE-1, recorded open on branch at head.
func openOn(number int, branch, head string) record.PullRequest {
	return record.PullRequest{State: record.PullRequestOpen, Issue: "CAPTURE-1", Repo: "acme/widgets", Number: number, Branch: branch, HeadSHA: head, Failing: []string{}}
}

// The claims the implementer's steps of CAPTURE-1 run on (record.StepRunClaim of each step's
// agent): seedUnrecorded's built-in implementer and seedTasks' task a, whose agent is implementer,
// and seedTasks' task b, whose agent is implementer-2.
const (
	captureImplementer  claim.Token = "legion-capture-capture-1-implementer"
	captureImplementer2 claim.Token = "legion-capture-capture-1-implementer-2"
)

// missingRecoveryPrefix begins the words of each pull-request-missing recovery the daemon sends
// the worker whose step of the type implementation waits for its task's pull request.
const missingRecoveryPrefix = "pull-request-missing: "

// missingRecovery is a pull-request-missing recovery the outbox holds: a kept prompt
// (record.CapPrompt) to the claim of worker, on role's step, whose body begins
// missingRecoveryPrefix.
type missingRecovery struct {
	worker claim.Token
	role   claim.Role
	body   string
}

// missingRecoveries is each pull-request-missing recovery the outbox holds, oldest first.
func missingRecoveries(t *testing.T, pool *store.Pool) []missingRecovery {
	t.Helper()
	rows, err := pool.Query(context.Background(), `select payload->>'claim', payload->>'role', payload->>'body' from outbox
		where kind = $1 and starts_with(payload->>'body', $2) order by id`, string(record.OutboxKindCapPrompt), missingRecoveryPrefix)
	if err != nil {
		t.Fatalf("read the pull-request-missing recoveries: %v", err)
	}
	defer rows.Close()
	var sent []missingRecovery
	for rows.Next() {
		var token, role, body string
		if err := rows.Scan(&token, &role, &body); err != nil {
			t.Fatalf("read a pull-request-missing recovery: %v", err)
		}
		sent = append(sent, missingRecovery{worker: claim.Token(token), role: claim.Role(role), body: body})
	}
	if err := rows.Err(); err != nil {
		t.Fatalf("read the pull-request-missing recoveries: %v", err)
	}
	return sent
}

// wantMissingRecovery fails t unless the outbox holds one pull-request-missing recovery, to the
// claim worker on role's step, whose words name each of words, and no pull-request-missing notice
// to the issue's architect: the recovery goes to the worker alone.
func wantMissingRecovery(t *testing.T, pool *store.Pool, worker claim.Token, role claim.Role, words ...string) {
	t.Helper()
	sent, owner := missingRecoveries(t, pool), noticeReasons(t, pool, "pull-request-missing")
	if len(sent) != 1 || len(owner) != 0 {
		t.Fatalf("the read sent the pull-request-missing recoveries %+v and told the architect %q, want one to %s and none", sent, owner, worker)
	}
	if got := sent[0]; got.worker != worker || got.role != role {
		t.Fatalf("the recovery went to %s on the %s's step, want %s on the %s's", got.worker, got.role, worker, role)
	}
	for _, want := range words {
		if !strings.Contains(sent[0].body, want) {
			t.Fatalf("the recovery to %s says %q, want it to name %q", worker, sent[0].body, want)
		}
	}
}

// listingStandIn is GitHub's REST API answering every list of acme/widgets' open pull requests
// with none, and recording the head branch each list asked for; any other read fails.
func listingStandIn(t *testing.T) (*httptest.Server, func() []string) {
	t.Helper()
	github, listed := taskPullReadStandIn(t)
	return github.Server, listed
}

// Listing stays empty even when a pull request is available by number: a branch lookup must not
// stand in for refreshing an open pull request the daemon already knows about.
func taskPullReadStandIn(t *testing.T, prs ...record.PullRequest) (*issueReadStandIn, func() []string) {
	t.Helper()
	var mu sync.Mutex
	var listed []string
	github := &issueReadStandIn{read: make(map[string]int)}
	github.Server = githubtest.Serve(t, githubtest.Spec{Record: func(r *http.Request) {
		github.mu.Lock()
		github.read[r.URL.Path]++
		github.mu.Unlock()
	}, Handle: func(w http.ResponseWriter, r *http.Request) {
		if strings.EqualFold(r.URL.Path, "/repos/acme/widgets/pulls") && r.URL.Query().Get("state") == "open" {
			mu.Lock()
			listed = append(listed, r.URL.Query().Get("head"))
			mu.Unlock()
			_, _ = w.Write([]byte("[]"))
			return
		}
		for _, pr := range prs {
			path := fmt.Sprintf("/repos/%s/pulls/%d", pr.Repo, pr.Number)
			switch r.URL.Path {
			case path:
				_, _ = fmt.Fprintf(w, `{"number":%d,"state":"open","html_url":"https://github.com/%s/pull/%d","body":%q,`+
					`"base":{"ref":"main"},"head":{"ref":%q,"sha":%q},"updated_at":"2026-11-23T01:00:00Z","mergeable":true}`,
					pr.Number, pr.Repo, pr.Number, "Dispatch: "+pr.Issue, pr.Branch, pr.HeadSHA)
				return
			case path + "/reviews":
				_, _ = w.Write([]byte("[]"))
				return
			}
		}
		http.Error(w, "unexpected "+r.URL.Path, http.StatusNotFound)
	}})
	return github, func() []string {
		mu.Lock()
		defer mu.Unlock()
		return append([]string(nil), listed...)
	}
}

// A missing pull request is the completing task's own. CAPTURE-1's task a stands at its review
// with its pull request #86 open on legion/CAPTURE-1.a; its task b's implementer completed at
// handoff-b, and GitHub lists no open pull request on b's branch legion/CAPTURE-1.b. The read of
// b's pull request lists b's branch alone and sends b's implementer, on its claim
// legion-capture-capture-1-implementer-2, the pull-request-missing recovery naming
// legion/CAPTURE-1.b and handoff-b, and tells the architect nothing.
//
// The fault it catches is a's open pull request read as b's, so b stays in implementing and
// nobody is told: the read of a's branch, and the workflow's read of the row of a's branch,
// a's #86, which lets the implementation move; and the recovery sent to a's implementer.
func TestAMissingPullRequestIsOfTheCompletingTask(t *testing.T) {
	t.Parallel()
	pool := isolatedOutboxPool(t)
	seedTasks(t, pool, []string{"a", "b"}, "a", openOn(86, "legion/CAPTURE-1.a", "code"))
	server, listed := listingStandIn(t)
	w := readRuntime(pool, server.URL, quietLogger())

	_, err := w.readIssuePullRequest(context.Background(), "CAPTURE-1", "b")
	if got := listed(); err != nil || len(got) != 1 || got[0] != "acme:legion/CAPTURE-1.b" {
		t.Fatalf("the read listed the open pull requests on %v, %v; want b's branch alone, no error", got, err)
	}
	wantMissingRecovery(t, pool, captureImplementer2, claim.RoleImplementer, "legion/CAPTURE-1.b", "handoff-b")
}

// The read a completion queues judges the pull request of the task whose step completed
// (handoffCompleted's task), not the task the implementer's phases row runs. CAPTURE-1's task b
// stands at its review with its pull request #87 open on legion/CAPTURE-1.b, while task a stands
// at its implementer's step, which the implementer's row runs, with no pull request. When b's
// reviewer completes, the read reads #87 once, and reads no other pull request and lists no
// branch.
//
// The fault it catches is a reviewer's completion of one task whose read judges another task's
// pull request, so the review's own pull request is not read when its next step is decided (its
// control: the completion queued without its task).
func TestTheReadAfterACompletionJudgesTheCompletingTasksPullRequest(t *testing.T) {
	t.Parallel()
	pool := isolatedOutboxPool(t)
	pr := openOn(87, "legion/CAPTURE-1.b", "pushed")
	seedTasks(t, pool, []string{"a", "b"}, "b", pr)
	github, _ := taskPullReadStandIn(t, pr)
	w := readRuntime(pool, github.URL, quietLogger())
	w.handedOff = newWakeSetBy(compareTaskReads)
	ctx, cancel := context.WithCancel(context.Background())
	stopped := make(chan struct{})
	go func() {
		w.readHandedOff(ctx)
		close(stopped)
	}()

	w.handoffCompleted("CAPTURE-1", "b")
	testwait.Eventually(t, "the completion's read to ask GitHub for a pull request of CAPTURE-1", func() bool {
		return github.count("/repos/acme/widgets/pulls/87")+github.count("/repos/acme/widgets/pulls") > 0
	})
	cancel()
	testwait.Receive(t, "the handed-off reader to stop", stopped)
	counts := github.counts()
	if read, other, listed := counts["/repos/acme/widgets/pulls/87"], counts["/repos/acme/widgets/pulls/86"], counts["/repos/acme/widgets/pulls"]; read != 1 || other != 0 || listed != 0 {
		t.Fatalf("the read after b's reviewer completed read #87 %d times, #86 %d times and listed the open pull requests of a branch %d times, want #87 once and nothing else: GitHub was read %v",
			read, other, listed, counts)
	}
}

// The daemon's start reads the open pull request of each task of an issue (readIssuesAtStart), not
// one pull request of the issue: GitHub can lose the deliveries of either task's pull request while
// the daemon is down. CAPTURE-1's task a has its pull request #86 open on legion/CAPTURE-1.a, and its
// task b its #87 open on legion/CAPTURE-1.b; the start reads each of them once, and the record each
// read follows its head on is that pull request's own row (openRecord, by its repository and number).
//
// The fault it catches is a start read queued by the issue alone, which reads one pull request of
// the issue and leaves the other as its lost webhooks left it, and a head followed on the row of
// a's branch, whatever task's pull request the read reads.
func TestTheStartReadReadsTheOpenPullRequestOfEachTask(t *testing.T) {
	t.Parallel()
	pool := isolatedOutboxPool(t)
	prs := []record.PullRequest{openOn(86, "legion/CAPTURE-1.a", "pushed"), openOn(87, "legion/CAPTURE-1.b", "pushed")}
	seedTasks(t, pool, []string{"a", "b"}, "a", prs...)
	github, _ := taskPullReadStandIn(t, prs...)
	w := readRuntime(pool, github.URL, quietLogger())

	w.readIssuesAtStart(context.Background())
	counts := github.counts()
	if a, b := counts["/repos/acme/widgets/pulls/86"], counts["/repos/acme/widgets/pulls/87"]; a != 1 || b != 1 {
		t.Fatalf("the start read a's #86 %d times and b's #87 %d times, want each once: GitHub was read %v", a, b, counts)
	}
	for _, want := range []struct {
		task, branch string
		number       int
	}{{"a", "legion/CAPTURE-1.a", 86}, {"b", "legion/CAPTURE-1.b", 87}} {
		got, err := w.openRecord(context.Background(), record.PullRequest{Issue: "CAPTURE-1", Repo: "acme/widgets", Branch: want.branch, Number: want.number})
		if err != nil || got.Number != want.number || got.Task != want.task {
			t.Fatalf("the open record of task %s's #%d = #%d of task %q, %v; want its own row", want.task, want.number, got.Number, got.Task, err)
		}
	}
}

// The daemon's start looks up the branch of a task whose implementer handed off with no pull request
// recorded on it, though another task of the issue has its pull request open: what the start reads
// is chosen for each task (record.Store.HandedOffWithoutOpenOrMergedPullRequest), not for the
// issue. CAPTURE-1's task a has its pull request #86 open on legion/CAPTURE-1.a, and its task b's
// implementer completed at handoff-b with none recorded on legion/CAPTURE-1.b, where GitHub lists
// none either. The start reads #86 once, lists b's branch once, and sends b's implementer the
// pull-request-missing recovery, telling the architect nothing.
//
// The fault it catches is an issue left out of the start's look-up because one of its tasks has a
// pull request open, so another task's completion waits for one with nobody told.
func TestTheStartReadLooksUpTheBranchOfEachTaskWhoseImplementerHandedOff(t *testing.T) {
	t.Parallel()
	pool := isolatedOutboxPool(t)
	pr := openOn(86, "legion/CAPTURE-1.a", "pushed")
	seedTasks(t, pool, []string{"a", "b"}, "a", pr)
	github, listed := taskPullReadStandIn(t, pr)
	w := readRuntime(pool, github.URL, quietLogger())

	w.readIssuesAtStart(context.Background())
	got, a := listed(), github.count("/repos/acme/widgets/pulls/86")
	if a != 1 || len(got) != 1 || got[0] != "acme:legion/CAPTURE-1.b" {
		t.Fatalf("the start read a's #86 %d times and listed the open pull requests on %v, want #86 once and b's branch alone, once", a, got)
	}
	wantMissingRecovery(t, pool, captureImplementer2, claim.RoleImplementer, "legion/CAPTURE-1.b", "handoff-b")
}

// The read applies a missing pull request (intake.PullRequestMissing) only for a task whose step
// stands at implementing unheld: a held task waits on its owner, whose decision restarts its
// implementer, and no step works on the pull request the fact would ask its worker for. The
// read of the held task's pull request lists its branch, applies no fact and tells nobody: for
// task b of CAPTURE-1's two, held while a stands at its review with #86 open on legion/CAPTURE-1.a,
// and for the one task of a plan of one, held as the workflow holds it, with its issue held from
// implementing. Each implementer completed with no pull request open on its task's branch.
//
// The fault it catches is a held step read as implementing, so the read applies a fact for a task
// that waits on its owner.
func TestAHeldTaskIsNotToldItsPullRequestIsMissing(t *testing.T) {
	t.Parallel()
	for _, tc := range []struct {
		name, task, branch string
		ids                []string
		reviewing          string
		prs                []record.PullRequest
		issueHeld          bool
	}{
		{name: "task b of two", task: "b", branch: "legion/CAPTURE-1.b", ids: []string{"a", "b"}, reviewing: "a",
			prs: []record.PullRequest{openOn(86, "legion/CAPTURE-1.a", "code")}},
		{name: "the one task of a plan of one", task: "a", branch: "legion/CAPTURE-1.a", ids: []string{"a"}, issueHeld: true},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			pool := isolatedOutboxPool(t)
			seedTasks(t, pool, tc.ids, tc.reviewing, tc.prs...)
			records := record.NewStore()
			if err := store.Transact(context.Background(), pool, func(ctx context.Context, tx pgx.Tx) error {
				if err := records.HoldTask(ctx, tx, storedTaskID(t, tx, records, "CAPTURE-1", 1, tc.task), record.HoldEscalated); err != nil || !tc.issueHeld {
					return err
				}
				issue, err := records.Issue(ctx, tx, "CAPTURE-1")
				if err != nil {
					return err
				}
				issue.Hold = &record.Hold{From: phase.Implementing, Reason: record.HoldEscalated}
				_, err = seedIssueAt(ctx, tx, records, *issue, phase.Held)
				return err
			}); err != nil {
				t.Fatalf("hold task %s: %v", tc.task, err)
			}
			server, listed := listingStandIn(t)
			w := readRuntime(pool, server.URL, quietLogger())

			_, err := w.readIssuePullRequest(context.Background(), "CAPTURE-1", tc.task)
			if got := listed(); err != nil || len(got) != 1 || got[0] != "acme:"+tc.branch {
				t.Fatalf("the read listed the open pull requests on %v, %v; want the held task's branch %s alone, no error", got, err, tc.branch)
			}
			if applied, sent, reasons := headReads(t, pool, "pull-request-missing"), missingRecoveries(t, pool), noticeReasons(t, pool, "pull-request-missing"); applied != 0 || len(sent) != 0 || len(reasons) != 0 {
				t.Fatalf("the read applied %d missing pull requests, sent the recoveries %+v and told the architect %q, want none: task %s is held",
					applied, sent, reasons, tc.task)
			}
		})
	}
}

// The read of an issue's pull request judges, of a plan of any count of tasks, the task a
// completion names, else the task of the implementer's run (implementerTask) where the plan holds
// that task, else, for an implementer that ran no step, or ran one of a task a later version took
// off the plan, the one task that merges (record.StoredPlan.MergingTasks); and the issue's own
// work, the zero task, where the issue has no plan rows. A named task the plan does not hold judges
// none, and so does an implementer that ran no task of a plan in which no task merges.
//
// The fault it catches is a plan of one task judged by its count of tasks rather than by the task
// named, and an implementer that ran no step, or ran a task the plan no longer holds, judging none,
// so the read of such an issue - an issue of one task among them - reads no pull request (its
// control: the read with no fallback to the task that merges).
func TestTheReadJudgesTheNamedTaskElseTheImplementersElseTheOneThatMerges(t *testing.T) {
	t.Parallel()
	one := &record.StoredPlan{Tasks: []record.PlanTask{{Task: "a"}}}
	chain := &record.StoredPlan{Tasks: []record.PlanTask{{Task: "a"}, {Task: "b", Needs: []string{"a"}}}}
	apart := &record.StoredPlan{Tasks: []record.PlanTask{{Task: "a"}, {Task: "b"}}}
	for _, tc := range []struct {
		name                     string
		stored                   *record.StoredPlan
		implementer, named, want string
		judged                   bool
	}{
		{"no plan rows: the issue's own work", nil, "", "", "", true},
		{"one task, named", one, "a", "a", "a", true},
		{"one task, an implementer that ran no step", one, "", "", "a", true},
		{"one task, an implementer of a task the plan no longer holds", one, "z", "", "a", true},
		{"one task, a task the plan does not hold named", one, "a", "z", "", false},
		{"two tasks, named", chain, "a", "b", "b", true},
		{"two tasks, the implementer's task", chain, "a", "", "a", true},
		{"two tasks, an implementer that ran no step: the task that merges", chain, "", "", "b", true},
		{"two tasks, an implementer of a task the plan no longer holds: the task that merges", chain, "z", "", "b", true},
		{"two tasks that no task needs, an implementer that ran no step: none merges", apart, "", "", "", false},
	} {
		t.Run(tc.name, func(t *testing.T) {
			task, judged := judgedTask(tc.stored, tc.implementer, tc.named)
			if task.Task != tc.want || judged != tc.judged {
				t.Fatalf("the read judges task %q (%t), want %q (%t)", task.Task, judged, tc.want, tc.judged)
			}
		})
	}
}

// Startup selection and the missing-PR recovery both read the stored task's standing. A stale
// copied issue hold must suppress neither the branch lookup nor the recovery to the task's worker.
// Negative control: restore the copied-phase filter in handedOffSQL, or make implementing read
// Issue.RunningAt again. Respectively the branch-list or recovery assertion below receives none.
func TestTheStartReadUsesTheStoredTaskDespiteStaleStandingCopies(t *testing.T) {
	t.Parallel()
	for _, tc := range []struct {
		name, branch, commit string
		ids                  []string
		reviewing            string
		// worker is the claim of the stored task's implementer, which the recovery goes to.
		worker claim.Token
		// prs is each pull request recorded open: task a's #86 where a stands at its review, so the
		// start reads #86 by its number and looks up no branch of a, as in
		// TestTheStartReadLooksUpTheBranchOfEachTaskWhoseImplementerHandedOff.
		prs []record.PullRequest
	}{
		{name: "one task", ids: []string{"a"}, branch: "legion/CAPTURE-1.a", commit: "handoff-a", worker: captureImplementer},
		{name: "upgraded default task", branch: "legion/CAPTURE-1", commit: "handoff", worker: captureImplementer},
		{name: "several tasks", ids: []string{"a", "b"}, reviewing: "a", branch: "legion/CAPTURE-1.b", commit: "handoff-b", worker: captureImplementer2,
			prs: []record.PullRequest{openOn(86, "legion/CAPTURE-1.a", "code")}},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			pool := isolatedOutboxPool(t)
			if tc.ids == nil {
				seedUnrecorded(t, pool, tc.commit)
			} else {
				seedTasks(t, pool, tc.ids, tc.reviewing, tc.prs...)
			}
			if _, err := pool.Exec(context.Background(), `update issues set phase = 'held', held_from = 'admitted',
				hold_reason = 'escalated' where key = 'CAPTURE-1'`); err != nil {
				t.Fatalf("leave the copied standing stale: %v", err)
			}
			github, listed := taskPullReadStandIn(t, tc.prs...)
			w := readRuntime(pool, github.URL, quietLogger())

			w.readIssuesAtStart(context.Background())

			if got := listed(); len(got) != 1 || got[0] != "acme:"+tc.branch {
				t.Fatalf("the start listed %v, want only the stored task's branch %s once", got, tc.branch)
			}
			wantMissingRecovery(t, pool, tc.worker, claim.RoleImplementer, tc.branch, tc.commit)
		})
	}
}
