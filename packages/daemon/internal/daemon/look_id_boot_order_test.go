package daemon

import (
	"context"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"slices"
	"strconv"
	"strings"
	"sync/atomic"
	"testing"
	"time"

	"github.com/jackc/pgx/v5"

	"github.com/sjawhar/legion/daemon/internal/claim"
	"github.com/sjawhar/legion/daemon/internal/dispatch"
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

// listingBoard serves the listing and, as Dispatch does, each listed issue's current reads and numbered history.
// passes counts the reads of the committed order that follow a read of the listing. Before the daemon attaches,
// only the boot's admission reads the order, and it does so after it has reconciled the listing it read
// (reconcileTaskAdmissionAtBoot), so the first such read shows that the boot processed the listing. Later passes
// (the task roster, the issue reconcile) read the order just after they read the listing.
func listingBoard(t *testing.T, listing []map[string]any, passes *atomic.Int64) string {
	t.Helper()
	var listed atomic.Bool
	server := httptest.NewServer(sharedScratchBroker().answersWhoami(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Content-Type", "application/json")
		key, events := strings.CutSuffix(strings.TrimPrefix(r.URL.Path, "/api/v1/issues/"), "/events")
		read, current := strings.CutPrefix(r.URL.Path, "/api/v2/issues/")
		read, workflow := strings.CutSuffix(read, "/workflow")
		row := slices.IndexFunc(listing, func(row map[string]any) bool { return current && row["key"] == read })
		var body any
		switch {
		case r.Method == http.MethodGet && row >= 0 && workflow:
			body = listedSnapshot(listing[row])
		case r.Method == http.MethodGet && row >= 0 && !strings.Contains(read, "/"):
			body = listedRow(listing[row])
		case r.Method == http.MethodGet && r.URL.Path == "/api/v1/issues":
			body = listing
			listed.Store(true)
		case r.Method == http.MethodGet && strings.HasPrefix(r.URL.Path, "/api/v2/projects/") && strings.HasSuffix(r.URL.Path, "/rank-order"):
			project := strings.TrimSuffix(strings.TrimPrefix(r.URL.Path, "/api/v2/projects/"), "/rank-order")
			body = map[string]any{"project": project, "revision": 1, "keys": []string{}}
			if listed.Load() {
				passes.Add(1)
			}
		case r.Method == http.MethodGet && r.URL.Path == "/api/v2/projects/"+projectOfListing(listing)+"/outside-task-grants":
			body = map[string]any{"grants": []any{}}
		case r.Method == http.MethodGet && events &&
			slices.ContainsFunc(listing, func(row map[string]any) bool { return row["key"] == key }):
			body = listedHistory(listing, key, r.URL.Query().Get("after"))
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

func projectOfListing(listing []map[string]any) string {
	key := listing[0]["key"].(string)
	return key[:strings.LastIndex(key, "-")]
}

// listedHistory is Dispatch's numbered history of a listed issue after the revision the store holds: the one event
// at the listing's revision, the change that left the issue at the listed status. A done issue's last event changed
// no status. Dispatch writes each event with notify (intake/decode.go refuses one without it), and an issue.updated
// event carries the issue's row with the fields that changed.
func listedHistory(listing []map[string]any, key, after string) []json.RawMessage {
	at := slices.IndexFunc(listing, func(row map[string]any) bool { return row["key"] == key })
	row := listing[at]
	seq := row["last_seq"].(int64)
	if after != strconv.FormatInt(seq-1, 10) {
		return []json.RawMessage{}
	}
	event := map[string]any{"id": 9000 + at, "issue_key": key, "project": projectOfListing(listing), "seq": seq, "notify": true,
		"actor": map[string]any{"kind": "person", "id": "operator"}, "created_at": time.Now().UTC().Format(time.RFC3339Nano)}
	if status := row["status"].(string); status == record.DoneStatus {
		event["type"], event["payload"] = "comment.created", map[string]any{"body": "Closed."}
	} else {
		payload := listedRow(row)
		payload["changed"] = []string{"status"}
		event["type"], event["payload"] = "issue.updated", payload
	}
	raw, err := json.Marshal(event)
	if err != nil {
		panic(err)
	}
	return []json.RawMessage{raw}
}

// listedSnapshot is Dispatch's current workflow read of a listed issue: the same status and revision the listing shows.
func listedSnapshot(row map[string]any) dispatch.WorkflowSnapshot {
	key, status := row["key"].(string), row["status"].(string)
	snapshot := dispatch.WorkflowSnapshot{Issue: key, Project: key[:strings.LastIndex(key, "-")], Revision: row["last_seq"].(int64),
		Status: status, Open: status != record.DoneStatus, Labeled: len(row["labels"].([]string)) != 0}
	if parent, found := row["parent"].(string); found {
		snapshot.Parent = &dispatch.WorkflowTaskReference{Issue: parent}
	}
	return snapshot
}

// listedRow is Dispatch's current issue row of a listed issue.
func listedRow(row map[string]any) map[string]any {
	shown := map[string]any{}
	for field, value := range row {
		shown[field] = value
	}
	key := row["key"].(string)
	shown["project"] = key[:strings.LastIndex(key, "-")]
	return shown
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
	var passes atomic.Int64
	cfg.DispatchURL = listingBoard(t, []map[string]any{
		listedIssue(root, "done", "", 3, true),
		listedIssue(child, "backlog", root, 3, false),
		listedIssue(readmitted, "backlog", "", 3, true),
	}, &passes)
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
	// The boot processed the listing that holds the done child (the first pass), a later pass read that listing again
	// (the second), and the re-admitted root's leave closed its check. Under task custody the store keeps the done
	// child done: a listed status that no event applied goes through applyUnseenListedStatus, and recordedForStop
	// refuses a record out of the workflow, so the child's park is no signal.
	testwait.Eventually(t, "the boot's passes over the listing that holds "+child+" and the listing's leave of "+readmitted, func() bool {
		return passes.Load() >= 2 && !check(readmitted).Open()
	})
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
