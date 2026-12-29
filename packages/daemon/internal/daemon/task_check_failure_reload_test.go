package daemon

import (
	"cmp"
	"context"
	"encoding/json"
	"fmt"
	"net/http"
	"slices"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/jackc/pgx/v5"

	"github.com/sjawhar/envoy/dispatchwire/report"

	"github.com/sjawhar/legion/daemon/internal/claim"
	"github.com/sjawhar/legion/daemon/internal/dispatch"
	"github.com/sjawhar/legion/daemon/internal/phase"
	"github.com/sjawhar/legion/daemon/internal/record"
	"github.com/sjawhar/legion/daemon/internal/store"
	"github.com/sjawhar/legion/daemon/internal/testwait"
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
	reloadFailureConcealed = "HHH-7-concealed"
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
	// hidden marks the pull request as one that the project may not see, and gives its title and branch the words of
	// the issue that hides it.
	hidden bool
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
		{name: "the implementer hears of a hidden pull request by its address", roles: []string{"implementer", "tester"}, hidden: true,
			recipient: "implementer"},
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
	if strings.Contains(message.Body, reloadFailureConcealed) {
		t.Fatalf("the daemon passed on the words of the hidden pull request: %q", message.Body)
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

// seedReloadRoot records the issue in the daemon and lets it read the issue's events. The daemon uses no workflow
// before it has read each event that it missed up to the workflow's revision.
func seedReloadRoot(r *busRig, issue string) {
	root := r.rootAt(issue, phase.Implementing)
	r.seedRoot(root)
	r.board.feed(issue, root.LastDispatchSeq)
}

func reloadFailureSnapshot(r *busRig, issue string, c reloadFailureCase, failed bool) map[string]any {
	project := r.cfg.Project
	r.board.mu.Lock()
	last := r.board.lastSeq(issue)
	r.board.mu.Unlock()
	revision, state, reason, ciCase, head := int64(900), "unknown", "ci", "", reloadFailureHead
	if failed {
		revision, state, reason, ciCase = 1000, c.result[0], c.result[1], c.result[2]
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
			"readiness_revision": revision, "ready": false, "launch_ready": false, "cancelled": false}
		if role == c.running {
			attempt := fmt.Sprintf("00000000-0000-4000-8000-%012d", i+1)
			slot["attempt"] = attempt
			if c.team != "" {
				slot["team_run"] = c.team
			}
			run := map[string]any{"id": attempt, "task": id, "task_key": key, "team_run": cmp.Or(c.team, reloadFailureTeam),
				"team_project": project, "plan_id": reloadFailurePlan, "current": true, "definition": definition, "inputs": []any{},
				"launches": []any{map[string]any{"number": 1, "retired": false}}, "findings": []any{}, "independent_for": []any{}}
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
		sets = append(sets, map[string]any{"repository": repo, "head": head, "serial": revision, "current": !c.elsewhere,
			"checks": []any{map[string]any{"id": reloadFailureCheck, "state": st, "reason": re, "ci_case": ca, "event_cursor": revision}}})
		pull := map[string]any{"repository": repo, "number": reloadFailurePull + i, "head": reloadFailureHead,
			"state": "open", "base": "main", "protected": false}
		if c.hidden {
			pull["hidden_from_project"], pull["title"], pull["original_branch"] = true, reloadFailureConcealed, reloadFailureConcealed
		}
		pulls = append(pulls, pull)
	}
	return map[string]any{
		"issue": issue, "project": project, "revision": last, "repository": liveRepo, "open": true,
		"status": "in_progress", "labeled": true,
		"approval":  map[string]any{"required": false, "approved": true, "revision": revision, "cited": []any{}},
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

// A pull request that Dispatch hides from the project reaches its daemon alone, and the daemon passes
// on its address and commits. The title, the text and the branch can each name the hidden issue.
func TestARepairOfAHiddenPullRequestIsToldItsAddressAndNoneOfItsWords(t *testing.T) {
	t.Parallel()
	const job, log = "Linux / build", "https://example.invalid/runs/123/job/456"
	const words = reloadFailureConcealed
	attempt := report.TaskAttempt{ID: custodyTestAttempt, Task: "work", TaskKey: "default/work", Current: true, FixCheck: reloadFailureCheck,
		Definition: report.AttemptPlanTask{ID: "work", Role: "implementer"}}
	failure := report.TaskCIFailure{Source: "earlier", Fix: attempt.ID, Round: "round", Repository: liveRepo, Head: reloadFailureHead,
		Check: reloadFailureCheck, Serial: 1, JobName: new(job), LogURL: new(log)}
	encoded, err := json.Marshal(report.TaskWorkflow{Issue: custodyTestIssue, Project: "LEGION", Open: true,
		Tasks:    []report.TaskSlot{{ID: "work", Key: attempt.TaskKey, Role: "implementer", Attempt: attempt.ID}},
		Attempts: []report.TaskAttempt{attempt},
		PullRequests: []report.TaskPull{{Repository: liveRepo, Number: reloadFailurePull, RepositoryID: 100, PullID: 200, Head: reloadFailureHead,
			State: "open", Base: "main", OriginalBranch: words, OriginalAuthor: words, HiddenFromProject: true}},
		Checks: []report.TaskCheckSet{{Repository: liveRepo, Head: reloadFailureHead, Serial: 1, Current: true,
			Checks: []report.TaskCheck{{ID: reloadFailureCheck, State: "no", Reason: "fail", CI: "failure", Cursor: 1}}}},
		CIFailures: []report.TaskCIFailure{failure}})
	if err != nil {
		t.Fatal(err)
	}
	var answer map[string]any
	if err := json.Unmarshal(encoded, &answer); err != nil {
		t.Fatal(err)
	}
	pull := answer["pull_requests"].([]any)[0].(map[string]any)
	pull["title"], pull["body"], pull["head_ref"] = words, words, words
	if encoded, err = json.Marshal(answer); err != nil {
		t.Fatal(err)
	}
	var snapshot dispatch.WorkflowSnapshot
	if err := json.Unmarshal(encoded, &snapshot); err != nil {
		t.Fatal(err)
	}
	snapshot.Plan = &dispatch.WorkflowPlan{Tasks: []dispatch.WorkflowTask{{ID: "work", Role: "implementer"}}}

	brief := renderTaskLaunchBrief(snapshot, snapshot.Attempts[0],
		store.SavedTaskLaunch{TaskLaunch: claim.TaskLaunch{Issue: custodyTestIssue, Task: "work", Attempt: attempt.ID, Launch: 1}},
		report.Confirmation{Placement: &report.Placement{Repository: liveRepo, PullRequest: reloadFailurePull, Revision: reloadFailureHead, RepositoryID: 100, PullID: 200}}, false)
	for _, want := range []string{
		fmt.Sprintf("Assigned pull request: %s#%d.", liveRepo, reloadFailurePull),
		fmt.Sprintf("CI check %s failed in %s at revision %s on job %s.\n[Job log](%s)", reloadFailureCheck, liveRepo, reloadFailureHead, job, log),
	} {
		if !strings.Contains(brief, want) {
			t.Errorf("the repair's start text omits %q:\n%s", want, brief)
		}
	}
	if strings.Contains(brief, words) {
		t.Errorf("the repair's start text passes on the hidden pull request's words:\n%s", brief)
	}

	st := taskCustodyTestStore(t)
	w := &workflowRuntime{pool: st.Pool(), records: record.NewStore(), bootStore: st, log: quietLogger()}
	if err := w.tellTaskCheckFailures(t.Context(), snapshot); err != nil {
		t.Fatal(err)
	}
	var notices []string
	if err := st.Pool().QueryRow(t.Context(), `select array(select payload->>'body' from outbox where issue = $1 and kind = $2 order by id)`,
		custodyTestIssue, string(record.OutboxKindRoleMessage)).Scan(&notices); err != nil {
		t.Fatal(err)
	}
	want := fmt.Sprintf("The CI job for check %q failed for %s#%d at %s.\nEvidence: dispatch://%s/artifact/verification-md#b-%s",
		reloadFailureCheck, liveRepo, reloadFailurePull, reloadFailureHead, custodyTestIssue, reloadFailureCheck)
	if !slices.Equal(notices, []string{want}) {
		t.Errorf("the failed check queued %q, want only %q", notices, want)
	}
}
