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

	"github.com/sjawhar/legion/daemon/internal/claim"
	"github.com/sjawhar/legion/daemon/internal/phase"
	"github.com/sjawhar/legion/daemon/internal/record"
	"github.com/sjawhar/legion/daemon/internal/testwait"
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
	name      string
	roles     []string
	running   string
	finished  bool
	result    [3]string
	elsewhere bool
	restart   bool
	launched  claim.Agent
	team      string
	recipient string
	alsoRepos []string
}

var reloadFailureFailed = [3]string{"no", "fail", "failure"}

// TestACIFailureDispatchRecordsWhileTheDaemonRunsReachesOneRoleOnce boots the daemon through run over a task issue whose
// open pull request carries the check "build". While the daemon runs, Dispatch records the check's result at the pull
// request's head, so the task workflow shows it, and Dispatch publishes check.state_changed. A failure tells the
// implementer, the tester when the plan has no implementer, or the architect when it has neither, once. A running
// merger handles the failure, so no one hears of it then, and the implementer hears of it once the merger has finished.
// A pending or unknown result, a job that ended with no result, a case outside the event's schema and a failure at a
// head that is not the pull request's tell no one. A running implementer hears of it through its own launch's claim. The
// same event again, a second identical event and a restart tell no one again.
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
	r.seedRoot(r.rootAt(issue, phase.Implementing))
	recordOutboxWrites(t, r.st.Pool())
	var launchedClaim claim.Token
	if c.launched != "" {
		project, err := claim.ProjectToken(r.rootAt(issue, phase.Implementing).Project)
		if err != nil {
			t.Fatal(err)
		}
		if launchedClaim, err = claim.AgentToken(project, issue, c.launched); err != nil {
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
			take.TeamRun, launchedClaim); err != nil {
			t.Fatalf("record the running launch of the implementer task of %s: %v", issue, err)
		}
		c.team = take.TeamRun
	}
	var mu sync.Mutex
	failed, reads := false, 0
	cutoverBoard(r, func(w http.ResponseWriter, req *http.Request) bool {
		if !cutoverSnapshot(req, issue) {
			return false
		}
		mu.Lock()
		reads++
		snapshot := reloadFailureSnapshot(r.cfg.Project, issue, c, failed)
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
	seq := int64(10)
	publishFailure := func() busEvent {
		seq++
		event := r.event(issue, "check.state_changed", seq, busSession, map[string]any{
			"issue": issue, "repo": liveRepo, "head": reloadFailureHead, "check": reloadFailureCheck, "state": c.result[0],
			"reason": c.result[1], "ci_case": c.result[2], "checks": []string{reloadFailureCheck}, "roles": []string{},
			"pull_requests": []int{reloadFailurePull},
		})
		r.store(event)
		r.publish(event)
		return event
	}
	reloadAfter := func(what string, from int) {
		t.Helper()
		testwait.Eventually(t, what, func() bool { return readsNow() > from })
	}
	toldTwice := func() bool { return len(told()) > 1 }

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
	if c.restart {
		r.restart(nil)
		testwait.Eventually(t, "the daemon's second boot to end", func() bool { return len(r.lines("legion daemon started", nil)) == 2 })
		from = readsNow()
		publishFailure()
		reloadAfter("the restarted daemon to reload the workflow", from)
		if testwait.Holds(5*time.Second, testwait.Poll, toldTwice) {
			t.Fatalf("after a restart the same check and revision told %d times: %+v", len(told()), told())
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
}

// TestACIFailureAtOneHeadAndCheckReachesEachIssueAndEachRepository boots the daemon through run. While it runs, Dispatch
// records that the check "build" failed at one head sha for two issues of one repository, or for the pull requests of
// one issue in two repositories. Each issue and each repository is told: one notice does not stand for another.
func TestACIFailureAtOneHeadAndCheckReachesEachIssueAndEachRepository(t *testing.T) {
	t.Parallel()
	t.Run("two issues of one repository are both told", func(t *testing.T) {
		t.Parallel()
		testCIFailureKeyScope(t, true)
	})
	t.Run("two repositories of one issue are both told", func(t *testing.T) {
		t.Parallel()
		testCIFailureKeyScope(t, false)
	})
}

func testCIFailureKeyScope(t *testing.T, twoIssues bool) {
	r := newBusRig(t)
	c := reloadFailureCase{roles: []string{"implementer"}, result: reloadFailureFailed}
	issues := []string{r.key(3)}
	if twoIssues {
		issues = append(issues, r.key(4))
	} else {
		c.alsoRepos = []string{reloadFailureOtherRepo}
	}
	for _, issue := range issues {
		r.seedRoot(r.rootAt(issue, phase.Implementing))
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
			snapshot := reloadFailureSnapshot(r.cfg.Project, issue, c, failed[issue])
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
	seq := int64(10)
	for _, issue := range issues {
		mu.Lock()
		failed[issue] = true
		mu.Unlock()
		for i, repo := range append([]string{liveRepo}, c.alsoRepos...) {
			want = append(want, fmt.Sprintf("%s: The CI job for check %q failed for %s#%d at %s.", issue, reloadFailureCheck, repo, reloadFailurePull+i, reloadFailureHead))
			seq++
			event := r.event(issue, "check.state_changed", seq, busSession, map[string]any{
				"issue": issue, "repo": repo, "head": reloadFailureHead, "check": reloadFailureCheck, "state": "no",
				"reason": "fail", "ci_case": "failure", "checks": []string{reloadFailureCheck}, "roles": []string{},
				"pull_requests": []int{reloadFailurePull + i},
			})
			r.store(event)
			r.publish(event)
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
	if !twoIssues && !testwait.Holds(time.Minute, testwait.Poll, toldEach) {
		t.Fatalf("one issue with check %s failed at %s in two repositories was told %q, want each repository told once: %q", reloadFailureCheck, reloadFailureHead, told(), want)
	}
}

func reloadFailureSnapshot(project, issue string, c reloadFailureCase, failed bool) map[string]any {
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
		sets = append(sets, map[string]any{"repository": repo, "head": head, "serial": revision, "current": !c.elsewhere,
			"checks": []any{map[string]any{"id": reloadFailureCheck, "state": state, "reason": reason, "ci_case": ciCase, "event_cursor": revision}}})
		pulls = append(pulls, map[string]any{"repository": repo, "number": reloadFailurePull + i, "head": reloadFailureHead,
			"state": "open", "base": "main", "protected": false})
	}
	return map[string]any{
		"issue": issue, "project": project, "revision": revision, "repository": liveRepo, "open": true,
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
