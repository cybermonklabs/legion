//go:build e2e

package daemon

import (
	"bytes"
	"encoding/json"
	"fmt"
	"io"
	"maps"
	"net/http"
	"net/http/httptest"
	"os"
	"os/exec"
	"path/filepath"
	"regexp"
	"slices"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/sjawhar/envoy/testexec"

	"github.com/sjawhar/legion/daemon/internal/dispatch"
	"github.com/sjawhar/legion/daemon/internal/fixtureenv"
)

const (
	statesTesterVerdictGroup = "tester-verdict"
	statesVerdictProxyStack  = "verdict-proxy"
	statesVerdictCheck       = "verdict-proof"
	statesVerdictNotice      = "Dispatch did not use your verdict; the recorded checks decide."
	statesVerdictUnconfirmed = "Dispatch did not confirm the task report."
)

var statesVerdictReportPath = regexp.MustCompile(`^/api/v2/issues/([^/]+)/runs/([^/]+)/reports$`)

var statesVerdictProxies sync.Map

func init() {
	registerStatesStack(statesVerdictProxyStack, startStatesVerdictProxyStack)
}

func startStatesVerdictProxyStack(r *statesProof) {
	p := &statesVerdictProxy{}
	server := httptest.NewServer(p)
	r.t.Cleanup(server.Close)
	p.url = server.URL
	statesVerdictProxies.Store(r, p)
	r.t.Cleanup(func() { statesVerdictProxies.Delete(r) })
	r.dispatchEnv = append(r.dispatchEnv, "DISPATCH_PROOF_ORIGINS="+p.url)
}

//nolint:paralleltest // it gives the process back the operator's own environment, as t.Setenv does (fixtureenv.Live), and makes the CI record's bucket envoy_ci_state on the one NATS server LEGION_E2E_NATS_URL names, which a proof beside it would share.
func TestTheInstalledTesterToolResendsALostReportAndRelaysTheVerdictNotice(t *testing.T) {
	fixtureenv.Live(t)
	statesVerdictBazelInputs(t)
	story := &statesVerdictStory{started: time.Now()}
	c := statesCase{Name: statesTesterVerdictGroup, Order: 30, Bound: 10 * time.Minute, Stack: []string{statesMergeWindowStack, statesVerdictProxyStack, statesTesterPaneStack},
		Repo: "acme/legion", Issues: []statesIssueSpec{{row: "verdict", title: "Tester verdict", verification: statesVerdictVerification}},
		Pane: story.target, Run: story.run}
	r := newStatesProof(t, []statesCase{c})
	story.ready = time.Now()
	c.Run(r)
	if len(r.failed) > 0 {
		t.Errorf("rows that failed: %s", strings.Join(r.failed, ", "))
	}
}

func statesVerdictBazelInputs(t *testing.T) {
	t.Helper()
	runfiles, scratch := os.Getenv("TEST_SRCDIR"), os.Getenv("TEST_TMPDIR")
	if os.Getenv("LEGION_TEST_BUILD_BAZEL") == "" || runfiles == "" || scratch == "" {
		return
	}
	bin := filepath.Join(scratch, "bin")
	if err := os.MkdirAll(bin, 0o700); err != nil {
		t.Fatal(err)
	}
	for name, variable := range map[string]string{"legion": "LEGION_TEST_BUILD_LEGION", "legiond": "LEGION_TEST_BUILD_LEGIOND"} {
		body, err := os.ReadFile(filepath.Join(runfiles, os.Getenv(variable)))
		if err != nil {
			t.Fatalf("read the %s runfile %s names: %v", name, variable, err)
		}
		if err := testexec.WriteFile(filepath.Join(bin, name), body, 0o755); err != nil {
			t.Fatalf("copy %s into %s: %v", name, bin, err)
		}
	}
	omp := os.Getenv("LEGION_TEST_OMP")
	if omp == "" {
		var err error
		if omp, err = exec.LookPath("omp"); err != nil {
			t.Fatalf("the target declares no Oh My Pi: %v", err)
		}
	}
	omp, err := filepath.Abs(omp)
	if err != nil {
		t.Fatal(err)
	}
	home := filepath.Join(scratch, "home")
	if err := os.MkdirAll(home, 0o700); err != nil {
		t.Fatal(err)
	}
	t.Setenv("HOME", home)
	t.Setenv("XDG_CACHE_HOME", filepath.Join(home, ".cache"))
	t.Setenv(proofLegionEnv, filepath.Join(bin, "legion"))
	t.Setenv(proofCheckoutEnv, filepath.Join(runfiles, "_main"))
	t.Setenv(liveOmpPathEnv, omp)
	broker, _, _ := strings.Cut(os.Getenv("LEGION_TEST_NATS_URLS"), ",")
	if broker == "" {
		t.Fatal("the target's nats_jetstream service named no broker in LEGION_TEST_NATS_URLS")
	}
	t.Setenv(liveNATSURLEnv, broker)
}

func statesVerdictVerification(*statesIssue) string {
	return `:::check{#` + statesVerdictCheck + ` when="before_merge" surface="cli" run="check the tested change" negative_control="A broken change fails the check."}
The tested change passes.
:::
`
}

type statesVerdictStory struct {
	proxy    *statesVerdictProxy
	client   *dispatch.HTTPClient
	result   string
	started  time.Time
	targeted time.Time
	ready    time.Time
}

type statesVerdictPut struct {
	run, key string
	body     []byte
	status   int
	reply    []byte
	dropped  bool
}

type statesVerdictProxy struct {
	target  string
	url     string
	mu      sync.Mutex
	dropped bool
	puts    []statesVerdictPut
}

func (p *statesVerdictProxy) ServeHTTP(w http.ResponseWriter, req *http.Request) {
	body, err := io.ReadAll(req.Body)
	if err != nil {
		http.Error(w, err.Error(), http.StatusBadGateway)
		return
	}
	p.mu.Lock()
	target := p.target
	p.mu.Unlock()
	out, err := http.NewRequestWithContext(req.Context(), req.Method, target+req.URL.RequestURI(), bytes.NewReader(body))
	if err != nil {
		http.Error(w, err.Error(), http.StatusBadGateway)
		return
	}
	out.Header = req.Header.Clone()
	out.Header.Del("Accept-Encoding")
	out.Host = req.Host
	answer, err := http.DefaultTransport.RoundTrip(out)
	if err != nil {
		http.Error(w, err.Error(), http.StatusBadGateway)
		return
	}
	reply, err := io.ReadAll(answer.Body)
	_ = answer.Body.Close()
	if err != nil {
		http.Error(w, err.Error(), http.StatusBadGateway)
		return
	}
	if matched := statesVerdictReportPath.FindStringSubmatch(req.URL.Path); req.Method == http.MethodPut && matched != nil {
		p.mu.Lock()
		drop := !p.dropped
		p.dropped = true
		p.puts = append(p.puts, statesVerdictPut{run: matched[2], key: req.Header.Get("Idempotency-Key"), body: body, status: answer.StatusCode, reply: reply, dropped: drop})
		p.mu.Unlock()
		if drop {
			if conn, _, err := w.(http.Hijacker).Hijack(); err == nil {
				_ = conn.Close()
			}
			return
		}
	}
	for name, values := range answer.Header {
		w.Header()[name] = values
	}
	w.WriteHeader(answer.StatusCode)
	_, _ = w.Write(reply)
}

func (p *statesVerdictProxy) putsOf(run string) []statesVerdictPut {
	p.mu.Lock()
	defer p.mu.Unlock()
	var puts []statesVerdictPut
	for _, put := range p.puts {
		if put.run == run {
			puts = append(puts, put)
		}
	}
	return puts
}

func (v *statesVerdictStory) target(r *statesProof) statesPaneTarget {
	v.targeted = time.Now()
	issue := r.issues["verdict"][0]
	w := r.windows["acme/legion"]
	head := w.commit(w.base, issue.key+" tested", map[string]string{issue.key + "-tested.txt": "change\n"})
	proxy, found := statesVerdictProxies.Load(r)
	if !found {
		r.t.Fatalf("the %s stack part started no proxy", statesVerdictProxyStack)
	}
	v.proxy = proxy.(*statesVerdictProxy)
	v.proxy.mu.Lock()
	v.proxy.target = r.dispatch.base
	v.proxy.mu.Unlock()
	return statesPaneTarget{issue: issue, pull: statesPull{id: int64(issue.number) + 30_000_000, number: issue.number, repo: "acme/legion",
		head: head, branch: "legion/" + issue.key, title: issue.key + ": " + issue.title, body: statesClaim(issue.key), updatedAt: time.Now()},
		dispatchURL: v.proxy.url, plan: v.plan}
}

func (v *statesVerdictStory) plan(r *statesProof) {
	target := r.pane.target
	r.approveDocuments(target.issue.key, target.issue.checks)
	r.appOpen(target.issue, target.pull.repo, "", 1)
	team := r.newStatesTeam()
	team.plan(target.issue.key,
		dispatch.WorkflowTask{ID: "work", Role: "implementer", Type: "implementation", Agent: "implementer", Needs: []string{}, Merges: new(false), Repository: target.pull.repo},
		dispatch.WorkflowTask{ID: "check", Role: "tester", Type: "testing", Agent: "tester", Needs: []string{"work"}, Merges: new(false), Repository: target.pull.repo, PullRequest: target.pull.number})
	team.complete(target.issue.key, "work", statesPull{repo: target.pull.repo, head: target.pull.head})
	v.client = typedPlanDispatchClient(r.t, r.cfg)
	v.record(r, "fail")
}

func (v *statesVerdictStory) run(r *statesProof) {
	started := time.Now()
	fmt.Printf("== %s\n", statesTesterVerdictGroup)
	failed := len(r.failed)
	input := func(verdict string) map[string]any {
		call := map[string]any{"op": "handoff_complete", "summary": "Testing is complete.", "report": string(headBody(r.pane.target.issue.key, "test", r.pane.target.pull.head))}
		if verdict != "" {
			call["verdict"] = verdict
		}
		return call
	}
	var first, pass, fail statesVerdictReport
	r.pane.call.input = input("")
	resend := r.pane.call.then(input(""), true)
	second := r.pane.model.arm(handoffReportMarker, input("pass"), true)
	second.again = true
	third := r.pane.model.arm(handoffReportMarker, input("fail"), true)
	third.again = true
	r.t.Cleanup(resend.release)
	r.t.Cleanup(second.release)
	r.t.Cleanup(third.release)
	rows := []struct {
		name string
		run  func()
	}{
		{"lost-reply-resent-once", func() { first = v.lostReply(r, resend) }},
		{"pass-against-a-failing-check", func() {
			v.awaitDecision(r, first, "fail")
			v.awaitReturn(r, first)
			pass = v.contrary(r, second, "fail", first)
			v.awaitReturn(r, pass)
			v.retract(r)
			v.record(r, "pass")
		}},
		{"fail-against-a-passing-check", func() { fail = v.contrary(r, third, "pass", first, pass) }},
		{"tester-inbox-after-both", func() { v.inbox(r, []*paneCall{r.pane.call, resend, second, third}, first, pass, fail) }},
	}
	spent := []string{fmt.Sprintf("stack start %s", v.targeted.Sub(v.started).Round(time.Millisecond)),
		fmt.Sprintf("pane start %s", v.ready.Sub(v.targeted).Round(time.Millisecond))}
	for _, row := range rows {
		at := time.Now()
		passed := r.row(row.name, row.run)
		spent = append(spent, fmt.Sprintf("%s %s", row.name, time.Since(at).Round(time.Millisecond)))
		if !passed {
			break
		}
	}
	r.note("time: %s", strings.Join(spent, ", "))
	if len(r.failed) != failed {
		fmt.Printf("FAIL %s: the rows %s failed\n", statesTesterVerdictGroup, strings.Join(r.failed[failed:], ", "))
		return
	}
	fmt.Printf("ok %s (%ds)\n", statesTesterVerdictGroup, int(time.Since(started).Seconds()))
}

type statesVerdictReport struct {
	identity *handoffReportIdentity
	receipt  map[string]any
	output   string
}

func (v *statesVerdictStory) identity(r *statesProof, call *paneCall) *handoffReportIdentity {
	call.awaitReached(r.t, 2*time.Minute)
	identity := handoffTaskReport(r.t, call)
	if identity == nil || identity.Run == "" || identity.BindingID == "" || identity.Launch == 0 {
		r.fail("report-identity", "the tester's brief carries no report identity: %+v", identity)
	}
	return identity
}

func (v *statesVerdictStory) lostReply(r *statesProof, resend *paneCall) statesVerdictReport {
	call := r.pane.call
	identity := v.identity(r, call)
	resend.input["task_report"] = call.input["task_report"]
	call.release()
	lost := call.awaitResult(r.t, 2*time.Minute)
	if !lost.isError || !strings.Contains(lost.text, statesVerdictUnconfirmed) {
		r.fail("lost-reply", "the tool's answer to the dropped reply: Expected substring: %q Received: %q (error %t)", statesVerdictUnconfirmed, lost.text, lost.isError)
	}
	puts := v.proxy.putsOf(identity.Run)
	if len(puts) == 0 || !puts[0].dropped {
		r.fail("tool-request", "the proxy saw %d report writes for run %s, want the tool's first one dropped", len(puts), identity.Run)
	}
	sent := puts[0]
	var body map[string]any
	if err := json.Unmarshal(sent.body, &body); err != nil {
		r.fail("tool-request", "the tool's report body %s is not JSON: %v", sent.body, err)
	}
	if _, stated := body["verdict"]; stated || sent.key == "" || fmt.Sprint(body["launch"]) != fmt.Sprint(identity.Launch) || body["binding_id"] != identity.BindingID {
		r.fail("tool-request", "the tool sent %s under key %q for run %s, want no verdict, launch %d and binding %s", sent.body, sent.key, sent.run, identity.Launch, identity.BindingID)
	}
	if sent.status != http.StatusOK {
		r.fail("dispatch-commit", "record the tester's report: status=%d body=%s", sent.status, sent.reply)
	}
	var committed map[string]any
	if err := json.Unmarshal(sent.reply, &committed); err != nil || committed["id"] == "" {
		r.fail("dispatch-commit", "Dispatch's dropped reply %s names no receipt: %v", sent.reply, err)
	}
	attempt, found := taskAttemptOf(readTypedPlan(r.t, v.client, r.pane.target.issue.key), identity.Run)
	if !found || attempt.Report == nil || attempt.Report.ID != committed["id"] {
		r.fail("dispatch-commit", "after the dropped reply attempt %s holds report %+v, want the committed receipt %v", identity.Run, attempt.Report, committed["id"])
	}
	resend.release()
	answered := resend.awaitResult(r.t, 2*time.Minute)
	receipt := statesVerdictReceipt(answered.text)
	if answered.isError || receipt == nil || receipt["id"] != committed["id"] {
		r.fail("resent-receipt", "the tool's answer to the same call again is %q (error %t), want the committed receipt %v", answered.text, answered.isError, committed["id"])
	}
	puts = v.proxy.putsOf(identity.Run)
	for _, put := range puts[1:] {
		if put.key != sent.key || !bytes.Equal(put.body, sent.body) || put.status != http.StatusOK || put.dropped {
			r.fail("resent-request", "a later report write sent %s under key %q (status %d), want the same body and key %q answered", put.body, put.key, put.status, sent.key)
		}
		var again map[string]any
		if err := json.Unmarshal(put.reply, &again); err != nil || again["id"] != committed["id"] {
			r.fail("resent-request", "a resent write answered %s, want the one receipt %v", put.reply, committed["id"])
		}
	}
	if len(puts) < 2 {
		r.fail("resent-request", "the tool sent %d report writes for run %s, want the dropped one and its resend", len(puts), identity.Run)
	}
	read, err := v.client.RunReportReceipt(r.t.Context(), r.pane.target.issue.key, identity.Run, fmt.Sprint(committed["id"]))
	if err != nil || read.ID != committed["id"] || read.Run != identity.Run {
		r.fail("receipt-read", "the receipt read %+v (%v), want the one receipt %v of run %s", read, err, committed["id"], identity.Run)
	}
	r.note("the tool sent %d writes for run %s under one key; Dispatch's first reply was dropped, and both calls name receipt %v", len(puts), identity.Run, committed["id"])
	return statesVerdictReport{identity: identity, receipt: receipt, output: answered.text}
}

func (v *statesVerdictStory) contrary(r *statesProof, call *paneCall, decided string, earlier ...statesVerdictReport) statesVerdictReport {
	identity := v.identity(r, call)
	for _, before := range earlier {
		if before.identity.Run == identity.Run {
			r.fail("report-identity", "the %v call names run %s again, want the tester's next attempt", call.input["verdict"], identity.Run)
		}
	}
	call.release()
	answered := call.awaitResult(r.t, 2*time.Minute)
	puts := v.proxy.putsOf(identity.Run)
	if len(puts) == 0 {
		r.fail("tool-request", "the tool sent no report write for run %s; it answered %q", identity.Run, answered.text)
	}
	var sent, replied map[string]any
	last := puts[len(puts)-1]
	if json.Unmarshal(last.body, &sent) != nil || json.Unmarshal(last.reply, &replied) != nil || last.status != http.StatusOK {
		r.fail("tool-request", "the tool's write %s answered %d %s", last.body, last.status, last.reply)
	}
	if sent["verdict"] != call.input["verdict"] || fmt.Sprint(sent["launch"]) != fmt.Sprint(identity.Launch) || sent["binding_id"] != identity.BindingID {
		r.fail("tool-request", "the tool sent %s, want verdict %v, launch %d and binding %s", last.body, call.input["verdict"], identity.Launch, identity.BindingID)
	}
	if replied["notice"] != statesVerdictNotice {
		r.fail("dispatch-notice", "Dispatch's reply tells the tester %q, want %q", replied["notice"], statesVerdictNotice)
	}
	receipt := statesVerdictReceipt(answered.text)
	want, got := statesVerdictFields(replied), statesVerdictFields(receipt)
	if answered.isError || !maps.Equal(want, got) {
		r.fail("tool-output", "the tool's answer %q (error %t) differs from Dispatch's receipt:\n%s", answered.text, answered.isError, statesVerdictDiff(want, got))
	}
	v.awaitDecision(r, statesVerdictReport{identity: identity}, decided)
	return statesVerdictReport{identity: identity, receipt: receipt, output: answered.text}
}

func (v *statesVerdictStory) inbox(r *statesProof, calls []*paneCall, reports ...statesVerdictReport) {
	session := r.pane.session
	view := readTypedPlan(r.t, v.client, r.pane.target.issue.key)
	for _, report := range reports {
		attempt, _ := taskAttemptOf(view, report.identity.Run)
		if !slices.ContainsFunc(attempt.Launches, func(l dispatch.WorkflowLaunch) bool {
			return l.Number == uint64(report.identity.Launch) && l.Session == session
		}) {
			r.fail("one-session", "attempt %s launch %d ran outside the tester session %s: %+v", report.identity.Run, report.identity.Launch, session, attempt.Launches)
		}
	}
	for _, report := range reports[1:] {
		if report.receipt["notice"] != statesVerdictNotice || !strings.Contains(report.output, statesVerdictNotice) {
			r.fail("tool-output", "the tool's answer %q to run %s lacks the notice", report.output, report.identity.Run)
		}
	}
	results, told := statesVerdictConversation(r.pane.model)
	for i, call := range calls {
		if carries := strings.Contains(results[call.id], statesVerdictNotice); carries != (i >= 2) {
			r.fail("tester-inbox", "the tester session read %q as the answer to call %s; the notice in it is %t, want %t", results[call.id], call.id, carries, i >= 2)
		}
	}
	var mentions []string
	rows, err := r.dispatchDB.Query(r.t.Context(), `select c.body from comments c join comment_mentions m on m.comment_id = c.id
		where m.resolved_session_id = $1 order by c.created_at`, session)
	if err != nil {
		r.fail("tester-inbox", "read Dispatch's messages to session %s: %v", session, err)
	}
	defer rows.Close()
	for rows.Next() {
		var body string
		if err := rows.Scan(&body); err != nil {
			r.fail("tester-inbox", "read a Dispatch message to session %s: %v", session, err)
		}
		mentions = append(mentions, body)
	}
	if err := rows.Err(); err != nil {
		r.fail("tester-inbox", "read Dispatch's messages to session %s: %v", session, err)
	}
	r.note("the tester session %s read the notice in the answers to %d of its %d report calls; %d other messages in its conversation and %d of Dispatch's %d messages to it carry the notice too",
		session, len(calls)-2, len(calls), told, statesVerdictCount(mentions), len(mentions))
}

func statesVerdictConversation(model *completionStandin) (map[string]string, int) {
	model.modelStandin.mu.Lock()
	last := ""
	if n := len(model.requests); n > 0 {
		last = model.requests[n-1]
	}
	model.modelStandin.mu.Unlock()
	var request messagesRequest
	_ = json.Unmarshal([]byte(last), &request)
	results, told := map[string]string{}, 0
	for _, message := range request.Messages {
		if message.Role != "user" {
			continue
		}
		for _, block := range contentBlocks(message.Content) {
			switch block.Type {
			case "tool_result":
				results[block.ToolUseID] = blocksText(contentBlocks(block.Content))
			case "text":
				if strings.Contains(block.Text, statesVerdictNotice) {
					told++
				}
			}
		}
	}
	return results, told
}

func statesVerdictCount(bodies []string) int {
	n := 0
	for _, body := range bodies {
		if strings.Contains(body, statesVerdictNotice) {
			n++
		}
	}
	return n
}

func (v *statesVerdictStory) awaitDecision(r *statesProof, report statesVerdictReport, want string) {
	deadline := time.Now().Add(statesWait)
	var view dispatch.WorkflowSnapshot
	var attempt dispatch.WorkflowAttempt
	for time.Now().Before(deadline) {
		view = readTypedPlan(r.t, v.client, r.pane.target.issue.key)
		attempt, _ = taskAttemptOf(view, report.identity.Run)
		if attempt.Decision != "" && attempt.Decision != "waiting" {
			break
		}
		time.Sleep(200 * time.Millisecond)
	}
	if attempt.Decision != want {
		var placements []string
		for _, launch := range attempt.Launches {
			placements = append(placements, fmt.Sprintf("launch %d %+v", launch.Number, launch.Placement))
		}
		var sets []string
		for _, set := range view.Checks {
			sets = append(sets, fmt.Sprintf("%s@%s serial %d current %t %+v", set.Repository, set.Head, set.Serial, set.Current, set.Checks))
		}
		r.fail("decision", "attempt %s decided %q, want %q from the recorded check at %s; tested %q, bound pull %+v, placements %v, check sets %v",
			report.identity.Run, attempt.Decision, want, r.pane.target.pull.head, attempt.TestedCommit, attempt.BoundPull, placements, sets)
	}
}

func (v *statesVerdictStory) awaitReturn(r *statesProof, report statesVerdictReport) {
	id := fmt.Sprint(report.receipt["id"])
	r.appWait("tester-return", func() (bool, string) {
		view := readTypedPlan(r.t, v.client, r.pane.target.issue.key)
		for _, attempt := range view.Attempts {
			if slices.Contains(attempt.Findings, id) && attempt.Definition.ID == "check" {
				return true, ""
			}
		}
		return false, fmt.Sprintf("no tester attempt follows report %s", id)
	})
}

func (v *statesVerdictStory) record(r *statesProof, verdict string) {
	var recorded struct {
		Result struct {
			ID string `json:"id"`
		} `json:"result"`
	}
	r.dispatch.user(http.MethodPost, "/api/v1/issues/"+r.pane.target.issue.key+"/results", map[string]string{
		"check": statesVerdictCheck, "verdict": verdict, "commit": r.pane.target.pull.head, "surface": "cli", "run": "check the tested change",
		"observed": "The check reported " + verdict + ".", "negative_control": "A broken change fails the check.",
	}, http.StatusCreated, &recorded)
	if recorded.Result.ID == "" {
		r.fail("record-result", "Dispatch named no result for the %s check", verdict)
	}
	v.result = recorded.Result.ID
	state, reason := "yes", ""
	if verdict != "pass" {
		state, reason = "no", "fail"
	}
	r.appWait("published-check", func() (bool, string) {
		view := readTypedPlan(r.t, v.client, r.pane.target.issue.key)
		for _, set := range view.Checks {
			if set.Head != r.pane.target.pull.head || !set.Current || set.Serial == 0 {
				continue
			}
			for _, check := range set.Checks {
				if check.ID == statesVerdictCheck && check.State == state && check.Reason == reason {
					return true, ""
				}
			}
		}
		return false, fmt.Sprintf("the checks at %s are %+v, want %s %s %q", r.pane.target.pull.head, view.Checks, statesVerdictCheck, state, reason)
	})
}

func (v *statesVerdictStory) retract(r *statesProof) {
	r.dispatch.user(http.MethodPost, "/api/v1/results/"+v.result+"/retract", map[string]string{"reason": "The check runs again."}, http.StatusCreated, nil)
	v.result = ""
}

func statesVerdictReceipt(text string) map[string]any {
	start, end := strings.Index(text, "{"), strings.LastIndex(text, "}")
	if start < 0 || end < start {
		return nil
	}
	var receipt map[string]any
	if json.Unmarshal([]byte(text[start:end+1]), &receipt) != nil {
		return nil
	}
	return receipt
}

func statesVerdictFields(receipt map[string]any) map[string]string {
	fields := map[string]string{}
	for _, key := range []string{"id", "issue", "run", "launch", "session", "status", "notice", "verdict", "summary"} {
		if value, found := receipt[key]; found {
			fields[key] = fmt.Sprint(value)
		}
	}
	return fields
}

func statesVerdictDiff(want, got map[string]string) string {
	wanted, _ := json.MarshalIndent(want, "", "  ")
	gotten, _ := json.MarshalIndent(got, "", "  ")
	have := strings.Split(string(gotten), "\n")
	had := strings.Split(string(wanted), "\n")
	var lines []string
	for _, line := range had {
		if !slices.Contains(have, line) {
			lines = append(lines, "- "+line)
		}
	}
	for _, line := range have {
		if !slices.Contains(had, line) {
			lines = append(lines, "+ "+line)
		}
	}
	return strings.Join(lines, "\n")
}
