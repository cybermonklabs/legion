package daemon

import (
	"crypto/rand"
	"encoding/json"
	"fmt"
	"slices"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/sjawhar/envoy/dispatchwire/report"

	"github.com/sjawhar/legion/daemon/internal/claim"
	"github.com/sjawhar/legion/daemon/internal/config"
	"github.com/sjawhar/legion/daemon/internal/dispatch"
	"github.com/sjawhar/legion/daemon/internal/phase"
	"github.com/sjawhar/legion/daemon/internal/record"
	"github.com/sjawhar/legion/daemon/internal/supervise"
	"github.com/sjawhar/legion/daemon/internal/testwait"
)

// TestTheDaemonKeepsADoneIssuesCheckerTaskUntilItsCheckClosesAndThenReleasesIt runs a done issue's task release
// (INFRA-10393) in the whole daemon of the idle rig, with the rig's task work (idle_rig_task_test.go) holding the
// issue's task custody as Dispatch does. A done child of a running tree and a done, lingering root each hold an
// implementer task whose worker is the worker of the issue's open production check.
//
// While the check is open, the daemon reads the done issue's workflow and keeps the task held in Dispatch, keeps its
// launch and its process, and logs the kept task at info level; a role message reaches the same session, and the next
// look reaches the same process. When that look reports pass and the check closes, nothing the test does reads the
// issue again: the daemon's own wake after the close (the worker's issue_close, workflow/check.go checkClosed) must
// release the task in Dispatch and log the release. Then the daemon ends the task's launch and its process, and
// Dispatch's slot is closed once: the daemon neither opens it again nor takes the task again.
//
// When the wake does not come, the test fails and runs a control: a change to the task in Dispatch makes the daemon
// read the issue, and the release that follows shows that only the wake is missing.
//
// Unlike testWaitingProductionChecker, the test stores the open check before it shows the issue done, so no read of
// the done issue can come before the check is open.
func TestTheDaemonKeepsADoneIssuesCheckerTaskUntilItsCheckClosesAndThenReleasesIt(t *testing.T) {
	t.Parallel()
	names := []string{"running-tree", "done-kept", "lingering-kept"}
	plans := map[string]idleRigPlan{"done-kept": {TakeTurn: true}, "lingering-kept": {TakeTurn: true}}
	parents := map[string]string{"done-kept": "running-tree"}
	clock := &checkerWaitClock{}
	// The implementer reports its task before its issue is done (reportTask), and a plan with no unfinished task makes
	// the daemon ask Dispatch to close the issue (core/taskgraph/decide.go). So its task merges, as in
	// testWaitingProductionChecker: a merging task stays unfinished from its report until Dispatch shows its merge.
	rig := newIdleWakeRigWith(t, idleRigOptions{Clock: clock, Parents: parents, parallelStarts: true, outboxSweep: idleRigTick,
		MergingRole: claim.RoleImplementer, BeforeBoot: func(r *idleWakeRig) {
			r.cfg.Projects[r.cfg.Project] = config.Project{ProductionCheck: claim.RoleImplementer}
			r.cfg.ProductionCheckBound = 2 * time.Hour
		}}, plans, names...)
	cases := rig.issues[1:]

	var mu sync.Mutex
	checks := map[string]record.ProductionCheck{}
	sessions := map[string]idleRigRole{}
	run, wait := subtestsAtOnce(t)
	for _, issue := range cases {
		run(issue.name, func(t *testing.T) {
			standing := strings.TrimSuffix(issue.name, "-kept")
			rig.reportTask(t, issue)
			check := checkerKeepOpen(t, rig, issue)
			checkerKeepStand(t, rig, issue, standing)

			// Dispatch tells the daemon of a change to the issue's task, so the daemon reads the done issue's workflow
			// with its check open. Its decision either keeps the checker's task or releases it in Dispatch.
			checkerKeepNudge(rig, issue)
			checkerKeepWithin(t, fmt.Sprintf("the daemon's release decision for the done issue %s with its production check open: a line keeping its %s task, or the task released in Dispatch",
				issue.key, issue.role), func() bool {
				_, releaseID, closed := checkerKeepSlot(rig, issue)
				return closed || releaseID != "" || slices.ContainsFunc(checkerKeepLines(rig, issue.key), func(line checkerKeepLine) bool {
					return checkerKeepNames(line.Kept, string(issue.role), "open production check") || checkerKeepNames(line.Released, string(issue.role), "")
				})
			})
			checkerKeepHeld(t, rig, issue, "the done issue's reconcile with its production check open")
			checkerKeepKeptLine(t, rig, issue)

			look := checkerKeepFirstLook(t, rig, issue, check)
			wake := clock.Now().Add(time.Hour).Truncate(time.Microsecond)
			checkerWaitReport(t, rig, issue, look, "pending", &wake)
			kept := rig.agents.role(issue.key, string(issue.role))

			// The daemon reads the done issue again while its check waits between its looks, and still keeps the task.
			checkerKeepNudge(rig, issue)
			testwait.Holds(checkerKeepSettle, idleRigPoll, func() bool { return checkerKeepProblem(t, rig, issue) != "" })
			checkerKeepHeld(t, rig, issue, "the daemon's reads of the done issue while its check waits between its looks")
			checkerKeepKeptLine(t, rig, issue)

			message := issue.name + "/kept/role"
			checkerWaitSend(t, rig, nil, issue, "role", message)
			checkerWaitReceipt(t, rig, issue, message, kept.Session)
			if got := rig.agents.role(issue.key, string(issue.role)); got.Registered != kept.Registered {
				t.Fatalf("the message to the kept checker of %s started a process: registrations %d -> %d", issue.key, kept.Registered, got.Registered)
			}
			mu.Lock()
			checks[issue.key], sessions[issue.key] = look, kept
			mu.Unlock()
		})
	}
	wait()
	if t.Failed() {
		return
	}

	clock.ahead.Store(int64(61 * time.Minute))
	run, wait = subtestsAtOnce(t)
	for _, issue := range cases {
		run(issue.name, func(t *testing.T) {
			check, kept := checks[issue.key], sessions[issue.key]
			baseline := len(rig.agents.prompts(issue.key, string(issue.role)))
			checkerWaitDue(t, rig, check, "check_wake")
			look := checkerWaitLook(t, rig, check, check.Looks+1, false, baseline)
			if got := rig.agents.role(issue.key, string(issue.role)); got.Registered != kept.Registered || got.Session != kept.Session {
				t.Fatalf("the next look of the kept checker of %s started a process: registrations %d -> %d, session %s -> %s",
					issue.key, kept.Registered, got.Registered, kept.Session, got.Session)
			}
			checkerKeepHeld(t, rig, issue, "the next look of the done issue's open check")
			changes := checkerKeepDaemonChanges(rig, issue)

			checkerWaitReport(t, rig, issue, look, "pass", nil)
			if closed := readCheckOpenedAt(t, rig.pool, rig.records, look); closed.Open() || closed.Outcome != record.CheckRecorded {
				t.Fatalf("the check of %s after its pass = %+v, want closed as %s", issue.key, closed, record.CheckRecorded)
			}
			// From here the test reads nothing of the issue into the daemon: the daemon's own wake releases the task.
			released := func() bool {
				checkerWaitEffectsDue(t, rig, issue.key)
				_, releaseID, closed := checkerKeepSlot(rig, issue)
				return closed && releaseID != "" && slices.ContainsFunc(checkerKeepLines(rig, issue.key), func(line checkerKeepLine) bool {
					return checkerKeepNames(line.Released, string(issue.role), "the issue is done")
				})
			}
			if !testwait.Holds(testwait.Bounded(t, 3*time.Minute, testwait.Margin()), idleRigPoll, released) {
				t.Errorf("the close of the production check of the done issue %s woke no release of its %s task: within 3m Dispatch did not close the task, or the daemon did not log the release, with nothing else reading the issue",
					issue.key, issue.role)
				// The control: once Dispatch tells the daemon of a change to the task, the daemon reads the issue and
				// releases the task, so the release itself works and only the daemon's own wake after the close is missing.
				checkerKeepNudge(rig, issue)
				checkerKeepWithin(t, fmt.Sprintf("the release of the %s task of the done issue %s after Dispatch's change to it (the control)",
					issue.role, issue.key), released)
			}
			checkerKeepWithin(t, "the process of the released checker of "+issue.key+" ended", func() bool {
				checkerWaitEffectsDue(t, rig, issue.key)
				c := checkerWaitClaim(t, rig, issue)
				return c.State == supervise.StateQueued && c.Locator == nil
			})
			checkerKeepWithin(t, fmt.Sprintf("the daemon ending the launch of the released %s task of %s", issue.role, issue.key), func() bool {
				unended, total := checkerKeepLaunches(t, rig, issue)
				return total > 0 && unended == 0
			})

			// Dispatch closed the task once: the daemon's reads after the close, the one the close's own change
			// causes included, neither open the task again nor take it again.
			_, releaseID, _ := checkerKeepSlot(rig, issue)
			testwait.Holds(checkerKeepSettle, idleRigPoll, func() bool {
				_, now, closed := checkerKeepSlot(rig, issue)
				return !closed || now != releaseID || checkerKeepDaemonChanges(rig, issue) != changes+1
			})
			if got := checkerKeepDaemonChanges(rig, issue) - changes; got != 1 {
				t.Errorf("the daemon changed the %s task of the done issue %s %d times in Dispatch after its last look, want once: its close",
					issue.role, issue.key, got)
			}
			if _, now, closed := checkerKeepSlot(rig, issue); !closed || now != releaseID {
				t.Errorf("Dispatch's %s task of %s is closed %t with release %q after the close, want it closed with release %q",
					issue.role, issue.key, closed, now, releaseID)
			}
		})
	}
	wait()
	rig.kube.requireServed(t)
}

// checkerKeepSettle is how long the test watches a state it has reached for a change the daemon should not make.
const checkerKeepSettle = 3 * time.Second

// checkerKeepLine is one info line in which the daemon names the tasks of a done issue it released and the tasks it
// kept, each with why.
type checkerKeepLine struct {
	Level    string   `json:"level"`
	Msg      string   `json:"msg"`
	Issue    string   `json:"issue"`
	Released []string `json:"released"`
	Kept     []string `json:"kept"`
}

// checkerKeepLines reads the daemon's lines that name a release decision of the issue.
func checkerKeepLines(r *idleWakeRig, issue string) []checkerKeepLine {
	var lines []checkerKeepLine
	for _, raw := range strings.Split(r.logs.String(), "\n") {
		var line checkerKeepLine
		if raw == "" || json.Unmarshal([]byte(raw), &line) != nil {
			continue
		}
		if line.Issue == issue && strings.HasPrefix(line.Msg, "task release:") {
			lines = append(lines, line)
		}
	}
	return lines
}

// checkerKeepNames says whether one of entries names the task with a reason that contains words.
func checkerKeepNames(entries []string, task, words string) bool {
	return slices.ContainsFunc(entries, func(entry string) bool {
		return strings.HasPrefix(entry, task+" ") && strings.Contains(entry, words)
	})
}

// checkerKeepKeptLine fails the test unless the daemon logged, at info level, a release decision of the issue that
// keeps its role task for the open production check, and no decision that releases that task.
func checkerKeepKeptLine(t *testing.T, r *idleWakeRig, issue idleRigIssue) {
	t.Helper()
	lines := checkerKeepLines(r, issue.key)
	if !slices.ContainsFunc(lines, func(line checkerKeepLine) bool {
		return checkerKeepNames(line.Kept, string(issue.role), "open production check")
	}) {
		t.Fatalf("the daemon logged no release decision for the done issue %s keeping its %s task for the open production check: %+v",
			issue.key, issue.role, lines)
	}
	for _, line := range lines {
		if line.Level != "INFO" || checkerKeepNames(line.Released, string(issue.role), "") {
			t.Fatalf("the daemon logged the release decision %+v for %s while its production check is open; want each at INFO, none releasing its %s task",
				line, issue.key, issue.role)
		}
	}
}

// checkerKeepSlot reads the role task of the issue in the rig's Dispatch stand-in: the attempt that holds it, the
// release that closed its slot, and whether its slot is closed. The attempt stays once the daemon has released the
// task; only a reopen of the slot moves it to the task's earlier attempts (idleRigTaskWork.release).
func checkerKeepSlot(r *idleWakeRig, issue idleRigIssue) (attempt, releaseID string, closed bool) {
	r.tasks.mu.Lock()
	defer r.tasks.mu.Unlock()
	for _, given := range r.tasks.held[issue.key] {
		if given.key == string(issue.role) {
			attempt = given.attempt
		}
	}
	slot := r.tasks.slots[issue.key+"/"+string(issue.role)]
	return attempt, slot.releaseID, slot.closed
}

// checkerKeepProblem says what keeps the role task of the done issue from standing kept, or "" when it stands kept:
// Dispatch still holds the task by its attempt and never released it, the worker's process is live, and the daemon
// has not ended the task's launch.
func checkerKeepProblem(t *testing.T, r *idleWakeRig, issue idleRigIssue) string {
	t.Helper()
	if attempt, releaseID, closed := checkerKeepSlot(r, issue); attempt == "" || closed || releaseID != "" {
		return fmt.Sprintf("Dispatch's %s task of the done issue %s is attempt %q, closed %t, release %q; want it held by its attempt and never released while its production check is open",
			issue.role, issue.key, attempt, closed, releaseID)
	}
	if c := checkerWaitClaim(t, r, issue); c.Locator == nil || !c.ProcessEndedAt().IsZero() {
		return fmt.Sprintf("the checker of the done issue %s is %s with process %+v, ended %v; want its process live while its production check is open",
			issue.key, c.State, c.Locator, c.ProcessEndedAt())
	}
	if unended, total := checkerKeepLaunches(t, r, issue); unended == 0 {
		return fmt.Sprintf("the daemon ended every launch (%d) of the %s task of the done issue %s; want its launch running while its production check is open",
			total, issue.role, issue.key)
	}
	return ""
}

// checkerKeepHeld fails the test unless the role task of the done issue stands kept (checkerKeepProblem).
func checkerKeepHeld(t *testing.T, r *idleWakeRig, issue idleRigIssue, why string) {
	t.Helper()
	if problem := checkerKeepProblem(t, r, issue); problem != "" {
		t.Fatalf("%s: %s", why, problem)
	}
}

// checkerKeepLaunches counts the daemon's launches of the issue's role task that have not ended, and all of them.
func checkerKeepLaunches(t *testing.T, r *idleWakeRig, issue idleRigIssue) (unended, total int) {
	t.Helper()
	if err := r.pool.QueryRow(t.Context(), `select count(*) filter (where ended_at is null), count(*) from task_agent_launches
		where issue = $1 and task_key = $2`, issue.key, string(issue.role)).Scan(&unended, &total); err != nil {
		t.Fatalf("read the launches of the %s task of %s: %v", issue.role, issue.key, err)
	}
	return unended, total
}

// checkerKeepDaemonChanges counts the changes of the issue's role task that the daemon's own session made in the rig's
// Dispatch stand-in, as its event log holds them: the take of the task, and each close or reopen of its slot
// (idleRigTaskWork.custodyChanged).
func checkerKeepDaemonChanges(r *idleWakeRig, issue idleRigIssue) int {
	r.board.mu.Lock()
	defer r.board.mu.Unlock()
	changes := 0
	for _, raw := range r.board.events[issue.key] {
		var event struct {
			Type  string `json:"type"`
			Actor struct {
				Kind string `json:"kind"`
				ID   string `json:"id"`
			} `json:"actor"`
			Payload struct {
				Task string `json:"task"`
			} `json:"payload"`
		}
		if json.Unmarshal(raw, &event) != nil {
			continue
		}
		if event.Type == report.TaskChangedEvent && event.Payload.Task == string(issue.role) &&
			event.Actor.Kind == "session" && event.Actor.ID == dispatch.DaemonSession(issue.key) {
			changes++
		}
	}
	return changes
}

// checkerKeepNudge stores and publishes a workflow.task.changed event of the issue's role task, by an operator, as
// Dispatch's outbox does; on it the daemon reads the issue's workflow again (intake taskIssueHint).
func checkerKeepNudge(r *idleWakeRig, issue idleRigIssue) {
	r.tasks.mu.Lock()
	publish := r.tasks.taskChangedLocked(issue.key, string(issue.role), map[string]string{"kind": "user", "id": "operator"})
	r.tasks.mu.Unlock()
	publish()
}

// checkerKeepWithin waits at most three minutes for condition, so a run without the change fails in its own time.
func checkerKeepWithin(t *testing.T, what string, condition func() bool) {
	t.Helper()
	testwait.WithinPolling(t, testwait.Bounded(t, 3*time.Minute, testwait.Margin()), idleRigPoll, what, condition)
}

// checkerKeepOpen stores an open production check of the issue's merge whose role is the issue's role, at its first
// look, before the issue closes; checkerKeepFirstLook starts that look.
func checkerKeepOpen(t *testing.T, r *idleWakeRig, issue idleRigIssue) record.ProductionCheck {
	t.Helper()
	read := readIssue(t, r.pool, issue.key)
	check := openCheck(*read, idleRigHead(issue.key))
	check.Role = issue.role
	check.OpenedAt = r.clock.Now().Add(time.Microsecond).UTC().Truncate(time.Microsecond)
	check.BoundAt = check.OpenedAt.Add(2 * time.Hour)
	check.LookWakeAt, check.LastWakeAt = &check.OpenedAt, &check.OpenedAt
	check.LookID, check.LookIDOpenedAt, check.LookIDLook = rand.Text(), check.OpenedAt, 1
	check.Generation, check.OpenedGeneration, check.Number, check.Repo = read.Generation, read.Generation, 1, liveRepo
	read.Merge = record.Merge{Repo: liveRepo, Number: 1, SHA: check.MergeSHA, Head: check.MergeSHA, Base: "main", MergedAt: check.OpenedAt.Add(-time.Minute)}
	putOutboxIssue(t, r.pool, r.records, *read)
	putProductionCheck(t, r.pool, r.records, check)
	return check
}

// checkerKeepStand shows the issue done in the daemon's records and then in Dispatch, as checkerWaitStanding does after
// its report, and a lingering root's linger. The records come first: a read of the issue that sees Dispatch's done
// while its record still runs again would find no check that can run in it (ProductionCheck.CanRunIn).
func checkerKeepStand(t *testing.T, r *idleWakeRig, issue idleRigIssue, standing string) {
	t.Helper()
	var until *time.Time
	if standing == "lingering" {
		value := r.clock.Now().Add(idleRigLinger)
		until = &value
	}
	if _, err := r.pool.Exec(t.Context(), `update issues set phase = $2, status = 'done', linger_until = $3 where key = $1`,
		issue.key, string(phase.Done), until); err != nil {
		t.Fatal(err)
	}
	r.board.mu.Lock()
	if r.board.unreadChecks == nil {
		r.board.unreadChecks = map[string]bool{}
	}
	r.board.unreadChecks[issue.key] = false
	r.board.mu.Unlock()
	if issue.key == issue.tree {
		r.board.show(issue.key, "done")
	} else {
		r.board.place(issue.key, "done", issue.tree, false)
	}
	if until != nil {
		read := readIssue(t, r.pool, issue.key)
		enqueueOutbox(t, r.pool, r.records, mustOutboxRow(t, issue.key, record.LingerClose{Generation: read.Generation}, *until))
	}
}

// checkerKeepFirstLook starts the first look of the check stored before the close, as checkerWaitOpen does, and
// waits for it to reach the checking process.
func checkerKeepFirstLook(t *testing.T, r *idleWakeRig, issue idleRigIssue, check record.ProductionCheck) record.ProductionCheck {
	t.Helper()
	baseline := len(r.agents.prompts(issue.key, string(issue.role)))
	read := readIssue(t, r.pool, issue.key)
	row := record.SuperviseRequest{Op: "start", Tree: issue.tree, Role: issue.role, Generation: read.Generation,
		CheckLook: 1, CheckOpenedAt: check.OpenedAt, LookID: check.LookID,
		Task: fmt.Sprintf("Production check of %s. Look 1.\nLook id: %s\n", issue.key, check.LookID)}
	enqueueOutbox(t, r.pool, r.records, mustOutboxRow(t, issue.key, row, r.clock.Now()))
	enqueueOutbox(t, r.pool, r.records, mustOutboxRow(t, issue.key, record.CheckBound{OpenedAt: check.OpenedAt}, check.BoundAt))
	return checkerWaitLook(t, r, check, 1, false, baseline)
}
