//go:build e2e

package daemon

import (
	"bytes"
	"encoding/json"
	"fmt"
	"net/http"
	"os"
	"path/filepath"
	"slices"
	"strconv"
	"strings"
	"time"

	"github.com/sjawhar/legion/daemon/internal/api"
	"github.com/sjawhar/legion/daemon/internal/claim"
	"github.com/sjawhar/legion/daemon/internal/dispatch"
	"github.com/sjawhar/legion/daemon/internal/runtime"
	"github.com/sjawhar/legion/daemon/internal/shimwire"
	"github.com/sjawhar/legion/daemon/internal/supervise"
)

// What a case of the testing move has a tester do: open the issue's pull request at Dispatch,
// record its results, write its test record and complete testing.

// statesResult is one result a case records: the check and the verdict.
type statesResult struct {
	check, verdict string
}

// testerRun is one tester's run on issue: its pane ready, the issue's pull request opened at
// Dispatch, each of results recorded as the tester's session, its test record written, and its
// `legion` tool's completion of testing with summary and no verdict, which the tool must take. It
// answers the moment complete answers, which a bound after the completion is measured from.
func (r *statesProof) testerRun(issue *statesIssue, results []statesResult, summary string) time.Time {
	r.readyTester(issue)
	r.opened(issue)
	r.record(issue, issue.session, "tester", results...)
	r.writeTestRecord(issue)
	return r.complete(issue, summary)
}

// readyTester waits for issue's tester's pane, which the boot relaunched, to register, take the
// testing task its claim held, and end that turn, which the testers' stand-in answers with a line
// starting WAITING; it holds the session the pane registered, which every write of the tester's is
// made as. The turn is found by the task seed left pending (seededTask), the test's own input and
// no text of the daemon's. The case's own task then starts a turn of a worker that holds no task of
// its phase but is serving its run, as a tester that said it waits is.
func (r *statesProof) readyTester(issue *statesIssue) {
	r.t.Helper()
	if issue.session != "" {
		return
	}
	token := r.token(issue.key, claim.RoleTester)
	task := issue.seededTask
	r.until("tester", "the tester's pane to take its testing task "+strconv.Quote(task), paneReady, func() bool {
		if state := r.claim(token).State; state == string(supervise.StateFailed) {
			r.fail("tester", "%s failed before its pane took its task; its workers' output is under %s", token, r.rt.paneLogs)
		}
		return r.panes.tester.requestsHolding(task) > 0
	})
	r.until("tester", "the tester's pane to end its first turn", time.Minute, func() bool {
		return r.claim(token).State == string(supervise.StateIdle)
	})
	held := r.claim(token)
	if issue.session = held.Session; issue.session == "" {
		r.fail("tester", "UNKNOWN: %s is idle and the daemon names no session of it, so nothing can be written as the tester", token)
	}
	r.note("%s took its testing task %q and ended the turn: session %s, plugin contract %d, process %s",
		token, task, issue.session, held.PluginContract, held.Locator.Label())
}

// until polls want until it holds, and fails the row at assertion, naming what it waited for, once
// within has passed.
func (r *statesProof) until(assertion, what string, within time.Duration, want func() bool) {
	r.t.Helper()
	for deadline := time.Now().Add(within); !want(); time.Sleep(50 * time.Millisecond) {
		if time.Now().After(deadline) {
			r.fail(assertion, "waited %s for %s", within, what)
		}
	}
}

// opened opens issue's pull request at its head H1 through the listener's webhook route, once: the
// opened delivery, which Dispatch's delivery intake records, attributing the pull request to the
// issue by its title, after which Dispatch publishes the head's set and each check's state there.
func (r *statesProof) opened(issue *statesIssue) {
	r.t.Helper()
	if issue.opened {
		return
	}
	issue.opened = true
	pull := r.open(issue, issue.h1(), time.Now())
	r.note("posted the opened delivery of %s's pull request #%d at H1 %s to the listener", issue.key, pull.number, issue.h1())
}

// heldBefore waits for the daemon to hold Dispatch's first state of each check at issue's head, no
// for no_result, which the pull request's opening made Dispatch publish: the states from before any
// result. A read that finds them missing fails the row at states-before.
func (r *statesProof) heldBefore(issue *statesIssue) {
	r.t.Helper()
	deadline := time.Now().Add(statesWait)
	for _, check := range []string{"k1", "k2"} {
		var line *loggedRecord
		for line == nil && time.Now().Before(deadline) {
			line = r.lastLog(func(l loggedRecord) bool {
				return l.Message == statesHeldLine && l.Attrs["issue"] == issue.key && l.Attrs["check"] == check && l.Attrs["head"] == issue.h1()
			})
			if line == nil {
				time.Sleep(100 * time.Millisecond)
			}
		}
		if line == nil {
			r.fail("states-before", "UNKNOWN: the daemon held no state of %s at %s of %s within %s of its pull request's opening", check, issue.h1(), issue.key, statesWait)
		}
		r.note("daemon: %s issue=%v check=%v head=%v state=%v reason=%v", line.Message, line.Attrs["issue"], line.Attrs["check"], line.Attrs["head"],
			line.Attrs["state"], line.Attrs["reason"])
	}
}

// record records each of results on issue at its head with the real `dispatch result`, as session
// in role, which the CLI requires (Dispatch records the role the recording session holds), reads
// the one row each adds back from Dispatch's database, and keeps it in issue.recorded.
func (r *statesProof) record(issue *statesIssue, session, role string, results ...statesResult) {
	r.t.Helper()
	for _, result := range results {
		args := []string{"result", "--issue", issue.key, "--check", result.check, "--role", role, "--verdict", result.verdict,
			"--commit", issue.h1(), "--surface", "cli", "--observed", "The " + role + "'s run of " + result.check + " at the head: " + result.verdict + "."}
		if result.verdict == "fail" {
			args = append(args, "--failed", "1")
		} else {
			// Dispatch takes a pass of a before_merge check only with the negative control that
			// would have caught its failure.
			args = append(args, "--negative-control", "A server whose route for "+result.check+" answers nothing: the read fails.")
		}
		const mine = "issue_key = $1 and check_block_id = $2 and commit_sha = $3 and session = $4 and verdict = $5"
		before := r.storedResults("check_results", mine, issue.key, result.check, issue.h1(), session, result.verdict)
		out, code := r.cli(session, args...)
		if code != 0 {
			r.fail("result", "dispatch result %s %s of %s as %s exited %d: %s", result.verdict, result.check, issue.key, role, code, strings.TrimSpace(out))
		}
		var added []statesStored
		for _, stored := range r.storedResults("check_results", mine, issue.key, result.check, issue.h1(), session, result.verdict) {
			if !slices.ContainsFunc(before, func(s statesStored) bool { return s.id == stored.id }) {
				added = append(added, stored)
			}
		}
		if len(added) != 1 || added[0].role != role {
			r.fail("result", "dispatch result %s %s of %s as %s added %v to Dispatch's check_results, want one result recorded as %s", result.verdict, result.check, issue.key, session, added, role)
		}
		issue.recorded = append(issue.recorded, statesRecordedAs(role, result.check, result.verdict, issue.h1()))
		r.note("dispatch result as %s session %s: %s; Dispatch stores %s", role, session, firstLine(strings.TrimSpace(out)), added[0])
	}
}

// statesHolder is one pair of Dispatch's role holders of an issue: a Legion role and the session
// that holds it there.
type statesHolder struct {
	Role    string `json:"role"`
	Session string `json:"session"`
}

// roleHolders is the set of role holders Dispatch holds for issue (GET
// /api/v1/issues/{key}/role-holders).
func (r *statesProof) roleHolders(issue *statesIssue) []statesHolder {
	r.t.Helper()
	var held struct {
		Holders []statesHolder `json:"holders"`
	}
	r.dispatch.agentGet("/api/v1/issues/"+issue.key+"/role-holders", &held)
	return held.Holders
}

// holdRole gives session role on issue in Dispatch, as the Legion daemon of the issue's project
// publishes its holders (holdRole): PUT /api/v1/issues/{key}/role-holders as its session
// (dispatch.DaemonSession). Dispatch stores, as a result's role, the role its recording session
// holds on the issue, never the role the call names, so a session that holds no claim of the
// daemon's records with no role until it holds one. The publication replaces
// the issue's whole set, so it keeps every pair Dispatch holds that is not of role or of session.
// It first waits for the tester's pair, which the daemon publishes from the tester's claim, so a
// publication of the daemon's still on its way cannot replace this one before the record; and it
// reads the set back, so a record made after it is one Dispatch stores under role.
func (r *statesProof) holdRole(issue *statesIssue, role, session string) {
	r.t.Helper()
	tester := statesHolder{Role: "tester", Session: issue.session}
	r.until("result", "Dispatch to hold "+issue.session+" as "+issue.key+"'s tester, as the daemon publishes it", time.Minute, func() bool {
		return slices.Contains(r.roleHolders(issue), tester)
	})
	holders := []statesHolder{{Role: role, Session: session}}
	for _, held := range r.roleHolders(issue) {
		if held.Role != role && held.Session != session {
			holders = append(holders, held)
		}
	}
	daemon := dispatch.DaemonSession(issue.key)
	path := "/api/v1/issues/" + issue.key + "/role-holders"
	status, answer := r.dispatchSend(http.MethodPut, path, map[string]any{
		"holders": holders, "actor": map[string]string{"kind": "session", "id": daemon},
	})
	if status != http.StatusOK {
		r.fail("result", "PUT %s as %s = %d %s, want 200", path, daemon, status, strings.TrimSpace(string(answer)))
	}
	if !slices.Contains(r.roleHolders(issue), statesHolder{Role: role, Session: session}) {
		r.fail("result", "UNKNOWN: Dispatch's role holders of %s name no %s held by %s after the PUT answered 200", issue.key, role, session)
	}
	r.note("PUT %s as %s: %s holds %s", path, daemon, session, role)
}

// dispatchSend sends body to path with method and the agent's bearer token, and answers Dispatch's
// answer as it is.
func (r *statesProof) dispatchSend(method, path string, body any) (int, []byte) {
	r.t.Helper()
	encoded, err := json.Marshal(body)
	if err != nil {
		r.t.Fatal(err)
	}
	request, err := http.NewRequest(method, r.dispatch.base+path, bytes.NewReader(encoded))
	if err != nil {
		r.t.Fatal(err)
	}
	request.Header.Set("Content-Type", "application/json")
	request.Header.Set("Authorization", "Bearer "+r.dispatch.token)
	return r.dispatch.do(request)
}

// statesRecordedAs is one result as resultsHeld compares what a case recorded with what Dispatch
// holds: its role, check, verdict and commit.
func statesRecordedAs(role, check, verdict, commit string) string {
	return fmt.Sprintf("%s %s %s at %s", role, check, verdict, commit)
}

// writeTestRecord writes issue's test record with the real `dispatch handoff-write` as the tester's
// session, its body naming the head the tester tested under `head`, keeps its id in
// issue.testRecord, and answers the check states serial Dispatch stored with it, nil where it
// stores none. A write Dispatch does not take fails the row at test-record: a test record waits for
// the states the tester's results owe, so a Dispatch that never settles them shows here.
func (r *statesProof) writeTestRecord(issue *statesIssue) *int64 {
	r.t.Helper()
	path := filepath.Join(r.panes.cliHome, issue.key+"-test.json")
	writeProofFile(r.t, path, string(headBody(issue.key, "test", issue.h1())))
	out, code := r.cli(issue.session, "handoff-write", "--issue", issue.key, "--phase", "test", "--body-file", path)
	if code != 0 {
		r.fail("test-record", "dispatch handoff-write of %s's test record as the tester exited %d: %s", issue.key, code, strings.TrimSpace(out))
	}
	written := parseWritten(r.t, out, code)
	issue.testRecord = written.id
	serial := r.recordSerial(issue.testRecord)
	said := "none"
	if serial != nil {
		said = strconv.FormatInt(*serial, 10)
	}
	r.note("dispatch handoff-write as the tester: %s; head %s, check states serial %s", written.line, issue.h1(), said)
	return serial
}

// recordSerial is the check states serial Dispatch answers of the handoff record id, nil where it
// answers none.
func (r *statesProof) recordSerial(id string) *int64 {
	r.t.Helper()
	var read struct {
		CheckStatesSerial *int64 `json:"check_states_serial"`
	}
	r.dispatch.agentGet("/api/v1/handoffs/"+id, &read)
	return read.CheckStatesSerial
}

// complete has the tester's pane complete testing through its real `legion` tool, which must take
// the completion (completeAnswer), and answers the moment every bound after it is measured from.
func (r *statesProof) complete(issue *statesIssue, summary string) time.Time {
	r.t.Helper()
	result, stamp := r.completeAnswer(issue, summary)
	if result.isError {
		r.fail("completion", "the tester's legion tool refused the completion of testing with no verdict: %s", result.text)
	}
	return stamp
}

// completeAnswer has the tester's pane complete testing through its real `legion` tool: an
// operator's task (`legion claims deliver`) starts a turn the tester's stand-in answers with one
// call of handoff_complete carrying summary and no verdict. It answers what the tool answered the
// turn, and the moment of the completion.
//
// That moment comes before the tool's request by construction, not by timing: the stand-in holds
// the answer of the turn that makes the call until the driver has taken the moment, after the turn
// reached the model, and only then releases it, so the tool's request, which the answer starts, can
// reach the daemon only after it. The delivery command runs beside the turn rather than before it,
// since the moment the command returns says nothing of when the turn ran.
func (r *statesProof) completeAnswer(issue *statesIssue, summary string) (toolResult, time.Time) {
	r.t.Helper()
	return r.completeArgs(issue, map[string]any{"op": "handoff_complete", "summary": summary})
}

// completeVerdictAnswer is completeAnswer with the tester's verdict, which its test record's
// missing check states serial makes the testing move's own (api's TESTER_VERDICT_REQUIRED).
func (r *statesProof) completeVerdictAnswer(issue *statesIssue, summary, verdict string) (toolResult, time.Time) {
	r.t.Helper()
	return r.completeArgs(issue, map[string]any{"op": "handoff_complete", "summary": summary, "verdict": verdict})
}

// completeArgs has the tester's pane complete testing through its real `legion` tool with args:
// an operator's task (`legion claims deliver`) starts a turn the tester's stand-in answers with
// one call of handoff_complete carrying them. It answers what the tool answered the turn, and the
// moment of the completion.
func (r *statesProof) completeArgs(issue *statesIssue, args map[string]any) (toolResult, time.Time) {
	r.t.Helper()
	token := r.token(issue.key, claim.RoleTester)
	r.until("completion", "the tester's pane to be between turns", time.Minute, func() bool {
		state := r.claim(token).State
		return state == string(supervise.StateIdle) || state == string(supervise.StateReady)
	})
	marker := fmt.Sprintf("CHECK-STATES %s: complete testing (%d)", issue.key, time.Now().UnixNano())
	call := r.panes.tester.arm(marker, args, true)
	defer call.release()
	task := marker + " with the legion tool."
	from := r.daemon.count()
	type delivered struct {
		out string
		err error
	}
	delivery := make(chan delivered, 1)
	go func() {
		out, err := r.legionClaimsTry("deliver", "--claim", string(token), "--task", task)
		delivery <- delivered{out: out, err: err}
	}()
	refused := func(answer delivered) {
		if answer.err != nil {
			r.fail("completion", "legion claims deliver --claim %s --task %q failed: %v\n%s", token, task, answer.err, answer.out)
		}
	}
	var answer *delivered
	var stamp time.Time
	for waited := time.After(2 * time.Minute); stamp.IsZero(); {
		select {
		case <-call.reached:
			stamp = time.Now()
		case got := <-delivery:
			refused(got)
			answer = &got
		case <-waited:
			r.fail("completion", "no turn of the tester's pane carried the task %q within two minutes; %s", task, r.panes.tester.lastRequest())
		}
	}
	call.release()
	if answer == nil {
		select {
		case got := <-delivery:
			refused(got)
			answer = &got
		case <-time.After(2 * time.Minute):
			r.fail("completion", "legion claims deliver --claim %s did not return within two minutes", token)
		}
	}
	r.note("legion claims deliver --claim %s --task %q:\n%s", token, task, indentOutput(answer.out))
	var result toolResult
	select {
	case result = <-call.result:
	case <-time.After(2 * time.Minute):
		r.fail("completion", "the tester's pane sent no result of its legion call within two minutes")
	}
	r.note("the tester's turn called legion %s; the tool answered (error %t): %s", inputOf(call), result.isError, result.text)
	if line := r.daemon.firstAfter(from, func(l loggedRecord) bool {
		return l.Message == lateCompletionAnswered && l.Attrs["claim"] == string(token)
	}); line != nil {
		r.note("daemon, %s after the completion's moment, which the driver took before it released the call: %s",
			line.at.Sub(stamp).Round(time.Millisecond), answeredLine(*line))
	}
	return result, stamp
}

// cli runs the real `dispatch` CLI as session (handoff_records_live_test.go's cliShell) and answers
// both streams together and its exit code.
func (r *statesProof) cli(session string, args ...string) (string, int) {
	r.t.Helper()
	out, code := cliShell{t: r.t, dir: r.panes.cliHome, session: session, base: r.dispatch.base, token: r.dispatch.token}.bun(nil, dispatchCLI(r.panes.root), args...)
	return string(out.stdout) + string(out.stderr), code
}

// statesPlayed is the driver registered as an issue's tester (statesPlayedTester): the session it
// registered, the secret the daemon minted for that registration, which every grant needs and only
// the registering client holds, and its connection to the daemon's worker stream, which answers
// each task in a turn that ends at once.
type statesPlayed struct {
	token           claim.Token
	session, secret string
	sh              *shim
}

// playTester waits for the daemon's launch of issue's tester, which the boot makes for the seeded
// unfinished launch and runs as a placeholder process, and registers it over the daemon's routes as
// the driver's own session on this release's plugin contract, ready, as step_models_live_test.go's
// meetArchitect registers an architect. The daemon then sends it the seeded task, which it works in
// a turn that ends at once. Its connection is the test's own, so it lasts until the run ends.
func (r *statesProof) playTester(issue *statesIssue) *statesPlayed {
	t := r.t
	t.Helper()
	if issue.played != nil {
		return issue.played
	}
	token := r.token(issue.key, claim.RoleTester)
	var spec runtime.SpawnSpec
	r.until("tester", "the daemon's launch of "+string(token), paneReady, func() bool {
		launches := r.rt.LaunchesOf(token)
		if len(launches) == 0 {
			return false
		}
		spec = launches[len(launches)-1]
		return true
	})
	p := &statesPlayed{token: token, session: "ses_tester_" + strings.ToLower(issue.key) + "_" + randomSuffix(t)[:6]}
	// A session file that exists, so a relaunch that resumes it is not refused for a missing one.
	sessionFile := filepath.Join(r.panes.cliHome, "sessions", p.session+".jsonl")
	if err := os.MkdirAll(filepath.Dir(sessionFile), 0o700); err != nil {
		t.Fatal(err)
	}
	writeProofFile(t, sessionFile, "")
	p.sh = dialShim(t, r.rt.stream, spec.BootToken)
	status, body := r.d.request(http.MethodPost, "/legion/v1/claims/register", claim.RegisterRequest{
		BootToken: spec.BootToken, SessionID: p.session, OmpSessionFile: sessionFile, AgentID: p.session, PluginContract: api.DaemonAPIVersion(),
	}, false)
	if status != http.StatusOK {
		r.fail("tester", "register %s = %d %s, want 200", token, status, body)
	}
	var registered claim.RegisterResponse
	if err := json.Unmarshal(body, &registered); err != nil {
		t.Fatalf("decode the registration of %s: %v", token, err)
	}
	p.secret = registered.Secret
	go p.serve()
	if status, body := r.d.request(http.MethodPost, "/legion/v1/claims/ready", claim.ReadyRequest{
		ClaimToken: token, SessionID: p.session, Secret: p.secret, Generation: spec.Generation,
	}, false); status != http.StatusNoContent {
		r.fail("tester", "ready %s = %d %s, want 204", token, status, body)
	}
	issue.played, issue.session = p, p.session
	r.until("tester", "the driver's tester to work the seeded task "+strconv.Quote(issue.seededTask), time.Minute, func() bool {
		return r.claim(token).State == string(supervise.StateIdle)
	})
	r.note("%s's tester %s is a driver-played tester: the driver's own session %s, registered on the current plugin contract %d and ready, and it worked its seeded task",
		issue.key, token, p.session, api.DaemonAPIVersion())
	return p
}

// serve answers every frame the daemon sends the tester's connection until it closes: the
// protocol's negotiation, the state probe, and each task, worked in a turn that ends at once.
func (p *statesPlayed) serve() {
	reply := func(frame shimwire.Frame) { _ = p.sh.writer.WriteFrame(frame) }
	for {
		line, err := p.sh.lines.ReadBytes('\n')
		if err != nil {
			return
		}
		frame, err := shimwire.Decode(line)
		if err != nil {
			continue
		}
		switch f := frame.(type) {
		case shimwire.NegotiateProtocol:
			reply(shimwire.Response{ID: f.ID, Command: shimwire.TypeNegotiateProtocol, Success: true})
		case shimwire.GetState:
			streaming := false
			data, _ := json.Marshal(shimwire.StateData{IsStreaming: &streaming})
			reply(shimwire.Response{ID: f.ID, Command: shimwire.TypeGetState, Success: true, Data: data})
		case shimwire.Prompt:
			reply(shimwire.Response{ID: f.ID, Command: shimwire.TypePrompt, Success: true})
			reply(shimwire.AgentStart{DeliveryID: f.DeliveryID})
			reply(shimwire.AgentEnd{})
			reply(shimwire.PromptResult{ID: f.ID, AgentInvoked: true})
		}
	}
}

// completePlayed posts the driver's tester's completion of testing to the daemon's route, as the
// `legion` tool's handoff_complete posts one: a grant minted for the claim now, then the
// completion, naming issue's newest test record at its version and the tested head, with summary
// and verdict, "" for none. It answers the status and the refusal, if any, and the moment it
// posted.
func (r *statesProof) completePlayed(issue *statesIssue, summary, verdict string) (int, api.Failure, time.Time) {
	t := r.t
	t.Helper()
	p := issue.played
	status, body := r.d.request(http.MethodPost, "/legion/v1/grants",
		api.GrantRequest{SessionID: p.session, Secret: p.secret, Tree: issue.key, Issue: issue.key}, false)
	if status != http.StatusOK {
		r.fail("completion", "the grant of %s = %d %s, want 200", p.token, status, body)
	}
	var granted api.GrantResponse
	if err := json.Unmarshal(body, &granted); err != nil {
		t.Fatalf("decode the grant of %s: %v", p.token, err)
	}
	record := r.dispatch.latest(issue.key, "test")
	request := api.HandoffCompleteRequest{GrantID: granted.GrantID, Summary: summary, Verdict: verdict, Commit: issue.h1(), HandoffID: record.ID, HandoffVersion: record.Version}
	posted := time.Now()
	status, body = r.d.request(http.MethodPost, "/legion/v1/handoff/complete", request, false)
	var failure api.Failure
	if status != http.StatusOK {
		if err := json.Unmarshal(body, &failure); err != nil {
			t.Fatalf("decode the refusal %s: %v", body, err)
		}
	}
	r.note("the driver-played tester %s posted POST /legion/v1/handoff/complete naming test record %s version %d at %s, verdict %q: %d %s %s",
		p.token, record.ID, record.Version, issue.h1(), verdict, status, failure.Code, failure.Error)
	return status, failure, posted
}
