//go:build e2e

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
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/google/uuid"

	"github.com/sjawhar/envoy/steprecord"
	"github.com/sjawhar/legion/daemon/internal/api"
	"github.com/sjawhar/legion/daemon/internal/claim"
	"github.com/sjawhar/legion/daemon/internal/fault"
	"github.com/sjawhar/legion/daemon/internal/fixtureenv"
	"github.com/sjawhar/legion/daemon/internal/phase"
	"github.com/sjawhar/legion/daemon/internal/record"
	"github.com/sjawhar/legion/daemon/internal/testwait"
)

func (l *stepRecordsLive) actualLaunchProfiles() {
	planner, first := l.plannerTakes()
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

const stepRecordsReaderSession = "ses_step_records_reader"

type stepRecordsLive struct {
	*stepRecordsRig
	root    string
	cliHome string
	reader  string
}

//nolint:paralleltest // it gives the process back the operator's own environment, as t.Setenv does (fixtureenv.Live, in newStepRecordsLive).
func TestStepRecordsLive(t *testing.T) {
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

func newStepRecordsLive(t *testing.T, script string, issues int, reader string) *stepRecordsLive {
	t.Helper()
	fixtureenv.Live(t)
	proof := newLiveProof(t, script)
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

func (l *stepRecordsLive) reviewAcrossOutage() {
	t := l.t
	t.Helper()
	reviewer := l.worker(claim.RoleReviewer)
	reviewer.take()
	var stepID string
	l.waitSteps("the start of the second review", func(read stepRecordsRead) error {
		step := read.find("step", 4, 2)
		if step.ID == "" || step.StartedAt == nil || step.EndedAt != nil {
			return fmt.Errorf("review step 4 attempt 2 reads %+v, want its open start", step)
		}
		stepID = step.ID
		return nil
	})
	l.stopDispatchForReview()
	l.approve(reviewer, l.number)
	l.changeReviewDraft(true)
	req := api.HandoffCompleteRequest{Summary: "Approved.", Commit: stepRecordsHead, Report: l.report(reviewer.session, "review")}
	if status, body := l.complete(reviewer, req); status != http.StatusBadGateway || !strings.Contains(body, `"DISPATCH_WRITE_FAILED"`) {
		t.Fatalf("the reviewer's handoff while Dispatch is stopped = %d %s, want 502 DISPATCH_WRITE_FAILED", status, body)
	}
	l.waitPhase(phase.Reviewing)
	if row := l.phaseOf(claim.RoleReviewer); row.HandoffRecord != "" || row.Completed() {
		t.Fatalf("after the refused handoff the reviewer has handoff ID %q and completion %t, want neither", row.HandoffRecord, row.Completed())
	}

	l.dispatch.start()
	if reports := l.reviewHandoffs(); len(reports) != 0 {
		t.Fatalf("Dispatch lists %d review handoffs after the refused write, want none", len(reports))
	}
	l.note("the offline handoff was refused 502 DISPATCH_WRITE_FAILED, the issue stayed reviewing, and Dispatch held no review handoff on restart")
	l.finish(reviewer, "", req, phase.Reviewing)
	saved := l.phaseOf(claim.RoleReviewer)
	reports := l.reviewHandoffs()
	if len(reports) != 1 {
		t.Fatalf("Dispatch lists %d review handoffs after the retry, want one", len(reports))
	}
	listed := reports[0]
	if saved.HandoffRecord == "" || listed.ID != saved.HandoffRecord ||
		listed.Version != saved.HandoffVersion || listed.Version != 1 || listed.StepSession != reviewer.session ||
		saved.HandoffCommit != stepRecordsHead || !saved.Completed() {
		t.Fatalf("Dispatch lists handoff %s version %d for %s, want the reviewer's saved ID %s version 1 for %s, completed at head %s",
			listed.ID, listed.Version, listed.StepSession, saved.HandoffRecord, reviewer.session, stepRecordsHead)
	}
	l.note("Dispatch's issue handoff list contains exactly one review handoff, ID %s version %d for %s", listed.ID, listed.Version, listed.StepSession)
	var detail handoffRecord
	if err := l.personRead("/api/v1/handoffs/"+saved.HandoffRecord, &detail); err != nil {
		t.Fatalf("read Dispatch review handoff %s by ID: %v", saved.HandoffRecord, err)
	}
	if detail.ID != listed.ID || detail.Version != listed.Version || detail.StepSession != listed.StepSession ||
		detail.IssueKey != l.key || detail.Phase != "review" || detail.Body != req.Report {
		t.Fatalf("Dispatch handoff detail gives ID %s version %d for %s on %s in %s, report bytes match: %t. Want ID %s version %d for %s on %s in review with the submitted report",
			detail.ID, detail.Version, detail.StepSession, detail.IssueKey, detail.Phase, detail.Body == req.Report,
			listed.ID, listed.Version, listed.StepSession, l.key)
	}
	l.note("Dispatch's handoff read by ID %s matched the listed version and session and returned the submitted report byte for byte", detail.ID)
	var mark string
	if err := l.st.Pool().QueryRow(t.Context(), `select run from step_starts where issue = $1 and record->>'id' = $2`,
		l.key, stepID).Scan(&mark); err != nil || mark != string(record.RunOpen) {
		t.Fatalf("after the retry while draft, review step %s is %q (%v), want open", stepID, mark, err)
	}
	l.note("the retry saved review handoff %s version %d on the still-open draft review", saved.HandoffRecord, saved.HandoffVersion)

	l.stopDispatchForReview()
	l.changeReviewDraft(false)
	l.waitPhase(phase.Accepting)
	var queued int
	if err := l.st.Pool().QueryRow(t.Context(), `select count(*) from outbox
		where issue = $1 and kind = $2 and payload->>'id' = $3 and payload->>'report' = $4
		and payload->>'result' = 'passed' and payload->>'endCommit' = $5 and payload->>'ended_at' is not null`,
		l.key, string(record.OutboxKindStepRecord), stepID, saved.HandoffRecord, stepRecordsHead).Scan(&queued); err != nil || queued != 1 {
		t.Fatalf("after ready_for_review with Dispatch stopped, found %d queued passed ends for review step %s and handoff %s (%v), want one",
			queued, stepID, saved.HandoffRecord, err)
	}
	l.note("ready_for_review at %s moved %s to accepting with Dispatch stopped and queued the passed end of %s with handoff %s",
		stepRecordsHead, l.key, stepID, saved.HandoffRecord)
}

func (l *stepRecordsLive) stopDispatchForReview() {
	l.t.Helper()
	if !l.dispatch.stop() {
		l.t.Fatal("Dispatch did not stop cleanly while the issue was reviewing")
	}
	l.note("Dispatch stopped (SIGINT) with %s in reviewing", l.key)
}

func (l *stepRecordsLive) reviewHandoffs() []handoffRecord {
	l.t.Helper()
	var reports []handoffRecord
	if err := l.personRead("/api/v1/issues/"+l.key+"/handoffs", &reports); err != nil {
		l.t.Fatalf("read Dispatch's handoffs for %s: %v", l.key, err)
	}
	return slices.DeleteFunc(reports, func(report handoffRecord) bool { return report.Phase != "review" })
}

func (l *stepRecordsLive) changeReviewDraft(draft bool) {
	l.t.Helper()
	action := "ready_for_review"
	if draft {
		action = "converted_to_draft"
	}
	l.publishPullRequest(livePullRequestEvent{
		action: action, number: l.number, issue: l.key, head: stepRecordsHead, base: "main", updated: time.Now().UTC(),
	}, fmt.Sprintf("pr-%d-%s", l.number, action))
	testwait.WithinPolling(l.t, stepRecordsWait, 100*time.Millisecond, action+" on the review's recorded head", func() bool {
		var head string
		var recorded bool
		if err := l.st.Pool().QueryRow(l.t.Context(), `select head_sha, draft from pull_requests where issue = $1 and repo = $2 and number = $3`,
			l.key, liveRepo, l.number).Scan(&head, &recorded); err != nil {
			l.t.Fatalf("read the draft flag for %s#%d: %v", liveRepo, l.number, err)
		}
		return head == stepRecordsHead && recorded == draft
	})
}

func (l *stepRecordsLive) outage() {
	t := l.t
	l.reviewAcrossOutage()
	architect := l.worker(claim.RoleArchitect)
	architect.ownTurn()
	status, body := l.d.request(http.MethodPost, "/legion/v1/signoff", map[string]any{"grantId": architect.grant(), "issue": l.key}, false)
	if status != http.StatusBadGateway || !strings.Contains(string(body), `"DISPATCH_FAILED"`) {
		t.Fatalf("the architect's sign-off of %s while Dispatch is stopped = %d %s, want 502 DISPATCH_FAILED", l.key, status, body)
	}
	if got := recordOf(t, l.st.Pool(), record.NewStore(), l.key).Phase; got != phase.Accepting {
		t.Fatalf("%s after the refused sign-off stands at %s, want accepting: nothing is recorded", l.key, got)
	}
	if facts := l.storeRows("select event_id from processed_events where source = 'api' and event_id like 'api:signoff:%'"); len(facts) != 0 {
		t.Fatalf("the refused sign-off left applied sign-off facts %v, want none", facts)
	}
	l.note("control: the offline sign-off was refused 502 DISPATCH_FAILED; %s is still accepting with no applied sign-off fact", l.key)

	l.dispatch.start()
	l.note("the same Dispatch started for the acceptance status write")
	key := l.key
	stopped := &seamAct{}
	stopped.arm(key, func() seamAnswer {
		if !l.dispatch.stop() {
			return seamAnswer{err: errors.New("Dispatch did not stop cleanly after the acceptance status write and before the sign-off fact")}
		}
		return seamAnswer{}
	})
	l.onSignOffStatusWrite(func(_ context.Context, issue string) { stopped.run(issue) })
	defer l.onSignOffStatusWrite(nil)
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

func (l *stepRecordsLive) waitEndedSteps(since time.Time, event string, want []stepWant) {
	l.t.Helper()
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

func (l *stepRecordsLive) steps() (string, int) {
	l.t.Helper()
	return l.cli("steps", "--issue", l.key)
}

func (l *stepRecordsLive) cli(args ...string) (string, int) {
	l.t.Helper()
	out, code := l.personsShell().bun(nil, dispatchCLI(l.root), args...)
	return string(out.stdout) + string(out.stderr), code
}

func (l *stepRecordsLive) personsShell() cliShell {
	return cliShell{t: l.t, dir: l.cliHome, session: stepRecordsReaderSession, base: l.dispatch.base, token: l.reader}
}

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

func (l *stepRecordsLive) holdsID(read stepRecordsRead, id string) bool {
	for _, record := range read.records() {
		if record.ID == id {
			return true
		}
	}
	return false
}
