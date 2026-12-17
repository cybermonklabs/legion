package daemon

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"net/http"
	"slices"
	"strconv"
	"strings"
	"testing"
	"time"

	"github.com/jackc/pgx/v5"

	"github.com/sjawhar/legion/daemon/internal/api"
	"github.com/sjawhar/legion/daemon/internal/claim"
	"github.com/sjawhar/legion/daemon/internal/githubtest"
	"github.com/sjawhar/legion/daemon/internal/phase"
	"github.com/sjawhar/legion/daemon/internal/record"
	"github.com/sjawhar/legion/daemon/internal/runtime"
	"github.com/sjawhar/legion/daemon/internal/shimwire"
	"github.com/sjawhar/legion/daemon/internal/store"
	"github.com/sjawhar/legion/daemon/internal/supervise"
	"github.com/sjawhar/legion/daemon/internal/workspace"
)

// The end of a task that a CI job's check decides, on the whole daemon: the real Dispatch this
// checkout builds, reading each head's CI from the listener's record the rig writes and publishing
// each check state the listener's settlement moves (scratch_dispatch_ci_test.go's fixture, which
// the fix rig stands on), the daemon over the fake runtime, and GitHub's events on the
// notification stream. Each issue's Verification document holds k1, which its tester records, and
// k-ci, which the CI job unit proves.

// fixEndIssues are the issues of TestVFixEnd, tasks A to G in order, each on a pull request of its
// own; no two titles share a word that counts (walkTitles says why).
var fixEndIssues = []fixRigIssue{
	{title: "Alpha cache keeps entries warm", number: 11, verification: fixRigVerification},
	{title: "Bravo parser accepts tabs", number: 12, verification: fixRigVerification},
	{title: "Charlie exporter writes rows", number: 13, verification: fixRigVerification},
	{title: "Delta logger rotates files", number: 14, verification: fixRigVerification},
	{title: "Echo router trims slashes", number: 15, verification: fixRigVerification},
	{title: "Foxtrot scheduler retries jobs", number: 16, verification: fixRigVerification},
	{title: "Golf mailer queues digests", number: 17, verification: fixRigVerification},
}

// fixEnd is one issue the test walks: its key, its head X, the next run id of its job unit, and
// its claimants by role.
type fixEnd struct {
	r       *fixRig
	key     string
	x       string
	run     int64
	workers map[claim.Role]*stepClaimant
}

// walking moves the rig's steps to the issue of place in the run, and answers its walk.
func (r *fixRig) walking(place int) *fixEnd {
	r.t.Helper()
	r.on(r.issues[place].key)
	return &fixEnd{r: r, key: r.key, x: scratchCIHead(r.key, "x"), run: int64(r.number) * 100, workers: map[claim.Role]*stepClaimant{}}
}

// at moves the rig's steps back to this issue.
func (e *fixEnd) at() *fixRig {
	e.r.t.Helper()
	e.r.on(e.key)
	return e.r
}

// worker is role's claimant on this issue.
func (e *fixEnd) worker(role claim.Role) *stepClaimant {
	e.r.t.Helper()
	if c, ok := e.workers[role]; ok {
		return c
	}
	c := e.at().worker(role)
	e.workers[role] = c
	return c
}

// unit is the next run of the job unit at X, in status with conclusion.
func (e *fixEnd) unit(status, conclusion string) githubtest.CheckRun {
	e.run++
	return unitRun(e.run, status, conclusion)
}

// planAndGate is the owner giving the plan of one task of steps, and the person approving the
// spec, after which the task's first step starts at first.
func (e *fixEnd) planAndGate(first phase.Phase, steps ...string) {
	r := e.at()
	r.t.Helper()
	artifact := r.givePlan(steps...)
	r.fact("plan-registered", "%s's plan.md %s takes steps %q", e.key, artifact, strings.Join(steps, " "))
	r.openGate(first)
}

// testerAloneAndGate is the plan of one task whose one step is the tester's, which merges where
// merges says, and the person approving the spec, after which the task stands in testing. It
// answers the id of the plan's document. The registration route refuses a task with no
// implementer step (plan.Supported), so the owner's plan.md is put in Dispatch and its rows are
// written into the daemon's store as the route's fact writes an owner's plan (the engine's
// writeVersion): they stand for a stored plan the route cannot write.
func (e *fixEnd) testerAloneAndGate(merges bool) string {
	r := e.at()
	r.t.Helper()
	artifact := r.document("plan.md", planOf("tester"))
	if err := store.Transact(context.Background(), r.st.Pool(), func(ctx context.Context, tx pgx.Tx) error {
		version := record.PlanVersion{Issue: e.key, Generation: 1, Version: 1, ArtifactID: artifact, Source: record.PlanSourceOwner,
			GivenBy: r.token(claim.RoleArchitect), GivenAt: time.Now().UTC()}
		task := record.PlanTask{Issue: e.key, Generation: 1, Task: "a", PlanVersion: 1, BlockText: "Make the change the issue asks for.",
			Merges: merges, State: record.TaskWaiting}
		steps := []record.PlanStep{{Issue: e.key, Generation: 1, Task: "a", Position: 1, Role: "tester", Type: "testing"}}
		return r.records.PutPlan(ctx, tx, version, []record.PlanTask{task}, steps)
	}); err != nil {
		r.t.Fatalf("write the plan rows of %s's tester alone: %v", e.key, err)
	}
	r.fact("plan-seeded", "%s's plan.md %s takes the step tester alone, merges %t, its rows written into the daemon's store", e.key, artifact, merges)
	r.openGate(phase.Testing)
	return artifact
}

// testerAloneToItsEnd is a task of the tester alone walking to its end, which merges where merges
// says: the plan and the gate (testerAloneAndGate), the pull request opening at X with unit
// running there, and the tester recording k1 and completing at X, unit passing there first where
// passes says. It answers the plan's document.
func (e *fixEnd) testerAloneToItsEnd(merges, passes bool) string {
	e.r.t.Helper()
	artifact := e.testerAloneAndGate(merges)
	e.opensAtX()
	e.testerRecordsK1()
	if passes {
		e.unitPasses()
	}
	e.testerCompletes()
	return artifact
}

// assertStoppedOnce fails unless the issue stands held for its stopped task, no fix ever started,
// and its owner got one notice: one task-stopped notice that names each of names, and no
// ci-failed notice.
func (e *fixEnd) assertStoppedOnce(t *testing.T, names ...string) {
	t.Helper()
	e.awaitRowsFinished(record.OutboxKindNotice)
	if stands := e.standing(); stands.Phase != phase.Held || stands.HoldReason != string(record.HoldTaskStopped) {
		t.Fatalf("%s stands in %s held for %q, want held for %q", e.key, stands.Phase, stands.HoldReason, record.HoldTaskStopped)
	}
	if fixes := e.fixes(); len(fixes) != 0 {
		t.Fatalf("the fixes of %s = %+v, want none: its task has no implementation step", e.key, fixes)
	}
	if told := e.toldOwner("ci-failed"); len(told) != 0 {
		t.Fatalf("the ci-failed notices of %s's owner = %+v, want none: the stop's notice is the one", e.key, told)
	}
	told := e.toldOwner("task-stopped")
	if len(told) != 1 {
		t.Fatalf("the task-stopped notices of %s's owner = %+v, want one", e.key, told)
	}
	for _, name := range append([]string{"was stopped"}, names...) {
		if !strings.Contains(told[0].Reason, name) {
			t.Fatalf("the task-stopped notice of %s's owner = %q, want it to name %q", e.key, told[0].Reason, name)
		}
	}
}

// opensAtX is the pull request opening at X with unit running there, as CI starts on the push that
// opens it: the fake and the listener's record set the run first (setRun), so Dispatch's first
// settle at X reads it in progress, the stand-in opens the pull request, and the opened event is
// sent; it returns once the daemon records the pull request at X.
func (e *fixEnd) opensAtX() {
	r := e.at()
	r.t.Helper()
	r.setRun(e.x, e.unit("in_progress", ""))
	opened := r.tick()
	r.pulls.open(r.number, e.x, opened)
	r.awaitProcessed(r.publishPullRequest("opened", e.x, opened, nil))
	r.await(e.key+"'s pull request record at X", func() bool {
		pr := r.pullRequest()
		return pr != nil && pr.HeadSHA == e.x
	})
}

// pushesY is the fix's one push of Y to the task's branch, as GitHub sends it: the stand-in moves
// the pull request to Y first, then the push and the synchronize are sent. It returns Y once the
// daemon records the pull request at Y.
func (e *fixEnd) pushesY() string {
	r := e.at()
	r.t.Helper()
	y := scratchCIHead(e.key, "y")
	moved := r.tick()
	// The fake runtime pushes no ref, so cleanup needs this ref to exercise DELETE.
	r.pulls.refs.Set(liveRepo, e.fixBranch(), y)
	r.pulls.move(r.number, y, moved)
	push := r.publishPush(e.x, y)
	synchronize := r.publishPullRequest("synchronize", y, moved, map[string]string{"before": e.x, "sender": implementerLogin})
	r.awaitProcessed(push)
	r.awaitProcessed(synchronize)
	r.await(e.key+"'s pull request record at Y", func() bool {
		pr := r.pullRequest()
		return pr != nil && pr.HeadSHA == y
	})
	return y
}

// implementsAtX is the implementer taking its task, the pull request opening at X, and the
// implementer completing at X; it returns once the issue stands in testing.
func (e *fixEnd) implementsAtX() {
	r := e.at()
	r.t.Helper()
	implementer := e.worker(claim.RoleImplementer)
	implementer.take()
	e.opensAtX()
	r.on(e.key)
	handoff, version := r.writeHandoff(implementer.session, "implement")
	if status, body := r.complete(implementer, api.HandoffCompleteRequest{Summary: "implemented", Commit: e.x, HandoffID: handoff, HandoffVersion: version}); status != http.StatusOK {
		r.t.Fatalf("%s's implementer's completion at X = %d %s, want 200", e.key, status, body)
	}
	implementer.endTurn()
	r.waitPhase(phase.Testing)
}

// testerRecordsK1 is the tester taking its task and recording its pass of k1 at X, once the daemon
// holds k-ci's first state there; it returns once the daemon holds k1 yes at X.
func (e *fixEnd) testerRecordsK1() {
	r := e.at()
	r.t.Helper()
	tester := e.worker(claim.RoleTester)
	tester.take()
	r.on(e.key)
	r.awaitState(scratchCICheck, e.x, "that says no run concluded there", func(held scratchCIState) bool {
		return held.CICase == scratchCINotCompleted || held.CICase == scratchCIAbsent
	})
	r.awaitState("k1", e.x, "of any word", func(scratchCIState) bool { return true })
	r.recordResult(tester, "k1", e.x)
	r.awaitState("k1", e.x, "yes", func(held scratchCIState) bool { return held.State == "yes" })
}

// testerCompletes is the tester completing at X; it returns once its row is completed.
func (e *fixEnd) testerCompletes() {
	r := e.at()
	r.t.Helper()
	tester := e.worker(claim.RoleTester)
	handoff, version := r.writeHandoff(tester.session, "test")
	if status, body := r.complete(tester, api.HandoffCompleteRequest{Summary: "k1 holds", Commit: e.x, HandoffID: handoff, HandoffVersion: version}); status != http.StatusOK {
		r.t.Fatalf("%s's tester's completion at X = %d %s, want 200", e.key, status, body)
	}
	tester.endTurn()
	r.await(e.key+"'s tester's row completed", func() bool { return r.phaseOf(claim.RoleTester).Completed() })
}

// unitEnds is a run of unit at X: the fake sets it, and the listener's settlement of it is
// published; it returns once the daemon holds the state of k-ci at X that want accepts.
func (e *fixEnd) unitEnds(run githubtest.CheckRun, what string, want func(scratchCIState) bool) scratchCIState {
	r := e.at()
	r.t.Helper()
	r.setRun(e.x, run)
	r.settle(e.x, run)
	return r.awaitState(scratchCICheck, e.x, what, want)
}

// unitPasses is a run of unit at X concluding success; it returns once the daemon holds k-ci yes.
func (e *fixEnd) unitPasses() {
	e.r.t.Helper()
	e.unitEnds(e.unit("completed", "success"), "yes", func(held scratchCIState) bool { return held.State == "yes" })
}

// unitFails is a run of unit at X concluding failure, with its page; it returns once the daemon
// holds k-ci's failure there, and answers the run.
func (e *fixEnd) unitFails() githubtest.CheckRun {
	e.r.t.Helper()
	run := e.unit("completed", "failure")
	e.unitEnds(run, "failure", func(held scratchCIState) bool { return held.CICase == "failure" })
	return run
}

// unitRunsAgain is a new run of unit at X that has not concluded; it returns once the daemon holds
// k-ci's state there saying so.
func (e *fixEnd) unitRunsAgain() {
	e.r.t.Helper()
	e.unitEnds(e.unit("in_progress", ""), "that says its run has not concluded", func(held scratchCIState) bool {
		return held.CICase == scratchCINotCompleted
	})
}

// standing is where the issue stands in the daemon's served state: its phase and hold reason.
func (e *fixEnd) standing() api.Issue {
	return e.r.d.state().Issues[e.key]
}

// Both outcomes must reach this barrier, so bypassing the CI hold fails the next assertion.
func (e *fixEnd) awaitEndOrHold() api.Issue {
	r := e.at()
	r.t.Helper()
	var stands api.Issue
	r.await(e.key+" held before its merge, or merging beside its retro", func() bool {
		stands = e.standing()
		return stands.Phase == phase.Held || stands.Phase == phase.Merging
	})
	return stands
}

// fixEndFix is a fix of the issue's task as task_fixes holds it.
type fixEndFix struct {
	fix                                 int
	state, check, head, endHead, result string
	jobName, jobURL                     string
	way                                 int
}

// returns is how many returns the issue's task counts (plan_tasks.pass).
func (e *fixEnd) returns() int {
	r := e.r
	r.t.Helper()
	var pass int
	if err := r.st.Pool().QueryRow(context.Background(), `select pass from plan_tasks where issue = $1 and generation = 1 and task = 'a'`,
		e.key).Scan(&pass); err != nil {
		r.t.Fatalf("read the returns of %s's task: %v", e.key, err)
	}
	return pass
}

// fixes is each fix of the issue's task, by number.
func (e *fixEnd) fixes() []fixEndFix {
	r := e.r
	r.t.Helper()
	rows, err := r.st.Pool().Query(context.Background(), `select fix, state, check_id, head, end_head, result, job_name, job_url, way
		from task_fixes where issue = $1 order by fix`, e.key)
	if err != nil {
		r.t.Fatalf("read the fixes of %s: %v", e.key, err)
	}
	var fixes []fixEndFix
	var f fixEndFix
	if _, err := pgx.ForEachRow(rows, []any{&f.fix, &f.state, &f.check, &f.head, &f.endHead, &f.result, &f.jobName, &f.jobURL, &f.way}, func() error {
		fixes = append(fixes, f)
		return nil
	}); err != nil {
		r.t.Fatalf("read the fixes of %s: %v", e.key, err)
	}
	return fixes
}

// failures is each failure of a check at a head of the issue's task, as `<check>@<head> <went_to>
// <fix>`.
func (e *fixEnd) failures() []string {
	r := e.r
	r.t.Helper()
	rows, err := r.st.Pool().Query(context.Background(), `select check_id || '@' || head || ' ' || went_to || ' ' || fix
		from ci_failures where issue = $1 order by check_id, head`, e.key)
	if err != nil {
		r.t.Fatalf("read the failures of %s: %v", e.key, err)
	}
	failures, err := pgx.CollectRows(rows, pgx.RowTo[string])
	if err != nil {
		r.t.Fatalf("read the failures of %s: %v", e.key, err)
	}
	return failures
}

// awaitRowsFinished waits until the outbox holds no row of kind of the issue.
func (e *fixEnd) awaitRowsFinished(kind record.OutboxKind) {
	r := e.at()
	r.t.Helper()
	r.await(fmt.Sprintf("every %s row of %s finished", kind, e.key), func() bool { return r.unfinishedRows(kind) == 0 })
}

// toldOwner is each notice of kind the Envoy listener's stand-in took on the issue's architect's
// topic, oldest first.
func (e *fixEnd) toldOwner(kind record.NoticeKind) []record.Notice {
	r := e.r
	r.t.Helper()
	topic := "notifications.role." + string(r.tokenOf(e.key, claim.RoleArchitect))
	var told []record.Notice
	for _, published := range fixRigNotices(r.notices) {
		if published.Topic != topic {
			continue
		}
		var notice record.Notice
		if err := json.Unmarshal([]byte(published.Payload), &notice); err != nil || notice.Kind != kind {
			continue
		}
		told = append(told, notice)
	}
	return told
}

// fixBranch is the own branch of fix 1 of the issue's task, beside the task's branch, which every
// start of the fix names and its adoption reads (claim.BesideBranch of the implementer).
func (e *fixEnd) fixBranch() string {
	e.r.t.Helper()
	branch, err := claim.BesideBranch(e.key, 1, "a", 1, claim.RoleImplementer)
	if err != nil {
		e.r.t.Fatalf("name fix 1's own branch of %s: %v", e.key, err)
	}
	return branch
}

// pendingFix is the fix, the fix's commit and the fix's own branch the pending delivery of the
// issue's implementer names, zero where it holds none.
func (e *fixEnd) pendingFix() (int, string, string) {
	r := e.r
	r.t.Helper()
	var fix int
	var from, branch string
	err := r.st.Pool().QueryRow(context.Background(), `select fix, fix_from, fix_branch from pending_task_deliveries where claim_token = $1`,
		string(r.tokenOf(e.key, claim.RoleImplementer))).Scan(&fix, &from, &branch)
	if err != nil && !errors.Is(err, pgx.ErrNoRows) {
		r.t.Fatalf("read the pending delivery of %s's implementer: %v", e.key, err)
	}
	return fix, from, branch
}

// fixAdoptions is each adoption of the working copy the fake runtime made for the issue's
// implementer that names a fix's commit or a fix's branch, oldest first.
func (e *fixEnd) fixAdoptions() []runtime.Adoption {
	r := e.r
	token := r.tokenOf(e.key, claim.RoleImplementer)
	var adoptions []runtime.Adoption
	for _, call := range r.rt.CallsOf("AdoptWorkingCopy") {
		if call.Locator.Claim == token && (call.Adoption.FixFrom != "" || call.Adoption.FixBranch != "") {
			adoptions = append(adoptions, call.Adoption)
		}
	}
	return adoptions
}

// assertFixAdopted fails unless the latest adoption of a fix's working copy for the issue's
// implementer names fix 1's commit X and its own branch, and moves nothing, so the shim makes the
// fix's copy at X or at the head of that branch.
func (e *fixEnd) assertFixAdopted(t *testing.T) {
	t.Helper()
	want := runtime.Adoption{FixFrom: e.x, FixBranch: e.fixBranch()}
	if adoptions := e.fixAdoptions(); len(adoptions) == 0 || adoptions[len(adoptions)-1] != want {
		t.Fatalf("the fix adoptions of %s's implementer = %+v, want the latest %+v", e.key, adoptions, want)
	}
}

// fixEndHoldLine is the line the supervise machine logs where it holds a phase task for another
// claim's turn in the working copy the task's adoption rewrites (supervise/delivery.go, sendPending).
const fixEndHoldLine = "the phase task waits rather than adopt the working copy they share"

// awaitFixTask waits for the fix's task to reach the implementer's shim, or for the daemon to log
// that it holds the fix's task for another claim's turn; one of the two comes whatever the turn
// hold decides. It answers the prompt, and the log line where the hold came instead, or came before
// the prompt (fixHoldLine). It needs the rig's log of the outbox (logOutbox).
func (e *fixEnd) awaitFixTask() (shimwire.Prompt, string) {
	r := e.at()
	r.t.Helper()
	implementer := e.worker(claim.RoleImplementer)
	var prompt shimwire.Prompt
	var held string
	r.await("the fix's task on "+e.key+"'s implementer, or the hold of it for another claim's turn", func() bool {
		select {
		case prompt = <-implementer.prompts:
			held = e.fixHoldLine(prompt.DeliveryID)
			return true
		default:
		}
		held = e.fixHoldLine("")
		return held != ""
	})
	return prompt, held
}

// fixHoldLine is the daemon's line that holds a task of the fix for another claim's turn, "" for
// none: the hold line of the implementer's claim (fixEndHoldLine) whose delivery is a start of fix
// 1 the outbox was given (fixStartRows), or sent, the delivery a prompt of the fix's task carried
// ("" before one came). A hold of another task of the implementer's, its own step's before the fix
// started among them, is no hold of the fix's: the turn hold rightly holds a task of the task's
// working copy for a turn there (supervise's Machine.adoptedCopy), and the whole log holds that
// line from then on.
func (e *fixEnd) fixHoldLine(sent string) string {
	r := e.r
	r.t.Helper()
	token := `"claim":"` + string(e.worker(claim.RoleImplementer).token) + `"`
	var deliveries []string
	for _, id := range e.fixStartRows() {
		deliveries = append(deliveries, `"delivery":"`+outboxDeliveryPrefix+strconv.FormatInt(id, 10)+`"`)
	}
	if sent != "" {
		deliveries = append(deliveries, `"delivery":"`+sent+`"`)
	}
	for line := range strings.SplitSeq(r.logs.String(), "\n") {
		if strings.Contains(line, fixEndHoldLine) && strings.Contains(line, token) &&
			slices.ContainsFunc(deliveries, func(delivery string) bool { return strings.Contains(line, delivery) }) {
			return line
		}
	}
	return ""
}

// fixStarts is the start of fix 1 for k-ci at X, after the daemon holds the failure: its row
// stands for k-ci at X; once the read of its job is finished it runs, with the job unit and the
// run's page; and its task reaches the implementer, or is held for a turn. It answers the prompt
// and the hold's line.
func (e *fixEnd) fixStarts(t *testing.T, run githubtest.CheckRun) (shimwire.Prompt, string) {
	t.Helper()
	if fixes := e.fixes(); len(fixes) != 1 || fixes[0].check != scratchCICheck || fixes[0].head != e.x {
		t.Fatalf("the fixes of %s once the daemon holds k-ci's failure at X = %+v, want fix 1 for k-ci at %s", e.key, fixes, e.x)
	}
	e.awaitRowsFinished(record.OutboxKindFixJobRead)
	if fixes := e.fixes(); len(fixes) != 1 || fixes[0].state != string(record.FixRunning) || fixes[0].jobName != scratchCIJob || fixes[0].jobURL != run.HTMLURL {
		t.Fatalf("the fix of %s once its job's read finished = %+v, want it running with the job %s at %s, as Dispatch reads them", e.key, fixes, scratchCIJob, run.HTMLURL)
	}
	return e.awaitFixTask()
}

// fixDir is the directory of the fix's own working copy beside the issue's workspace
// (workspace.FixDir), where the daemon's runtime places that workspace (engineWorkspaceDir).
func (e *fixEnd) fixDir() string {
	e.r.t.Helper()
	dir := issueWorkspaceDir(engineWorkspaceDir(e.r.cfg))(record.Issue{Key: e.key, Repo: liveRepo})
	if dir == "" {
		e.r.t.Fatalf("UNKNOWN: the daemon's runtime places no workspace for %s in %s, so no fix's directory can be read", e.key, liveRepo)
	}
	return workspace.FixDir(dir)
}

// assertFixTask fails unless prompt is the fix's task, naming k-ci, X, the job unit, the run's
// page and the fix's own directory, rather than held is the hold of it, naming the claim that held
// it.
func (e *fixEnd) assertFixTask(t *testing.T, prompt shimwire.Prompt, held string, run githubtest.CheckRun) {
	t.Helper()
	if held != "" {
		t.Fatalf("the daemon held %s's fix task for another claim's turn: %s", e.key, held)
	}
	for _, value := range []string{scratchCICheck, e.x, scratchCIJob, run.HTMLURL, "directory " + e.fixDir() + "."} {
		if !strings.Contains(prompt.Message, value) {
			t.Fatalf("the fix's task of %s does not name %q: %q", e.key, value, prompt.Message)
		}
	}
}

// fixEndRecord is one step record as Dispatch's read of an issue's steps serves it, with its
// commits and its fix's check.
type fixEndRecord struct {
	Kind        string     `json:"kind"`
	Step        int        `json:"step"`
	Attempt     int        `json:"attempt"`
	Role        string     `json:"role"`
	Result      string     `json:"result"`
	EndedAt     *time.Time `json:"ended_at"`
	StartCommit *string    `json:"start_commit"`
	EndCommit   *string    `json:"end_commit"`
	FixCheck    *string    `json:"fix_check"`
}

// records is Dispatch's read of the issue's steps (GET /api/v1/issues/{key}/steps), each record of
// each task, once every step-record row of the issue has left the daemon's outbox.
func (e *fixEnd) records() []fixEndRecord {
	r := e.at()
	r.t.Helper()
	e.awaitRowsFinished(record.OutboxKindStepRecord)
	var read struct {
		Tasks []struct {
			Steps []fixEndRecord `json:"steps"`
		} `json:"tasks"`
	}
	if err := r.personRead("/api/v1/issues/"+e.key+"/steps", &read); err != nil {
		r.t.Fatalf("read the steps of %s: %v", e.key, err)
	}
	var records []fixEndRecord
	for _, task := range read.Tasks {
		records = append(records, task.Steps...)
	}
	r.fact("steps", "Dispatch's read of %s's steps: %+v", e.key, records)
	return records
}

// fixEndPlan is one finished issue as Dispatch's read of a project's plans serves it: its key and
// its count of fixes, the step records that name a fix's check.
type fixEndPlan struct {
	Issue string `json:"issue"`
	Fixes int    `json:"fixes"`
}

// fixEndRecordOf is the record of kind, step and attempt among records, and whether there is one.
func fixEndRecordOf(records []fixEndRecord, kind string, step, attempt int) (fixEndRecord, bool) {
	at := slices.IndexFunc(records, func(r fixEndRecord) bool { return r.Kind == kind && r.Step == step && r.Attempt == attempt })
	if at < 0 {
		return fixEndRecord{}, false
	}
	return records[at], true
}

// fixEndCommit is commit as a failure names it, "none" for no commit.
func fixEndCommit(commit *string) string {
	if commit == nil {
		return "none"
	}
	return *commit
}

// assertRecord fails unless records holds the record of step and attempt, kind step, starting at
// start and ending at end, each "none" where the record must name no commit, and naming check as
// its fix's check ("" for none).
func assertRecord(t *testing.T, key string, records []fixEndRecord, step, attempt int, start, end, check string) {
	t.Helper()
	got, ok := fixEndRecordOf(records, "step", step, attempt)
	switch {
	case !ok:
		t.Fatalf("%s's steps hold no record of step %d attempt %d: %+v", key, step, attempt, records)
	case fixEndCommit(got.StartCommit) != start:
		t.Fatalf("%s's step %d attempt %d starts at %s, want %s", key, step, attempt, fixEndCommit(got.StartCommit), start)
	case fixEndCommit(got.EndCommit) != end:
		t.Fatalf("%s's step %d attempt %d ends at %s, want %s", key, step, attempt, fixEndCommit(got.EndCommit), end)
	case check != fixEndCommitOrEmpty(got.FixCheck):
		t.Fatalf("%s's step %d attempt %d names the fix's check %q, want %q", key, step, attempt, fixEndCommitOrEmpty(got.FixCheck), check)
	}
}

// fixEndCommitOrEmpty is value, "" for none.
func fixEndCommitOrEmpty(value *string) string {
	if value == nil {
		return ""
	}
	return *value
}

// retroAndMerge is the retro reported and GitHub's merge of the pull request at head; it returns
// once the issue closes on the checks of its goal, done in the daemon and in Dispatch.
func (e *fixEnd) retroAndMerge(head string) {
	r := e.at()
	r.t.Helper()
	e.retroThenMerge(head)
	r.waitPhase(phase.Done)
	r.await(e.key+" done in Dispatch with its closed_at", func() bool {
		status, closed := r.dispatchIssue()
		return status == record.DoneStatus && closed != nil
	})
}

// retroThenMerge is the retro reported and GitHub's merge of the pull request at head; it returns
// once the daemon has processed the merge.
func (e *fixEnd) retroThenMerge(head string) {
	r := e.at()
	r.t.Helper()
	e.reportRetro()
	merged := r.tick()
	mergeSHA := scratchCIHead(e.key, "merge")
	r.pulls.merge(r.number, mergeSHA, merged)
	r.awaitProcessed(r.publishPullRequest("closed", head, merged, map[string]string{"merged": "true", "merge_commit_sha": mergeSHA}))
}

// D and E both stand in merging; the run's retro record distinguishes their failure windows.
func (e *fixEnd) retroOpen() bool {
	r := e.r
	r.t.Helper()
	var open bool
	if err := r.st.Pool().QueryRow(context.Background(), `select opened_at is not null and ended_at is null from run_retros
		where issue = $1 and generation = 1`, e.key).Scan(&open); err != nil {
		r.t.Fatalf("read the retro of %s's run 1: %v", e.key, err)
	}
	return open
}

// A retro beside the merge is a no-phase report, not a phase handoff.
func (e *fixEnd) reportRetro() {
	r := e.at()
	r.t.Helper()
	if !e.retroOpen() {
		r.t.Fatalf("%s's retro beside the merge is not open when its implementer reports it", e.key)
	}
	implementer := e.worker(claim.RoleImplementer)
	if status, body := r.complete(implementer, r.retroCompletion(&record.PlanRating{Rating: 4, Reason: "The plan fit the work."})); status != http.StatusOK {
		r.t.Fatalf("%s's retro report = %d %s, want 200", e.key, status, body)
	}
	implementer.endTurn()
	r.await(e.key+"'s retro beside the merge ended by its report", func() bool { return !e.retroOpen() })
	r.waitPhase(phase.Merging)
	r.awaitLaunch(r.token(claim.RoleMerger))
}

// Waiting only for merging would leave failed branch-deletion rows retrying unnoticed.
func (e *fixEnd) assertBesideBranchesDeleted(t *testing.T) {
	t.Helper()
	e.awaitRowsFinished(record.OutboxKindBesideBranchesDelete)
	prefix, err := claim.BesideFixPrefix(e.key, 1, "a", 1)
	if err != nil {
		t.Fatalf("name the prefix of the branches beside fix 1 of %s: %v", e.key, err)
	}
	listed := false
	for _, request := range e.r.pulls.refs.Requests() {
		if request.Method == http.MethodGet && request.Path == "/git/matching-refs/heads/"+prefix {
			if request.Status != http.StatusOK {
				t.Fatalf("the list of the branches beside fix 1 of %s was answered %d, want 200", e.key, request.Status)
			}
			listed = true
		}
	}
	if !listed {
		t.Fatalf("the deletion of the branches beside fix 1 of %s made no list request under %s: %+v", e.key, prefix, e.r.pulls.refs.Requests())
	}
	if left := e.r.pulls.refs.Branches(liveRepo, prefix); len(left) != 0 {
		t.Fatalf("the branches beside fix 1 of %s left after the deletion = %v, want none", e.key, left)
	}
}

// Completing the tester while unit still runs must exercise the task's CI hold.
func (e *fixEnd) walkToTheEndWhileTheJobRuns() api.Issue {
	e.r.t.Helper()
	e.planAndGate(phase.Implementing, "implementer", "tester")
	e.implementsAtX()
	e.testerRecordsK1()
	e.testerCompletes()
	return e.awaitEndOrHold()
}

// TestVFixEnd drives the end of a task that a CI job's check decides through the whole daemon.
//
//   - A (`implementer tester`): the tester passes while unit runs at X, and the task is not done:
//     it is held for its CI. unit fails there, and a fix starts whose task names the job and its
//     page, which the daemon read from Dispatch. The fix ends with no commit, and unit fails again
//     at X: no second fix starts, and the owner gets one ci-failed notice naming k-ci.
//   - B: the same, and then unit passes at X: the task is done only then, and its fix counts no
//     return.
//   - C (`tester` alone): unit fails at its end: no fix starts, Legion stops C as a task with no
//     step to return to, and its owner gets one notice, the stop's, naming k-ci and the stop. A
//     later version of the plan that changes C (`implementer tester`) starts it again at its first
//     step.
//   - D (`implementer tester`): unit passed at X before the tester completed, so the retro runs;
//     unit fails at X while it does: no fix starts, and the failure is the merger's. The merge then
//     leaves D in verifying, since k-ci has no pass at its head, and its owner gets one
//     close-wait-no-result notice naming k-ci.
//   - E (`tester` alone, merging by itself): unit passed at X, so the retro and the merge run; unit
//     fails at X while Legion runs the merge: no fix starts, the failure is the merger's, and
//     Legion does not stop E at it. The merger returns E to implementing, as its prompt names it,
//     and E stops as a task with no step to return to: its owner gets one notice, the stop's.
//   - F (`implementer tester reviewer`): unit fails at X while the reviewer's turn is open, and the
//     fix's task reaches the implementer while it stays open, its adoption naming the fix's commit
//     and the fix's own branch; the fix pushes Y and ends there.
//   - G: the same, with the implementer's task held by its own turn while the daemon restarts: after
//     the restart its adoption names the fix's commit and the fix's own branch.
//   - The records: each record of each task holds its start and end commits, each fix's record
//     names k-ci, the record of F's fix ends at Y, and the project's read gives each finished
//     issue's fixes, B's one among them. D is not finished, so its count of fixes, none, is read
//     from its own steps.
func TestVFixEnd(t *testing.T) {
	t.Parallel()
	r := newFixRig(t, new(true), fixEndIssues...)
	// The hold of the fix's task is told from the holds of the implementer's other tasks by the
	// outbox rows of the fix's start (fixHoldLine), which the rig's log of the outbox keeps.
	r.logOutbox()
	a, b, c, d, e, f, g := r.walking(0), r.walking(1), r.walking(2), r.walking(3), r.walking(4), r.walking(5), r.walking(6)

	// Each check runs on the test's own goroutine, in its order, between the facts that name it
	// (fixRig.walk), and in no subtest: the rig fails the test it was made with, and its watcher
	// logs through that test from a goroutine of its own, so a check in a subtest would fail its
	// parent from the subtest's goroutine. A check that fails ends the test, and the checks after
	// it do not run.
	r.walk("A is not done while its job runs, and its fix ends at its one notice", func() {
		stands := a.walkToTheEndWhileTheJobRuns()
		if stands.Phase != phase.Held || stands.HoldReason != string(record.HoldForCI) {
			t.Fatalf("%s stands in %s held for %q while unit runs at X, want held for %q", a.key, stands.Phase, stands.HoldReason, record.HoldForCI)
		}
		run := a.unitFails()
		prompt, held := a.fixStarts(t, run)
		a.assertFixTask(t, prompt, held, run)
		a.assertFixAdopted(t)
		implementer := a.worker(claim.RoleImplementer)
		implementer.answer()
		implementer.send(shimwire.AgentStart{DeliveryID: prompt.DeliveryID})
		implementer.waitState(supervise.StateWorking)
		ar := a.at()
		handoff, version := ar.writeHandoff(implementer.session, "implement")
		if status, body := ar.complete(implementer, api.HandoffCompleteRequest{Summary: "the job's failure is not the change's", Commit: a.x,
			HandoffID: handoff, HandoffVersion: version}); status != http.StatusOK {
			t.Fatalf("the fix's completion at X = %d %s, want 200", status, body)
		}
		implementer.endTurn()
		ar.await(a.key+"'s fix ended", func() bool {
			fixes := a.fixes()
			return len(fixes) == 1 && fixes[0].state == string(record.FixEnded) && fixes[0].way != 0
		})
		a.unitRunsAgain()
		a.unitFails()
		a.awaitRowsFinished(record.OutboxKindNotice)
		if fixes := a.fixes(); len(fixes) != 1 || fixes[0].endHead != a.x || fixes[0].result != "passed" {
			t.Fatalf("the fixes of %s after unit failed again at X = %+v, want its one fix, ended passed at X", a.key, fixes)
		}
		told := a.toldOwner("ci-failed")
		if len(told) != 1 || !strings.Contains(told[0].Reason, scratchCICheck) {
			t.Fatalf("the ci-failed notices of %s's owner = %+v, want one naming %s", a.key, told, scratchCICheck)
		}
		if stands := a.standing(); stands.Phase != phase.Held || stands.HoldReason != string(record.HoldForCI) {
			t.Fatalf("%s stands in %s held for %q once unit failed again, want held for %q", a.key, stands.Phase, stands.HoldReason, record.HoldForCI)
		}
	})

	r.walk("B is done only after its job passed, and its fix counts no return", func() {
		if stands := b.walkToTheEndWhileTheJobRuns(); stands.Phase != phase.Held {
			t.Fatalf("%s stands in %s while unit runs at X, want held", b.key, stands.Phase)
		}
		run := b.unitFails()
		prompt, held := b.fixStarts(t, run)
		b.assertFixTask(t, prompt, held, run)
		b.assertFixAdopted(t)
		implementer := b.worker(claim.RoleImplementer)
		implementer.answer()
		implementer.send(shimwire.AgentStart{DeliveryID: prompt.DeliveryID})
		implementer.waitState(supervise.StateWorking)
		br := b.at()
		handoff, version := br.writeHandoff(implementer.session, "implement")
		if status, body := br.complete(implementer, api.HandoffCompleteRequest{Summary: "the job's failure is not the change's", Commit: b.x,
			HandoffID: handoff, HandoffVersion: version}); status != http.StatusOK {
			t.Fatalf("the fix's completion at X = %d %s, want 200", status, body)
		}
		implementer.endTurn()
		br.await(b.key+"'s fix ended", func() bool {
			fixes := b.fixes()
			return len(fixes) == 1 && fixes[0].state == string(record.FixEnded) && fixes[0].way != 0
		})
		if stands := b.standing(); stands.Phase != phase.Held {
			t.Fatalf("%s stands in %s once its fix ended while unit fails at X, want held", b.key, stands.Phase)
		}
		b.unitRunsAgain()
		b.unitPasses()
		br.waitPhase(phase.Merging)
		if returns := b.returns(); returns != 0 {
			t.Fatalf("%s's task counts %d returns, want none: its fix made no commit", b.key, returns)
		}
		implementer.take()
		b.retroAndMerge(b.x)
		b.assertBesideBranchesDeleted(t)
	})

	r.walk("C, a tester alone, starts no fix, stops with one notice, and a later plan starts it again", func() {
		artifact := c.testerAloneToItsEnd(false, false)
		if stands := c.awaitEndOrHold(); stands.Phase != phase.Held || stands.HoldReason != string(record.HoldForCI) {
			t.Fatalf("%s stands in %s held for %q while unit runs at X, want held for %q", c.key, stands.Phase, stands.HoldReason, record.HoldForCI)
		}
		c.unitFails()
		c.assertStoppedOnce(t, scratchCICheck, c.x)

		cr := c.at()
		cr.editPlan(artifact, map[string]any{"op": "retype", "block": "a", "type": "plan_task",
			"attributes": map[string]any{"steps": "implementer tester"}}, 2)
		if status, body := cr.registerPlan(artifact, 2); status != http.StatusOK {
			t.Fatalf("register_plan of version 2 of %s's plan, `implementer tester`, = %d %s, want 200", c.key, status, body)
		}
		cr.waitPhase(phase.Implementing)
		cr.awaitLaunch(cr.token(claim.RoleImplementer))
		if told := c.toldOwner("task-stopped"); len(told) != 1 {
			t.Fatalf("the task-stopped notices of %s's owner after the restart = %+v, want the stop's one", c.key, told)
		}
	})

	r.walk("D's job fails while its retro runs: no fix starts, and the failure is the merger's", func() {
		d.planAndGate(phase.Implementing, "implementer", "tester")
		d.implementsAtX()
		d.testerRecordsK1()
		d.unitPasses()
		d.testerCompletes()
		dr := d.at()
		dr.waitPhase(phase.Merging)
		implementer := d.worker(claim.RoleImplementer)
		implementer.take()
		if !d.retroOpen() {
			t.Fatalf("%s's retro beside the merge is not open before unit fails, want the failure while it runs", d.key)
		}
		d.unitFails()
		if held := dr.d.claim(implementer.token); held.State != string(supervise.StateWorking) || !d.retroOpen() {
			t.Fatalf("%s's retro beside the merge is not still running at unit's failure: implementer %s, want its turn and retro open", d.key, held.State)
		}
		if fixes := d.fixes(); len(fixes) != 0 {
			t.Fatalf("the fixes of %s after unit failed in its retro = %+v, want none", d.key, fixes)
		}
		if failures, want := d.failures(), []string{scratchCICheck + "@" + d.x + " merger 0"}; !slices.Equal(failures, want) {
			t.Fatalf("the failures of %s = %q, want %q: a failure in the retro is the merger's", d.key, failures, want)
		}
		if stands := d.standing(); stands.Phase != phase.Merging {
			t.Fatalf("%s stands in %s once unit failed while its retro runs, want merging beside its retro", d.key, stands.Phase)
		}
		d.retroThenMerge(d.x)
		dr.waitPhase(phase.Verifying)
		d.awaitRowsFinished(record.OutboxKindNotice)
		if told := d.toldOwner(record.CloseWaitNoResultNotice); len(told) != 1 || !strings.Contains(told[0].Reason, scratchCICheck) {
			t.Fatalf("the close-wait-no-result notices of %s's owner = %+v, want one naming %s", d.key, told, scratchCICheck)
		}
	})

	r.walk("E's job fails while its merge runs: no fix, no stop, and the merger's return stops E", func() {
		e.testerAloneToItsEnd(true, true)
		er := e.at()
		er.waitPhase(phase.Merging)
		e.worker(claim.RoleImplementer).take()
		e.reportRetro()
		merger := e.worker(claim.RoleMerger)
		merger.take()
		if e.retroOpen() {
			t.Fatalf("%s's retro beside the merge is open before unit fails, want the failure in the merge after the retro ended", e.key)
		}
		e.unitFails()
		if fixes := e.fixes(); len(fixes) != 0 {
			t.Fatalf("the fixes of %s after unit failed in its merge = %+v, want none", e.key, fixes)
		}
		if failures, want := e.failures(), []string{scratchCICheck + "@" + e.x + " merger 0"}; !slices.Equal(failures, want) {
			t.Fatalf("the failures of %s = %q, want %q: a failure in the merge is the merger's", e.key, failures, want)
		}
		e.awaitRowsFinished(record.OutboxKindNotice)
		if stands := e.standing(); stands.Phase != phase.Merging {
			t.Fatalf("%s stands in %s held for %q once unit failed in its merge, want its merge: Legion does not stop it at the failure", e.key,
				stands.Phase, stands.HoldReason)
		}
		if told := e.toldOwner("task-stopped"); len(told) != 0 {
			t.Fatalf("the task-stopped notices of %s's owner in its merge = %+v, want none", e.key, told)
		}

		status, body := er.d.request(http.MethodPost, "/legion/v1/phase/backward", api.PhaseBackwardRequest{GrantID: merger.grant(), To: phase.Implementing,
			Reason: "k-ci fails at the head, and the change is its cause"}, false)
		if status != http.StatusOK {
			t.Fatalf("the merger's request_backward_move of %s to implementing, as its prompt names it, = %d %s, want 200", e.key, status, body)
		}
		merger.endTurn()
		e.assertStoppedOnce(t, "merger")
		if returns := e.returns(); returns != 0 {
			t.Fatalf("%s's task counts %d returns, want none: it stopped", e.key, returns)
		}
	})

	r.walk("F's fix task reaches the implementer while the reviewer's turn is open", func() {
		f.planAndGate(phase.Implementing, "implementer", "tester", "reviewer")
		f.implementsAtX()
		f.testerRecordsK1()
		f.unitPasses()
		f.testerCompletes()
		fr := f.at()
		fr.waitPhase(phase.Reviewing)
		reviewer := f.worker(claim.RoleReviewer)
		reviewer.take()
		run := f.unitFails()
		prompt, held := f.fixStarts(t, run)
		f.assertFixTask(t, prompt, held, run)
		if state := fr.d.claim(reviewer.token).State; state != string(supervise.StateWorking) {
			t.Fatalf("%s's reviewer is %s when the fix's task reached the implementer, want its turn still open", f.key, state)
		}
		f.assertFixAdopted(t)
		if adoptions := f.fixAdoptions(); len(adoptions) != 1 {
			t.Fatalf("the fix adoptions of %s's implementer = %+v, want one", f.key, adoptions)
		}
		implementer := f.worker(claim.RoleImplementer)
		implementer.answer()
		implementer.send(shimwire.AgentStart{DeliveryID: prompt.DeliveryID})
		implementer.waitState(supervise.StateWorking)
		y := f.pushesY()
		handoff, version := fr.writeHandoff(implementer.session, "implement")
		if status, body := fr.complete(implementer, api.HandoffCompleteRequest{Summary: "the fix of unit", Commit: y, HandoffID: handoff,
			HandoffVersion: version}); status != http.StatusOK {
			t.Fatalf("the fix's completion at Y = %d %s, want 200", status, body)
		}
		implementer.endTurn()
		fr.await(f.key+"'s fix ended at Y", func() bool {
			fixes := f.fixes()
			return len(fixes) == 1 && fixes[0].state == string(record.FixEnded) && fixes[0].endHead == y
		})
	})

	r.walk("G's fix task, pending across a restart, adopts from the fix's commit", func() {
		g.planAndGate(phase.Implementing, "implementer", "tester", "reviewer")
		g.implementsAtX()
		g.testerRecordsK1()
		g.unitPasses()
		g.testerCompletes()
		gr := g.at()
		gr.waitPhase(phase.Reviewing)
		g.worker(claim.RoleReviewer).take()
		implementer := g.worker(claim.RoleImplementer)
		// The implementer is in a turn of its own, so the daemon sends it no task until the turn ends
		// (supervise's sendPending): the fix's task waits as a pending delivery.
		implementer.send(shimwire.AgentStart{})
		implementer.waitState(supervise.StateWorking)
		run := g.unitFails()
		if fixes := g.fixes(); len(fixes) != 1 || fixes[0].check != scratchCICheck || fixes[0].head != g.x {
			t.Fatalf("the fixes of %s = %+v, want fix 1 for k-ci at %s", g.key, fixes, g.x)
		}
		gr.await(g.key+"'s implementer's pending delivery of fix 1", func() bool {
			fix, _, _ := g.pendingFix()
			return fix == 1
		})
		if fix, from, branch := g.pendingFix(); fix != 1 || from != g.x || branch != g.fixBranch() {
			t.Fatalf("the pending delivery of %s's implementer names fix %d from %q on %q, want fix 1 from X %s on %s", g.key, fix, from, branch,
				g.x, g.fixBranch())
		}
		// The pane's turn ends while the daemon restarts, so no daemon reads its end: the new
		// daemon's probe finds the shim in no turn, and sends the pending task.
		implementer.endTurnUnseen()
		gr.fixesCI = new(false)
		gr.restart()
		gr.on(g.key)
		prompt := implementer.receive()
		g.assertFixTask(t, prompt, "", run)
		g.assertFixAdopted(t)
	})

	r.walk("each record names its commits, each fix's record its check, and the project's read the fixes", func() {
		// A step that starts before the pull request opens names no start commit; a step still
		// running names no end commit; a fix's run is its step's second attempt.
		for _, tc := range []struct {
			e    *fixEnd
			want [][3]string
		}{
			{e: a, want: [][3]string{{"1/1", "none", a.x}, {"2/1", a.x, a.x}, {"1/2", a.x, a.x}}},
			{e: b, want: [][3]string{{"1/1", "none", b.x}, {"2/1", b.x, b.x}, {"1/2", b.x, b.x}}},
			{e: c, want: [][3]string{{"1/1", "none", c.x}}},
			{e: d, want: [][3]string{{"1/1", "none", d.x}, {"2/1", d.x, d.x}}},
			{e: e, want: [][3]string{{"1/1", "none", e.x}}},
			{e: f, want: [][3]string{{"1/1", "none", f.x}, {"2/1", f.x, f.x}, {"3/1", f.x, "none"}, {"1/2", f.x, scratchCIHead(f.key, "y")}}},
			{e: g, want: [][3]string{{"1/1", "none", g.x}, {"2/1", g.x, g.x}, {"3/1", g.x, "none"}, {"1/2", g.x, "none"}}},
		} {
			records := tc.e.records()
			for _, want := range tc.want {
				var step, attempt int
				if _, err := fmt.Sscanf(want[0], "%d/%d", &step, &attempt); err != nil {
					t.Fatal(err)
				}
				check := ""
				if attempt > 1 {
					check = scratchCICheck
				}
				assertRecord(t, tc.e.key, records, step, attempt, want[1], want[2], check)
			}
		}
		var plans struct {
			Issues []fixEndPlan `json:"issues"`
		}
		if err := r.personRead("/api/v1/projects/"+r.cfg.Project+"/plans", &plans); err != nil {
			t.Fatalf("read the plans of %s: %v", r.cfg.Project, err)
		}
		r.fact("plans", "Dispatch's read of %s's plans: %+v", r.cfg.Project, plans)
		if at := slices.IndexFunc(plans.Issues, func(issue fixEndPlan) bool { return issue.Issue == b.key }); at < 0 || plans.Issues[at].Fixes != 1 {
			t.Fatalf("the plans of %s = %+v, want %s finished with 1 fix", r.cfg.Project, plans, b.key)
		}
		// The plans read lists finished issues alone, and D waits in verifying; its fixes are the
		// records of its steps that name a fix's check, which is what that read counts.
		if slices.ContainsFunc(plans.Issues, func(issue fixEndPlan) bool { return issue.Issue == d.key }) {
			t.Fatalf("the plans of %s = %+v, want %s not finished: it waits in verifying", r.cfg.Project, plans, d.key)
		}
		if fixes := slices.IndexFunc(d.records(), func(rec fixEndRecord) bool { return rec.FixCheck != nil }); fixes >= 0 {
			t.Fatalf("the steps of %s hold a record naming a fix's check, want none: no fix started", d.key)
		}
	})
}
