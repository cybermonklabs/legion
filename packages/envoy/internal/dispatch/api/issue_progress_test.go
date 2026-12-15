package api

import (
	"context"
	"fmt"
	"net/http"
	"strings"
	"testing"

	"github.com/sjawhar/envoy/internal/dispatch/docs"
	"github.com/sjawhar/envoy/internal/dispatch/model"
	"github.com/sjawhar/envoy/internal/dispatch/pmdoc"
	"github.com/sjawhar/envoy/internal/testcleanup"
	"github.com/sjawhar/envoy/internal/testwait"
)

// progressOf reads an issue's progress object off GET /api/v1/issues/{key}.
func progressOf(t *testing.T, handler http.Handler, key string) model.IssueProgress {
	t.Helper()
	response := dispatchRequest(t, handler, http.MethodGet, "/api/v1/issues/"+key, nil, "alice")
	if response.Code != http.StatusOK {
		t.Fatalf("read issue %s: status=%d body=%s", key, response.Code, response.Body.String())
	}
	return decodeBody[struct {
		Progress model.IssueProgress `json:"progress"`
	}](t, response).Progress
}

func wantCount(t *testing.T, what string, got *model.ProgressCount, done, total int) {
	t.Helper()
	if got == nil {
		t.Fatalf("%s = null, want %d/%d", what, done, total)
	}
	if got.Done != done || got.Total != total {
		t.Fatalf("%s = %d/%d, want %d/%d", what, got.Done, got.Total, done, total)
	}
}

func wantNull(t *testing.T, what string, got *model.ProgressCount) {
	t.Helper()
	if got != nil {
		t.Fatalf("%s = %d/%d, want null", what, got.Done, got.Total)
	}
}

// reconcileTaskProgress runs one task progress reconciliation pass of service and answers what it
// returned. The pass runs on a goroutine of its own, on a context the test's cleanup cancels, and
// the wait for its return has one bound, the test binary's deadline less testwait's margin, so a
// pass that never returns fails the test by name and is then stopped.
func reconcileTaskProgress(t *testing.T, service *docs.Service) (driftLeft bool) {
	t.Helper()
	ctx, cancel := context.WithCancel(context.Background())
	testcleanup.Add(t, cancel)
	returned := make(chan bool, 1)
	go func() { returned <- service.ReconcileTaskProgress(ctx) }()
	return testwait.Receive(t, "the task progress reconciliation pass to return", returned)
}

// The issue read carries the task counts of the spec seeded at creation, nested items included,
// and null for a spec with no task list; a spec with no task item at all counts the same as one
// never counted.
func TestIssueProgressCountsSeededSpecTasks(t *testing.T) {
	t.Parallel()
	handler, _ := newTestHandlerWithStore(t)
	withTasks := createInteractionIssue(t, handler, "TEST", "With tasks",
		"Plan\n\n- [x] one\n- [ ] two\n  - [x] nested\n- plain item\n")
	progress := progressOf(t, handler, withTasks.Key)
	wantCount(t, "tasks", progress.Tasks, 2, 3)
	wantNull(t, "children", progress.Children)

	noTasks := createInteractionIssue(t, handler, "PLAIN", "No tasks", "Just prose.\n\n- a list\n- without boxes\n")
	progress = progressOf(t, handler, noTasks.Key)
	wantNull(t, "tasks", progress.Tasks)
	wantNull(t, "children", progress.Children)
}

// A document edit that ticks an item through `replace` with a leading checkbox sets the item's
// box instead of writing `[x]` as text, and the settlement that versions the edit recounts the
// issue; a `[x] ` written over a plain list item or a paragraph stays literal text.
func TestIssueProgressFollowsReplaceThatTicksAnItem(t *testing.T) {
	t.Parallel()
	handler, _ := newTestHandlerWithStore(t)
	issue := createInteractionIssue(t, handler, "TEST", "Ticking", "- [ ] write it\n- [ ] test it\n\nA paragraph.\n\n- plain\n")
	wantCount(t, "tasks before", progressOf(t, handler, issue.Key).Tasks, 0, 2)

	edited := sessionRequest(t, handler, http.MethodPost, "/api/v1/artifacts/"+issue.PrimaryArtifactID+"/edits", map[string]any{
		"ops": []map[string]string{
			{"op": "replace", "find": "write it", "with": "[x] write it"},
			{"op": "replace", "find": "A paragraph.", "with": "[x] A paragraph."},
			{"op": "replace", "find": "plain", "with": "[x] plain"},
		},
		"actor": sessionActor(),
	})
	if edited.Code != http.StatusOK {
		t.Fatalf("tick item: status=%d body=%s", edited.Code, edited.Body.String())
	}
	waitForArtifactVersion(t, handler, issue.PrimaryArtifactID, 2)
	text := dispatchRequest(t, handler, http.MethodGet, "/api/v1/artifacts/"+issue.PrimaryArtifactID+"/text", nil, "alice")
	if text.Code != http.StatusOK {
		t.Fatalf("read text: status=%d body=%s", text.Code, text.Body.String())
	}
	const want = "- [x] write it\n- [ ] test it\n\n[x] A paragraph.\n\n- \\[x] plain\n"
	if got := decodeBody[struct {
		Markdown string `json:"markdown"`
	}](t, text).Markdown; got != want {
		t.Fatalf("document after the tick = %q, want %q", got, want)
	}
	wantCount(t, "tasks after the tick", progressOf(t, handler, issue.Key).Tasks, 1, 2)

	unticked := sessionRequest(t, handler, http.MethodPost, "/api/v1/artifacts/"+issue.PrimaryArtifactID+"/edits", map[string]any{
		"ops":   []map[string]string{{"op": "replace", "find": "write it", "with": "[ ] write it again"}},
		"actor": sessionActor(),
	})
	if unticked.Code != http.StatusOK {
		t.Fatalf("untick item: status=%d body=%s", unticked.Code, unticked.Body.String())
	}
	waitForArtifactVersion(t, handler, issue.PrimaryArtifactID, 3)
	wantCount(t, "tasks after the untick", progressOf(t, handler, issue.Key).Tasks, 0, 2)

	// A box with no text behind it would tick the item and empty it, which renders as a plain
	// item and loses the task; it is refused before anything is written.
	for _, with := range []string{"[x] ", "[ ]\t", "[x]   "} {
		refused := sessionRequest(t, handler, http.MethodPost, "/api/v1/artifacts/"+issue.PrimaryArtifactID+"/edits", map[string]any{
			"ops":   []map[string]string{{"op": "replace", "find": "write it again", "with": with}},
			"actor": sessionActor(),
		})
		if refused.Code != http.StatusBadRequest || !strings.Contains(refused.Body.String(), `"code":"INVALID_OP"`) || !strings.Contains(refused.Body.String(), "leaves it no text") {
			t.Fatalf("with %q: status=%d body=%s, want 400 INVALID_OP naming the emptied item", with, refused.Code, refused.Body.String())
		}
	}
	wantCount(t, "tasks after the refusals", progressOf(t, handler, issue.Key).Tasks, 0, 2)
}

// An upload that replaces the spec recounts the issue in the upload's own transaction.
func TestIssueProgressFollowsSpecUpload(t *testing.T) {
	t.Parallel()
	handler, _ := newTestHandlerWithStore(t)
	issue := createInteractionIssue(t, handler, "TEST", "Uploaded", "- [ ] one\n")
	wantCount(t, "tasks before", progressOf(t, handler, issue.Key).Tasks, 0, 1)
	uploaded := dispatchRequest(t, handler, http.MethodPost, "/api/v1/issues/"+issue.Key+"/artifacts", map[string]any{
		"name": "spec.md", "content": "- [x] one\n- [x] two\n- [ ] three\n",
		"precondition": uploadBase(t, handler, issue.PrimaryArtifactID),
	}, "alice")
	if uploaded.Code != http.StatusCreated && uploaded.Code != http.StatusOK {
		t.Fatalf("upload spec: status=%d body=%s", uploaded.Code, uploaded.Body.String())
	}
	wantCount(t, "tasks after the upload", progressOf(t, handler, issue.Key).Tasks, 2, 3)

	cleared := dispatchRequest(t, handler, http.MethodPost, "/api/v1/issues/"+issue.Key+"/artifacts", map[string]any{
		"name": "spec.md", "content": "No more tasks.\n",
		"precondition": uploadBase(t, handler, issue.PrimaryArtifactID),
	}, "alice")
	if cleared.Code != http.StatusCreated && cleared.Code != http.StatusOK {
		t.Fatalf("upload spec: status=%d body=%s", cleared.Code, cleared.Body.String())
	}
	wantNull(t, "tasks after the list is removed", progressOf(t, handler, issue.Key).Tasks)
}

// Children progress counts an issue's direct children, every status, done being status done,
// and follows a child's status at once; a grandchild counts toward its parent alone. The list,
// the page and the pinned list carry the same object.
func TestIssueProgressCountsDirectChildren(t *testing.T) {
	t.Parallel()
	handler, _ := newTestHandlerWithStore(t)
	root := createInteractionIssue(t, handler, "TEST", "Root", "- [ ] root task\n")
	createChild := func(title, parent string) string {
		response := dispatchRequest(t, handler, http.MethodPost, "/api/v1/issues", map[string]string{
			"project": "TEST", "title": title, "parent": parent,
		}, "alice")
		if response.Code != http.StatusCreated {
			t.Fatalf("create %s: status=%d body=%s", title, response.Code, response.Body.String())
		}
		return decodeBody[struct {
			Key string `json:"key"`
		}](t, response).Key
	}
	first := createChild("First child", root.Key)
	second := createChild("Second child", root.Key)
	createChild("Grandchild", first)
	if patched := dispatchRequest(t, handler, http.MethodPatch, "/api/v1/issues/"+second, map[string]any{"status": "icebox"}, "alice"); patched.Code != http.StatusOK {
		t.Fatalf("icebox second child: status=%d body=%s", patched.Code, patched.Body.String())
	}

	progress := progressOf(t, handler, root.Key)
	wantCount(t, "root tasks", progress.Tasks, 0, 1)
	wantCount(t, "root children", progress.Children, 0, 2)
	wantCount(t, "first child's children", progressOf(t, handler, first).Children, 0, 1)
	wantNull(t, "second child's children", progressOf(t, handler, second).Children)

	if closed := dispatchRequest(t, handler, http.MethodPatch, "/api/v1/issues/"+first, map[string]any{"status": "done"}, "alice"); closed.Code != http.StatusOK {
		t.Fatalf("close first child: status=%d body=%s", closed.Code, closed.Body.String())
	}
	wantCount(t, "root children after a close", progressOf(t, handler, root.Key).Children, 1, 2)

	if pinned := dispatchRequest(t, handler, http.MethodPut, "/api/v1/me/issues/"+root.Key+"/state", map[string]bool{"pinned": true}, "alice"); pinned.Code != http.StatusOK {
		t.Fatalf("pin root: status=%d body=%s", pinned.Code, pinned.Body.String())
	}
	for _, target := range []string{
		"/api/v1/issues?project=TEST",
		"/api/v1/issues?project=TEST&limit=10",
		"/api/v1/issues?pinned=true",
	} {
		response := dispatchRequest(t, handler, http.MethodGet, target, nil, "alice")
		if response.Code != http.StatusOK {
			t.Fatalf("GET %s: status=%d body=%s", target, response.Code, response.Body.String())
		}
		var rows []model.IssueSummary
		if target == "/api/v1/issues?project=TEST&limit=10" {
			rows = decodeBody[model.IssueSummaryPage](t, response).Issues
		} else {
			rows = decodeBody[[]model.IssueSummary](t, response)
		}
		found := false
		for _, row := range rows {
			if row.Key != root.Key {
				continue
			}
			found = true
			wantCount(t, target+" root tasks", row.Progress.Tasks, 0, 1)
			wantCount(t, target+" root children", row.Progress.Children, 1, 2)
		}
		if !found {
			t.Fatalf("GET %s: root %s missing from %d rows", target, root.Key, len(rows))
		}
	}
}

// The reconciliation counts the spec of every issue whose stored count is not its latest
// version's: never counted (as the migration leaves every row), or versioned by a server that
// wrote no count (the task a deploy replaces); it leaves current rows alone and finds nothing on
// a second pass.
func TestIssueProgressReconciliationCountsDriftedIssues(t *testing.T) {
	t.Parallel()
	handler, database, deps := newTestServer(t, testServerOptions{})
	counted := createInteractionIssue(t, handler, "TEST", "Counted", "- [x] a\n- [ ] b\n")
	uncounted := createInteractionIssue(t, handler, "SECOND", "Uncounted", "- [x] c\n- [x] d\n- [ ] e\n")
	empty := createInteractionIssue(t, handler, "THIRD", "Empty", "prose\n")
	stale := createInteractionIssue(t, handler, "FOURTH", "Stale", "- [ ] one\n")
	ctx := context.Background()
	// The deploy leaves every existing row with the columns null; these two were counted at
	// creation, so the test clears them to stand for rows the migration found.
	if _, err := database.Pool.Exec(ctx, `update issues set tasks_done = null, tasks_total = null, tasks_version = null where key in ($1, $2)`, uncounted.Key, empty.Key); err != nil {
		t.Fatalf("clear counts: %v", err)
	}
	// The old task, which records no count, wrote this issue's version 2 during the deploy: the
	// row keeps version 1's count and names version 1. The row carries the document's update
	// cursor, as every version write does, so the room's settlement finds nothing past it to
	// version; without it the settlement would write version 3 from the live tree first.
	if _, err := database.Pool.Exec(ctx, `
		insert into artifact_versions (artifact_id, number, markdown, authors, doc_update_version)
		values ($1::uuid, 2, '- [x] one' || chr(10) || '- [x] two' || chr(10) || '- [ ] three' || chr(10), '[]',
		        coalesce((select max(version) from doc_updates where artifact_id = $1::uuid), 0))
	`, stale.PrimaryArtifactID); err != nil {
		t.Fatalf("write a version the old task left uncounted: %v", err)
	}
	wantNull(t, "uncounted tasks before the pass", progressOf(t, handler, uncounted.Key).Tasks)
	wantCount(t, "stale tasks before the pass", progressOf(t, handler, stale.Key).Tasks, 0, 1)

	reconcileTaskProgress(t, deps.Docs.(*docs.Service))

	wantCount(t, "counted", progressOf(t, handler, counted.Key).Tasks, 1, 2)
	wantCount(t, "uncounted", progressOf(t, handler, uncounted.Key).Tasks, 2, 3)
	wantNull(t, "empty", progressOf(t, handler, empty.Key).Tasks)
	wantCount(t, "stale, recounted from version 2", progressOf(t, handler, stale.Key).Tasks, 2, 3)
	var remaining int
	if err := database.Pool.QueryRow(ctx, `select count(*) from issues i where `+docs.TaskProgressDrift).Scan(&remaining); err != nil {
		t.Fatalf("count drift: %v", err)
	}
	if remaining != 0 {
		t.Fatalf("drifted issues after the pass = %d, want 0", remaining)
	}
	reconcileTaskProgress(t, deps.Docs.(*docs.Service))
	wantCount(t, "uncounted after a second pass", progressOf(t, handler, uncounted.Key).Tasks, 2, 3)
}

// A pass drains a backlog wider than one batch: the first start after the deploy finds every
// issue uncounted, and more than taskProgressBatch of them must not wait five minutes per fifty.
func TestIssueProgressReconciliationDrainsMoreThanOneBatch(t *testing.T) {
	t.Parallel()
	handler, database, deps := newTestServer(t, testServerOptions{})
	ctx := context.Background()
	// 60 issues with a one-item task list; a batch is 50, so one pass needs two batches. Created
	// through the API so each has a real primary document and version; the counts are then
	// cleared to stand for the rows the migration found.
	const issues = 60
	if response := dispatchRequest(t, handler, http.MethodPost, "/api/v1/projects", map[string]string{
		"key": "MANY", "name": "Many project",
	}, "alice"); response.Code != http.StatusCreated {
		t.Fatalf("create project: status=%d body=%s", response.Code, response.Body.String())
	}
	keys := make([]string, 0, issues)
	for index := range issues {
		response := dispatchRequest(t, handler, http.MethodPost, "/api/v1/issues", map[string]any{
			// One spec for every issue of the batch, so each is a near copy of the one before it.
			"project": "MANY", "title": fmt.Sprintf("Issue %d", index), "spec": "- [x] one\n- [ ] two\n",
			"force": true,
		}, "alice")
		if response.Code != http.StatusCreated {
			t.Fatalf("create issue %d: status=%d body=%s", index, response.Code, response.Body.String())
		}
		keys = append(keys, decodeBody[struct {
			Key string `json:"key"`
		}](t, response).Key)
	}
	if _, err := database.Pool.Exec(ctx, `update issues set tasks_done = null, tasks_total = null, tasks_version = null where project_key = 'MANY'`); err != nil {
		t.Fatalf("clear counts: %v", err)
	}
	var drifted int
	if err := database.Pool.QueryRow(ctx, `select count(*) from issues where project_key = 'MANY' and tasks_version is null`).Scan(&drifted); err != nil {
		t.Fatalf("count cleared rows: %v", err)
	}
	if drifted != issues {
		t.Fatalf("cleared rows = %d, want %d", drifted, issues)
	}

	reconcileTaskProgress(t, deps.Docs.(*docs.Service))

	var remaining int
	if err := database.Pool.QueryRow(ctx, `select count(*) from issues where project_key = 'MANY' and tasks_version is null`).Scan(&remaining); err != nil {
		t.Fatalf("count remaining: %v", err)
	}
	if remaining != 0 {
		t.Fatalf("uncounted issues after one pass = %d of %d, want 0: a full batch must not end the pass", remaining, issues)
	}
	wantCount(t, "first issue", progressOf(t, handler, keys[0]).Tasks, 1, 2)
	wantCount(t, "last issue", progressOf(t, handler, keys[issues-1]).Tasks, 1, 2)
}

// An issue read at a cut recounts a drifted version in that version's grammar, including a math
// fence whose body looks like task items in the base grammar.
func TestIssueProgressAtTheCutUsesTheStoredStampOnEitherBuild(t *testing.T) {
	// Not parallel: CreateStagedForTest changes the process-wide creation policy.
	handler, database, _, served := newRegisteredTestServer(t, testServerOptions{testHooks: true})
	base, math := 4, 100
	rows := []struct {
		project, key, artifactID string
		stamp                    *int
		total                    int
	}{
		{project: "TPMU", total: 2},
		{project: "TPMB", stamp: &base, total: 2},
		{project: "TPMM", stamp: &math},
	}
	for index := range rows {
		issue := createInteractionIssue(t, handler, rows[index].project, "Task progress at the cut", "- [x] before\n")
		rows[index].key, rows[index].artifactID = issue.Key, issue.PrimaryArtifactID
	}
	asOfWrite(t, handler, http.MethodPost, "/api/v1/artifacts/_test/quiesce", nil, "alice")
	awaitBackgroundWrites(t, served)
	safeHorizon(t, served)
	for _, row := range rows {
		if _, err := database.Pool.Exec(t.Context(), `
			insert into artifact_versions (artifact_id, number, markdown, renderer_version, authors, doc_update_version)
			values ($1, 2, $2, $3, '[]',
				coalesce((select max(version) from doc_updates where artifact_id = $1), 0))
		`, row.artifactID, "$$\n- [ ] x\n- [x] y\n$$\n", row.stamp); err != nil {
			t.Fatal(err)
		}
	}
	cut := databaseCut(t, database)
	awaitDatabasePast(t, database, cut.Time())
	for _, creating := range []bool{false, true} {
		t.Run(fmt.Sprintf("creating=%t", creating), func(t *testing.T) {
			if creating {
				defer pmdoc.CreateStagedForTest()()
			}
			for _, row := range rows {
				read, _ := readAsAlice[struct {
					Progress model.IssueProgress `json:"progress"`
				}](t, handler, withAsOf(t, "/api/v1/issues/"+row.key, cut))
				if row.total == 0 {
					wantNull(t, row.project+" tasks at the cut", read.Progress.Tasks)
				} else {
					wantCount(t, row.project+" tasks at the cut", read.Progress.Tasks, 1, row.total)
				}
			}
		})
	}
}

// A read at a cut counts the spec's version at the cut again whenever the stored count names a
// later version, whatever the stamp of that later version says: the stamp table is read as it
// stands now (asof.MachineryTables), and a stamp vouches for the count of the version it names
// alone. The present read and list give the count the upload stored and stamped of the spec's
// version after the cut; the read and list at the cut give the count of the version at the cut,
// which is not zero and differs from it.
func TestIssueProgressAtAnEarlierCutCountsItsVersionWhateverALaterStampSays(t *testing.T) {
	t.Parallel()
	handler, database, _, served := newRegisteredTestServer(t, testServerOptions{testHooks: true})
	ctx := context.Background()
	settle := func() {
		t.Helper()
		asOfWrite(t, handler, http.MethodPost, "/api/v1/artifacts/_test/quiesce", nil, "alice")
		awaitBackgroundWrites(t, served)
		safeHorizon(t, served)
	}
	const project = "CUTP"
	asOfWrite(t, handler, http.MethodPost, "/api/v1/projects", map[string]string{"key": project, "name": "Progress at a cut"}, "alice")
	issue := asOfIssue(t, handler, map[string]any{
		"project": project, "title": "Counted at the cut", "spec": "- [x] one\n- [ ] two\n",
	})
	settle()
	var versionAtCut int
	if err := database.Pool.QueryRow(ctx, `select tasks_version from issues where key = $1`, issue.Key).Scan(&versionAtCut); err != nil {
		t.Fatalf("read the count's version before the cut: %v", err)
	}
	cut := databaseCut(t, database)
	awaitDatabasePast(t, database, cut.Time())
	uploaded := dispatchRequest(t, handler, http.MethodPost, "/api/v1/issues/"+issue.Key+"/artifacts", map[string]any{
		"name": "spec.md", "content": "- [x] one\n- [x] two\n- [x] three\n- [ ] four\n",
		"precondition": uploadBase(t, handler, issue.PrimaryArtifactID),
	}, "alice")
	if uploaded.Code != http.StatusCreated && uploaded.Code != http.StatusOK {
		t.Fatalf("upload spec: status=%d body=%s", uploaded.Code, uploaded.Body.String())
	}
	settle()

	// The upload counted its version and stamped the count with that version and this build's
	// rule, so the present count is current: the stamp is one that would vouch for a count.
	var counted, stamped int
	var rule string
	var drifted bool
	if err := database.Pool.QueryRow(ctx, `
		select i.tasks_version, r.counted_version, r.rule, `+docs.TaskProgressDrift+`
		from issues i join issue_task_progress_rules r on r.issue_key = i.key
		where i.key = $1
	`, issue.Key).Scan(&counted, &stamped, &rule, &drifted); err != nil {
		t.Fatalf("read the stored count's stamp: %v", err)
	}
	if counted <= versionAtCut || stamped != counted || rule != docs.TaskProgressRule || drifted {
		t.Fatalf("the stored count names version %d, stamped %d by rule %q (drift %t); want a version past the cut's %d, stamped with it by %q and current",
			counted, stamped, rule, drifted, versionAtCut, docs.TaskProgressRule)
	}

	wantCount(t, "the present read", progressOf(t, handler, issue.Key).Tasks, 3, 4)
	wantCount(t, "the present list", listedTasks(t, handler, "/api/v1/issues?project="+project, issue.Key), 3, 4)
	atCut := dispatchRequest(t, handler, http.MethodGet, withAsOf(t, "/api/v1/issues/"+issue.Key, cut), nil, "alice")
	if atCut.Code != http.StatusOK {
		t.Fatalf("the issue read at the cut: status=%d body=%s", atCut.Code, atCut.Body.String())
	}
	wantCount(t, "the read at the cut", decodeBody[struct {
		Progress model.IssueProgress `json:"progress"`
	}](t, atCut).Progress.Tasks, 1, 2)
	wantCount(t, "the list at the cut", listedTasks(t, handler, withAsOf(t, "/api/v1/issues?project="+project, cut), issue.Key), 1, 2)
}

// listedTasks is progress.tasks of the issue key in the unpaged listing target answers.
func listedTasks(t *testing.T, handler http.Handler, target, key string) *model.ProgressCount {
	t.Helper()
	response := dispatchRequest(t, handler, http.MethodGet, target, nil, "alice")
	if response.Code != http.StatusOK {
		t.Fatalf("GET %s: status=%d body=%s", target, response.Code, response.Body.String())
	}
	for _, listed := range decodeBody[[]model.IssueSummary](t, response) {
		if listed.Key == key {
			return listed.Progress.Tasks
		}
	}
	t.Fatalf("GET %s lists no %s", target, key)
	return nil
}
