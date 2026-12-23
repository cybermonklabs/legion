//go:build e2e

package daemon

import (
	"context"
	"encoding/json"
	"fmt"
	"net/http"
	"os"
	"path/filepath"
	"strconv"
	"strings"
	"time"

	"github.com/jackc/pgx/v5"

	"github.com/sjawhar/legion/daemon/internal/api"
	"github.com/sjawhar/legion/daemon/internal/claim"
	"github.com/sjawhar/legion/daemon/internal/notify"
	"github.com/sjawhar/legion/daemon/internal/phase"
	"github.com/sjawhar/legion/daemon/internal/runtime"
	"github.com/sjawhar/legion/daemon/internal/shimwire"
	"github.com/sjawhar/legion/daemon/internal/supervise"
)

// What the cases of a tester's completion share: their issues' Verification document, the
// completion a tester sends, a tester the driver plays over the daemon's own routes, and the reads
// of what the daemon made of a completion: its answer, the phase it moved the issue to and when, the
// tester's phases row, the completion keys it spent and the notices the architect was told.

// statesWithin is the bound the approved checks give the daemon's answer: a held state after the
// result's write, a move after the completion. It is measured from the operation that triggers the
// answer, never from the read.
const statesWithin = 10 * time.Second

// statesLate is how long a case reads on past statesWithin, so an answer that comes late fails at
// the bound, naming how late it came, apart from one that never comes.
const statesLate = time.Minute

// statesSummary is the summary of every completion these cases send.
const statesSummary = "Testing is complete."

// statesVerdictNotTaken is the code of the notice a taken completion carries where Dispatch's check
// states decide its move and its verdict is not taken (api's verdictNotTakenCode).
const statesVerdictNotTaken = "VERDICT_NOT_TAKEN"

// statesTesterVerification is the Verification document of a tester's completion: two
// before_merge checks that a role proves by its own result.
func statesTesterVerification(*statesIssue) string {
	return `:::check{#k1 when="before_merge" surface="cli" run="check k1" negative_control="A server whose route records nothing."}
The route records the result.
:::

:::check{#k2 when="before_merge" surface="cli" run="check k2" negative_control="A server whose route answers nothing."}
The route answers the result.
:::
`
}

// statesCompletion is the handoff_complete input of issue's tester that reports the test of head
// with verdict, none where verdict is "".
func statesCompletion(issue *statesIssue, head, verdict string) map[string]any {
	input := map[string]any{"op": "handoff_complete", "summary": statesSummary, "report": string(headBody(issue.key, "test", head))}
	if verdict != "" {
		input["verdict"] = verdict
	}
	return input
}

// releaseCall lets call's turn go on once that turn has reached it, and answers the tool's answer
// and the moment the driver took before the release, so the tool's request reaches the daemon
// after that moment by construction.
func (r *statesProof) releaseCall(call *paneCall) (toolResult, time.Time) {
	call.awaitReached(r.t, 2*time.Minute)
	moment := time.Now()
	call.release()
	return call.awaitResult(r.t, 2*time.Minute), moment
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

// claimOf is token's claim as the daemon's operator route answers it, zero where it holds none.
func (r *statesProof) claimOf(token claim.Token) api.OperatorClaim {
	for _, held := range r.d.claims() {
		if held.Token == token {
			return held
		}
	}
	return api.OperatorClaim{}
}

// statesPlayed is the driver registered as an issue's tester: the session it registered and that
// session's file, the secret the daemon minted for that registration, which every grant needs,
// and its connection to the daemon's worker stream, which answers each task in a turn that ends
// at once.
type statesPlayed struct {
	token                        claim.Token
	session, sessionFile, secret string
	sh                           *shim
}

// playTester waits for the daemon's launch of issue's tester, a placeholder process
// (localRuntime.standsIn), and registers it over the daemon's routes as the driver's own session on
// this build's plugin contract, ready, as a pane's plugin registers. The daemon then sends it its
// testing task, which it works in a turn that ends at once.
func (r *statesProof) playTester(issue *statesIssue) *statesPlayed {
	t := r.t
	t.Helper()
	token, err := claim.NewToken(r.project, issue.key, claim.RoleTester)
	if err != nil {
		t.Fatal(err)
	}
	var spec runtime.SpawnSpec
	r.until("tester", "the daemon's launch of "+string(token), paneReady, func() bool {
		launches := r.pane.runtime.LaunchesOf(token)
		if len(launches) == 0 {
			return false
		}
		spec = launches[len(launches)-1]
		return true
	})
	p := &statesPlayed{token: token, session: "ses_tester_" + strings.ToLower(issue.key) + "_" + randomSuffix(t)[:6]}
	// A session file that exists, so a relaunch that resumes it is not refused for a missing one.
	p.sessionFile = filepath.Join(r.pane.work, "played-sessions", p.session+".jsonl")
	if err := os.MkdirAll(filepath.Dir(p.sessionFile), 0o700); err != nil {
		t.Fatal(err)
	}
	writeProofFile(t, p.sessionFile, "")
	p.sh = dialShim(t, r.pane.runtime.stream, spec.BootToken)
	status, body := r.d.request(http.MethodPost, "/legion/v1/claims/register", claim.RegisterRequest{
		BootToken: spec.BootToken, SessionID: p.session, OmpSessionFile: p.sessionFile, AgentID: p.session, PluginContract: api.DaemonAPIVersion(),
	}, false)
	if status != http.StatusOK {
		r.fail("tester", "register %s = %d %s, want 200", token, status, body)
	}
	var registered claim.RegisterResponse
	if err := json.Unmarshal(body, &registered); err != nil {
		t.Fatalf("decode the registration of %s: %v", token, err)
	}
	p.secret = registered.Secret
	p.sh.serve(p.serve)
	if status, body := r.d.request(http.MethodPost, "/legion/v1/claims/ready", claim.ReadyRequest{
		ClaimToken: token, SessionID: p.session, Secret: p.secret, Generation: spec.Generation,
	}, false); status != http.StatusNoContent {
		r.fail("tester", "ready %s = %d %s, want 204", token, status, body)
	}
	r.until("tester", "the driver's tester to work its testing task", time.Minute, func() bool {
		return r.claimOf(token).State == string(supervise.StateIdle)
	})
	r.note("%s's tester %s is the driver's own session %s, registered on plugin contract %d and ready, and it worked its testing task",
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

// completePlayed posts the driver's tester's completion of testing to the daemon's route as the
// `legion` tool posts one: a grant minted for the claim now, then the completion with the test
// report of issue's head and verdict, "" for none. It answers the status, the answer or the
// refusal, and the moment it posted.
func (r *statesProof) completePlayed(issue *statesIssue, p *statesPlayed, verdict string) (int, api.HandoffCompleteResponse, api.Failure, time.Time) {
	t := r.t
	t.Helper()
	status, body := r.d.request(http.MethodPost, "/legion/v1/grants",
		api.GrantRequest{SessionID: p.session, Secret: p.secret, Tree: issue.key, Issue: issue.key}, false)
	if status != http.StatusOK {
		r.fail("completion", "the grant of %s = %d %s, want 200", p.token, status, body)
	}
	var granted api.GrantResponse
	if err := json.Unmarshal(body, &granted); err != nil {
		t.Fatalf("decode the grant of %s: %v", p.token, err)
	}
	head := issue.opened.head
	request := api.HandoffCompleteRequest{GrantID: granted.GrantID, Summary: statesSummary, Verdict: verdict, Commit: head,
		Report: string(headBody(issue.key, "test", head))}
	posted := time.Now()
	status, body = r.d.request(http.MethodPost, "/legion/v1/handoff/complete", request, false)
	var answer api.HandoffCompleteResponse
	var failure api.Failure
	target := any(&failure)
	if status == http.StatusOK {
		target = &answer
	}
	if err := json.Unmarshal(body, target); err != nil {
		t.Fatalf("decode the answer %d %s: %v", status, body, err)
	}
	r.note("the driver's tester %s posted its completion of testing at %.12s with the verdict %q: %d %s", p.token, head, verdict, status, body)
	return status, answer, failure, posted
}

// answered is the completion route's line answering a completion of the claim token after the
// daemon log's line from (lateCompletionAnswered): it waits up to statesWithin for it, and fails
// the row at assertion where the daemon answered none.
func (r *statesProof) answered(token claim.Token, from int, assertion string) loggedRecord {
	r.t.Helper()
	var line *loggedRecord
	r.until(assertion, "the daemon's answer of a completion of "+string(token), statesWithin, func() bool {
		line = r.daemonLog.firstAfter(from, func(l loggedRecord) bool {
			return l.Message == lateCompletionAnswered && l.Attrs["claim"] == string(token)
		})
		return line != nil
	})
	return *line
}

// answeredAs says whether line, a line of the completion route's (answered), answers with status
// and code.
func answeredAs(line loggedRecord, status int, code string) bool {
	return fmt.Sprint(line.Attrs["status"]) == strconv.Itoa(status) && line.Attrs["code"] == code
}

// movesTo holds that GET /legion/v1/state shows issue in want, and that the daemon's own record of
// that move (phaseChangedLine) was written within statesWithin of from, the moment of the
// completion that moves it. It fails at assertion once the issue leaves testing for another phase,
// or is still in testing statesLate after from, and at `<assertion>-within` where the record came
// later than the bound.
func (r *statesProof) movesTo(issue *statesIssue, want phase.Phase, assertion string, from time.Time) {
	r.t.Helper()
	got := r.d.state().Issues[issue.key].Phase
	for got == phase.Testing && time.Since(from) < statesLate {
		time.Sleep(100 * time.Millisecond)
		got = r.d.state().Issues[issue.key].Phase
	}
	if got != want {
		r.fail(assertion, "GET /legion/v1/state shows %s in %q %s after the completion, want %s", issue.key, got, time.Since(from).Round(time.Millisecond), want)
	}
	moves := r.daemonLog.matching(func(l loggedRecord) bool {
		return l.Message == phaseChangedLine && l.Attrs["issue"] == issue.key && l.Attrs["to"] == string(want) && !l.at.Before(from)
	})
	if len(moves) == 0 {
		r.fail(assertion, "UNKNOWN: GET /legion/v1/state shows %s in %s, and the daemon's log holds no %q record of that move after the completion", issue.key, want, phaseChangedLine)
	}
	took := moves[0].at.Sub(from)
	if took > statesWithin {
		r.fail(assertion+"-within", "the daemon recorded the move of %s to %s %s after the completion, past the bound of %s", issue.key, want, took.Round(time.Millisecond), statesWithin)
	}
	r.note("read back: the daemon moved %s to %s %s after the completion (bound %s)", issue.key, want, took.Round(time.Millisecond), statesWithin)
}

// statesTesterRow is the daemon's phases row of an issue's tester, as every way back leaves it: the
// handoff record and version its completion names, its commit and verdict, and whether it holds a
// completion time.
type statesTesterRow struct {
	record  string
	version int
	commit  string
	verdict string
	done    bool
}

// testerRow is the daemon's phases row of issue's tester, read by plain SQL that names no column a
// way back drops, and false where the daemon holds no such row. More than one row fails the row at
// assertion.
func (r *statesProof) testerRow(issue *statesIssue, assertion string) (statesTesterRow, bool) {
	r.t.Helper()
	rows, err := r.st.Pool().Query(context.Background(), `
		select handoff_record, handoff_version, handoff_commit, verdict, completed_at <> '0001-01-01 00:00:00+00'
		from phases where issue = $1 and role = 'tester'`, issue.key)
	if err != nil {
		r.t.Fatalf("read the daemon's row of %s's tester: %v", issue.key, err)
	}
	held, err := pgx.CollectRows(rows, func(row pgx.CollectableRow) (statesTesterRow, error) {
		var tester statesTesterRow
		err := row.Scan(&tester.record, &tester.version, &tester.commit, &tester.verdict, &tester.done)
		return tester, err
	})
	if err != nil {
		r.t.Fatalf("read the daemon's row of %s's tester: %v", issue.key, err)
	}
	switch len(held) {
	case 0:
		return statesTesterRow{}, false
	case 1:
		return held[0], true
	}
	r.fail(assertion, "the daemon holds %d phases rows of %s's tester, want one: %+v", len(held), issue.key, held)
	return statesTesterRow{}, false
}

// testerSerial is the check states serial the daemon's phases row of issue's tester holds, nil for
// none.
func (r *statesProof) testerSerial(issue *statesIssue) *int64 {
	r.t.Helper()
	var serial *int64
	if err := r.st.Pool().QueryRow(context.Background(), `select states_serial from phases where issue = $1 and role = 'tester'`, issue.key).Scan(&serial); err != nil {
		r.t.Fatalf("read the serial of %s's tester: %v", issue.key, err)
	}
	return serial
}

// completionKeys is each key of a completion of issue the daemon's processed events hold (the
// completion route's event id, `handoff:<issue>:...`).
func (r *statesProof) completionKeys(issue *statesIssue) []string {
	r.t.Helper()
	rows, err := r.st.Pool().Query(context.Background(),
		`select event_id from processed_events where source = 'api' and event_id like $1 order by event_id`, "handoff:"+issue.key+":%")
	if err != nil {
		r.t.Fatalf("read the daemon's processed events of %s: %v", issue.key, err)
	}
	keys, err := pgx.CollectRows(rows, pgx.RowTo[string])
	if err != nil {
		r.t.Fatalf("read the daemon's processed events of %s: %v", issue.key, err)
	}
	return keys
}

// testRecords is every test record Dispatch holds of issue, newest first.
func (r *statesProof) testRecords(issue *statesIssue) []handoffRecord {
	var records []handoffRecord
	for _, record := range r.dispatch.handoffs(issue.key) {
		if record.Phase == "test" {
			records = append(records, record)
		}
	}
	return records
}

// testerNotices is every phase-finished notice of the tester the daemon published to the role
// topic of issue's architect, each as the JSON object the outbox published, so a key no field of
// record.Notice names is read too. Every publish of the daemon carries a JSON document
// (notify.HTTPPublisher.Publish), so a payload on that topic that decodes to no object fails the
// row at assertion: it may be the tester's notice, and passing over it would read it as none.
func (r *statesProof) testerNotices(issue *statesIssue, assertion string) []map[string]any {
	r.t.Helper()
	architect, err := claim.NewToken(r.project, issue.key, claim.RoleArchitect)
	if err != nil {
		r.t.Fatal(err)
	}
	var notices []map[string]any
	for _, published := range r.notices.acceptedOn(notify.RoleTopicPrefix + string(architect)) {
		var notice map[string]any
		if err := json.Unmarshal([]byte(published.Payload), &notice); err != nil || notice == nil {
			r.fail(assertion, "the daemon published %q to %s's architect with a payload that is no JSON object (%v): %q", published.Message, issue.key, err, published.Payload)
		}
		if notice["kind"] == "phase-finished" && notice["role"] == string(claim.RoleTester) {
			notices = append(notices, notice)
		}
	}
	return notices
}

// noVerdictKey holds that issue's architect was told one phase-finished notice of its tester, the
// one of the completion taken at from, which carries that completion's summary (statesSummary),
// and that it holds no key verdict. It answers the notices it read. It waits up to statesLate from
// from for the notice, so a notice the daemon never publishes fails here rather than leaving
// nothing to read the key in.
func (r *statesProof) noVerdictKey(issue *statesIssue, from time.Time) []map[string]any {
	r.t.Helper()
	var notices []map[string]any
	r.until("no-verdict", "the phase-finished notice of "+issue.key+"'s tester", time.Until(from.Add(statesLate)), func() bool {
		notices = r.testerNotices(issue, "no-verdict")
		return len(notices) > 0
	})
	if len(notices) != 1 || notices[0]["summary"] != statesSummary {
		r.fail("no-verdict", "%s's architect was told the phase-finished notices %v of its tester, want the one of its completion, whose summary is %q", issue.key, notices, statesSummary)
	}
	if _, held := notices[0]["verdict"]; held {
		r.fail("no-verdict", "the tester's phase-finished notice of %s holds the key verdict: %v", issue.key, notices[0])
	}
	r.note("read back: %s's architect was told one phase-finished notice of its tester, with the completion's summary %q, and it holds no key verdict", issue.key, statesSummary)
	return notices
}
