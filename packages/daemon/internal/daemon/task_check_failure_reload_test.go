package daemon

import (
	"cmp"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net/http"
	"net/http/httptest"
	"net/http/httputil"
	"net/url"
	"slices"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"github.com/jackc/pgx/v5"

	"github.com/sjawhar/envoy/dispatchwire/report"
	"github.com/sjawhar/legion/daemon/internal/api"
	"github.com/sjawhar/legion/daemon/internal/claim"
	"github.com/sjawhar/legion/daemon/internal/dispatch"
	"github.com/sjawhar/legion/daemon/internal/notify"
	"github.com/sjawhar/legion/daemon/internal/phase"
	"github.com/sjawhar/legion/daemon/internal/record"
	"github.com/sjawhar/legion/daemon/internal/runtime"
	"github.com/sjawhar/legion/daemon/internal/runtime/fake"
	"github.com/sjawhar/legion/daemon/internal/store"
	"github.com/sjawhar/legion/daemon/internal/supervise"
	"github.com/sjawhar/legion/daemon/internal/testwait"
	"github.com/sjawhar/legion/daemon/internal/treelifecycle"
	"github.com/sjawhar/legion/daemon/internal/wait"
	"github.com/sjawhar/legion/daemon/internal/workflow"
)

const (
	reloadFailurePlan      = "6c1f0e8a-2b3d-4e5f-8a9b-0c1d2e3f4a5b"
	reloadFailureTeam      = "7d2a1b9c-3e4f-4a5b-8c6d-1e2f3a4b5c6d"
	reloadFailureHead      = "89abcdef0123456789abcdef0123456789abcdef"
	reloadFailureOtherHead = "fedcba9876543210fedcba9876543210fedcba98"
	reloadFailurePull      = 41
	reloadFailureCheck     = "build"
	reloadFailureOtherRepo = "acme/gadgets"
)

type reloadFailureCase struct {
	name          string
	roles         []string
	running       string
	finished      bool
	result        [3]string
	elsewhere     bool
	restart       bool
	launched      claim.Agent
	launchesLater claim.Agent
	team          string
	recipient     string
	alsoRepos     []string
	alsoPassed    bool
}

var reloadFailureFailed = [3]string{"no", "fail", "failure"}

// TestACIFailureDispatchRecordsWhileTheDaemonRunsReachesOneRoleOnce boots the daemon through run over a task issue whose
// open pull request carries the check "build". While the daemon runs, Dispatch records the check's result at the pull
// request's head, so the task workflow shows it, and Dispatch publishes check.state_changed. A failure tells the
// implementer, the tester when the plan has no implementer, or the architect when it has neither, once. A running
// merger handles the failure, so no one hears of it then, and the implementer hears of it once the merger has finished.
// A pending or unknown result, a job that ended with no result, a case outside the event's schema and a failure at a
// head that is not the pull request's tell no one. A running implementer hears of it through its own launch's claim. The
// same event again, a second identical event, a restart and the implementer's launch after the notice tell no one again.
func TestACIFailureDispatchRecordsWhileTheDaemonRunsReachesOneRoleOnce(t *testing.T) {
	t.Parallel()
	for _, c := range []reloadFailureCase{
		{name: "the implementer hears of it", roles: []string{"implementer", "tester"}, recipient: "implementer"},
		{name: "the tester hears of it without an implementer", roles: []string{"tester"}, recipient: "tester"},
		{name: "the architect hears of it without an implementer or a checker", roles: []string{"planner"}, recipient: "architect"},
		{name: "no one hears of it while the merger runs", roles: []string{"implementer", "merger"}, running: "merger"},
		{name: "the implementer hears of it once the merger has finished", roles: []string{"implementer", "merger"}, running: "merger",
			finished: true, recipient: "implementer"},
		{name: "the implementer hears of a failure the job recorded", roles: []string{"implementer"},
			result: [3]string{"no", "fail", "job_recorded"}, recipient: "implementer"},
		{name: "no one hears of a pending result", roles: []string{"implementer"}, result: [3]string{"no", "no_result", "not_completed"}},
		{name: "no one hears of an unknown result", roles: []string{"implementer"}, result: [3]string{"unknown", "read_failed", "github_unreadable"}},
		{name: "no one hears of a job that ended with no result", roles: []string{"implementer"}, result: [3]string{"no", "no_result", "cancelled"}},
		{name: "no one hears of a case outside the schema", roles: []string{"implementer"}, result: [3]string{"no", "fail", "outside"}},
		{name: "no one hears of a failure at another head", roles: []string{"implementer"}, elsewhere: true},
		{name: "a restart tells no one again", roles: []string{"implementer"}, restart: true, recipient: "implementer"},
		{name: "the implementer's running launch hears of it", roles: []string{"implementer"}, running: "implementer",
			launched: "fix-author", recipient: "implementer"},
		{name: "a failure told before the implementer launched is not told again to its launch", roles: []string{"implementer"},
			running: "implementer", launchesLater: "fix-author", recipient: "implementer"},
	} {
		if c.result == [3]string{} {
			c.result = reloadFailureFailed
		}
		t.Run(c.name, func(t *testing.T) {
			t.Parallel()
			testCIFailureOnReload(t, c)
		})
	}
}

func testCIFailureOnReload(t *testing.T, c reloadFailureCase) {
	r := newBusRig(t)
	issue := r.key(3)
	seedReloadRoot(r, issue)
	recordOutboxWrites(t, r.st.Pool())
	var mu sync.Mutex
	launch := func(agent claim.Agent) claim.Token {
		project, err := claim.ProjectToken(r.rootAt(issue, phase.Implementing).Project)
		if err != nil {
			t.Fatal(err)
		}
		token, err := claim.AgentToken(project, issue, agent)
		if err != nil {
			t.Fatal(err)
		}
		key := issue + "/plan-md#implementer-0@1"
		attempt := fmt.Sprintf("00000000-0000-4000-8000-%012d", 1)
		take, err := r.st.ReserveTaskTake(t.Context(), issue, key, 900)
		if err != nil {
			t.Fatalf("reserve the take of the implementer task of %s: %v", issue, err)
		}
		if err := r.st.RecordTaskTake(t.Context(), take, attempt); err != nil {
			t.Fatalf("record the take of the implementer task of %s: %v", issue, err)
		}
		if _, err := r.st.ReserveTaskLaunch(t.Context(), claim.TaskLaunch{Issue: issue, Task: key, Attempt: attempt, Launch: 1},
			take.TeamRun, token); err != nil {
			t.Fatalf("record the running launch of the implementer task of %s: %v", issue, err)
		}
		mu.Lock()
		c.team = take.TeamRun
		mu.Unlock()
		return token
	}
	var launchedClaim claim.Token
	if c.launched != "" {
		launchedClaim = launch(c.launched)
	}
	failed, reads := false, 0
	cutoverBoard(r, func(w http.ResponseWriter, req *http.Request) bool {
		if !cutoverSnapshot(req, issue) {
			return false
		}
		mu.Lock()
		reads++
		snapshot := reloadFailureSnapshot(r, issue, c, failed)
		mu.Unlock()
		w.Header().Set("Content-Type", "application/json")
		if err := json.NewEncoder(w).Encode(snapshot); err != nil {
			t.Errorf("write the workflow of %s: %v", issue, err)
		}
		return true
	})
	readsNow := func() int {
		mu.Lock()
		defer mu.Unlock()
		return reads
	}
	told := func() []record.RoleMessage {
		rows, err := r.st.Pool().Query(context.Background(), `select payload from outbox_written where issue = $1 and kind = $2 order by id`,
			issue, string(record.OutboxKindRoleMessage))
		if err != nil {
			t.Fatalf("read the role messages written for %s: %v", issue, err)
		}
		defer rows.Close()
		var messages []record.RoleMessage
		for rows.Next() {
			var payload []byte
			var message record.RoleMessage
			if err := rows.Scan(&payload); err != nil || json.Unmarshal(payload, &message) != nil {
				t.Fatalf("read a role message written for %s: %v", issue, err)
			}
			if strings.Contains(message.Body, "The CI job for check") {
				messages = append(messages, message)
			}
		}
		return messages
	}
	publishFailure := func() busEvent {
		event := r.storeNext(issue, func(seq int64) busEvent {
			return r.event(issue, "check.state_changed", seq, busSession, map[string]any{
				"issue": issue, "repo": liveRepo, "head": reloadFailureHead, "check": reloadFailureCheck, "state": c.result[0],
				"reason": c.result[1], "ci_case": c.result[2], "checks": []string{reloadFailureCheck}, "roles": []string{},
				"pull_requests": []int{reloadFailurePull},
			})
		})
		r.publish(event)
		return event
	}
	reloadAfter := func(what string, from int) {
		t.Helper()
		testwait.Eventually(t, what, func() bool { return readsNow() > from })
	}
	toldTwice := func() bool { return len(told()) > 1 }
	marks := func() []string {
		rows, err := r.st.Pool().Query(context.Background(), `select event_id from processed_events where source = $1 and starts_with(event_id, $2) order by event_id`,
			workflow.TaskCheckFailureSource, issue+":")
		if err != nil {
			t.Fatalf("read the marks of the failures told for %s: %v", issue, err)
		}
		got, err := pgx.CollectRows(rows, pgx.RowTo[string])
		if err != nil {
			t.Fatalf("read the marks of the failures told for %s: %v", issue, err)
		}
		return got
	}

	r.boot()
	testwait.Eventually(t, "the daemon's boot to end", func() bool { return len(r.lines("legion daemon started", nil)) == 1 })
	mu.Lock()
	failed = true
	from := reads
	mu.Unlock()
	event := publishFailure()
	reloadAfter("the daemon to reload the workflow after check.state_changed", from)
	if c.recipient == "" {
		if testwait.Holds(5*time.Second, testwait.Poll, func() bool { return len(told()) > 0 }) {
			t.Fatalf("the daemon told %+v, want no one told: %s", told(), c.name)
		}
		return
	}
	if !testwait.Holds(time.Minute, testwait.Poll, func() bool { return len(told()) > 0 }) {
		t.Fatalf("the daemon reloaded the workflow that shows check %s failed at %s and told no one, want the %s told",
			reloadFailureCheck, reloadFailureHead, c.recipient)
	}
	message := told()[0]
	want := fmt.Sprintf("The CI job for check %q failed for %s#%d at %s.", reloadFailureCheck, liveRepo, reloadFailurePull, reloadFailureHead)
	if c.launched != "" {
		if message.Role != string(launchedClaim) || !strings.HasPrefix(message.Body, want) {
			t.Fatalf("the daemon told %s %q, want the claim %s of the implementer's running launch told %q", message.Role, message.Body, launchedClaim, want)
		}
	} else if !strings.HasPrefix(message.Body, want) || !strings.HasSuffix(message.Role, "-"+c.recipient) {
		t.Fatalf("the daemon told %s %q, want the %s told %q", message.Role, message.Body, c.recipient, want)
	}
	key := workflow.TaskCheckFailureKey(issue, liveRepo, reloadFailureHead, reloadFailureCheck, claim.Token(message.Role))
	if got := marks(); !slices.Equal(got, []string{key}) {
		t.Fatalf("the daemon marked %q after it told %s, want the one mark %q", got, message.Role, key)
	}
	if c.launchesLater != "" {
		launched := launch(c.launchesLater)
		from = readsNow()
		publishFailure()
		reloadAfter("the daemon to reload the workflow after the implementer launched", from)
		if testwait.Holds(5*time.Second, testwait.Poll, toldTwice) {
			t.Fatalf("after the implementer launched as %s the same check and revision told %d times: %+v", launched, len(told()), told())
		}
		return
	}
	if c.restart {
		r.restart(nil)
		testwait.Eventually(t, "the daemon's second boot to end", func() bool { return len(r.lines("legion daemon started", nil)) == 2 })
		from = readsNow()
		publishFailure()
		reloadAfter("the restarted daemon to reload the workflow", from)
		if testwait.Holds(5*time.Second, testwait.Poll, toldTwice) {
			t.Fatalf("after a restart the same check and revision told %d times: %+v", len(told()), told())
		}
		if got := marks(); !slices.Equal(got, []string{key}) {
			t.Fatalf("after a restart the daemon marked %q, want the one mark %q", got, key)
		}
		return
	}
	from = readsNow()
	r.publish(event)
	publishFailure()
	reloadAfter("the daemon to reload the workflow after the same failure twice more", from)
	if testwait.Holds(5*time.Second, testwait.Poll, toldTwice) {
		t.Fatalf("the same check and revision told %d times: %+v", len(told()), told())
	}
	if got := marks(); !slices.Equal(got, []string{key}) {
		t.Fatalf("after the same failure twice more the daemon marked %q, want the one mark %q", got, key)
	}
}

// TestACIFailureAtOneHeadAndCheckReachesEachIssueAndEachRepository boots the daemon through run. While it runs, Dispatch
// records that the check "build" failed at one head sha for two issues of one repository, or for the pull requests of
// one issue in two repositories. Each issue and each repository is told: one notice does not stand for another. A
// failure in one repository does not tell the pull request of another repository whose check passed at the same head.
func TestACIFailureAtOneHeadAndCheckReachesEachIssueAndEachRepository(t *testing.T) {
	t.Parallel()
	t.Run("two issues of one repository are both told", func(t *testing.T) {
		t.Parallel()
		testCIFailureKeyScope(t, true, false)
	})
	t.Run("two repositories of one issue are both told", func(t *testing.T) {
		t.Parallel()
		testCIFailureKeyScope(t, false, false)
	})
	t.Run("a failure in one repository does not tell the pull request of another that passed at the same head", func(t *testing.T) {
		t.Parallel()
		testCIFailureKeyScope(t, false, true)
	})
}

func testCIFailureKeyScope(t *testing.T, twoIssues, otherPassed bool) {
	r := newBusRig(t)
	c := reloadFailureCase{roles: []string{"implementer"}, result: reloadFailureFailed}
	issues := []string{r.key(3)}
	if twoIssues {
		issues = append(issues, r.key(4))
	} else {
		c.alsoRepos, c.alsoPassed = []string{reloadFailureOtherRepo}, otherPassed
	}
	for _, issue := range issues {
		seedReloadRoot(r, issue)
	}
	recordOutboxWrites(t, r.st.Pool())
	var mu sync.Mutex
	failed := map[string]bool{}
	cutoverBoard(r, func(w http.ResponseWriter, req *http.Request) bool {
		for _, issue := range issues {
			if !cutoverSnapshot(req, issue) {
				continue
			}
			mu.Lock()
			snapshot := reloadFailureSnapshot(r, issue, c, failed[issue])
			mu.Unlock()
			w.Header().Set("Content-Type", "application/json")
			if err := json.NewEncoder(w).Encode(snapshot); err != nil {
				t.Errorf("write the workflow of %s: %v", issue, err)
			}
			return true
		}
		return false
	})
	told := func() []string {
		rows, err := r.st.Pool().Query(context.Background(), `select issue, payload from outbox_written where issue = any($1) and kind = $2 order by id`,
			issues, string(record.OutboxKindRoleMessage))
		if err != nil {
			t.Fatalf("read the role messages written for %v: %v", issues, err)
		}
		defer rows.Close()
		var notices []string
		for rows.Next() {
			var issue string
			var payload []byte
			var message record.RoleMessage
			if err := rows.Scan(&issue, &payload); err != nil || json.Unmarshal(payload, &message) != nil {
				t.Fatalf("read a role message written for %v: %v", issues, err)
			}
			if first, _, _ := strings.Cut(message.Body, "\n"); strings.HasPrefix(first, "The CI job for check") {
				notices = append(notices, issue+": "+first)
			}
		}
		return notices
	}
	r.boot()
	testwait.Eventually(t, "the daemon's boot to end", func() bool { return len(r.lines("legion daemon started", nil)) == 1 })
	var want []string
	for _, issue := range issues {
		mu.Lock()
		failed[issue] = true
		mu.Unlock()
		for i, repo := range append([]string{liveRepo}, c.alsoRepos...) {
			state, reason, ciCase := "no", "fail", "failure"
			if i > 0 && c.alsoPassed {
				state, reason, ciCase = "yes", "pass", "job_recorded"
			} else {
				want = append(want, fmt.Sprintf("%s: The CI job for check %q failed for %s#%d at %s.", issue, reloadFailureCheck, repo, reloadFailurePull+i, reloadFailureHead))
			}
			r.publish(r.storeNext(issue, func(seq int64) busEvent {
				return r.event(issue, "check.state_changed", seq, busSession, map[string]any{
					"issue": issue, "repo": repo, "head": reloadFailureHead, "check": reloadFailureCheck, "state": state,
					"reason": reason, "ci_case": ciCase, "checks": []string{reloadFailureCheck}, "roles": []string{},
					"pull_requests": []int{reloadFailurePull + i},
				})
			}))
		}
	}
	slices.Sort(want)
	toldEach := func() bool {
		got := told()
		slices.Sort(got)
		return slices.Equal(got, want)
	}
	if twoIssues && !testwait.Holds(time.Minute, testwait.Poll, toldEach) {
		t.Fatalf("two issues of %s with check %s failed at %s were told %q, want each told once: %q", liveRepo, reloadFailureCheck, reloadFailureHead, told(), want)
	}
	if !twoIssues && !c.alsoPassed && !testwait.Holds(time.Minute, testwait.Poll, toldEach) {
		t.Fatalf("one issue with check %s failed at %s in two repositories was told %q, want each repository told once: %q", reloadFailureCheck, reloadFailureHead, told(), want)
	}
	if c.alsoPassed {
		if !testwait.Holds(time.Minute, testwait.Poll, toldEach) {
			t.Fatalf("one issue with check %s failed at %s in %s was told %q, want %q", reloadFailureCheck, reloadFailureHead, liveRepo, told(), want)
		}
		if testwait.Holds(5*time.Second, testwait.Poll, func() bool { return len(told()) > len(want) }) {
			t.Fatalf("the pull request of %s, whose check %s passed at %s, was told it failed: %q", reloadFailureOtherRepo, reloadFailureCheck, reloadFailureHead, told())
		}
	}
}

func seedReloadRoot(r *busRig, issue string) {
	root := r.rootAt(issue, phase.Implementing)
	r.seedRoot(root)
	r.board.feed(issue, root.LastDispatchSeq)
}

func reloadFailureSnapshot(r *busRig, issue string, c reloadFailureCase, failed bool) map[string]any {
	project := r.cfg.Project
	r.board.mu.Lock()
	revision := r.board.lastSeq(issue)
	r.board.mu.Unlock()
	cursor, state, reason, ciCase, head := int64(900), "unknown", "ci", "", reloadFailureHead
	if failed {
		cursor, state, reason, ciCase = 1000, c.result[0], c.result[1], c.result[2]
	}
	if c.elsewhere {
		head = reloadFailureOtherHead
	}
	definitions, slots, attempts := []any{}, []any{}, []any{}
	for i, role := range c.roles {
		id := fmt.Sprintf("%s-%d", role, i)
		key := issue + "/plan-md#" + id + "@1"
		definition := map[string]any{"id": id, "block_id": key, "role": role, "needs": []string{}, "attests": []string{}, "merges": role == "merger"}
		definitions = append(definitions, definition)
		slot := map[string]any{"id": id, "key": key, "role": role, "serves": nil, "merge_occurrence": nil, "child": nil,
			"readiness_revision": cursor, "ready": false, "launch_ready": false, "cancelled": false}
		if role == c.running {
			attempt := fmt.Sprintf("00000000-0000-4000-8000-%012d", i+1)
			slot["attempt"] = attempt
			if c.team != "" {
				slot["team_run"] = c.team
			}
			launch := map[string]any{"number": 1, "retired": false}
			if role == "merger" {
				launch["session"] = "session-" + id
			}
			run := map[string]any{"id": attempt, "task": id, "task_key": key, "team_run": cmp.Or(c.team, reloadFailureTeam),
				"team_project": project, "plan_id": reloadFailurePlan, "current": true, "definition": definition, "inputs": []any{},
				"launches": []any{launch}, "findings": []any{}, "independent_for": []any{}}
			if c.finished {
				run["report"] = map[string]any{"id": "merged-" + attempt, "issue": issue, "run": attempt, "launch": 1, "session": "",
					"status": "applied", "summary": "Merged the work", "verdict": "pass", "commit": reloadFailureHead}
				run["decision"] = "pass"
			}
			attempts = append(attempts, run)
		}
		slots = append(slots, slot)
	}
	sets, pulls := []any{}, []any{}
	for i, repo := range append([]string{liveRepo}, c.alsoRepos...) {
		st, re, ca := state, reason, ciCase
		if i > 0 && c.alsoPassed && failed {
			st, re, ca = "yes", "pass", "job_recorded"
		}
		sets = append(sets, map[string]any{"repository": repo, "head": head, "serial": cursor, "current": !c.elsewhere,
			"checks": []any{map[string]any{"id": reloadFailureCheck, "state": st, "reason": re, "ci_case": ca, "event_cursor": cursor}}})
		pulls = append(pulls, map[string]any{"repository": repo, "number": reloadFailurePull + i, "head": reloadFailureHead,
			"state": "open", "base": "main", "protected": false})
	}
	return map[string]any{
		"issue": issue, "project": project, "revision": revision, "repository": liveRepo, "open": true,
		"status": "in_progress", "labeled": true,
		"approval":  map[string]any{"required": false, "approved": true, "revision": cursor, "cited": []any{}},
		"admission": map[string]any{"eligible": true, "rank": nil, "blocked_by": []any{}},
		"parent":    nil, "children": []any{}, "asks": []any{},
		"plan":  map[string]any{"id": reloadFailurePlan, "issue": issue, "source": "default", "generation": 1, "tasks": definitions},
		"tasks": slots, "attempts": attempts, "failure_rounds": []any{},
		"checks": sets, "pull_requests": pulls,
		"defects": []any{}, "ci_failures": []any{},
	}
}

func TestASettlementThatOnlyAddsSkippedChecksTellsNobody(t *testing.T) {
	t.Parallel()
	ctx := t.Context()
	st := taskCustodyTestStore(t)
	w := &workflowRuntime{pool: st.Pool(), records: record.NewStore(), bootStore: st, log: quietLogger()}
	task := dispatch.WorkflowTask{ID: "work", Role: "implementer", Repository: liveRepo, PullRequest: reloadFailurePull}
	pull := dispatch.WorkflowPull{Repository: liveRepo, Number: reloadFailurePull, Head: reloadFailureHead, State: "open"}
	snapshot := dispatch.WorkflowSnapshot{
		Issue: custodyTestIssue, Open: true, Plan: &dispatch.WorkflowPlan{Tasks: []dispatch.WorkflowTask{task}},
		Tasks:        []dispatch.WorkflowTaskSlot{{ID: task.ID, Key: task.ID, Role: task.Role}},
		PullRequests: []dispatch.WorkflowPull{pull},
		Checks: []dispatch.WorkflowCheckSet{{Repository: pull.Repository, Head: pull.Head, Current: true, Serial: 1,
			Checks: []dispatch.WorkflowCheck{{ID: reloadFailureCheck, State: "no", Reason: "no_result", CI: "skipped", Cursor: 1}}}},
	}
	notices := func() []string {
		t.Helper()
		var messages []string
		err := st.Pool().QueryRow(ctx, `select array(select payload->>'body' from outbox where issue = $1 and kind = $2 order by id)`,
			snapshot.Issue, string(record.OutboxKindRoleMessage)).Scan(&messages)
		if err != nil {
			t.Fatal(err)
		}
		return messages
	}
	if err := w.tellTaskCheckFailures(ctx, snapshot); err != nil {
		t.Fatal(err)
	}
	if got := notices(); len(got) != 0 {
		t.Fatalf("the skipped check queued %q, want no notices", got)
	}
	snapshot.Checks[0].Serial = 2
	snapshot.Checks[0].Checks[0] = dispatch.WorkflowCheck{ID: reloadFailureCheck, State: "no", Reason: "fail", CI: "failure", Cursor: 2}
	if err := w.tellTaskCheckFailures(ctx, snapshot); err != nil {
		t.Fatal(err)
	}
	want := fmt.Sprintf("The CI job for check %q failed for %s#%d at %s.", reloadFailureCheck, pull.Repository, pull.Number, pull.Head)
	if got := notices(); len(got) != 1 || !strings.HasPrefix(got[0], want) {
		t.Fatalf("the failed check queued %q, want a notice beginning %q", got, want)
	}
}

func TestACIFailureReachesItsReturningCheckerOnce(t *testing.T) {
	t.Parallel()
	for _, loseHolder := range []bool{true, false} {
		t.Run(fmt.Sprintf("holder goes away=%t", loseHolder), func(t *testing.T) {
			r := newBusRig(t)
			issue := r.key(3)
			seedReloadRoot(r, issue)
			sessions := &idleWakeRig{t: t, natsURL: r.cfg.NatsURLs[0],
				listener: startIdleRigListener(t, r.cfg.NatsURLs[0], "ci-notice-"+r.project)}
			r.cfg.EnvoyURL = sessions.listener.url
			checker := checkFailureSession(t, sessions, "ci-checker-"+r.project, issue, "tester")
			implementer := checkFailureSession(t, sessions, "ci-producer-"+r.project, issue, "implementer")
			architect := checkFailureSession(t, sessions, "ci-architect-"+r.project, issue, "architect")
			lookup := notify.New(r.cfg.EnvoyURL, "")
			held := &outboxHold{}
			held.hold(issue, record.OutboxKindRoleMessage)
			var mu sync.Mutex
			failed, reads := false, 0
			cutoverBoard(r, func(w http.ResponseWriter, req *http.Request) bool {
				if !cutoverSnapshot(req, issue) {
					return false
				}
				mu.Lock()
				defer mu.Unlock()
				reads++
				snapshot := reloadFailureSnapshot(r, issue, reloadFailureCase{
					roles: []string{"implementer", "tester"}, result: reloadFailureFailed,
				}, failed)
				tasks := snapshot["plan"].(map[string]any)["tasks"].([]any)
				delivery := tasks[1].(map[string]any)
				delivery["merges"], delivery["attests"] = true, []string{"implementer-0"}
				if err := json.NewEncoder(w).Encode(snapshot); err != nil {
					t.Errorf("write workflow snapshot: %v", err)
				}
				return true
			})
			publish := func() busEvent {
				event := r.storeNext(issue, func(seq int64) busEvent {
					return r.event(issue, "check.state_changed", seq, busSession, map[string]any{
						"issue": issue, "repo": liveRepo, "head": reloadFailureHead, "check": reloadFailureCheck,
						"state": "no", "reason": "fail", "ci_case": "failure", "checks": []string{reloadFailureCheck},
						"roles": []string{}, "pull_requests": []int{reloadFailurePull},
					})
				})
				r.publish(event)
				return event
			}
			countRows := func(waitingWithoutPublish bool) int {
				var count int
				if err := r.st.Pool().QueryRow(t.Context(), `select count(*) from outbox
					where issue = $1 and kind = 'role_message' and starts_with(payload->>'body', 'The CI job for check')
					  and (not $2 or (attempts > 0 and lease_token = '' and first_publish is null and refusals = 0))`,
					issue, waitingWithoutPublish).Scan(&count); err != nil {
					t.Fatal(err)
				}
				return count
			}
			r.boot(func(o *overrides) { o.holdOutbox = held.holds })
			testwait.WithinPolling(t, 30*time.Second, testwait.Poll, "the daemon's first boot to end", func() bool { return len(r.lines("legion daemon started", nil)) == 1 })
			mu.Lock()
			failed = true
			mu.Unlock()
			event := publish()
			if !testwait.Holds(15*time.Second, testwait.Poll, func() bool { return countRows(false) == 1 }) {
				t.Fatalf("the failure notice was not queued while the outbox was held:\n%s", r.logs.String())
			}
			role, err := claim.NewToken(r.project, issue, claim.RoleTester)
			if err != nil {
				t.Fatal(err)
			}
			if holder, err := lookup.RoleHolder(t.Context(), string(role)); err != nil || holder.Session != checker.session || holder.State != notify.StateLive {
				t.Fatalf("checker role before send = %+v (%v), want its live session %s", holder, err, checker.session)
			}
			if loseHolder {
				checker.silence()
				if status, body := sessions.listener.freeClaims(checker.session); status != http.StatusNoContent {
					t.Fatalf("release checker role = %d %s", status, body)
				}
				if holder, err := lookup.RoleHolder(t.Context(), string(role)); err != nil || holder.Session != "" {
					t.Fatalf("checker role after release = %+v (%v), want no holder", holder, err)
				}
			}
			held.release(issue)
			if !testwait.Holds(15*time.Second, testwait.Poll, func() bool {
				if loseHolder {
					return countRows(true) == 1
				}
				return countRows(false) == 0
			}) {
				t.Fatalf("the outbox did not settle the first send or wait without a publication:\n%s", r.logs.String())
			}
			message, _, _ := strings.Cut(workflow.CheckFailureMessage(issue, liveRepo, reloadFailurePull, reloadFailureCheck, reloadFailureHead), "\n")
			if loseHolder {
				if got := checker.framesOf(message); got != 0 {
					t.Fatalf("the unregistered checker received %d copies before returning", got)
				}
			} else {
				if !testwait.Holds(10*time.Second, testwait.Poll, func() bool { return checker.framesOf(message) == 1 }) {
					t.Fatalf("the registered checker received %s, want the notice once", checker.summaries())
				}
			}
			r.restart(func() {
				if loseHolder {
					registerCheckFailureSession(t, sessions.listener, checker, string(role))
				}
			})
			testwait.WithinPolling(t, 30*time.Second, testwait.Poll, "the daemon's second boot to end", func() bool { return len(r.lines("legion daemon started", nil)) == 2 })
			r.publish(event)
			publish()
			if !testwait.Holds(10*time.Second, testwait.Poll, func() bool { return checker.framesOf(message) > 0 }) {
				t.Fatalf("the checker received %d notices after restart and replay, want one; session receipts: %s", checker.framesOf(message), checker.summaries())
			}
			mu.Lock()
			before := reads
			mu.Unlock()
			r.publish(event)
			publish()
			testwait.WithinPolling(t, 15*time.Second, testwait.Poll, "the daemon to reload after the second replay", func() bool {
				mu.Lock()
				defer mu.Unlock()
				return reads > before
			})
			extra := func() bool {
				return checker.framesOf(message) > 1 || implementer.framesOf(message) > 0 || architect.framesOf(message) > 0
			}
			if testwait.Holds(liveSettle, testwait.Poll, extra) {
				t.Fatalf("notices reached checker=%d, implementer=%d, architect=%d, want 1, 0, 0",
					checker.framesOf(message), implementer.framesOf(message), architect.framesOf(message))
			}
		})
	}
}

func TestACIFailureOnlyReachesTheSelectedTaskSession(t *testing.T) {
	t.Parallel()
	testCIFailureWhileSending(t, "role holder")
}

func TestAnAcceptedCIFailureDoesNotFollowASuccessorLaunch(t *testing.T) {
	t.Parallel()
	testCIFailureWhileSending(t, "successor")
}

func TestACIFailureIsNotSentToASuccessorAfterTheCheckPasses(t *testing.T) {
	t.Parallel()
	testCIFailureWhileSending(t, "pass")
}

func TestAnAcceptedCIFailureDoesNotFollowAReplacementAttempt(t *testing.T) {
	t.Parallel()
	testCIFailureWhileSending(t, "attempt")
}

func TestCIFailureSettlesAgainstTheProcessItWasSentTo(t *testing.T) {
	t.Parallel()
	for _, tc := range []struct {
		name            string
		endBeforeSend   bool
		endBeforeFinish bool
		wantA, wantB    int
	}{
		{name: "report accepted while A still reads", wantA: 1},
		{name: "A ends before Envoy accepts", endBeforeSend: true, wantB: 1},
		{name: "A ends after Envoy accepts", endBeforeFinish: true, wantB: 1},
	} {
		t.Run(tc.name, func(t *testing.T) {
			testCIFailureProcessSettlement(t, tc.endBeforeSend, tc.endBeforeFinish, tc.wantA, tc.wantB)
		})
	}
}

func testCIFailureProcessSettlement(t *testing.T, endBeforeSend, endBeforeFinish bool, wantA, wantB int) {
	t.Helper()
	ctx := t.Context()
	r, issue, sessions := newCIFailureReceiptRig(t)
	base := ciFailureReceiptSnapshot(t, r, issue, "tester")
	first := base.Attempts[0]
	role := ciFailureClaim(t, r, issue, claim.RoleTester)
	a := sessions.startController("ci-sent-"+r.project, !endBeforeFinish)
	registerCheckFailureSession(t, sessions.listener, a, string(role))
	launch := recordCIFailureReceiptLaunch(t, r, issue, first.TaskKey, first.ID, role, a.session)
	second := first
	second.ID, second.Task, second.TaskKey = "00000000-0000-4000-8000-000000000093", "tester-2", issue+"/plan-md#tester-2@1"
	second.Definition = base.Plan.Tasks[1]
	second.Definition.ID, second.Definition.BlockID = second.Task, second.TaskKey
	second.Definition.Agent = "second-tester"
	second.Definition.Repository, second.Definition.PullRequest = liveRepo, reloadFailurePull
	nextRole, err := claim.AgentToken(r.project, issue, claim.Agent(second.Definition.Agent))
	if err != nil {
		t.Fatal(err)
	}
	b := sessions.startController("ci-other-tester-"+r.project, true)
	registerCheckFailureSession(t, sessions.listener, b, string(nextRole))
	next := recordCIFailureReceiptLaunch(t, r, issue, second.TaskKey, second.ID, nextRole, b.session)
	second.Launches = []dispatch.WorkflowLaunch{{Number: next.Launch, Session: b.session, Agent: second.Definition.Agent}}
	base.Plan.Tasks = append(base.Plan.Tasks, second.Definition)
	base.Tasks = append(base.Tasks, dispatch.WorkflowTaskSlot{ID: second.Task, Key: second.TaskKey, Attempt: second.ID, Role: "tester"})
	base.Attempts = append(base.Attempts, second)

	complete := func(snapshot *dispatch.WorkflowSnapshot) {
		snapshot.Attempts = slices.Clone(snapshot.Attempts)
		snapshot.Attempts[0].Report = &report.Receipt{ID: "accepted-first-tester-report", Issue: issue, Run: first.ID,
			Launch: launch.Launch, Session: a.session, Status: report.Accepted, Facts: report.Facts{Commit: reloadFailureHead}}
		snapshot.Tasks = slices.Clone(snapshot.Tasks)
		for i := range snapshot.Tasks {
			if snapshot.Tasks[i].Attempt == first.ID {
				snapshot.Tasks[i].ClosedAt = new(time.Time)
			}
		}
	}
	var reported atomic.Bool
	setHead := serveCIFailureReceiptSnapshot(r, issue, base, func(snapshot *dispatch.WorkflowSnapshot) {
		if reported.Load() {
			complete(snapshot)
		}
	})

	target, err := url.Parse(sessions.listener.url)
	if err != nil {
		t.Fatal(err)
	}
	reached := make(chan string, 1)
	status := make(chan int, 1)
	release, finishing, finish := make(chan struct{}), make(chan struct{}), make(chan struct{})
	resume := sync.OnceFunc(func() { close(release) })
	resumeFinish := sync.OnceFunc(func() { close(finish) })
	defer resume()
	defer resumeFinish()
	var firstSend, firstFinish atomic.Bool
	forward := httputil.NewSingleHostReverseProxy(target)
	proxy := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, req *http.Request) {
		if req.Method != http.MethodPost || req.URL.Path != "/v1/messages/publish" {
			forward.ServeHTTP(w, req)
			return
		}
		body, err := io.ReadAll(req.Body)
		if err != nil {
			http.Error(w, err.Error(), http.StatusBadRequest)
			return
		}
		req.Body = io.NopCloser(strings.NewReader(string(body)))
		if !strings.Contains(string(body), "The CI job for check") || !firstSend.CompareAndSwap(false, true) {
			forward.ServeHTTP(w, req)
			return
		}
		var message struct {
			Topic string `json:"topic"`
		}
		if err := json.Unmarshal(body, &message); err != nil {
			http.Error(w, err.Error(), http.StatusBadRequest)
			return
		}
		reached <- message.Topic
		select {
		case <-release:
		case <-req.Context().Done():
			return
		}
		reply := httptest.NewRecorder()
		forward.ServeHTTP(reply, req)
		status <- reply.Code
		for key, values := range reply.Header() {
			w.Header()[key] = values
		}
		w.WriteHeader(reply.Code)
		_, _ = w.Write(reply.Body.Bytes())
	}))
	t.Cleanup(proxy.Close)
	r.cfg.EnvoyURL = proxy.URL
	r.boot(func(o *overrides) {
		o.failOutboxFinish = func(row record.OutboxRow) error {
			if endBeforeFinish && row.Issue == issue && row.Kind == record.OutboxKindRoleMessage && firstFinish.CompareAndSwap(false, true) {
				close(finishing)
				<-finish
			}
			return nil
		}
	})
	setHead(reloadFailureHead)
	publishCIFailureReceipt(r, issue, reloadFailureHead)
	if topic := testwait.Receive(t, "the first CI publish addressed to A's role", reached); topic != notify.RoleTopicPrefix+string(role) {
		t.Fatalf("first CI publish targeted %s, want %s", topic, role)
	}
	endA := func() {
		a.end()
		tag, err := r.st.Pool().Exec(ctx, `update task_agent_launches set execution_ended_at = now() where binding_id = $1::uuid`, launch.BindingID)
		if err != nil || tag.RowsAffected() != 1 {
			t.Fatalf("record A's process end: %v (%v)", tag, err)
		}
	}
	if !endBeforeFinish {
		reported.Store(true)
	}
	if endBeforeSend {
		releaseCIFailureClaim(t, sessions, a)
		endA()
	}
	resume()
	wantStatus := http.StatusOK
	if endBeforeSend {
		wantStatus = http.StatusNotFound
	}
	if code := testwait.Receive(t, "the listener's answer for A", status); code != wantStatus {
		t.Fatalf("A's send status = %d, want %d", code, wantStatus)
	}
	if endBeforeFinish {
		testwait.Receive(t, "the accepted send to enter settlement", finishing)
		reported.Store(true)
		endA()
		resumeFinish()
	}
	waitCIFailureRows(t, r, issue, reloadFailureHead, 0)
	if !endBeforeSend && !endBeforeFinish {
		requireCIFailureReceiptCount(t, r, sessions, a, wantA)
	}
	requireCIFailureReceiptCount(t, r, sessions, b, wantB)
	countA, countB := a.framesOf(ciFailureSummary(reloadFailureHead)), b.framesOf(ciFailureSummary(reloadFailureHead))
	t.Logf("CI notice receipts A=%d B=%d, outbox rows=0", countA, countB)
	if countA != wantA || countB != wantB {
		t.Errorf("notice receipts = %d/%d, want %d/%d", countA, countB, wantA, wantB)
	}
	told, err := store.ReadOnly(ctx, r.st.Pool(), "read the settled CI notice's mark", func(ctx context.Context, tx pgx.Tx) (bool, error) {
		return workflow.ToldTaskCheckFailure(ctx, tx, issue, liveRepo, reloadFailureHead, reloadFailureCheck)
	})
	if err != nil || !told {
		t.Fatalf("settled CI notice's told mark = %t (%v), want true", told, err)
	}
	complete(&base)
	w := &workflowRuntime{pool: r.st.Pool(), records: record.NewStore(), log: quietLogger()}
	if err := w.tellTaskCheckFailures(ctx, base); err != nil {
		t.Fatal(err)
	}
	if got := ciFailureReceiptRows(t, r, issue, ""); got != 0 {
		t.Errorf("reconciliation queued %d more notices", got)
	}
	requireCIFailureReceiptCount(t, r, sessions, b, wantB)
}

func TestAReplacementBeforeNoticeSettlementLearnsOfTheCheckInItsBrief(t *testing.T) {
	t.Parallel()
	ctx := t.Context()
	r, issue, sessions := newCIFailureReceiptRig(t)
	old := checkFailureSession(t, sessions, "ci-before-finish-"+r.project, issue, "tester")
	next := sessions.startController("ci-replacement-brief-"+r.project, true)
	role := ciFailureClaim(t, r, issue, claim.RoleTester)
	initial := ciFailureReceiptSnapshot(t, r, issue, "tester")
	attempt := initial.Attempts[0]
	oldLaunch := recordCIFailureReceiptLaunch(t, r, issue, attempt.TaskKey, attempt.ID, role, old.session)
	current := ciFailureReceiptSnapshot(t, r, issue, "tester")
	const nextAttempt = "00000000-0000-4000-8000-000000000093"
	current.Attempts[0].ID, current.Attempts[0].Launches = nextAttempt, nil
	for i := range current.Tasks {
		if current.Tasks[i].Attempt == attempt.ID {
			current.Tasks[i].Attempt = nextAttempt
		}
	}
	var replaced atomic.Bool
	setHead := serveCIFailureReceiptSnapshot(r, issue, initial, func(snapshot *dispatch.WorkflowSnapshot) {
		if replaced.Load() {
			snapshot.Tasks, snapshot.Attempts = current.Tasks, current.Attempts
		}
	})

	atFinish, continueFinish := make(chan struct{}), make(chan struct{})
	var pause sync.Once
	releaseFinish := sync.OnceFunc(func() { close(continueFinish) })
	defer releaseFinish()
	r.boot(func(o *overrides) {
		o.failOutboxFinish = func(row record.OutboxRow) error {
			if row.Issue != issue || row.Kind != record.OutboxKindRoleMessage {
				return nil
			}
			if check := row.TaskCheckFailure; check != nil && check.Attempt == attempt.ID {
				pause.Do(func() {
					close(atFinish)
					<-continueFinish
				})
			}
			return nil
		}
	})
	setHead(reloadFailureHead)
	publishCIFailureReceipt(r, issue, reloadFailureHead)
	select {
	case <-atFinish:
	case <-time.After(20 * time.Second):
		t.Fatalf("the notice did not reach outbox settlement:\n%s", r.logs.String())
	}
	requireCIFailureReceiptCount(t, r, sessions, old, 1)
	t.Logf("the original attempt received %d notices before settlement", old.framesOf(ciFailureSummary(reloadFailureHead)))

	id := oldLaunch.TaskLaunch
	id.Attempt = nextAttempt
	launch, err := r.st.ReserveTaskLaunch(ctx, id, oldLaunch.TeamRun, role)
	if err != nil {
		t.Fatal(err)
	}
	if err := r.st.RecordTaskSession(ctx, launch, next.session); err != nil {
		t.Fatal(err)
	}
	releaseCIFailureClaim(t, sessions, old)
	registerCheckFailureSession(t, sessions.listener, next, string(role))
	replaced.Store(true)
	still, found, err := r.st.LatestTaskLaunch(ctx, issue, attempt.TaskKey, attempt.ID)
	if err != nil || !found || still.BindingID != oldLaunch.BindingID || still.Session != old.session || still.ExecutionEndedAt != nil {
		t.Fatalf("A's process should still own its launch: %+v (%v)", still, err)
	}
	releaseFinish()
	waitCIFailureRows(t, r, issue, reloadFailureHead, 0)
	requireCIFailureReceiptCount(t, r, sessions, next, 0)

	confirmation := report.Confirmation{ReportWriteRoute: report.DurableWriteRoute, Placement: &report.Placement{
		Workspace: "issue", PlaceKey: issue, Repository: liveRepo, PullRequest: reloadFailurePull, Revision: reloadFailureHead,
	}}
	want := fmt.Sprintf("The CI job for check \"build\" failed for %s#%d at %s.\nEvidence: dispatch://%s/artifact/verification-md#b-build",
		liveRepo, reloadFailurePull, reloadFailureHead, issue)
	for _, tc := range []struct {
		name string
		edit func(*dispatch.WorkflowSnapshot, *dispatch.WorkflowAttempt)
		want int
	}{
		{name: "current failure", want: 1},
		{name: "check passed", edit: func(view *dispatch.WorkflowSnapshot, _ *dispatch.WorkflowAttempt) {
			check := &view.Checks[0].Checks[0]
			check.State, check.Reason, check.CI = "yes", "pass", "success"
		}},
		{name: "pull head moved", edit: func(view *dispatch.WorkflowSnapshot, _ *dispatch.WorkflowAttempt) {
			view.PullRequests[0].Head = reloadFailureOtherHead
		}},
		{name: "merger", edit: func(_ *dispatch.WorkflowSnapshot, attempt *dispatch.WorkflowAttempt) {
			attempt.Definition.Role = "merger"
		}},
		{name: "retro", edit: func(_ *dispatch.WorkflowSnapshot, attempt *dispatch.WorkflowAttempt) {
			attempt.Definition.Role = "retro"
		}},
	} {
		t.Run(tc.name, func(t *testing.T) {
			view, worker := current, current.Attempts[0]
			view.PullRequests, view.Checks = slices.Clone(view.PullRequests), slices.Clone(view.Checks)
			view.Checks[0].Checks = slices.Clone(view.Checks[0].Checks)
			if tc.edit != nil {
				tc.edit(&view, &worker)
			}
			brief, err := renderTaskLaunchBrief(view, worker, launch, confirmation, taskTextOptions{})
			if err != nil {
				t.Fatal(err)
			}
			lines := strings.Count(brief, "The CI job for check ")
			t.Logf("the replacement brief contains %d CI failure notices", lines)
			if lines != tc.want || strings.Count(brief, want) != tc.want {
				t.Errorf("the replacement brief has %d CI failure notices, want %d with the exact evidence:\n%s", lines, tc.want, brief)
			}
		})
	}
}

func testCIFailureWhileSending(t *testing.T, change string) {
	t.Helper()
	r, issue, sessions := newCIFailureReceiptRig(t)
	checker := checkFailureSession(t, sessions, "ci-selected-"+r.project, issue, "tester")
	replacement := sessions.startController("ci-replacement-"+r.project, true)
	role := ciFailureClaim(t, r, issue, claim.RoleTester)
	attempt := "00000000-0000-4000-8000-000000000002"
	launch := recordCIFailureReceiptLaunch(t, r, issue, issue+"/plan-md#tester-1@1", attempt, role, checker.session)
	base := ciFailureReceiptSnapshot(t, r, issue, "tester")
	const nextAttempt = "00000000-0000-4000-8000-000000000093"
	var changed atomic.Bool
	setHead := serveCIFailureReceiptSnapshot(r, issue, base, func(snapshot *dispatch.WorkflowSnapshot) {
		if !changed.Load() {
			return
		}
		switch change {
		case "pass":
			snapshot.Checks = slices.Clone(snapshot.Checks)
			snapshot.Checks[0].Checks = slices.Clone(snapshot.Checks[0].Checks)
			snapshot.Checks[0].Checks[0].State = "yes"
			snapshot.Checks[0].Checks[0].Reason = "pass"
		case "attempt":
			snapshot.Tasks = slices.Clone(snapshot.Tasks)
			snapshot.Attempts = slices.Clone(snapshot.Attempts)
			for i := range snapshot.Tasks {
				if snapshot.Tasks[i].Attempt == attempt {
					snapshot.Tasks[i].Attempt = nextAttempt
				}
			}
			for i := range snapshot.Attempts {
				if snapshot.Attempts[i].ID == attempt {
					next := snapshot.Attempts[i]
					snapshot.Attempts[i].Current = false
					next.ID, next.Launches = nextAttempt, nil
					snapshot.Attempts = append(snapshot.Attempts, next)
					break
				}
			}
		}
	})

	target, err := url.Parse(sessions.listener.url)
	if err != nil {
		t.Fatal(err)
	}
	reached, release := make(chan struct{}), make(chan struct{})
	var pause, resume sync.Once
	defer resume.Do(func() { close(release) })
	forward := httputil.NewSingleHostReverseProxy(target)
	proxy := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, req *http.Request) {
		if req.Method == http.MethodPost && req.URL.Path == "/v1/messages/publish" {
			body, err := io.ReadAll(req.Body)
			if err != nil {
				http.Error(w, err.Error(), http.StatusBadRequest)
				return
			}
			req.Body = io.NopCloser(strings.NewReader(string(body)))
			first := false
			if strings.Contains(string(body), "The CI job for check") {
				pause.Do(func() { first = true })
			}
			if first {
				reply := httptest.NewRecorder()
				forward.ServeHTTP(reply, req)
				if reply.Code != http.StatusOK {
					t.Errorf("the first CI publication was not accepted: %d %s", reply.Code, reply.Body.String())
				}
				close(reached)
				select {
				case <-release:
				case <-req.Context().Done():
					return
				}
				for name, values := range reply.Header() {
					w.Header()[name] = values
				}
				w.WriteHeader(reply.Code)
				_, _ = w.Write(reply.Body.Bytes())
				return
			}
		}
		forward.ServeHTTP(w, req)
	}))
	t.Cleanup(proxy.Close)
	r.cfg.EnvoyURL = proxy.URL
	r.boot()
	setHead(reloadFailureHead)
	event := publishCIFailureReceipt(r, issue, reloadFailureHead)
	select {
	case <-reached:
	case <-time.After(15 * time.Second):
		t.Fatalf("the first send did not reach Envoy:\n%s", r.logs.String())
	}
	requireCIFailureReceiptCount(t, r, sessions, checker, 1)
	releaseCIFailureClaim(t, sessions, checker)
	switch change {
	case "successor", "pass":
		recordCIFailureSuccessor(t, r, launch, replacement.session)
	case "attempt":
		if err := r.st.EndUnstartedTaskLaunch(t.Context(), launch); err != nil {
			t.Fatal(err)
		}
		id := launch.TaskLaunch
		id.Attempt = nextAttempt
		latest, err := r.st.ReserveTaskLaunch(t.Context(), id, launch.TeamRun, role)
		if err != nil {
			t.Fatal(err)
		}
		if err := r.st.RecordTaskSession(t.Context(), latest, replacement.session); err != nil {
			t.Fatal(err)
		}
	}
	registerCheckFailureSession(t, sessions.listener, replacement, string(role))
	lookup := notify.New(sessions.listener.url, "")
	if holder, err := lookup.RoleHolder(t.Context(), string(role)); err != nil || holder.Session != replacement.session || holder.State != notify.StateLive {
		t.Fatalf("the replacement does not hold the live claim: %+v (%v)", holder, err)
	}
	changed.Store(true)
	resume.Do(func() { close(release) })
	if change != "role holder" {
		waitCIFailureRows(t, r, issue, reloadFailureHead, 0)
		requireCIFailureReceiptCount(t, r, sessions, checker, 1)
		requireCIFailureReceiptCount(t, r, sessions, replacement, 0)
		return
	}
	waitCIFailureAttempt(t, r, issue, false)
	r.restart(func() {
		releaseCIFailureClaim(t, sessions, replacement)
		registerCheckFailureSession(t, sessions.listener, checker, string(role))
	})
	r.publish(event)
	publishCIFailureReceipt(r, issue, reloadFailureHead)
	waitCIFailureRows(t, r, issue, reloadFailureHead, 0)
	requireCIFailureReceipts(t, checker, replacement, reloadFailureHead, "")
}

func TestALaunchedFixWithoutAPullDoesNotTakeTheCheckerNotice(t *testing.T) {
	t.Parallel()
	for _, reverse := range []bool{false, true} {
		t.Run(fmt.Sprintf("reverse plan order=%t", reverse), func(t *testing.T) {
			r, issue, sessions := newCIFailureReceiptRig(t)
			checker := checkFailureSession(t, sessions, "ci-deliver-"+r.project, issue, "tester")
			worker := checkFailureSession(t, sessions, "ci-foreign-"+r.project, issue, "implementer")
			role := ciFailureClaim(t, r, issue, claim.RoleImplementer)
			base := ciFailureReceiptSnapshot(t, r, issue, "")
			other := dispatch.WorkflowPull{Repository: liveRepo, Number: reloadFailurePull + 1, Head: reloadFailureOtherHead, State: "open"}
			foreign := dispatch.WorkflowTask{ID: "foreign", Role: "implementer", Merges: new(true)}
			key := issue + "/plan-md#foreign@1"
			source := checkFailureReport(foreign, "00000000-0000-4000-8000-000000000003", other)
			source.TaskKey = key
			fix := dispatch.WorkflowAttempt{ID: "00000000-0000-4000-8000-000000000004", Task: foreign.ID,
				TaskKey: key, Current: true, Definition: foreign, Launches: []dispatch.WorkflowLaunch{
					{Number: 1, Session: worker.session, Placement: &report.Placement{Repository: liveRepo}},
				}}
			recordCIFailureReceiptLaunch(t, r, issue, key, fix.ID, role, worker.session)
			base.PullRequests = append(base.PullRequests, other)
			base.Plan.Tasks = append(base.Plan.Tasks, foreign)
			base.Tasks = append(base.Tasks, dispatch.WorkflowTaskSlot{ID: foreign.ID, Key: key, Role: foreign.Role, Attempt: fix.ID})
			if reverse {
				slices.Reverse(base.Plan.Tasks)
				slices.Reverse(base.Tasks)
			}
			base.Attempts = []dispatch.WorkflowAttempt{source, fix}
			base.FailureRounds = []dispatch.WorkflowFailureRound{{ID: "foreign-round"}}
			base.CIFailures = []dispatch.WorkflowCIFailure{{Check: reloadFailureCheck, Repository: other.Repository,
				Head: other.Head, Round: "foreign-round", Source: source.ID, Fix: fix.ID}}
			setHead := serveCIFailureReceiptSnapshot(r, issue, base)
			held := &outboxHold{}
			held.hold(issue, record.OutboxKindRoleMessage)
			r.boot(func(o *overrides) { o.holdOutbox = held.holds })
			setHead(reloadFailureHead)
			event := publishCIFailureReceipt(r, issue, reloadFailureHead)
			testwait.WithinPolling(t, 15*time.Second, testwait.Poll, "the daemon to queue the notice", func() bool {
				return ciFailureReceiptRows(t, r, issue, "") == 1
			})
			r.restart(nil)
			r.publish(event)
			publishCIFailureReceipt(r, issue, reloadFailureHead)
			requireCIFailureReceipts(t, checker, worker, reloadFailureHead, "")
		})
	}
}

func TestAnOldHeadNoticeDoesNotReachOrDelayItsReturningChecker(t *testing.T) {
	t.Parallel()
	for _, backingOff := range []bool{false, true} {
		t.Run(fmt.Sprintf("old notice backing off=%t", backingOff), func(t *testing.T) {
			r, issue, sessions := newCIFailureReceiptRig(t)
			checker := checkFailureSession(t, sessions, "ci-current-"+r.project, issue, "tester")
			other := checkFailureSession(t, sessions, "ci-other-"+r.project, issue, "implementer")
			role := ciFailureClaim(t, r, issue, claim.RoleTester)
			setHead := serveCIFailureReceiptSnapshot(r, issue, ciFailureReceiptSnapshot(t, r, issue, ""))
			r.boot()
			releaseCIFailureClaim(t, sessions, checker)
			lookup := notify.New(sessions.listener.url, "")
			if holder, err := lookup.RoleHolder(t.Context(), string(role)); err != nil || holder.Session != "" {
				t.Fatalf("checker role after release = %+v (%v), want no holder", holder, err)
			}
			setHead(reloadFailureHead)
			old := publishCIFailureReceipt(r, issue, reloadFailureHead)
			testwait.WithinPolling(t, 15*time.Second, testwait.Poll, "the old notice to wait without publishing", func() bool {
				return ciFailureReceiptRows(t, r, issue, ` and attempts > 0 and lease_token = '' and first_publish is null
					and refusals = 0 and last_error like '%no live session holds the role%'`) == 1
			})
			r.restart(func() {
				if backingOff {
					tag, err := r.st.Pool().Exec(t.Context(), `update outbox set next_at = now() + interval '1 hour'
						where issue = $1 and kind = 'role_message' and strpos(payload->>'body', $2) > 0`,
						issue, reloadFailureHead)
					if err != nil || tag.RowsAffected() != 1 {
						t.Fatalf("set the first notice's retry time: %v (%v)", tag, err)
					}
				}
				setHead(reloadFailureOtherHead)
				registerCheckFailureSession(t, sessions.listener, checker, string(role))
			})
			r.publish(old)
			publishCIFailureReceipt(r, issue, reloadFailureOtherHead)
			if backingOff {
				testwait.WithinPolling(t, 10*time.Second, testwait.Poll, "the new notice to pass the old row in backoff", func() bool {
					return checker.framesOf(ciFailureSummary(reloadFailureOtherHead)) == 1
				})
				r.restart(func() {
					_, err := r.st.Pool().Exec(t.Context(), `update outbox set next_at = now(),
						lease_until = case when lease_until > now() then now() else lease_until end
						where issue = $1 and kind = 'role_message' and strpos(payload->>'body', $2) > 0`,
						issue, reloadFailureHead)
					if err != nil {
						t.Fatal(err)
					}
				})
			}
			waitCIFailureRows(t, r, issue, reloadFailureHead, 0)
			requireCIFailureReceipts(t, checker, other, reloadFailureOtherHead, reloadFailureHead)
		})
	}
}

func TestACIFailureFollowsTheSameAttemptsSuccessorLaunch(t *testing.T) {
	t.Parallel()
	r, issue, sessions := newCIFailureReceiptRig(t)
	old := checkFailureSession(t, sessions, "ci-old-"+r.project, issue, "tester")
	next := sessions.startController("ci-next-"+r.project, true)
	role := ciFailureClaim(t, r, issue, claim.RoleTester)
	attempt := "00000000-0000-4000-8000-000000000002"
	launch := recordCIFailureReceiptLaunch(t, r, issue, issue+"/plan-md#tester-1@1", attempt, role, old.session)
	setHead := serveCIFailureReceiptSnapshot(r, issue, ciFailureReceiptSnapshot(t, r, issue, "tester"))
	held := &outboxHold{}
	held.hold(issue, record.OutboxKindRoleMessage)
	r.boot(func(o *overrides) { o.holdOutbox = held.holds })
	setHead(reloadFailureHead)
	publishCIFailureReceipt(r, issue, reloadFailureHead)
	waitCIFailureRows(t, r, issue, reloadFailureHead, 1)
	r.restart(func() {
		recordCIFailureSuccessor(t, r, launch, next.session)
		releaseCIFailureClaim(t, sessions, old)
		registerCheckFailureSession(t, sessions.listener, next, string(role))
	})
	waitCIFailureRows(t, r, issue, reloadFailureHead, 0)
	requireCIFailureReceipts(t, next, old, reloadFailureHead, "")
}

func TestACIFailureFollowsAReplacementAttemptBeforeFirstSend(t *testing.T) {
	t.Parallel()
	r, issue, sessions := newCIFailureReceiptRig(t)
	old := checkFailureSession(t, sessions, "ci-queued-"+r.project, issue, "tester")
	next := sessions.startController("ci-next-attempt-"+r.project, true)
	role := ciFailureClaim(t, r, issue, claim.RoleTester)
	initial := ciFailureReceiptSnapshot(t, r, issue, "tester")
	attempt := initial.Attempts[0]
	launch := recordCIFailureReceiptLaunch(t, r, issue, attempt.TaskKey, attempt.ID, role, old.session)
	current := ciFailureReceiptSnapshot(t, r, issue, "tester")
	const nextAttempt = "00000000-0000-4000-8000-000000000093"
	current.Attempts[0].ID = nextAttempt
	for i := range current.Tasks {
		if current.Tasks[i].Attempt == attempt.ID {
			current.Tasks[i].Attempt = nextAttempt
		}
	}
	var replaced atomic.Bool
	setHead := serveCIFailureReceiptSnapshot(r, issue, initial, func(snapshot *dispatch.WorkflowSnapshot) {
		if replaced.Load() {
			snapshot.Tasks, snapshot.Attempts = current.Tasks, current.Attempts
		}
	})
	held := &outboxHold{}
	held.hold(issue, record.OutboxKindRoleMessage)
	r.boot(func(o *overrides) { o.holdOutbox = held.holds })
	setHead(reloadFailureHead)
	publishCIFailureReceipt(r, issue, reloadFailureHead)
	waitCIFailureRows(t, r, issue, reloadFailureHead, 1)

	if err := r.st.EndUnstartedTaskLaunch(t.Context(), launch); err != nil {
		t.Fatal(err)
	}
	id := launch.TaskLaunch
	id.Attempt = nextAttempt
	bound, err := r.st.ReserveTaskLaunch(t.Context(), id, launch.TeamRun, role)
	if err != nil {
		t.Fatal(err)
	}
	if err := r.st.RecordTaskSession(t.Context(), bound, next.session); err != nil {
		t.Fatal(err)
	}
	releaseCIFailureClaim(t, sessions, old)
	registerCheckFailureSession(t, sessions.listener, next, string(role))
	replaced.Store(true)
	w := &workflowRuntime{pool: r.st.Pool(), records: record.NewStore(), log: quietLogger()}
	if err := w.tellTaskCheckFailures(t.Context(), current); err != nil {
		t.Fatal(err)
	}
	if rows := ciFailureReceiptRows(t, r, issue, ""); rows != 1 ||
		ciFailureReceiptRows(t, r, issue, " and first_publish is null") != 1 {
		t.Fatalf("after the replacement reconciled, the outbox did not hold just the unsent notice (rows: %d)", rows)
	}

	held.release(issue)
	waitCIFailureRows(t, r, issue, reloadFailureHead, 0)
	requireCIFailureReceiptCount(t, r, sessions, old, 0)
	requireCIFailureReceiptCount(t, r, sessions, next, 1)
	t.Logf("the queued attempt received %d notices and the replacement received %d",
		old.framesOf(ciFailureSummary(reloadFailureHead)), next.framesOf(ciFailureSummary(reloadFailureHead)))
}

func recordCIFailureSuccessor(t *testing.T, r *busRig, launch store.SavedTaskLaunch, session string) {
	t.Helper()
	if err := r.st.EndUnstartedTaskLaunch(t.Context(), launch); err != nil {
		t.Fatal(err)
	}
	successor := launch.TaskLaunch
	successor.Launch++
	saved, err := r.st.ReserveTaskLaunch(t.Context(), successor, launch.TeamRun, launch.Claim)
	if err != nil {
		t.Fatal(err)
	}
	if err := r.st.RecordTaskSession(t.Context(), saved, session); err != nil {
		t.Fatal(err)
	}
}

func requireCIFailureReceiptCount(t *testing.T, r *busRig, sessions *idleWakeRig, worker *idleRigController, want int) {
	t.Helper()
	awaitCIFailureObservation(t, r, sessions, worker)
	if got := worker.framesOf(ciFailureSummary(reloadFailureHead)); got != want {
		t.Errorf("session %s received %d notices, want %d", worker.session, got, want)
	}
}

func awaitCIFailureObservation(t *testing.T, r *busRig, sessions *idleWakeRig, worker *idleRigController) {
	t.Helper()
	marker := "CI notice observation " + randomSuffix(t)
	if err := notify.New(sessions.listener.url, "").Send(t.Context(), notify.Message{Target: worker.session,
		SourceSession: dispatch.DaemonSession(r.cfg.Project), Text: marker, IdempotencyKey: marker, ConnectedOnly: true}); err != nil {
		t.Fatal(err)
	}
	testwait.WithinPolling(t, 8*time.Second, testwait.Poll, "the worker to receive its observation marker", func() bool {
		return worker.framesOf(marker) == 1
	})
}

func requireCIFailureEvents(t *testing.T, r *busRig, sessions *idleWakeRig, worker *idleRigController, want ...string) {
	t.Helper()
	if mismatch := ciFailureEventsMismatch(t, r, sessions, worker, want...); mismatch != "" {
		t.Error(mismatch)
	}
}

func ciFailureEventsMismatch(t *testing.T, r *busRig, sessions *idleWakeRig, worker *idleRigController, want ...string) string {
	t.Helper()
	summary := ciFailureSummary(reloadFailureHead)
	testwait.Holds(15*time.Second, testwait.Poll, func() bool { return worker.framesOf(summary) >= len(want) })
	awaitCIFailureObservation(t, r, sessions, worker)
	got := worker.eventsOf(summary)
	slices.Sort(got)
	want = slices.Sorted(slices.Values(want))
	if slices.Equal(got, want) {
		return ""
	}
	return fmt.Sprintf("session %s received the events %q, want %q, each once", worker.session, got, want)
}

func requireOneCIFailureIdentity(t *testing.T, worker *idleRigController, want ciFailureNotice, copies int) {
	t.Helper()
	summary := ciFailureSummary(reloadFailureHead)
	worker.mu.Lock()
	var got []ciFailureNotice
	var senders [][2]string
	for _, frame := range worker.frames {
		if frame.PayloadSummary != summary {
			continue
		}
		senders = append(senders, [2]string{frame.Source, frame.SourceSession})
		var notice ciFailureNotice
		decoder := json.NewDecoder(strings.NewReader(frame.Payload))
		decoder.DisallowUnknownFields()
		if err := decoder.Decode(&notice); err != nil {
			t.Errorf("the notice %s carries the payload %q, want a CI failure's identity: %v", frame.EventID, frame.Payload, err)
		}
		got = append(got, notice)
	}
	worker.mu.Unlock()
	if len(got) != copies || slices.ContainsFunc(got, func(notice ciFailureNotice) bool { return notice != want }) {
		t.Errorf("session %s got the notices %+v, want %d copies of %+v", worker.session, got, copies, want)
		return
	}
	if slices.ContainsFunc(senders, func(sender [2]string) bool { return sender != senders[0] || sender[1] == "" }) {
		t.Errorf("session %s got the notice from the senders %q, want one sender, whose copies the reader folds", worker.session, senders)
		return
	}
	t.Logf("session %s got %d stored copies of the identity %s from %q", worker.session, copies, want.Once, senders[0])
}

func TestACIFailureSettlesWhenItsAttemptCloses(t *testing.T) {
	t.Parallel()
	r, issue, sessions := newCIFailureReceiptRig(t)
	checker := checkFailureSession(t, sessions, "ci-closed-"+r.project, issue, "tester")
	architect := checkFailureSession(t, sessions, "ci-architect-"+r.project, issue, claim.RoleArchitect)
	role := ciFailureClaim(t, r, issue, claim.RoleTester)
	attempt := "00000000-0000-4000-8000-000000000002"
	recordCIFailureReceiptLaunch(t, r, issue, issue+"/plan-md#tester-1@1", attempt, role, checker.session)
	var closed atomic.Bool
	setHead := serveCIFailureReceiptSnapshot(r, issue, ciFailureReceiptSnapshot(t, r, issue, "tester"), func(snapshot *dispatch.WorkflowSnapshot) {
		if closed.Load() {
			snapshot.Tasks = slices.Clone(snapshot.Tasks)
			for i := range snapshot.Tasks {
				if snapshot.Tasks[i].Attempt == attempt {
					snapshot.Tasks[i].ClosedAt = new(time.Time)
				}
			}
		}
	})
	held := &outboxHold{}
	held.hold(issue, record.OutboxKindRoleMessage)
	r.boot(func(o *overrides) { o.holdOutbox = held.holds })
	setHead(reloadFailureHead)
	publishCIFailureReceipt(r, issue, reloadFailureHead)
	waitCIFailureRows(t, r, issue, reloadFailureHead, 1)
	if unsent := ciFailureReceiptRows(t, r, issue, " and first_publish is null"); unsent != 1 {
		t.Fatalf("found %d unsent notices before closing the attempt, want 1", unsent)
	}
	r.restart(func() { closed.Store(true) })
	summary := ciFailureSummary(reloadFailureHead)
	testwait.WithinPolling(t, 15*time.Second, testwait.Poll, "the current CI failure to reach a recipient", func() bool {
		return architect.framesOf(summary) != 0 || checker.framesOf(summary) != 0
	})
	waitCIFailureRows(t, r, issue, reloadFailureHead, 0)
	requireCIFailureReceiptCount(t, r, sessions, checker, 0)
	requireCIFailureReceiptCount(t, r, sessions, architect, 1)
	t.Logf("without another failure event, tester=%d architect=%d", checker.framesOf(summary), architect.framesOf(summary))
}

func TestACIFailureDiscardRequiresTheCurrentLease(t *testing.T) {
	t.Parallel()
	ctx, pool, records := t.Context(), isolatedOutboxPool(t), record.NewStore()
	const issue = "LEGION-7"
	putOutboxIssue(t, pool, records, record.Issue{Key: issue, Repo: liveRepo, DefaultBranch: "main", GitHubRepo: liveRepo,
		Project: "LEGION", Tree: issue, Title: issue, Phase: phase.Testing, Generation: 1, Status: "in_progress"})
	worker := mustClaimToken(t, issue, claim.RoleTester)
	w := &workflowRuntime{pool: pool, records: records, log: quietLogger()}
	pull := dispatch.WorkflowPull{Repository: liveRepo, Number: reloadFailurePull, Head: reloadFailureHead}
	queue := func() bool {
		var queued bool
		if err := store.Transact(ctx, pool, func(ctx context.Context, tx pgx.Tx) error {
			var err error
			queued, err = w.queueTaskCheckFailure(ctx, tx, issue, pull, reloadFailureCheck, claim.RoleTester, store.SavedTaskLaunch{Claim: worker})
			return err
		}); err != nil {
			t.Fatal(err)
		}
		return queued
	}
	if !queue() {
		t.Fatal("the first notice did not queue")
	}
	var id int64
	if err := pool.QueryRow(ctx, `select id from outbox where issue = $1 and kind = 'role_message'`, issue).Scan(&id); err != nil {
		t.Fatal(err)
	}
	claimAt := func(at time.Time) record.OutboxRow {
		var row record.OutboxRow
		if err := store.Transact(ctx, pool, func(ctx context.Context, tx pgx.Tx) error {
			var found bool
			var err error
			row, found, err = records.ClaimRow(ctx, tx, id, at, time.Minute)
			if err == nil && !found {
				return fmt.Errorf("outbox row %d was not leased", id)
			}
			return err
		}); err != nil {
			t.Fatal(err)
		}
		return row
	}
	now := time.Now()
	stale, current := claimAt(now), claimAt(now.Add(2*time.Minute))
	if stale.LeaseToken == current.LeaseToken {
		t.Fatal("the expired lease was not replaced")
	}
	check := record.TaskCheckFailure{Repository: pull.Repository, Pull: pull.Number, Head: pull.Head, Check: reloadFailureCheck}
	r := &outbox{pool: pool, records: records, log: quietLogger(), now: time.Now}
	if err := r.finish(ctx, stale, discardTaskCheckFailure(stale, string(worker), check)); !errors.Is(err, record.ErrOutboxLeaseLost) {
		t.Errorf("discard under the expired lease = %v, want a lost lease", err)
	}
	if queue() {
		t.Fatal("discard under the expired lease released the current row's reservation")
	}
	if err := r.finish(ctx, current, discardTaskCheckFailure(current, string(worker), check)); err != nil {
		t.Fatal(err)
	}
	if !queue() {
		t.Fatal("discard under the current lease kept the reservation")
	}
}

func TestAnUnsentCIFailureIsToldIfItsHeadReturns(t *testing.T) {
	t.Parallel()
	r, issue, sessions := newCIFailureReceiptRig(t)
	checker := checkFailureSession(t, sessions, "ci-return-"+r.project, issue, "tester")
	other := checkFailureSession(t, sessions, "ci-other-"+r.project, issue, "implementer")
	setHead := serveCIFailureReceiptSnapshot(r, issue, ciFailureReceiptSnapshot(t, r, issue, ""))
	held := &outboxHold{}
	held.hold(issue, record.OutboxKindRoleMessage)
	r.boot(func(o *overrides) { o.holdOutbox = held.holds })
	setHead(reloadFailureHead)
	publishCIFailureReceipt(r, issue, reloadFailureHead)
	waitCIFailureRows(t, r, issue, reloadFailureHead, 1)
	r.restart(func() { setHead(reloadFailureOtherHead) })
	waitCIFailureRows(t, r, issue, reloadFailureHead, 0)
	if got := checker.framesOf(ciFailureSummary(reloadFailureHead)); got != 0 {
		t.Fatalf("the stale row settled after sending %d copies", got)
	}
	setHead(reloadFailureHead)
	publishCIFailureReceipt(r, issue, reloadFailureHead)
	requireCIFailureReceipts(t, checker, other, reloadFailureHead, "")
	waitCIFailureRows(t, r, issue, reloadFailureHead, 0)
}

func TestALegacyCIFailureRowSettlesBeforeRoutingAgain(t *testing.T) {
	t.Parallel()
	for _, fresh := range []bool{true, false} {
		t.Run(fmt.Sprintf("fresh=%t", fresh), func(t *testing.T) {
			r, issue, sessions := newCIFailureReceiptRig(t)
			checker := checkFailureSession(t, sessions, "ci-legacy-"+r.project, issue, "tester")
			other := sessions.startController("ci-legacy-other-"+r.project, true)
			role := ciFailureClaim(t, r, issue, claim.RoleTester)
			attempt := "00000000-0000-4000-8000-000000000002"
			recordCIFailureReceiptLaunch(t, r, issue, issue+"/plan-md#tester-1@1", attempt, role, checker.session)
			setHead := serveCIFailureReceiptSnapshot(r, issue, ciFailureReceiptSnapshot(t, r, issue, "tester"))
			held := &outboxHold{}
			held.hold(issue, record.OutboxKindRoleMessage)
			r.boot(func(o *overrides) { o.holdOutbox = held.holds })
			setHead(reloadFailureHead)
			publishCIFailureReceipt(r, issue, reloadFailureHead)
			waitCIFailureRows(t, r, issue, reloadFailureHead, 1)
			var legacyID int64
			if err := r.st.Pool().QueryRow(t.Context(), `update outbox set task_check_failure = null
				where issue = $1 and kind = 'role_message' and strpos(payload->>'body', $2) > 0 returning id`,
				issue, reloadFailureHead).Scan(&legacyID); err != nil {
				t.Fatal(err)
			}
			r.restart(func() {
				if !fresh {
					setHead(reloadFailureOtherHead)
				}
				releaseCIFailureClaim(t, sessions, checker)
				registerCheckFailureSession(t, sessions.listener, other, string(role))
			})
			if fresh {
				testwait.WithinPolling(t, 12*time.Second, testwait.Poll, "the legacy row to wait for A's role", func() bool {
					return ciFailureReceiptRows(t, r, issue, " and lease_token = '' and last_error like '%to hold % again%'") == 1
				})
				requireCIFailureReceiptCount(t, r, sessions, checker, 0)
				requireCIFailureReceiptCount(t, r, sessions, other, 0)
				releaseCIFailureClaim(t, sessions, other)
				registerCheckFailureSession(t, sessions.listener, checker, string(role))
			}
			testwait.WithinPolling(t, 15*time.Second, testwait.Poll, "the legacy row to settle", func() bool {
				var exists bool
				if err := r.st.Pool().QueryRow(t.Context(), `select exists(select 1 from outbox where id = $1)`, legacyID).Scan(&exists); err != nil {
					t.Fatal(err)
				}
				return !exists
			})
			if fresh {
				waitCIFailureRows(t, r, issue, reloadFailureHead, 0)
				requireCIFailureReceipts(t, checker, other, reloadFailureHead, "")
			} else {
				releaseCIFailureClaim(t, sessions, other)
				registerCheckFailureSession(t, sessions.listener, checker, string(role))
				publishCIFailureReceipt(r, issue, reloadFailureOtherHead)
				requireCIFailureReceipts(t, checker, other, reloadFailureOtherHead, reloadFailureHead)
			}
		})
	}
}

func TestAnAcceptedLegacyCIFailureIsHeardOnceAfterRestart(t *testing.T) {
	t.Parallel()
	for _, lost := range []bool{false, true} {
		t.Run(fmt.Sprintf("reply lost=%t", lost), func(t *testing.T) {
			r, issue, sessions := newCIFailureReceiptRig(t)
			worker := checkFailureSession(t, sessions, "ci-legacy-accepted-"+r.project, issue, "tester")
			role := ciFailureClaim(t, r, issue, claim.RoleTester)
			attempt := "00000000-0000-4000-8000-000000000002"
			recordCIFailureReceiptLaunch(t, r, issue, issue+"/plan-md#tester-1@1", attempt, role, worker.session)
			setHead := serveCIFailureReceiptSnapshot(r, issue, ciFailureReceiptSnapshot(t, r, issue, "tester"))
			held := &outboxHold{}
			held.hold(issue, record.OutboxKindRoleMessage)
			r.boot(func(o *overrides) { o.holdOutbox = held.holds })
			setHead(reloadFailureHead)
			publishCIFailureReceipt(r, issue, reloadFailureHead)
			waitCIFailureRows(t, r, issue, reloadFailureHead, 1)
			var id int64
			var created time.Time
			var message string
			if err := r.st.Pool().QueryRow(t.Context(), `update outbox set task_check_failure = null
				where issue = $1 and kind = 'role_message' and strpos(payload->>'body', $2) > 0 returning id, created_at, payload->>'body'`,
				issue, reloadFailureHead).Scan(&id, &created, &message); err != nil {
				t.Fatal(err)
			}
			key := record.OutboxPublishKey(id, created)
			body, err := json.Marshal(message)
			if err != nil {
				t.Fatal(err)
			}
			first, err := json.Marshal(record.FirstPublish{Message: message, Payload: string(body), DedupeKey: key})
			if err != nil {
				t.Fatal(err)
			}
			if _, err := r.st.Pool().Exec(t.Context(), `update outbox set first_publish = $2::jsonb, attempts = 1 where id = $1`, id, first); err != nil {
				t.Fatal(err)
			}
			target, err := url.Parse(sessions.listener.url)
			if err != nil {
				t.Fatal(err)
			}
			forward := httputil.NewSingleHostReverseProxy(target)
			accepted := make(chan int, 1)
			proxy := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, req *http.Request) {
				reply := httptest.NewRecorder()
				forward.ServeHTTP(reply, req)
				accepted <- reply.Code
				if lost {
					http.Error(w, "accepted reply was lost", http.StatusBadGateway)
					return
				}
				w.WriteHeader(reply.Code)
				_, _ = w.Write(reply.Body.Bytes())
			}))
			defer proxy.Close()
			from := dispatch.DaemonSession(r.cfg.Project)
			publisher := notify.NewWithTransport(proxy.URL, http.DefaultTransport, from)
			_, err = publisher.Publish(t.Context(), notify.RoleTopicPrefix+string(role), message, message, key)
			if (err != nil) != lost {
				t.Fatalf("older publish returned %v, want a lost reply=%t", err, lost)
			}
			if status := testwait.Receive(t, "Envoy to accept the older publish", accepted); status != http.StatusOK {
				t.Fatalf("Envoy answered %d to the older publish, want 200", status)
			}
			requireCIFailureReceiptCount(t, r, sessions, worker, 1)
			r.restart(nil)
			waitCIFailureRows(t, r, issue, reloadFailureHead, 0)
			requireCIFailureReceiptCount(t, r, sessions, worker, 1)
		})
	}
}

func TestACIFailureReplaysAnAcceptedSendWhoseReplyWasLost(t *testing.T) {
	t.Parallel()
	testCIFailureAfterLostReply(t, ciFailureLostReplyCase{forwarded: true, restart: true})
}

func TestACIFailureReachesASuccessorAfterAnAcceptedReplyWasLost(t *testing.T) {
	t.Parallel()
	testCIFailureAfterLostReply(t, ciFailureLostReplyCase{forwarded: true, end: true})
}

func TestACIFailureEventCheckTellsASecondStoredNoticeFromAReplay(t *testing.T) {
	t.Parallel()
	r, issue, sessions := newCIFailureReceiptRig(t)
	role := ciFailureClaim(t, r, issue, claim.RoleTester)
	former := sessions.startController("ci-control-former-"+r.project, false)
	registerCheckFailureSession(t, sessions.listener, former, string(role))
	next := sessions.startController("ci-control-next-"+r.project, true)
	message := workflow.CheckFailureMessage(issue, liveRepo, reloadFailurePull, reloadFailureCheck, reloadFailureHead)
	publish := func(key, holder string, duplicate bool) string {
		t.Helper()
		status, body := sessions.listener.call("/v1/messages/publish", map[string]any{
			"topic": notify.RoleTopicPrefix + string(role), "message": message, "dedupe_key": key, "keep": false, "handoff": false})
		var answer struct {
			EventID   string `json:"event_id"`
			Holder    string `json:"holder"`
			Duplicate bool   `json:"duplicate"`
		}
		if status != http.StatusOK || json.Unmarshal([]byte(body), &answer) != nil || answer.Holder != holder || answer.EventID == "" || answer.Duplicate != duplicate {
			t.Fatalf("publish under %s = %d %s, want an answer for %s with duplicate=%t", key, status, body, holder, duplicate)
		}
		return answer.EventID
	}
	first := publish("task-ci:control-first-"+r.project, former.session, false)
	releaseCIFailureClaim(t, sessions, former)
	former.end()
	registerCheckFailureSession(t, sessions.listener, next, string(role))
	second := publish("task-ci:control-second-"+r.project, next.session, false)
	if first == second {
		t.Fatalf("two keys stored one event %s", first)
	}
	if mismatch := ciFailureEventsMismatch(t, r, sessions, next, first, second); mismatch != "" {
		t.Fatalf("the successor did not get the kept copy and the second send each once: %s", mismatch)
	}
	publish("task-ci:control-second-"+r.project, next.session, true)
	if mismatch := ciFailureEventsMismatch(t, r, sessions, next, first, second); mismatch != "" {
		t.Fatalf("a replay under the second key reached the worker again: %s", mismatch)
	}
	planted := publish("task-ci:control-planted-"+r.project, next.session, false)
	mismatch := ciFailureEventsMismatch(t, r, sessions, next, first, second)
	if mismatch == "" || !strings.Contains(mismatch, planted) {
		t.Fatalf("a third stored notice %s passed the event check: %q", planted, mismatch)
	}
	t.Logf("the event check caught the planted notice: %s", mismatch)
}

func TestACIFailureWithALostReplyWhenTheTaskReturnsToItsFirstAgent(t *testing.T) {
	t.Parallel()
	for _, tc := range []struct {
		name      string
		forwarded bool
		newHead   bool
	}{
		{name: "accepted before reply was lost", forwarded: true},
		{name: "request never reached Envoy"},
		{name: "the returned task has a failure at a new head", forwarded: true, newHead: true},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			r, issue, sessions := newCIFailureReceiptRig(t)
			const agent = "named-checker"
			role, err := claim.AgentToken(r.project, issue, agent)
			if err != nil {
				t.Fatal(err)
			}
			const successor = "other-checker"
			successorRole, err := claim.AgentToken(r.project, issue, successor)
			if err != nil {
				t.Fatal(err)
			}
			a := sessions.startController("ci-return-a-"+r.project, true)
			b := sessions.startController("ci-return-b-"+r.project, true)
			generic := checkFailureSession(t, sessions, "ci-return-generic-"+r.project, issue, claim.RoleTester)
			registerCheckFailureSession(t, sessions.listener, a, string(role))
			b.beat(nil)
			base := ciFailureReceiptSnapshot(t, r, issue, "tester")
			base.Plan.Tasks[1].Agent, base.Attempts[0].Definition.Agent = agent, agent
			attempt := base.Attempts[0]
			first := recordCIFailureReceiptLaunch(t, r, issue, attempt.TaskKey, attempt.ID, role, a.session)
			beforeFailure := base
			beforeFailure.Checks = nil
			placement := &report.Placement{Workspace: "issue", PlaceKey: issue, Repository: liveRepo,
				PullRequest: reloadFailurePull, Revision: reloadFailureHead}
			aFirstBrief, err := renderTaskLaunchBrief(beforeFailure, attempt, first, report.Confirmation{Placement: placement}, taskTextOptions{})
			if err != nil {
				t.Fatal(err)
			}
			summary := ciFailureSummary(reloadFailureHead)
			aInitial := strings.Count(aFirstBrief, summary)
			if aInitial != 0 {
				t.Fatalf("A's instructions before the failure mentioned it %d times", aInitial)
			}

			setHead := serveCIFailureReceiptSnapshot(r, issue, base)
			target, err := url.Parse(sessions.listener.url)
			if err != nil {
				t.Fatal(err)
			}
			forward := httputil.NewSingleHostReverseProxy(target)
			firstStatus := make(chan int, 1)
			releaseReply := make(chan struct{})
			release := sync.OnceFunc(func() { close(releaseReply) })
			defer release()
			var captured, holdRetry atomic.Bool
			proxy := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, req *http.Request) {
				if req.Method != http.MethodPost || req.URL.Path != "/v1/messages/publish" {
					forward.ServeHTTP(w, req)
					return
				}
				raw, err := io.ReadAll(req.Body)
				if err != nil {
					http.Error(w, err.Error(), http.StatusBadRequest)
					return
				}
				req.Body = io.NopCloser(strings.NewReader(string(raw)))
				var send struct {
					Message string `json:"message"`
				}
				if json.Unmarshal(raw, &send) != nil || !strings.HasPrefix(send.Message, summary) ||
					!captured.CompareAndSwap(false, true) {
					forward.ServeHTTP(w, req)
					return
				}
				status := 0
				if tc.forwarded {
					reply := httptest.NewRecorder()
					forward.ServeHTTP(reply, req)
					status = reply.Code
				}
				firstStatus <- status
				select {
				case <-releaseReply:
					http.Error(w, "no reply from Envoy", http.StatusBadGateway)
				case <-req.Context().Done():
				}
			}))
			t.Cleanup(proxy.Close)
			r.cfg.EnvoyURL = proxy.URL
			r.boot(func(o *overrides) {
				o.holdOutbox = func(row record.OutboxRow) bool {
					return holdRetry.Load() && row.Issue == issue && row.TaskCheckFailure != nil
				}
			})
			setHead(reloadFailureHead)
			publishCIFailureReceipt(r, issue, reloadFailureHead)
			wantFirstStatus, wantA := 0, 0
			if tc.forwarded {
				wantFirstStatus, wantA = http.StatusOK, 1
			}
			if got := testwait.Receive(t, "Envoy's first response status at the proxy", firstStatus); got != wantFirstStatus {
				t.Fatalf("first response status = %d, want %d", got, wantFirstStatus)
			}
			readers := []*idleRigController{a, b, generic}
			publisher := notify.New(sessions.listener.url, dispatch.DaemonSession(r.cfg.Project))
			assertCIFailureChoiceReceipts(t, publisher, summary, readers, []int{wantA, 0, 0})

			releaseCIFailureClaim(t, sessions, a)
			a.beat(nil)
			bView := beforeFailure
			if tc.forwarded {
				bView = base
			}
			bView.Attempts = slices.Clone(bView.Attempts)
			bView.Attempts[0].Definition.Agent = successor
			bBrief := launchCIFailureBriefAs(t, r, bView, first, successorRole, b.session, false)
			second, found, err := r.st.LatestTaskLaunch(t.Context(), issue, first.Task, first.Attempt)
			if err != nil || !found || second.Launch != 2 || second.Session != b.session || second.BindingID == first.BindingID {
				t.Fatalf("launch 2 = %+v, found %t, error %v", second, found, err)
			}
			registerCheckFailureSession(t, sessions.listener, b, string(role))
			registerCheckFailureSession(t, sessions.listener, b, string(successorRole))
			if !tc.forwarded {
				tag, err := r.st.Pool().Exec(t.Context(), `update task_agent_launches set execution_ended_at = now()
					where binding_id = $1::uuid and ended_at is not null`, first.BindingID)
				if err != nil || tag.RowsAffected() != 1 {
					t.Fatalf("record launch 1's execution end: %v (%v)", tag, err)
				}
			}
			holdRetry.Store(true)
			release()
			testwait.WithinPolling(t, 10*time.Second, testwait.Poll, "the lost reply to be recorded", func() bool {
				return ciFailureReceiptRows(t, r, issue, " and attempts > 0 and lease_token = ''") == 1
			})
			r.restart(nil)
			t.Log("the daemon restarted between launch 2 on B and launch 3 on A")
			wantBBrief := wantA
			wantBEnvoy := 1 - wantBBrief
			if got := strings.Count(bBrief, summary); got != wantBBrief {
				t.Fatalf("B's launch 2 instructions named the failure %d times, want %d", got, wantBBrief)
			}
			if tc.forwarded {
				testwait.WithinPolling(t, 10*time.Second, testwait.Poll, "the saved send to wait for A while B holds the role", func() bool {
					if ciFailureReceiptRows(t, r, issue, "") == 0 {
						t.Fatal("the saved send settled while B held the role and A's execution end was unconfirmed")
					}
					return ciFailureReceiptRows(t, r, issue, " and lease_token = '' and last_error like '%to hold % again%'") == 1
				})
			} else {
				waitCIFailureRows(t, r, issue, reloadFailureHead, 0)
			}
			assertCIFailureChoiceReceipts(t, publisher, summary, readers, []int{wantA, wantBEnvoy, 0})

			releaseCIFailureClaim(t, sessions, b)
			b.beat(nil)
			aReturnBrief := launchCIFailureBriefAs(t, r, base, second, role, a.session, false)
			third, found, err := r.st.LatestTaskLaunch(t.Context(), issue, first.Task, first.Attempt)
			if err != nil || !found || third.Launch != 3 || third.Session != a.session || third.BindingID == second.BindingID {
				t.Fatalf("launch 3 = %+v, found %t, error %v", third, found, err)
			}
			registerCheckFailureSession(t, sessions.listener, a, string(role))
			waitCIFailureRows(t, r, issue, reloadFailureHead, 0)
			w := &workflowRuntime{pool: r.st.Pool(), records: r.records, log: quietLogger()}
			if err := w.tellTaskCheckFailures(t.Context(), base); err != nil {
				t.Fatal(err)
			}
			if pending := ciFailureReceiptRows(t, r, issue, ""); pending != 0 {
				t.Errorf("rereading the same failure after launch 3 queued %d notices, want 0", pending)
			}
			assertCIFailureChoiceReceipts(t, publisher, summary, readers, []int{wantA, wantBEnvoy, 0})
			aReturned := strings.Count(aReturnBrief, summary)
			t.Logf("original check at original head: A launch 1 instructions=%d, A launch 3 instructions=%d, A Envoy=%d; B instructions=%d, B Envoy=%d; generic instructions=0, generic Envoy=%d",
				aInitial, aReturned, a.framesOf(summary), strings.Count(bBrief, summary), b.framesOf(summary), generic.framesOf(summary))
			if aReturned != 1 {
				t.Errorf("A's launch 3 instructions named the standing failure %d times, want 1", aReturned)
			}
			if tc.newHead {
				setHead(reloadFailureOtherHead)
				publishCIFailureReceipt(r, issue, reloadFailureOtherHead)
				newSummary := ciFailureSummary(reloadFailureOtherHead)
				if strings.Contains(aReturnBrief, newSummary) || strings.Contains(bBrief, newSummary) {
					t.Error("the new head was named in task instructions read before the head changed")
				}
				testwait.WithinPolling(t, 10*time.Second, testwait.Poll, "A to receive the notice at the new head", func() bool {
					return a.framesOf(newSummary) > 0
				})
				waitCIFailureRows(t, r, issue, reloadFailureOtherHead, 0)
				assertCIFailureChoiceReceipts(t, publisher, newSummary, readers, []int{1, 0, 0})
				t.Logf("new head: A instructions=%d, A Envoy=%d; B instructions=%d, B Envoy=%d; generic instructions=0, generic Envoy=%d",
					strings.Count(aReturnBrief, newSummary), a.framesOf(newSummary), strings.Count(bBrief, newSummary), b.framesOf(newSummary), generic.framesOf(newSummary))
			}
		})
	}
}

func TestACIFailureUsesTheExactCommandBrief(t *testing.T) {
	for _, tc := range []struct {
		name, brief, mismatch, whileUnread, replay string
		unread, unavailable, legacyReadback        bool
		wantNotices                                int
	}{
		{name: "omitted before the check failed", wantNotices: 1},
		{name: "the worker read the matching brief", brief: "build"},
		{name: "the worker has not read the matching brief", brief: "build", unread: true},
		{name: "ordinary role messages pass the unread brief in order", brief: "build", unread: true, whileUnread: "role"},
		{name: "another failed check passes the unread brief", brief: "build", unread: true, whileUnread: "check", wantNotices: 1},
		{name: "the unread launch ends before the next worker receives its notice", brief: "build", unread: true, whileUnread: "successor", wantNotices: 1},
		{name: "the failed check passes while the brief is unread", brief: "build", unread: true, whileUnread: "green"},
		{name: "another check in the unread brief", brief: "lint", unread: true, wantNotices: 1},
		{name: "another launch", brief: "build", mismatch: "launch", wantNotices: 1},
		{name: "another binding", brief: "build", mismatch: "binding", wantNotices: 1},
		{name: "older Dispatch omits stored text", brief: "legacy", wantNotices: 1},
		{name: "older Dispatch omits a confirmed read brief", brief: "build", legacyReadback: true},
		{name: "older Dispatch omits a confirmed unread brief", brief: "build", legacyReadback: true, unread: true},
		{name: "older Dispatch omits a brief naming another check", brief: "lint", legacyReadback: true, wantNotices: 1},
		{name: "Dispatch cannot read the brief", brief: "build", unavailable: true},
		{name: "a retired session gives way to a successor in the same process", replay: "session", wantNotices: 1},
		{name: "a retired session gives way to a read brief in the same process", replay: "session", brief: "build"},
		{name: "a legacy role replay checks the successor brief", replay: "role", brief: "build"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			ctx := t.Context()
			st := taskCustodyTestStore(t)
			r := newIssueRig(t)
			r.sup.store, r.sup.deps.Store = st, st
			r.sup.deps.TaskByCommand = func(c supervise.Claim) bool { return supervise.TaskByCommand(c, true, true) }
			life, err := st.OpenTreeLifecycle(ctx, r.project, custodyTestIssue, treelifecycle.AuthorityWorkflow)
			if err != nil {
				t.Fatal(err)
			}
			token, m, _ := readyExecutionWorker(t, r, life.Epoch, "ci-command")
			c := m.Claim()
			const task = "build"
			take, err := st.ReserveTaskTake(ctx, custodyTestIssue, task, 1)
			if err != nil {
				t.Fatal(err)
			}
			if err := st.RecordTaskTake(ctx, take, custodyTestAttempt); err != nil {
				t.Fatal(err)
			}
			launch, err := st.ReserveTaskLaunch(ctx, claim.TaskLaunch{Issue: custodyTestIssue, Task: task,
				Attempt: custodyTestAttempt, Launch: 1}, take.TeamRun, token)
			if err != nil {
				t.Fatal(err)
			}
			if err := st.BindTaskProcess(ctx, launch, c.Generation); err != nil {
				t.Fatal(err)
			}
			if err := st.RecordTaskSession(ctx, launch, c.Session); err != nil {
				t.Fatal(err)
			}
			pull := dispatch.WorkflowPull{Repository: liveRepo, Number: reloadFailurePull, Head: reloadFailureHead, State: "open"}
			at := time.Now().UTC()
			text := report.SavedTaskText{Text: "Build the change.", BoundAt: new(at)}
			if !tc.unread {
				text.ReadAt = new(at)
			}
			switch tc.brief {
			case "legacy":
				text.Text = ""
			case "":
			default:
				text.Text += "\n\n" + workflow.CheckFailureMessage(custodyTestIssue, liveRepo, pull.Number, tc.brief, pull.Head)
			}
			board := &ciFailureCommandBoard{launch: launch.TaskLaunch, proof: launch.TaskLaunchProof, session: c.Session, text: text,
				snapshot: dispatch.WorkflowSnapshot{Issue: custodyTestIssue, Open: true, PullRequests: []dispatch.WorkflowPull{pull},
					Tasks:    []dispatch.WorkflowTaskSlot{{Key: task, Attempt: custodyTestAttempt}},
					Attempts: []dispatch.WorkflowAttempt{{ID: custodyTestAttempt, TaskKey: task, Current: true}}}}
			if tc.legacyReadback {
				w := &workflowRuntime{bootStore: st, log: quietLogger()}
				binder := &ciFailureBriefBinding{text: text}
				binding := report.Binding{BindingID: launch.BindingID, TeamRun: launch.TeamRun}
				if _, err := w.bindTaskText(ctx, binder, launch, binding, board.snapshot, report.Confirmation{}, text.Text); err != nil {
					t.Fatal(err)
				}
				board.text.Text = ""
			}
			if tc.replay != "" {
				board.text.Text = "Build the change."
				board.snapshot.Plan = &dispatch.WorkflowPlan{}
				board.snapshot.Tasks[0].Role = string(claim.RoleImplementer)
			}
			switch tc.mismatch {
			case "launch":
				board.launch.Launch++
			case "binding":
				board.proof.BindingID = "another-binding"
			}
			down := errors.New("Dispatch task text read unavailable")
			if tc.unavailable {
				board.err = down
			}
			board.snapshot.Checks = []dispatch.WorkflowCheckSet{{Repository: liveRepo, Head: pull.Head,
				Checks: []dispatch.WorkflowCheck{{ID: "build", State: "no", Reason: "fail", CI: "failure"}}}}
			var sent []outboxPublish
			oldSession := c.Session
			uncertain := errors.New("the notice was sent but its reply was lost")
			listener := newListenerStandIn(t, http.StatusOK, fmt.Sprintf(`{"holder":%q}`, c.Session))
			runner := &outbox{pool: st.Pool(), records: record.NewStore(), dispatch: board, project: r.project,
				dispatchProject: "LEGION", supervisor: r.sup,
				log: quietLogger(), now: func() time.Time { return at },
				notices: ciRolePublisher{listener.publisher, func(ctx context.Context, topic, message string, payload any, key string) (notify.Published, error) {
					if !strings.HasPrefix(message, "The CI job for check ") {
						return listener.publisher.Publish(ctx, topic, message, payload, key)
					}
					if tc.replay == "session" && c.Session == oldSession {
						return notify.Published{}, uncertain
					}
					if tc.whileUnread == "successor" {
						var pinned string
						var waiting bool
						if err := st.Pool().QueryRow(ctx, `select first_publish->'task_notice_target'->>'session',
							coalesce(send_fault ? 'waiting_for_brief', false) from outbox
							where issue = $1 and task_check_failure->>'check' = 'build'`, custodyTestIssue).Scan(&pinned, &waiting); err != nil {
							return notify.Published{}, err
						}
						if pinned != c.Session || waiting {
							return notify.Published{}, fmt.Errorf("publish to %s: stored target is %s and brief wait is %t", topic, pinned, waiting)
						}
					}
					sent = append(sent, outboxPublish{topic: topic, message: message, key: key})
					return notify.Published{Holder: c.Session}, nil
				}}}
			queue := func(check string) bool {
				t.Helper()
				var queued bool
				if err := store.Transact(ctx, st.Pool(), func(ctx context.Context, tx pgx.Tx) error {
					var err error
					queued, err = queueTaskCheckFailure(ctx, tx, runner.records, custodyTestIssue, pull, check, claim.RoleImplementer, launch, at)
					return err
				}); err != nil {
					t.Fatal(err)
				}
				return queued
			}
			if !queue("build") {
				t.Fatal("no first CI notice was queued")
			}
			var id int64
			if tc.replay == "role" {
				if err := st.Pool().QueryRow(ctx, `update outbox set task_check_failure = null
					where issue = $1 and kind = 'role_message' returning id`, custodyTestIssue).Scan(&id); err != nil {
					t.Fatal(err)
				}
			} else if err := st.Pool().QueryRow(ctx, `select id from outbox where issue = $1 and kind = 'role_message'`, custodyTestIssue).Scan(&id); err != nil {
				t.Fatal(err)
			}
			row := claimedRow(t, runner, id)
			var answer error
			if tc.replay == "role" {
				body := workflow.CheckFailureMessage(custodyTestIssue, liveRepo, pull.Number, "build", pull.Head)
				if _, _, err := runner.firstPublish(ctx, row, record.FirstPublish{
					Message: body, DedupeKey: record.OutboxPublishKey(row.ID, row.CreatedAt),
				}, body, nil, nil); err != nil {
					t.Fatal(err)
				}
				answer = uncertain
			} else {
				answer = runner.execute(ctx, row)
			}
			if tc.replay != "" {
				if !errors.Is(answer, uncertain) {
					t.Fatalf("first send did not leave an uncertain publication: %v", answer)
				}
				runner.settle(ctx, row, answer)
				c.Abandoned = supervise.AbandonedSession{Session: oldSession, At: at}
				c.Session = "ses-ci-command-replacement"
				if _, err := st.PutClaim(ctx, c); err != nil {
					t.Fatal(err)
				}
				lost := launch
				lost.Session = oldSession
				if err := st.EndLostTaskSession(ctx, lost, at); err != nil {
					t.Fatal(err)
				}
				next := launch.TaskLaunch
				next.Launch++
				replacement, err := st.ReserveRunningTaskLaunch(ctx, next, take.TeamRun, token, c.Generation)
				if err != nil {
					t.Fatal(err)
				}
				if err := st.RecordTaskSession(ctx, replacement, c.Session); err != nil {
					t.Fatal(err)
				}
				board.launch, board.proof, board.session, board.text = next, replacement.TaskLaunchProof, c.Session, text
				at = at.Add(time.Hour)
				row = claimedRow(t, runner, id)
				answer = runner.execute(ctx, row)
			}
			if tc.unavailable || tc.unread && tc.brief == "build" {
				if len(sent) != 0 || tc.unavailable && !errors.Is(answer, down) || tc.unread && !wait.OnlyRoutine(answer) {
					t.Fatalf("before the worker read or Dispatch recovered, sent %d notices and got %v", len(sent), answer)
				}
				runner.settle(ctx, row, answer)
				switch tc.whileUnread {
				case "role":
					faults, err := store.ReadOnly(ctx, st.Pool(), "read the send-fault census", func(ctx context.Context, tx pgx.Tx) ([]record.WaitingFault, error) {
						return runner.records.SendFaults(ctx, tx, runner.dispatchProject)
					})
					if err != nil || len(faults) != 0 {
						t.Fatalf("an unread brief was counted as a send fault: %v, %v", faults, err)
					}
					queueRole := func(body string) int64 {
						t.Helper()
						later := mustOutboxRow(t, custodyTestIssue, record.RoleMessage{Role: string(token), Body: body}, at)
						if err := store.Transact(ctx, st.Pool(), func(ctx context.Context, tx pgx.Tx) error {
							return runner.records.Enqueue(ctx, tx, later)
						}); err != nil {
							t.Fatal(err)
						}
						var key int64
						if err := st.Pool().QueryRow(ctx, `select id from outbox where issue = $1 and payload->>'body' = $2`,
							custodyTestIssue, body).Scan(&key); err != nil {
							t.Fatal(err)
						}
						return key
					}
					first, second := queueRole("First message"), queueRole("Second message")
					behind := claimedRow(t, runner, second)
					if got := runner.execute(ctx, behind); !wait.OnlyRoutine(got) {
						t.Fatalf("second role message did not wait for the first: %v", got)
					} else {
						runner.settle(ctx, behind, got)
					}
					for i, key := range []int64{first, second} {
						later := claimedRow(t, runner, key)
						if got := runner.execute(ctx, later); got != nil {
							t.Fatalf("role message %d sent %d publishes, want %d immediately: %v", i+1, len(listener.publishes()), i+1, got)
						}
						runner.settle(ctx, later, nil)
						if n := len(listener.publishes()); n != i+1 {
							t.Fatalf("role message %d sent %d publishes, want %d", i+1, n, i+1)
						}
					}
					t.Logf("ordinary messages while the brief was unread = %d", len(listener.publishes()))
					board.text.ReadAt = new(at)
				case "check":
					board.snapshot.Checks[0].Checks = append(board.snapshot.Checks[0].Checks, dispatch.WorkflowCheck{
						ID: "lint", State: "no", Reason: "fail", CI: "failure",
					})
					if !queue("lint") {
						t.Fatal("another failed check did not queue its notice")
					}
					var key int64
					if err := st.Pool().QueryRow(ctx, `select id from outbox where issue = $1 and task_check_failure->>'check' = 'lint'`,
						custodyTestIssue).Scan(&key); err != nil {
						t.Fatal(err)
					}
					later := claimedRow(t, runner, key)
					got := runner.execute(ctx, later)
					var finished *finishedWith
					if !errors.As(got, &finished) || len(sent) != 1 || !strings.Contains(sent[0].message, `check "lint"`) {
						t.Fatalf("lint sent %d notices, want 1 immediately: %v", len(sent), got)
					}
					runner.settle(ctx, later, got)
					t.Logf("lint notices while the build brief was unread = %d", len(sent))
					board.text.ReadAt = new(at)
				case "successor":
					c.ProcessEnded = supervise.EndedProcess{At: at, Generation: c.Generation, Incarnation: c.Locator.Incarnation}
					if _, err := st.PutClaim(ctx, c); err != nil {
						t.Fatal(err)
					}
					if err := st.RecordTaskProcessExit(ctx, launch); err != nil {
						t.Fatal(err)
					}
					nextToken, nextMachine, _ := readyExecutionWorker(t, r, life.Epoch, "ci-command-next")
					c = nextMachine.Claim()
					next := launch.TaskLaunch
					next.Launch++
					replacement, err := st.ReserveTaskLaunch(ctx, next, take.TeamRun, nextToken)
					if err != nil {
						t.Fatal(err)
					}
					if err := st.BindTaskProcess(ctx, replacement, c.Generation); err != nil {
						t.Fatal(err)
					}
					if err := st.RecordTaskSession(ctx, replacement, c.Session); err != nil {
						t.Fatal(err)
					}
					board.launch, board.proof, board.session = next, replacement.TaskLaunchProof, c.Session
					board.text = report.SavedTaskText{Text: "Build the change.", BoundAt: new(at)}
				case "green":
					board.snapshot.Checks[0].Checks[0] = dispatch.WorkflowCheck{ID: "build", State: "yes", CI: "success"}
				default:
					board.err, board.text.ReadAt = nil, new(at)
				}
				at = at.Add(time.Hour)
				row = claimedRow(t, runner, id)
				answer = runner.execute(ctx, row)
			}
			var finished *finishedWith
			if !errors.As(answer, &finished) {
				t.Fatalf("notice did not finish: %v", answer)
			}
			runner.settle(ctx, row, answer)
			if _, held := outboxRowOf(t, st.Pool(), id); held || tc.whileUnread != "green" && queue("build") {
				t.Fatal("replaying the same failure left a notice pending")
			}
			if len(sent) != tc.wantNotices {
				t.Fatalf("sent %d notices, want %d", len(sent), tc.wantNotices)
			}
			if len(sent) != 0 && (sent[0].topic != notify.RoleTopicPrefix+string(c.Token) || sent[0].key == "") {
				t.Fatalf("sent without the addressed session or delivery key: %+v", sent[0])
			}
			if tc.replay != "" {
				t.Logf("successor heard the check in %d notices with a %q check in its brief", len(sent), tc.brief)
			}
			if tc.whileUnread != "" || tc.unread && tc.brief == "build" {
				t.Logf("CI notices after settlement = %d", len(sent))
			}
		})
	}
}

type ciFailureBriefBinding struct {
	dispatch.TaskWorkflowClient
	text          report.SavedTaskText
	confirmations int
}

func (b *ciFailureBriefBinding) ConfirmTaskLaunch(_ context.Context, _, _ string, _ uint64, binding report.Binding) (report.Confirmation, error) {
	b.confirmations++
	if b.text.Text == "" && binding.TaskText != nil {
		b.text.Text = binding.TaskText.Text
	}
	return report.Confirmation{TaskText: &b.text}, nil
}

type ciFailureCommandBoard struct {
	dispatch.Client
	snapshot dispatch.WorkflowSnapshot
	launch   claim.TaskLaunch
	proof    claim.TaskLaunchProof
	session  string
	text     report.SavedTaskText
	err      error
}

func (b *ciFailureCommandBoard) WorkflowSnapshot(context.Context, string) (dispatch.WorkflowSnapshot, error) {
	return b.snapshot, nil
}

func (b *ciFailureCommandBoard) TaskLaunchText(_ context.Context, launch claim.TaskLaunch, session string, proof claim.TaskLaunchProof) (dispatch.TaskLaunchWord, error) {
	switch {
	case b.err != nil:
		return dispatch.TaskLaunchWord{}, b.err
	case launch != b.launch:
		return dispatch.TaskLaunchWord{}, &dispatch.Error{Status: http.StatusConflict, Code: "RUN_REPORT_CONFLICT"}
	case proof != b.proof || session != b.session:
		return dispatch.TaskLaunchWord{}, &dispatch.Error{Status: http.StatusForbidden, Code: "RUN_REPORT_FORBIDDEN"}
	default:
		return dispatch.TaskLaunchWord{Eligible: true, TaskText: &b.text}, nil
	}
}

func TestACIFailureInTheSuccessorBriefIsToldOnce(t *testing.T) {
	t.Parallel()
	for _, tc := range []struct {
		name                            string
		briefEarly, briefRefused, fresh bool
	}{
		{name: "released row"},
		{name: "fresh row", fresh: true},
		{name: "brief composed before the failure", briefEarly: true},
		{name: "brief refused", briefRefused: true},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			testCIFailureAfterLostReply(t, ciFailureLostReplyCase{
				forwarded: true, end: true, launchBrief: true,
				briefEarly: tc.briefEarly, briefRefused: tc.briefRefused, lintInBrief: tc.fresh,
			})
		})
	}
}

func TestACIFailureSettlesAnUnknownSend(t *testing.T) {
	t.Parallel()
	for _, tc := range []ciFailureLostReplyCase{
		{name: "accepted while A lives", forwarded: true},
		{name: "never forwarded while A lives"},
		{name: "never forwarded and A ends", end: true},
	} {
		t.Run(tc.name, func(t *testing.T) {
			testCIFailureAfterLostReply(t, tc)
		})
	}
}

func TestACIFailureAtTheSameRevisionReusesAnAcceptedSendAfterGreen(t *testing.T) {
	t.Parallel()
	testCIFailureAfterLostReply(t, ciFailureLostReplyCase{forwarded: true, checkPasses: true, refails: true})
}

func TestACIFailureCanGoStaleBeforeRetryingAnUnknownSend(t *testing.T) {
	t.Parallel()
	for _, tc := range []ciFailureLostReplyCase{
		{name: "check passes", checkPasses: true},
		{name: "pull head moves", nextHead: reloadFailureOtherHead},
		{name: "pull merges", amend: func(snapshot *dispatch.WorkflowSnapshot) {
			snapshot.PullRequests = slices.Clone(snapshot.PullRequests)
			snapshot.PullRequests[0].State = "merged"
		}},
	} {
		t.Run(tc.name, func(t *testing.T) {
			testCIFailureAfterLostReply(t, tc)
		})
	}
}

type ciFailureLostReplyCase struct {
	name                     string
	forwarded, end, restart  bool
	launchBrief              bool
	briefEarly, briefRefused bool
	lintInBrief              bool
	checkPasses, refails     bool
	nextHead                 string
	amend                    func(*dispatch.WorkflowSnapshot)
}

func testCIFailureAfterLostReply(t *testing.T, tc ciFailureLostReplyCase) {
	forwarded, end, restart := tc.forwarded, tc.end, tc.restart
	t.Helper()
	r, issue, sessions := newCIFailureReceiptRig(t)
	role := ciFailureClaim(t, r, issue, claim.RoleTester)
	checker := sessions.startController("ci-lost-reply-"+r.project, !end || tc.launchBrief)
	registerCheckFailureSession(t, sessions.listener, checker, string(role))
	other := sessions.startController("ci-successor-"+r.project, true)
	base := ciFailureReceiptSnapshot(t, r, issue, "tester")
	attempt := base.Attempts[0]
	launch := recordCIFailureReceiptLaunch(t, r, issue, attempt.TaskKey, attempt.ID, role, checker.session)
	var changed atomic.Bool
	const otherCheck = "lint"
	addLint := func(snapshot *dispatch.WorkflowSnapshot) {
		snapshot.Checks = slices.Clone(snapshot.Checks)
		checks := &snapshot.Checks[0]
		checks.Serial++
		checks.Checks = append(slices.Clone(checks.Checks), dispatch.WorkflowCheck{
			ID: otherCheck, State: "no", Reason: "fail", CI: "failure", Cursor: checks.Serial,
		})
	}
	setHead := serveCIFailureReceiptSnapshot(r, issue, base, func(snapshot *dispatch.WorkflowSnapshot) {
		if changed.Load() && tc.amend != nil {
			tc.amend(snapshot)
		}
		if changed.Load() && tc.checkPasses {
			snapshot.Checks = slices.Clone(snapshot.Checks)
			snapshot.Checks[0].Checks = slices.Clone(snapshot.Checks[0].Checks)
			check := &snapshot.Checks[0].Checks[0]
			check.State, check.Reason, check.CI = "yes", "pass", "success"
		}
		if changed.Load() && tc.launchBrief {
			addLint(snapshot)
		}
	})
	target, err := url.Parse(sessions.listener.url)
	if err != nil {
		t.Fatal(err)
	}
	type observation struct {
		topic, target, key, event string
		status                    int
		duplicate                 bool
	}
	sends := make(chan observation, 8)
	releaseFirst := make(chan struct{})
	release := sync.OnceFunc(func() { close(releaseFirst) })
	defer release()
	var firstSend, holdRetry atomic.Bool
	forward := httputil.NewSingleHostReverseProxy(target)
	proxy := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, req *http.Request) {
		if req.Method != http.MethodPost || req.URL.Path != "/v1/messages/publish" {
			forward.ServeHTTP(w, req)
			return
		}
		raw, err := io.ReadAll(req.Body)
		if err != nil {
			http.Error(w, err.Error(), http.StatusBadRequest)
			return
		}
		req.Body = io.NopCloser(strings.NewReader(string(raw)))
		var send struct {
			Message string `json:"message"`
			Key     string `json:"dedupe_key"`
			Topic   string `json:"topic"`
		}
		if json.Unmarshal(raw, &send) != nil || !strings.HasPrefix(send.Message, "The CI job for check") ||
			tc.nextHead != "" && strings.HasPrefix(send.Message, ciFailureSummary(tc.nextHead)) {
			forward.ServeHTTP(w, req)
			return
		}
		initial := firstSend.CompareAndSwap(false, true)
		got := observation{topic: send.Topic, key: send.Key}
		response := httptest.NewRecorder()
		if !initial || forwarded {
			forward.ServeHTTP(response, req)
			got.status = response.Code
			var body struct {
				EventID   string `json:"event_id"`
				Holder    string `json:"holder"`
				Duplicate bool   `json:"duplicate"`
			}
			_ = json.Unmarshal(response.Body.Bytes(), &body)
			got.event = body.EventID
			got.target = body.Holder
			got.duplicate = body.Duplicate
		}
		sends <- got
		if initial {
			select {
			case <-releaseFirst:
			case <-req.Context().Done():
				return
			}
			if !forwarded {
				conn, _, err := http.NewResponseController(w).Hijack()
				if err != nil {
					t.Error(err)
					http.Error(w, "could not cut request", http.StatusInternalServerError)
					return
				}
				_ = conn.Close()
				return
			}
			http.Error(w, "Envoy's reply was lost", http.StatusBadGateway)
			return
		}
		w.WriteHeader(response.Code)
		_, _ = w.Write(response.Body.Bytes())
	}))
	t.Cleanup(proxy.Close)
	r.cfg.EnvoyURL = proxy.URL
	r.boot(func(o *overrides) {
		o.holdOutbox = func(row record.OutboxRow) bool {
			return holdRetry.Load() && row.Issue == issue && row.Kind == record.OutboxKindRoleMessage
		}
	})
	setHead(reloadFailureHead)
	publishCIFailureReceipt(r, issue, reloadFailureHead)
	first := testwait.Receive(t, "the first send to A", sends)
	wantStatus := 0
	if forwarded {
		wantStatus = http.StatusOK
	}
	if first.topic != notify.RoleTopicPrefix+string(role) || forwarded && first.target != checker.session || first.key == "" || first.status != wantStatus || first.duplicate {
		t.Fatalf("first send = %+v, want A with a key, status %d, and a new copy if forwarded", first, wantStatus)
	}
	if forwarded && checker.reads {
		requireCIFailureReceiptCount(t, r, sessions, checker, 1)
	}
	if !tc.launchBrief {
		recordCIFailureSuccessor(t, r, launch, other.session)
	}
	releaseCIFailureClaim(t, sessions, checker)
	if end {
		checker.end()
		tag, err := r.st.Pool().Exec(t.Context(), `update task_agent_launches set execution_ended_at = now() where binding_id = $1::uuid`, launch.BindingID)
		if err != nil || tag.RowsAffected() != 1 {
			t.Fatalf("record A's process end: %v (%v)", tag, err)
		}
	} else {
		checker.beat(nil)
	}
	var brief string
	if tc.launchBrief {
		view := base
		if tc.briefEarly {
			view.Checks = nil
		}
		if tc.lintInBrief {
			addLint(&view)
		}
		brief = launchCIFailureBrief(t, r, view, launch, other.session, tc.briefRefused)
	}
	registerCheckFailureSession(t, sessions.listener, other, string(role))
	if tc.nextHead != "" {
		setHead(tc.nextHead)
	}
	changed.Store(true)
	holdRetry.Store(restart || tc.lintInBrief)
	release()
	otherSummary, _, _ := strings.Cut(workflow.CheckFailureMessage(issue, liveRepo, reloadFailurePull, otherCheck, reloadFailureHead), "\n")
	if tc.launchBrief {
		event := r.storeNext(issue, func(seq int64) busEvent {
			return r.event(issue, "check.state_changed", seq, busSession, map[string]any{
				"issue": issue, "repo": liveRepo, "head": reloadFailureHead, "check": otherCheck,
				"state": "no", "reason": "fail", "ci_case": "failure", "checks": []string{otherCheck},
				"roles": []string{}, "pull_requests": []int{reloadFailurePull},
			})
		})
		r.handled(r.publish(event))
		if tc.lintInBrief {
			testwait.WithinPolling(t, 12*time.Second, testwait.Poll, "the fresh lint notice to be queued", func() bool {
				return ciFailureReceiptRows(t, r, issue, " and task_check_failure->>'check' = 'lint' and first_publish is null") == 1
			})
			holdRetry.Store(false)
		} else {
			testwait.WithinPolling(t, 12*time.Second, testwait.Poll, "B to hear lint by Envoy", func() bool {
				return other.framesOf(otherSummary) > 0
			})
		}
	}
	if restart {
		testwait.WithinPolling(t, 15*time.Second, testwait.Poll, "the unknown send to be committed before restart", func() bool {
			return ciFailureReceiptRows(t, r, issue, " and attempts > 0 and lease_token = ''") == 1
		})
		r.restart(nil)
	}
	if tc.checkPasses {
		testwait.WithinPolling(t, 15*time.Second, testwait.Poll, "the outbox to settle its retry against a passing check", func() bool {
			return ciFailureReceiptRows(t, r, issue, "") == 0 ||
				ciFailureReceiptRows(t, r, issue, " and attempts >= 2 and lease_token = ''") == 1
		})
		want := 0
		if forwarded {
			want = 1
		}
		requireCIFailureReceiptCount(t, r, sessions, checker, want)
		requireCIFailureReceiptCount(t, r, sessions, other, 0)
		if len(sends) != 0 {
			t.Fatal("the outbox sent a CI notice while the check passed")
		}
		if pending := ciFailureReceiptRows(t, r, issue, " and first_publish->'task_notice_target'->>'waiting_for_failure' = 'true'"); pending != 1 {
			t.Errorf("the passing check left %d saved sends waiting for a failure, want 1", pending)
		}
		if !tc.refails {
			tag, err := r.st.Pool().Exec(t.Context(), `update task_agent_launches set execution_ended_at = now() where binding_id = $1::uuid`, launch.BindingID)
			if err != nil || tag.RowsAffected() != 1 {
				t.Fatalf("record A's process end while the check passes: %v (%v)", tag, err)
			}
			waitCIFailureRows(t, r, issue, reloadFailureHead, 0)
			requireCIFailureReceiptCount(t, r, sessions, other, 0)
			return
		}
		const unrelated = "A separate role message while the check passes."
		row, err := record.NewOutboxRow(issue, record.RoleMessage{Role: string(role), Body: unrelated}, time.Now())
		if err != nil {
			t.Fatal(err)
		}
		if err := store.Transact(t.Context(), r.st.Pool(), func(ctx context.Context, tx pgx.Tx) error {
			return record.NewStore().Enqueue(ctx, tx, row)
		}); err != nil {
			t.Fatal(err)
		}
		testwait.WithinPolling(t, 10*time.Second, testwait.Poll, "the separate role message to pass the waiting CI notice", func() bool {
			return other.framesOf(unrelated) == 1
		})
		changed.Store(false)
		publishCIFailureReceipt(r, issue, reloadFailureHead)
	}
	if !end && tc.nextHead == "" && tc.amend == nil {
		testwait.WithinPolling(t, 12*time.Second, testwait.Poll, "the pinned CI notice to wait while B holds A's role", func() bool {
			return ciFailureReceiptRows(t, r, issue, " and lease_token = '' and last_error like '%to hold % again%'") == 1
		})
		wantA := 0
		if forwarded {
			wantA = 1
		}
		requireCIFailureReceiptCount(t, r, sessions, checker, wantA)
		requireCIFailureReceiptCount(t, r, sessions, other, 0)
		if len(sends) != 0 {
			t.Fatal("the pinned CI notice was published while B held A's role")
		}
		releaseCIFailureClaim(t, sessions, other)
		registerCheckFailureSession(t, sessions.listener, checker, string(role))
	}
	waitCIFailureRows(t, r, issue, reloadFailureHead, 0)
	if tc.launchBrief {
		buildInBrief, lintInBrief := strings.Count(brief, ciFailureSummary(reloadFailureHead)), strings.Count(brief, otherSummary)
		wantBuildInBrief, wantLintInBrief := 1, 0
		if tc.briefEarly || tc.briefRefused {
			wantBuildInBrief = 0
		}
		if tc.lintInBrief {
			wantLintInBrief = 1
		}
		if buildInBrief != wantBuildInBrief || lintInBrief != wantLintInBrief {
			t.Errorf("B's brief read build=%d lint=%d, want build=%d lint=%d:\n%s", buildInBrief, lintInBrief, wantBuildInBrief, wantLintInBrief, brief)
		}
		requireCIFailureReceiptCount(t, r, sessions, other, 1-wantBuildInBrief)
		buildFrames, lintFrames := other.framesOf(ciFailureSummary(reloadFailureHead)), other.framesOf(otherSummary)
		t.Logf("B's brief had build=%d lint=%d, Envoy delivered build=%d lint=%d", buildInBrief, lintInBrief, buildFrames, lintFrames)
		if buildInBrief+buildFrames != 1 || lintInBrief+lintFrames != 1 {
			t.Errorf("B heard build %d times and lint %d times, want one each", buildInBrief+buildFrames, lintInBrief+lintFrames)
		}
		return
	}
	if tc.nextHead != "" || tc.amend != nil {
		requireCIFailureReceiptCount(t, r, sessions, checker, 0)
		requireCIFailureReceiptCount(t, r, sessions, other, 0)
		a, b := checker.framesOf(ciFailureSummary(reloadFailureHead)), other.framesOf(ciFailureSummary(reloadFailureHead))
		t.Logf("stale CI notice receipts A=%d B=%d, outbox rows=0", a, b)
		select {
		case replay := <-sends:
			t.Errorf("stale notice was sent again after the first request was lost: %+v", replay)
		default:
		}
		told, err := store.ReadOnly(t.Context(), r.st.Pool(), "read the discarded CI notice's mark", func(ctx context.Context, tx pgx.Tx) (bool, error) {
			return workflow.ToldTaskCheckFailure(ctx, tx, issue, liveRepo, reloadFailureHead, reloadFailureCheck)
		})
		if err != nil || told {
			t.Errorf("discarded CI notice's told mark = %t (%v), want false", told, err)
		}
		return
	}
	replay := testwait.Receive(t, "the send that settles the row", sends)
	t.Logf("first send %+v, retry %+v", first, replay)
	if end {
		if replay.target != other.session || replay.key == "" || replay.key == first.key || replay.status != http.StatusOK || replay.duplicate {
			t.Errorf("send after A ended = %+v, want B's own key and a new accepted copy for B", replay)
		}
		want := []string{replay.event}
		if forwarded {
			want = append(want, first.event)
		}
		requireCIFailureEvents(t, r, sessions, other, want...)
		requireOneCIFailureIdentity(t, other, ciFailureNotice{
			Body:  workflow.CheckFailureMessage(issue, liveRepo, reloadFailurePull, reloadFailureCheck, reloadFailureHead),
			Once:  "legion.ci-failure/" + issue + "/" + attempt.TaskKey + "/" + liveRepo + "/" + reloadFailureHead + "/" + reloadFailureCheck,
			Issue: issue, Repository: liveRepo, Pull: reloadFailurePull, Head: reloadFailureHead, Check: reloadFailureCheck,
			Task: attempt.TaskKey, Attempt: attempt.ID,
		}, len(want))
	} else {
		if replay.target != checker.session || replay.key != first.key || replay.status != http.StatusOK || replay.duplicate != forwarded {
			t.Errorf("retry = %+v, want the original session and key, 200, duplicate=%t", replay, forwarded)
		}
		requireCIFailureReceiptCount(t, r, sessions, checker, 1)
		requireCIFailureReceiptCount(t, r, sessions, other, 0)
	}
	a, b := checker.framesOf(ciFailureSummary(reloadFailureHead)), other.framesOf(ciFailureSummary(reloadFailureHead))
	t.Logf("CI notice receipts A=%d B=%d, outbox rows=0", a, b)
	if end && a != 0 {
		t.Errorf("A received %d notices before ending, want 0", a)
	}
	if len(sends) != 0 {
		t.Errorf("the outbox issued %d extra requests", len(sends))
	}
}

func launchCIFailureBrief(t *testing.T, r *busRig, snapshot dispatch.WorkflowSnapshot, old store.SavedTaskLaunch, session string, refuse bool) string {
	t.Helper()
	return launchCIFailureBriefAs(t, r, snapshot, old, old.Claim, session, refuse)
}

func launchCIFailureBriefAs(t *testing.T, r *busRig, snapshot dispatch.WorkflowSnapshot, old store.SavedTaskLaunch, worker claim.Token, session string, refuse bool) string {
	t.Helper()
	ctx := t.Context()
	if old.ProcessLocator == nil {
		if err := r.st.EndUnstartedTaskLaunch(ctx, old); err != nil {
			t.Fatal(err)
		}
	} else if err := r.st.RecordObservedTaskExit(ctx, old, runtime.Observation{
		Locator: *old.ProcessLocator, Kind: runtime.Gone, At: time.Now(),
	}); err != nil {
		t.Fatal(err)
	}
	nextID := old.TaskLaunch
	nextID.Launch++
	next, err := r.st.ReserveTaskLaunch(ctx, nextID, old.TeamRun, worker)
	if err != nil {
		t.Fatal(err)
	}
	rig := newIssueRig(t)
	rig.rt.ScriptPodRepository(next.Claim, liveRepo)
	rig.sup.project, rig.sup.dispatchProject = r.project, r.cfg.Project
	rig.sup.store, rig.sup.deps.Store = r.st, r.st
	slot := dispatch.WorkflowTaskSlot{Key: next.Task, Attempt: next.Attempt, TeamRun: next.TeamRun, ReadinessRevision: 900, LaunchReady: true}
	snapshot.Attempts = slices.Clone(snapshot.Attempts)
	attempt := &snapshot.Attempts[0]
	attempt.TeamRun = next.TeamRun
	attempt.Launches = []dispatch.WorkflowLaunch{{Number: old.Launch, Retired: true}}
	attempt.Definition.Repository, attempt.Definition.PullRequest = liveRepo, reloadFailurePull
	attempt.PreparedPlacement = &report.Placement{Workspace: "issue", PlaceKey: snapshot.Issue, Repository: liveRepo,
		PullRequest: reloadFailurePull, Revision: reloadFailureHead}
	client := ciFailureBriefConfirmation{placement: *attempt.PreparedPlacement}
	w := &workflowRuntime{pool: r.st.Pool(), bootStore: r.st, dispatch: client, dispatchProject: r.cfg.Project,
		projectID: r.project, outbox: &outbox{supervisor: rig.sup}, log: quietLogger()}
	if err := w.launchSelectedTask(ctx, snapshot, slot); err != nil {
		t.Fatal(err)
	}
	m, unpin, found, err := rig.sup.MachineOf(ctx, next.Claim)
	if err != nil || !found {
		t.Fatalf("successor machine found=%t: %v", found, err)
	}
	defer unpin()
	c := m.Claim()
	conn := fake.NewConn()
	if refuse {
		conn.RefusePrompt("prompt refused")
	}
	rig.conns.Register(next.Claim, conn)
	for _, event := range []supervise.Event{
		supervise.RequestRegister{Claim: next.Claim, Generation: c.Generation, Session: session,
			SessionFile: "/sessions/" + session + ".jsonl", PluginContract: api.DaemonAPIVersion()},
		supervise.RequestReady{Claim: next.Claim, Generation: c.Generation, Session: session},
	} {
		if err := m.Handle(ctx, event); err != nil {
			t.Fatalf("successor %T: %v", event, err)
		}
	}
	attempt.Launches = append(attempt.Launches, dispatch.WorkflowLaunch{Number: next.Launch,
		Placement: &client.placement, ReportWriteRoute: report.DurableWriteRoute})
	if err := w.launchSelectedTask(ctx, snapshot, slot); err != nil {
		t.Fatal(err)
	}
	testwait.Returns(t, "B's task brief", m.Wait)
	prompts := conn.Prompts()
	if len(prompts) != 1 || prompts[0].DeliveryID != next.BindingID {
		latest, _, err := r.st.LatestTaskLaunch(ctx, snapshot.Issue, slot.Key, slot.Attempt)
		worker := m.Claim()
		t.Fatalf("successor prompts = %+v, want one for %s (state=%s, session=%q, pending=%+v, launch=%+v, err=%v)",
			prompts, next.BindingID, worker.State, worker.Session, worker.Pending, latest, err)
	}
	if refuse {
		return ""
	}
	if err := m.Handle(ctx, supervise.StreamTurnStart{Claim: next.Claim, DeliveryID: next.BindingID}); err != nil {
		t.Fatal(err)
	}
	persisted, _, err := r.st.ReadClaim(ctx, next.Claim)
	if err != nil || persisted.Pending == nil || persisted.Pending.DeliveredAt.IsZero() || persisted.Pending.ConfirmedAt.IsZero() {
		t.Fatalf("B's confirmed prompt was not stored: %+v (%v)", persisted.Pending, err)
	}
	return prompts[0].Message
}

type ciFailureBriefConfirmation struct {
	dispatch.Client
	dispatch.TaskWorkflowClient
	placement report.Placement
}

func (c ciFailureBriefConfirmation) ConfirmTaskLaunch(context.Context, string, string, uint64, report.Binding) (report.Confirmation, error) {
	return report.Confirmation{Placement: &c.placement, ReportWriteRoute: report.DurableWriteRoute}, nil
}

func TestAnUncertainCIFailureDoesNotHoldAnotherCheckForTheSuccessor(t *testing.T) {
	t.Parallel()
	r, issue, sessions := newCIFailureReceiptRig(t)
	const otherCheck = "lint"
	otherNotice := workflow.CheckFailureMessage(issue, liveRepo, reloadFailurePull, otherCheck, reloadFailureHead)
	otherSummary, _, _ := strings.Cut(otherNotice, "\n")
	role := ciFailureClaim(t, r, issue, claim.RoleTester)
	original := checkFailureSession(t, sessions, "ci-old-reader-"+r.project, issue, "tester")
	successor := sessions.startController("ci-new-reader-"+r.project, true)
	base := ciFailureReceiptSnapshot(t, r, issue, "tester")
	attempt := base.Attempts[0]
	launch := recordCIFailureReceiptLaunch(t, r, issue, attempt.TaskKey, attempt.ID, role, original.session)
	var secondFailure atomic.Bool
	setHead := serveCIFailureReceiptSnapshot(r, issue, base, func(snapshot *dispatch.WorkflowSnapshot) {
		if secondFailure.Load() {
			snapshot.Checks = slices.Clone(snapshot.Checks)
			checks := &snapshot.Checks[0]
			checks.Serial++
			checks.Checks = append(slices.Clone(checks.Checks), dispatch.WorkflowCheck{
				ID: otherCheck, State: "no", Reason: "fail", CI: "failure", Cursor: checks.Checks[0].Cursor + 1,
			})
		}
	})
	target, err := url.Parse(sessions.listener.url)
	if err != nil {
		t.Fatal(err)
	}
	forward := httputil.NewSingleHostReverseProxy(target)
	first := make(chan string, 1)
	unblock := make(chan struct{})
	release := sync.OnceFunc(func() { close(unblock) })
	defer release()
	var cut atomic.Bool
	proxy := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, req *http.Request) {
		if req.Method != http.MethodPost || req.URL.Path != "/v1/messages/publish" {
			forward.ServeHTTP(w, req)
			return
		}
		body, err := io.ReadAll(req.Body)
		if err != nil {
			http.Error(w, err.Error(), http.StatusBadRequest)
			return
		}
		req.Body = io.NopCloser(strings.NewReader(string(body)))
		var send struct {
			Topic   string `json:"topic"`
			Message string `json:"message"`
		}
		if json.Unmarshal(body, &send) != nil || !strings.HasPrefix(send.Message, ciFailureSummary(reloadFailureHead)) ||
			!cut.CompareAndSwap(false, true) {
			forward.ServeHTTP(w, req)
			return
		}
		first <- send.Topic
		select {
		case <-unblock:
		case <-req.Context().Done():
			return
		}
		conn, _, err := http.NewResponseController(w).Hijack()
		if err != nil {
			t.Error(err)
			http.Error(w, "could not cut the request", http.StatusInternalServerError)
			return
		}
		_ = conn.Close()
	}))
	t.Cleanup(proxy.Close)
	r.cfg.EnvoyURL = proxy.URL
	r.boot()
	setHead(reloadFailureHead)
	publishCIFailureReceipt(r, issue, reloadFailureHead)
	if got := testwait.Receive(t, "the first request before it reaches Envoy", first); got != notify.RoleTopicPrefix+string(role) {
		t.Fatalf("first request targeted %s, want %s", got, role)
	}
	releaseCIFailureClaim(t, sessions, original)
	original.end()
	recordCIFailureSuccessor(t, r, launch, successor.session)
	registerCheckFailureSession(t, sessions.listener, successor, string(role))
	release()
	secondFailure.Store(true)
	event := r.storeNext(issue, func(seq int64) busEvent {
		return r.event(issue, "check.state_changed", seq, busSession, map[string]any{
			"issue": issue, "repo": liveRepo, "head": reloadFailureHead, "check": otherCheck,
			"state": "no", "reason": "fail", "ci_case": "failure", "checks": []string{otherCheck},
			"roles": []string{}, "pull_requests": []int{reloadFailurePull},
		})
	})
	r.handled(r.publish(event))
	heard := testwait.Holds(12*time.Second, testwait.Poll, func() bool { return successor.framesOf(otherSummary) > 0 })
	var pending int
	err = r.st.Pool().QueryRow(t.Context(), `select count(*) from outbox o join task_agent_launches l
		on l.binding_id = $3::uuid and l.session = $2
		where o.issue = $1 and o.kind = 'role_message' and o.first_publish->'task_notice_target'->>'session' = $2
		and l.ended_at is not null and l.execution_ended_at is null`, issue, original.session, launch.BindingID).Scan(&pending)
	if err != nil || pending != 1 {
		t.Fatalf("A's pending row with a retired binding and no process end = %d (%v), want 1", pending, err)
	}
	t.Logf("while A's row is pending, B read %d notices for the first check and %d for the second",
		successor.framesOf(ciFailureSummary(reloadFailureHead)), successor.framesOf(otherSummary))
	if !heard || successor.framesOf(otherSummary) != 1 || successor.framesOf(ciFailureSummary(reloadFailureHead)) != 0 {
		t.Error("B should read only the second check's notice before A's process end is recorded")
	}
	tag, err := r.st.Pool().Exec(t.Context(), `update task_agent_launches set execution_ended_at = now() where binding_id = $1::uuid`, launch.BindingID)
	if err != nil || tag.RowsAffected() != 1 {
		t.Fatalf("record A's process end: %v (%v)", tag, err)
	}
	waitCIFailureRows(t, r, issue, reloadFailureHead, 0)
	requireCIFailureReceiptCount(t, r, sessions, successor, 1)
	if got := successor.framesOf(otherSummary); got != 1 {
		t.Errorf("after both rows drained, B read %d notices for the second check, want 1", got)
	}
	if got := original.framesOf(ciFailureSummary(reloadFailureHead)); got != 0 {
		t.Errorf("A read %d notices after the cut, want 0", got)
	}
	t.Logf("after A's process end, both rows drained and B read %d notices for the first check and %d for the second",
		successor.framesOf(ciFailureSummary(reloadFailureHead)), successor.framesOf(otherSummary))
}

func waitCIFailureRows(t *testing.T, r *busRig, issue, head string, want int) {
	t.Helper()
	testwait.WithinPolling(t, 15*time.Second, testwait.Poll, fmt.Sprintf("%d queued rows for %s", want, head), func() bool {
		var got int
		if err := r.st.Pool().QueryRow(t.Context(), `select count(*) from outbox where issue = $1 and kind = 'role_message'
			and starts_with(payload->>'body', 'The CI job for check') and strpos(payload->>'body', $2) > 0`, issue, head).Scan(&got); err != nil {
			t.Fatal(err)
		}
		return got == want
	})
}

func newCIFailureReceiptRig(t *testing.T) (*busRig, string, *idleWakeRig) {
	t.Helper()
	r := newBusRig(t)
	issue := r.key(3)
	seedReloadRoot(r, issue)
	sessions := &idleWakeRig{t: t, natsURL: r.cfg.NatsURLs[0],
		listener: startIdleRigListener(t, r.cfg.NatsURLs[0], "ci-receipt-"+r.project)}
	r.cfg.EnvoyURL = sessions.listener.url
	return r, issue, sessions
}

func ciFailureClaim(t *testing.T, r *busRig, issue string, role claim.Role) claim.Token {
	t.Helper()
	token, err := claim.NewToken(r.project, issue, role)
	if err != nil {
		t.Fatal(err)
	}
	return token
}

func ciFailureReceiptSnapshot(t *testing.T, r *busRig, issue, running string) dispatch.WorkflowSnapshot {
	t.Helper()
	raw, err := json.Marshal(reloadFailureSnapshot(r, issue, reloadFailureCase{
		roles: []string{"implementer", "tester"}, running: running, result: reloadFailureFailed,
	}, true))
	if err != nil {
		t.Fatal(err)
	}
	var snapshot dispatch.WorkflowSnapshot
	if err := json.Unmarshal(raw, &snapshot); err != nil {
		t.Fatal(err)
	}
	snapshot.Plan.Tasks[1].Merges, snapshot.Plan.Tasks[1].Attests = new(true), []string{"implementer-0"}
	return snapshot
}

func serveCIFailureReceiptSnapshot(r *busRig, issue string, base dispatch.WorkflowSnapshot, amend ...func(*dispatch.WorkflowSnapshot)) func(string) {
	var mu sync.Mutex
	var head string
	cutoverBoard(r, func(w http.ResponseWriter, req *http.Request) bool {
		if !cutoverSnapshot(req, issue) {
			return false
		}
		mu.Lock()
		defer mu.Unlock()
		r.board.mu.Lock()
		base.Revision = r.board.lastSeq(issue)
		r.board.mu.Unlock()
		snapshot := base
		for _, change := range amend {
			change(&snapshot)
		}
		if head == "" {
			snapshot.Checks = nil
			if err := json.NewEncoder(w).Encode(snapshot); err != nil {
				r.t.Errorf("write the initial workflow snapshot: %v", err)
			}
			return true
		}
		snapshot.PullRequests = slices.Clone(snapshot.PullRequests)
		snapshot.Checks = slices.Clone(snapshot.Checks)
		snapshot.PullRequests[0].Head, snapshot.Checks[0].Head = head, head
		if err := json.NewEncoder(w).Encode(snapshot); err != nil {
			r.t.Errorf("write the failed workflow snapshot: %v", err)
		}
		return true
	})
	return func(next string) {
		mu.Lock()
		defer mu.Unlock()
		head = next
	}
}

func recordCIFailureReceiptLaunch(t *testing.T, r *busRig, issue, key, attempt string, token claim.Token, session string) store.SavedTaskLaunch {
	t.Helper()
	ctx := t.Context()
	take, err := r.st.ReserveTaskTake(ctx, issue, key, 900)
	if err != nil {
		t.Fatal(err)
	}
	if err := r.st.RecordTaskTake(ctx, take, attempt); err != nil {
		t.Fatal(err)
	}
	launch, err := r.st.ReserveTaskLaunch(ctx, claim.TaskLaunch{Issue: issue, Task: key, Attempt: attempt, Launch: 1}, take.TeamRun, token)
	if err != nil {
		t.Fatal(err)
	}
	if err := r.st.RecordTaskSession(ctx, launch, session); err != nil {
		t.Fatal(err)
	}
	return launch
}

func publishCIFailureReceipt(r *busRig, issue, head string) busEvent {
	event := r.storeNext(issue, func(seq int64) busEvent {
		return r.event(issue, "check.state_changed", seq, busSession, map[string]any{
			"issue": issue, "repo": liveRepo, "head": head, "check": reloadFailureCheck,
			"state": "no", "reason": "fail", "ci_case": "failure", "checks": []string{reloadFailureCheck},
			"roles": []string{}, "pull_requests": []int{reloadFailurePull},
		})
	})
	r.publish(event)
	return event
}

func releaseCIFailureClaim(t *testing.T, sessions *idleWakeRig, worker *idleRigController) {
	t.Helper()
	worker.silence()
	if status, body := sessions.listener.freeClaims(worker.session); status != http.StatusNoContent {
		t.Fatalf("release %s's claims = %d %s", worker.session, status, body)
	}
}

func ciFailureReceiptRows(t *testing.T, r *busRig, issue, condition string) int {
	t.Helper()
	var count int
	if err := r.st.Pool().QueryRow(t.Context(), `select count(*) from outbox
		where issue = $1 and kind = 'role_message' and starts_with(payload->>'body', 'The CI job for check')`+
		condition, issue).Scan(&count); err != nil {
		t.Fatal(err)
	}
	return count
}

func waitCIFailureAttempt(t *testing.T, r *busRig, issue string, requireRefusal bool) {
	t.Helper()
	testwait.WithinPolling(t, 15*time.Second, testwait.Poll, "the first send attempt to settle", func() bool {
		if ciFailureReceiptRows(t, r, issue, " and refusals > 0 and lease_token = ''") == 1 {
			return true
		}
		return !requireRefusal && ciFailureReceiptRows(t, r, issue, "") == 0
	})
}

func requireCIFailureReceipts(t *testing.T, checker, other *idleRigController, head, old string) {
	t.Helper()
	current := ciFailureSummary(head)
	invalid := func() bool {
		return checker.framesOf(current) > 1 || other.framesOf(current) > 0 ||
			old != "" && (checker.framesOf(ciFailureSummary(old)) > 0 || other.framesOf(ciFailureSummary(old)) > 0)
	}
	delivered := testwait.Holds(10*time.Second, testwait.Poll, func() bool { return checker.framesOf(current) > 0 })
	if !delivered || testwait.Holds(liveSettle, testwait.Poll, invalid) {
		t.Fatalf("current notice receipts checker=%d, other=%d; old notice receipts checker=%d, other=%d; want 1, 0, 0, 0",
			checker.framesOf(current), other.framesOf(current), checker.framesOf(ciFailureSummary(old)), other.framesOf(ciFailureSummary(old)))
	}
	t.Logf("current notice receipts checker=%d, other=%d; old notice receipts checker=%d, other=%d",
		checker.framesOf(current), other.framesOf(current), checker.framesOf(ciFailureSummary(old)), other.framesOf(ciFailureSummary(old)))
}

func ciFailureSummary(head string) string {
	return fmt.Sprintf("The CI job for check %q failed for %s#%d at %s.", reloadFailureCheck, liveRepo, reloadFailurePull, head)
}

func checkFailureSession(t *testing.T, rig *idleWakeRig, session, issue string, role claim.Role) *idleRigController {
	t.Helper()
	project, err := claim.ProjectToken(strings.SplitN(issue, "-", 2)[0])
	if err != nil {
		t.Fatal(err)
	}
	token, err := claim.NewToken(project, issue, role)
	if err != nil {
		t.Fatal(err)
	}
	receiver := rig.startController(session, true)
	registerCheckFailureSession(t, rig.listener, receiver, string(token))
	return receiver
}

func registerCheckFailureSession(t *testing.T, listener *idleRigListener, receiver *idleRigController, role string) {
	t.Helper()
	receiver.beat(nil)
	if status, body := listener.call("/v1/roles/set", map[string]any{"session_id": receiver.session, "role": role}); status != http.StatusOK {
		t.Fatalf("register role %s = %d %s", role, status, body)
	}
}

func TestOnlyARunningMergerSilencesACIFailure(t *testing.T) {
	t.Parallel()
	for _, c := range []struct {
		name    string
		running []string
		told    bool
	}{
		{"the retro runs", []string{"retro"}, true},
		{"the merger runs", []string{"merger"}, false},
		{"the merger runs beside the retro", []string{"merger", "retro"}, false},
	} {
		t.Run(c.name, func(t *testing.T) {
			t.Parallel()
			st := taskCustodyTestStore(t)
			w := &workflowRuntime{pool: st.Pool(), records: record.NewStore(), bootStore: st, log: quietLogger()}
			snapshot := dispatch.WorkflowSnapshot{
				Issue: custodyTestIssue, Open: true,
				Plan:         &dispatch.WorkflowPlan{Tasks: []dispatch.WorkflowTask{{ID: "work", Role: "implementer"}}},
				Tasks:        []dispatch.WorkflowTaskSlot{{ID: "work", Key: "work", Role: "implementer"}},
				PullRequests: []dispatch.WorkflowPull{{Repository: liveRepo, Number: reloadFailurePull, Head: reloadFailureHead, State: "open"}},
				Checks: []dispatch.WorkflowCheckSet{{Repository: liveRepo, Head: reloadFailureHead, Current: true, Serial: 1,
					Checks: []dispatch.WorkflowCheck{{ID: reloadFailureCheck, State: "no", Reason: "fail", CI: "failure", Cursor: 1}}}},
			}
			for i, role := range c.running {
				key := "generated/" + role + "/1/work"
				snapshot.Tasks = append(snapshot.Tasks, dispatch.WorkflowTaskSlot{ID: key, Key: key, Role: role})
				snapshot.Attempts = append(snapshot.Attempts, dispatch.WorkflowAttempt{ID: fmt.Sprintf("00000000-0000-4000-8000-%012d", i+1),
					TaskKey: key, Current: true, Definition: dispatch.WorkflowTask{ID: key, Role: role}, Launches: []dispatch.WorkflowLaunch{{Number: 1, Session: "session-" + role}}})
			}
			for range 2 {
				if err := w.tellTaskCheckFailures(t.Context(), snapshot); err != nil {
					t.Fatal(err)
				}
			}
			roles := textRows(t, st.Pool(), `select payload->>'role' from outbox where issue = $1 and kind = $2 order by id`,
				snapshot.Issue, string(record.OutboxKindRoleMessage))
			if told := len(roles) == 1 && strings.HasSuffix(roles[0], "-implementer"); told != c.told || !c.told && len(roles) != 0 {
				t.Fatalf("a failed CI job was told to %q while %s, want the implementer told once: %t", roles, c.name, c.told)
			}
		})
	}
}
