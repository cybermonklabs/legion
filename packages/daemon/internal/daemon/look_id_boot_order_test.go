package daemon

import (
	"context"
	"encoding/json"
	"maps"
	"net/http"
	"net/http/httptest"
	"slices"
	"strconv"
	"strings"
	"testing"
	"time"

	"github.com/jackc/pgx/v5"

	"github.com/sjawhar/legion/daemon/internal/claim"
	"github.com/sjawhar/legion/daemon/internal/dispatch"
	"github.com/sjawhar/legion/daemon/internal/dispatch/dispatchtest"
	"github.com/sjawhar/legion/daemon/internal/phase"
	"github.com/sjawhar/legion/daemon/internal/record"
	"github.com/sjawhar/legion/daemon/internal/runtime/fake"
	"github.com/sjawhar/legion/daemon/internal/store"
	"github.com/sjawhar/legion/daemon/internal/testpg"
	"github.com/sjawhar/legion/daemon/internal/testwait"
	"github.com/sjawhar/legion/daemon/internal/treelifecycle"
)

const (
	bootRepairLine  = "gave open production check looks a look id and a new task, and open checks the generation they opened at"
	runLeftLineText = "workflow: production check of a run that left with no merge closes as not run"
)

// listingBoard is the Dispatch the boot reads: the listing, the project's rank order and its outside task
// grants (none), and for each listed issue its workflow, its row and its history. A listed park (backlog) is a
// person's move to it at the listed revision, the one event the history holds after the revision the daemon
// recorded.
func listingBoard(t *testing.T, project string, listing []map[string]any) string {
	t.Helper()
	listed := func(key string) map[string]any {
		i := slices.IndexFunc(listing, func(row map[string]any) bool { return row["key"] == key })
		if i < 0 {
			return nil
		}
		return listing[i]
	}
	history := make(map[string][]map[string]any)
	for i, row := range listing {
		status, _ := row["status"].(string)
		if !dispatch.Parked(status) {
			continue
		}
		payload := map[string]any{"key": row["key"], "title": row["title"], "status": status, "rank": row["rank"],
			"labels": row["labels"], "resolved_repo": row["resolved_repo"], "changed": []string{"status"}}
		if parent, ok := row["parent"]; ok {
			payload["parent"] = parent
		}
		key := row["key"].(string)
		history[key] = append(history[key], map[string]any{"id": int64(100 + i), "issue_key": key, "seq": row["last_seq"],
			"type": "issue.updated", "notify": true, "created_at": time.Now().UTC(), "actor": map[string]string{"kind": "user", "id": "a-person"},
			"payload": payload})
	}
	server := httptest.NewServer(sharedScratchBroker().answersWhoami(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Content-Type", "application/json")
		issuePath := strings.TrimPrefix(r.URL.Path, "/api/v2/issues/")
		key, events := strings.CutSuffix(issuePath, "/events")
		workflowKey, workflow := strings.CutSuffix(issuePath, "/workflow")
		var body any
		switch {
		case r.Method == http.MethodGet && r.URL.Path == "/api/v2/issues":
			body = dispatchtest.Page(r.URL.Query(), listing)
		case r.Method == http.MethodGet && strings.HasPrefix(r.URL.Path, "/api/v2/projects/") && strings.HasSuffix(r.URL.Path, "/rank-order"):
			project := strings.TrimSuffix(strings.TrimPrefix(r.URL.Path, "/api/v2/projects/"), "/rank-order")
			body = map[string]any{"project": project, "revision": 1, "keys": []string{}}
		case r.Method == http.MethodGet && r.URL.Path == "/api/v2/projects/"+project+"/outside-task-grants":
			body = map[string]any{"grants": []any{}}
		case r.Method == http.MethodGet && events && listed(key) != nil:
			query := r.URL.Query()
			after, _ := strconv.ParseInt(query.Get("after"), 10, 64)
			ids := query["ids"]
			page := []map[string]any{}
			for _, event := range history[key] {
				if len(ids) > 0 && !slices.Contains(ids, strconv.FormatInt(event["id"].(int64), 10)) ||
					len(ids) == 0 && event["seq"].(int64) <= after {
					continue
				}
				page = append(page, event)
			}
			body = dispatchtest.Page(query, page)
		case r.Method == http.MethodGet && workflow && listed(workflowKey) != nil:
			// The task workflow takes a listed status that no delivered event applied from this read and
			// the issue row below (applyUnseenListedStatus, recoverTaskStopFromRead).
			row := listed(workflowKey)
			snapshot := map[string]any{"issue": workflowKey, "project": project, "revision": row["last_seq"],
				"open": row["status"] != record.DoneStatus, "status": row["status"], "labeled": len(row["labels"].([]string)) > 0,
				"admission": map[string]bool{"eligible": false}}
			if parent, ok := row["parent"].(string); ok {
				snapshot["parent"] = map[string]any{"issue": parent}
			}
			body = snapshot
		case r.Method == http.MethodGet && listed(issuePath) != nil:
			row := maps.Clone(listed(issuePath))
			row["project"] = project
			body = row
		default:
			http.Error(w, "unavailable", http.StatusServiceUnavailable)
			return
		}
		if err := json.NewEncoder(w).Encode(body); err != nil {
			t.Errorf("write Dispatch %s: %v", r.URL.Path, err)
		}
	})))
	t.Cleanup(server.Close)
	return server.URL
}

func listedIssue(key, status, parent string, seq int64, labelled bool) map[string]any {
	labels := []string{}
	if labelled {
		labels = []string{dispatch.LegionLabel}
	}
	summary := map[string]any{"key": key, "title": key, "status": status, "rank": "a0", "labels": labels, "last_seq": seq,
		"resolved_repo": "acme/widgets", "blocked_by": []string{}}
	if parent != "" {
		summary["parent"] = parent
	}
	return summary
}

func TestTheBootGivesTheChecksTheirGenerationsBeforeTheListingsLeaves(t *testing.T) {
	t.Parallel()
	natsURL := workflowNATS(t)
	cfg := workflowConfig(t, natsURL)
	project := cfg.Project
	root, child, readmitted := project+"-1", project+"-2", project+"-3"
	cfg.DispatchURL = listingBoard(t, project, []map[string]any{
		listedIssue(root, "done", "", 3, true),
		listedIssue(child, "backlog", root, 3, false),
		listedIssue(readmitted, "backlog", "", 3, true),
	})
	ctx := context.Background()
	st, err := testpg.OpenStore(ctx, cfg.PostgresDSN)
	if err != nil {
		t.Fatalf("open the store: %v", err)
	}
	defer st.Close()
	token, err := claim.ProjectToken(project)
	if err != nil {
		t.Fatal(err)
	}
	records := record.NewStore()
	now := time.Now().UTC().Truncate(time.Microsecond)
	opened, lingers, wake := now.Add(-72*time.Hour), now.Add(24*time.Hour), now.Add(24*time.Hour)
	issue := func(key, tree string, parent *string, at phase.Phase, generation uint64, status, rank string) record.Issue {
		return record.Issue{Key: key, Repo: "acme/widgets", DefaultBranch: "main", GitHubRepo: "acme/widgets", Project: project, Tree: tree, Parent: parent,
			Title: key, Phase: at, Generation: generation, Status: status, DispatchStatus: status, HandedOver: parent == nil, Rank: rank, LastDispatchSeq: 2}
	}
	olderCheck := func(key, tree string, number int) record.ProductionCheck {
		return record.ProductionCheck{Issue: key, Project: project, Tree: tree, Repo: "acme/widgets", Number: number, MergeSHA: "merge-" + key,
			Role: claim.RoleTester, OpenedAt: opened, BoundAt: opened.Add(336 * time.Hour), Looks: 1, LookWakeAt: &opened, WakeAt: &wake,
			LastWakeKind: "merge", LastWakeDetail: "merge-" + key, LastWakeAt: &opened}
	}
	if err := store.Transact(ctx, st.Pool(), func(ctx context.Context, tx pgx.Tx) error {
		closed := issue(root, root, nil, phase.Done, 1, "done", "U")
		closed.LingerUntil = &lingers
		parent := root
		for _, write := range []record.Issue{closed, issue(child, root, &parent, phase.Done, 3, "done", "V"), issue(readmitted, readmitted, nil, phase.Admitted, 8, "todo", "W")} {
			if _, err := seedIssueAt(ctx, tx, records, write, write.Phase); err != nil {
				return err
			}
		}
		if err := records.PutSlot(ctx, tx, record.Slot{Issue: readmitted, Index: 0, AdmittedAt: now}); err != nil {
			return err
		}
		for _, check := range []record.ProductionCheck{olderCheck(child, root, 42), olderCheck(readmitted, readmitted, 43)} {
			if err := records.PutProductionCheck(ctx, tx, check); err != nil {
				return err
			}
		}
		return nil
	}); err != nil {
		t.Fatalf("record the issues and the checks as an older binary left them: %v", err)
	}
	for _, tree := range []string{root, readmitted} {
		if _, err := st.OpenTreeLifecycle(ctx, token, tree, treelifecycle.AuthorityWorkflow); err != nil {
			t.Fatalf("open the lifecycle of %s: %v", tree, err)
		}
	}
	o := fakeRuntime(fake.NewRuntime(), &built{})
	o.workflowTokens = &workflowTokenRecorder{}
	logs := &syncBuffer{}
	startDaemonLogging(t, cfg, o, jsonLogger(logs))

	check := func(key string) record.ProductionCheck { return readProductionCheck(t, st.Pool(), records, key) }
	// The child is closed here (workflow.ClosedHere), so the listing's park reaches only its copy of
	// Dispatch's status: its own status stays done.
	testwait.Eventually(t, "the listing's parks of "+child+" and "+readmitted+" applied", func() bool {
		parkedChild, parkedRoot := readIssue(t, st.Pool(), child), readIssue(t, st.Pool(), readmitted)
		return parkedChild.DispatchStatus == "backlog" && parkedChild.LastDispatchSeq == 3 &&
			parkedRoot.DispatchStatus == "backlog" && parkedRoot.LastDispatchSeq == 3 && !check(readmitted).Open()
	})
	if got := readIssue(t, st.Pool(), child); got.Status != record.DoneStatus || got.Phase != phase.Done {
		t.Fatalf("the closed child after the listing's park = status %q at %s, want it kept done", got.Status, got.Phase)
	}
	if got := check(readmitted); got.Outcome != record.CheckNotRun || got.OpenedGeneration != 7 {
		t.Fatalf("the re-admitted root's check after the boot = %+v, want it given generation 7 and closed as not run", got)
	}
	if got := check(child); !got.Open() || got.OpenedGeneration != 3 {
		t.Fatalf("the done child's check after the boot = %+v, want it given generation 3 and open", got)
	}
	repaired, left := -1, -1
	for i, line := range strings.Split(logs.String(), "\n") {
		switch {
		case repaired < 0 && strings.Contains(line, `"msg":"`+bootRepairLine+`"`):
			repaired = i
			if !strings.Contains(line, `"generations":2`) || !strings.Contains(line, `"looks":0`) {
				t.Fatalf("the repair's line = %s, want two checks given a generation and no look an id", line)
			}
		case left < 0 && strings.Contains(line, `"msg":"`+runLeftLineText+`"`) && strings.Contains(line, `"issue":"`+readmitted+`"`):
			left = i
		}
	}
	if repaired < 0 || left < 0 || repaired > left {
		t.Fatalf("the repair's line is line %d and the close's line %d, want the repair first\nlog:\n%s", repaired, left, logs.String())
	}
}
