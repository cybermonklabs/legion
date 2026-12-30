package daemon

import (
	"context"
	"encoding/json"
	"net/http"
	"strconv"
	"sync"
	"testing"
	"time"

	"github.com/jackc/pgx/v5"

	"github.com/sjawhar/legion/daemon/internal/api"
	"github.com/sjawhar/legion/daemon/internal/claim"
	"github.com/sjawhar/legion/daemon/internal/config"
	"github.com/sjawhar/legion/daemon/internal/dispatch"
	"github.com/sjawhar/legion/daemon/internal/intake"
	"github.com/sjawhar/legion/daemon/internal/phase"
	"github.com/sjawhar/legion/daemon/internal/record"
	"github.com/sjawhar/legion/daemon/internal/testwait"
	"github.com/sjawhar/legion/daemon/internal/workflow"
	"github.com/sjawhar/legion/daemon/internal/workflow/workflowtest"
)

// TestANativeIssueStoppedNotificationAppliesTheStopOnceThroughTheIssueWorker publishes the
// issue.stopped event Dispatch queues on a recipient of another project's stop, in the envelope
// Envoy publishes, to the consumer the native lifecycle runs (HandoffIssue to the issue worker).
// The worker must apply it as the regular route's StopReached: the recipient is marked with the
// source of the stop, its working claim is released with the release row fencing older starts, and
// the (recipient, source, sequence) fence holds the source's sequence. A redelivery of the same
// event and a replay of the same source sequence under another event, after a resume, change
// nothing; a newer stop of the same source, the control, stops the recipient again. The first
// notice arrives while Dispatch cannot serve the recipient's history: the worker acknowledges it,
// takes nothing and owes a read, and that read takes the stop once the history is served. A notice
// does not move the recipient's cursor, so the worker reads the recipient's event log past it for a
// stop it missed: the stand-in then serves that log as Dispatch does, the person's resume among it.
func TestANativeIssueStoppedNotificationAppliesTheStopOnceThroughTheIssueWorker(t *testing.T) {
	t.Parallel()
	const source = "OTHER-1"
	r := newBusRig(t)
	key := r.key(1)
	r.seedRoot(r.rootAt(key, phase.Implementing))
	r.board.feed(key, 1)
	worker := mustProjectClaimToken(t, r.project, key, claim.RoleImplementer)
	r.seed("the implementer claim of "+key, func(ctx context.Context, tx pgx.Tx) error {
		_, err := tx.Exec(ctx, `insert into claims (token, project, tree, issue, role, generation, session, session_file,
			state, launch_failures, prompt_failures, prompt_retires, uncertain_streak)
			values ($1, $2, $3, $3, $4, 1, 'ses-worker', '/sessions/worker.jsonl', 'idle', 0, 0, 0, 0)`,
			string(worker), r.project, key, string(claim.RoleImplementer))
		return err
	})
	var mu sync.Mutex
	var history []json.RawMessage
	var revision int64
	status := "in_progress"
	served := false
	cutoverBoard(r, func(w http.ResponseWriter, req *http.Request) bool {
		mu.Lock()
		defer mu.Unlock()
		if cutoverSnapshot(req, key) {
			w.Header().Set("Content-Type", "application/json")
			if err := json.NewEncoder(w).Encode(dispatch.WorkflowSnapshot{Issue: key, Project: r.cfg.Project, Revision: revision,
				Open: true, Status: status, Labeled: true}); err != nil {
				t.Errorf("write workflow snapshot for %s: %v", key, err)
			}
			return true
		}
		after := req.URL.Query().Get("after")
		if req.Method != http.MethodGet || req.URL.Path != "/api/v1/issues/"+key+"/events" || after == "" || !served {
			return false
		}
		cursor, err := strconv.ParseInt(after, 10, 64)
		if err != nil {
			t.Errorf("invalid event page cursor %q: %v", after, err)
			w.WriteHeader(http.StatusBadRequest)
			return true
		}
		page, err := storedEventsPage(key, cursor, history)
		if err != nil {
			t.Error(err)
		}
		w.Header().Set("Content-Type", "application/json")
		if page.Events == nil {
			page.Events = []json.RawMessage{}
		}
		_ = json.NewEncoder(w).Encode(page.Events)
		return true
	})
	ctx, cancel := context.WithCancel(t.Context())
	defer cancel()
	client := dispatch.New(r.cfg.DispatchURL, api.DaemonAPIVersion(), nil)
	engine := workflow.New(r.records, workflow.Config{Project: r.cfg.Project, Steps: config.DesignGateRootIssues.Steps()}, quietLogger(), workflowtest.Core)
	w := &workflowRuntime{pool: r.st.Pool(), dispatch: client, dispatchProject: r.cfg.Project, records: r.records, engine: engine,
		log: quietLogger(), now: time.Now}
	queue, err := newTaskIssueQueue(w, client, func(context.Context, dispatch.WorkflowSnapshot, intake.IssueHint) error { return nil })
	if err != nil {
		t.Fatal(err)
	}
	queue.lifecycleHandlers = []intake.Handler{engine}
	consumers := startTaskQueueReceiver(t, ctx, r, client, queue.offer)
	defer consumers.Close()

	keep := func(event busEvent) busEvent {
		mu.Lock()
		defer mu.Unlock()
		r.store(event)
		history, revision = append(history, event.raw()), event.Seq
		return event
	}
	stop := func(seq, bySeq int64) busEvent {
		return keep(r.event(key, intake.StopReachedEventType, seq, busPerson, map[string]any{"by": source, "by_seq": bySeq, "cause": "backlog"}))
	}
	deliver := func(event busEvent) {
		t.Helper()
		r.handled(r.publish(event))
	}
	fence := func() int64 {
		t.Helper()
		var seen map[string]record.StopSeen
		r.seed("a read of the stops seen of "+key, func(ctx context.Context, tx pgx.Tx) error {
			var err error
			seen, err = record.NewStore().StopsSeen(ctx, tx, key)
			return err
		})
		return seen[source].BySeq
	}

	first := stop(2, 14)
	deliver(first)
	if got := r.recorded(key).StoppedBy; got != "" || r.processed(first.ID) || !queue.owesRetry() {
		t.Fatalf("the notice of a root whose history Dispatch does not serve left it stopped by %q, processed %t, retry owed %t; want nothing taken and one read owed",
			got, r.processed(first.ID), queue.owesRetry())
	}
	mu.Lock()
	served = true
	mu.Unlock()
	queue.retry(ctx)
	testwait.Eventually(t, "the read owed after the acknowledged notice to take the stop", func() bool {
		return r.processed(first.ID)
	})
	if got := r.recorded(key).StoppedBy; got != source {
		t.Fatalf("the native issue worker took %s's stop of %s and left it stopped by %q, want %s", source, key, got, source)
	}
	releases := releasesOf(t, r.st.Pool(), key, claim.RoleImplementer)
	if len(releases) != 1 || releases[0].fence != releases[0].row {
		t.Fatalf("the implementer releases of %s after the stop = %+v, want one release row whose id the claim fences its older starts at", key, releases)
	}
	if got := fence(); got != 14 {
		t.Fatalf("the stop fence of %s for %s holds sequence %d, want 14, the source's sequence of its stop", key, source, got)
	}
	if !r.processed(first.ID) {
		t.Fatalf("the stop event %d of %s is not recorded as applied", first.ID, key)
	}

	deliver(first)
	if again := releasesOf(t, r.st.Pool(), key, claim.RoleImplementer); len(again) != len(releases) {
		t.Fatalf("a redelivery of the same stop event queued releases %+v, want only %+v", again, releases)
	}

	// The recipient's person resumed it and it runs again: only the stop fence can now tell a replay
	// of the stop already applied from a stop not yet seen.
	keep(r.issueUpdated(key, "todo", 3))
	mu.Lock()
	status = "todo"
	mu.Unlock()
	r.seed("the resume of "+key, func(ctx context.Context, tx pgx.Tx) error {
		_, err := tx.Exec(ctx, `update issues set stopped_by = '', status = 'in_progress', phase = $2 where key = $1`, key, string(phase.Implementing))
		return err
	})
	before := releasesOf(t, r.st.Pool(), key, claim.RoleImplementer)
	deliver(stop(4, 14))
	if got := r.recorded(key).StoppedBy; got != "" {
		t.Fatalf("a replay of %s's stop at sequence 14 under another event stopped the resumed %s again (by %q), want the fence to refuse it", source, key, got)
	}
	if after := releasesOf(t, r.st.Pool(), key, claim.RoleImplementer); len(after) != len(before) {
		t.Fatalf("a replay of the applied stop queued releases %+v, want only %+v", after, before)
	}
	if got := fence(); got != 14 {
		t.Fatalf("the stop fence of %s for %s holds sequence %d after the replay, want 14", key, source, got)
	}

	deliver(stop(5, 15))
	if got := r.recorded(key).StoppedBy; got != source {
		t.Fatalf("control: a newer stop of %s at sequence 15 left the resumed %s stopped by %q, want %s", source, key, got, source)
	}
	if got := fence(); got != 15 {
		t.Fatalf("control: the stop fence of %s for %s holds sequence %d, want 15", key, source, got)
	}
}

func mustProjectClaimToken(t *testing.T, project, issue string, role claim.Role) claim.Token {
	t.Helper()
	token, err := claim.NewToken(project, issue, role)
	if err != nil {
		t.Fatal(err)
	}
	return token
}
