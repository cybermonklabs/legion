package daemon

import (
	"context"
	"errors"
	"log/slog"
	"net/http"
	"sync/atomic"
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
// nothing; a newer stop of the same source, the control, stops the recipient again. A notice does
// not move the recipient's cursor, so the worker reads the recipient's event log past it for a stop
// it missed: the Dispatch stand-in serves that log as Dispatch does, each event at its own sequence,
// the person's resume at 3 among them.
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
	var revision atomic.Int64
	cutoverBoard(r, func(w http.ResponseWriter, req *http.Request) bool {
		if cutoverSnapshot(req, key) {
			writeCutoverSnapshot(t, w, r.cfg.Project, key, revision.Load())
			return true
		}
		return false
	})
	ctx, cancel := context.WithCancel(t.Context())
	defer cancel()
	client := dispatch.New(r.cfg.DispatchURL, api.DaemonAPIVersion(), nil)
	engine := workflow.New(r.records, workflow.Config{Project: r.cfg.Project, Steps: config.DesignGateRootIssues.Steps()}, quietLogger(), workflowtest.Core)
	w := &workflowRuntime{pool: r.st.Pool(), dispatch: client, dispatchProject: r.cfg.Project, records: r.records, engine: engine,
		log: quietLogger(), now: time.Now}
	queue, err := newTaskIssueQueue(w, client, func(context.Context, dispatch.WorkflowSnapshot) error { return nil })
	if err != nil {
		t.Fatal(err)
	}
	queue.lifecycleHandlers = []intake.Handler{engine}
	consumers := startTaskQueueReceiver(t, ctx, r, client, queue.offer)
	defer consumers.Close()

	stop := func(seq, bySeq int64) busEvent {
		event := r.event(key, intake.StopReachedEventType, seq, busPerson, map[string]any{"by": source, "by_seq": bySeq, "cause": "backlog"})
		r.store(event)
		revision.Store(seq)
		return event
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
	r.store(r.issueUpdated(key, "todo", 3))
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

func requireMissingStopWarning(t *testing.T, r *busRig) {
	key := r.key(1)
	r.seedRoot(r.rootAt(key, phase.Implementing))
	r.store(r.issueUpdated(key, "in_progress", 2))
	r.board.feed(key, 2)
	missing := r.event(key, intake.StopReachedEventType, 2, busPerson,
		map[string]any{"by": "OTHER-1", "by_seq": 14, "cause": "backlog"})

	ctx, cancel := context.WithCancel(t.Context())
	defer cancel()
	client := dispatch.New(r.cfg.DispatchURL, api.DaemonAPIVersion(), nil)
	log := slog.New(slog.NewJSONHandler(r.logs, nil))
	work := &workflowRuntime{pool: r.st.Pool(), records: r.records, dispatch: client, dispatchProject: r.cfg.Project, log: log}
	var attempts atomic.Int32
	applyErr := errors.New("the issue snapshot could not be applied")
	queue, err := newTaskIssueQueue(work, client, func(context.Context, dispatch.WorkflowSnapshot) error {
		if attempts.Add(1) == 1 {
			return applyErr
		}
		return nil
	})
	if err != nil {
		t.Fatal(err)
	}
	consumers := startTaskQueueReceiver(t, ctx, r, client, queue.offer, func(spec *intake.ConsumerSpec) {
		spec.Logger = log
		spec.NakDelay = time.Second
	})
	defer consumers.Close()

	r.handled(r.publish(missing))
	if got := attempts.Load(); got != 2 {
		t.Fatalf("the issue worker tried to apply the snapshot %d times; want the failure and the retry", got)
	}
	if got := r.board.idReadsOf(missing.ID); len(got) != 2 || got[0].Issue != key || got[1].Issue != key {
		t.Fatalf("Dispatch read the missing stop %d as %v; want two reads of %s", missing.ID, got, key)
	}
	subject := dispatchSubject(key, missing.Type)
	if drops := r.lines(intake.DispatchEventNotStoredLine, map[string]any{"event_id": intake.DispatchEventID(missing.ID)}); len(drops) != 1 {
		t.Fatalf("the missing stop produced %d drop warnings: %v; want one after the retry", len(drops), drops)
	}
	if line := r.assertOneNotStoredWarning(subject, missing.ID); line["project"] != "" {
		t.Fatalf("the missing stop's warning says project %v, want the empty project of an issue event: %v", line["project"], line)
	}
	retryEvent := float64(missing.ID)
	dropEvent := intake.DispatchEventID(missing.ID)
	var warnings []map[string]any
	for _, line := range loggedMessages(t, r.logs.String(), "intake: ") {
		isDrop := line["msg"] == intake.DispatchEventNotStoredLine && line["event_id"] == dropEvent
		if line["subject"] == subject && (line["event"] == retryEvent || isDrop) {
			warnings = append(warnings, line)
		}
	}
	if len(warnings) != 2 || warnings[0]["event"] != retryEvent || warnings[0]["level"] != "WARN" ||
		warnings[0]["delivered"] != float64(1) ||
		warnings[1]["msg"] != intake.DispatchEventNotStoredLine {
		t.Fatalf("warnings for %s = %v; want a retry warning followed by a drop warning", subject, warnings)
	}
	if r.processed(missing.ID) {
		t.Fatalf("the missing stop %d was recorded as applied", missing.ID)
	}
}
