package daemon

import (
	"bytes"
	"context"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"sync"
	"testing"

	"github.com/sjawhar/legion/daemon/internal/admit"
	"github.com/sjawhar/legion/daemon/internal/api"
	"github.com/sjawhar/legion/daemon/internal/credential"
	"github.com/sjawhar/legion/daemon/internal/dispatch"
	"github.com/sjawhar/legion/daemon/internal/intake"
	"github.com/sjawhar/legion/daemon/internal/testwait"
)

type operatorParkBoard struct {
	dispatch.Client
	mu    sync.Mutex
	issue dispatch.Issue
	log   []json.RawMessage
}

func (b *operatorParkBoard) IssueRow(_ context.Context, key string) (dispatch.Issue, error) {
	b.mu.Lock()
	defer b.mu.Unlock()
	if key != b.issue.Key {
		return dispatch.Issue{}, &dispatch.Error{Status: http.StatusNotFound, Code: "NOT_FOUND", Message: key + " is not on the board"}
	}
	return b.issue, nil
}

func (b *operatorParkBoard) SetStatusAtKeyed(_ context.Context, reading dispatch.Issue, status, _ string) (dispatch.Issue, error) {
	b.mu.Lock()
	defer b.mu.Unlock()
	if reading.Key != b.issue.Key || reading.LastSeq != b.issue.LastSeq {
		return dispatch.Issue{}, &dispatch.Error{Status: http.StatusConflict, Code: "ISSUE_CHANGED", Message: "the issue changed"}
	}
	b.storeLocked(dispatch.Actor{Kind: "session", ID: dispatch.DaemonSession(b.issue.Key)}, status)
	return b.issue, nil
}

func (b *operatorParkBoard) move(actor dispatch.Actor, status string) int64 {
	b.mu.Lock()
	defer b.mu.Unlock()
	b.storeLocked(actor, status)
	return b.issue.LastSeq
}

func (b *operatorParkBoard) storeLocked(actor dispatch.Actor, status string) {
	b.issue.LastSeq++
	b.issue.Status = status
	b.log = append(b.log, nativeStatusMove(b.issue.Key, b.issue.LastSeq, actor, status, nil))
}

func (b *operatorParkBoard) IssueEvent(_ context.Context, key string, id int64) (json.RawMessage, bool, error) {
	b.mu.Lock()
	defer b.mu.Unlock()
	return storedEvent(b.log, key, id)
}

func (b *operatorParkBoard) EventsAfter(_ context.Context, _ string, after int64) ([]json.RawMessage, error) {
	b.mu.Lock()
	defer b.mu.Unlock()
	return b.logAfterLocked(after), nil
}

func (b *operatorParkBoard) EventsPage(_ context.Context, _ string, after int64) (dispatch.EventPage, error) {
	b.mu.Lock()
	defer b.mu.Unlock()
	return dispatch.EventPage{Events: b.logAfterLocked(after), Last: b.issue.LastSeq}, nil
}

func (b *operatorParkBoard) logAfterLocked(after int64) []json.RawMessage {
	if after >= int64(len(b.log)) {
		return []json.RawMessage{}
	}
	return append([]json.RawMessage{}, b.log[after:]...)
}

func (b *operatorParkBoard) seq() int64 {
	b.mu.Lock()
	defer b.mu.Unlock()
	return b.issue.LastSeq
}

// TestAnOperatorsCompletedParkRecordsTheHoldForTheNextPersonTodo: the operator moves the running,
// parentless task root writeRoot to icebox through the daemon's issue status route. Dispatch stores
// that write under the daemon's session at writeRoot's own 2, with no status_role, so its event
// alone does not show whose park it is. The route's own apply must end writeRoot's run and hold it
// at 2, the park's own sequence. The issue worker then handles the stored echo, and the hold stays
// at 2. An architect's todo at 3 is no authorized move back to todo, so the hold stays. The
// person's todo at 4 is later than the park, and it resumes writeRoot with exactly one new run.
// Control: the operator's todo of the running root is no stop, and it leaves the run alone.
func TestAnOperatorsCompletedParkRecordsTheHoldForTheNextPersonTodo(t *testing.T) {
	t.Parallel()
	t.Run("the operator's park", func(t *testing.T) {
		t.Parallel()
		rig := newOperatorParkRig(t)
		rig.operatorSets("icebox")
		park := rig.board.seq()
		held := func(when string) {
			t.Helper()
			got := readIssue(t, rig.w.pool, writeRoot)
			slotted := rig.slotted()
			if got.StoppedBy != writeRoot || got.StopSeq != park || got.Generation != 1 || got.ReadmittedSeq != 0 || slotted {
				t.Errorf("%s %s = stopped by %q at its own %d, generation %d, re-admitted at %d, slot held %t; "+
					"want its run ended and it held by its own park at %d, generation 1", writeRoot, when, got.StoppedBy, got.StopSeq,
					got.Generation, got.ReadmittedSeq, slotted, park)
			}
		}
		held("after the operator's park")

		rig.worker("icebox", park)
		held("after the issue worker handled the stored echo of the park")

		architect := rig.board.move(dispatch.Actor{Kind: "session", ID: "ses-" + writeRoot + "-architect"}, "todo")
		rig.worker("todo", architect)
		held("after its architect's todo")

		todo := rig.board.move(dispatch.Actor{Kind: "user", ID: "a-person"}, "todo")
		rig.worker("todo", todo)
		got := readIssue(t, rig.w.pool, writeRoot)
		if got.StoppedBy != "" || got.StopSeq != 0 || got.Generation != 2 || got.ReadmittedSeq != todo {
			t.Fatalf("%s after the person's todo at its own %d = stopped by %q at its own %d, generation %d, re-admitted at %d; "+
				"want no hold and exactly one new run: generation 2, re-admitted at %d", writeRoot, todo, got.StoppedBy, got.StopSeq,
				got.Generation, got.ReadmittedSeq, todo)
		}
		rig.worker("todo", todo)
		if again := readIssue(t, rig.w.pool, writeRoot); again.Generation != 2 || again.ReadmittedSeq != todo {
			t.Fatalf("%s after the person's todo at its own %d came again = generation %d, re-admitted at %d; want the one run at generation 2",
				writeRoot, todo, again.Generation, again.ReadmittedSeq)
		}
	})
	t.Run("control: the operator's todo of the running root", func(t *testing.T) {
		t.Parallel()
		rig := newOperatorParkRig(t)
		rig.operatorSets("todo")
		got := readIssue(t, rig.w.pool, writeRoot)
		if slotted := rig.slotted(); got.StoppedBy != "" || got.StopSeq != 0 || got.Generation != 1 || !slotted {
			t.Fatalf("%s after the operator's todo = stopped by %q at its own %d, generation %d, slot held %t; want it running: no hold, generation 1, its slot",
				writeRoot, got.StoppedBy, got.StopSeq, got.Generation, slotted)
		}
	})
}

type operatorParkRig struct {
	t        *testing.T
	w        *workflowRuntime
	board    *operatorParkBoard
	snaps    *heldChildSnapshots
	queue    *taskIssueQueue
	handlers []intake.Handler
	server   http.Handler
	operator string
}

func newOperatorParkRig(t *testing.T) *operatorParkRig {
	t.Helper()
	w, _, _ := writeBoard(t, "in_progress", 1, nil, nil)
	board := &operatorParkBoard{issue: dispatch.Issue{Key: writeRoot, Project: "CAPTURE", Title: writeRoot, Status: "in_progress", Rank: "A",
		HandedOver: true, Labels: []string{dispatch.LegionLabel}, ResolvedRepo: "acme/widgets", LastSeq: 1},
		log: []json.RawMessage{nativeStatusMove(writeRoot, 1, dispatch.Actor{Kind: "user", ID: "a-person"}, "in_progress", nil)}}
	w.dispatch = board
	handlers := admit.Handlers(w.records, "CAPTURE", w.engine, w.admission)
	w.handlers = handlers
	w.engine.UseTaskSynchronize()
	snaps := &heldChildSnapshots{snapshot: dispatch.WorkflowSnapshot{Issue: writeRoot, Project: "CAPTURE", Open: true, Labeled: true,
		Status: "in_progress", Revision: 1}}
	queue, err := newTaskIssueQueue(w, snaps, func(context.Context, dispatch.WorkflowSnapshot, intake.IssueHint) error { return nil })
	if err != nil {
		t.Fatal(err)
	}
	life, cancel := context.WithCancel(context.Background())
	t.Cleanup(cancel)
	ready := make(chan struct{})
	close(ready)
	queue.life, queue.ready, queue.lifecycleHandlers = life, ready, handlers
	w.taskIssues, w.life = queue, life
	grants := credential.New(nil)
	operator, err := grants.MintOperatorController(0)
	if err != nil {
		t.Fatal(err)
	}
	server := api.NewServer("127.0.0.1", 0, api.Options{Project: "capture", DispatchProject: "CAPTURE", Pool: w.pool, Record: w.records,
		Handlers: handlers, PrepareRepository: w.prepareObserved, Dispatch: board, Grants: grants, Log: quietLogger()}).Handler
	return &operatorParkRig{t: t, w: w, board: board, snaps: snaps, queue: queue, handlers: handlers, server: server, operator: operator.ID}
}

func (r *operatorParkRig) operatorSets(status string) {
	r.t.Helper()
	body, err := json.Marshal(api.IssueStatusRequest{GrantID: r.operator, Issue: writeRoot, Status: status, ExpectedSequence: r.board.seq()})
	if err != nil {
		r.t.Fatal(err)
	}
	answer := httptest.NewRecorder()
	r.server.ServeHTTP(answer, httptest.NewRequest(http.MethodPost, "/legion/v1/issues/status", bytes.NewReader(body)))
	if answer.Code != http.StatusOK {
		r.t.Fatalf("the operator's %s of %s = %d %s, want 200", status, writeRoot, answer.Code, answer.Body)
	}
	settleOwedPasses(r.t, r.w.pool, r.handlers...)
}

func (r *operatorParkRig) worker(status string, seq int64) {
	r.t.Helper()
	done := make(chan error, 1)
	r.snaps.at(status, seq)
	if !r.queue.offer(r.t.Context(), nativeLifecycleHint(writeRoot, seq), func(err error) { done <- err }) {
		r.t.Fatalf("the issue worker refused the event of %s at its own %d", writeRoot, seq)
	}
	if err := <-done; err != nil {
		r.t.Fatalf("the issue worker's apply of the %s of %s at its own %d: %v", status, writeRoot, seq, err)
	}
	testwait.Eventually(r.t, "the issue worker runs every read it woke", func() bool {
		r.queue.mu.Lock()
		defer r.queue.mu.Unlock()
		return len(r.queue.issues) == 0
	})
	settleOwedPasses(r.t, r.w.pool, r.handlers...)
}

func (r *operatorParkRig) slotted() bool {
	r.t.Helper()
	var slotted bool
	if err := r.w.pool.QueryRow(context.Background(), `select exists (select 1 from slots where issue = $1)`, writeRoot).Scan(&slotted); err != nil {
		r.t.Fatal(err)
	}
	return slotted
}
