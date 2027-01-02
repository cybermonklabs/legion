//go:build e2e

package daemon

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"maps"
	"net/http"
	"net/url"
	"slices"
	"strconv"
	"strings"
	"time"

	"github.com/google/uuid"
	"github.com/jackc/pgx/v5"

	"github.com/sjawhar/legion/daemon/internal/testwait"
)

// The case group approval-merge-groups: on acme/legion, a repository that keeps GitHub's merge
// queue, Dispatch writes a completed `Dispatch verification` run on each merge group commit from
// its members' decisions. Its document is scripts/e2e/docs/check-states/approval-merge-groups.md.
const (
	statesMergeGroupsGroup = "approval-merge-groups"
	statesGroupRepo        = "acme/legion"
	statesQueueBranch      = "gh-readonly-queue/main/"
	statesBootWatch        = 30 * time.Minute
	statesBootNear         = time.Minute
)

var statesMergeGroupsRows = []string{"queue-repository", "destroyed", "forged-queue-branch", "boot-recovery"}

func init() {
	registerStatesCase(statesCase{
		Name: statesMergeGroupsGroup, Order: 30, Bound: 55 * time.Minute, Project: "ACME", Repo: statesGroupRepo,
		Stack: []string{statesMergeWindowStack, statesWriterStack, statesMergeQueueStack},
		Run:   (*statesProof).approvalMergeGroups,
	})
}

// statesAcceptanceNamespace is the namespace of a person's acceptance id in Dispatch
// (workflowstore.AcceptanceNamespace): the version 5 uuid of "dispatch-acceptance" in the OID
// namespace.
var statesAcceptanceNamespace = uuid.MustParse("defc261e-1c99-5eb3-8b55-0df00d117e45")

// statesGroupNumbers numbers the members' pull requests, above the numbers the other window cases
// take.
var statesGroupNumbers = 900

// statesGroupRun drives the merge group rows on acme/legion. Each member is a pull request of an
// issue of its own that is not Legion's: its branch is not the issue's Legion branch, its body
// names the issue, and no daemon or task record names it. A member passes through Dispatch's real
// routes alone: the check results route records its results, and its assignee's acceptance is a
// step record the assignee writes through the steps route.
type statesGroupRun struct {
	*statesProof
	w       *rankWindow
	members map[string]*statesGroupMember
	ciRuns  int64
}

type statesGroupMember struct {
	label string
	issue *statesIssue
	p     *statesApplicablePull
	file  string
}

func (m *statesGroupMember) number() int  { return m.p.pull.number }
func (m *statesGroupMember) head() string { return m.p.pull.head }

func newStatesGroupRun(r *statesProof) *statesGroupRun {
	w := r.windows[statesGroupRepo]
	if w == nil {
		r.t.Fatalf("the merge group cases need the stack part %s", statesMergeWindowStack)
	}
	return &statesGroupRun{statesProof: r, w: w, members: map[string]*statesGroupMember{}, ciRuns: int64(statesGroupNumbers) * 1000}
}

func (r *statesProof) approvalMergeGroups() {
	started := time.Now()
	fmt.Printf("== %s\n", statesMergeGroupsGroup)
	g := newStatesGroupRun(r)
	failed := len(r.failed)
	rows := map[string]func(){
		"queue-repository":    g.queueRepository,
		"destroyed":           g.destroyed,
		"forged-queue-branch": g.forgedQueueBranch,
		"boot-recovery":       g.bootRecovery,
	}
	for _, name := range statesMergeGroupsRows {
		r.row(name, rows[name])
	}
	if len(r.failed) > failed {
		fmt.Printf("FAIL %s: the rows %s failed\n", statesMergeGroupsGroup, strings.Join(r.failed[failed:], ", "))
		return
	}
	fmt.Printf("ok %s (%ds)\n", statesMergeGroupsGroup, int(time.Since(started).Seconds()))
}

// statesManualCheck and statesJobCheck are the members' checks: a manual check whose result a
// person records, and a check the CI job `ci` proves.
func statesManualCheck() string { return statesDoneCheck("k1", "before_merge", "", "") }

func statesJobCheck() string { return statesDoneCheck("kci", "before_merge", "", statesWindowCIJob) }

// member files an issue with checks as its Verification document, opens its pull request on
// acme/legion, records each verdict at the head through the results route and the assignee's
// acceptance of the head through the steps route, and waits until Dispatch's verification decision
// of the pull request at its head is pass.
func (g *statesGroupRun) member(label, checks string, verdicts map[string]string, pass bool) *statesGroupMember {
	issue := g.createIssue("Merge group member " + label)
	status, answer := g.asUser(http.MethodPost, "/api/v1/issues/"+issue.key+"/artifacts",
		map[string]string{"name": "verification.md", "content": "# Verification\n\n" + checks})
	if status != http.StatusCreated {
		g.fail("member-verification", "post the Verification document of %s: %d %s", issue.key, status, answer)
	}
	statesGroupNumbers++
	number := statesGroupNumbers
	branch := "members/" + strings.ToLower(issue.key)
	file := branch + ".txt"
	head := g.w.commit(g.w.base, fmt.Sprintf("%s: member %s", issue.key, label), map[string]string{file: label + "\n"})
	pull := statesPull{number: number, repo: statesGroupRepo, head: head, branch: branch,
		title: issue.key + ": " + issue.title, body: statesClaim(issue.key), updatedAt: time.Now()}
	g.w.github.put(rankWindowPull{Number: number, Head: head, HeadRef: branch, BaseRef: "main", Title: pull.title, Body: pull.body, ApprovedAt: pull.updatedAt})
	g.github.pull(pull)
	m := &statesGroupMember{label: label, issue: issue, p: &statesApplicablePull{repo: statesGroupRepo, pull: pull}, file: file}
	g.pullEvent("opened", m)
	g.appWait("member-head", func() (bool, string) {
		var state, stored, key string
		err := g.dispatchDB.QueryRow(context.Background(), `select state, head_sha, coalesce(issue_key, '')
			from pull_request_heads where lower(repo) = lower($1) and number = $2`, statesGroupRepo, number).Scan(&state, &stored, &key)
		return err == nil && state == "open" && stored == head && key == issue.key,
			fmt.Sprintf("Dispatch stores #%d as %q at %q for %q (%v), want open at %.12s for %s", number, state, stored, key, err, head, issue.key)
	})
	checkIDs := make([]string, 0, len(verdicts))
	for check := range verdicts {
		checkIDs = append(checkIDs, check)
	}
	slices.Sort(checkIDs)
	for _, check := range checkIDs {
		g.recordResult(m, check, verdicts[check])
	}
	g.accept(m)
	g.awaitDecision(m, pass)
	g.members[label] = m
	g.note("member %s: #%d of %s at %.12s, %s through Dispatch's routes, decision pass=%t", label, number, issue.key, head, statesVerdictWords(checkIDs, verdicts), pass)
	return m
}

func statesVerdictWords(checks []string, verdicts map[string]string) string {
	words := make([]string, 0, len(checks)+1)
	for _, check := range checks {
		words = append(words, check+" "+verdicts[check])
	}
	return strings.Join(append(words, "accepted by the assignee"), ", ")
}

// repository is acme/legion's repository object in a delivery, with the id its stand-in answers
// GET /repos/acme/legion with. Dispatch records that id for the project's repository, and credits a
// pull request to an issue only for a repository id a project recorded, so a delivery that names
// the fixture's shared id (statesRepository) attributes no member to its issue.
func (g *statesGroupRun) repository() map[string]any {
	repository := statesRepository(statesGroupRepo)
	g.w.github.mu.Lock()
	repository["id"] = g.w.github.repoID
	g.w.github.mu.Unlock()
	return repository
}

// pullEvent posts a signed pull_request delivery of the member with action, in GitHub's envelope.
func (g *statesGroupRun) pullEvent(action string, m *statesGroupMember) {
	repository := g.repository()
	pull := statesPullObject(m.p.pull)
	pull["updated_at"] = time.Now().UTC().Format(time.RFC3339Nano)
	pull["base"] = map[string]any{"ref": "main", "repo": repository}
	pull["head"] = map[string]any{"ref": m.p.pull.branch, "sha": m.head(), "repo": repository}
	g.listener.post("pull_request", map[string]any{"action": action, "number": m.number(), "pull_request": pull,
		"repository": repository, "sender": map[string]any{"login": "check-states-author", "type": "User"}})
}

func (g *statesGroupRun) require(label string) *statesGroupMember {
	m := g.members[label]
	if m == nil {
		g.fail("members", "the member %s that queue-repository sets up does not exist, so this row has no pull request to queue", label)
	}
	return m
}

func (g *statesGroupRun) createIssue(title string) *statesIssue {
	var created struct {
		Key      string `json:"key"`
		Assignee string `json:"assignee"`
	}
	status, answer := g.asUser(http.MethodPost, "/api/v1/issues", map[string]any{
		"project": g.cfg.Project, "title": title, "repo": statesGroupRepo, "force": true, "assignee": handoffRecordsUser,
	})
	if status != http.StatusCreated || json.Unmarshal(answer, &created) != nil || created.Key == "" || created.Assignee != handoffRecordsUser {
		g.fail("member-issue", "create %q: %d %s, want 201 with a key and the assignee %s", title, status, answer, handoffRecordsUser)
	}
	if status, answer := g.asUser(http.MethodPatch, "/api/v1/issues/"+created.Key, map[string]string{"status": "in_progress"}); status != http.StatusOK {
		g.fail("member-issue", "start %s: %d %s", created.Key, status, answer)
	}
	return &statesIssue{key: created.Key, title: title}
}

// asUser sends a request as the person handoffRecordsUser, the members' assignee, through the
// sign-in header Dispatch's front sets, and answers the status and body.
func (g *statesGroupRun) asUser(method, path string, body any) (int, []byte) {
	encoded, err := json.Marshal(body)
	if err != nil {
		g.t.Fatal(err)
	}
	request, err := http.NewRequest(method, g.dispatch.base+path, bytes.NewReader(encoded))
	if err != nil {
		g.t.Fatal(err)
	}
	request.Header.Set("Content-Type", "application/json")
	request.Header.Set("X-Dispatch-User", handoffRecordsUser)
	return g.dispatch.do(request)
}

func (g *statesGroupRun) recordResult(m *statesGroupMember, check, verdict string) {
	status, answer := g.asUser(http.MethodPost, "/api/v1/issues/"+m.issue.key+"/results", map[string]any{
		"check": check, "verdict": verdict, "commit": m.head(), "surface": "cli", "run": "check " + check,
		"observed": "observed " + verdict, "negative_control": "a broken check fails",
	})
	if status != http.StatusCreated {
		g.fail("member-result", "record %s %s at %.12s of %s: %d %s", check, verdict, m.head(), m.issue.key, status, answer)
	}
}

// accept records the assignee's acceptance of the member's head: a step record of role acceptance
// and kind step that names the pull request and the head, under its acceptance id.
func (g *statesGroupRun) accept(m *statesGroupMember) {
	id := uuid.NewSHA1(statesAcceptanceNamespace, fmt.Appendf(nil, "%s/%s/%d/%s", m.issue.key, statesGroupRepo, m.number(), m.head())).String()
	now := time.Now().UTC().Format(time.RFC3339)
	status, answer := g.asUser(http.MethodPut, "/api/v2/issues/"+m.issue.key+"/steps/"+id, map[string]any{
		"task": "assignee-acceptance", "step": 1, "kind": "step", "role": "acceptance", "generation": 1,
		"started_at": now, "ended_at": now, "result": "passed",
		"repo": statesGroupRepo, "pull_request": m.number(), "end_commit": m.head(),
	})
	if status != http.StatusOK {
		g.fail("member-acceptance", "record the acceptance of #%d at %.12s on %s: %d %s", m.number(), m.head(), m.issue.key, status, answer)
	}
}

type statesVerificationRead struct {
	Head     string  `json:"head"`
	Issue    *string `json:"issue"`
	Revision int64   `json:"revision"`
	Pass     bool    `json:"pass"`
	LegionPR bool    `json:"legion_pr"`
	Missing  []struct {
		Kind   string `json:"kind"`
		Detail string `json:"detail"`
	} `json:"missing"`
}

// awaitDecision waits until GET /api/v2/verification decides the member at its head as pass.
func (g *statesGroupRun) awaitDecision(m *statesGroupMember, pass bool) {
	path := "/api/v2/verification?repo=" + url.QueryEscape(statesGroupRepo) + "&number=" + strconv.Itoa(m.number())
	g.appWait("member-decisions", func() (bool, string) {
		request, err := http.NewRequest(http.MethodGet, g.dispatch.base+path, nil)
		if err != nil {
			g.t.Fatal(err)
		}
		request.Header.Set("Authorization", "Bearer "+g.dispatch.token)
		status, answer := g.dispatch.do(request)
		var read statesVerificationRead
		if status != http.StatusOK || json.Unmarshal(answer, &read) != nil {
			return false, fmt.Sprintf("GET %s = %d %s", path, status, answer)
		}
		issue := ""
		if read.Issue != nil {
			issue = *read.Issue
		}
		return read.Head == m.head() && issue == m.issue.key && !read.LegionPR && read.Pass == pass,
			fmt.Sprintf("#%d is decided at %.12s for %q, legion_pr=%t, pass=%t (missing %v); want %.12s for %s, not Legion's, pass=%t",
				m.number(), read.Head, issue, read.LegionPR, read.Pass, read.Missing, m.head(), m.issue.key, pass)
	})
}

// groupCommit makes a merge group commit on main's base that merges the members' changes, and
// pushes it to the fixture origin.
func (g *statesGroupRun) groupCommit(label string, members ...*statesGroupMember) string {
	files := map[string]string{}
	numbers := make([]string, 0, len(members))
	for _, m := range members {
		files[m.file] = m.label + "\n"
		numbers = append(numbers, "#"+strconv.Itoa(m.number()))
	}
	return g.w.commit(g.w.base, fmt.Sprintf("merge group %s: %s", label, strings.Join(numbers, " ")), files)
}

func statesQueueEntry(position int, m *statesGroupMember, group string) rankQueueEntry {
	return rankQueueEntry{Group: group, Position: position, Number: m.number(), Head: m.head()}
}

func (g *statesGroupRun) queueRef(number int) string {
	return fmt.Sprintf("%spr-%d-%s", statesQueueBranch, number, g.w.base)
}

func (g *statesGroupRun) commitObject(sha, message string) map[string]any {
	person := map[string]any{"name": "GitHub", "email": "noreply@github.com"}
	return map[string]any{"id": sha, "tree_id": g.w.git.Run(g.w.work, "git", "rev-parse", sha+"^{tree}"), "message": message,
		"timestamp": time.Now().UTC().Format(time.RFC3339), "author": person, "committer": person}
}

// mergeGroupEvent posts a signed merge_group delivery for the group commit whose last entry is
// the pull request number, in GitHub's envelope, and answers the group's ref.
func (g *statesGroupRun) mergeGroupEvent(action, group string, number int, reason string) string {
	ref := "refs/heads/" + g.queueRef(number)
	body := map[string]any{"action": action, "merge_group": map[string]any{
		"head_sha": group, "head_ref": ref, "base_sha": g.w.base, "base_ref": "refs/heads/main",
		"head_commit": g.commitObject(group, fmt.Sprintf("Merge pull request #%d", number)),
	}, "repository": g.repository(), "sender": map[string]any{"login": "github-merge-queue[bot]", "type": "Bot"}}
	if reason != "" {
		body["reason"] = reason
	}
	g.listener.post("merge_group", body)
	return ref
}

// groupCI posts the CI job `ci`'s completed run at head, as a merge_group run on branch: its
// check run, workflow run and suite, with no pull request.
func (g *statesGroupRun) groupCI(head, branch, conclusion string) statesRun {
	g.ciRuns++
	now := time.Now()
	run := statesRun{id: g.ciRuns, name: statesWindowCIJob, status: "completed", conclusion: conclusion, startedAt: now, completedAt: now}
	repository := g.repository()
	sender := map[string]any{"login": "github-actions[bot]", "type": "Bot"}
	check := statesRunObject(head, run)
	job := fmt.Sprintf("https://github.com/%s/actions/runs/%d/job/%d", statesGroupRepo, run.workflowRunID(), run.id)
	check["html_url"], check["details_url"], check["pull_requests"] = job, job, []any{}
	check["check_suite"].(map[string]any)["created_at"] = now.UTC().Format(time.RFC3339)
	g.listener.post("check_run", map[string]any{"action": "completed", "check_run": check, "repository": repository, "sender": sender})
	workflow := statesWorkflowRunObject(head, branch, run)
	workflow["event"], workflow["repository"], workflow["head_repository"] = "merge_group", repository, repository
	workflow["html_url"] = fmt.Sprintf("https://github.com/%s/actions/runs/%d", statesGroupRepo, run.workflowRunID())
	g.listener.post("workflow_run", map[string]any{"action": "completed", "workflow_run": workflow, "repository": repository, "sender": sender})
	suite := statesSuiteObject(head, branch, run)
	suite["repository"] = repository
	g.listener.post("check_suite", map[string]any{"action": "completed", "check_suite": suite, "repository": repository, "sender": sender})
	return run
}

// groupRow reads how the window records a group commit.
func (g *statesGroupRun) groupRow(group string) (ref string, destroyed, held bool, err error) {
	err = g.dispatchDB.QueryRow(context.Background(), `select head_ref, destroyed_at is not null
		from merge_window_merge_groups where lower(repo) = lower($1) and head_sha = $2`, statesGroupRepo, group).Scan(&ref, &destroyed)
	if errors.Is(err, pgx.ErrNoRows) {
		return "", false, false, nil
	}
	return ref, destroyed, err == nil, err
}

func (g *statesGroupRun) groupWords(group string) string {
	ref, destroyed, held, err := g.groupRow(group)
	switch {
	case err != nil:
		return fmt.Sprintf("the window's record of %.12s could not be read: %v", group, err)
	case !held:
		return fmt.Sprintf("the window records no merge group %.12s", group)
	case destroyed:
		return fmt.Sprintf("the window records %.12s at %q, destroyed", group, ref)
	}
	return fmt.Sprintf("the window records %.12s at %q, live", group, ref)
}

func (g *statesGroupRun) awaitRecorded(group, ref string) {
	g.appWait("merge-group-recorded", func() (bool, string) {
		stored, destroyed, held, err := g.groupRow(group)
		return held && stored == ref && !destroyed, g.groupWords(group) + fmt.Sprintf(" (%v); want it live at %q", err, ref)
	})
}

func (g *statesGroupRun) writeWords(group string) string {
	writes := g.verificationWrites(statesGroupRepo, group)
	if len(writes) == 0 {
		return "the stand-in took no Dispatch verification write there"
	}
	words := make([]string, 0, len(writes))
	for _, write := range writes {
		words = append(words, fmt.Sprintf("%s run %d %s %q at %s", write.Method, write.ID, write.Conclusion, write.Title, write.At.Format(time.RFC3339Nano)))
	}
	return "the stand-in took: " + strings.Join(words, "; ")
}

// awaitGroupRun waits until GitHub's stand-in shows a completed `Dispatch verification` run at the
// group commit, and answers it.
func (g *statesGroupRun) awaitGroupRun(assertion, group string, within time.Duration) rankCheckRun {
	var run rankCheckRun
	if !testwait.Holds(within, 200*time.Millisecond, func() bool {
		var held bool
		run, held = g.verificationRun(statesGroupRepo, group)
		return held && run.Conclusion != ""
	}) {
		g.fail(assertion, "GitHub shows no completed %s run at the merge group commit %.12s within %s: %s; %s",
			statesVerificationCheck, group, within, g.groupWords(group), g.writeWords(group))
	}
	return run
}

func (g *statesGroupRun) requireRun(assertion string, run rankCheckRun, group, conclusion, title string) {
	want := conclusion
	if title != "" {
		want += fmt.Sprintf(" %q", title)
	}
	if run.Conclusion != conclusion || title != "" && run.Title != title {
		g.fail(assertion, "the %s run %d at %.12s is %s %q, want %s; %s", statesVerificationCheck, run.ID, group, run.Conclusion, run.Title,
			want, g.writeWords(group))
	}
}

func (g *statesGroupRun) requireNoWrite(assertion, group, why string) {
	if writes := g.verificationWrites(statesGroupRepo, group); len(writes) > 0 {
		g.fail(assertion, "%s, yet %s at %.12s", why, g.writeWords(group), group)
	}
}

// queueRepository: members A and B pass, D fails its manual check, and E lacks its CI job's pass at
// its head. The queue lists A, B and D; the group commit of A and B gets success and that of A, B
// and D failure naming D. Then D leaves the queue and E enters it after B: a `ci` success of the
// group commit proves nothing for E, whose group commit gets failure naming E.
func (g *statesGroupRun) queueRepository() {
	manual := statesManualCheck()
	a := g.member("A", manual, map[string]string{"k1": "pass"}, true)
	b := g.member("B", manual, map[string]string{"k1": "pass"}, true)
	d := g.member("D", manual, map[string]string{"k1": "fail"}, false)
	e := g.member("E", manual+statesJobCheck(), map[string]string{"k1": "pass"}, false)

	g1, g2, g3 := g.groupCommit("1", a), g.groupCommit("2", a, b), g.groupCommit("3", a, b, d)
	g.w.github.setQueue(statesQueueEntry(1, a, g1), statesQueueEntry(2, b, g2), statesQueueEntry(3, d, g3))
	for _, m := range []*statesGroupMember{a, b, d} {
		g.pullEvent("enqueued", m)
	}
	refs := map[string]string{}
	for _, group := range []struct {
		sha string
		m   *statesGroupMember
	}{{g1, a}, {g2, b}, {g3, d}} {
		refs[group.sha] = g.mergeGroupEvent("checks_requested", group.sha, group.m.number(), "")
	}
	g.note("queued #%d, #%d and #%d with the group commits %.12s, %.12s and %.12s; posted their enqueued and checks_requested deliveries",
		a.number(), b.number(), d.number(), g1, g2, g3)
	g.awaitRecorded(g2, refs[g2])
	g.awaitRecorded(g3, refs[g3])
	g.note("read back: %s; %s", g.groupWords(g2), g.groupWords(g3))

	run := g.awaitGroupRun("group-success", g2, statesWait)
	g.requireRun("group-success", run, g2, "success", "")
	g.note("read back: GitHub shows run %d at %.12s: success %q", run.ID, g2, run.Title)
	run = g.awaitGroupRun("group-failure", g3, statesWait)
	g.requireRun("group-failure", run, g3, "failure", fmt.Sprintf("#%d of this merge group does not pass", d.number()))
	g.note("read back: GitHub shows run %d at %.12s: failure %q", run.ID, g3, run.Title)

	g.pullEvent("dequeued", d)
	g.mergeGroupEvent("destroyed", g3, d.number(), "dequeued")
	g8 := g.groupCommit("8", a, b, e)
	g.w.github.setQueue(statesQueueEntry(1, a, g1), statesQueueEntry(2, b, g2), statesQueueEntry(3, e, g8))
	g.pullEvent("enqueued", e)
	ref := g.mergeGroupEvent("checks_requested", g8, e.number(), "")
	ci := g.groupCI(g8, strings.TrimPrefix(ref, "refs/heads/"), "success")
	g.note("dequeued #%d and destroyed %.12s; queued #%d after #%d with the group commit %.12s, whose merge_group run %d of %s succeeded; no producer for merge groups is configured",
		d.number(), g3, e.number(), b.number(), g8, ci.id, statesWindowCIJob)
	run = g.awaitGroupRun("no-producer", g8, statesWait)
	g.requireRun("no-producer", run, g8, "failure", fmt.Sprintf("#%d of this merge group does not pass", e.number()))
	g.note("read back: GitHub shows run %d at %.12s: failure %q", run.ID, g8, run.Title)
}

// destroyed: a group commit GitHub destroyed before a queue read lists it, as a read answered from
// before the destroy does, gets no write; the next group commit of the same read is the witness
// that the read was taken and decided.
func (g *statesGroupRun) destroyed() {
	a, b := g.require("A"), g.require("B")
	g4, g5 := g.groupCommit("4", a), g.groupCommit("5", a, b)
	g.mergeGroupEvent("checks_requested", g4, a.number(), "")
	g.mergeGroupEvent("destroyed", g4, a.number(), "dequeued")
	g.appWait("destroyed-recorded", func() (bool, string) {
		_, destroyed, held, _ := g.groupRow(g4)
		return held && destroyed, g.groupWords(g4) + "; want it destroyed"
	})
	g.note("posted checks_requested and destroyed for %.12s; read back: %s", g4, g.groupWords(g4))
	g.w.github.setQueue(statesQueueEntry(1, a, g4), statesQueueEntry(2, b, g5))
	g.mergeGroupEvent("checks_requested", g5, b.number(), "")
	g.pullEvent("enqueued", b)
	g.note("the queue lists #%d in %.12s and #%d in %.12s; posted checks_requested for %.12s and #%d's enqueued delivery", a.number(), g4, b.number(), g5, g5, b.number())
	run := g.awaitGroupRun("witness-group-run", g5, statesWait)
	g.requireRun("witness-group-run", run, g5, "success", "")
	time.Sleep(statesHold)
	g.requireNoWrite("destroyed-no-write", g4, fmt.Sprintf("%.12s was destroyed before a queue read listed it", g4))
	g.note("read back: run %d at the witness %.12s is success; %s at %.12s %s later: %s", run.ID, g5, statesVerificationCheck, g4, statesHold, g.writeWords(g4))
}

// forgedQueueBranch: a pushed gh-readonly-queue/ branch whose commit no queue entry lists gets no
// write, though its push and a merge_group CI run at its commit are delivered and the branch
// listings name it; a later group commit is the witness.
func (g *statesGroupRun) forgedQueueBranch() {
	a, b := g.require("A"), g.require("B")
	branch := g.queueRef(a.number())
	forged := g.groupCommit("forged", a)
	g.w.git.Run(g.w.work, "git", "push", "--quiet", "origin", forged+":refs/heads/"+branch)
	g.w.github.setBranch(branch, forged)
	g.listener.post("push", map[string]any{
		"ref": "refs/heads/" + branch, "before": strings.Repeat("0", 40), "after": forged,
		"created": true, "deleted": false, "forced": false, "base_ref": nil, "commits": []any{},
		"head_commit": g.commitObject(forged, fmt.Sprintf("Merge pull request #%d", a.number())),
		"repository":  g.repository(), "pusher": map[string]any{"name": "check-states-author"},
		"sender": map[string]any{"login": "check-states-author", "type": "User"},
	})
	ci := g.groupCI(forged, branch, "success")
	g.note("pushed %s at %.12s with no queue entry; posted its push delivery and the merge_group run %d of %s there", branch, forged, ci.id, statesWindowCIJob)

	g9, g10 := g.groupCommit("9", a), g.groupCommit("10", a, b)
	g.w.github.setQueue(statesQueueEntry(1, a, g9), statesQueueEntry(2, b, g10))
	g.mergeGroupEvent("checks_requested", g9, a.number(), "")
	g.mergeGroupEvent("checks_requested", g10, b.number(), "")
	g.pullEvent("enqueued", b)
	run := g.awaitGroupRun("witness-group-run", g10, statesWait)
	g.requireRun("witness-group-run", run, g10, "success", "")
	time.Sleep(statesHold)
	g.requireNoWrite("forged-no-write", forged, fmt.Sprintf("no queue entry lists %.12s", forged))
	g.note("read back: run %d at the witness %.12s is success; at %.12s %s later: %s; %s", run.ID, g10, forged, statesHold, g.writeWords(forged), g.groupWords(forged))
}

// statesPeriodStart is the start of the epoch-aligned period that holds at, as the duty loop's
// periodBoundary computes it.
func statesPeriodStart(at time.Time, period time.Duration) time.Time {
	ns := at.UnixNano()
	return time.Unix(0, ns-ns%period.Nanoseconds())
}

// statesBootBound is how soon after Dispatch's start the start pass's read of the merge queue must
// recover a group: less than one period of the window reconcile, so its next pass cannot.
const statesBootBound = 3 * time.Minute

// periodServed reports whether duty_passes holds the window reconcile's period that holds at as
// served, as duty.PeriodServed reads it.
func (g *statesGroupRun) periodServed(at time.Time) (bool, error) {
	var served bool
	err := g.dispatchDB.QueryRow(context.Background(), `select exists (select 1 from duty_passes
		where (lease = 'merge-window-reconcile' or lease like 'merge-window-reconcile/%') and period_ns = $1 and boundary >= $2)`,
		statesWindowPeriod.Nanoseconds(), statesPeriodStart(at, statesWindowPeriod)).Scan(&served)
	return served, err
}

// bootRecovery: with no delivery, the window reconcile's pass at Dispatch's start reads the paged
// merge queue, finds the group commit of two passing members on its second page, and Dispatch
// writes success there within statesBootBound, before the reconcile's next pass could; then, with
// no event for 30 minutes, Dispatch sends GitHub no merge queue read but the window reconcile's.
func (g *statesGroupRun) bootRecovery() {
	manual := statesManualCheck()
	h1 := g.member("H1", manual, map[string]string{"k1": "pass"}, true)
	h2 := g.member("H2", manual, map[string]string{"k1": "pass"}, true)
	gb1, gb2 := g.groupCommit("boot-1", h1), g.groupCommit("boot-2", h1, h2)

	g.dispatch.stop()
	g.w.github.setQueue(statesQueueEntry(1, h1, gb1), statesQueueEntry(2, h2, gb2))
	if _, err := g.dispatchDB.Exec(context.Background(),
		`delete from duty_passes where lease = 'merge-window-reconcile' or lease like 'merge-window-reconcile/%'`); err != nil {
		g.t.Fatalf("clear the window reconcile's served period: %v", err)
	}
	var owed int
	if err := g.dispatchDB.QueryRow(context.Background(),
		`select count(*) from pull_request_window_facts where queue_request is not null`).Scan(&owed); err != nil || owed != 0 {
		g.fail("boot-queue-unrequested", "%d pull requests wait for a queue read (%v), so a refresh at the start would read the queue", owed, err)
	}
	if _, _, held, err := g.groupRow(gb2); err != nil || held {
		g.fail("boot-queue-unrequested", "%s (%v), want no record of it before the start", g.groupWords(gb2), err)
	}
	started := time.Now()
	if served, err := g.periodServed(started); err != nil || served {
		g.fail("boot-period-unserved", "duty_passes holds the window reconcile's period that holds %s as served=%t (%v), so no pass runs at the start",
			started.Format(time.RFC3339), served, err)
	}
	g.note("stopped Dispatch; the queue now lists #%d in %.12s and #%d in %.12s, one entry a page; no delivery names them, no queue read is owed, and the window reconcile's period at %s is not served",
		h1.number(), gb1, h2.number(), gb2, started.Format(time.RFC3339))
	g.dispatch.start()
	run := g.awaitGroupRun("boot-group-run", gb2, max(statesBootBound-time.Since(started), time.Second))
	g.requireRun("boot-group-run", run, gb2, "success", "")
	early := g.awaitGroupRun("boot-group-run", gb1, statesHold)
	g.requireRun("boot-group-run", early, gb1, "success", "")
	written := time.Now()
	if writes := g.verificationWrites(statesGroupRepo, gb2); len(writes) > 0 {
		written = writes[0].At
	}
	reads := g.w.github.readsBetween(started, written)
	g.note("read back: %s after the start GitHub shows run %d at %.12s and run %d at %.12s, both success; before the write the stand-in answered %s",
		written.Sub(started).Round(time.Millisecond), run.ID, gb2, early.ID, gb1, statesReadWords(reads))
	end := written.Add(statesBootWatch)
	g.note("watching Dispatch's reads of GitHub from %s to %s, with no delivery", written.Format(time.RFC3339), end.Format(time.RFC3339))
	for time.Now().Before(end.Add(statesBootNear)) {
		time.Sleep(min(5*time.Minute, time.Until(end.Add(statesBootNear))+time.Second))
		g.note("%s of the watch passed", time.Since(written).Round(time.Second))
	}
	var stray []string
	for _, repo := range slices.Sorted(maps.Keys(g.windows)) {
		reads := g.windows[repo].github.readsBetween(written.Add(-statesBootNear), end.Add(statesBootNear))
		queue, partners, outside := statesQueueReadsApart(reads, written, end)
		g.note("%s: %d first-page merge queue reads, %d branch rules reads and readiness censuses; %s", repo, queue, partners, statesReadWords(reads))
		if len(outside) > 0 || queue > partners {
			stray = append(stray, fmt.Sprintf("%s: %d first-page queue reads and %d reads of the reconcile; reads with no reconcile read within %s: %s",
				repo, queue, partners, statesBootNear, statesReadWords(outside)))
		}
	}
	if len(stray) > 0 {
		g.fail("no-queue-reads", "in the %s after the write Dispatch read the merge queue apart from the window reconcile: %s", statesBootWatch, strings.Join(stray, "; "))
	}
}

// statesWindowPeriod is the window reconcile's pass period when Dispatch sets none
// (delivery.WindowReconcileInterval).
const statesWindowPeriod = 5 * time.Minute

// statesQueueReadsApart counts the first-page merge queue reads from from to to and the reads of
// the window reconcile's passes and readiness sweeps (a branch rules read or a readiness census)
// within statesBootNear of that span, and answers each first-page queue read with no such read within
// statesBootNear of it. Each pass reads the queue and then the branch rules; each sweep reads the
// queue and then the census.
func statesQueueReadsApart(reads []rankWindowRead, from, to time.Time) (queue, partners int, outside []rankWindowRead) {
	var near []time.Time
	for _, read := range reads {
		if read.Kind == rankReadRules || read.Kind == rankReadCensus {
			near = append(near, read.At)
		}
	}
	partners = len(near)
	for _, read := range reads {
		if read.Kind != rankReadQueue || read.Cursor != "" || read.At.Before(from) || read.At.After(to) {
			continue
		}
		queue++
		if !slices.ContainsFunc(near, func(at time.Time) bool { return at.Sub(read.At).Abs() <= statesBootNear }) {
			outside = append(outside, read)
		}
	}
	return queue, partners, outside
}

func statesReadWords(reads []rankWindowRead) string {
	if len(reads) == 0 {
		return "no read of the merge queue, branch rules or readiness census"
	}
	words := make([]string, 0, len(reads))
	for _, read := range reads {
		word := read.At.UTC().Format("15:04:05.000") + " " + read.Kind
		if read.Cursor != "" {
			word += " after " + read.Cursor
		}
		words = append(words, word)
	}
	return strings.Join(words, ", ")
}
