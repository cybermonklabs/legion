package api

import (
	"context"
	"fmt"
	"net/http"
	"sync"
	"sync/atomic"
	"testing"

	"github.com/sjawhar/envoy/internal/dispatch/model"
	"github.com/sjawhar/envoy/internal/dispatch/store"
)

// A status controller closes a group of two issues, and the first write's confirmation finds its
// issue changed: a pass was recorded and its spec has an edit not yet settled. In that
// confirmation the project's status controller is unbound, so the write's retry must check the
// caller's authority before it reads the checks again or settles a document: the close answers
// 403 STATUS_WRITE_NOT_PERMITTED, the spec keeps its versions and no issue or event changes.
func TestAGroupClosesRetryChecksTheCallersAuthorityBeforeItReadsOrSettlesAgain(t *testing.T) {
	t.Parallel()
	rig := childStatusRigOn(t, resultsGitHubOptions(t, map[string]bool{closeCheckRepo: true}, nil, "main", closeRequestDiverged))
	setDefaultRepository(t, rig.handler, brokerTestProject, closeCheckRepo)
	root := rig.issue(t, []string{"legion"}, "", "in_progress")
	child := rig.issue(t, nil, root, "todo")
	grandchild := rig.personIssue(t, map[string]any{"parent": child, "spec": "Context\n"})
	closeCheckDocument(t, rig.handler, grandchild.Key, ciCheckBlock("k1", ciCheckOrdinary))
	head := closeCheckStoredMerge(t, rig.database, grandchild.Key)
	pass := resultBody("k1", "pass", head, nil)
	delete(pass, "role")
	requireTaken(t, "record a person's pass", recordResult(t, rig.handler, grandchild.Key, pass), http.StatusCreated)
	controller := rig.provenSession(t, childStatusController)

	var mu sync.Mutex
	confirmed := map[string]int{}
	var before []childStatusSnapshot
	versions := 0
	rig.served.closeConfirming = func(_ context.Context, key string) func() {
		mu.Lock()
		confirmed[key]++
		n := confirmed[key]
		mu.Unlock()
		switch {
		case key == child && n == 1:
			requireTaken(t, "record another pass", recordResult(t, rig.handler, grandchild.Key, pass), http.StatusCreated)
			if _, err := replaceDocumentText(rig.database, rig.served.deps.Docs, grandchild.PrimaryArtifactID,
				"Context\n\nAn edit made after the group was read.\n", model.Actor{Kind: "user", ID: brokerTestPerson}); err != nil {
				t.Errorf("edit the grandchild's spec: %v", err)
			}
		case key == grandchild.Key && n == 2:
			seedExec(t, rig.database, "unbind the project's status controller", `
				update project_controllers set status_session = null where project_key = $1
			`, brokerTestProject)
			before = childStatusSnapshotOf(t, rig, root, child, grandchild.Key)
			versions = uploadedVersionCount(t, rig.database, grandchild.PrimaryArtifactID)
		}
		return nil
	}

	answer := controller.send(t, http.MethodPost, legionStatusChangePath(child), map[string]any{"status": "done", "include_children": true})
	if before == nil {
		t.Fatalf("the group close never reached its first write's confirmation: status=%d body=%s", answer.Code, answer.Body.String())
	}
	requireRefused(t, answer, http.StatusForbidden, "STATUS_WRITE_NOT_PERMITTED")
	requireChildStatusUnchanged(t, rig, before, root, child, grandchild.Key)
	if after := uploadedVersionCount(t, rig.database, grandchild.PrimaryArtifactID); after != versions {
		t.Errorf("the refused retry left the grandchild's spec %d versions, want %d: it settled the pending edit", after, versions)
	}
}

// A status controller closes a group whose first write is an issue outside any Legion tree, which
// needs no authority to close, beside a Legion child the parent status rule protects. The first
// write's confirmation finds its issue changed and the stored answer that its older pass is off
// main expired, so its read again asks GitHub and stores that branch answer, and the group confirms
// the child again, which has changed too. In that confirmation the project's status controller is
// unbound: before the group reads the child again it checks the caller's authority for the child,
// so the close answers 403 STATUS_WRITE_NOT_PERMITTED, nothing is written, and the child's branch
// answer, the stored heads and the child's spec are as they were.
func TestAGroupClosesRetryChecksTheCallersAuthorityForEachIssueItReadsAgain(t *testing.T) {
	t.Parallel()
	const (
		firstMerge = "6a1a1a1a1a1a1a1a1a1a1a1a1a1a1a1a1a1a1a1a"
		firstOld   = "6a2a2a2a2a2a2a2a2a2a2a2a2a2a2a2a2a2a2a2a"
		childMerge = "6a3a3a3a3a3a3a3a3a3a3a3a3a3a3a3a3a3a3a3a"
		childOld   = "6a4a4a4a4a4a4a4a4a4a4a4a4a4a4a4a4a4a4a4a"
	)
	rig := childStatusRigOn(t, resultsGitHubOptions(t, map[string]bool{closeCheckRepo: true}, nil, "main", closeRequestDiverged))
	setDefaultRepository(t, rig.handler, brokerTestProject, closeCheckRepo)
	named := rig.issue(t, nil, "", "todo")
	middle := rig.issue(t, nil, named, "todo")
	first := rig.issue(t, nil, middle, "todo")
	child := rig.personIssue(t, map[string]any{"parent": named, "labels": []string{"legion"}, "spec": "Context\n"})
	retracted := map[string]string{}
	for _, member := range []struct {
		key, merge, old string
		number          int
	}{{first, firstMerge, firstOld, 81}, {child.Key, childMerge, childOld, 82}} {
		closeCheckDocument(t, rig.handler, member.key, ciCheckBlock("k1", `when="after_merge"`))
		writeKnownMergeOnBase(t, rig.database, closeCheckRepo, member.number, member.merge, member.key, "main", member.merge)
		writeBranchAnswer(t, rig.database, closeCheckRepo, "main", member.merge, true)
		writeBranchAnswer(t, rig.database, closeCheckRepo, "main", member.old, false)
		recordPersonResult(t, rig.handler, member.key, "k1", "pass", member.old)
		retracted[member.key] = recordPersonResult(t, rig.handler, member.key, "k1", "pass", member.merge)
		recordPersonResult(t, rig.handler, member.key, "k1", "pass", member.merge)
	}
	childBranchAnswer := func() string {
		t.Helper()
		var row string
		if err := rig.database.Pool.QueryRow(t.Context(), `
			select coalesce(string_agg(format('%s %s %s %s', repo, branch, on_branch, checked_at), ';'), '') from branch_commits where sha = $1
		`, childOld).Scan(&row); err != nil {
			t.Fatalf("read the child's stored branch answer: %v", err)
		}
		return row
	}
	storedHeads := func() string {
		t.Helper()
		var heads string
		if err := rig.database.Pool.QueryRow(t.Context(), `
			select coalesce(string_agg(format('%s#%s %s %s %s', repo, number, head_sha, state, issue_key), ';' order by repo, number), '') from pull_request_heads
		`).Scan(&heads); err != nil {
			t.Fatalf("read the stored heads: %v", err)
		}
		return heads
	}
	controller := rig.provenSession(t, childStatusController)

	var mu sync.Mutex
	confirmed := map[string]int{}
	var before []childStatusSnapshot
	var branchBefore, headsBefore string
	versions := 0
	rig.served.closeConfirming = func(_ context.Context, key string) func() {
		mu.Lock()
		confirmed[key]++
		n := confirmed[key]
		mu.Unlock()
		if key != first || n != 2 {
			return nil
		}
		seedExec(t, rig.database, "unbind the project's status controller", `
			update project_controllers set status_session = null where project_key = $1
		`, brokerTestProject)
		seedExec(t, rig.database, "the stored answers that the older passes are off main expire", `
			update branch_commits set checked_at = now() - interval '1 hour' where repo = $1 and branch = 'main' and sha = any($2)
		`, closeCheckRepo, []string{firstOld, childOld})
		seedExec(t, rig.database, "another request retracts a pass of each issue", `
			insert into check_result_retractions (result_id, reason, actor)
			select id, 'Another request retracts it.', '{"kind":"user","id":"alice"}' from check_results where id::text = any($1)
		`, []string{retracted[first], retracted[child.Key]})
		before = childStatusSnapshotOf(t, rig, named, middle, first, child.Key)
		branchBefore, headsBefore = childBranchAnswer(), storedHeads()
		versions = uploadedVersionCount(t, rig.database, child.PrimaryArtifactID)
		return nil
	}

	answer := controller.send(t, http.MethodPost, legionStatusChangePath(named), map[string]any{"status": "done", "include_children": true})
	if before == nil {
		t.Fatalf("the group close never reached its first write's confirmation: status=%d body=%s", answer.Code, answer.Body.String())
	}
	requireRefused(t, answer, http.StatusForbidden, "STATUS_WRITE_NOT_PERMITTED")
	mu.Lock()
	childConfirmed := confirmed[child.Key]
	mu.Unlock()
	if childConfirmed < 2 {
		t.Errorf("the group confirmed the child %d times, want it confirmed again after the first issue's read again", childConfirmed)
	}
	requireChildStatusUnchanged(t, rig, before, named, middle, first, child.Key)
	if after := childBranchAnswer(); after != branchBefore {
		t.Errorf("the refused close changed the child's stored branch answer from %q to %q: it read the child again before checking the caller", branchBefore, after)
	}
	if after := storedHeads(); after != headsBefore {
		t.Errorf("the refused close changed the stored heads from %q to %q", headsBefore, after)
	}
	if after := uploadedVersionCount(t, rig.database, child.PrimaryArtifactID); after != versions {
		t.Errorf("the refused close left the child's spec %d versions, want %d", after, versions)
	}
}

func recordPersonResult(t *testing.T, handler http.Handler, issue, check, verdict, commit string) string {
	t.Helper()
	body := resultBody(check, verdict, commit, nil)
	delete(body, "role")
	recorded := recordResult(t, handler, issue, body)
	requireTaken(t, "record a person's "+verdict+" of "+check, recorded, http.StatusCreated)
	return decodeBody[struct {
		Result struct {
			ID string `json:"id"`
		} `json:"result"`
	}](t, recorded).Result.ID
}

// A status change closes a grandchild, a child and its parent, in that order. The child's check
// has a failure at a commit of the linked acme/tools beside its own pass there, and acme/tools'
// main does not hold that commit, so the check passes. Once the child is confirmed, that branch
// row turns, and the parent's confirmation finds a new pass: the parent is read again, asks GitHub
// whether the commit holds the linked merge, and stores that it does. That hold is the only fact
// the parent's read stores (every branch row it reads is stored before the close), and it places
// the child's failure, so the group confirms every issue again before its first write and refuses
// the child with nothing written.
func TestAGroupCloseConfirmsEveryIssueAgainAfterAReadStoresAHold(t *testing.T) {
	t.Parallel()
	const (
		childHead   = "9d1d1d1d1d1d1d1d1d1d1d1d1d1d1d1d1d1d1d1d"
		childMerge  = "9d2d2d2d2d2d2d2d2d2d2d2d2d2d2d2d2d2d2d2d"
		parentHead  = "9d3d3d3d3d3d3d3d3d3d3d3d3d3d3d3d3d3d3d3d"
		parentMerge = "9d4d4d4d4d4d4d4d4d4d4d4d4d4d4d4d4d4d4d4d"
		toolsHead   = "9d5d5d5d5d5d5d5d5d5d5d5d5d5d5d5d5d5d5d5d"
		toolsMerge  = "9d6d6d6d6d6d6d6d6d6d6d6d6d6d6d6d6d6d6d6d"
		shared      = "9d7d7d7d7d7d7d7d7d7d7d7d7d7d7d7d7d7d7d7d"
		toolsRetry  = "9d8d8d8d8d8d8d8d8d8d8d8d8d8d8d8d8d8d8d8d"
	)
	var holdAsks atomic.Int32
	handler, database, served := resultsGitHubServed(t, map[string]bool{closeCheckRepo: true, closeTools: true}, nil, "main", func(base, head string) (int, string) {
		if base == shared && head == toolsMerge {
			holdAsks.Add(1)
			return http.StatusOK, "behind"
		}
		return http.StatusOK, "diverged"
	})
	parent := issueInRepository(t, handler, "CLOSE", closeCheckRepo, "A group close whose parent's read stores a hold").Key
	child := closeGroupMember(t, handler, parent, "The child whose linked failure a stored hold places")
	grandchild := closeGroupMember(t, handler, child, "The grandchild the group writes first")
	members := []string{grandchild, child, parent}
	writeKnownMergeOnBase(t, database, closeCheckRepo, 41, childHead, child, "main", childMerge)
	writeKnownMergeOnBase(t, database, closeCheckRepo, 42, parentHead, parent, "main", parentMerge)
	writeKnownMergeOnBase(t, database, closeTools, 70, toolsHead, "", "main", toolsMerge)
	writeKnownMergeOnBase(t, database, closeTools, 71, toolsRetry, "", "main", toolsMerge)
	for _, commit := range []string{childMerge, parentMerge, shared} {
		writeBranchAnswer(t, database, closeCheckRepo, "main", commit, true)
	}
	writeBranchAnswer(t, database, closeTools, "main", toolsMerge, true)
	writeBranchAnswer(t, database, closeTools, "main", shared, false)
	closeHolds(t, database, closeCheckRepo, shared, childMerge, true)
	closeHolds(t, database, closeCheckRepo, shared, parentMerge, true)
	for _, member := range []struct {
		key, verdict string
		link         int
	}{{child, "fail", 70}, {parent, "pass", 71}} {
		closeCheckDocument(t, handler, member.key, ciCheckBlock("k1", ciCheckOrdinary+` when="after_merge"`))
		linkPullRequests(t, handler, member.key, fmt.Sprintf("https://github.com/acme/tools/pull/%d", member.link))
		recorded := closeRig{handler: handler, database: database, issue: member.key}
		recorded.record(t, "k1", member.verdict, shared, closeTools)
		recorded.record(t, "k1", "pass", shared, closeCheckRepo)
		if stands := checkOf(t, readResults(t, handler, member.key), "k1").PassStands; stands.Answer != model.PassStandsYes {
			t.Fatalf("before the close k1 of %s stands %+v, want yes", member.key, stands)
		}
	}
	if asked := holdAsks.Load(); asked != 0 {
		t.Fatalf("the reads before the close asked GitHub %d times whether %s holds %s, want none while acme/tools' main does not hold it", asked, shared, toolsMerge)
	}

	var mu sync.Mutex
	confirmed := map[string]int{}
	served.closeConfirming = func(_ context.Context, key string) func() {
		mu.Lock()
		confirmed[key]++
		turn := key == parent && confirmed[key] == 1
		mu.Unlock()
		if turn {
			writeBranchAnswer(t, database, closeTools, "main", shared, true)
			closeCheckResult(t, handler, parent, "k1", "pass", shared)
		}
		return nil
	}
	answer := dispatchRequest(t, handler, http.MethodPost, legionStatusChangePath(parent),
		map[string]any{"status": "done", "include_children": true}, "alice")
	closeCheckRefusal(t, answer, http.StatusConflict, closeCheckNotPassing, child, "k1 (unknown, pass_and_fail)")
	closeCheckNoChanges(t, answer)
	if holdAsks.Load() == 0 {
		t.Errorf("no read asked GitHub whether %s holds %s", shared, toolsMerge)
	}
	for _, key := range members {
		closeCheckStatus(t, database, key, "triage", false)
	}
}

// A status change closes a grandchild, a child and its parent. Another caller closes the child
// once the change has planned its steps and before the change reads the child, and opens it again
// after the group has confirmed the issues it read. The change reads the child in the group's
// confirmation before its first write, finds the child's failing check and refuses it with
// nothing written.
func TestAGroupCloseReadsAnIssueItDidNotReadBeforeItsFirstWrite(t *testing.T) {
	t.Parallel()
	const grandchildMerge = "9e1e1e1e1e1e1e1e1e1e1e1e1e1e1e1e1e1e1e1e"
	var armed, closedByOther atomic.Bool
	var child string
	var database *store.Store
	failures := make(chan error, 1)
	handler, stored, served := resultsGitHubServed(t, map[string]bool{closeCheckRepo: true}, nil, "main", func(base, head string) (int, string) {
		if base != "main" || head != grandchildMerge {
			return http.StatusOK, "diverged"
		}
		if armed.CompareAndSwap(true, false) {
			_, err := database.Pool.Exec(context.Background(), `update issues set status = 'done', closed_at = now() where key = $1`, child)
			if err != nil {
				failures <- err
			}
			closedByOther.Store(err == nil)
		}
		return http.StatusOK, "behind"
	})
	database = stored
	parent := issueInRepository(t, handler, "CLOSE", closeCheckRepo, "A group close one of whose issues another caller closes and opens").Key
	child = closeGroupMember(t, handler, parent, "The child another caller closes and opens")
	grandchild := closeGroupMember(t, handler, child, "The grandchild the group writes first")
	members := []string{grandchild, child, parent}
	closeCheckDocument(t, handler, grandchild, ciCheckBlock("k9", `when="after_merge"`))
	writeKnownMergeOnBase(t, database, closeCheckRepo, 51, grandchildMerge, grandchild, "main", grandchildMerge)
	closeCheckResult(t, handler, grandchild, "k9", "pass", grandchildMerge)
	closeCheckDocument(t, handler, child, ciCheckBlock("k1", ciCheckOrdinary))
	writePullRequestHeads(t, database, pullRequestHead{repo: closeCheckRepo, number: 52, state: "merged", issue: child, mergedAt: &mergedHeadsAt})
	closeCheckResult(t, handler, child, "k1", "fail", fmt.Sprintf("%040d", 52))

	var mu sync.Mutex
	confirmed := map[string]int{}
	served.closeConfirming = func(_ context.Context, key string) func() {
		mu.Lock()
		confirmed[key]++
		reopen := key == parent && confirmed[key] == 1
		mu.Unlock()
		if reopen {
			seedExec(t, database, "another caller opens the child again", `
				update issues set status = 'triage', closed_at = null where key = $1
			`, child)
		}
		return nil
	}
	armed.Store(true)
	answer := dispatchRequest(t, handler, http.MethodPost, legionStatusChangePath(parent),
		map[string]any{"status": "done", "include_children": true}, "alice")
	select {
	case err := <-failures:
		t.Fatalf("close the child as another caller: %v", err)
	default:
	}
	if !closedByOther.Load() {
		t.Fatal("the change never read the grandchild's merge from GitHub, so no other caller closed the child")
	}
	closeCheckRefusal(t, answer, http.StatusConflict, closeCheckNotPassing, child, "k1 (no, fail)")
	closeCheckNoChanges(t, answer)
	for _, key := range members {
		closeCheckStatus(t, database, key, "triage", false)
	}
}

// A status change counts each issue's stale windows across its returns to confirmation. The
// child it writes first is stale in three of the windows in which the change confirms both issues
// before any write, and is confirmed in the fourth; its first write then finds it stale again, so
// the change returns to confirmation, where the child's fourth stale window ends the close with
// 503 ISSUE_CHECKS_CHANGED and nothing written.
func TestAGroupCloseCountsAnIssuesStaleWindowsAcrossItsReturnToConfirmation(t *testing.T) {
	t.Parallel()
	handler, database, served := resultsGitHubServed(t, map[string]bool{closeCheckRepo: true}, nil, "main", closeRequestDiverged)
	parent := issueInRepository(t, handler, "CLOSE", closeCheckRepo, "A group close whose child is stale in four windows").Key
	child := closeGroupMember(t, handler, parent, "The child the group writes first")
	closeCheckDocument(t, handler, child, ciCheckBlock("k1", ciCheckOrdinary))
	writePullRequestHeads(t, database, pullRequestHead{repo: closeCheckRepo, number: 61, state: "merged", issue: child, mergedAt: &mergedHeadsAt})
	head := fmt.Sprintf("%040d", 61)
	recorded := recordResult(t, handler, child, resultBody("k1", "pass", head, nil))
	requireTaken(t, "record the child's pass", recorded, http.StatusCreated)
	first := decodeBody[struct {
		Result struct {
			ID string `json:"id"`
		} `json:"result"`
	}](t, recorded).Result.ID

	var mu sync.Mutex
	confirmed := 0
	served.closeConfirming = func(_ context.Context, key string) func() {
		if key != child {
			return nil
		}
		mu.Lock()
		confirmed++
		n := confirmed
		mu.Unlock()
		switch n {
		case 1, 2, 3, 6:
			closeCheckResult(t, handler, child, "k1", "pass", head)
		case 5:
			seedExec(t, database, "another request retracts the child's first pass, inside the write's transaction", `
				insert into check_result_retractions (result_id, reason, actor)
				select id, 'Another request retracts it.', '{"kind":"user","id":"alice"}' from check_results where id::text = $1
			`, first)
		}
		return nil
	}
	answer := dispatchRequest(t, handler, http.MethodPost, legionStatusChangePath(parent),
		map[string]any{"status": "done", "include_children": true}, "alice")
	closeCheckRefusal(t, answer, http.StatusServiceUnavailable, "ISSUE_CHECKS_CHANGED", child)
	closeCheckNoChanges(t, answer)
	mu.Lock()
	got := confirmed
	mu.Unlock()
	if got != 6 {
		t.Errorf("the close confirmed the child %d times, want 6: four windows before any write, its first write, and one window after it", got)
	}
	closeCheckStatus(t, database, child, "triage", false)
	closeCheckStatus(t, database, parent, "triage", false)
}
