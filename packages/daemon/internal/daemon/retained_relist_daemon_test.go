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
	"github.com/sjawhar/legion/daemon/internal/bootprobe"
	"github.com/sjawhar/legion/daemon/internal/claim"
	"github.com/sjawhar/legion/daemon/internal/config"
	"github.com/sjawhar/legion/daemon/internal/dispatch"
	"github.com/sjawhar/legion/daemon/internal/dispatch/dispatchtest"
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

type relistBoard struct {
	project string
	mu      sync.Mutex
	rows    []map[string]any
	events  map[string][]relistEvent
	shown   map[string]int
	refuse  func(*http.Request) bool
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
		if b.refuse != nil && b.refuse(r) {
			http.Error(w, "unavailable", http.StatusServiceUnavailable)
			return
		}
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
			case path == "/api/v2/issues":
				body = dispatchtest.Page(r.URL.Query(), b.rows)
			case v2 != path && strings.HasSuffix(v2, "/events"):
				if key := strings.TrimSuffix(v2, "/events"); b.row(key) != nil {
					body = dispatchtest.Page(r.URL.Query(), b.page(key, r.URL.Query()))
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
	return dispatch.WorkflowSnapshot{Issue: key, Project: b.project, Revision: row["last_seq"].(int64), Status: status,
		Open: status != record.DoneStatus, Labeled: dispatch.CarriesLegionLabel(labels)}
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

func relistIssueUpdated(project, key string, labels []string, id, seq int64, status, rank, parent string, changed ...string) relistEvent {
	var under any
	if parent != "" {
		under = parent
	}
	payload := map[string]any{"key": key, "title": key, "status": status, "rank": rank, "labels": labels,
		"resolved_repo": "acme/widgets", "blocked_by": []string{}, "parent": under, "changed": changed}
	raw, err := json.Marshal(map[string]any{"id": id, "issue_key": key, "project": project, "seq": seq, "type": "issue.updated", "notify": true,
		"actor": map[string]any{"kind": "user", "id": "a-person"}, "created_at": time.Date(2026, 12, 30, 12, 0, int(seq), 0, time.UTC),
		"payload": payload})
	if err != nil {
		panic(err)
	}
	return relistEvent{id: id, seq: seq, raw: raw}
}

func relistCommented(project, key string, id, seq int64) relistEvent {
	raw, err := json.Marshal(map[string]any{"id": id, "issue_key": key, "project": project, "seq": seq, "type": "comment.created", "notify": true,
		"actor": map[string]any{"kind": "user", "id": "a-person"}, "created_at": time.Date(2026, 12, 30, 12, 0, int(seq), 0, time.UTC),
		"payload": map[string]any{"id": fmt.Sprintf("comment-%d", seq), "issue_key": key, "body": "Noted."}})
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
	deadline    time.Time
}

func newRelistDaemonRig(t *testing.T) relistDaemonRig {
	t.Helper()
	cfg := workflowConfig(t, workflowNATS(t))
	project := cfg.Project
	root, moved := project+"-1", project+"-2"
	labels := []string{dispatch.LegionLabel}
	board := &relistBoard{project: project, events: map[string][]relistEvent{}, shown: map[string]int{}}
	board.rows = []map[string]any{
		{"key": root, "title": root, "status": "todo", "rank": "A", "labels": labels, "last_seq": int64(1), "resolved_repo": "acme/widgets",
			"blocked_by": []string{}},
		{"key": moved, "title": moved, "status": "todo", "rank": "B", "labels": labels, "last_seq": int64(3), "resolved_repo": "acme/widgets",
			"blocked_by": []string{}, "parent": root},
	}
	board.events[root] = []relistEvent{relistIssueUpdated(project, root, labels, 9101, 1, "todo", "A", "", "status")}
	board.events[moved] = []relistEvent{
		relistIssueUpdated(project, moved, labels, 9201, 1, "todo", "B", "", "status"),
		relistIssueUpdated(project, moved, labels, 9202, 2, record.DoneStatus, "B", "", "status"),
		relistIssueUpdated(project, moved, labels, 9203, 3, "todo", "B", root, "status", "parent"),
	}
	done := record.Issue{Key: moved, Repo: "acme/widgets", DefaultBranch: "main", GitHubRepo: "acme/widgets", Project: project, Tree: moved,
		Title: moved, Phase: phase.Done, Generation: 2, Status: record.DoneStatus, DispatchStatus: record.DoneStatus, HandedOver: true, Rank: "B",
		TodoMoveSeq: 1, LastDispatchSeq: 2}
	return startRelistDaemon(t, cfg, board, root, done, fmt.Sprintf("new.key = '%s' and new.parent = '%s'", moved, root))
}

func newRelistChildRig(t *testing.T) relistDaemonRig {
	t.Helper()
	cfg := workflowConfig(t, workflowNATS(t))
	project := cfg.Project
	root, child := project+"-1", project+"-2"
	labels, unlabelled := []string{dispatch.LegionLabel}, []string{}
	board := &relistBoard{project: project, events: map[string][]relistEvent{}, shown: map[string]int{}}
	board.rows = []map[string]any{
		{"key": root, "title": root, "status": "todo", "rank": "A", "labels": labels, "last_seq": int64(1), "resolved_repo": "acme/widgets",
			"blocked_by": []string{}},
		{"key": child, "title": child, "status": "todo", "rank": "B", "labels": unlabelled, "last_seq": int64(4), "resolved_repo": "acme/widgets",
			"blocked_by": []string{}, "parent": root},
	}
	board.events[root] = []relistEvent{relistIssueUpdated(project, root, labels, 9101, 1, "todo", "A", "", "status")}
	board.events[child] = []relistEvent{
		relistIssueUpdated(project, child, unlabelled, 9201, 1, "todo", "B", root, "status"),
		relistIssueUpdated(project, child, unlabelled, 9202, 2, record.DoneStatus, "B", root, "status"),
		relistIssueUpdated(project, child, unlabelled, 9203, 3, "backlog", "B", root, "status"),
		relistIssueUpdated(project, child, unlabelled, 9204, 4, "todo", "B", root, "status"),
	}
	parent := root
	done := record.Issue{Key: child, Repo: "acme/widgets", DefaultBranch: "main", GitHubRepo: "acme/widgets", Project: project, Tree: root,
		Parent: &parent, Title: child, Phase: phase.Done, Generation: 2, Status: record.DoneStatus, DispatchStatus: record.DoneStatus, Rank: "B",
		TodoMoveSeq: 1, LastDispatchSeq: 2}
	return startRelistDaemon(t, cfg, board, root, done, fmt.Sprintf("new.key = '%s' and new.generation > 2", child))
}

func startRelistDaemon(t *testing.T, cfg config.Config, board *relistBoard, root string, moved record.Issue, refuses string) relistDaemonRig {
	t.Helper()
	ctx := context.Background()
	st, err := testpg.OpenStore(ctx, cfg.PostgresDSN)
	if err != nil {
		t.Fatalf("open the store: %v", err)
	}
	t.Cleanup(func() { st.Close() })
	cfg.DispatchURL = board.serve(t)
	token, err := claim.ProjectToken(cfg.Project)
	if err != nil {
		t.Fatal(err)
	}
	records := record.NewStore()
	now := time.Now().UTC().Truncate(time.Microsecond)
	if err := store.Transact(ctx, st.Pool(), func(ctx context.Context, tx pgx.Tx) error {
		live := record.Issue{Key: root, Repo: "acme/widgets", DefaultBranch: "main", GitHubRepo: "acme/widgets", Project: cfg.Project, Tree: root,
			Title: root, Phase: phase.Admitted, Generation: 1, Status: "todo", DispatchStatus: "todo", HandedOver: true, Rank: "A", LastDispatchSeq: 1}
		for _, write := range []record.Issue{live, moved} {
			if _, err := seedIssueAt(ctx, tx, records, write, write.Phase); err != nil {
				return err
			}
		}
		return records.PutSlot(ctx, tx, record.Slot{Issue: root, Index: 0, AdmittedAt: now})
	}); err != nil {
		t.Fatalf("record the live root and %s: %v", moved.Key, err)
	}
	if _, err := st.OpenTreeLifecycle(ctx, token, root, treelifecycle.AuthorityWorkflow); err != nil {
		t.Fatalf("open the lifecycle of %s: %v", root, err)
	}
	for _, statement := range []string{
		`create sequence relist9179_move_tries`,
		`create table relist9179_refusing (refusing boolean not null)`,
		`insert into relist9179_refusing values (true)`,
		`create function relist9179_refuse_move() returns trigger language plpgsql security definer as $$
begin
  perform nextval('relist9179_move_tries');
  if exists (select 1 from relist9179_refusing) then
    raise exception 'relist9179: the test database refuses the write of % at generation %, try %', new.key, new.generation, currval('relist9179_move_tries');
  end if;
  return new;
end $$`,
		fmt.Sprintf(`create trigger relist9179_refuse_move before insert or update on issues for each row when (%s) execute function relist9179_refuse_move()`, refuses),
	} {
		if _, err := st.Pool().Exec(ctx, statement); err != nil {
			t.Fatalf("prepare the test database: %s: %v", statement, err)
		}
	}
	o := fakeRuntime(fake.NewRuntime(), &built{})
	o.workflowTokens = &workflowTokenRecorder{}
	o.retainedRelistAfter = 3 * time.Second
	o.readRetry = &bootprobe.Retry{Initial: 500 * time.Millisecond, Max: 2 * time.Second}
	logs := &syncBuffer{}
	startDaemonLogging(t, cfg, o, jsonLogger(logs))
	return relistDaemonRig{st: st, board: board, logs: logs, root: root, moved: moved.Key, deadline: time.Now().Add(relistCaseBudget)}
}

const relistCaseBudget = 45 * time.Second

func (r relistDaemonRig) await(t *testing.T, what string, within time.Duration, holds func() bool) {
	t.Helper()
	deadline := time.Now().Add(within)
	if r.deadline.Before(deadline) {
		deadline = r.deadline
	}
	for !holds() {
		if time.Now().After(deadline) {
			r.state(t)
			t.Fatalf("%s: not within %s, or the case's %s after the daemon started\nlog:\n%s", what, within, relistCaseBudget, r.logs.String())
		}
		time.Sleep(100 * time.Millisecond)
	}
}

func (r relistDaemonRig) refuseNoMore(t *testing.T) {
	t.Helper()
	if _, err := r.st.Pool().Exec(context.Background(), `delete from relist9179_refusing`); err != nil {
		t.Fatalf("make the test database take the move: %v", err)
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
// under a live root until admission drops its retained listing; then it refuses nothing. 3 s after the drop (the
// daemon's 5 min, shortened) the daemon reads the issue again, the listing is queued again and the next owed pass
// applies the move.
func TestADroppedRetainedListingIsListedAgainAndAppliesThroughTheDaemon(t *testing.T) {
	t.Parallel()
	r := newRelistDaemonRig(t)
	r.await(t, "the drop of the retained listing at the sixth failure", 20*time.Second, func() bool { return r.lines(t, relistListingDroppedMsg) == 1 })
	r.refuseNoMore(t)
	if n := r.lines(t, retainedRelistMsg); n != 0 {
		t.Fatalf("the relist came with the drop (%d lines); want it 3 s after", n)
	}
	r.await(t, "the move applied after the relist", 20*time.Second, func() bool {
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
	r := newRelistDaemonRig(t)
	r.await(t, "the drop of the retained listing at the sixth failure", 20*time.Second, func() bool { return r.lines(t, relistListingDroppedMsg) == 1 })
	dropped := r.tries(t)
	r.board.mu.Lock()
	row := r.board.row(r.moved)
	row["status"], row["last_seq"] = record.DoneStatus, int64(4)
	delete(row, "parent")
	r.board.events[r.moved] = append(r.board.events[r.moved],
		relistIssueUpdated(r.board.project, r.moved, []string{dispatch.LegionLabel}, 9204, 4, record.DoneStatus, "B", "", "status", "parent"))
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
	r.await(t, "the relist line", 20*time.Second, func() bool { return r.lines(t, retainedRelistMsg) == 1 })
	r.await(t, "the relist's read of the issue", 10*time.Second, func() bool { return r.board.shownReads(r.moved) > before })
	r.await(t, "the close at seq 4 applied", 10*time.Second, func() bool {
		got := readIssue(t, r.st.Pool(), r.moved)
		return got != nil && got.LastDispatchSeq == 4
	})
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

// TestAnUnlabelledChildIsAdmittedAgainAfterARelistWhoseReadFails: a done child in a live tree, with no legion label and
// no task that names it, which Dispatch moved to backlog at 3 and to todo at 4. The test database refuses its
// readmission until admission drops its retained listing. The relist 3 s after the drop reads the issue, and
// Dispatch refuses that read of the child's event log once. The issue worker hands admission no such child, so only
// admission's own read of the issue admits it again, on the daemon's paced read retry (30 s, shortened to 500 ms
// here); no further listing of the project comes.
func TestAnUnlabelledChildIsAdmittedAgainAfterARelistWhoseReadFails(t *testing.T) {
	t.Parallel()
	r := newRelistChildRig(t)
	var refused, listed int
	var generationAtRefusal int64
	var readAtRefusal error
	r.board.mu.Lock()
	r.board.refuse = func(req *http.Request) bool {
		if r.lines(t, retainedRelistMsg) == 0 {
			return false
		}
		switch path := req.URL.Path; {
		case path == "/api/v2/issues" || path == "/api/v1/issues":
			listed++
		case refused == 0 && strings.HasSuffix(path, "/issues/"+r.moved+"/events"):
			refused++
			readAtRefusal = r.st.Pool().QueryRow(req.Context(), `select generation from issues where key = $1`, r.moved).Scan(&generationAtRefusal)
			return true
		}
		return false
	}
	r.board.mu.Unlock()
	readmitted := func() bool {
		got := readIssue(t, r.st.Pool(), r.moved)
		return got != nil && got.Generation == 3 && got.Status == "todo"
	}
	r.await(t, "the drop of the retained listing at the sixth failure", 20*time.Second, func() bool { return r.lines(t, relistListingDroppedMsg) == 1 })
	r.refuseNoMore(t)
	r.await(t, "the relist's refused read of the child's event log", 20*time.Second, func() bool {
		r.board.mu.Lock()
		defer r.board.mu.Unlock()
		return refused == 1
	})
	r.board.mu.Lock()
	generation, err := generationAtRefusal, readAtRefusal
	r.board.mu.Unlock()
	if err != nil || generation != 2 {
		t.Fatalf("%s at the relist's refused read of its event log: generation %d (%v); want 2, not admitted again yet: the case's premise", r.moved, generation, err)
	}
	r.await(t, "the child admitted again after the relist whose read failed", 20*time.Second, readmitted)
	r.state(t)
	got := readIssue(t, r.st.Pool(), r.moved)
	if got.TodoMoveSeq != 4 || got.ReadmittedSeq != 4 || got.LastDispatchSeq != 4 {
		t.Fatalf("%s after the readmission: move %d, re-admitted at %d, cursor %d; want the move at 4 taken", r.moved, got.TodoMoveSeq, got.ReadmittedSeq,
			got.LastDispatchSeq)
	}
	r.board.mu.Lock()
	defer r.board.mu.Unlock()
	if listed != 0 {
		t.Fatalf("the daemon listed the project %d times after the relist; want the child admitted again by its own read", listed)
	}
}

// TestAnUnlabelledChildWhoseWorkflowMovesOnDuringTheRelistIsReadAgain: the child of the test above, whose retained
// listing admission drops. The relist 3 s after the drop reads the issue at 4, and a person comments on the child at 5
// before the relist reads its workflow, so the workflow is newer than the issue read. No listing of the project follows,
// and the issue worker hands admission no such child, so admission owes its own read of the issue: the paced read retry
// (30 s, shortened to 500 ms here) reads it at 5, and the owed pass admits the child again on the move at 4.
func TestAnUnlabelledChildWhoseWorkflowMovesOnDuringTheRelistIsReadAgain(t *testing.T) {
	t.Parallel()
	r := newRelistChildRig(t)
	var listed, issueReads, readsAtComment int
	var served, servedAtComment int64
	var commented bool
	r.board.mu.Lock()
	r.board.refuse = func(req *http.Request) bool {
		if r.lines(t, retainedRelistMsg) == 0 {
			return false
		}
		switch path := req.URL.Path; {
		case path == "/api/v2/issues" || path == "/api/v1/issues":
			listed++
		case path == "/api/v2/issues/"+r.moved || path == "/api/v1/issues/"+r.moved:
			issueReads++
			served = r.board.row(r.moved)["last_seq"].(int64)
		case !commented && path == "/api/v2/issues/"+r.moved+"/workflow":
			commented, readsAtComment, servedAtComment = true, issueReads, served
			r.board.row(r.moved)["last_seq"] = int64(5)
			r.board.events[r.moved] = append(r.board.events[r.moved], relistCommented(r.board.project, r.moved, 9205, 5))
		}
		return false
	}
	r.board.mu.Unlock()
	r.await(t, "the drop of the retained listing at the sixth failure", 20*time.Second, func() bool { return r.lines(t, relistListingDroppedMsg) == 1 })
	r.refuseNoMore(t)
	r.await(t, "the comment on the child before the relist reads its workflow", 20*time.Second, func() bool {
		r.board.mu.Lock()
		defer r.board.mu.Unlock()
		return commented
	})
	r.board.mu.Lock()
	reads, seq := readsAtComment, servedAtComment
	r.board.mu.Unlock()
	if reads == 0 || seq != 4 {
		t.Fatalf("before the relist read the workflow of %s it read the issue %d times, the last at revision %d; want a read at 4: the case's premise",
			r.moved, reads, seq)
	}
	r.await(t, "the child admitted again after the comment", 20*time.Second, func() bool {
		got := readIssue(t, r.st.Pool(), r.moved)
		return got != nil && got.Generation == 3 && got.Status == "todo"
	})
	r.state(t)
	if got := readIssue(t, r.st.Pool(), r.moved); got.TodoMoveSeq != 4 || got.ReadmittedSeq != 4 || got.LastDispatchSeq != 5 {
		t.Fatalf("%s after the readmission: move %d, re-admitted at %d, cursor %d; want the move at 4 taken at the comment's 5", r.moved,
			got.TodoMoveSeq, got.ReadmittedSeq, got.LastDispatchSeq)
	}
	r.board.mu.Lock()
	defer r.board.mu.Unlock()
	if listed != 0 {
		t.Fatalf("the daemon listed the project %d times after the relist; want the child admitted again by its own read", listed)
	}
}

func TestZZTheChildIsAdmittedOnceItsWriteIsNoLongerRefused(t *testing.T) {
	t.Parallel()
	for _, tries := range []int64{1, 6, 15} {
		t.Run(fmt.Sprint(tries), func(t *testing.T) {
			t.Parallel()
			r := newRelistChildRig(t)
			count := func() int64 {
				var n int64
				var called bool
				if err := r.st.Pool().QueryRow(context.Background(), `select last_value, is_called from relist9179_move_tries`).Scan(&n, &called); err != nil {
					t.Fatal(err)
				}
				if !called {
					return 0
				}
				return n
			}
			r.await(t, "the refused tries", 25*time.Second, func() bool { return count() >= tries })
			r.refuseNoMore(t)
			lifted := time.Now()
			r.await(t, "the child admitted again once its write goes through", 20*time.Second, func() bool {
				got := readIssue(t, r.st.Pool(), r.moved)
				return got != nil && got.Generation == 3 && got.Status == "todo"
			})
			got := readIssue(t, r.st.Pool(), r.moved)
			t.Logf("ZZR tries=%d after=%s dropped=%d relists=%d generation=%d readmitted=%d move=%d cursor=%d stopped=%q", count(), time.Since(lifted).Round(time.Millisecond),
				r.lines(t, relistListingDroppedMsg), r.lines(t, retainedRelistMsg), got.Generation, got.ReadmittedSeq, got.TodoMoveSeq, got.LastDispatchSeq, got.StoppedBy)
		})
	}
}
