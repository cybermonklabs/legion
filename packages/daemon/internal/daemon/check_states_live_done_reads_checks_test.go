//go:build e2e

package daemon

import (
	"bytes"
	"context"
	"encoding/json"
	"fmt"
	"io"
	"net/http"
	"net/http/httptest"
	"net/http/httputil"
	"net/url"
	"os"
	"path/filepath"
	"strings"
	"sync"
	"testing"
	"time"
)

const (
	statesDoneGroup      = "done-reads-checks"
	statesDoneOutage     = "done-reads-checks-github-outage"
	statesDoneNotPassing = "ISSUE_CHECKS_NOT_PASSING"
	statesDoneUnreadable = "ISSUE_CHECKS_UNREADABLE"
	statesDoneOther      = "check-states-other"
)

func init() {
	registerStatesStack(statesDoneOutage, func(r *statesProof) {
		r.github.settlementCheckRuns502Path = statesDoneCheckRunsPath()
	})
	registerStatesCase(statesCase{
		Name: statesDoneGroup, Order: 5, Bound: 10 * time.Minute, Project: "ACME", Repo: liveRepo,
		Stack: []string{statesDoneOutage}, Run: (*statesProof).doneReadsChecks,
	})
}

func statesDoneMergedHead() string { return headCommit(statesDoneGroup, "merged-72") }

func statesDoneCheckRunsPath() string {
	return "/repos/" + liveRepo + "/commits/" + statesDoneMergedHead() + "/check-runs"
}

type statesDoneRun struct {
	*statesProof
	cli           string
	person        statesDoneCaller
	session       statesDoneCaller
	other         statesDoneCaller
	front         *statesDoneFront
	parent        *statesIssue
	sibling       *statesIssue
	issue         *statesIssue
	merged        statesPull
	failID        string
	passID        string
}

type statesDoneCaller struct {
	name, session, token string
}

type statesDoneReply struct {
	status int
	body   []byte
}

// The CLI prints a refusal, not its HTTP envelope. Keep the real response status and body without
// changing the answer. Translate only P's local transport credential to the scratch server's
// trusted person header, as handoffDispatch.user does; the sessions present real personal tokens.
// The front never adds an actor to the request body.
type statesDoneFront struct {
	url     string
	mu      sync.Mutex
	replies []statesDoneReply
}

func startStatesDoneFront(t *testing.T, base, personToken string) *statesDoneFront {
	t.Helper()
	upstream, err := url.Parse(base)
	if err != nil {
		t.Fatal(err)
	}
	front := &statesDoneFront{}
	proxy := &httputil.ReverseProxy{
		Rewrite: func(req *httputil.ProxyRequest) {
			req.SetURL(upstream)
			req.Out.Header.Set("Accept-Encoding", "identity")
			if req.Out.Header.Get("Authorization") == "Bearer "+personToken {
				req.Out.Header.Del("Authorization")
				req.Out.Header.Set("X-Dispatch-User", handoffRecordsUser)
			}
		},
		ModifyResponse: func(res *http.Response) error {
			if res.Request.Method != http.MethodPost || !strings.HasSuffix(res.Request.URL.Path, "/status-change") {
				return nil
			}
			defer res.Body.Close()
			body, err := io.ReadAll(res.Body)
			if err != nil {
				return err
			}
			res.Body = io.NopCloser(bytes.NewReader(body))
			front.mu.Lock()
			front.replies = append(front.replies, statesDoneReply{status: res.StatusCode, body: body})
			front.mu.Unlock()
			return nil
		},
	}
	server := httptest.NewServer(proxy)
	t.Cleanup(server.Close)
	front.url = server.URL
	return front
}

func (r *statesProof) doneReadsChecks() {
	started := time.Now()
	fmt.Printf("== %s\n", statesDoneGroup)
	root := proofCheckoutRoot(r.t)
	if info, err := os.Stat(filepath.Join(root, "node_modules")); err != nil || !info.IsDir() {
		r.t.Fatalf("run bun install at %s before running %s", root, statesDoneGroup)
	}
	personToken := "check-states-person-" + randomSuffix(r.t)
	d := &statesDoneRun{statesProof: r, cli: dispatchCLI(root), front: startStatesDoneFront(r.t, r.dispatch.base, personToken),
		person: statesDoneCaller{name: "P", session: "done-person-shell", token: personToken}}
	d.session = statesDoneCaller{name: "S", session: "done-assignee-session", token: d.mint(handoffRecordsUser)}
	d.other = statesDoneCaller{name: "other", session: "done-other-session", token: d.mint(statesDoneOther)}
	// File these without the legion label or a seeded daemon run. The sibling must have a
	// lower issue number than the refusing child: closes visit the deepest issues first,
	// then use issue number to break ties within the project.
	d.parent = d.create("Parent whose children must pass")
	d.sibling = d.create("Sibling eligible to close before the refusing child")
	d.issue = d.create("Merged work whose checks must pass")
	failed := len(r.failed)
	for _, row := range []struct {
		name string
		run  func()
	}{
		{"failing-check", d.failingCheck},
		{"all-pass", d.allPass},
		{"no-merge", d.noMerge},
		{"edited", d.edited},
		{"after-merge", d.afterMerge},
		{"open-pr", d.openPR},
		{"no-state", d.noState},
		{"include-children", d.includeChildren},
	} {
		r.row(row.name, row.run)
	}
	if len(r.failed) != failed {
		fmt.Printf("FAIL %s: the rows %s failed\n", statesDoneGroup, strings.Join(r.failed[failed:], ", "))
		return
	}
	fmt.Printf("ok %s (%ds)\n", statesDoneGroup, int(time.Since(started).Seconds()))
}

func (d *statesDoneRun) mint(login string) string {
	req, err := http.NewRequest(http.MethodPost, d.dispatch.base+"/api/v1/me/agent-tokens", strings.NewReader(`{"name":"done-checks","scopes":["person"]}`))
	if err != nil {
		d.t.Fatal(err)
	}
	req.Header.Set("X-Dispatch-User", login)
	req.Header.Set("Content-Type", "application/json")
	status, body := d.dispatch.do(req)
	var reply struct {
		Token string `json:"token"`
	}
	if status != http.StatusCreated || json.Unmarshal(body, &reply) != nil || reply.Token == "" {
		d.t.Fatalf("mint personal token for %s: HTTP %d; expected a token", login, status)
	}
	return reply.Token
}

func (d *statesDoneRun) create(title string) *statesIssue {
	var created struct {
		Key      string `json:"key"`
		Assignee string `json:"assignee"`
	}
	d.dispatch.user(http.MethodPost, "/api/v1/issues", map[string]any{
		"project": d.cfg.Project, "title": title, "repo": liveRepo, "force": true, "assignee": handoffRecordsUser,
	}, http.StatusCreated, &created)
	if created.Key == "" || created.Assignee != handoffRecordsUser {
		d.t.Fatalf("Dispatch created %q as %q with assignee %q, want a key and %q", title, created.Key, created.Assignee, handoffRecordsUser)
	}
	d.dispatch.user(http.MethodPatch, "/api/v1/issues/"+created.Key, map[string]string{"status": "in_progress"}, http.StatusOK, nil)
	return &statesIssue{key: created.Key, title: title, branch: "legion/" + created.Key}
}

func (d *statesDoneRun) deliver(issue *statesIssue, pull statesPull, action, state string) {
	d.github.pull(pull)
	d.listener.post("pull_request", pullRequestHook(action, pull, ""))
	d.appWait("pull-delivery", func() (bool, string) {
		var storedState, storedHead, storedKey string
		err := d.dispatchDB.QueryRow(context.Background(), `select state, head_sha, coalesce(issue_key, '')
			from pull_request_heads where lower(repo) = $1 and number = $2`, liveRepo, pull.number).Scan(&storedState, &storedHead, &storedKey)
		return err == nil && storedState == state && storedHead == pull.head && (state == "closed" || storedKey == issue.key),
			fmt.Sprintf("#%d = %q %q %q (%v), want %s at %s for %s", pull.number, storedState, storedHead, storedKey, err, state, pull.head, issue.key)
	})
}

func statesDonePull(issue *statesIssue, number int, head, branch string) statesPull {
	return statesPull{number: number, repo: liveRepo, head: head, branch: branch,
		title: issue.key + ": " + issue.title, body: statesClaim(issue.key), updatedAt: time.Now().Add(-time.Minute)}
}

func (d *statesDoneRun) command(caller statesDoneCaller, args ...string) (string, int) {
	shell := cliShell{t: d.t, dir: d.t.TempDir(), session: caller.session, base: d.front.url, token: caller.token}
	out, code := shell.bun(nil, d.cli, args...)
	return string(out.stdout) + string(out.stderr), code
}

func (d *statesDoneRun) write(assertion string, args ...string) string {
	out, code := d.command(d.person, args...)
	if code != 0 {
		d.fail(assertion, "dispatch %s exited %d: %s", args[0], code, out)
	}
	return out
}

func (d *statesDoneRun) record(issue *statesIssue, check, verdict, head string) string {
	out := d.write("record-result", "result", "--issue", issue.key, "--check", check, "--verdict", verdict,
		"--commit", head, "--surface", "cli", "--run", "check "+check, "--observed", "observed "+verdict,
		"--negative-control", "a broken check fails")
	_, tail, _ := strings.Cut(out, "Result ")
	id, _, _ := strings.Cut(tail, ".")
	if len(id) != 36 {
		d.fail("record-result", "dispatch result did not print a result ID: %s", out)
	}
	return id
}

func statesDoneCheck(id, when, branch, job string) string {
	attributes := fmt.Sprintf(`#%s when=%q negative_control="a broken check fails"`, id, when)
	if job != "" {
		attributes += fmt.Sprintf(" ci_check=%q", job)
	} else {
		attributes += fmt.Sprintf(` surface="cli" run=%q`, "check "+id)
	}
	if branch != "" {
		attributes += fmt.Sprintf(" branches=%q", branch)
	}
	return fmt.Sprintf(":::check{%s}\nCheck %s passes at its compared head.\n:::\n\n", attributes, id)
}

func (d *statesDoneRun) k2() string {
	return statesDoneCheck("k2", "before_merge", d.issue.branch, "")
}

func (d *statesDoneRun) verification(issue *statesIssue, checks string) {
	d.dispatch.user(http.MethodPost, "/api/v1/issues/"+issue.key+"/artifacts",
		map[string]string{"name": "verification.md", "content": "# Verification\n\n" + checks}, http.StatusCreated, nil)
}

type statesDoneIssueStatus struct {
	Status   string  `json:"status"`
	ClosedAt *string `json:"closed_at"`
	LastSeq  int     `json:"last_seq"`
}

func (d *statesDoneRun) issueStatus(issue *statesIssue) statesDoneIssueStatus {
	var got statesDoneIssueStatus
	d.dispatch.agentGet("/api/v1/issues/"+issue.key, &got)
	return got
}

func (d *statesDoneRun) reset() {
	if d.issueStatus(d.issue).Status == "done" {
		d.dispatch.user(http.MethodPatch, "/api/v1/issues/"+d.issue.key, map[string]string{"status": "in_progress"}, http.StatusOK, nil)
	}
	d.requireStatus("open-before-close", d.issue, false)
}

func (d *statesDoneRun) requireStatus(assertion string, issue *statesIssue, closed bool) statesDoneIssueStatus {
	want := "in_progress"
	if closed {
		want = "done"
	}
	got := d.issueStatus(issue)
	if got.Status != want || (got.ClosedAt != nil) != closed {
		d.fail(assertion, "%s: status %q, closed_at set = %t; want %q, closed_at set = %t", issue.key, got.Status, got.ClosedAt != nil, want, closed)
	}
	return got
}

func (d *statesDoneRun) readCheck(issue *statesIssue, id, answer, reason string, number int, head string, merged bool) {
	results := d.appResults(issue)
	check, found := statesAppCheck(results, id)
	if !found || check.PassStands.Answer != answer {
		d.fail("results-before-close", "%s %s: pass_stands %+v, want answer %s", issue.key, id, check.PassStands, answer)
	}
	if number == 0 { // after_merge compares with the merge commit of the branch, not a PR subject.
		if check.PassStands.Reason != reason {
			d.fail("results-before-close", "%s %s: branch reason %q, want %q", issue.key, id, check.PassStands.Reason, reason)
		}
		for _, basis := range check.ComparedWith {
			if basis.Branch == "main" && basis.MergeCommit == head {
				return
			}
		}
		d.fail("results-before-close", "%s %s: bases %+v, want main at merge %s", issue.key, id, check.ComparedWith, head)
	}
	subjects := check.PassStands.Subjects
	if len(subjects) == 1 {
		subject := subjects[0]
		basis := subject.Basis
		if basis.PullRequest != nil && *basis.PullRequest == number && basis.Commit == head && basis.Merged == merged &&
			subject.Answer == answer && subject.Reason == reason {
			return
		}
	}
	d.fail("results-before-close", "%s %s: subjects %+v, want only #%d at %s (merged: %t) answering %s %q",
		issue.key, id, subjects, number, head, merged, answer, reason)
}

func (d *statesDoneRun) close(assertion string, issue *statesIssue, caller statesDoneCaller, include, dry bool, wantStatus int, wantCode string, wantText ...string) string {
	input := map[string]any{"status": "done", "include_children": include, "dry_run": dry}
	if caller.name != d.person.name {
		input["actor"] = map[string]string{"kind": "session", "id": caller.session}
	}
	body, err := json.Marshal(input)
	if err != nil {
		d.t.Fatal(err)
	}
	d.front.mu.Lock()
	d.front.replies = nil
	d.front.mu.Unlock()
	out, exit := d.command(caller, "api", "--method", "POST", "--path", "/api/v1/issues/"+issue.key+"/status-change", "--body", string(body))
	d.front.mu.Lock()
	replies := d.front.replies
	d.front.mu.Unlock()
	if len(replies) == 0 {
		d.fail(assertion, "%s's CLI sent no status-change request for %s, exit %d: %s", caller.name, issue.key, exit, out)
	}
	reply := replies[len(replies)-1]
	if reply.status != wantStatus || (exit == 0) != (wantCode == "") {
		d.fail(assertion, "%s closing %s (dry run: %t): HTTP %d, exit %d; want HTTP %d: %s\nCLI: %s",
			caller.name, issue.key, dry, reply.status, exit, wantStatus, reply.body, out)
	}
	d.note("%s closing %s (dry run: %t): HTTP %d, CLI exit %d", caller.name, issue.key, dry, reply.status, exit)
	if wantCode == "" {
		d.requireStatus(assertion, issue, true)
		return ""
	}
	var refusal struct {
		Code    string          `json:"code"`
		Error   string          `json:"error"`
		Changed json.RawMessage `json:"changed"`
	}
	if err := json.Unmarshal(reply.body, &refusal); err != nil || refusal.Code != wantCode || !bytes.Equal(refusal.Changed, []byte("[]")) {
		d.fail(assertion, "%s closing %s: want %s and changed [], got %s (%v)", caller.name, issue.key, wantCode, reply.body, err)
	}
	for _, text := range wantText {
		if !strings.Contains(refusal.Error, text) || !strings.Contains(out, text) {
			d.fail(assertion, "%s closing %s: expected %q in refusal and CLI output; got %q, CLI: %s", caller.name, issue.key, text, refusal.Error, out)
		}
	}
	d.requireStatus(assertion, issue, false)
	return refusal.Error
}

func (d *statesDoneRun) failingCheck() {
	checks := d.k2()
	want := []string{"k2 (no, fail)"}
	for n := 1; n <= 11; n++ {
		id := fmt.Sprintf("extra-%02d", n)
		checks += statesDoneCheck(id, "before_merge", d.issue.branch, "")
		if n <= 9 {
			want = append(want, id+" (no, no_result)")
		}
	}
	d.verification(d.issue, checks)
	pull := statesDonePull(d.issue, 72, statesDoneMergedHead(), d.issue.branch)
	d.deliver(d.issue, pull, "opened", "open")
	pull.updatedAt, pull.state, pull.merged = time.Now(), "closed", true
	pull.mergedAt, pull.mergeCommit = pull.updatedAt, pull.head // This merge lands the head itself.
	d.deliver(d.issue, pull, "closed", "merged")
	d.merged = pull
	d.failID = d.record(d.issue, "k2", "fail", pull.head)
	d.readCheck(d.issue, "k2", "no", "fail", 72, pull.head, true)
	want = append(want, "and 2 more", "dispatch results --issue "+d.issue.key, "remove from its Verification document")
	for _, caller := range []statesDoneCaller{d.person, d.session, d.other} {
		message := d.close("failing-check-refusal", d.issue, caller, false, false, http.StatusConflict, statesDoneNotPassing, want...)
		if strings.Contains(message, "extra-10") || strings.Contains(message, "extra-11") {
			d.fail("failing-check-refusal", "%s's refusal lists beyond the first ten checks: %s", caller.name, message)
		}
	}
}

func (d *statesDoneRun) allPass() {
	d.reset()
	check := statesDoneCheck("k6", "before_merge", d.issue.branch, "")
	d.verification(d.issue, d.k2()+check)
	d.write("retract-fail", "result", "--retract", d.failID, "--reason", "The corrected check now passes.")
	d.passID = d.record(d.issue, "k2", "pass", d.merged.head)
	d.readCheck(d.issue, "k2", "yes", "", 72, d.merged.head, true)
	d.record(d.issue, "k6", "pass", d.merged.head)
	d.readCheck(d.issue, "k6", "yes", "", 72, d.merged.head, true)
	d.close("all-pass-accepted", d.issue, d.person, false, false, http.StatusOK, "")
}

func (d *statesDoneRun) noMerge() {
	issue := d.create("Work with a failing check but no merged pull request")
	d.verification(issue, statesDoneCheck("unmerged", "before_merge", issue.branch, ""))
	pull := statesDonePull(issue, 75, issue.head("unmerged"), issue.branch)
	d.deliver(issue, pull, "opened", "open")
	d.record(issue, "unmerged", "fail", pull.head)
	d.readCheck(issue, "unmerged", "no", "fail", 75, pull.head, false)
	d.close("no-merge-accepted", issue, d.person, false, false, http.StatusOK, "")
}

func (d *statesDoneRun) edited() {
	d.reset()
	d.write("retract-pass", "result", "--retract", d.passID, "--reason", "The check no longer applies to this work.")
	d.record(d.issue, "k2", "fail", d.merged.head)
	d.readCheck(d.issue, "k2", "no", "fail", 72, d.merged.head, true)
	d.readCheck(d.issue, "k6", "yes", "", 72, d.merged.head, true)
	d.close("edited-before-removal", d.issue, d.person, false, false, http.StatusConflict, statesDoneNotPassing, "k2 (no, fail)")
	d.write("owner-removes-check", "doc-edit", "--issue", d.issue.key, "--artifact", "verification-md", "--ops-json", `[{"op":"delete","block":"k2"}]`)
	if _, found := statesAppCheck(d.appResults(d.issue), "k2"); found {
		d.fail("owner-removes-check", "%s still lists k2 after the edit", d.issue.key)
	}
	d.readCheck(d.issue, "k6", "yes", "", 72, d.merged.head, true)
	d.close("edited-accepted", d.issue, d.person, false, false, http.StatusOK, "")
}

func (d *statesDoneRun) afterMerge() {
	d.reset()
	d.verification(d.issue, statesDoneCheck("k9", "after_merge", "", ""))
	d.readCheck(d.issue, "k9", "no", "no_result", 0, d.merged.mergeCommit, true)
	d.close("after-merge-refusal", d.issue, d.person, false, false, http.StatusConflict, statesDoneNotPassing, "k9")
	d.record(d.issue, "k9", "pass", d.merged.mergeCommit)
	d.readCheck(d.issue, "k9", "yes", "", 0, d.merged.mergeCommit, true)
	d.close("after-merge-accepted", d.issue, d.person, false, false, http.StatusOK, "")
}

func (d *statesDoneRun) openPR() {
	d.reset()
	keep := statesDoneCheck("k6", "before_merge", d.issue.branch, "")
	d.verification(d.issue, keep+statesDoneCheck("k1", "before_merge", "", ""))
	d.record(d.issue, "k6", "pass", d.merged.head)
	pull := statesDonePull(d.issue, 74, d.issue.head("unnamed-open-74"), "done-checks/unnamed")
	d.deliver(d.issue, pull, "opened", "open")
	defer func() {
		pull.updatedAt, pull.state = time.Now(), "closed"
		d.deliver(d.issue, pull, "closed", "closed")
	}()
	d.readCheck(d.issue, "k6", "yes", "", 72, d.merged.head, true)
	d.readCheck(d.issue, "k1", "no", "no_result", 74, pull.head, false)
	message := d.close("open-pr-refusal", d.issue, d.person, false, false, http.StatusConflict, statesDoneNotPassing, "k1 (no, no_result)")
	if strings.Contains(message, "k6 (") {
		d.fail("open-pr-refusal", "the refusal named k6, which stands at the merged head: %s", message)
	}
	d.record(d.issue, "k1", "pass", pull.head)
	d.readCheck(d.issue, "k1", "yes", "", 74, pull.head, false)
	d.close("open-pr-accepted", d.issue, d.person, false, false, http.StatusOK, "")
}

func (d *statesDoneRun) noState() {
	d.reset()
	head := d.merged.head
	d.verification(d.issue, statesDoneCheck("missing", "before_merge", d.issue.branch, ""))
	d.readCheck(d.issue, "missing", "no", "no_result", 72, head, true)
	mark := time.Now()
	d.close("no-state-manual-refusal", d.issue, d.person, false, false, http.StatusConflict, statesDoneNotPassing, "missing (no, no_result)")
	d.noStateReads(mark, false)

	job := statesDoneCheck("job", "before_merge", d.issue.branch, "done-checks-ci")
	d.verification(d.issue, job)
	d.readCheck(d.issue, "job", "unknown", "read_failed", 72, head, true)
	mark = time.Now()
	d.close("no-state-unreadable-refusal", d.issue, d.person, false, false, http.StatusServiceUnavailable, statesDoneUnreadable,
		"job (unknown, read_failed)", "dispatch results --issue "+d.issue.key,
		"Retry the close", "remove from its Verification document")
	d.noStateReads(mark, true)

	manual := statesDoneCheck("failed", "before_merge", d.issue.branch, "")
	d.verification(d.issue, job+manual)
	d.record(d.issue, "failed", "fail", head)
	d.readCheck(d.issue, "job", "unknown", "read_failed", 72, head, true)
	d.readCheck(d.issue, "failed", "no", "fail", 72, head, true)
	mark = time.Now()
	d.close("no-state-mixed-refusal", d.issue, d.person, false, false, http.StatusConflict, statesDoneNotPassing,
		"job (unknown, read_failed)", "failed (no, fail)")
	d.noStateReads(mark, true)
}

func (d *statesDoneRun) noStateReads(mark time.Time, failed bool) {
	reads := d.github.since(mark)
	var closeReads []statesLoggedRequest
	for _, request := range reads {
		if request.maker == statesMakerSettlement || request.maker == statesMakerIntake {
			closeReads = append(closeReads, request)
		}
	}
	if !failed && len(closeReads) == 0 {
		return
	}
	if failed {
		for _, request := range closeReads {
			if request.method == http.MethodGet && request.path == statesDoneCheckRunsPath() && request.status == http.StatusBadGateway {
				d.note("the close read check runs of #%d and the stand-in answered 502", d.merged.number)
				return
			}
		}
	}
	d.fail("no-state-github-log", "expected a close check-runs read answered 502 = %t, got %s", failed, requestLines(closeReads))
}

func (d *statesDoneRun) includeChildren() {
	d.reset()
	d.verification(d.issue, d.k2())
	d.record(d.issue, "k2", "fail", d.merged.head)
	d.readCheck(d.issue, "k2", "no", "fail", 72, d.merged.head, true)
	d.dispatch.user(http.MethodPatch, "/api/v1/issues/"+d.issue.key, map[string]string{"parent": d.parent.key}, http.StatusOK, nil)
	d.dispatch.user(http.MethodPatch, "/api/v1/issues/"+d.sibling.key, map[string]string{"parent": d.parent.key}, http.StatusOK, nil)
	grandchild := d.create("Grandchild eligible to close before its parent")
	d.dispatch.user(http.MethodPatch, "/api/v1/issues/"+grandchild.key, map[string]string{"parent": d.issue.key}, http.StatusOK, nil)
	issues := []*statesIssue{grandchild, d.sibling, d.issue, d.parent}
	before := make([]int, len(issues))
	for i, issue := range issues {
		before[i] = d.requireStatus("include-children-setup", issue, false).LastSeq
		if before[i] <= 0 {
			d.fail("include-children-setup", "%s: missing last_seq in the issue read", issue.key)
		}
	}
	for _, attempt := range []struct {
		assertion string
		dry       bool
	}{
		{"include-children-dry-run", true},
		{"include-children-real", false},
	} {
		d.close(attempt.assertion, d.parent, d.person, true, attempt.dry, http.StatusConflict, statesDoneNotPassing,
			d.issue.key, "k2 (no, fail)")
		for i, issue := range issues {
			if after := d.requireStatus(attempt.assertion, issue, false).LastSeq; after != before[i] {
				d.fail(attempt.assertion, "%s: last_seq changed from %d to %d", issue.key, before[i], after)
			}
		}
	}
}
