package daemon

import (
	"cmp"
	"context"
	"fmt"
	"maps"
	"net/http"
	"slices"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"github.com/jackc/pgx/v5"

	"github.com/sjawhar/legion/daemon/internal/api"
	"github.com/sjawhar/legion/daemon/internal/claim"
	"github.com/sjawhar/legion/daemon/internal/dispatch"
	"github.com/sjawhar/legion/daemon/internal/record"
	"github.com/sjawhar/legion/daemon/internal/runtime"
	"github.com/sjawhar/legion/daemon/internal/store"
	"github.com/sjawhar/legion/daemon/internal/supervise"
	"github.com/sjawhar/legion/daemon/internal/testwait"
)

func (m *projectMove) checkMove(t *testing.T, rd *moveRelease, refusedImage bool) {
	t.Helper()
	r := m.rig
	release := rd.release
	if release.FinishedAt == nil || release.ID == 0 {
		t.Fatalf("the %s release %+v did not finish", rd.name, release)
	}
	if rd.command.code != 0 {
		t.Errorf("the %s release exited %d, want 0", rd.name, rd.command.code)
	}
	for _, issue := range []idleRigIssue{m.changed, m.committed, m.silent, m.clean, m.turn, m.old} {
		line := releaseLine(t, release, issue.pod)
		if line.Outcome != api.ReleaseDeleted || line.Issue != issue.key || line.Commits != nil || line.WorkingCopyChanged != nil ||
			line.Refusal != "" || line.Reason != "" || len(line.Asked) != 0 {
			t.Errorf("the %s release's line of %s is %s, want it deleted naming %s, with no read of its workspace and nobody asked",
				rd.name, issue.name, lineJSON(line), issue.key)
		}
		if want := issue.key == m.old.key && refusedImage; line.OtherImage != want {
			t.Errorf("the %s release's line of %s marks another image %v, want %v", rd.name, issue.name, line.OtherImage, want)
		}
	}
	controllers := 0
	for _, line := range release.Result.Sandboxes {
		if line.Kind == runtime.ProjectSandboxController {
			controllers++
			if line.Outcome != api.ReleaseDeleted {
				t.Errorf("the controller's line is %+v, want deleted", line)
			}
		}
	}
	if controllers != 1 {
		t.Errorf("the %s release names %d controller Sandboxes, want the one", rd.name, controllers)
	}
	var gotLeft []string
	for _, line := range release.Result.Sandboxes {
		if line.Outcome == api.ReleaseLeft {
			gotLeft = append(gotLeft, line.Name)
		}
	}
	if len(gotLeft) != 0 {
		t.Errorf("the %s release left %v, want no pod left", rd.name, gotLeft)
	}
	if got := r.aimed().sandboxNames(); len(got) != 0 {
		t.Errorf("the cluster holds the Sandboxes %v after the %s release, want none", got, rd.name)
	}

	for key, asks := range rd.asksAfter {
		if asks != 0 {
			t.Errorf("%s was given %d release asks by the end of the %s release, want none: a release asks no role", key, asks, rd.name)
		}
	}
	for _, lost := range m.unpushed(rd.name) {
		if r.work.remoteHolds(t, lost.issue.key, lost.file) {
			t.Errorf("the remote's legion/%s holds %s, which nobody pushed", lost.issue.key, lost.file)
		}
	}

	stored := r.claimsByToken()
	if len(release.Result.Claims) != len(rd.stopped) {
		t.Errorf("the %s release names %d stopped claims, want the %d running or starting at its start: %+v", rd.name, len(release.Result.Claims), len(rd.stopped), release.Result.Claims)
	}
	for _, line := range release.Result.Claims {
		was, ok := rd.before[line.Token]
		if !ok || !slices.Contains(rd.stopped, line.Token) {
			t.Errorf("the %s release names the claim %+v, which neither ran nor was starting at its start", rd.name, line)
			continue
		}
		c := stored[line.Token]
		if line.Session != was.session || (line.Session == "" && idleRigRunningWord(was.state)) ||
			line.Ended != api.ReleasedClaimStopped || !line.BootStarts {
			t.Errorf("the %s release's line of %s is %+v, want its session %q, ended project_release, which the boot starts", rd.name, line.Token, line, was.session)
		}
		if marked := r.claimReleaseStopped(line.Token); c.State != string(api.ClaimQueued) || !marked || c.UpdateRound != "" {
			t.Errorf("the claim %s is stored %s with the release mark %t in round %q, want queued with the project release's mark in no round",
				line.Token, c.State, marked, c.UpdateRound)
		}
	}
	m.checkNoCharge(t, rd.before, "the "+rd.name+" release")
}

func (m *projectMove) checkNoCharge(t *testing.T, before map[claim.Token]moveClaim, when string) {
	t.Helper()
	for token, now := range m.claimsNow() {
		was, ok := before[token]
		if !ok {
			continue
		}
		if now.launchFailures != was.launchFailures || now.deaths != was.deaths {
			t.Errorf("the claim %s has %d launch failures and %d deaths after %s, want the %d and %d it had",
				token, now.launchFailures, now.deaths, when, was.launchFailures, was.deaths)
		}
	}
}

func (m *projectMove) restartOn(t *testing.T, cluster *issueSandboxAPI, rd *moveRelease, observePacing bool) (wakesHeld int) {
	t.Helper()
	r := m.rig
	stopBegan := time.Now()
	r.stopDaemon()
	t.Logf("stopped daemon after %s", time.Since(stopBegan))
	held, err := rd.starts.seen()
	if err != nil {
		t.Fatalf("read the outbox's start rows as the daemon stopped: %v", err)
	}
	for _, rows := range held {
		for _, start := range rows {
			rd.heldThrough = max(rd.heldThrough, start.id)
		}
	}
	r.aimAt(cluster)
	rd.restarted = time.Now()
	releaseWakes := make(chan struct{})
	letWakesRun := sync.OnceFunc(func() { close(releaseWakes) })
	defer letWakesRun()
	if observePacing {
		r.options.wakePaceClock = moveWakeClock{heldAt: rd.restarted, released: releaseWakes}
	}
	r.restart()
	r.options.wakePaceClock = nil
	t.Logf("restarted daemon health after %s", time.Since(rd.restarted))
	if observePacing {
		moveEventually(t, "at least two of the boot's starts waiting in the pacing", func() bool {
			wakesHeld = 0
			for _, wake := range r.api.state().WakesWaiting {
				if slices.Contains(rd.stopped, wake.Claim) {
					wakesHeld++
				}
			}
			return wakesHeld >= 2
		})
	}
	letWakesRun()
	var missing []claim.Token
	defer func() {
		if t.Failed() && len(missing) != 0 {
			now := m.claimsNow()
			for _, token := range missing {
				c := now[token]
				t.Logf("the claim %s did not run again in the cluster %s: state=%s pod=%s registered=%d (was %d), holding %s",
					token, cluster.prefix, c.state, c.pod, c.registered, rd.before[token].registered, m.taskLaunchRows(t, token))
			}
		}
	}()
	moveEventually(t, "each claim the "+rd.name+" release stopped running again in the cluster "+cluster.prefix, func() bool {
		now := m.claimsNow()
		behind := []claim.Token{}
		for _, token := range rd.stopped {
			c := now[token]
			if !idleRigRunningWord(c.state) || !strings.HasPrefix(c.pod, cluster.prefix) || c.registered <= rd.before[token].registered {
				behind = append(behind, token)
			}
		}
		missing = behind
		return len(behind) == 0
	})
	t.Logf("moved claims registered and ready after %s", time.Since(rd.restarted))
	return wakesHeld
}

func (m *projectMove) checkStarts(t *testing.T, cluster *issueSandboxAPI, rd *moveRelease, wakesHeld int) {
	t.Helper()
	r := m.rig
	now := m.claimsNow()
	for _, token := range rd.stopped {
		switch was := rd.before[token].session; {
		case was == "" && now[token].session == "":
			t.Errorf("the claim %s, which the release stopped before it had a session, runs on none after the restart", token)
		case was != "" && now[token].session != was:
			t.Errorf("the claim %s runs on session %q after the restart, want the %q it had", token, now[token].session, was)
		}
	}
	m.checkNoCharge(t, rd.before, "the restart after the "+rd.name+" release")
	if wakesHeld < 2 {
		t.Errorf("the pacing held at most %d of the boot's starts at once, want them waiting their turn", wakesHeld)
	}
	if woke := r.logged("wake: a released pod is coming back", nil); woke != 0 {
		t.Errorf("the daemon logged %d wakes of a released pod, want none: the boot starts each claim the release stopped", woke)
	}

	var unsettled string
	defer func() {
		if t.Failed() && unsettled != "" {
			t.Logf("what the moved claims left unsettled: %s", unsettled)
		}
	}()
	moveEventually(t, "the moved claims' processes held by their task launches and their starts settled", func() bool {
		if unheld := m.unheldProcesses(t, rd.stopped); unheld != "" {
			unsettled = "the restarted processes no open task launch holds: " + unheld
			return false
		}
		if waiting := m.unsettledStarts(t); waiting != "" {
			unsettled = waiting
			return false
		}
		claims := m.claimsNow()
		starting := []string{}
		for _, token := range rd.stopped {
			if moveStarting(claims[token].state) {
				starting = append(starting, fmt.Sprintf("%s state=%s pod=%s", token, claims[token].state, claims[token].pod))
			}
		}
		unsettled = strings.Join(starting, "; ")
		if len(starting) != 0 {
			unsettled = "the claims still starting: " + unsettled
		}
		return len(starting) == 0
	})
	starts, err := rd.starts.seen()
	if err != nil {
		t.Fatalf("read the outbox's start rows: %v", err)
	}
	launches, err := rd.starts.launched()
	if err != nil {
		t.Fatalf("read the task launches: %v", err)
	}
	for _, token := range rd.stopped {
		c := rd.before[token]
		if token == m.controllerToken() {
			registered := m.claimsNow()[token].registered
			t.Logf("the controller %s has %d registrations after the %s release and boot, had %d before: delta %d",
				token, registered, rd.name, c.registered, registered-c.registered)
			if registered != c.registered+1 {
				t.Errorf("the controller %s registered %d times after the %s release and boot, want one",
					token, registered-c.registered, rd.name)
			}
			continue
		}
		_, agent, _ := token.Cut()
		role := claim.Role(agent)
		key := idleRigKey(c.issue, string(role))
		given := moveStarts{key: key, role: role, starting: moveStarting(c.state), after: starts[key], launches: launches[key],
			heldThrough: rd.heldThrough, taken: r.tasks.currentAttempt(c.issue, role), earlier: r.tasks.earlierAttempts(c.issue, role),
			behind: key == idleRigKey(m.silent.key, string(m.silent.role)) && rd.arrived != "", arrived: rd.arrived}
		if held, retried := rd.retried[token]; retried && held.launch == nil {
			given.held = &held
		} else {
			given.resume = m.resumeTask(t, c.issue)
		}
		if cut, waited := rd.waited[token]; waited {
			given.waited = &cut
		}
		wrong, relaunched := given.judge(rd.name)
		for _, why := range wrong {
			t.Error(why)
		}
		if relaunched {
			moveEventually(t, "the claim the boot relaunched given its task after the restart", func() bool {
				return slices.ContainsFunc(r.agents.prompts(c.issue, string(role)), func(p idleRigMessage) bool { return !p.At.Before(rd.restarted) })
			})
		}
	}
	if rd.arrivedText != "" {
		token := r.token(m.silent)
		moveEventually(t, "the claim whose task Dispatch gave work under the release given that work", func() bool {
			return idleRigCount(r.agents.prompts(m.silent.key, string(m.silent.role))[rd.before[token].prompts:], rd.arrivedText) > 0
		})
		if given := idleRigCount(r.agents.prompts(m.silent.key, string(m.silent.role)), rd.arrivedText); given != 1 {
			t.Errorf("the claim whose task Dispatch gave work under the release was given that work %d times, want once", given)
		}
	}
	// The turn the bound cut ran on a task its role had reported, so the boot sends that task no more: only a
	// task with no report holds the pod, and no bound cuts the turn on such a task.
	turn := rd.before[r.token(m.turn)]
	switch {
	case turn.pending == "":
		t.Errorf("the claim in a turn held no task when the %s release cut its turn", rd.name)
	case !strings.Contains(turn.pendingTask, m.turnWork):
		t.Errorf("the claim in a turn held the task %q when the %s release cut its turn, want one carrying its task's work %q",
			turn.pendingTask, rd.name, m.turnWork)
	case rd.turnAttempt == "":
		t.Errorf("the claim in a turn held no open task launch when the %s release cut its turn", rd.name)
	}
	if asks := m.askCounts(); !maps.Equal(asks, rd.asksAfter) {
		t.Errorf("the release asks after the restart are %v, want the %v the release sent: no claim is sent the ask again", asks, rd.asksAfter)
	}
	for token, c := range r.claimsByToken() {
		if c.UpdateRound != "" {
			t.Errorf("the claim %s holds the update round %q after the restart, want none", token, c.UpdateRound)
		}
	}

	for _, issue := range []idleRigIssue{m.changed, m.committed, m.silent, m.clean, m.turn, m.old, m.unstarted, m.restarting} {
		live, ok := r.work.running(issue.pod)
		if !ok || live.cluster != cluster.prefix {
			t.Errorf("the pod of %s runs the workspace %+v, want one in the cluster %s", issue.name, live, cluster.prefix)
			continue
		}
		if !r.work.holds(t, issue.pod, idleRigBranchFile(issue.key)) {
			t.Errorf("the new workspace of %s lacks %s, which its pushed branch holds", issue.name, idleRigBranchFile(issue.key))
		}
	}
	for _, lost := range m.unpushed(rd.name) {
		if r.work.holds(t, lost.issue.pod, lost.file) {
			t.Errorf("the new workspace of %s holds %s, which its role never pushed", lost.issue.name, lost.file)
		}
	}
}

// moveStarts is what a release and the boot after it gave one stopped claim: the start a retry held, the start row
// that stood in the outbox as the daemon stopped, and the starts read from the release to the boot.
type moveStarts struct {
	key, resume, arrived, taken string
	earlier                     []string
	role                        claim.Role
	starting, behind            bool
	held, waited                *idleRigStart
	after, launches             []idleRigStart
	heldThrough                 int64
}

func (s moveStarts) launchedAnew(start idleRigStart) bool {
	return start.launch != nil && start.launch.number == 1 && s.taken != "" && start.launch.attempt == s.taken &&
		!slices.Contains(s.earlier, s.taken)
}

// judge says what is wrong with the starts, and whether the boot relaunches the claim. A claim whose launch the
// release cut short, with no start held by a retry or waiting at the stop, is relaunched by the boot with at most
// the one restart of its step. Any other claim has exactly one start, counting the held or waiting one.
func (s moveStarts) judge(release string) (wrong []string, relaunched bool) {
	if s.held == nil && s.waited == nil && s.starting {
		if len(s.launches)+len(s.after) > 1 ||
			len(s.after) == 1 && (s.after[0].request.Task != s.resume || !s.after[0].request.ResumeTask) {
			wrong = append(wrong, fmt.Sprintf("%s, whose launch the %s release cut short, was given the starts %+v and the task launches %+v from the release to the boot's, want at most the one restart of its step on its phase's resume task %q, or the one launch of its task: the boot relaunches it",
				s.key, release, s.after, s.launches, s.resume))
		}
		if len(s.launches) == 1 && !s.launchedAnew(s.launches[0]) {
			wrong = append(wrong, fmt.Sprintf("%s, whose launch the %s release cut short, was launched again as %+v, want launch 1 of the attempt %q its task took after the release's open cleared %v",
				s.key, release, s.launches[0].launch, s.taken, s.earlier))
		}
		return wrong, true
	}
	rows := s.after
	switch {
	case s.held != nil:
		rows = append([]idleRigStart{*s.held}, rows...)
	case s.waited != nil:
		rows = append([]idleRigStart{*s.waited}, rows...)
	}
	if len(s.launches) != 0 {
		if len(s.launches) > 1 {
			wrong = append(wrong, fmt.Sprintf("%s was given the task launches %+v from the %s release to the boot's, want the one the boot made",
				s.key, s.launches, release))
		}
		if !s.launchedAnew(s.launches[0]) {
			wrong = append(wrong, fmt.Sprintf("%s was launched as %+v after the %s release, want launch 1 of the attempt %q its task took after the release's open cleared %v",
				s.key, s.launches[0].launch, release, s.taken, s.earlier))
		}
		if s.held != nil || s.waited != nil {
			wrong = append(wrong, fmt.Sprintf("%s, which the boot launched again by task, also had the start %+v a retry held or the stop left waiting, want the one start",
				s.key, cmp.Or(s.held, s.waited)))
		}
		if len(s.after) != 0 {
			wrong = append(wrong, fmt.Sprintf("%s, which the boot launched again by task, was also given the starts %+v from the %s release to the boot's, want none",
				s.key, s.after, release))
		}
		if s.behind && (len(s.launches) != 1 || !slices.Contains(s.earlier, s.arrived)) {
			wrong = append(wrong, fmt.Sprintf("the claim whose task Dispatch gave work under the release was launched as %+v, want the boot's one launch, on the attempt its task took after the release's open cleared the attempt %q that work came on",
				s.launches, s.arrived))
		}
		return wrong, true
	}
	if len(rows) != 1 {
		return []string{fmt.Sprintf("%s was given %d starts from the %s release to the boot's, want one: %+v", s.key, len(rows), release, rows)}, false
	}
	if s.held != nil {
		return nil, false
	}
	start := rows[0]
	if (s.waited != nil || start.id > s.heldThrough) && !start.request.RuleResume {
		wrong = append(wrong, fmt.Sprintf("the boot's start of %s is %+v, which carries no ruleResume mark", s.key, start.request))
	}
	if s.behind {
		wrong = append(wrong, fmt.Sprintf("the claim whose task Dispatch gave work under the release was given the start %+v and no task launch, want the boot's launch of the attempt its task took after the release's open cleared the attempt %q that work came on",
			start.request, s.arrived))
	}
	switch {
	case s.behind:
	case s.role == claim.RoleImplementer && (start.request.Task != s.resume || !start.request.ResumeTask):
		wrong = append(wrong, fmt.Sprintf("the boot's start of the level phase owner %s is %+v, want its phase's resume task %q", s.key, start.request, s.resume))
	case s.role != claim.RoleImplementer && start.request.Task != "":
		wrong = append(wrong, fmt.Sprintf("the boot's start of %s carries the task %q, want none", s.key, start.request.Task))
	}
	return wrong, false
}

func TestAStartWaitingAtTheStopIsTheMovedClaimsOneStart(t *testing.T) {
	t.Parallel()
	resume := "Resume your implementing phase."
	start := func(id int64, ruleResume bool) *idleRigStart {
		return &idleRigStart{id: id, issue: "T-8", request: record.SuperviseRequest{Op: "start", Role: claim.RoleImplementer,
			Task: resume, ResumeTask: true, RuleResume: ruleResume}}
	}
	for _, tc := range []struct {
		name       string
		waited     *idleRigStart
		after      []idleRigStart
		wrong      int
		relaunched bool
	}{
		{name: "a start waiting at the stop, marked and alone, is the claim's one start", waited: start(4, true)},
		{name: "a start waiting at the stop with no ruleResume mark is refused", waited: start(4, false), wrong: 1},
		{name: "a start waiting at the stop and a restart after it are two starts", waited: start(4, true), after: []idleRigStart{*start(9, false)}, wrong: 1},
		{name: "with no start waiting, the boot relaunches the claim with at most its step's restart", after: []idleRigStart{*start(9, false)}, relaunched: true},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			given := moveStarts{key: "T-8/implementer", resume: resume, role: claim.RoleImplementer, starting: true,
				waited: tc.waited, after: tc.after, heldThrough: 5}
			wrong, relaunched := given.judge("first")
			if len(wrong) != tc.wrong || relaunched != tc.relaunched {
				t.Errorf("the starts were judged wrong for %q and relaunched %v, want %d faults and relaunched %v", wrong, relaunched, tc.wrong, tc.relaunched)
			}
		})
	}
}

func TestATaskLaunchIsTheMovedClaimsOneStart(t *testing.T) {
	t.Parallel()
	entry := "Implement T-8 again: the reviewer asked for a change after the release began."
	const before, arrived, taken = "attempt-1", "attempt-2", "attempt-3"
	launchOf := func(id, number int64, attempt string) idleRigStart {
		return idleRigStart{id: id, issue: "T-8", request: record.SuperviseRequest{Role: claim.RoleImplementer},
			launch: &idleRigTaskLaunch{task: "implementer", attempt: attempt, number: number}}
	}
	launch := func(id, number int64) idleRigStart { return launchOf(id, number, taken) }
	entered := func(id int64) idleRigStart {
		return idleRigStart{id: id, issue: "T-8", request: record.SuperviseRequest{Op: "start", Role: claim.RoleImplementer, Task: entry}}
	}
	resumed := func(id int64) idleRigStart {
		return idleRigStart{id: id, issue: "T-8", request: record.SuperviseRequest{Op: "start", Role: claim.RoleImplementer,
			Task: "Resume your implementing phase.", ResumeTask: true}}
	}
	heldEntry := func(id int64) *idleRigStart {
		start := entered(id)
		return &start
	}
	for _, tc := range []struct {
		name       string
		starting   bool
		behind     bool
		held       *idleRigStart
		after      []idleRigStart
		launches   []idleRigStart
		wrong      int
		relaunched bool
	}{
		{name: "the boot's task launch is the claim's one start", launches: []idleRigStart{launch(9, 1)}, relaunched: true},
		{name: "two task launches are two starts", launches: []idleRigStart{launch(9, 1), launch(11, 2)}, wrong: 1, relaunched: true},
		{name: "a task launch beside an outbox start of other work is two starts",
			launches: []idleRigStart{launch(9, 1)}, after: []idleRigStart{entered(4)}, wrong: 1, relaunched: true},
		{name: "a task launch beside the start a retry held is two starts",
			held: heldEntry(2), launches: []idleRigStart{launch(9, 1)}, wrong: 1, relaunched: true},
		{name: "a launch of an attempt the release's open cleared is refused",
			launches: []idleRigStart{launchOf(9, 2, before)}, wrong: 1, relaunched: true},
		{name: "a launch past the first of the attempt taken after the release is refused",
			launches: []idleRigStart{launch(9, 2)}, wrong: 1, relaunched: true},
		{name: "the claim whose task Dispatch gave work under the release has launch 1 of the attempt taken after the open",
			behind: true, launches: []idleRigStart{launch(9, 1)}, relaunched: true},
		{name: "a launch of the attempt that work came on is refused",
			behind: true, launches: []idleRigStart{launchOf(9, 1, arrived)}, wrong: 1, relaunched: true},
		{name: "that claim's launch beside an outbox start of other work is two starts",
			behind: true, launches: []idleRigStart{launch(9, 1)}, after: []idleRigStart{entered(4)}, wrong: 1, relaunched: true},
		{name: "that claim left with a start row and no launch at all is refused",
			behind: true, after: []idleRigStart{entered(4)}, wrong: 1},
		{name: "a cut-short claim the boot launches again by task has its one launch",
			starting: true, launches: []idleRigStart{launch(9, 1)}, relaunched: true},
		{name: "a cut-short claim with two task launches is refused",
			starting: true, launches: []idleRigStart{launch(9, 1), launch(11, 2)}, wrong: 1, relaunched: true},
		{name: "a cut-short claim launched again on the attempt the release's open cleared is refused",
			starting: true, launches: []idleRigStart{launchOf(9, 2, before)}, wrong: 1, relaunched: true},
		{name: "a cut-short claim with its step's restart beside a task launch is two starts",
			starting: true, launches: []idleRigStart{launch(9, 1)}, after: []idleRigStart{resumed(4)}, wrong: 1, relaunched: true},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			given := moveStarts{key: "T-8/implementer", resume: "Resume your implementing phase.", role: claim.RoleImplementer,
				starting: tc.starting, behind: tc.behind, arrived: arrived, taken: taken, earlier: []string{before, arrived},
				held: tc.held, after: tc.after, launches: tc.launches, heldThrough: 5}
			wrong, relaunched := given.judge("first")
			if len(wrong) != tc.wrong || relaunched != tc.relaunched {
				t.Errorf("the starts were judged wrong for %q and relaunched %v, want %d faults and relaunched %v", wrong, relaunched, tc.wrong, tc.relaunched)
			}
		})
	}
}

//nolint:paralleltest // it sets environment variables of the whole process (newProjectMove).
func TestAProjectMovesToAnotherClusterAndBack(t *testing.T) {
	began := time.Now()
	m := newProjectMove(t)
	r := m.rig
	first, second := r.kube, r.second
	t.Logf("the project stood ready on the first cluster after %s", time.Since(began).Round(time.Second))
	steps := []struct {
		name string
		run  func(t *testing.T)
	}{
		{"the dry run names what a release would do and does nothing", m.dryRun},
		{"the first release in the first cluster and the restart on the second cluster's configuration move the project", func(t *testing.T) {
			rd := m.release(t, "first", []idleRigIssue{m.silent, m.turn}, []idleRigIssue{m.silent}, func(rd *moveRelease) {
				m.deliverNotice(t)
				m.deliverRoleMessage(t)
				m.raiseEntry(t, m.silent)
				rd.arrived, rd.arrivedText = m.giveTaskWork(t, m.silent)
				// Dispatch tells the daemon of the new attempt at once. It replaces the attempt whose task the
				// silent role began and never reported, which ends that task's hold on the pod; the role's
				// background work holds the pod from then on, up to the bound.
				m.publishTaskChange(m.silent)
			})
			m.checkMove(t, rd, true)
			m.checkCutShort(t, rd, m.unstarted, false)
			m.checkCutShort(t, rd, m.restarting, true)
			m.awaitHeldTaskWork(t, rd)
			m.awaitHeldMessage(t)
			r.stopDaemon()
			m.checkHeldTaskWork(t, rd)
			if due := r.dueNow(m.clean.key, record.OutboxKindRoleMessage); due != 1 {
				t.Fatalf("the outbox holds %d role-message rows for %s as the daemon stopped, want the one the release held", due, m.clean.key)
			}
			if due := r.dueNow(m.silent.key, record.OutboxKindSupervise); due != 0 {
				t.Fatalf("the outbox holds %d start rows for %s as the daemon stopped, want none: the task path, not a start row, gives a task worker its work", due, m.silent.key)
			}
			for _, cut := range []idleRigIssue{m.unstarted, m.restarting} {
				token := r.token(cut)
				rows := r.superviseRows(cut.key)
				byRetry, retried := rd.retried[token]
				switch {
				case len(rows) == 0 && !retried:
					t.Logf("the outbox holds no start row of %s, whose launch the first release cut short, as the daemon stopped: the boot relaunches it", cut.key)
					continue
				case len(rows) == 0 && byRetry.launch != nil:
					t.Logf("the outbox holds no start row of %s as the daemon stopped: its retry gave it the task launch %+v, which the first release cut short before any process started, and the boot launches its task again", cut.key, *byRetry.launch)
					continue
				case len(rows) != 1 || rows[0].request.Op != "start" || rows[0].request.Role != cut.role || retried && rows[0].id != byRetry.id:
					t.Fatalf("the outbox holds the rows %+v for %s as the daemon stopped, want the one start of its %s whose launch the release cut short", rows, cut.key, cut.role)
				case !retried:
					t.Logf("the outbox holds the start %+v of %s, whose launch the first release cut short, as the daemon stopped: it is the claim's one start", rows[0].request, cut.key)
					rd.waited[token] = rows[0]
				}
			}
			r.letStart(m.unstarted)
			r.agents.setPlan(m.clean.key, string(m.clean.role), idleRigPlan{WithholdRole: true})
			withheld := r.token(m.clean)
			m.deliveryHeld.Store(&withheld)
			// The silent role's task ended before the release stopped it, so its relaunch holds no task: the
			// daemon first tells its agent what the relaunch ended, and the work Dispatch gave comes after that
			// turn. The role takes turns from this boot on, since each later release ends its task too.
			r.agents.setPlan(m.silent.key, string(m.silent.role), idleRigPlan{Background: moveBackground, TakeTurn: true})
			wakes := m.restartOn(t, second, rd, true)
			m.releaseRoleMessage(t)
			m.checkStarts(t, second, rd, wakes)
			m.checkStartedAgain(t, second, rd, m.unstarted)
			m.checkStartedAgain(t, second, rd, m.restarting)
			m.checkDelivery(t, rd)
			m.checkRoleMessage(t, rd)
			if names := first.sandboxNames(); len(names) != 0 {
				t.Errorf("the first cluster holds %v after the move, want none", names)
			}
		}},
		{"the move back: a release in the second cluster and a restart on the first's give the move's outcomes there", func(t *testing.T) {
			m.leaveWork(t, "back")
			rd := m.release(t, "back", []idleRigIssue{m.silent, m.turn}, nil, nil)
			m.checkMove(t, rd, false)
			wakes := m.restartOn(t, first, rd, true)
			m.checkStarts(t, first, rd, wakes)
			if names := second.sandboxNames(); len(names) != 0 {
				t.Errorf("the second cluster holds %v after the move back, want none", names)
			}
		}},
		{"a release in the first cluster and a restart on the same configuration give the move's outcomes with each claim again there", func(t *testing.T) {
			m.leaveWork(t, "again")
			rd := m.release(t, "again", []idleRigIssue{m.silent, m.turn}, nil, nil)
			m.checkMove(t, rd, false)
			wakes := m.restartOn(t, first, rd, true)
			m.checkStarts(t, first, rd, wakes)
		}},
		{"a restart on the same configuration during an unfinished release starts the stopped claims and adopts the pods it had not reached", m.restartDuringRelease},
		{"the control: a hand deletion with no release, then a restart on the second cluster's configuration, is charged and loses the work", m.handDeletion},
	}
	for _, step := range steps {
		if !r.step(step.name, step.run) {
			return
		}
	}
	t.Logf("the move test ran %s", time.Since(began).Round(time.Second))
}

func (m *projectMove) checkCutShort(t *testing.T, rd *moveRelease, issue idleRigIssue, ran bool) {
	t.Helper()
	r := m.rig
	token := r.token(issue)
	was := rd.before[token]
	if was.state != string(api.ClaimStarting) || (was.session != "") != ran || (was.registered > 0) != ran {
		t.Errorf("the claim of %s stood %+v at the %s release, want a launch in flight of a claim that ran before=%v", issue.name, was, rd.name, ran)
	}
	if line := releaseLine(t, rd.release, issue.pod); line.Outcome != api.ReleaseDeleted || line.Commits != nil || line.Refusal != "" || line.Reason != "" || len(line.Asked) != 0 {
		t.Errorf("the line of the pod of %s is %s, want it deleted with no read and nobody asked", issue.name, lineJSON(line))
	}
	if line := releaseClaimLine(t, rd.release, token); line.Session != was.session || line.Ended != api.ReleasedClaimStopped || !line.BootStarts {
		t.Errorf("the %s release's line of the claim of %s, whose launch it cut short, is %+v, want the session %q, ended project_release, which the boot starts",
			rd.name, issue.name, line, was.session)
	}
	if seen := r.agents.role(issue.key, string(issue.role)); seen.Registered != was.registered {
		t.Errorf("the role process of %s registered %d times by the end of the %s release, want the %d before it", issue.name, seen.Registered, rd.name, was.registered)
	}
	answered, asked := m.retries[issue.name]
	if !asked {
		return
	}
	select {
	case answer := <-answered:
		t.Logf("the operator's retry of %s, whose launch the %s release cut short, exited %d; stdout %q; stderr %q", token, rd.name, answer.code, answer.stdout, answer.stderr)
	case <-time.After(testwait.Remaining(t)):
		t.Errorf("the operator's retry of %s was not answered by the test binary's deadline after the %s release, which stopped its claim", token, rd.name)
	}
}

func (m *projectMove) checkStartedAgain(t *testing.T, cluster *issueSandboxAPI, rd *moveRelease, issue idleRigIssue) {
	t.Helper()
	r := m.rig
	token := r.token(issue)
	c := m.claimsNow()[token]
	seen := r.agents.role(issue.key, string(issue.role))
	if want := rd.before[token].registered + 1; !idleRigRunningWord(c.state) || !strings.HasPrefix(c.pod, cluster.prefix) ||
		seen.Registered != want || seen.RegisteredAt.Before(rd.restarted) {
		t.Errorf("the claim of %s, whose launch the %s release cut short, stands %+v, its role process registered %d times, last at %s; want it running in the cluster %s on registration %d, made after the restart at %s",
			issue.name, rd.name, c, seen.Registered, seen.RegisteredAt, cluster.prefix, want, rd.restarted)
	}
}

func (m *projectMove) dryRun(t *testing.T) {
	r := m.rig
	before := m.claimsNow()
	sandboxes := r.kube.sandboxNames()
	asks := m.askCounts()
	ran, dry := r.projectRelease(m.legion, "--dry-run")
	if ran.code != 0 || !dry.DryRun {
		t.Fatalf("the dry run exited %d with %+v (stderr %q), want 0 and a dry run", ran.code, dry, ran.stderr)
	}
	t.Logf("the dry run printed %s", ran.stdout)

	for _, issue := range m.issues() {
		line := releaseLine(t, dry, issue.pod)
		if line.Outcome != api.ReleaseDeleted || line.Commits != nil || line.WorkingCopyChanged != nil || line.Refusal != "" ||
			line.Reason != "" || len(line.Asked) != 0 {
			t.Errorf("the dry run's line of %s is %s, want deleted with no read of its workspace and nobody asked", issue.name, lineJSON(line))
		}
	}
	if line := releaseLine(t, dry, m.old.pod); !line.OtherImage {
		t.Errorf("the dry run's line of the older daemon's pod is %s, want it marked as another image", lineJSON(line))
	}
	for _, issue := range []idleRigIssue{m.unstarted, m.restarting} {
		if token := r.token(issue); !slices.ContainsFunc(dry.Result.Claims, func(c api.ReleasedClaim) bool { return c.Token == token }) {
			t.Errorf("the dry run names the claims %+v, want among them %s, whose launch is in flight", dry.Result.Claims, token)
		}
	}
	for _, line := range dry.Result.Sandboxes {
		if line.Name != m.old.pod && line.OtherImage {
			t.Errorf("the dry run marks %s as running another image: %+v", line.Name, line)
		}
	}
	if got := m.askCounts(); !maps.Equal(got, asks) {
		t.Errorf("the roles' asks are %v after the dry run, want %v: a dry run asks nothing", got, asks)
	}
	if got := r.kube.sandboxNames(); !slices.Equal(got, sandboxes) {
		t.Errorf("the first cluster holds %v after the dry run, want %v", got, sandboxes)
	}
	now := m.claimsNow()
	for token, was := range before {
		if c := now[token]; c.state != was.state || c.session != was.session || c.registered != was.registered {
			t.Errorf("the claim %s reads %+v after the dry run, want %+v: a dry run stops nothing", token, c, was)
		}
	}
	if status, _ := r.api.request(http.MethodGet, api.ProjectReleaseRoute, nil, true); status != http.StatusNotFound {
		t.Errorf("GET %s after the dry run = %d, want 404: a dry run records no release", api.ProjectReleaseRoute, status)
	}
}

func (m *projectMove) restartDuringRelease(t *testing.T) {
	r := m.rig
	m.leaveWork(t, "late")
	rd := m.beginRelease(t, "late")
	previous, _ := r.readRelease()
	done := m.runRelease(10 * time.Minute)
	r.reportOnceRecorded(previous.ID, func() bool { return len(done) > 0 })
	moveEventually(t, "the unfinished release recorded", func() bool {
		release, _ := r.readRelease()
		return release.ID > previous.ID
	})
	for _, issue := range []idleRigIssue{m.clean, m.changed, m.committed, m.old, m.unstarted, m.restarting} {
		m.awaitLine(t, issue.pod, api.ReleaseDeleted)
	}
	now := m.claimsNow()
	for _, issue := range []idleRigIssue{m.silent, m.turn} {
		token := r.token(issue)
		if !idleRigRunningWord(now[token].state) || r.kube.sandbox(issue.pod) == nil {
			t.Fatalf("the pod of %s is not still running under the release: %+v", issue.name, now[token])
		}
	}
	unreached := map[claim.Token]moveClaim{}
	var stopped []claim.Token
	for _, token := range rd.stopped {
		switch c := now[token]; {
		case c.state == string(api.ClaimQueued) && c.releaseStopped:
			stopped = append(stopped, token)
		case idleRigRunningWord(c.state):
			unreached[token] = c
		default:
			t.Fatalf("the claim %s stands %s (release mark %t) under the unfinished release, neither stopped by it nor running", token, c.state, c.releaseStopped)
		}
	}
	if len(stopped) == 0 || len(unreached) < 2 {
		t.Fatalf("the unfinished release had stopped %v and left running %v, want claims of both", stopped, unreached)
	}
	running, _ := r.readRelease()
	r.restart()
	testwait.Receive(t, "the interrupted project release command to exit", done)
	ended, _ := r.readRelease()
	if ended.ID != running.ID || ended.EndedBy != store.ProjectReleaseEndedByBoot || ended.FinishedAt != nil {
		t.Errorf("the unfinished release reads %+v after the restart, want release %d ended by a boot before it finished", ended, running.ID)
	}
	defer func() {
		if t.Failed() {
			now := m.claimsNow()
			for _, token := range stopped {
				t.Logf("stopped %s: before %+v, now %+v", token, rd.before[token], now[token])
			}
			for token, was := range unreached {
				t.Logf("unreached %s: before the restart %+v, now %+v", token, was, now[token])
			}
		}
	}()
	moveEventually(t, "the claims the unfinished release stopped running again, and the pods it had not reached adopted", func() bool {
		now := m.claimsNow()
		for token, was := range unreached {
			if c := now[token]; !idleRigRunningWord(c.state) || c.pod != was.pod {
				return false
			}
		}
		for _, token := range stopped {
			c := now[token]
			if !idleRigRunningWord(c.state) || c.registered <= rd.before[token].registered {
				return false
			}
		}
		return true
	})
	now = m.claimsNow()
	for token, was := range unreached {
		if c := now[token]; c.registered != was.registered || c.session != was.session {
			t.Errorf("the claim %s of a pod the release had not reached reads %+v after the restart, want the process it had adopted, %+v", token, c, was)
		}
	}
	for _, token := range stopped {
		if now[token].session != rd.before[token].session {
			t.Errorf("the stopped claim %s runs on session %q, want %q", token, now[token].session, rd.before[token].session)
		}
	}
	m.checkNoCharge(t, rd.before, "the restart during the unfinished release")
}

func (m *projectMove) handDeletion(t *testing.T) {
	r := m.rig
	m.leaveWork(t, "hand")
	r.awaitReportsSinceLastTurn()
	token, role := r.token(m.silent), string(m.silent.role)
	plan := r.agents.planOf(m.silent.key, role)
	holding := plan
	holding.StayInTurn = true
	r.agents.setPlan(m.silent.key, role, holding)
	promptCount := len(r.agents.prompts(m.silent.key, role))
	attempt, text := m.giveTaskWork(t, m.silent)
	m.publishTaskChange(m.silent)
	moveEventually(t, "the silent role in a turn on the newly given task", func() bool {
		c := r.api.claim(token)
		return c.InTurn && c.Pending != nil && c.Pending.ConfirmedAt != nil &&
			slices.ContainsFunc(r.agents.prompts(m.silent.key, role)[promptCount:], func(prompt idleRigMessage) bool {
				return prompt.Delivery == c.Pending.ID && strings.Contains(prompt.Text, text)
			})
	})
	before := m.claimsNow()
	r.stopDaemon()
	var held bool
	if err := r.pool.QueryRow(t.Context(), `select exists (
		select 1 from claims c
		join task_agent_launches l on l.claim_token = c.token and l.process_generation = c.generation
		join pending_task_deliveries d on d.claim_token = c.token and d.delivery_id = l.binding_id::text
		where c.token = $1 and c.state = 'working' and l.attempt = $2::uuid and l.ended_at is null
	)`, token, attempt).Scan(&held); err != nil {
		t.Fatalf("read the silent role's task at shutdown: %v", err)
	}
	if !held {
		t.Fatalf("the silent role %s holds no open turn on task attempt %s at shutdown", token, attempt)
	}
	if deleted := r.deleteEverySandboxByHand(r.kube); !slices.Contains(deleted, m.silent.pod) {
		t.Fatalf("the hand deletion deleted %v, want it to delete the silent role's Sandbox %s", deleted, m.silent.pod)
	}
	r.agents.setPlan(m.silent.key, role, plan)
	promptCount = len(r.agents.prompts(m.silent.key, role))
	r.aimAt(r.second)
	r.restart()
	charged := ""
	moveEventually(t, "a launch failure or a death charged for a pod deleted by hand", func() bool {
		for token, now := range m.claimsNow() {
			if was, ok := before[token]; ok && (now.launchFailures > was.launchFailures || now.deaths > was.deaths) {
				charged = fmt.Sprintf("%s: launch failures %d → %d, deaths %d → %d", token, was.launchFailures, now.launchFailures, was.deaths, now.deaths)
				return true
			}
		}
		return false
	})
	t.Logf("the hand deletion was charged: %s", charged)
	moveEventually(t, "the silent role running its task again in the second cluster", func() bool {
		live, ok := r.work.running(m.silent.pod)
		c := m.claimsNow()[token]
		if !ok || live.cluster != r.second.prefix || !idleRigRunningWord(c.state) ||
			!strings.HasPrefix(c.pod, r.second.prefix) || c.generation <= before[token].generation {
			return false
		}
		var binding string
		if err := r.pool.QueryRow(t.Context(), `select coalesce((
			select binding_id::text from task_agent_launches
			where claim_token = $1 and attempt = $2::uuid and process_generation = $3 and ended_at is null
			order by launch desc limit 1
		), '')`, token, attempt, c.generation).Scan(&binding); err != nil {
			t.Fatalf("read the replacement's launch of task attempt %s: %v", attempt, err)
		}
		return binding != "" && slices.ContainsFunc(r.agents.prompts(m.silent.key, role)[promptCount:], func(prompt idleRigMessage) bool {
			return prompt.Delivery == binding
		})
	})
	if r.work.holds(t, m.silent.pod, "silent-hand.txt") {
		t.Errorf("the workspace of %s holds its unpushed commit after the hand deletion, which no move made so keeps", m.silent.name)
	}
}

type heldTaskBindingWrite struct {
	attempt atomic.Pointer[string]
	used    atomic.Bool
	failed  chan error
	resume  chan struct{}
}

type heldTaskBindingQuery struct{}

func (h *heldTaskBindingWrite) TraceQueryStart(ctx context.Context, _ *pgx.Conn, query pgx.TraceQueryStartData) context.Context {
	attempt := h.attempt.Load()
	if attempt == nil || !strings.HasPrefix(query.SQL, "update task_agent_launches l set process_generation = $5") ||
		len(query.Args) < 2 || query.Args[1] != *attempt || !h.used.CompareAndSwap(false, true) {
		return ctx
	}
	cancelled, cancel := context.WithCancel(context.WithValue(ctx, heldTaskBindingQuery{}, true))
	cancel()
	return cancelled
}

func (h *heldTaskBindingWrite) TraceQueryEnd(ctx context.Context, _ *pgx.Conn, query pgx.TraceQueryEndData) {
	if ctx.Value(heldTaskBindingQuery{}) == nil {
		return
	}
	h.failed <- query.Err
	<-h.resume
}

func TestAConfirmedTaskRecoversWhenItsSessionWasNotRecorded(t *testing.T) {
	for _, tc := range []struct {
		name                       string
		deletePod, move, stopAgain bool
		failBind                   bool
	}{
		{name: "pod gone in the other cluster", deletePod: true, move: true},
		{name: "pod gone in the same cluster", deletePod: true},
		{name: "pod still running"},
		{name: "daemon stops again during retirement", deletePod: true, move: true, stopAgain: true},
		{name: "process dies after the binding write fails", deletePod: true, failBind: true},
	} {
		t.Run(tc.name, func(t *testing.T) {
			confirmed, retiring := make(chan struct{}, 1), make(chan struct{}, 1)
			var cut atomic.Pointer[string]
			var heldConfirmation, heldRetirement atomic.Bool
			hold := func(req *http.Request, _, attempt string, number uint64) bool {
				target := cut.Load()
				if target == nil || *target != attempt || number != 1 {
					return false
				}
				switch {
				case req.Method == http.MethodPut && !tc.failBind && heldConfirmation.CompareAndSwap(false, true):
					confirmed <- struct{}{}
				case req.Method == http.MethodDelete && tc.stopAgain && heldRetirement.CompareAndSwap(false, true):
					retiring <- struct{}{}
				default:
					return false
				}
				<-req.Context().Done()
				return true
			}
			options := idleRigOptions{
				Clock: supervise.RealClock{}, secondCluster: tc.move, configure: moveConfiguration,
				podLoadSettle: idleRigFastPodLoadSettle, noWakeJitter: true,
				BeforeBoot: func(r *idleWakeRig) { r.tasks.holdLaunch = hold },
			}
			bind := &heldTaskBindingWrite{failed: make(chan error, 1), resume: make(chan struct{})}
			resumeBind := sync.OnceFunc(func() { close(bind.resume) })
			defer resumeBind()
			if tc.failBind {
				options.daemonHooks = func(o *overrides) { o.storeTracer = bind }
			}
			r := newIdleWakeRigWith(t, options, map[string]idleRigPlan{"worker": {TakeTurn: true}}, "worker")
			worker := r.issue("worker")
			token, role := r.token(worker), string(worker.role)
			moveEventually(t, "the worker's original task prompt", func() bool {
				return len(r.agents.prompts(worker.key, role)) > 0
			})
			r.reportTask(worker)
			moveEventually(t, "the worker's reported task to release its delivery", func() bool {
				c := r.api.claim(token)
				return idleRigRunningWord(c.State) && c.Pending == nil && !c.InTurn
			})
			before := r.api.claim(token)
			move := &projectMove{rig: r}
			attempt, text := move.giveTaskWork(t, worker)
			cut.Store(&attempt)
			bind.attempt.Store(&attempt)
			move.publishTaskChange(worker)
			if tc.failBind {
				if err := testwait.Receive(t, "the binding statement to fail", bind.failed); err == nil {
					t.Fatal("the binding statement was supposed to fail")
				}
			} else {
				testwait.Receive(t, "Dispatch to record the launch before answering", confirmed)
				r.stopDaemon()
			}
			st := openOutboxStore(t, r.pool)
			readLaunch := func() store.SavedTaskLaunch {
				t.Helper()
				l, found, err := st.LatestTaskLaunch(t.Context(), worker.key, role, attempt)
				if err != nil || !found {
					t.Fatalf("read the task's launch: found %t, %v", found, err)
				}
				return l
			}
			original := readLaunch()
			r.tasks.mu.Lock()
			dispatchLaunches := slices.Clone(r.tasks.launches[worker.key+"/"+attempt])
			r.tasks.mu.Unlock()
			if original.Launch != 1 || original.ProcessGeneration != 0 || original.ProcessLocator != nil ||
				original.Session != "" || original.EndedAt != nil || len(dispatchLaunches) != 1 ||
				dispatchLaunches[0].BindingID != original.BindingID || dispatchLaunches[0].Session != before.Session ||
				dispatchLaunches[0].Retired || dispatchLaunches[0].EndedAt != nil {
				t.Fatalf("want one launch confirmed in Dispatch for %q but unbound locally, got local %+v, Dispatch %+v", before.Session, original, dispatchLaunches)
			}
			if tc.deletePod {
				if deleted := r.kube.deleteEverySandbox(); !slices.Contains(deleted, worker.pod) {
					t.Fatalf("deleted %v, want it to include %s", deleted, worker.pod)
				}
				moveEventually(t, "the original worker pod and process to disappear", func() bool {
					return !r.kube.pod(worker.pod) && !r.pods.runs(r.kube.prefix, worker.pod)
				})
			}
			if tc.move {
				r.aimAt(r.second)
			}
			if tc.failBind {
				resumeBind()
			} else {
				r.restart()
			}
			if tc.stopAgain {
				testwait.ReceiveWithin(t, 20*time.Second, "retirement of the original launch", r.diagnose(), retiring)
				retired := readLaunch()
				if retired.Launch != 1 || retired.EndedAt == nil || retired.ProcessGeneration != before.Generation {
					t.Fatalf("at the second stop the original launch has no durable death: %+v", retired)
				}
				r.stopDaemon()
				r.restart()
			}
			wantGeneration, wantLaunch := before.Generation, uint64(1)
			if tc.deletePod {
				wantGeneration++
				wantLaunch++
			}
			deadline := time.Now().Add(20 * time.Second)
			moveEventually(t, "one launch to deliver the task", func() bool {
				launch := readLaunch()
				c := r.api.claim(token)
				if launch.Launch == wantLaunch && launch.ProcessGeneration == wantGeneration &&
					c.Generation == wantGeneration && launch.Session == c.Session &&
					idleRigCount(r.agents.prompts(worker.key, role), text) == 1 {
					return true
				}
				if time.Now().After(deadline) {
					t.Fatalf("task recovery stalled: claim %s generation %d, launch %d generation %d, session %q, ended %v",
						c.State, c.Generation, launch.Launch, launch.ProcessGeneration, launch.Session, launch.EndedAt)
				}
				return false
			})
		})
	}
}

// TestAProjectMovesBackToTheFirstCluster: the implementers of tree and worker and the root architect of lead,
// whose task its owner runs, each hold an imported native task in the second cluster, and a project release
// moves the project back to the first cluster. Each claim starts exactly once there, on the session the release
// printed, and the root architect keeps its task in the same team run.
//
// A release waits with no bound while a started agent of a pod has begun a task that has not ended
// (projectrelease_pod.go:59-63, unfinishedTask in podupdate.go:480-489, Delivery.Begun in supervise/delivery.go:641-643).
// So once the release is recorded, the case's Dispatch takes the reports of the implementers' tasks, as the rig's
// reportOnceRecorded and reportRunningTasks do (project_release_rig_test.go:43-54, idle_rig_test.go:1003-1031,
// idle_rig_task_test.go:149-172), and a task whose report Dispatch took has ended (taskEnds.read in
// task_launch_delivery.go:156-158), so it holds no pod. The root architect's task is not reported: the case
// holds the architect's process from saying it is ready, as the unsent-task case does, so the release finds
// its task not yet sent, which holds no pod. Three kinds of assertion change for that architect alone:
// before the release its claim is registered, not running, and its launch is bound to its process with no
// session, since the daemon binds a launch's session only for a ready process (readyProcess in runSelectedTask); its
// new launch after the move carries the claim's kept session in place of that first launch's; and its first
// launch may keep no session. The daemon gives an attempt with a report no launch
// (launchReady, which launchSelectedTask checks before it runs the attempt), so the implementers'
// new launches after the move belong to the attempts the reopened tasks take after the reported ones.
func TestAProjectMovesBackToTheFirstCluster(t *testing.T) {
	t.Parallel()
	legion := buildLegion(t)
	hold := &readyHold{bound: unsentTaskReadyHold, end: make(chan struct{})}
	defer hold.release()
	var initialRequests *startWatcher
	var tasks *moveBackTasks
	rig := newIdleRigWith(t, idleRigOptions{
		Clock: supervise.RealClock{}, secondCluster: true, aimSecond: true,
		configure: moveConfiguration, podLoadSettle: idleRigFastPodLoadSettle, noWakeJitter: true,
		outboxSweep: movePoll, releaseTiming: projectReleaseTiming{
			poll: movePoll,
			// The operator stops the daemon the moment the release finishes, so it starts nothing here again.
			atFinish: func(ctx context.Context) { <-ctx.Done() },
		},
		BeforeBoot: func(rig *idleWakeRig) {
			initialRequests = rig.watchStarts()
			tasks = seedMoveBackWorkflows(rig)
			hold.serve(rig, rig.issue("lead").key, string(claim.RoleArchitect))
		},
	},
		idleRigSeed{name: "tree", roles: []claim.Role{claim.RoleImplementer, claim.RoleArchitect}},
		idleRigSeed{name: "worker", roles: []claim.Role{claim.RoleImplementer}},
		idleRigSeed{name: "lead", roles: []claim.Role{claim.RoleArchitect}},
	)
	lead := rig.issue("lead")
	leadToken := rig.token(lead)
	if !claim.IsTreeArchitect(lead.role, lead.key, lead.tree) {
		t.Fatalf("the seed %s is the %s of tree %q, want the root architect whose task its owner runs", lead.key, lead.role, lead.tree)
	}
	m := &projectMove{rig: rig}
	want := map[claim.Token]string{m.controllerToken(): idleRigKey(idleRigControllerPod, string(claim.RoleController))}
	for _, issue := range rig.issues {
		for _, role := range issue.roles {
			want[rig.roleToken(issue, role)] = idleRigKey(issue.key, string(role))
		}
	}
	st := openOutboxStore(t, rig.pool)
	initialLaunches := make(map[claim.Token]store.SavedTaskLaunch, len(rig.issues))
	firstLaunchReads := make(map[claim.Token][]store.SavedTaskLaunch, len(rig.issues))
	ready := testwait.Holds(min(moveBound, testwait.Remaining(t)), movePoll, func() bool {
		claims := m.claimsNow()
		for _, issue := range rig.issues {
			token := rig.token(issue)
			launches, err := st.TaskLaunches(t.Context(), issue.key, moveBackTaskKey)
			if err != nil {
				t.Fatal(err)
			}
			firstLaunchReads[token] = launches
			if len(launches) > 1 {
				t.Fatalf("before release, %s has %d native launches, want exactly one: %+v", token, len(launches), launches)
			}
			if len(launches) == 0 {
				return false
			}
			start, c := launches[0], claims[token]
			if token == leadToken {
				if !hold.holding() || !moveBackUnsentLaunch(start, token, c) {
					return false
				}
			} else if !moveBackLaunchMatches(start, token, c) {
				return false
			}
			initialLaunches[token] = start
		}
		return true
	})
	firstRequests, err := initialRequests.seen()
	if err != nil {
		t.Fatalf("read positional start requests before release: %v", err)
	}
	if !ready {
		t.Fatalf("before release, both implementations must have live native launches for their imported tasks, and the root architect's launch must be bound to its registered process that the rig holds from saying it is ready, with no session since its task is not sent (task_launch.go:1162-1163): launches=%+v, claims=%+v, positional requests=%+v",
			firstLaunchReads, m.claimsNow(), firstRequests)
	}
	rig.launchIssues(slices.DeleteFunc(slices.Clone(rig.issues), func(issue idleRigIssue) bool { return issue.key == lead.key })...)
	m.awaitController(t)
	before := m.claimsNow()
	firstRequests, err = initialRequests.seen()
	if err != nil {
		t.Fatalf("read positional start requests at release: %v", err)
	}
	if len(before) != len(want) {
		t.Fatalf("before release, claims = %+v, want roster %v", before, want)
	}
	for token := range want {
		c, found := before[token]
		if token == leadToken {
			if !found || c.state != string(api.ClaimStarting) || c.registered == 0 || c.session == "" {
				t.Fatalf("before release, the root architect %s = %+v (listed=%t), want a registered claim with a session, not yet running, so that the release finds its task unsent and no begun task holds its pod (projectrelease_pod.go:59-63)", token, c, found)
			}
			continue
		}
		if !found || !idleRigRunningWord(c.state) || c.registered == 0 || c.session == "" {
			t.Fatalf("before release, %s = %+v (listed=%t), want a running, registered claim with a session", token, c, found)
		}
	}
	leadClaim, listed, err := st.ReadClaim(t.Context(), leadToken)
	if err != nil || !listed {
		t.Fatalf("read the root architect %s as the release starts: found=%t, error=%v", leadToken, listed, err)
	}
	t.Logf("as the release starts, %s after the rig began to hold the root architect's readiness, it is %s at generation %d with the delivery %+v",
		hold.heldFor().Round(time.Millisecond), leadClaim.State, leadClaim.Generation, leadClaim.Pending)
	if leadClaim.State != supervise.StateRegistered {
		t.Errorf("premise: as the release starts the root architect %s is %s, want registered and not yet ready", leadToken, leadClaim.State)
	}
	if leadClaim.Pending.Begun() {
		t.Errorf("premise: as the release starts the root architect's delivery %+v has Prompted, DeliveredAt or ConfirmedAt set, want the task not yet sent", leadClaim.Pending)
	}
	if sent := rig.agents.prompts(lead.key, string(claim.RoleArchitect)); len(sent) != 0 {
		t.Errorf("premise: as the release starts the root architect's process was sent %+v, want nothing sent", sent)
	}
	if !hold.holding() {
		t.Errorf("premise: the rig had let the root architect's process say it is ready before the release started, %s after it began to hold it", hold.heldFor())
	}
	initialStarts := rig.agents.processStarts()
	checkMoveBackStarts(t, initialStarts, want, before, rig.second.prefix)
	for _, issue := range rig.issues {
		start := initialLaunches[rig.token(issue)]
		stage, err := store.ReadTaskWorkflowImport(t.Context(), rig.pool, issue.key)
		team, teamErr := st.TaskTeamRun(t.Context(), issue.key)
		if err != nil || teamErr != nil || !stage.Imported || stage.ID == "" || team == "" || start.TeamRun != team ||
			start.BindingID == "" || start.Attempt == "" || start.Launch != 1 {
			t.Fatalf("before release, %s import=%s (settled=%t, error=%v), team=%q (error=%v), native launch=%+v",
				issue.key, stage.ID, stage.Imported, err, team, teamErr, start)
		}
		t.Logf("before release %s has import %s and native attempt %s launch %d, binding %s, generation %d, session %q in %s",
			start.Claim, stage.ID, start.Attempt, start.Launch, start.BindingID, start.ProcessGeneration, start.Session, podOf(start.ProcessLocator))
	}
	if t.Failed() {
		t.FailNow()
	}
	for token, c := range before {
		if !strings.HasPrefix(c.pod, rig.second.prefix) {
			t.Fatalf("the claim %s runs in the pod %q before the release, want one of the second cluster", token, c.pod)
		}
	}

	ran, release := tasks.projectRelease(legion, func() {
		if hold.lapsedBound() {
			t.Fatalf("premise: the rig's hold of the root architect's readiness reached its bound of %s before the release was recorded, so the process could say it was ready first", hold.bound)
		}
		hold.release()
	}, lead)
	if ran.code != 0 || release.FinishedAt == nil {
		t.Fatalf("legion project release exited %d with %+v (stderr %q), want 0 and the release finished", ran.code, release, ran.stderr)
	}
	if sent := rig.agents.prompts(lead.key, string(claim.RoleArchitect)); len(sent) != 0 {
		t.Fatalf("premise: the root architect's process was sent %+v before the release finished, want its task never sent to it", sent)
	}
	if names := rig.second.sandboxNames(); len(names) != 0 {
		t.Fatalf("the second cluster holds %v after the release, want no Sandbox of the project", names)
	}
	printed := release.Result.Claims
	if len(printed) != len(before) {
		t.Fatalf("the release printed the claims %+v, want each of the %d that ran", printed, len(before))
	}
	forecast := make(map[claim.Token]string, len(printed))
	for _, line := range printed {
		if line.Session == "" || !line.BootStarts {
			t.Fatalf("the release printed %+v, want a session the next boot starts", line)
		}
		if want[line.Token] == "" || forecast[line.Token] != "" || line.Session != before[line.Token].session || line.Ended != api.ReleasedClaimStopped {
			t.Fatalf("the release printed %+v, want one stopped line for each original claim and its session: %+v", line, before)
		}
		forecast[line.Token] = want[line.Token]
		t.Logf("the finished release printed %s (session %q, outcome %s, bootStarts=%t)", line.Token, line.Session, line.Ended, line.BootStarts)
	}

	for token, first := range initialLaunches {
		ended, err := st.ReadTaskLaunch(t.Context(), first.TaskLaunch, first.TeamRun)
		if err != nil || ended.EndedAt == nil || ended.BindingID != first.BindingID {
			t.Errorf("the release left the original native launch of %s as %+v, error=%v, want the exact binding ended", token, ended, err)
		}
	}

	rig.stopDaemon()
	beforeMove := rig.agents.processStarts()
	if late := beforeMove[len(initialStarts):]; len(late) != 0 {
		t.Errorf("release and shutdown started %v in the old cluster, want no starts there", late)
	}
	secondRequests := rig.watchStarts()
	rig.aimAt(rig.kube)
	rig.restart()
	secondLaunchReads := make(map[claim.Token][]store.SavedTaskLaunch, len(initialLaunches))
	nativeReturned := func(now map[claim.Token]moveClaim) bool {
		all := true
		for token, first := range initialLaunches {
			launches, err := st.TaskLaunches(t.Context(), first.Issue, moveBackTaskKey)
			if err != nil {
				t.Fatal(err)
			}
			secondLaunchReads[token] = launches
			session := first.Session
			if token == leadToken {
				session = before[token].session
			}
			if !slices.ContainsFunc(launches, func(start store.SavedTaskLaunch) bool {
				return moveBackLaunchMatches(start, token, now[token]) && start.TeamRun == first.TeamRun &&
					start.BindingID != first.BindingID && start.ProcessGeneration > first.ProcessGeneration && start.Session == session
			}) {
				all = false
			}
		}
		return all
	}
	var missing string
	defer func() {
		if t.Failed() && missing != "" {
			t.Logf("the claims that did not run again in the first cluster: %s", missing)
		}
	}()
	returned := testwait.Holds(min(moveBound, testwait.Remaining(t)), movePoll, func() bool {
		if rig.logged(bootPassLine, map[string]string{"boot": "2"}) != 1 {
			return false
		}
		now := m.claimsNow()
		behind := []string{}
		for _, line := range printed {
			c := now[line.Token]
			if !idleRigRunningWord(c.state) || !strings.HasPrefix(c.pod, rig.kube.prefix) || c.registered <= before[line.Token].registered {
				behind = append(behind, fmt.Sprintf("%s state=%s pod=%s registered=%d (was %d)",
					line.Token, c.state, c.pod, c.registered, before[line.Token].registered))
			}
		}
		missing = strings.Join(behind, "; ")
		return len(behind) == 0 && nativeReturned(now)
	})
	if !returned {
		t.Error("timed out waiting for boot 2's task roster pass, all forecast registrations in the first cluster, and both native bindings")
	}
	now := m.claimsNow()
	for _, line := range printed {
		c := now[line.Token]
		if !idleRigRunningWord(c.state) || !strings.HasPrefix(c.pod, rig.kube.prefix) || c.registered <= before[line.Token].registered {
			t.Errorf("after boot 2, %s = %+v, want a running claim in the first cluster with a registration after %d", line.Token, c, before[line.Token].registered)
		}
		if delta := c.registered - before[line.Token].registered; delta != 1 {
			t.Errorf("%s registered %d times after the move back, want exactly one", line.Token, delta)
		}
		if c.session != line.Session {
			t.Errorf("the claim %s runs on session %q in the first cluster, want the %q the release printed", line.Token, c.session, line.Session)
		}
		if was := before[line.Token]; c.launchFailures != was.launchFailures || c.deaths != was.deaths {
			t.Errorf("the claim %s has %d launch failures and %d deaths after the move back, want the %d and %d it had",
				line.Token, c.launchFailures, c.deaths, was.launchFailures, was.deaths)
		}
	}
	if !nativeReturned(now) {
		t.Errorf("after boot 2, native launches = %+v, want new live bindings for the original claims and sessions: %+v", secondLaunchReads, initialLaunches)
	}
	for token, first := range initialLaunches {
		for _, launch := range secondLaunchReads[token] {
			if launch.EndedAt == nil {
				t.Logf("after the move back %s holds launch %d of attempt %s (its first launch was in attempt %s), binding %s, generation %d, session %q",
					token, launch.Launch, launch.Attempt, first.Attempt, launch.BindingID, launch.ProcessGeneration, launch.Session)
			}
		}
	}
	dispatchAPI := dispatch.New(rig.cfg.DispatchURL, api.DaemonAPIVersion(), nil)
	movedStarts := rig.agents.processStarts()[len(beforeMove):]
	owners := 0
	for _, issue := range rig.issues {
		token := rig.token(issue)
		first, held := initialLaunches[token]
		if !held || !claim.IsTreeArchitect(issue.role, issue.key, issue.tree) {
			continue
		}
		owners++
		forecastStarts := false
		for _, line := range printed {
			if line.Token == token {
				forecastStarts = line.BootStarts && !line.BootStartUnknown
			}
		}
		if !forecastStarts {
			t.Errorf("the release forecast for the root architect %s that owns its task is %+v, want BootStarts", token, printed)
		}
		starts := 0
		for _, start := range movedStarts {
			if start.key == idleRigKey(issue.key, string(claim.RoleArchitect)) {
				starts++
			}
		}
		if starts != 1 {
			t.Errorf("boot 2 started the root architect %s %d times, want once: %+v", token, starts, movedStarts)
		}
		team, teamErr := st.TaskTeamRun(t.Context(), issue.key)
		launches, err := st.TaskLaunches(t.Context(), issue.key, moveBackTaskKey)
		snapshot, snapErr := dispatchAPI.WorkflowSnapshot(t.Context(), issue.key)
		var live []store.SavedTaskLaunch
		kept := before[token].session
		for _, launch := range launches {
			if launch.TeamRun != first.TeamRun || launch.Claim != token ||
				launch.Session != kept && (launch.BindingID != first.BindingID || launch.Session != "") {
				t.Errorf("after the move back the task of %s has the launch %+v, want each launch in team %s on its claim and kept session %q, where only the first, whose task the release found unsent (task_launch.go:1162-1163), may carry none",
					token, launch, first.TeamRun, kept)
			}
			if launch.EndedAt == nil {
				live = append(live, launch)
			}
		}
		var previous string
		recorded := false
		for _, attempt := range snapshot.Attempts {
			if len(live) == 1 && attempt.ID == live[0].Attempt {
				previous, recorded = attempt.Previous, attempt.TaskKey == moveBackTaskKey && attempt.TeamRun == first.TeamRun
			}
		}
		var others int
		otherErr := rig.pool.QueryRow(t.Context(), `select count(*) from task_agent_launches
			where issue = $1 and (task_key <> $2 or team_run <> $3::uuid)`, issue.key, moveBackTaskKey, first.TeamRun).Scan(&others)
		if teamErr != nil || err != nil || snapErr != nil || otherErr != nil || team != first.TeamRun || len(live) != 1 ||
			!recorded || previous != first.Attempt || others != 0 {
			t.Errorf("after the move back the root architect %s holds custody of team %q (%v), launches %+v (%v), %d of them live, a Dispatch attempt for the live launch found %t with previous attempt %q (%v), and %d launches of another task or team (%v); want team %s, one live launch on its claim in an attempt of task %s whose previous attempt is %s, and no other launch",
				token, team, teamErr, launches, err, len(live), recorded, previous, snapErr, others, otherErr, first.TeamRun, moveBackTaskKey, first.Attempt)
		} else {
			t.Logf("after the move back the root architect %s holds task %s of team %s: attempt %s after %s, launch %d live on session %q",
				token, moveBackTaskKey, team, live[0].Attempt, previous, live[0].Launch, live[0].Session)
		}
	}
	if owners != 1 {
		t.Errorf("%d root architects held a native task before the release, want the one whose task its owner runs", owners)
	}
	if names := rig.second.sandboxNames(); len(names) != 0 {
		t.Errorf("the second cluster holds %v after the boot, want none", names)
	}
	rig.stopDaemon()
	checkMoveBackStarts(t, rig.agents.processStarts()[len(beforeMove):], forecast, now, rig.kube.prefix)
	afterRequests, err := secondRequests.seen()
	if err != nil {
		t.Fatalf("read positional start requests on boot 2: %v", err)
	}
	for _, issue := range rig.issues {
		key := idleRigKey(issue.key, string(claim.RoleImplementer))
		if len(firstRequests[key]) != 0 || len(afterRequests[key]) != 0 {
			t.Errorf("%s had positional implementation requests before release %v and on boot 2 %v, want native custody alone",
				issue.key, firstRequests[key], afterRequests[key])
		}
	}
}

func moveBackLaunchMatches(start store.SavedTaskLaunch, token claim.Token, c moveClaim) bool {
	return start.Claim == token && start.Session != "" && start.Session == c.session && start.ProcessGeneration == c.generation &&
		start.EndedAt == nil && start.ProcessLocator != nil && podOf(start.ProcessLocator) == c.pod
}

func moveBackUnsentLaunch(start store.SavedTaskLaunch, token claim.Token, c moveClaim) bool {
	return start.Claim == token && start.Session == "" && c.session != "" && c.generation != 0 && start.ProcessGeneration == c.generation &&
		start.EndedAt == nil && start.ProcessLocator != nil && podOf(start.ProcessLocator) == c.pod
}

func checkMoveBackStarts(t *testing.T, observed []idleRigProcessStart, want map[claim.Token]string, live map[claim.Token]moveClaim, cluster string) {
	t.Helper()
	starts := make(map[string][]idleRigProcessStart, len(want))
	for _, start := range observed {
		starts[start.key] = append(starts[start.key], start)
	}
	for token, key := range want {
		got, c := starts[key], live[token]
		t.Logf("runtime starts of %s in the observation window for cluster %q: %+v", token, cluster, got)
		if len(got) != 1 || got[0].generation != c.generation || got[0].podUID != c.pod || !strings.HasPrefix(got[0].podUID, cluster) {
			t.Errorf("runtime starts of %s = %+v, want exactly one in cluster %q for pod %q generation %d", token, got, cluster, c.pod, c.generation)
		}
		delete(starts, key)
	}
	for key, got := range starts {
		t.Errorf("unexpected worker %s started at %+v", key, got)
	}
}
