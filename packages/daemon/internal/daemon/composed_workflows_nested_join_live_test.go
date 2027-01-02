//go:build e2e

package daemon

import (
	"encoding/json"
	"maps"
	"net/http"
	"testing"
	"time"

	"github.com/google/uuid"

	"github.com/sjawhar/envoy/dispatchwire/report"

	"github.com/sjawhar/legion/daemon/internal/claim"
	"github.com/sjawhar/legion/daemon/internal/testwait"
)

// composedNestedJoin runs a parent issue whose task f is bound to its existing child issue, whose
// task h needs f, and whose task g is independent. In the child, under the child's own team,
// independent tasks f1 and f2 start at once, and f3 joins both on the child's own pull request
// only after both inputs report.
// g runs while f waits. h waits through f3's protected merge until the child's verified close,
// and then starts in a worktree whose launch placement is the protected head that holds f3's
// joined head and both input changes. A second child works on all the while. No architect of the
// tree is sent a notice that asks nothing of it.
func composedNestedJoin(t *testing.T) {
	f := newComposedOutside(t, "nested-join")
	parent := f.issue(f.home, "Parent whose task runs in its child", "backlog", "")
	child := f.issue(f.home, "Child that joins two inputs", "backlog", parent.Key)
	sibling := f.issue(f.home, "Child that works on beside the join", "backlog", parent.Key)
	listener := f.deliveryListener()

	first := f.gitHome.Commit(t, "nested-f1", map[string]string{"f1.txt": "input of f1\n"}, "Produce f1")
	second := f.gitHome.Commit(t, "nested-f2", map[string]string{"f2.txt": "input of f2\n"}, "Produce f2")
	f.sourceGitHub("create the join branch at f1", http.MethodPost, "/git/refs", map[string]string{"ref": "refs/heads/nested-f3", "sha": first}, http.StatusCreated)
	var merged struct {
		SHA     string `json:"sha"`
		Parents []struct {
			SHA string `json:"sha"`
		} `json:"parents"`
	}
	f.sourceGitHubInto("join f2 into f1", http.MethodPost, "/merges", map[string]string{"head": "nested-f2", "base": "nested-f3"}, http.StatusCreated, &merged)
	if len(merged.Parents) != 2 || merged.Parents[0].SHA != first || merged.Parents[1].SHA != second {
		t.Fatalf("the join %s has parents %+v, want f1 %s then f2 %s", merged.SHA, merged.Parents, first, second)
	}
	joined := merged.SHA
	pull := f.openDeliveryPullAt(listener, child.Key, "nested-f3", "main", joined)

	local := composedTeam{rig: f.home}
	delegated := map[string]any{"id": "f", "role": "implementer", "child_issue": child.Key, "merges": false}
	waiting := composedOutsideTask("h", "f")
	waiting["workspace"] = "worktree"
	f.selectAs("parent-plan", local, parent.Key, uuid.NewString(),
		composedPlanBody("default", "", 0, delegated, waiting, composedOutsideTask("g")), http.StatusOK)
	join := composedTaskAs("f3", "joiner", "f1", "f2")
	join["merges"], join["repository"], join["pull_request"] = true, composedSourceRepo, pull.number
	check := composedTaskAs("f3-check", "tester", "f3")
	check["attests"] = []string{"f3"}
	review := composedTaskAs("inputs-review", "reviewer", "f3")
	review["attests"] = []string{"f1", "f2"}
	f.ownerPlan("child-plan", child.Key, f.document(child.Key, "f1", "f2", "f3", "f3-check", "inputs-review"), 1,
		composedOutsideTask("f1"), composedOutsideTask("f2"), join, check, review)
	f.ownerPlan("sibling-plan", sibling.Key, f.document(sibling.Key, "s"), 1, composedOutsideTask("s"))

	f.home.boot()
	f.admitWithApprovedSpec(f.home, parent)
	f.admitPlannedChild(f.home, child)
	f.admitPlannedChild(f.home, sibling)
	beside := f.worker(f.home, sibling.Key, claim.RoleImplementer)
	f.assertStart(beside, sibling.Key, f.workflow("sibling-start", sibling.Key).slot(t, "s"))
	independent := f.worker(f.home, parent.Key, claim.RoleImplementer)
	f.assertStart(independent, parent.Key, f.workflow("parent-independent-start", parent.Key).slot(t, "g"))

	one := f.worker(f.home, child.Key, claim.RoleImplementer)
	two := f.worker(f.home, child.Key, claim.RoleImplementer, one.start.Claim)
	atOnce := f.workflow("child-inputs-at-once", child.Key)
	inputs := map[string]composedWorker{}
	commits := map[string]string{"f1": first, "f2": second}
	for _, w := range []composedWorker{one, two} {
		for _, id := range []string{"f1", "f2"} {
			if slot := atOnce.slot(t, id); w.start.Attempt == slot.Attempt {
				f.assertStart(w, child.Key, slot)
				inputs[id] = w
			}
		}
	}
	if len(inputs) != 2 || one.start.Attempt == two.start.Attempt {
		t.Fatalf("the child's two first workers run %+v and %+v, want f1 and f2 at once", one.start, two.start)
	}
	childTeam, err := openOutboxStore(t, f.home.pool).TaskTeamRun(t.Context(), child.Key)
	if err != nil || childTeam == "" {
		t.Fatalf("UNKNOWN: the child's own task team: %q (%v)", childTeam, err)
	}
	parentTeam := f.workflow("parent-team", parent.Key).slot(t, "g").TeamRun
	for _, id := range []string{"f1", "f2"} {
		if slot := atOnce.slot(t, id); slot.TeamRun != childTeam || slot.TeamRun == parentTeam || inputs[id].start.TeamIssue != child.Key {
			t.Fatalf("%s runs under team %s for %s, want the child's own team %s, not the parent's %s", id, slot.TeamRun, inputs[id].start.TeamIssue, childTeam, parentTeam)
		}
	}
	if held := atOnce.slot(t, "f3"); held.Ready || held.Attempt != "" {
		t.Fatalf("the join started before both inputs reported: %+v", held)
	}
	var receipts []report.Receipt
	receipts = append(receipts, f.report(inputs["f1"], report.Facts{Summary: "Input f1 is ready", Commit: first, Body: `{}`}))
	if testwait.Holds(time.Second, testwait.Poll, func() bool {
		held := f.workflow("child-join-after-one-input", child.Key).slot(t, "f3")
		return held.Ready || held.Attempt != ""
	}) {
		t.Fatal("the join f3 started with only f1 reported; it must join both f1 and f2")
	}
	receipts = append(receipts, f.report(inputs["f2"], report.Facts{Summary: "Input f2 is ready", Commit: second, Body: `{}`}))

	joiner := f.worker(f.home, child.Key, claim.RoleImplementer, one.start.Claim, two.start.Claim)
	f.assertStart(joiner, child.Key, f.workflow("child-join-start", child.Key).slot(t, "f3"))
	receipts = append(receipts, f.report(joiner, report.Facts{Summary: "Joined f1 and f2", Commit: joined, PullRequest: pull.result(), Body: `{}`}))
	activateCILaneLongAgo(t, f.board.database)
	observedAt := time.Now().UTC().Format(time.RFC3339Nano)
	const suiteDelivery = "nested-join-completed-zero-run-suite"
	listener.postAs("check_suite", suiteDelivery, map[string]any{
		"action": "completed",
		"check_suite": map[string]any{
			"id": 9300, "head_sha": joined, "head_branch": pull.branch, "status": "completed",
			"conclusion": "success", "latest_check_runs_count": 0, "created_at": observedAt, "updated_at": observedAt,
			"app": map[string]any{"id": 42, "slug": "fixture-ci"}, "pull_requests": []map[string]int{{"number": pull.number}},
		},
		"repository":   map[string]any{"id": 81, "full_name": composedSourceRepo, "name": "source", "default_branch": "main", "owner": map[string]string{"login": "example-org"}},
		"installation": map[string]int{"id": 1}, "sender": map[string]string{"login": "fixture-ci[bot]", "type": "Bot"},
	})
	awaitCIApplied(t, f.board.database, []string{suiteDelivery})
	reviewer := f.worker(f.home, child.Key, claim.RoleReviewer)
	reviewing := f.workflow("child-inputs-review-start", child.Key)
	f.assertStart(reviewer, child.Key, reviewing.slot(t, "inputs-review"))
	if placement := composedLaunchPlacement(t, reviewing, reviewer); placement.Revision != joined {
		t.Fatalf("the review of f1 and f2 launched at %+v, want f3's joined head %s", placement, joined)
	}
	wantInputs := map[string]string{inputs["f1"].start.Attempt: first, inputs["f2"].start.Attempt: second}
	reported := make(map[string]string, len(wantInputs))
	var reviewAttempt report.TaskAttempt
	for _, raw := range reviewing.Attempts {
		var attempt report.TaskAttempt
		if err := json.Unmarshal(raw, &attempt); err != nil {
			t.Fatalf("could not read a child's attempt: %v", err)
		}
		if attempt.ID == reviewer.start.Attempt {
			reviewAttempt = attempt
		}
		if _, leaf := wantInputs[attempt.ID]; leaf && attempt.Report != nil {
			reported[attempt.ID] = attempt.Report.Commit
		}
	}
	attested := make(map[string]string, len(wantInputs))
	for _, input := range reviewAttempt.Inputs {
		if !input.Attests {
			continue
		}
		if _, duplicate := attested[input.Attempt]; duplicate {
			t.Fatalf("inputs-review attests %s more than once", input.Attempt)
		}
		attested[input.Attempt] = reported[input.Attempt]
	}
	if reviewAttempt.JoinedInputAttempt != joiner.start.Attempt || len(reviewAttempt.Launches) != 1 || !maps.Equal(attested, wantInputs) {
		t.Fatalf("inputs-review joined attempt %q with %d launches and attested revisions %v; want one launch at %s attesting %v",
			reviewAttempt.JoinedInputAttempt, len(reviewAttempt.Launches), attested, joiner.start.Attempt, wantInputs)
	}
	composedCapture(t, "nested-join-inputs-review.json", map[string]any{
		"review": reviewer.start.Attempt, "join": joined, "join_attempt": joiner.start.Attempt, "attested_revisions": attested,
	})
	receipts = append(receipts, f.report(reviewer, report.Facts{Summary: "Both inputs pass at the joined head", Verdict: "pass", Commit: joined, Body: `{}`}))
	checkStart, checked := f.passDeliveryCheck(pull, "f3-check")
	receipts = append(receipts, checked)

	f.assertChildWaiting("h-before-protected-merge", parent.Key, "h", child.Key)
	landed := f.landDeliveryPull(listener, "child-protected", pull, true)
	f.assertChildWaiting("h-after-protected-merge", parent.Key, "h", child.Key)
	if !testwait.Holds(30*time.Second, testwait.Poll, func() bool {
		return len(f.readClose("child-close-blockers", child.Key).Blockers) == 0
	}) {
		f.workflow("child-delivery-unknown", child.Key)
		t.Fatalf("UNKNOWN: Dispatch did not count f3's protected join as the child's delivery: %+v", f.readClose("child-close-blockers", child.Key))
	}
	evidence := f.verifyClose(composedTeam{rig: f.home, issue: child.Key})

	consumer := f.worker(f.home, parent.Key, claim.RoleImplementer, independent.start.Claim)
	resumed := f.workflow("h-after-verified-close", parent.Key)
	f.assertStart(consumer, parent.Key, resumed.slot(t, "h"))
	assertComposedChildInput(t, resumed, consumer, child.Key, evidence)
	placement := composedLaunchPlacement(t, resumed, consumer)
	if placement.Workspace != "worktree" || placement.Repository != composedSourceRepo || placement.Revision != landed.Merge {
		t.Fatalf("h launched at %+v, want a worktree of %s at the protected head %s that landed f3's join %s",
			placement, composedSourceRepo, landed.Merge, joined)
	}
	var compared struct {
		Status string `json:"status"`
	}
	f.sourceGitHubInto("compare f3's join with h's launch head", http.MethodGet, "/compare/"+joined+"..."+placement.Revision, nil, http.StatusOK, &compared)
	if compared.Status != "ahead" && compared.Status != "identical" {
		t.Fatalf("h's launch head %s does not hold f3's join %s: compare status %q", placement.Revision, joined, compared.Status)
	}
	for id, commit := range commits {
		file := id + ".txt"
		if got, want := f.sourceTreeBlob(placement.Revision, file), f.sourceTreeBlob(commit, file); got == "" || got != want {
			t.Fatalf("h's launch head %s holds %s as %q, want %s's change %q", placement.Revision, file, got, id, want)
		}
	}
	composedCapture(t, "nested-join-h-launch.json", map[string]any{
		"parent": parent.Key, "child": child.Key, "f1": first, "f2": second, "join": joined,
		"protected_head": landed.Merge, "h_placement": placement, "verified_close": evidence,
	})
	receipts = append(receipts, f.report(beside, report.Facts{Summary: "The other child's work is ready", Body: `{}`,
		Commit: f.gitHome.Commit(t, "nested-s", map[string]string{"s.txt": "work of s\n"}, "Produce s")}))
	architect := string(f.home.roleToken(parent.Key, claim.RoleArchitect))
	if !testwait.Holds(30*time.Second, testwait.Poll, func() bool { return f.architectMessages()[architect]["child-closed"] != 0 }) {
		t.Error("the parent's architect was not told that its child closed")
	}
	messages := f.architectMessages()
	composedCapture(t, "nested-join-architect-messages.json", messages)
	for architect, sent := range messages {
		for _, kind := range []string{"pr-merged", "carried-gate-opened", "child-status", "held", "worker-silent"} {
			if sent[kind] != 0 {
				t.Errorf("%s was sent %d %s, which ask nothing of it: %v", architect, sent[kind], kind, sent)
			}
		}
	}
	f.finish([]composedWorkerStart{independent.start, beside.start, one.start, two.start, joiner.start, reviewer.start, checkStart, consumer.start}, receipts)
}

// assertChildWaiting fails if task of issue has left its wait while child is still open. It reads
// the task first and the child after, so a child that closes in between fails nothing.
func (f *composedOutside) assertChildWaiting(label, issue, task, child string) {
	f.t.Helper()
	slot := f.workflow(label, issue).slot(f.t, task)
	if (slot.Ready || slot.Attempt != "") && f.readClose(label+"-child", child).State != "closed" {
		f.t.Fatalf("%s: %s/%s left its wait before the child's verified close: %+v", label, issue, task, slot)
	}
}

// sourceGitHub sends one request to the source repository's GitHub stand-in and fails unless it answers want.
func (f *composedOutside) sourceGitHub(label, method, path string, body any, want int) []byte {
	f.t.Helper()
	status, answer := dispatchAnswerWith(f.t, f.home.github, method, "/repos/"+composedSourceRepo+path, body, func(*http.Request) {})
	if status != want {
		f.t.Fatalf("%s: HTTP %d %s, want %d", label, status, answer, want)
	}
	return answer
}

func (f *composedOutside) sourceGitHubInto(label, method, path string, body any, want int, into any) {
	f.t.Helper()
	if answer := f.sourceGitHub(label, method, path, body, want); json.Unmarshal(answer, into) != nil {
		f.t.Fatalf("%s: undecodable answer %s", label, answer)
	}
}

// sourceTreeBlob answers the blob id of file in the tree of commit, or "" where the tree holds none.
func (f *composedOutside) sourceTreeBlob(commit, file string) string {
	f.t.Helper()
	var tree struct {
		Tree []struct {
			Path string `json:"path"`
			Type string `json:"type"`
			SHA  string `json:"sha"`
		} `json:"tree"`
	}
	f.sourceGitHubInto("read the tree of "+commit, http.MethodGet, "/git/trees/"+commit+"?recursive=1", nil, http.StatusOK, &tree)
	for _, entry := range tree.Tree {
		if entry.Path == file && entry.Type == "blob" {
			return entry.SHA
		}
	}
	return ""
}

// composedLaunchPlacement answers the placement Dispatch confirmed for the consumer's launch.
func composedLaunchPlacement(t *testing.T, view composedOutsideWorkflow, consumer composedWorker) report.Placement {
	t.Helper()
	for _, raw := range view.Attempts {
		var attempt struct {
			ID       string `json:"id"`
			Launches []struct {
				Number    uint64            `json:"number"`
				Placement *report.Placement `json:"placement"`
			} `json:"launches"`
		}
		if err := json.Unmarshal(raw, &attempt); err != nil {
			t.Fatal(err)
		}
		if attempt.ID != consumer.start.Attempt {
			continue
		}
		for _, launch := range attempt.Launches {
			if launch.Number == consumer.start.Launch && launch.Placement != nil {
				return *launch.Placement
			}
		}
	}
	t.Fatalf("UNKNOWN: Dispatch holds no confirmed placement for %s's launch %d of attempt %s", view.Issue, consumer.start.Launch, consumer.start.Attempt)
	return report.Placement{}
}
