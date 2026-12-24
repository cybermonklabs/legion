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

const statesWithin = 10 * time.Second

const statesLate = time.Minute

const statesSummary = "Testing is complete."

const statesVerdictNotTaken = "VERDICT_NOT_TAKEN"

func statesTesterVerification(*statesIssue) string {
	return `:::check{#k1 when="before_merge" surface="cli" run="check k1" negative_control="A server whose route records nothing."}
The route records the result.
:::

:::check{#k2 when="before_merge" surface="cli" run="check k2" negative_control="A server whose route answers nothing."}
The route answers the result.
:::
`
}

func statesCompletion(issue *statesIssue, head, verdict string) map[string]any {
	input := map[string]any{"op": "handoff_complete", "summary": statesSummary, "report": string(headBody(issue.key, "test", head))}
	if verdict != "" {
		input["verdict"] = verdict
	}
	return input
}

func (r *statesProof) releaseCall(call *paneCall) (toolResult, time.Time) {
	call.awaitReached(r.t, 2*time.Minute)
	moment := time.Now()
	call.release()
	return call.awaitResult(r.t, 2*time.Minute), moment
}

func (r *statesProof) until(assertion, what string, within time.Duration, want func() bool) {
	r.t.Helper()
	for deadline := time.Now().Add(within); !want(); time.Sleep(50 * time.Millisecond) {
		if time.Now().After(deadline) {
			r.fail(assertion, "waited %s for %s", within, what)
		}
	}
}

func (r *statesProof) claimOf(token claim.Token) api.OperatorClaim {
	for _, held := range r.d.claims() {
		if held.Token == token {
			return held
		}
	}
	return api.OperatorClaim{}
}

type statesPlayed struct {
	token                        claim.Token
	session, sessionFile, secret string
	sh                           *shim
}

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

func answeredAs(line loggedRecord, status int, code string) bool {
	return fmt.Sprint(line.Attrs["status"]) == strconv.Itoa(status) && line.Attrs["code"] == code
}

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

type statesTesterRow struct {
	record  string
	version int
	commit  string
	verdict string
	done    bool
}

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

func (r *statesProof) testerSerial(issue *statesIssue) *int64 {
	r.t.Helper()
	var serial *int64
	if err := r.st.Pool().QueryRow(context.Background(), `select states_serial from phases where issue = $1 and role = 'tester'`, issue.key).Scan(&serial); err != nil {
		r.t.Fatalf("read the serial of %s's tester: %v", issue.key, err)
	}
	return serial
}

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

func (r *statesProof) testRecords(issue *statesIssue) []handoffRecord {
	var records []handoffRecord
	for _, record := range r.dispatch.handoffs(issue.key) {
		if record.Phase == "test" {
			records = append(records, record)
		}
	}
	return records
}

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
