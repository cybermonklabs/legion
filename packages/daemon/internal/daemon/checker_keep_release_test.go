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

	"github.com/sjawhar/legion/daemon/internal/claim"
	"github.com/sjawhar/legion/daemon/internal/config"
	"github.com/sjawhar/legion/daemon/internal/phase"
	"github.com/sjawhar/legion/daemon/internal/record"
	"github.com/sjawhar/legion/daemon/internal/testwait"
)

// TestTheDaemonKeepsADoneIssuesCheckerTaskUntilItsCheckClosesAndThenReleasesIt runs a done issue's task release
// (INFRA-10393) in the whole daemon of the idle rig, with the rig's Dispatch stand-in holding the issue's task custody.
// A done child of a running tree and a done, lingering root each hold an implementer task whose worker is the worker
// of the issue's open production check. While the check is open, the daemon reads the done issue's workflow, keeps
// the task held in Dispatch, keeps its process and logs the kept task at info level; a role message reaches the
// same session. When a look reports pass and the check closes, nothing the test does reads the issue again: the
// daemon's own wake after the close (the worker's issue_close, workflow/check.go checkClosed) must release the task
// in Dispatch and log the release. When it does not, the test fails and runs a control: a change to the task in
// Dispatch makes the daemon read the issue, and the release that follows shows that only the wake is missing.
//
// Unlike testWaitingProductionChecker, the test stores the open check before it shows the issue done, so no read of
// the done issue can come before the check is open.
func TestTheDaemonKeepsADoneIssuesCheckerTaskUntilItsCheckClosesAndThenReleasesIt(t *testing.T) {
	t.Parallel()
	names := []string{"running-tree", "done-kept", "lingering-kept"}
	plans := map[string]idleRigPlan{"done-kept": {TakeTurn: true}, "lingering-kept": {TakeTurn: true}}
	parents := map[string]string{"done-kept": "running-tree"}
	clock := &checkerWaitClock{}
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
			look := checkerKeepFirstLook(t, rig, issue, check)
			wake := clock.Now().Add(time.Hour).Truncate(time.Microsecond)
			checkerWaitReport(t, rig, issue, look, "pending", &wake)
			kept := rig.agents.role(issue.key, string(issue.role))

			// Dispatch tells the daemon of a change to the issue's task, so the daemon reads the done issue's workflow
			// while the check is open and waits between its looks.
			checkerKeepNudge(rig, issue)
			checkerKeepWithin(t, fmt.Sprintf("the daemon's release decision for the done issue %s keeping its %s task for the open production check",
				issue.key, issue.role), func() bool {
				return slices.ContainsFunc(checkerKeepLines(rig, issue.key), func(line checkerKeepLine) bool {
					return checkerKeepNames(line.Kept, string(issue.role), "open production check")
				})
			})
			for _, line := range checkerKeepLines(rig, issue.key) {
				if line.Level != "INFO" || checkerKeepNames(line.Released, string(issue.role), "") {
					t.Fatalf("the daemon logged the release decision %+v for %s while its production check is open; want each at INFO, none releasing its %s task",
						line, issue.key, issue.role)
				}
			}
			if attempt, releaseID, held := checkerKeepSlot(rig, issue); !held || attempt == "" || releaseID != "" {
				t.Fatalf("Dispatch holds the %s task of the done issue %s as attempt %q, release %q (slot found %t); want it still held by the team and never released while its check is open",
					issue.role, issue.key, attempt, releaseID, held)
			}
			if c := checkerWaitClaim(t, rig, issue); c.Locator == nil || !c.ProcessEndedAt().IsZero() {
				t.Fatalf("the checker of the done issue %s is %s with process %+v, ended %v; want its process live while its check is open",
					issue.key, c.State, c.Locator, c.ProcessEndedAt())
			}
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
			checkerWaitReport(t, rig, issue, look, "pass", nil)
			if closed := readCheckOpenedAt(t, rig.pool, rig.records, look); closed.Open() || closed.Outcome != record.CheckRecorded {
				t.Fatalf("the check of %s after its pass = %+v, want closed as %s", issue.key, closed, record.CheckRecorded)
			}
			// From here the test reads nothing of the issue into the daemon: the daemon's own wake releases the task.
			released := func() bool {
				checkerWaitEffectsDue(t, rig, issue.key)
				_, releaseID, held := checkerKeepSlot(rig, issue)
				return held && releaseID != "" && slices.ContainsFunc(checkerKeepLines(rig, issue.key), func(line checkerKeepLine) bool {
					return checkerKeepNames(line.Released, string(issue.role), "done")
				})
			}
			if !testwait.Holds(testwait.Bounded(t, 3*time.Minute, testwait.Margin()), idleRigPoll, released) {
				t.Errorf("the daemon did not release the %s task of the done issue %s in Dispatch, or log the release, within 3m after its last open check closed, with nothing else reading the issue",
					issue.role, issue.key)
				// The control: once Dispatch tells the daemon of a change to the task, the daemon reads the issue and
				// releases the task, so the release itself works and only the daemon's own wake after the close is missing.
				checkerKeepNudge(rig, issue)
				checkerKeepWithin(t, fmt.Sprintf("the release of the %s task of the done issue %s after Dispatch's change to it (the control)",
					issue.role, issue.key), released)
			}
			checkerKeepWithin(t, "the process of the released checker of "+issue.key+" ended", func() bool {
				checkerWaitEffectsDue(t, rig, issue.key)
				c := checkerWaitClaim(t, rig, issue)
				return c.Locator == nil
			})
		})
	}
	wait()
	rig.kube.requireServed(t)
}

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

// checkerKeepSlot reads the slot of the issue's role task in the rig's Dispatch stand-in: the attempt that holds it
// and the release that last closed it, which stays once the daemon has released the task.
func checkerKeepSlot(r *idleWakeRig, issue idleRigIssue) (attempt, releaseID string, held bool) {
	r.board.mu.Lock()
	defer r.board.mu.Unlock()
	work := r.board.taskWork[issue.key]
	if work == nil {
		return "", "", false
	}
	slot := work.slot(string(issue.role))
	if slot == nil {
		return "", "", false
	}
	return slot.attempt, slot.releaseID, true
}

// checkerKeepNudge publishes a workflow.task.changed event of the issue's role task, as Dispatch's outbox does, on
// which the daemon reads the issue's workflow again.
func checkerKeepNudge(r *idleWakeRig, issue idleRigIssue) {
	r.board.mu.Lock()
	defer r.board.mu.Unlock()
	r.board.announceTaskChangeLocked(issue.key, string(issue.role), map[string]string{"kind": "user", "id": "operator"})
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
