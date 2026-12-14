//go:build e2e

// The live proof's driver for the record of each step of an issue: the whole daemon writes each
// start and each end of a step onto the issue in Dispatch, and a person reads them back with the
// real `dispatch steps` command. scripts/e2e/step-records.sh builds this driver with `-tags e2e`
// and owns the nats-server and the PostgreSQL it runs against.
//
// Nothing of the record path is stood in for. Dispatch is the real server this checkout builds
// (startHandoffDispatch, as handoff-records.sh's driver starts it), on a database of its own on
// LEGION_TEST_PG_DSN's server, with NATS off; it is stopped and started again on the same database
// and port for the outage. The daemon is the whole daemon (run, the function `legion start` calls,
// through startDaemonLogging) with dispatch_url at that server, so every step record it writes goes
// through its outbox and its Dispatch client to the real route. The issue walks as the package's
// whole-daemon tests walk it (stepRecordsRig, step_records_rig_test.go): each role over the worker
// stream and the daemon's own routes, its handoff record written to Dispatch under its own
// session, a person's review and the merge as GitHub's envelopes on the broker, and the
// architect's sign-off through its own route. The reader is the real `dispatch` CLI
// (packages/envoy-client/bin/dispatch.ts under bun), run as a person of the project with the
// personal token Dispatch minted for that person.
//
// What is stood in for lies outside the records: GitHub's REST API (stepRecordsGitHub), the Apps'
// tokens (workflowTokenRecorder), Envoy's listener (noticeListener), and the panes, which the
// package's fake runtime launches and the driver plays, each answering with the model
// stepRecordsModel names in Oh My Pi's message_end frame.
package daemon

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"net/http"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/google/uuid"

	"github.com/sjawhar/envoy/steprecord"
	"github.com/sjawhar/legion/daemon/internal/claim"
	"github.com/sjawhar/legion/daemon/internal/fault"
	"github.com/sjawhar/legion/daemon/internal/fixtureenv"
	"github.com/sjawhar/legion/daemon/internal/phase"
	"github.com/sjawhar/legion/daemon/internal/record"
	"github.com/sjawhar/legion/daemon/internal/testwait"
)

// actualLaunchProfiles proves that held and refused tries do not add launch rows and every
// actual launch records rebuilt. The raw CLI answer is kept for downstream reader fixtures.
func (l *stepRecordsLive) actualLaunchProfiles() {
	planner, first := l.plannerTakes()
	// This proof deliberately causes two deaths and one refused start in one logical step.
	// Leave room for all three without changing the production default or testing its limit.
	l.cfg.LaunchFailureLimit = 4
	l.restart()
	l.wantProfileAnswers("after restart", profileAnswers{operator: "rebuilt", state: "rebuilt", architect: "rebuilt"})
	release := l.holdResumes(1)
	planner.exit(true)
	refused := l.awaitResumePast(planner.token, first)
	actual := l.awaitResumePast(planner.token, refused)
	l.wantProfileAnswers("a refused try and its held retry", profileAnswers{operator: "rebuilt", state: "rebuilt", architect: "rebuilt"})
	l.wantLaunchRows(planner.token, launchAt(first, "rebuilt"))
	release()
	l.relaunchTakes(planner)
	l.wantProfileAnswers("the actual rebuilt launch", profileAnswers{operator: "rebuilt", state: "rebuilt", architect: "rebuilt"})
	l.wantLaunchRows(planner.token, launchAt(first, "rebuilt"), launchAt(actual, "rebuilt"))
	planner.exit(true)
	unchanged := l.wantResumedOn(planner)
	l.relaunchTakes(planner)
	l.wantLaunchRows(planner.token, launchAt(first, "rebuilt"), launchAt(actual, "rebuilt"), launchAt(unchanged, "rebuilt"))
	l.finish(planner, "plan", plannedRound, phase.Implementing)
	l.waitPlanningRuns(planningRun{attempt: 1, result: "passed", profile: "rebuilt", calls: 3})
	var output string
	var printed stepsPrinted
	waitRead(l.stepRecordsRig, "the CLI profile of the rebuilt run", "dispatch steps", time.Second, func() (stepsPrinted, error) {
		var code int
		output, code = l.steps()
		if code != 0 {
			return stepsPrinted{}, fmt.Errorf("dispatch steps exits %d: %s", code, output)
		}
		var err error
		printed, err = parseSteps(l.key, output)
		return printed, err
	}, func(read stepsPrinted) error { return holdsRebuiltProfileRun(read.lines) })
	for _, wrong := range []struct {
		attempt int
		profile string
	}{{1, "legacy"}, {1, ""}} {
		control := append([]stepLine(nil), printed.lines...)
		for i := range control {
			if control[i].kind == "step" && control[i].step == 1 && control[i].attempt == wrong.attempt {
				control[i].profile = wrong.profile
			}
		}
		if err := holdsRebuiltProfileRun(control); err == nil {
			l.t.Fatalf("negative control: attempt %d relabeled %s passed", wrong.attempt, wrong.profile)
		}
	}
	l.note("actual immutable launch rows: %v", l.launchRows(planner.token))
	l.note("dispatch steps --issue %s (task head %s):\n%s", l.key, stepRecordsHead, output)
	if log := os.Getenv(liveDaemonLogEnv); log != "" {
		path := filepath.Join(filepath.Dir(log), "actual-launch-profile-steps.txt")
		if err := os.WriteFile(path, []byte(output), 0o600); err != nil {
			l.t.Fatal(err)
		}
		l.note("captured actual CLI answer: %s", path)
	}
}

// stepRecordsReaderSession is the session the person's `dispatch steps` runs under, as a person's
// own shell names one to run dispatch by hand.
const stepRecordsReaderSession = "ses_step_records_reader"

// stepRecordsLive is one run of the proof: the walk's rig, the checkout the CLI runs out of, the
// CLI's own home, and the person's personal token.
type stepRecordsLive struct {
	*stepRecordsRig
	root    string
	cliHome string
	reader  string
}

// TestStepRecordsLive drives the proof's steps against one booted daemon and one Dispatch, over
// one issue that walks planning to done with one failed review. The handoff of planning,
// implementing and testing is read from Dispatch at each completion, so Dispatch is stopped only
// once the issue is in reviewing for the second time. The second review approves, but the offline
// sign-off is refused without a phase move or an applied fact. The same Dispatch restarts for the
// acceptance status write, then stops before the sign-off fact applies. The sign-off and retro
// complete in that outage. The second review, acceptance and retro ended records must appear within
// the outbox's longest backoff and one lease after Dispatch restarts again. The merge then takes the
// issue to verifying, the read of its checks closes it, and the merge's ended record must appear
// within the same bound after the merge.
func TestStepRecordsLive(t *testing.T) {
	// Not parallel: it gives the process back the operator's own environment, as t.Setenv does (fixtureenv.Live, in newStepRecordsLive).
	t.Run("walk", func(t *testing.T) {
		l := newStepRecordsLive(t, "scripts/e2e/step-records.sh", 1, "steps-reader")
		l.note("Dispatch %s (database of its own, NATS off), project %s with default repository %s, issue %s on pull request %d; daemon at dispatch_url %s; the reader is the person's personal token",
			l.dispatch.base, l.cfg.Project, liveRepo, l.key, l.number, l.cfg.DispatchURL)
		l.step("walk-to-the-second-review-with-dispatch-up", l.walkToTheSecondReview)
		l.step("a-phase-moves-while-dispatch-is-down", l.outage)
		l.step("walk-to-done-with-one-failed-review", l.readByIssue)
		l.step("a-write-that-names-another-session-is-refused", l.writerRefused)
	})
	t.Run("actual-launch-profiles", func(t *testing.T) {
		p := newStepRecordsLive(t, "scripts/e2e/step-records.sh", 1, "profile-reader")
		p.step("a-launch-profile", p.actualLaunchProfiles)
	})
}

// newStepRecordsLive is the run a live driver of the walk makes around its steps: the broker the
// script names (or a skip naming script), the checkout its script runs from and bun on PATH
// (liveCLICheckout), the walk's rig over issues issues on a Dispatch this checkout builds, the
// person's CLI home, and a personal token named reader minted for the person, which every read of
// the CLI carries. The broker comes first, as newHandoffRecordsLive takes it, so a run that names
// none skips before it needs bun.
func newStepRecordsLive(t *testing.T, script string, issues int, reader string) *stepRecordsLive {
	t.Helper()
	fixtureenv.Live(t)
	proof := newLiveProof(t, script)
	// Registered before the boot, so it runs after the daemon's stop and before the NATS
	// connection closes. Leave no consumers or messages for the next proof on this broker.
	t.Cleanup(func() {
		ctx := context.Background()
		stream, err := proof.js.Stream(ctx, "ENVOY_NOTIFICATIONS")
		if err != nil {
			t.Errorf("take the notification stream to leave it empty: %v", err)
			return
		}
		listed := stream.ConsumerNames(ctx)
		var consumers []string
		for name := range listed.Name() {
			consumers = append(consumers, name)
		}
		if err := listed.Err(); err != nil {
			t.Errorf("list the notification stream's consumers: %v", err)
		}
		for _, name := range consumers {
			if err := stream.DeleteConsumer(ctx, name); err != nil {
				t.Errorf("delete the notification stream's consumer %s: %v", name, err)
			}
		}
		if err := stream.Purge(ctx); err != nil {
			t.Errorf("purge the notification stream: %v", err)
		}
	})
	root := liveCLICheckout(t)
	l := &stepRecordsLive{stepRecordsRig: newStepRecordsRigWith(t, proof, startHandoffDispatch(t, root).scratchDispatch, issues), root: root, cliHome: t.TempDir()}
	l.mintReader(reader)
	return l
}

// mintReader has Dispatch mint a personal token, named name, for the person who set the run's
// project up (POST /api/v1/me/agent-tokens), which every read of the CLI then carries.
func (l *stepRecordsLive) mintReader(name string) {
	l.t.Helper()
	var minted struct {
		Token string `json:"token"`
	}
	l.person(http.MethodPost, "/api/v1/me/agent-tokens", map[string]string{"name": name}, http.StatusCreated, &minted)
	if minted.Token == "" {
		l.t.Fatal("Dispatch minted the person a personal token with no plaintext")
	}
	l.reader = minted.Token
}

// walkToTheSecondReview walks the issue with Dispatch up through the rounds whose completions read
// their handoff record from Dispatch: planning, implementing and testing, the first review
// requesting changes, then implementing and testing again, to the second review.
func (l *stepRecordsLive) walkToTheSecondReview() {
	l.plan()
	l.implement()
	l.test()
	l.note("planning, implementing and testing completed, each naming its handoff record on Dispatch; %s in reviewing", l.key)
	l.review("CHANGES_REQUESTED", phase.Implementing)
	l.note("%s requested changes on the pull request's head: %s back in implementing", stepRecordsPerson, l.key)
	l.implement()
	l.test()
	l.note("implementing and testing completed again: %s in reviewing for the second time", l.key)
}

// outage stops the whole Dispatch server for the second review and a refused sign-off. It restarts
// that server for the acceptance status write, then stops it after the write lands and before the
// sign-off fact applies. The successful sign-off and retro complete with Dispatch down, leaving
// their records queued. While it is stopped, dispatch steps must fail naming the unreachable server
// and the outbox must hold unfinished step records. The second review, acceptance and retro ended
// records must appear within the outbox's longest backoff and one lease after Dispatch restarts on
// the same database and port. The merger's start reads the design approval from Dispatch. Run the
// merge after verifying the outage records. The merge closes nothing by itself: the issue waits in
// verifying for the read of its checks, which closes it, since the project runs no production check
// and the issue has no check to wait for. Then verify that the ended merge record appears within
// the same bound after the merge.
func (l *stepRecordsLive) outage() {
	t := l.t
	l.dispatch.stop()
	l.note("Dispatch stopped (SIGINT) with %s in reviewing", l.key)
	l.review("APPROVED", phase.Accepting)
	architect := l.worker(claim.RoleArchitect)
	architect.ownTurn()
	status, body := l.d.request(http.MethodPost, "/legion/v1/signoff", map[string]any{"grantId": architect.grant(), "issue": l.key}, false)
	if status != http.StatusBadGateway || !strings.Contains(string(body), `"DISPATCH_FAILED"`) {
		t.Fatalf("the architect's sign-off of %s while Dispatch is stopped = %d %s, want 502 DISPATCH_FAILED", l.key, status, body)
	}
	if got := recordOf(t, l.st.Pool(), record.NewStore(), l.key).Phase; got != phase.Accepting {
		t.Fatalf("%s after the refused sign-off stands at %s, want accepting: nothing is recorded", l.key, got)
	}
	// This rig owns one issue, and no sign-off has succeeded. requestFactID names every sign-off
	// fact api:signoff:<id>; its processed_events row commits only with its application.
	if facts := l.storeRows("select event_id from processed_events where source = 'api' and event_id like 'api:signoff:%'"); len(facts) != 0 {
		t.Fatalf("the refused sign-off left applied sign-off facts %v, want none", facts)
	}
	l.note("control: the offline sign-off was refused 502 DISPATCH_FAILED; %s is still accepting with no applied sign-off fact", l.key)

	l.dispatch.start()
	l.note("the same Dispatch started for the acceptance status write")
	key := l.key
	stopped := &seamAct{}
	// The route cannot apply its fact until this act returns.
	stopped.arm(key, func() seamAnswer {
		if !l.dispatch.stop() {
			return seamAnswer{err: errors.New("Dispatch did not stop cleanly after the acceptance status write and before the sign-off fact")}
		}
		return seamAnswer{}
	})
	l.onSignOffStatusWrite(func(_ context.Context, issue string) { stopped.run(issue) })
	defer l.onSignOffStatusWrite(nil)
	// Reuse the architect's answer from the refused request: this acceptance still has one model
	// call, as every later read of its record requires. Each request redeems a fresh grant.
	status, body = l.d.request(http.MethodPost, "/legion/v1/signoff", map[string]any{"grantId": architect.grant(), "issue": key}, false)
	if status != http.StatusOK {
		t.Fatalf("the architect's sign-off of %s = %d %s, want 200", key, status, body)
	}
	ran, answer := stopped.result()
	if !ran {
		t.Fatal("the successful sign-off never stopped Dispatch after its acceptance status write")
	}
	if answer.err != nil {
		t.Fatal(answer.err)
	}
	l.waitPhase(l.lastStepInto())
	l.retro()
	l.note("Dispatch stopped after the acceptance status write and before its fact; the sign-off applied and the retro completed in that outage")

	out, code := l.steps()
	if code == 0 || !strings.Contains(out, "is unreachable") {
		t.Fatalf("control: with Dispatch stopped `dispatch steps --issue %s` exited %d and printed %q, want a non-zero exit naming the unreachable server; the walk rode through no outage", l.key, code, out)
	}
	l.note("control: `dispatch steps --issue %s` with Dispatch stopped exits %d: %s", l.key, code, firstLine(strings.TrimSpace(out)))
	unfinished := l.unfinishedRows(record.OutboxKindStepRecord)
	if unfinished == 0 {
		t.Fatalf("control: the outbox holds no unfinished step record of %s while Dispatch is stopped: either Dispatch took each record (no outage) or the daemon wrote none", l.key)
	}
	l.note("control: the daemon's outbox holds %d unfinished step records of %s", unfinished, l.key)

	l.dispatch.start()
	restarted := time.Now()
	l.note("Dispatch started again on the same database and port")
	l.waitEndedSteps(restarted, "Dispatch restarted", []stepWant{stepRecordsTen[6], stepRecordsTen[7], stepRecordsTen[9]})

	l.merge()
	merged := time.Now()
	l.waitPhase(phase.Done)
	l.note("the pull request merged with Dispatch up, and the read of %s's checks closed it: done", l.key)
	l.waitEndedSteps(merged, "the merge", []stepWant{stepRecordsTen[8]})
}

// signOffRefused is the architect's sign-off of the issue while Dispatch is stopped, refused with
// 502 DISPATCH_FAILED while the daemon's own record still holds the issue in accepting
// (refusedSignOff): nothing is recorded. The architect's model does not answer in this attempt,
// since the acceptance's run counts the architect's calls and the walk's read wants one call in
// each run (printedModels): the one of the sign-off Dispatch takes once it is back (accept).
func (l *stepRecordsLive) signOffRefused() {
	l.t.Helper()
	status, body := l.refusedSignOff(l.key)
	l.note("the architect's sign-off of %s with Dispatch stopped: %d %s", l.key, status, strings.TrimSpace(string(body)))
	l.note("the daemon's record still holds %s in accepting: the refused sign-off recorded nothing", l.key)
}

// waitEndedSteps checks the ended records that dispatch steps prints within the outbox's longest
// backoff and one lease of the event that lets Dispatch take them.
func (l *stepRecordsLive) waitEndedSteps(since time.Time, event string, want []stepWant) {
	l.t.Helper()
	// A row Dispatch refused while it was stopped waits out its backoff, at most
	// fault.BackoffMost, before it runs again, and the sweep finds a lease that lapsed within one
	// more lease.
	within := fault.BackoffMost + outboxLease
	deadline := since.Add(within)
	var last error
	var lines []stepLine
	if !testwait.Holds(time.Until(deadline), 2*time.Second, func() bool {
		output, code := l.steps()
		if code != 0 {
			last = fmt.Errorf("exit %d: %s", code, output)
			return false
		}
		var parsed stepsPrinted
		if parsed, last = parseSteps(l.key, output); last != nil {
			return false
		}
		lines = parsed.lines
		last = holdsLines(parsed.lines, want, false)
		return last == nil
	}) {
		l.t.Fatalf("`dispatch steps` did not print the expected ended records within %s after %s: %v", within, event, last)
	}
	elapsed := time.Since(since)
	if elapsed > within {
		l.t.Fatalf("`dispatch steps` printed the expected ended records %s after %s, want within %s", elapsed, event, within)
	}
	l.note("`dispatch steps` printed %d ended records %s after %s:", len(want), elapsed.Round(time.Second), event)
	for _, w := range want {
		l.note("  %s", findLine(lines, w).text)
	}
}

// readByIssue is the read of an issue's steps: `dispatch steps` run as a person of the project
// prints the header `<KEY>: 10 steps in 1 tasks` and one line for each of the walk's ten runs,
// each ended with its result, each with an agent, and each of kind step with the model that
// answered it. The control deletes the failed review's record from Dispatch's own store, its node
// and every tuple that names it, and the same parse of the same command must then report that
// record missing.
func (l *stepRecordsLive) readByIssue() {
	t := l.t
	out, err := l.stepsHoldTen("as the person")
	if err != nil {
		t.Fatalf("`dispatch steps --issue %s` printed\n%s\nand the read does not hold the walk: %v", l.key, out, err)
	}
	l.note("`dispatch steps --issue %s` as the person, exit 0:", l.key)
	for _, line := range strings.Split(strings.TrimSpace(out), "\n") {
		l.note("  %s", line)
	}

	read, err := l.readSteps()
	if err != nil {
		t.Fatalf("read the steps of %s: %v", l.key, err)
	}
	failed := read.find("step", 4, 1).ID
	if failed == "" {
		t.Fatalf("GET /api/v1/issues/%s/steps holds no record of step 4 attempt 1", l.key)
	}
	l.deleteNode(failed)
	l.note("control: deleted the failed review's record %s from Dispatch's database (its workflow_nodes row and its workflow_tuples rows)", failed)
	out, err = l.stepsHoldTen("in the control, after the delete,")
	if err == nil {
		t.Fatalf("control: the parse of `dispatch steps --issue %s` passed with the failed review's record deleted:\n%s", l.key, out)
	}
	if missing := lineName(stepRecordsTen[5]); !strings.Contains(err.Error(), missing) {
		t.Fatalf("control: the parse with the failed review's record deleted reports %q, want it to name %q", err, missing)
	}
	l.note("control: the same parse now fails: %v", err)
}

// writerRefused is the writer check of the step route. A write that names a session other than
// the daemon's, sent with the agent's bearer, is refused 403 STEP_WRITER and leaves no record;
// the control sends the same body with the daemon's own credential (the token its
// dispatch_token_file holds) as legion-daemon:<PROJECT>, and it is taken. What it holds, and no
// more: a write that names another session is refused. A credential that proves no session can
// still name the daemon's session, as it can for the daemon's status writes today.
func (l *stepRecordsLive) writerRefused() {
	t := l.t
	id := uuid.NewString()
	startedAt := time.Now().UTC().Format(time.RFC3339)
	write := func(actor string) map[string]any {
		return map[string]any{
			"actor": map[string]string{"kind": "session", "id": actor}, "task": "default", "step": 1, "kind": "step",
			"role": "planner", "type": "planning", "agent": string(l.token(claim.RolePlanner)), "generation": 1,
			"started_at": startedAt,
		}
	}
	status, answer := l.putStep(l.dispatch.token, id, write("ses_step_agent"))
	if status != http.StatusForbidden || !strings.Contains(string(answer), steprecord.CodeWriter) {
		t.Fatalf("PUT /api/v1/issues/%s/steps/%s as ses_step_agent = %d %s, want 403 %s", l.key, id, status, answer, steprecord.CodeWriter)
	}
	if read, err := l.readSteps(); err != nil || l.holdsID(read, id) {
		t.Fatalf("after the refused write the steps of %s read %v (%v), want no record %s", l.key, read, err, id)
	}
	l.note("PUT /api/v1/issues/%s/steps/%s with the agent's bearer as ses_step_agent: %d %s; the read holds no record %s", l.key, id, status, strings.TrimSpace(string(answer)), id)

	daemonToken, err := os.ReadFile(l.cfg.DispatchTokenFile)
	if err != nil {
		t.Fatalf("read the daemon's Dispatch token file: %v", err)
	}
	daemon := "legion-daemon:" + l.cfg.Project
	status, answer = l.putStep(strings.TrimSpace(string(daemonToken)), id, write(daemon))
	if status != http.StatusOK {
		t.Fatalf("control: the same PUT with the daemon's own credential as %s = %d %s, want 200", daemon, status, answer)
	}
	if read, err := l.readSteps(); err != nil || !l.holdsID(read, id) {
		t.Fatalf("control: after the daemon's write the steps of %s read %v (%v), want record %s", l.key, read, err, id)
	}
	l.note("control: the same body with the daemon's own credential as %s: %d; the read holds record %s", daemon, status, id)
}

// steps runs `dispatch steps --issue <KEY>` as the person, with the personal token Dispatch minted
// for that person, and returns what it printed on stdout, then on stderr, and its exit code.
func (l *stepRecordsLive) steps() (string, int) {
	l.t.Helper()
	return l.cli("steps", "--issue", l.key)
}

// cli runs the dispatch CLI with args in the person's shell and returns what it printed on stdout,
// then on stderr, and its exit code.
func (l *stepRecordsLive) cli(args ...string) (string, int) {
	l.t.Helper()
	out, code := l.personsShell().bun(nil, dispatchCLI(l.root), args...)
	return string(out.stdout) + string(out.stderr), code
}

// personsShell is the shell of a person running dispatch by hand: the reader's own session, the
// run's Dispatch and the personal token Dispatch minted for that person, under the run's CLI home.
func (l *stepRecordsLive) personsShell() cliShell {
	return cliShell{t: l.t, dir: l.cliHome, session: stepRecordsReaderSession, base: l.dispatch.base, token: l.reader}
}

// stepsHoldTen runs `dispatch steps --issue <KEY>` as the person, failing the test when the
// command fails (when says at which point of the proof it ran), and answers what it printed and
// whether that is the walk's ten runs (holdsTen).
func (l *stepRecordsLive) stepsHoldTen(when string) (string, error) {
	l.t.Helper()
	out, code := l.steps()
	if code != 0 {
		l.t.Fatalf("`dispatch steps --issue %s` %s exited %d: %s", l.key, when, code, out)
	}
	printed, err := parseSteps(l.key, out)
	if err != nil {
		return out, err
	}
	return out, holdsTen(printed)
}

// putStep sends body to PUT /api/v1/issues/<KEY>/steps/<id> with bearer and returns Dispatch's
// answer as it is.
func (l *stepRecordsLive) putStep(bearer, id string, body any) (int, []byte) {
	l.t.Helper()
	encoded, err := json.Marshal(body)
	if err != nil {
		l.t.Fatal(err)
	}
	request, err := http.NewRequest(http.MethodPut, l.dispatch.base+"/api/v1/issues/"+l.key+"/steps/"+id, bytes.NewReader(encoded))
	if err != nil {
		l.t.Fatal(err)
	}
	request.Header.Set("Content-Type", "application/json")
	request.Header.Set("Authorization", "Bearer "+bearer)
	return l.send(request)
}

// holdsID is whether read holds record id.
func (l *stepRecordsLive) holdsID(read stepRecordsRead, id string) bool {
	for _, record := range read.records() {
		if record.ID == id {
			return true
		}
	}
	return false
}
