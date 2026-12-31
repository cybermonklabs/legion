package daemon

import (
	"context"
	"encoding/json"
	"fmt"
	"net/http"
	"net/http/httptest"
	"net/url"
	"strconv"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/jackc/pgx/v5"

	"github.com/sjawhar/legion/daemon/internal/admit"
	"github.com/sjawhar/legion/daemon/internal/claim"
	"github.com/sjawhar/legion/daemon/internal/dispatch"
	"github.com/sjawhar/legion/daemon/internal/intake"
	"github.com/sjawhar/legion/daemon/internal/phase"
	"github.com/sjawhar/legion/daemon/internal/record"
	"github.com/sjawhar/legion/daemon/internal/runtime/fake"
	"github.com/sjawhar/legion/daemon/internal/store"
	"github.com/sjawhar/legion/daemon/internal/testpg"
	"github.com/sjawhar/legion/daemon/internal/treelifecycle"
)

const (
	relistListingFailedMsg  = "admission: a retained listing failed and rolled back alone"
	relistListingDroppedMsg = "admission: a retained listing failed in owed passes in a row and is dropped"
	relistOwedFailedMsg     = "admission: the owed pass failed"
)

type relistEvent struct {
	id, seq int64
	raw     json.RawMessage
}

// relistBoard is the fake Dispatch of the whole-daemon relist tests: the project's listing, each listed issue's row and
// workflow read, and each issue's numbered event log. It counts the reads of each issue's row.
type relistBoard struct {
	project string
	mu      sync.Mutex
	rows    []map[string]any
	events  map[string][]relistEvent
	shown   map[string]int
}

func (b *relistBoard) row(key string) map[string]any {
	for _, row := range b.rows {
		if row["key"] == key {
			return row
		}
	}
	return nil
}

func (b *relistBoard) shownReads(key string) int {
	b.mu.Lock()
	defer b.mu.Unlock()
	return b.shown[key]
}

func (b *relistBoard) serve(t *testing.T) string {
	t.Helper()
	server := httptest.NewServer(sharedScratchBroker().answersWhoami(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		b.mu.Lock()
		defer b.mu.Unlock()
		path := r.URL.Path
		var body any
		if r.Method == http.MethodGet {
			v1 := strings.TrimPrefix(path, "/api/v1/issues/")
			v2 := strings.TrimPrefix(path, "/api/v2/issues/")
			switch {
			case path == "/api/v1/issues":
				body = b.rows
			case path == "/api/v2/projects/"+b.project+"/rank-order":
				body = map[string]any{"project": b.project, "revision": 1, "keys": []string{}}
			case path == "/api/v2/projects/"+b.project+"/outside-task-grants":
				body = map[string]any{"grants": []any{}}
			case v1 != path && strings.HasSuffix(v1, "/events"):
				if key := strings.TrimSuffix(v1, "/events"); b.row(key) != nil {
					body = b.page(key, r.URL.Query())
				}
			case v2 != path && strings.HasSuffix(v2, "/workflow"):
				if row := b.row(strings.TrimSuffix(v2, "/workflow")); row != nil {
					body = b.snapshot(row)
				}
			case v2 != path && !strings.Contains(v2, "/"):
				body = b.show(v2)
			case v1 != path && !strings.Contains(v1, "/"):
				body = b.show(v1)
			}
		}
		if body == nil {
			if servedBootCall(t, w, r, b.project) {
				return
			}
			http.Error(w, "unavailable", http.StatusServiceUnavailable)
			return
		}
		w.Header().Set("Content-Type", "application/json")
		if err := json.NewEncoder(w).Encode(body); err != nil {
			t.Errorf("write Dispatch %s: %v", path, err)
		}
	})))
	t.Cleanup(server.Close)
	return server.URL
}

func (b *relistBoard) show(key string) any {
	row := b.row(key)
	if row == nil {
		return nil
	}
	b.shown[key]++
	shown := map[string]any{"project": b.project}
	for field, value := range row {
		shown[field] = value
	}
	return shown
}

func (b *relistBoard) snapshot(row map[string]any) dispatch.WorkflowSnapshot {
	key, status := row["key"].(string), row["status"].(string)
	labels, _ := row["labels"].([]string)
	snapshot := dispatch.WorkflowSnapshot{Issue: key, Project: b.project, Revision: row["last_seq"].(int64), Status: status,
		Open: status != record.DoneStatus, Labeled: dispatch.CarriesLegionLabel(labels)}
	if parent, found := row["parent"].(string); found && parent != "" {
		snapshot.Parent = &dispatch.WorkflowTaskReference{Issue: parent}
	}
	return snapshot
}

func (b *relistBoard) page(key string, query url.Values) []json.RawMessage {
	out := []json.RawMessage{}
	log := b.events[key]
	if ids := query.Get("ids"); ids != "" {
		for _, event := range log {
			if strconv.FormatInt(event.id, 10) == ids {
				out = append(out, event.raw)
			}
		}
		return out
	}
	if query.Get("order") == "desc" {
		before, _ := strconv.ParseInt(query.Get("before"), 10, 64)
		for i := len(log) - 1; i >= 0; i-- {
			if before == 0 || log[i].seq < before {
				out = append(out, log[i].raw)
			}
		}
		return out
	}
	after, _ := strconv.ParseInt(query.Get("after"), 10, 64)
	for _, event := range log {
		if event.seq > after {
			out = append(out, event.raw)
		}
	}
	return out
}

// relistIssueUpdated is an issue.updated event as Dispatch writes it: the payload carries the issue's parent (null for a
// root), its labels and the fields the change changed.
func relistIssueUpdated(project, key string, id, seq int64, status, rank, parent string, changed ...string) relistEvent {
	var under any
	if parent != "" {
		under = parent
	}
	payload := map[string]any{"key": key, "title": key, "status": status, "rank": rank, "labels": []string{dispatch.LegionLabel},
		"resolved_repo": "acme/widgets", "blocked_by": []string{}, "parent": under, "changed": changed}
	raw, err := json.Marshal(map[string]any{"id": id, "issue_key": key, "project": project, "seq": seq, "type": "issue.updated", "notify": true,
		"actor": map[string]any{"kind": "user", "id": "a-person"}, "created_at": time.Date(2026, 12, 30, 12, 0, int(seq), 0, time.UTC),
		"payload": payload})
	if err != nil {
		panic(err)
	}
	return relistEvent{id: id, seq: seq, raw: raw}
}

type relistDaemonRig struct {
	st          *store.Store
	board       *relistBoard
	logs        *syncBuffer
	root, moved string
}

// newRelistDaemonRig runs the whole daemon (a real PostgreSQL, a real NATS JetStream, a fake Dispatch over HTTP) on one
// Dispatch change it missed. root is a live root admitted in its own tree (todo, generation 1, a slot, Dispatch seq 1);
// moved is a done root of its own tree (generation 2, Dispatch seq 2). Dispatch's change at moved's seq 3 put moved under
// root and moved it to todo, so the boot's listing pass lists it and retains it for the owed pass. A trigger in the test
// database refuses the first refused writes of that move. The daemon lists a dropped listing's issue again 3 s after the
// drop.
func newRelistDaemonRig(t *testing.T, refused int) relistDaemonRig {
	t.Helper()
	cfg := workflowConfig(t, workflowNATS(t))
	project := cfg.Project
	root, moved := project+"-1", project+"-2"
	ctx := context.Background()
	st, err := testpg.OpenStore(ctx, cfg.PostgresDSN)
	if err != nil {
		t.Fatalf("open the store: %v", err)
	}
	t.Cleanup(func() { st.Close() })
	labels := []string{dispatch.LegionLabel}
	board := &relistBoard{project: project, events: map[string][]relistEvent{}, shown: map[string]int{}}
	board.rows = []map[string]any{
		{"key": root, "title": root, "status": "todo", "rank": "A", "labels": labels, "last_seq": int64(1), "resolved_repo": "acme/widgets",
			"blocked_by": []string{}},
		{"key": moved, "title": moved, "status": "todo", "rank": "B", "labels": labels, "last_seq": int64(3), "resolved_repo": "acme/widgets",
			"blocked_by": []string{}, "parent": root},
	}
	board.events[root] = []relistEvent{relistIssueUpdated(project, root, 9101, 1, "todo", "A", "", "status")}
	board.events[moved] = []relistEvent{
		relistIssueUpdated(project, moved, 9201, 1, "todo", "B", "", "status"),
		relistIssueUpdated(project, moved, 9202, 2, record.DoneStatus, "B", "", "status"),
		relistIssueUpdated(project, moved, 9203, 3, "todo", "B", root, "status", "parent"),
	}
	cfg.DispatchURL = board.serve(t)
	token, err := claim.ProjectToken(project)
	if err != nil {
		t.Fatal(err)
	}
	records := record.NewStore()
	now := time.Now().UTC().Truncate(time.Microsecond)
	if err := store.Transact(ctx, st.Pool(), func(ctx context.Context, tx pgx.Tx) error {
		live := record.Issue{Key: root, Repo: "acme/widgets", DefaultBranch: "main", GitHubRepo: "acme/widgets", Project: project, Tree: root,
			Title: root, Phase: phase.Admitted, Generation: 1, Status: "todo", DispatchStatus: "todo", HandedOver: true, Rank: "A", LastDispatchSeq: 1}
		done := record.Issue{Key: moved, Repo: "acme/widgets", DefaultBranch: "main", GitHubRepo: "acme/widgets", Project: project, Tree: moved,
			Title: moved, Phase: phase.Done, Generation: 2, Status: record.DoneStatus, DispatchStatus: record.DoneStatus, HandedOver: true, Rank: "B",
			TodoMoveSeq: 1, LastDispatchSeq: 2}
		for _, write := range []record.Issue{live, done} {
			if _, err := seedIssueAt(ctx, tx, records, write, write.Phase); err != nil {
				return err
			}
		}
		return records.PutSlot(ctx, tx, record.Slot{Issue: root, Index: 0, AdmittedAt: now})
	}); err != nil {
		t.Fatalf("record the live root and the done root: %v", err)
	}
	if _, err := st.OpenTreeLifecycle(ctx, token, root, treelifecycle.AuthorityWorkflow); err != nil {
		t.Fatalf("open the lifecycle of %s: %v", root, err)
	}
	for _, statement := range []string{
		`create sequence relist9179_move_tries`,
		fmt.Sprintf(`create function relist9179_refuse_move() returns trigger language plpgsql security definer as $$
begin
  if nextval('relist9179_move_tries') <= %d then
    raise exception 'relist9179: the test database refuses the move of %% under %%, try %%', new.key, new.parent, currval('relist9179_move_tries');
  end if;
  return new;
end $$`, refused),
		fmt.Sprintf(`create trigger relist9179_refuse_move before insert or update on issues for each row when (new.key = '%s' and new.parent = '%s') execute function relist9179_refuse_move()`,
			moved, root),
	} {
		if _, err := st.Pool().Exec(ctx, statement); err != nil {
			t.Fatalf("prepare the test database: %s: %v", statement, err)
		}
	}
	o := fakeRuntime(fake.NewRuntime(), &built{})
	o.workflowTokens = &workflowTokenRecorder{}
	o.retainedRelistAfter = 3 * time.Second
	logs := &syncBuffer{}
	startDaemonLogging(t, cfg, o, jsonLogger(logs))
	return relistDaemonRig{st: st, board: board, logs: logs, root: root, moved: moved}
}

// await polls holds every 100 ms for up to within, and fails the test with what and the log if it never holds.
func (r relistDaemonRig) await(t *testing.T, what string, within time.Duration, holds func() bool) {
	t.Helper()
	deadline := time.Now().Add(within)
	for !holds() {
		if time.Now().After(deadline) {
			r.state(t)
			t.Fatalf("%s: not within %s\nlog:\n%s", what, within, r.logs.String())
		}
		time.Sleep(100 * time.Millisecond)
	}
}

func (r relistDaemonRig) tries(t *testing.T) int64 {
	t.Helper()
	var tries int64
	if err := r.st.Pool().QueryRow(context.Background(), `select case when is_called then last_value else 0 end from relist9179_move_tries`).Scan(&tries); err != nil {
		t.Fatalf("read the writes of the move the trigger saw: %v", err)
	}
	return tries
}

func (r relistDaemonRig) lines(t *testing.T, prefix string) int {
	t.Helper()
	n := 0
	for _, raw := range strings.Split(r.logs.String(), "\n") {
		var line map[string]any
		if raw == "" || json.Unmarshal([]byte(raw), &line) != nil {
			continue
		}
		if msg, _ := line["msg"].(string); strings.HasPrefix(msg, prefix) {
			n++
		}
	}
	return n
}

func (r relistDaemonRig) state(t *testing.T) {
	t.Helper()
	got := readIssue(t, r.st.Pool(), r.moved)
	if got == nil {
		t.Logf("record of %s: none", r.moved)
		return
	}
	parent := "<none>"
	if got.Parent != nil {
		parent = *got.Parent
	}
	t.Logf("record of %s: tree %s, parent %s, phase %s, generation %d, status %s, cursor %d; trigger saw %d writes of the move; %d reads of its row; lines: %d listing failed, %d dropped, %d relists, %d owed-pass failures",
		r.moved, got.Tree, parent, got.Phase, got.Generation, got.Status, got.LastDispatchSeq, r.tries(t), r.board.shownReads(r.moved),
		r.lines(t, relistListingFailedMsg), r.lines(t, relistListingDroppedMsg), r.lines(t, retainedRelistMsg), r.lines(t, relistOwedFailedMsg))
}

// TestADroppedRetainedListingIsListedAgainAndAppliesThroughTheDaemon: the test database refuses the move of a done root
// under a live root six times, so admission drops its retained listing; then it refuses nothing. 3 s after the drop
// (the daemon's 5 min, shortened) the daemon reads the issue again, the listing is queued again and the next owed pass
// applies the move. Before INFRA-9179's relist the dropped listing waited for the next listing of its issue.
func TestADroppedRetainedListingIsListedAgainAndAppliesThroughTheDaemon(t *testing.T) {
	t.Parallel()
	r := newRelistDaemonRig(t, 6)
	r.await(t, "the drop of the retained listing at the sixth failure", 3*time.Minute, func() bool { return r.lines(t, relistListingDroppedMsg) == 1 })
	if n := r.lines(t, retainedRelistMsg); n != 0 {
		t.Fatalf("the relist came with the drop (%d lines); want it 3 s after", n)
	}
	r.await(t, "the move applied after the relist", time.Minute, func() bool {
		got := readIssue(t, r.st.Pool(), r.moved)
		return got != nil && got.Parent != nil && *got.Parent == r.root && got.Status == "todo" && got.LastDispatchSeq == 3
	})
	r.state(t)
	if n := r.lines(t, retainedRelistMsg); n != 1 {
		t.Fatalf("the daemon wrote %d lines %q, want one for the one drop\nlog:\n%s", n, retainedRelistMsg, r.logs.String())
	}
	if got := readIssue(t, r.st.Pool(), r.moved); got.Phase != phase.Admitted {
		t.Fatalf("%s after the move is in phase %s, want admitted under the live root", r.moved, got.Phase)
	}
	if n := r.lines(t, relistListingDroppedMsg); n != 1 {
		t.Fatalf("%d dropped lines, want the one", n)
	}
	if n := r.lines(t, relistOwedFailedMsg); n != 0 {
		t.Fatalf("%d owed-pass failure lines, want none: the listing fails alone", n)
	}
}

// TestADroppedListingWhoseIssueIsClosedAgainBeforeTheRelistTakesTheCloseAndNoMove: the listing is dropped as above, and
// before the relist Dispatch takes the issue out of the live tree and closes it again (seq 4: done, a root), as when the
// move is undone. The relist reads the issue once more. That listing of a handed-over done root is one admission
// retains (NeedsRetainedListing), so it is queued and the owed pass applies it: the record takes seq 4 and stays a done
// root at generation 2. The trigger sees no further write of the move, and no retained-listing line or owed-pass
// failure follows. A relist of an issue that no longer needs the dropped listing applies the issue's current state.
func TestADroppedListingWhoseIssueIsClosedAgainBeforeTheRelistTakesTheCloseAndNoMove(t *testing.T) {
	t.Parallel()
	r := newRelistDaemonRig(t, 1000)
	r.await(t, "the drop of the retained listing at the sixth failure", 3*time.Minute, func() bool { return r.lines(t, relistListingDroppedMsg) == 1 })
	dropped := r.tries(t)
	r.board.mu.Lock()
	row := r.board.row(r.moved)
	row["status"], row["last_seq"] = record.DoneStatus, int64(4)
	delete(row, "parent")
	r.board.events[r.moved] = append(r.board.events[r.moved],
		relistIssueUpdated(r.board.project, r.moved, 9204, 4, record.DoneStatus, "B", "", "status", "parent"))
	before := r.board.shown[r.moved]
	r.board.mu.Unlock()
	stored := readIssue(t, r.st.Pool(), r.moved)
	closed := intake.DispatchIssue{Key: r.moved, ResolvedRepo: "acme/widgets", Seq: 4, Type: "issue.updated", Status: record.DoneStatus,
		Title: r.moved, Rank: "B", HandedOver: true, StatusChanged: true}
	if stored == nil || !admit.NeedsRetainedListing(stored, closed) {
		t.Fatalf("the listing of %s at seq 4 is not one admission retains for the record %+v: the case's premise", r.moved, stored)
	}
	if n := r.lines(t, retainedRelistMsg); n != 0 {
		t.Fatalf("the relist came before the board changed (%d lines); the 3 s wait did not hold", n)
	}
	r.await(t, "the relist line", time.Minute, func() bool { return r.lines(t, retainedRelistMsg) == 1 })
	r.await(t, "the relist's read of the issue", time.Minute, func() bool { return r.board.shownReads(r.moved) > before })
	time.Sleep(10 * time.Second)
	r.state(t)
	t.Logf("reads of %s's row after the board changed: %d", r.moved, r.board.shownReads(r.moved)-before)
	if tries := r.tries(t); tries != dropped {
		t.Fatalf("the trigger saw %d writes of the move, want the %d before the drop: the relist queued the listing again", tries, dropped)
	}
	if failed, dropped := r.lines(t, relistListingFailedMsg), r.lines(t, relistListingDroppedMsg); failed != 5 || dropped != 1 {
		t.Fatalf("%d listing-failed and %d dropped lines, want 5 and 1, all before the relist", failed, dropped)
	}
	if n := r.lines(t, relistOwedFailedMsg); n != 0 {
		t.Fatalf("%d owed-pass failure lines, want none", n)
	}
	got := readIssue(t, r.st.Pool(), r.moved)
	if got.Parent != nil || got.Status != record.DoneStatus || got.Phase != phase.Done || got.Generation != 2 || got.LastDispatchSeq != 4 {
		t.Fatalf("%s after the relist = parent %v, status %s, phase %s, generation %d, cursor %d; want the close at seq 4 taken: a done root, generation 2, cursor 4",
			r.moved, got.Parent, got.Status, got.Phase, got.Generation, got.LastDispatchSeq)
	}
}
