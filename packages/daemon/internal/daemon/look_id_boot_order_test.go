package daemon

import (
	"context"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"slices"
	"strconv"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"github.com/jackc/pgx/v5"
	"github.com/nats-io/nats.go/jetstream"

	"github.com/sjawhar/legion/daemon/internal/claim"
	"github.com/sjawhar/legion/daemon/internal/dispatch"
	"github.com/sjawhar/legion/daemon/internal/phase"
	"github.com/sjawhar/legion/daemon/internal/record"
	"github.com/sjawhar/legion/daemon/internal/runtime/fake"
	"github.com/sjawhar/legion/daemon/internal/store"
	"github.com/sjawhar/legion/daemon/internal/testnats"
	"github.com/sjawhar/legion/daemon/internal/testpg"
	"github.com/sjawhar/legion/daemon/internal/testwait"
	"github.com/sjawhar/legion/daemon/internal/treelifecycle"
)

const runLeftLineText = "workflow: production check of a run that left with no merge closes as not run"

// listingBoard serves the listing. passes counts the reads of the committed order that follow a read of the listing.
// Before the daemon attaches, only the boot's admission reads the order, and it does so after it has reconciled the
// listing it read (reconcileTaskAdmissionAtBoot), so the first such read shows that the boot processed the listing.
// Later passes (the task roster, the issue reconcile) read the order just after they read the listing. afterPass,
// when set, runs at each such read before it is counted.
var listingMu sync.Mutex

func listingBoard(t *testing.T, listing []map[string]any, passes *atomic.Int64, afterPass func()) string {
	t.Helper()
	var listed atomic.Bool
	server := httptest.NewServer(sharedScratchBroker().answersWhoami(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		listingMu.Lock()
		defer listingMu.Unlock()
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
			if listed.Load() && passes != nil {
				if afterPass != nil {
					afterPass()
				}
				passes.Add(1)
			}
		case r.Method == http.MethodGet && r.URL.Path == "/api/v2/projects/"+projectOfListing(listing)+"/outside-task-grants":
			body = map[string]any{"grants": []any{}}
		case r.Method == http.MethodGet && events &&
			slices.ContainsFunc(listing, func(row map[string]any) bool { return row["key"] == key }):
			body = listedHistory(listing, key, r.URL.Query().Get("after"))
			if ids := r.URL.Query().Get("ids"); ids != "" {
				var one []json.RawMessage
				for _, raw := range listedHistory(listing, key, "0") {
					var event struct {
						ID int64 `json:"id"`
					}
					if json.Unmarshal(raw, &event) == nil && strconv.FormatInt(event.ID, 10) == ids {
						one = append(one, raw)
					}
				}
				body = append([]json.RawMessage{}, one...)
			}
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
// no status.
func listedHistory(listing []map[string]any, key, after string) []json.RawMessage {
	at := slices.IndexFunc(listing, func(row map[string]any) bool { return row["key"] == key })
	row := listing[at]
	seq := row["last_seq"].(int64)
	if statuses, found := row["statuses"].(map[int64]string); found {
		from, _ := strconv.ParseInt(after, 10, 64)
		var out []json.RawMessage
		for s := from + 1; s <= seq; s++ {
			status, ok := statuses[s]
			if !ok {
				continue
			}
			raw, err := json.Marshal(map[string]any{"id": 9100 + int(s)*10 + at, "issue_key": key, "project": projectOfListing(listing), "seq": s,
				"actor": map[string]any{"kind": "person", "id": "operator"}, "created_at": time.Now().UTC().Format(time.RFC3339Nano), "notify": true,
				"type": "issue.updated", "payload": listedPayload(row, status)})
			if err != nil {
				panic(err)
			}
			out = append(out, raw)
		}
		return out
	}
	if after != strconv.FormatInt(seq-1, 10) {
		return []json.RawMessage{}
	}
	event := map[string]any{"id": 9000 + at, "issue_key": key, "project": projectOfListing(listing), "seq": seq,
		"actor": map[string]any{"kind": "person", "id": "operator"}, "created_at": time.Now().UTC().Format(time.RFC3339Nano)}
	if status := row["status"].(string); status == record.DoneStatus {
		event["type"], event["payload"] = "comment.created", map[string]any{"body": "Closed."}
	} else {
		event["type"], event["payload"] = "issue.updated", listedPayload(row, status)
	}
	raw, err := json.Marshal(event)
	if err != nil {
		panic(err)
	}
	return []json.RawMessage{raw}
}

// listedPayload is the payload of Dispatch's issue.updated event of a listed issue: as Dispatch writes it, with the
// issue's parent (intake/decode.go reads it).
func listedPayload(row map[string]any, status string) map[string]any {
	payload := map[string]any{"key": row["key"], "status": status, "changed": []string{"status"}, "labels": row["labels"]}
	if parent, found := row["parent"].(string); found {
		payload["parent"] = parent
	}
	return payload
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

func TestOnAnUpgradedStoreTheBootClosesTheReadmittedRootsCheckAsNotRunAndLeavesTheDoneChildsCheckOpen(t *testing.T) {
	t.Parallel()
	natsURL := workflowNATS(t)
	cfg := workflowConfig(t, natsURL)
	project := cfg.Project
	root, child, readmitted := project+"-1", project+"-2", project+"-3"
	ctx := context.Background()
	st, err := testpg.OpenStore(ctx, cfg.PostgresDSN)
	if err != nil {
		t.Fatalf("open the store: %v", err)
	}
	defer st.Close()
	var passes atomic.Int64
	listing := []map[string]any{
		listedIssue(root, "done", "", 3, true),
		listedIssue(child, "backlog", root, 3, false),
		listedIssue(readmitted, "backlog", "", 3, true),
	}
	cfg.DispatchURL = listingBoard(t, listing, &passes, nil)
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
	// An older binary opened these checks with no generation. The release this one upgrades (993265ea55fd~1) gave each
	// open check the generation it opened at on every boot (workflow.RepairOpenChecks in look_id_boot.go, called from
	// daemon.go:468) and wrote that generation on each check it opened itself (workflow/check.go:81). So each check it
	// leaves holds that generation: the re-admitted root's earlier run, 7, and the done child's own run, 3.
	olderCheck := func(key, tree string, number int, generation uint64) record.ProductionCheck {
		return record.ProductionCheck{Issue: key, Project: project, Tree: tree, Repo: "acme/widgets", Number: number, MergeSHA: "merge-" + key,
			Role: claim.RoleTester, OpenedAt: opened, BoundAt: opened.Add(336 * time.Hour), Looks: 1, LookWakeAt: &opened, WakeAt: &wake,
			LastWakeKind: "merge", LastWakeDetail: "merge-" + key, LastWakeAt: &opened, OpenedGeneration: generation}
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
		for _, check := range []record.ProductionCheck{olderCheck(child, root, 42, 3), olderCheck(readmitted, readmitted, 43, 7)} {
			if err := records.PutProductionCheck(ctx, tx, check); err != nil {
				return err
			}
		}
		return nil
	}); err != nil {
		t.Fatalf("record the issues and the checks as the release this one upgrades left them: %v", err)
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
	// (the second), and the listing's leave of the re-admitted root closed its check. Under task custody the store keeps
	// the done child done (reconcileIssues applies no listing fact once the task queue runs), so its park is no signal.
	testwait.Eventually(t, "the boot's passes over the listing that holds "+child+" and the listing's leave of "+readmitted, func() bool {
		return passes.Load() >= 2 && !check(readmitted).Open()
	})
	// #13801 (993265ea55fd) removed the boot's repair of open checks (`workflow.repairOpenChecks` at
	// 993265ea55fd~1:packages/daemon/internal/daemon/daemon.go:468), and R42 (INFRA-3570 spec v189) gives the issue
	// architect a post-merge check's wait. This release gives no check a generation at the boot and logs no repair
	// line, so the test seeds each check with the generation the release it upgrades gave it, and it no longer reads
	// the generations or the repair's line.
	if got := check(readmitted); got.Outcome != record.CheckNotRun {
		t.Fatalf("the re-admitted root's check after the boot = %+v, want it closed as not run", got)
	}
	if got := check(child); !got.Open() {
		t.Fatalf("the done child's check after the boot = %+v, want it open", got)
	}
	if !slices.ContainsFunc(strings.Split(logs.String(), "\n"), func(line string) bool {
		return strings.Contains(line, `"msg":"`+runLeftLineText+`"`) && strings.Contains(line, `"issue":"`+readmitted+`"`)
	}) {
		t.Fatalf("no line says the re-admitted root's check closed as not run\nlog:\n%s", logs.String())
	}

	// PROBE: one change of Dispatch reopens the done child, listed at backlog, to todo at its seq 4, and sets its closed
	// root to in_progress at the root's seq 4 (INFRA-3570 R41: reopening a child sets necessary closed ancestors to
	// in_progress in the same change).
	listingMu.Lock()
	listing[1]["status"], listing[1]["last_seq"] = "todo", int64(4)
	listing[1]["statuses"] = map[int64]string{3: "backlog", 4: "todo"}
	listing[0]["status"], listing[0]["last_seq"] = "in_progress", int64(4)
	listing[0]["statuses"] = map[int64]string{4: "in_progress"}
	listingMu.Unlock()
	js, err := jetstream.New(testnats.Connect(t, natsURL))
	if err != nil {
		t.Fatalf("open JetStream: %v", err)
	}
	// No later pass reads the listing on its own, so Dispatch's events reach the daemon as in production: on the bus.
	for _, key := range []string{root, child} {
		listingMu.Lock()
		moved := listedHistory(listing, key, "3")
		listingMu.Unlock()
		if len(moved) != 1 {
			t.Fatalf("the move of %s: %d events, want one", key, len(moved))
		}
		var movedID struct {
			ID int64 `json:"id"`
		}
		if err := json.Unmarshal(moved[0], &movedID); err != nil {
			t.Fatal(err)
		}
		subject := dispatchSubject(key, "issue.updated")
		envelope, err := json.Marshal(dispatchEnvelope(subject, movedID.ID, moved[0]))
		if err != nil {
			t.Fatal(err)
		}
		if _, err := js.Publish(ctx, subject, envelope); err != nil {
			t.Fatalf("publish the move of %s: %v", key, err)
		}
	}
	admitted := false
	for deadline := time.Now().Add(90 * time.Second); time.Now().Before(deadline); time.Sleep(500 * time.Millisecond) {
		if slices.Contains(slotHolders(t, st.Pool()), child) || readIssue(t, st.Pool(), child).Phase == phase.Admitted {
			admitted = true
			break
		}
	}
	got, top := readIssue(t, st.Pool(), child), readIssue(t, st.Pool(), root)
	t.Logf("PROBE: admitted=%v; the child's record: status %v, dispatch status %v, phase %v, generation %d, seq %d; the root's record: status %v, dispatch status %v, phase %v, generation %d, seq %d, linger %v; slots %v; passes %d",
		admitted, got.Status, got.DispatchStatus, got.Phase, got.Generation, got.LastDispatchSeq, top.Status, top.DispatchStatus, top.Phase,
		top.Generation, top.LastDispatchSeq, top.LingerUntil, slotHolders(t, st.Pool()), passes.Load())
	for _, line := range strings.Split(logs.String(), "\n") {
		if strings.Contains(line, child) || strings.Contains(line, `"`+root+`"`) || strings.Contains(line, "owed pass") || strings.Contains(line, "retained listing") {
			t.Logf("PROBE log: %s", line)
		}
	}
	if !admitted {
		t.Errorf("PROBE: native custody did not admit %s after the listing moved it to todo", child)
	}
}
