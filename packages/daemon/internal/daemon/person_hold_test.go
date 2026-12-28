package daemon

import (
	"bytes"
	"context"
	"encoding/json"
	"fmt"
	"log/slog"
	"net/http"
	"net/http/httptest"
	"slices"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/jackc/pgx/v5"

	"github.com/sjawhar/legion/daemon/internal/blockers"
	"github.com/sjawhar/legion/daemon/internal/claim"
	"github.com/sjawhar/legion/daemon/internal/dispatch"
	"github.com/sjawhar/legion/daemon/internal/intake"
	"github.com/sjawhar/legion/daemon/internal/phase"
	"github.com/sjawhar/legion/daemon/internal/record"
	"github.com/sjawhar/legion/daemon/internal/store"
	"github.com/sjawhar/legion/daemon/internal/supervise"
)

func seedPersonHold(t *testing.T, pool *store.Pool, issue string, generation int, task, reason string) {
	t.Helper()
	if _, err := pool.Exec(t.Context(), `insert into person_holds (conversion_id, issue, generation, plan_version, task, hold_reason, waits_for,
			held_at, captured_seq)
		select c.conversion_id, $1, $2, 1, $3, $4, '', now(), greatest(
			coalesce((select d.applied_seq from dispatch_issues d where d.key = $1), 0),
			coalesce((select i.last_dispatch_seq from issues i where i.key = $1), 0))
		from upgrade_cutover c where c.state <> 'reversed'`,
		issue, generation, task, reason); err != nil {
		t.Fatalf("record the person hold of %s task %q: %v", issue, task, err)
	}
}

func seedClaimHold(t *testing.T, pool *store.Pool, token claim.Token, issue string, role claim.Role) {
	t.Helper()
	if _, err := pool.Exec(t.Context(), `insert into claim_holds (conversion_id, token, class, project, tree, issue, role, tree_epoch,
			claim_generation, issue_generation, session, held_at)
		select c.conversion_id, $1, 'operator', 'legion', $2, $2, $3, 1, 1, 1, 'ses_held', now()
		from upgrade_cutover c where c.state <> 'reversed'`, string(token), issue, string(role)); err != nil {
		t.Fatalf("record the hold of %s: %v", token, err)
	}
}

func personHoldRows(t *testing.T, st *store.Store) []string {
	t.Helper()
	rows, err := st.Pool().Query(t.Context(), `select issue || '/' || task || '/' || coalesce(consumed_by, '-') || '/' || coalesce(consumption_id, '-')
		from person_holds order by issue, task`)
	if err != nil {
		t.Fatal(err)
	}
	got, err := pgx.CollectRows(rows, pgx.RowTo[string])
	if err != nil {
		t.Fatal(err)
	}
	return got
}

type lifecycleEvents struct {
	mu     sync.Mutex
	latest string
	status string
}

func (e *lifecycleEvents) move(id int64, actor, status, statusRole string) {
	e.mu.Lock()
	defer e.mu.Unlock()
	e.latest = fmt.Sprintf(`{"id":%[1]d,"seq":%[1]d,"type":"issue.updated","issue_key":%[2]q,
		"actor":%[3]s,"payload":{"key":%[2]q,"status":%[4]q,"status_role":%[5]q,"changed":["status"]}}`, id, custodyTestIssue, actor, status, statusRole)
	e.status = status
}

func lifecycleServer(t *testing.T, events *lifecycleEvents) *dispatch.HTTPClient {
	t.Helper()
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		events.mu.Lock()
		defer events.mu.Unlock()
		switch r.Method + " " + r.URL.Path {
		case "GET /api/v1/issues":
			writeOutsideTaskTestJSON(t, w, []dispatch.IssueSummary{})
		case "GET /api/v1/issues/" + custodyTestIssue + "/events":
			w.Header().Set("Content-Type", "application/json")
			_, _ = fmt.Fprintf(w, "[%s]", events.latest)
		case "GET /api/v2/issues/" + custodyTestIssue + "/workflow":
			writeOutsideTaskTestJSON(t, w, dispatch.WorkflowSnapshot{Issue: custodyTestIssue, Project: "LEGION", Revision: 9, Open: true,
				Status: events.status, Labeled: true})
		default:
			t.Errorf("unexpected Dispatch request %s %s", r.Method, r.URL.Path)
			http.NotFound(w, r)
		}
	}))
	t.Cleanup(server.Close)
	return dispatch.New(server.URL, 1, server.Client().Transport)
}

func lifecycleQueue(t *testing.T, st *store.Store, client *dispatch.HTTPClient) *taskIssueQueue {
	t.Helper()
	w := &workflowRuntime{pool: st.Pool(), bootStore: st, records: record.NewStore(), dispatch: client,
		dispatchProject: "LEGION", log: quietLogger(), now: time.Now}
	queue, err := newTaskIssueQueue(w, client, func(context.Context, dispatch.WorkflowSnapshot, intake.IssueHint) error { return nil })
	if err != nil {
		t.Fatal(err)
	}
	life, cancel := context.WithCancel(t.Context())
	cancel()
	queue.life = life
	w.taskIssues = queue
	return queue
}

func TestAPersonsTodoReleasesTheIssuesPersonHoldsOnce(t *testing.T) {
	t.Parallel()
	ctx := t.Context()
	st := taskCustodyTestStore(t)
	seedPersonHold(t, st.Pool(), custodyTestIssue, 1, "", "")
	seedPersonHold(t, st.Pool(), custodyTestIssue, 1, "build", "escalated")
	seedPersonHold(t, st.Pool(), custodyTestIssue, 0, "earlier", "")
	if _, err := st.Pool().Exec(ctx, `insert into issues (key, project, tree, title, phase, generation, status, rank, last_dispatch_seq)
		values ('LEGION-210', 'LEGION', 'LEGION-210', 'Other work', 'implementing', 1, 'in_progress', 'B', 1)`); err != nil {
		t.Fatal(err)
	}
	seedPersonHold(t, st.Pool(), "LEGION-210", 1, "other", "")
	events := &lifecycleEvents{}
	client := lifecycleServer(t, events)
	read := func(queue *taskIssueQueue, id int64) {
		t.Helper()
		if err := queue.reconcile(ctx, intake.IssueHint{Issue: custodyTestIssue, Kind: "issue.updated", Lifecycle: true, Revision: id, Event: id}); err != nil {
			t.Fatal(err)
		}
	}
	untouched := []string{
		"LEGION-209//-/-",
		"LEGION-209/build/-/-",
		"LEGION-209/earlier/-/-",
		"LEGION-210/other/-/-",
	}

	queue := lifecycleQueue(t, st, client)
	events.move(3, `{"kind":"user","id":"alice"}`, "backlog", "")
	read(queue, 3)
	if got := personHoldRows(t, st); !slices.Equal(got, untouched) {
		t.Fatalf("person holds after a person parked the issue = %q, want %q: only a todo releases them", got, untouched)
	}

	restarted := lifecycleQueue(t, st, client)
	events.move(4, `{"kind":"user","id":"alice"}`, "todo", "")
	read(restarted, 4)
	released := []string{
		"LEGION-209//person alice/dispatch-4",
		"LEGION-209/build/person alice/dispatch-4",
		"LEGION-209/earlier/-/-",
		"LEGION-210/other/-/-",
	}
	if got := personHoldRows(t, st); !slices.Equal(got, released) {
		t.Fatalf("person holds after a person's todo = %q, want %q: the todo releases the issue's own hold and its task's at its generation", got, released)
	}

	read(restarted, 4)
	events.move(5, `{"kind":"user","id":"bob"}`, "todo", "")
	read(restarted, 5)
	if got := personHoldRows(t, st); !slices.Equal(got, released) {
		t.Fatalf("person holds after the todo again and a later todo = %q, want %q: the first release stays the only one", got, released)
	}
}

func readPersonTodo(t *testing.T, queue *taskIssueQueue, events *lifecycleEvents, id int64, actor string) {
	t.Helper()
	events.move(id, actor, "todo", "")
	if err := queue.reconcile(t.Context(), intake.IssueHint{Issue: custodyTestIssue, Kind: "issue.updated", Lifecycle: true, Revision: id, Event: id}); err != nil {
		t.Fatal(err)
	}
}

func personHoldsByConversion(t *testing.T, st *store.Store) []string {
	t.Helper()
	rows, err := st.Pool().Query(t.Context(), `select c.state || '/' || h.generation || '/' || h.task || '/' || coalesce(h.consumption_id, '-')
		from person_holds h join upgrade_cutover c using (conversion_id) order by c.state, h.generation, h.task`)
	if err != nil {
		t.Fatal(err)
	}
	got, err := pgx.CollectRows(rows, pgx.RowTo[string])
	if err != nil {
		t.Fatal(err)
	}
	return got
}

func convertAgain(t *testing.T, st *store.Store) {
	t.Helper()
	for _, statement := range []string{
		`update upgrade_cutover set state = 'reversed', state_at = now() where state <> 'reversed'`,
		`insert into upgrade_cutover (state, recorded_versions, admission_contract) values ('converted', '{}', 'legion-upgrade-repair-1')`,
	} {
		if _, err := st.Pool().Exec(t.Context(), statement); err != nil {
			t.Fatal(err)
		}
	}
}

func TestAReplayedTodoConsumesNoHoldOfALaterConversion(t *testing.T) {
	t.Parallel()
	st := taskCustodyTestStore(t)
	seedPersonHold(t, st.Pool(), custodyTestIssue, 1, "", "")
	seedPersonHold(t, st.Pool(), custodyTestIssue, 1, "build", "")
	events := &lifecycleEvents{}
	client := lifecycleServer(t, events)
	const alice, bob = `{"kind":"user","id":"alice"}`, `{"kind":"user","id":"bob"}`
	queue := lifecycleQueue(t, st, client)
	readPersonTodo(t, queue, events, 4, alice)
	if got, want := personHoldsByConversion(t, st), []string{"native/1//dispatch-4", "native/1/build/dispatch-4"}; !slices.Equal(got, want) {
		t.Fatalf("person holds after a person's todo = %q, want %q", got, want)
	}
	convertAgain(t, st)
	seedPersonHold(t, st.Pool(), custodyTestIssue, 1, "", "")
	seedPersonHold(t, st.Pool(), custodyTestIssue, 1, "build", "")
	later := []string{"converted/1//-", "converted/1/build/-", "reversed/1//dispatch-4", "reversed/1/build/dispatch-4"}

	readPersonTodo(t, queue, events, 4, alice)
	if got := personHoldsByConversion(t, st); !slices.Equal(got, later) {
		t.Fatalf("person holds after the todo was read again = %q, want %q: the later conversion's holds stand", got, later)
	}
	if _, err := st.Pool().Exec(t.Context(), `delete from processed_events where source = 'dispatch' and event_id = 'dispatch-4'`); err != nil {
		t.Fatal(err)
	}
	readPersonTodo(t, lifecycleQueue(t, st, client), events, 4, alice)
	if got := personHoldsByConversion(t, st); !slices.Equal(got, later) {
		t.Fatalf("person holds after the todo was replayed with no mark of its first read = %q, want %q", got, later)
	}

	readPersonTodo(t, queue, events, 7, bob)
	if got, want := personHoldsByConversion(t, st), []string{"converted/1//dispatch-7", "converted/1/build/dispatch-7",
		"reversed/1//dispatch-4", "reversed/1/build/dispatch-4"}; !slices.Equal(got, want) {
		t.Fatalf("person holds after a later person's todo = %q, want %q", got, want)
	}
}

func TestATodoFromBeforeTheReadmissionConsumesNoHoldOfTheNewGeneration(t *testing.T) {
	t.Parallel()
	st := taskCustodyTestStore(t)
	if _, err := st.Pool().Exec(t.Context(), `update issues set generation = 2, readmitted_generation = 2, readmitted_seq = 6, last_dispatch_seq = 6
		where key = $1`, custodyTestIssue); err != nil {
		t.Fatal(err)
	}
	seedPersonHold(t, st.Pool(), custodyTestIssue, 2, "", "")
	seedPersonHold(t, st.Pool(), custodyTestIssue, 2, "build", "")
	events := &lifecycleEvents{}
	queue := lifecycleQueue(t, st, lifecycleServer(t, events))
	const bob = `{"kind":"user","id":"bob"}`

	readPersonTodo(t, queue, events, 3, bob)
	if got, want := personHoldsByConversion(t, st), []string{"native/2//-", "native/2/build/-"}; !slices.Equal(got, want) {
		t.Fatalf("person holds after a todo from before the re-admission at revision 6 = %q, want %q", got, want)
	}

	readPersonTodo(t, queue, events, 7, bob)
	if got, want := personHoldsByConversion(t, st), []string{"native/2//dispatch-7", "native/2/build/dispatch-7"}; !slices.Equal(got, want) {
		t.Fatalf("person holds after a todo after the re-admission = %q, want %q", got, want)
	}
}

func TestATodoFromBeforeAGenerationWithNoReadmissionMarkConsumesNoHoldOfIt(t *testing.T) {
	t.Parallel()
	ctx := t.Context()
	st := taskCustodyTestStore(t)
	if _, err := st.Pool().Exec(ctx, `update issues set generation = 2, last_dispatch_seq = 6 where key = $1`, custodyTestIssue); err != nil {
		t.Fatal(err)
	}
	issue, err := store.ReadOnly(ctx, st.Pool(), "read the issue", func(ctx context.Context, tx pgx.Tx) (*record.Issue, error) {
		return record.NewStore().Issue(ctx, tx, custodyTestIssue)
	})
	if err != nil || issue == nil || issue.Generation != 2 || issue.Readmitted() != nil {
		t.Fatalf("the issue = %+v, %v; want generation 2 begun with no re-admission mark", issue, err)
	}
	seedPersonHold(t, st.Pool(), custodyTestIssue, 2, "", "")
	seedPersonHold(t, st.Pool(), custodyTestIssue, 2, "build", "")
	events := &lifecycleEvents{}
	queue := lifecycleQueue(t, st, lifecycleServer(t, events))
	const bob = `{"kind":"user","id":"bob"}`

	readPersonTodo(t, queue, events, 3, bob)
	if got, want := personHoldsByConversion(t, st), []string{"native/2//-", "native/2/build/-"}; !slices.Equal(got, want) {
		t.Fatalf("person holds after a todo of revision 3, from before generation 2 began at revision 6 = %q, want %q", got, want)
	}

	readPersonTodo(t, queue, events, 7, bob)
	if got, want := personHoldsByConversion(t, st), []string{"native/2//dispatch-7", "native/2/build/dispatch-7"}; !slices.Equal(got, want) {
		t.Fatalf("person holds after a todo of revision 7 = %q, want %q", got, want)
	}
}

func TestAnOlderOrRepeatedTodoConsumesNoPersonHoldCapturedAfterANewerOne(t *testing.T) {
	t.Parallel()
	st := taskCustodyTestStore(t)
	seedPersonHold(t, st.Pool(), custodyTestIssue, 1, "", "")
	events := &lifecycleEvents{}
	client := lifecycleServer(t, events)
	mirrored := func() *taskIssueQueue {
		queue := lifecycleQueue(t, st, client)
		queue.lifecycleHandlers = []intake.Handler{blockers.NewMirror(record.NewStore(), "LEGION")}
		return queue
	}
	holds := func() []string {
		got := personHoldRows(t, st)
		slices.Sort(got)
		return got
	}
	const alice, bob = `{"kind":"user","id":"alice"}`, `{"kind":"user","id":"bob"}`
	readPersonTodo(t, mirrored(), events, 6, alice)
	if got, want := holds(), []string{"LEGION-209//person alice/dispatch-6"}; !slices.Equal(got, want) {
		t.Fatalf("person holds after a person's todo of revision 6 = %q, want %q", got, want)
	}
	seedPersonHold(t, st.Pool(), custodyTestIssue, 1, "", "")
	later := []string{"LEGION-209//-/-", "LEGION-209//person alice/dispatch-6"}

	if _, err := st.Pool().Exec(t.Context(), `delete from processed_events where source = 'dispatch' and event_id = 'dispatch-6'`); err != nil {
		t.Fatal(err)
	}
	readPersonTodo(t, mirrored(), events, 6, alice)
	if got := holds(); !slices.Equal(got, later) {
		t.Fatalf("person holds after the todo of revision 6 again, with no mark of its first read = %q, want %q", got, later)
	}
	readPersonTodo(t, mirrored(), events, 5, bob)
	if got := holds(); !slices.Equal(got, later) {
		t.Fatalf("person holds after a todo of revision 5, never applied, from before the hold was captured = %q, want %q", got, later)
	}
	readPersonTodo(t, mirrored(), events, 7, bob)
	if got, want := holds(), []string{"LEGION-209//person alice/dispatch-6", "LEGION-209//person bob/dispatch-7"}; !slices.Equal(got, want) {
		t.Fatalf("person holds after a todo of revision 7 = %q, want %q", got, want)
	}
}

func TestAPersonsTodoLogsEachPersonHoldCapturedAtItsRevisionOrLater(t *testing.T) {
	t.Parallel()
	st := taskCustodyTestStore(t)
	seedPersonHold(t, st.Pool(), custodyTestIssue, 1, "", "")
	seedPersonHold(t, st.Pool(), custodyTestIssue, 1, "build", "escalated")
	seedPersonHold(t, st.Pool(), custodyTestIssue, 1, "check", "escalated")
	held := map[string]int64{}
	for task, captured := range map[string]int64{"build": 6, "check": 5} {
		var id int64
		if err := st.Pool().QueryRow(t.Context(), `update person_holds set captured_seq = $3 where issue = $1 and task = $2 returning id`,
			custodyTestIssue, task, captured).Scan(&id); err != nil {
			t.Fatal(err)
		}
		held[task] = id
	}
	events := &lifecycleEvents{}
	queue := lifecycleQueue(t, st, lifecycleServer(t, events))
	var logs bytes.Buffer
	queue.work.log = slog.New(slog.NewJSONHandler(&logs, nil))
	type standing struct {
		Level       string `json:"level"`
		Task        string `json:"task"`
		Hold        int64  `json:"hold"`
		CapturedSeq int64  `json:"captured_seq"`
		TodoSeq     int64  `json:"todo_seq"`
	}
	lines := func() []standing {
		t.Helper()
		var got []standing
		for _, line := range strings.Split(strings.TrimSpace(logs.String()), "\n") {
			var entry struct {
				Msg string `json:"msg"`
				standing
			}
			if line == "" {
				continue
			}
			if err := json.Unmarshal([]byte(line), &entry); err != nil {
				t.Fatalf("decode the log line %q: %v", line, err)
			}
			if strings.HasPrefix(entry.Msg, "task queue: a person's todo leaves a person hold of the issue standing") {
				got = append(got, entry.standing)
			}
		}
		return got
	}
	const bob = `{"kind":"user","id":"bob"}`

	readPersonTodo(t, queue, events, 5, bob)

	if got, want := personHoldRows(t, st), []string{"LEGION-209//person bob/dispatch-5", "LEGION-209/build/-/-", "LEGION-209/check/-/-"}; !slices.Equal(got, want) {
		t.Fatalf("person holds after a todo of revision 5 = %q, want %q", got, want)
	}
	want := []standing{
		{Level: "INFO", Task: "build", Hold: held["build"], CapturedSeq: 6, TodoSeq: 5},
		{Level: "INFO", Task: "check", Hold: held["check"], CapturedSeq: 5, TodoSeq: 5},
	}
	if got := lines(); !slices.Equal(got, want) {
		t.Fatalf("the todo of revision 5 logged the holds it leaves standing as %+v, want %+v", got, want)
	}

	readPersonTodo(t, queue, events, 7, bob)

	if got := personHoldRows(t, st); slices.Contains(got, "LEGION-209/build/-/-") || slices.Contains(got, "LEGION-209/check/-/-") {
		t.Fatalf("person holds after a todo of revision 7 = %q, want every hold released", got)
	}
	if got := lines(); !slices.Equal(got, want) {
		t.Fatalf("after the todo of revision 7 the lines of holds left standing are %+v, want only the two of revision 5", got)
	}
}

func TestAControllersTodoConsumesNoPersonHoldAndLaunchesNothing(t *testing.T) {
	t.Parallel()
	h := newHeldLaunchRig(t, "build", "check")
	seedPersonHold(t, h.st.Pool(), custodyTestIssue, 1, "", "")
	seedPersonHold(t, h.st.Pool(), custodyTestIssue, 1, "build", "escalated")
	events := &lifecycleEvents{}
	queue := lifecycleQueue(t, h.st, lifecycleServer(t, events))
	move := func(id int64, actor, status, statusRole string) {
		t.Helper()
		events.move(id, actor, status, statusRole)
		if err := queue.reconcile(t.Context(), intake.IssueHint{Issue: custodyTestIssue, Kind: "issue.updated", Lifecycle: true, Revision: id, Event: id}); err != nil {
			t.Fatal(err)
		}
	}
	stopSource := func() string {
		t.Helper()
		source, err := h.st.IssueStopSource(t.Context(), custodyTestIssue)
		if err != nil {
			t.Fatal(err)
		}
		return source
	}
	const controller, alice = `{"kind":"session","id":"ctl-session"}`, `{"kind":"user","id":"alice"}`
	standing := []string{"LEGION-209//-/-", "LEGION-209/build/-/-"}
	w := h.runtime()

	move(3, controller, "todo", "controller")
	if got := personHoldRows(t, h.st); !slices.Equal(got, standing) {
		t.Fatalf("person holds after the controller's todo = %q, want %q: only a person's todo releases them", got, standing)
	}
	h.launch(w, "build")
	h.launch(w, "check")
	h.wantSpawns("after the controller's todo", map[string]int{"build": 0, "check": 0})

	move(4, alice, "backlog", "")
	move(5, controller, "todo", "controller")
	if got := stopSource(); got != custodyTestIssue {
		t.Fatalf("stop source after a person's backlog and the controller's todo = %q, want %s", got, custodyTestIssue)
	}
	if got := personHoldRows(t, h.st); !slices.Equal(got, standing) {
		t.Fatalf("person holds after the controller's todo of the stopped root = %q, want %q", got, standing)
	}

	move(6, alice, "todo", "")
	if got := stopSource(); got != "" {
		t.Fatalf("stop source after a person's todo = %q, want none", got)
	}
	released := []string{"LEGION-209//person alice/dispatch-6", "LEGION-209/build/person alice/dispatch-6"}
	if got := personHoldRows(t, h.st); !slices.Equal(got, released) {
		t.Fatalf("person holds after a person's todo = %q, want %q", got, released)
	}
	h.launch(w, "build")
	h.launch(w, "check")
	h.wantSpawns("after a person's todo released the holds", map[string]int{"build": 1, "check": 1})
}

func TestAControllersTodoReleasesAStoppedChildAndNoPersonHoldOfIt(t *testing.T) {
	t.Parallel()
	const root, child = "LEGION-896", "LEGION-897"
	for _, tc := range []struct {
		name, actorKind, actor, statusRole string
		holds                              []string
	}{
		{name: "the controller", actorKind: "session", actor: "bound-controller", statusRole: "controller",
			holds: []string{"LEGION-897//-/-", "LEGION-897/build/-/-"}},
		{name: "a person", actorKind: "user", actor: "a-person",
			holds: []string{"LEGION-897//person a-person/dispatch-301", "LEGION-897/build/person a-person/dispatch-301"}},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			ctx := t.Context()
			st := openOutboxStore(t, isolatedOutboxPool(t))
			if _, err := st.Pool().Exec(ctx, `insert into issues (key, tree, parent, project, title, phase, generation, status, rank, last_dispatch_seq, stopped_by)
				values ($1, $1, null, 'LEGION', 'Root', 'implementing', 1, 'in_progress', 'B', 14, ''),
					($2, $1, $1, 'LEGION', 'Child', 'implementing', 1, 'backlog', 'B', 14, $2)`, root, child); err != nil {
				t.Fatal(err)
			}
			seedPersonHold(t, st.Pool(), child, 1, "", "")
			seedPersonHold(t, st.Pool(), child, 1, "build", "")
			raw, err := json.Marshal(map[string]any{
				"id": 301, "issue_key": child, "seq": 15, "type": "issue.updated", "notify": true,
				"created_at": time.Now().UTC(), "actor": map[string]string{"kind": tc.actorKind, "id": tc.actor},
				"payload": map[string]any{"key": child, "parent": root, "title": "Ready", "status": "todo", "rank": "B",
					"labels": []string{"legion"}, "status_role": tc.statusRole, "changed": []string{"status"}},
			})
			if err != nil {
				t.Fatal(err)
			}
			queue := &taskIssueQueue{work: &workflowRuntime{pool: st.Pool(), dispatch: &stoppedTaskEvent{issue: child, raw: raw},
				dispatchProject: "LEGION", projectID: "legion", records: record.NewStore(), log: quietLogger()}}
			snapshot := dispatch.WorkflowSnapshot{Issue: child, Project: "LEGION", Open: true, Labeled: true, Status: "todo", Revision: 15,
				Parent: &dispatch.WorkflowTaskReference{Issue: root, TaskKey: "default/child"}}
			if _, err := queue.applyLifecycle(ctx, snapshot, intake.IssueHint{Issue: child, Kind: "issue.updated", Event: 301, Revision: 15, Lifecycle: true}); err != nil {
				t.Fatal(err)
			}
			if got, err := st.IssueStopSource(ctx, child); err != nil || got != "" {
				t.Fatalf("%s's todo left %s stopped by %q (%v), want its stop released", tc.name, child, got, err)
			}
			if got := personHoldRows(t, st); !slices.Equal(got, tc.holds) {
				t.Fatalf("person holds after %s's todo = %q, want %q", tc.name, got, tc.holds)
			}
		})
	}
}

func TestAStartRowOfAHeldClaimOrTaskStaysPendingUntilItsHoldIsConsumed(t *testing.T) {
	t.Parallel()
	const heldIssue, freeIssue = "LEGION-208", "LEGION-211"
	for _, tc := range []struct {
		name    string
		task    string
		hold    func(t *testing.T, pool *store.Pool, token claim.Token)
		consume string
	}{
		{name: "the claim's hold", hold: func(t *testing.T, pool *store.Pool, token claim.Token) {
			seedClaimHold(t, pool, token, heldIssue, claim.RoleTester)
		}, consume: `update claim_holds set consumed_at = now(), consumed_by = 'operator', consumed_by_session = '', consumption_id = 'resume-1'
			where issue = 'LEGION-208' and consumed_at is null`},
		{name: "the person hold of the issue", hold: func(t *testing.T, pool *store.Pool, _ claim.Token) {
			seedPersonHold(t, pool, heldIssue, 1, "", "")
		}, consume: `update person_holds set consumed_at = now(), consumed_by = 'person alice', consumption_id = 'dispatch-4'
			where issue = 'LEGION-208' and consumed_at is null`},
		{name: "the person hold of the row's task", task: "a", hold: func(t *testing.T, pool *store.Pool, _ claim.Token) {
			seedPersonHold(t, pool, heldIssue, 1, "a", "escalated")
		}, consume: `update person_holds set consumed_at = now(), consumed_by = 'person alice', consumption_id = 'dispatch-4'
			where issue = 'LEGION-208' and consumed_at is null`},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			ctx := context.Background()
			pool := isolatedOutboxPool(t)
			records := record.NewStore()
			sup, rt := newOutboxSupervisor(t, "legion", t.TempDir())
			rt.InPod = true
			tokens := map[string]claim.Token{}
			machines := map[string]*supervise.Machine{}
			for _, key := range []string{heldIssue, freeIssue} {
				putOutboxIssue(t, pool, records, record.Issue{Key: key, Repo: "acme/widgets", DefaultBranch: "main", GitHubRepo: "acme/widgets",
					Project: "LEGION", Tree: key, Title: "root", Phase: phase.Testing, Generation: 1, Status: "testing", Rank: "U"})
				tokens[key] = mustClaimToken(t, key, claim.RoleTester)
				m, _, err := createPinnedForTest(t, sup, ctx, supervise.Claim{Token: tokens[key], Project: "legion", Tree: key, Issue: key,
					Role: claim.RoleTester, Generation: 1, State: supervise.StateQueued, Session: "ses_" + key, SessionFile: "/sessions/" + key + ".jsonl"})
				if err != nil {
					t.Fatal(err)
				}
				machines[key] = m
				step := phase.Testing
				if tc.task != "" {
					step = ""
				}
				enqueueOutbox(t, pool, records, mustOutboxRow(t, key, record.SuperviseRequest{Op: "start", Tree: key, Role: claim.RoleTester,
					Generation: 1, Phase: step, Task: "Carry on testing.", PlanTask: tc.task}, time.Now()))
			}
			var heldRowID int64
			if err := pool.QueryRow(ctx, `select id from outbox where issue = $1`, heldIssue).Scan(&heldRowID); err != nil {
				t.Fatal(err)
			}
			tc.hold(t, pool, tokens[heldIssue])
			seedPersonHold(t, pool, freeIssue, 1, "sibling", "")
			keyed, err := claim.AgentToken("legion", freeIssue, "change-a")
			if err != nil {
				t.Fatal(err)
			}
			seedClaimHold(t, pool, keyed, freeIssue, claim.RoleTester)
			runner := func(at time.Time) *outbox {
				return &outbox{pool: pool, dispatchProject: "LEGION", records: records, supervisor: sup, tokens: outboxTokens{}, project: "legion",
					stateDir: t.TempDir(), log: quietLogger(), now: func() time.Time { return at }, release: &projectRelease{}}
			}
			sweep := func(at time.Time) {
				t.Helper()
				runDue(t, runner(at), at.UTC())
				for _, m := range machines {
					m.Wait()
				}
			}
			at := time.Now()
			for n := 1; n <= 2; n++ {
				sweep(at)
				row, present := readHeldRow(t, pool, heldIssue)
				if !present || row.attempts != 0 || row.leased || !strings.Contains(row.lastError, "held") {
					t.Fatalf("sweep %d: the held start is present=%t with %s, want it pending, unleased, with no attempt, on its hold's wait", n, present, row)
				}
				if launches := len(resumesOf(rt, tokens[heldIssue])); launches != 0 {
					t.Fatalf("sweep %d: the held claim was launched %d times, want none", n, launches)
				}
				if launches := len(resumesOf(rt, tokens[freeIssue])); launches != 1 {
					t.Fatalf("sweep %d: the control claim, whose issue holds only a sibling task and a keyed claim of its role, was launched %d times, want once", n, launches)
				}
				at = at.Add(time.Hour)
			}
			if _, err := pool.Exec(ctx, tc.consume); err != nil {
				t.Fatal(err)
			}
			var id int64
			if err := pool.QueryRow(ctx, `select id from outbox where issue = $1`, heldIssue).Scan(&id); err != nil || id != heldRowID {
				t.Fatalf("the held start is row %d (%v), want row %d, the one queued before the hold was consumed", id, err, heldRowID)
			}
			sweep(at)
			if launches := len(resumesOf(rt, tokens[heldIssue])); launches != 1 {
				t.Fatalf("after its hold was consumed the claim was launched %d times, want once", launches)
			}
			if _, present := readHeldRow(t, pool, heldIssue); present {
				t.Fatal("the start row is still in the outbox after its claim launched")
			}
			if launches := len(resumesOf(rt, tokens[freeIssue])); launches != 1 {
				t.Fatalf("the control claim was launched %d times, want once", launches)
			}
		})
	}
}
