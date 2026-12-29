//go:build e2e

package daemon

import (
	"bytes"
	"context"
	"crypto/ecdsa"
	"crypto/elliptic"
	"crypto/rand"
	"debug/buildinfo"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"slices"
	"strconv"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"github.com/jackc/pgx/v5/pgxpool"
	"github.com/nats-io/nats.go"
	"github.com/nats-io/nats.go/jetstream"
	"github.com/sjawhar/envoy/cipherclient"
	"github.com/sjawhar/envoy/dispatchwire/report"
	"github.com/sjawhar/envoy/listenerwire"

	"github.com/sjawhar/legion/daemon/internal/claim"
	"github.com/sjawhar/legion/daemon/internal/dispatch"
	"github.com/sjawhar/legion/daemon/internal/runtime"
	"github.com/sjawhar/legion/daemon/internal/store"
	"github.com/sjawhar/legion/daemon/internal/testwait"
)

//nolint:paralleltest // The live rig restores the test process environment.
func TestNativeReturnedReportThroughEnvoyLive(t *testing.T) {
	const script = "scripts/e2e/recovery81-native-return-job.sh"
	const title = "Keep an exact report for a native implementation launch"
	binary, listenerBuild := currentNativeReturnListener(t)
	r := startRig(t, rigOptions{script: script, model: rigModelStandin, dispatch: true, withoutDesignGate: true, listenerBinary: binary})
	if listenerBuild != nil {
		writeNativeReturnJSON(t, r, "actual-native-return-listener.json", listenerBuild)
	}
	if r.listener == nil {
		t.Fatal("the proof requires the pinned Envoy Listener")
	}
	dispatchCall(t, r.scratch.base, http.MethodPost, "/api/v1/projects", map[string]string{"key": r.cfg.Project, "name": title}, nil)
	issue := firstMessageIssue(t, r, title, true)
	worker := r.token(issue, claim.RoleImplementer)
	wire := observeNativeReportWrites(t, r, issue)
	sends := observeReportDirectSends(t, r)
	client := firstMessageTaskClient(t, r, wire.origin)
	if r.cfg.DispatchTokenFile == "" {
		t.Fatal("the native tmux daemon has no startup credential file")
	}
	work := &lateCompletionLive{liveAgentProof: r.liveAgentProof, key: issue, home: r.home, profile: r.profile}
	work.initWorkspace(t.TempDir())
	repo := firstMessageLiveRepository
	repo.head = work.head
	seedFirstMessageTasks(t, r, client, issue, repo, false)
	assertNoFirstMessageClaim(t, r, worker)
	serveFirstMessageGitHub(t, r, issue, repo)

	before, err := client.WorkflowSnapshot(testwait.Context(t), issue)
	if err != nil || before.Plan == nil || before.PositionalPlan() {
		t.Fatalf("read the native plan before boot: %+v (%v)", before, err)
	}
	var task string
	for _, slot := range before.Tasks {
		if slot.ID == "implementer" && slot.Role == string(claim.RoleImplementer) && slot.Ready && slot.Attempt == "" {
			if task != "" {
				t.Fatal("the fixture has two ready native implementers")
			}
			task = slot.Key
		}
	}
	if task == "" {
		t.Fatal("the fixture has no ready native implementer")
	}
	model := newCompletionStandin(t, rigModelProvider, runtime.BackendOmp)
	pointFirstMessageModel(t, r, model.url)
	args := map[string]any{"op": "handoff_complete", "summary": handoffReportSummary, "report": work.report("implement")}
	first := model.arm(fmt.Sprintf("Work on task %s of %s as implementer.", task, issue), args, true)
	repeatArgs := map[string]any{"op": "handoff_complete", "summary": handoffReportSummary, "report": work.report("implement")}
	repeat := first.then(repeatArgs, true)
	// Keep the original model turn open across the restart. This call never sends a third report.
	park := repeat.then(map[string]any{"op": "read_record"}, true)
	const correctionMarker = "requires a correction to this implementation report"
	const correctionSummary = "Corrected implementation report from the original launch."
	correction := model.arm(correctionMarker, map[string]any{
		"op": "handoff_complete", "summary": correctionSummary, "report": work.report("corrected"),
	}, true)
	var parkedReturn *atomic.Pointer[nativeReturnCard]
	if binary != "" {
		parkedReturn = allowNativeReturnAfterPark(model, park, correction)
	}
	t.Cleanup(correction.release)
	t.Cleanup(first.release)
	t.Cleanup(repeat.release)
	t.Cleanup(park.release)
	recordOutboxWrites(t, r.st.Pool())

	r.boot()
	attempt, launch := firstMessageTaskAttempt(t, r, client, issue, claim.RoleImplementer)
	if attempt.TaskKey != task || attempt.PlanID != before.Plan.ID || launch.Number != 1 ||
		launch.Placement == nil || launch.ReportWriteRoute != report.DurableWriteRoute || launch.Retired {
		t.Fatalf("Dispatch returned the wrong native task launch: %+v %+v", attempt, launch)
	}
	identity := claim.TaskLaunch{Issue: issue, Task: task, Attempt: attempt.ID, Launch: launch.Number}
	var saved store.SavedTaskLaunch
	var pane *localPane
	r.await("the original native launch to bind its process and report session", handoffReportWait, func() bool {
		var found bool
		saved, found, err = r.st.LatestTaskLaunch(testwait.Context(t), issue, task, attempt.ID)
		if err != nil {
			t.Fatal(err)
		}
		pane = r.rt.current(worker)
		if !found || saved.Session == "" || pane == nil {
			return false
		}
		if saved.TaskLaunch != identity || saved.Claim != worker || saved.TeamRun != attempt.TeamRun || saved.BindingID == "" ||
			(launch.BindingID != "" && saved.BindingID != launch.BindingID) || saved.Session != launch.Session ||
			saved.ProcessGeneration != pane.spec.Generation || !pane.running() {
			t.Fatalf("the launch, Dispatch session and process disagree: %+v %+v", saved, launch)
		}
		return true
	})
	first.awaitReached(t, handoffReportWait)
	bindingID, err := composedReportBinding(first.task, composedWorkerStart{Issue: issue, Attempt: attempt.ID, Launch: launch.Number})
	if err != nil || bindingID != saved.BindingID || handoffTaskReport(t, first) == nil {
		t.Fatalf("the real model turn does not carry the native binding: %q (%v)", bindingID, err)
	}
	repeatArgs["task_report"] = args["task_report"]
	writeNativeReturnJSON(t, r, "original-native-launch.json", map[string]any{"daemon": saved, "dispatch": launch, "pid": pane.pid, "task_report": args["task_report"]})

	r.d.stop()
	if !pane.running() || r.rt.current(worker) != pane {
		t.Fatal("the daemon stop replaced the implementer process")
	}
	first.release()
	if result := first.awaitResult(t, handoffReportWait); result.isError {
		t.Fatalf("the original worker's native report failed: %s", result.text)
	}
	repeat.awaitReached(t, handoffReportWait)
	repeat.release()
	if result := repeat.awaitResult(t, handoffReportWait); result.isError {
		t.Fatalf("the original worker's keyed replay failed: %s", result.text)
	}
	park.awaitReached(t, handoffReportWait)
	writes := wire.snapshot()
	writeNativeReturnJSON(t, r, "authenticated-report-writes.json", writes)
	receipt := requireNativeReportWrites(t, writes, saved, work.head)
	acceptedEvent := requireOneNativeAcceptance(t, r, receipt)
	writeNativeReturnJSON(t, r, "dispatch-acceptance-event.json", acceptedEvent)

	read, exchange := signedNativeReceiptReader(t, r, wire.origin, saved)
	kept := read(receipt.ID)
	if kept.ID != receipt.ID || !kept.ForLaunch(issue, saved.Attempt, saved.Launch, saved.Session) ||
		kept.Status != report.Accepted || !kept.Facts.SameAs(receipt.Facts) {
		t.Fatalf("the exact receipt before restart differs from the accepted report: %+v", kept)
	}
	writeNativeReturnJSON(t, r, "receipt-before-restart.json", kept)

	const reason = "The source daemon requires a correction to this implementation report."
	noProof := client.ReturnRunReport(testwait.Context(t), issue, saved.Attempt, kept.ID, reason)
	wrong := saved.TaskLaunchProof
	wrong.BindingID = "00000000-0000-4000-8000-000000000001"
	wrongProof := client.ReturnTaskRunReport(testwait.Context(t), identity, saved.Session, wrong, kept.ID, reason)
	if !dispatchRefusalIs(noProof, http.StatusForbidden, "RUN_REPORT_FORBIDDEN") ||
		!dispatchRefusalIs(wrongProof, http.StatusForbidden, "RUN_REPORT_FORBIDDEN") {
		t.Fatalf("native return failed to fence absent and wrong binding proof: absent %v, wrong %v", noProof, wrongProof)
	}
	if still := read(kept.ID); still.Status != report.Accepted || still.Reason != "" {
		t.Fatalf("a refused return changed the receipt: %+v", still)
	}
	if err := client.ReturnTaskRunReport(testwait.Context(t), identity, saved.Session, saved.TaskLaunchProof, kept.ID, reason); err != nil {
		t.Fatalf("the source daemon could not return its exact native receipt: %v", err)
	}
	if err := client.ReturnTaskRunReport(testwait.Context(t), identity, saved.Session, saved.TaskLaunchProof, kept.ID, reason); err != nil {
		t.Fatalf("the exact source daemon return was not replayable: %v", err)
	}
	returned := read(kept.ID)
	if returned.Status != report.Returned || returned.Reason != reason || !returned.ForLaunch(issue, saved.Attempt, saved.Launch, saved.Session) ||
		!returned.Facts.SameAs(kept.Facts) || returned.HandoffID != kept.HandoffID || returned.HandoffVersion != kept.HandoffVersion {
		t.Fatalf("the named disposition changed the original report or its binding: before %+v, after %+v", kept, returned)
	}
	writeNativeReturnJSON(t, r, "receipt-returned-before-restart.json", returned)
	defer captureNativeReturnReadback(t, r, returned, sends)
	var trace *nativeReturnTrace
	var stored *jetstream.RawStreamMsg
	if binary != "" {
		trace = observeNativeReturnTrace(t, r, saved)
		defer trace.observe(t, r, "agent."+saved.Session+".report-return:"+returned.ID, sends, model, model.count(), correctionMarker)
	}

	r.boot()
	select {
	case <-sends.retry:
	case <-time.After(handoffReportWait):
		t.Fatal("the daemon did not retry the original receipt after the real Listener's first confirmation was withheld")
	}
	markedBefore := nativeReportReturnMarked(t, r, issue, returned.ID)
	sends.allowRetry()
	r.await("the real Listener to acknowledge both sends of the same native return", handoffReportWait, func() bool {
		return len(sends.snapshot()) >= 2
	})
	if trace != nil {
		stored = requireCurrentNativeReturnSends(t, r, trace, sends, returned)
		observed := sends.snapshot()[0].Response
		card := requireNativeReturnCardAuthority(t, observed, saved, returned)
		parkedReturn.Store(&card)
	}
	park.release()
	correction.awaitReached(t, handoffReportWait)
	words := returnedReportWords(t, correction.task)
	event := reportDirectPaneEvent(t, correction.task, words)
	if trace != nil {
		expected := parkedReturn.Load()
		if event != expected.event || words != expected.words {
			t.Fatalf("the correction turn did not select the exact stored return card: event %q, words %q", event, words)
		}
		parkResult := park.awaitResult(t, handoffReportWait)
		if parkResult.isError {
			t.Fatalf("the preserved parked tool result failed: %s", parkResult.text)
		}
		writeNativeReturnJSON(t, r, "original-native-correction-turn.json", map[string]any{"pid": pane.pid, "launch": saved,
			"event_id": event, "stream_sequence": stored.Sequence, "card": words, "model_turn": correction.task,
			"terminal_parked_call_id": park.id, "terminal_parked_result": parkResult.text})
	}
	correction.task = words
	proof := handoffTaskReport(t, correction)
	prefix, _, _ := strings.Cut(words, "\n\n"+handoffReportMarker)
	if proof == nil || proof.Run != saved.Attempt || uint64(proof.Launch) != saved.Launch || proof.BindingID != saved.BindingID ||
		proof.AfterReceipt != returned.ID || prefix != "Dispatch returned your report: "+reason {
		t.Fatalf("the original pane got the wrong native correction authority: %+v, %q", proof, words)
	}
	if binding, err := composedReportBinding(words, composedWorkerStart{Issue: issue, Attempt: saved.Attempt, Launch: saved.Launch}); err != nil || binding != saved.BindingID {
		t.Fatalf("the correction card did not retain the native reports route and binding: %q (%v)", binding, err)
	}
	if got, err := r.st.ReadTaskLaunch(testwait.Context(t), identity, saved.TeamRun); err != nil ||
		got.TaskLaunch != saved.TaskLaunch || got.Session != saved.Session || got.BindingID != saved.BindingID ||
		got.ProcessGeneration != saved.ProcessGeneration || len(r.rt.LaunchesOf(worker)) != 1 || r.rt.current(worker) != pane || !pane.running() {
		t.Fatalf("the restart did not retain the original task launch and process: %+v (%v)", got, err)
	}
	recovered := read(returned.ID)
	if recovered.ID != returned.ID || !recovered.ForLaunch(issue, saved.Attempt, saved.Launch, saved.Session) ||
		recovered.Status != report.Returned || recovered.Reason != reason || !recovered.Facts.SameAs(returned.Facts) {
		t.Fatalf("the original returned receipt after restart = %+v, expected %+v", recovered, returned)
	}

	pool := r.st.Pool()
	r.await("the exact return obligation and any legacy message row to settle", handoffReportWait, func() bool {
		var pending int
		err := pool.QueryRow(testwait.Context(t), `select count(*) from outbox
			where issue=$1 and kind in ('report_read','report_return') and payload->>'receipt'=$2`, issue, returned.ID).Scan(&pending)
		if err != nil {
			t.Fatal(err)
		}
		return pending == 0 && nativeReportReturnMarked(t, r, issue, returned.ID)
	})
	observed := sends.snapshot()
	key := "report-return:" + returned.ID
	producer := dispatch.DaemonSession(r.cfg.Project)
	if len(observed) != 2 {
		t.Fatalf("the daemon made %d Listener sends, want two", len(observed))
	}
	for i, seen := range observed {
		if seen.Request.Source != "agent" || seen.Request.SourceSession != producer || seen.Request.TargetSession != saved.Session ||
			seen.Request.IdempotencyKey != key || seen.Request.Message != words || seen.Request.Role != "" ||
			seen.Request.Handoff == nil || *seen.Request.Handoff || seen.ListenerStatus != http.StatusOK ||
			seen.Response.SourceSession != producer || seen.Response.Recipient != saved.Session || seen.Response.Topic != "notifications.agent."+saved.Session ||
			seen.Response.Payload != words || seen.Response.EventID != event || seen.Response.Duplicate != (i == 1) {
			t.Fatalf("Listener acknowledgment %d did not name the exact original event and launch: %+v", i+1, seen)
		}
	}
	if observed[0].DaemonStatus != http.StatusServiceUnavailable || observed[1].DaemonStatus != http.StatusOK {
		t.Fatalf("daemon must see [503,200] for the same Envoy event: %+v", observed)
	}
	var reads, messages json.RawMessage
	var nAccepted, nReturned int
	if err := pool.QueryRow(testwait.Context(t), `select
		count(*) filter (where kind='report_read' and payload->>'run'=$2 and payload->>'receipt'=$3 and not payload ? 'returned'),
		count(*) filter (where kind='report_read' and payload->>'run'=$2 and payload->>'receipt'=$3 and payload->>'returned'='true'),
		coalesce(jsonb_agg(to_jsonb(w) order by id) filter (where kind='report_read' and payload->>'run'=$2 and payload->>'receipt'=$3), '[]'),
		coalesce(jsonb_agg(to_jsonb(w) order by id) filter (where (kind='report_return' and payload->>'receipt'=$3)
			or (kind<>'report_read' and ($4 in (payload->>'idempotencyKey', payload->>'idempotency_key')
			or $5 in (payload->>'text', payload->>'message', payload->>'body')))), '[]')
		from outbox_written w where issue=$1`, issue, saved.Attempt, returned.ID, key, words).
		Scan(&nAccepted, &nReturned, &reads, &messages); err != nil {
		t.Fatal(err)
	}
	if nAccepted == 0 || nReturned == 0 {
		t.Fatalf("the same recorder must see accepted and returned receipt reads: %s", reads)
	}
	var matched []json.RawMessage
	if err := json.Unmarshal(messages, &matched); err != nil {
		t.Fatal(err)
	}

	if trace != nil {
		r.await("the original consumer to acknowledge the exact stored return frame", handoffReportWait, func() bool {
			ctx, cancel := context.WithTimeout(testwait.Context(t), 5*time.Second)
			defer cancel()
			delivered, err := trace.delivered(ctx, stored)
			if err != nil {
				t.Fatal(err)
			}
			return delivered
		})
		checkNativeCorrectionRefusals(t, r, exchange, wire, returned, saved,
			report.Facts{Summary: correctionSummary, Commit: work.head, Body: work.report("corrected")})
		if still := read(returned.ID); still.Status != report.Returned || still.Reason != reason || !still.Facts.SameAs(returned.Facts) {
			t.Fatalf("a refused correction changed the returned receipt: %+v", still)
		}
	}
	correction.release()
	result := correction.awaitResult(t, handoffReportWait)
	if trace != nil {
		writeNativeReturnJSON(t, r, "original-native-correction-tool-result.json", map[string]any{"error": result.isError, "text": result.text})
	}
	if result.isError {
		t.Fatalf("the original native worker's correction failed: %s", result.text)
	}
	allWrites := wire.snapshot()
	writeNativeReturnJSON(t, r, "authenticated-report-writes-with-correction.json", allWrites)
	if len(allWrites) != 3 {
		t.Fatalf("the original worker made %d native submissions, want two identical initial writes and one correction", len(allWrites))
	}
	write := allWrites[2]
	var input report.Submission
	var corrected report.Receipt
	if write.Path != writes[0].Path || !write.Signed || write.Key == "" || write.EchoedKey != write.Key || write.Key == writes[0].Key ||
		write.Status != http.StatusOK || json.Unmarshal(write.Body, &input) != nil || input.AfterReceipt != returned.ID ||
		input.BindingID != saved.BindingID || input.Launch != saved.Launch || input.Summary != correctionSummary ||
		input.Commit != work.head || input.Facts.SameAs(returned.Facts) || json.Unmarshal(write.Response, &corrected) != nil ||
		corrected.ID == returned.ID || !corrected.ForLaunch(issue, saved.Attempt, saved.Launch, saved.Session) || corrected.Status != report.Accepted ||
		!corrected.Facts.SameAs(input.Facts) {
		t.Fatalf("the worker did not submit one accepted correction using the original launch and exact prior receipt: %+v %+v", input, corrected)
	}
	if original := read(returned.ID); original.Status != report.Returned || original.Reason != reason || !original.Facts.SameAs(returned.Facts) {
		t.Fatalf("reading the original receipt after the correction resolved to a different report: %+v", original)
	}
	writeNativeReturnJSON(t, r, "native-report-return.json", map[string]any{
		"receipt": returned.ID, "session": saved.Session, "run": saved.Attempt, "launch": saved.Launch,
		"binding": saved.BindingID, "pid": pane.pid, "event_id": event, "attempts": observed, "dispatch_replay": recovered,
		"report_read_rows": reads, "message_outbox_insertions": messages, "correction": corrected,
		"marked_before_retry": markedBefore, "marked_after_retry": nativeReportReturnMarked(t, r, issue, returned.ID),
		"native_acceptance_event": acceptedEvent, "return_event": requireOneNativeReturnEvent(t, r, returned),
	})
	if len(matched) != 0 {
		t.Fatalf("inserted %d matching report-return outbox rows: %s", len(matched), messages)
	}
	if markedBefore {
		t.Fatal("the daemon marked the return before the Listener's confirmation reached it")
	}
}

func captureNativeReturnReadback(t *testing.T, r *rig, receipt report.Receipt, sends *reportDirectSends) {
	t.Helper()
	ctx, cancel := context.WithTimeout(context.Background(), 10*time.Second)
	defer cancel()
	result := map[string]any{"issue": receipt.Issue, "run": receipt.Run, "receipt": receipt.ID, "listener_attempts": sends.snapshot()}
	var rows json.RawMessage
	err := r.st.Pool().QueryRow(ctx, `select coalesce(jsonb_agg(to_jsonb(w) order by id), '[]')
		from outbox_written w where issue = $1 and kind in ('report_read','report_return')`, receipt.Issue).Scan(&rows)
	if err != nil {
		result["outbox_error"] = err.Error()
	} else {
		result["outbox_written"] = rows
	}
	stream, err := r.nats.js.Stream(ctx, "ENVOY_NOTIFICATIONS")
	if err != nil {
		result["stream_error"] = err.Error()
	} else {
		events := map[string]any{}
		prefix := "notifications.dispatch.issue."
		for _, event := range []string{"issue.updated", report.Event, report.ReturnEvent} {
			for _, subject := range []string{prefix + receipt.Issue + "." + event,
				prefix + r.cfg.Project + "." + receipt.Issue + "." + event} {
				message, err := stream.GetLastMsgForSubject(ctx, subject)
				if err != nil {
					events[subject] = err.Error()
					continue
				}
				events[subject] = map[string]any{"seq": message.Sequence, "data": string(message.Data)}
			}
		}
		result["stream_events"] = events
		consumers := stream.ListConsumers(ctx)
		var census []map[string]any
		for info := range consumers.Info() {
			if strings.HasPrefix(info.Name, "legion-go-"+r.cfg.Project+"-") {
				census = append(census, map[string]any{"name": info.Name, "filter": info.Config.FilterSubject,
					"filters": info.Config.FilterSubjects, "delivered": info.Delivered, "ack_floor": info.AckFloor,
					"pending": info.NumPending, "ack_pending": info.NumAckPending})
			}
		}
		result["consumers"] = census
		if err := consumers.Err(); err != nil {
			result["consumer_error"] = err.Error()
		}
		if err := r.st.Pool().QueryRow(ctx, `select coalesce(jsonb_agg(to_jsonb(f) order by id), '[]')
			from intake_failures f where subject like $1`, prefix+"%"+receipt.Issue+".%").Scan(&rows); err != nil {
			result["failures_error"] = err.Error()
		} else {
			result["intake_failures"] = rows
		}
	}
	writeNativeReturnJSON(t, r, "native-return-readback.json", result)
}

func nativeReportReturnMarked(t *testing.T, r *rig, issue, id string) bool {
	t.Helper()
	var marked bool
	if err := r.st.Pool().QueryRow(testwait.Context(t), `select exists (select 1 from workflow_report_return_notices
		where issue=$1 and receipt=$2::uuid)`, issue, id).Scan(&marked); err != nil {
		t.Fatal(err)
	}
	return marked
}

func requireOneNativeReturnEvent(t *testing.T, r *rig, receipt report.Receipt) scratchEvent {
	t.Helper()
	ctx := testwait.Context(t)
	pool, err := pgxpool.New(ctx, r.scratch.database)
	if err != nil {
		t.Fatal(err)
	}
	defer pool.Close()
	var count int
	event := scratchEvent{Type: report.ReturnEvent}
	if err := pool.QueryRow(ctx, `select count(*) over (), id, seq, actor, payload from events
		where issue_key=$1 and type=$2 and payload->>'run'=$3 and payload->>'receipt'=$4`,
		receipt.Issue, report.ReturnEvent, receipt.Run, receipt.ID).Scan(&count, &event.ID, &event.Seq, &event.Actor, &event.Payload); err != nil ||
		count != 1 || event.ID == 0 || event.Actor.Kind != "session" || event.Actor.ID != dispatch.DaemonSession(r.cfg.Project) {
		t.Fatalf("expected a single exact return event from the proven source daemon: count %d, event %+v (%v)", count, event, err)
	}
	return event
}

type nativeReportWrite struct {
	Method    string          `json:"method"`
	Path      string          `json:"path"`
	Key       string          `json:"key"`
	Signed    bool            `json:"signed"`
	Body      []byte          `json:"body_bytes"`
	Status    int             `json:"status"`
	EchoedKey string          `json:"echoed_key"`
	Replayed  string          `json:"replayed,omitempty"`
	Response  json.RawMessage `json:"response"`
	RawReply  []byte          `json:"response_bytes"`
}

type nativeReportWire struct {
	origin   string
	mu       sync.Mutex
	writes   []nativeReportWrite
	refusals []nativeReportWrite
}

func (o *nativeReportWire) refusalSnapshot() []nativeReportWrite {
	o.mu.Lock()
	defer o.mu.Unlock()
	return slices.Clone(o.refusals)
}

func (o *nativeReportWire) snapshot() []nativeReportWrite {
	o.mu.Lock()
	defer o.mu.Unlock()
	return append([]nativeReportWrite(nil), o.writes...)
}

func observeNativeReportWrites(t *testing.T, r *rig, issue string) *nativeReportWire {
	t.Helper()
	o := &nativeReportWire{}
	upstream := reportReverseProxy(t, r.scratch.base)
	prefix := "/api/v2/issues/" + issue + "/runs/"
	front := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, req *http.Request) {
		if req.Method != http.MethodPut || !strings.HasPrefix(req.URL.Path, prefix) || !strings.HasSuffix(req.URL.Path, "/reports") {
			upstream.ServeHTTP(w, req)
			return
		}
		raw, err := io.ReadAll(req.Body)
		_ = req.Body.Close()
		if err != nil {
			t.Errorf("read the native report bytes: %v", err)
			http.Error(w, "could not read report bytes", http.StatusBadRequest)
			return
		}
		req.Body = io.NopCloser(bytes.NewReader(raw))
		key := req.Header.Get(dispatch.IdempotencyKeyHeader)
		signed := strings.HasPrefix(req.Header.Get("Authorization"), "DPoP ") && req.Header.Get("DPoP") != ""
		response := httptest.NewRecorder()
		upstream.ServeHTTP(response, req)
		seen := nativeReportWrite{Method: req.Method, Path: req.URL.Path, Key: key, Signed: signed, Body: raw, Status: response.Code,
			RawReply:  bytes.Clone(response.Body.Bytes()),
			EchoedKey: response.Header().Get(dispatch.IdempotencyKeyHeader), Replayed: response.Header().Get(dispatch.IdempotencyReplayedHeader)}
		if json.Valid(response.Body.Bytes()) {
			seen.Response = bytes.Clone(response.Body.Bytes())
		}
		o.mu.Lock()
		if strings.HasPrefix(key, "native-return-refusal:") {
			o.refusals = append(o.refusals, seen)
		} else {
			o.writes = append(o.writes, seen)
		}
		o.mu.Unlock()
		for name, values := range response.Header() {
			w.Header()[name] = values
		}
		w.WriteHeader(response.Code)
		_, _ = w.Write(response.Body.Bytes())
	}))
	r.cleanupAfterPanes(front.Close)
	o.origin = front.URL
	return o
}

func requireNativeReportWrites(t *testing.T, got []nativeReportWrite, launch store.SavedTaskLaunch, head string) report.Receipt {
	t.Helper()
	path := "/api/v2/issues/" + launch.Issue + "/runs/" + launch.Attempt + "/reports"
	if len(got) != 2 || got[0].Key == "" || got[0].Key != got[1].Key || !bytes.Equal(got[0].Body, got[1].Body) ||
		!bytes.Equal(got[0].RawReply, got[1].RawReply) || got[0].Replayed != "" || got[1].Replayed != "?1" {
		t.Fatalf("the worker did not replay two identical keyed writes to %s: %+v", path, got)
	}
	for _, write := range got {
		if write.Path != path || !write.Signed || write.Status != http.StatusOK || write.EchoedKey != write.Key {
			t.Fatalf("expected signed and keyed PUT %s with HTTP 200, got %+v", path, write)
		}
	}
	var submission report.Submission
	if err := json.Unmarshal(got[0].Body, &submission); err != nil || submission.BindingID != launch.BindingID ||
		submission.Launch != launch.Launch || submission.AfterReceipt != "" || submission.Session != "" || submission.Commit != head {
		t.Fatalf("unexpected signed report for launch %+v: %+v (%v)", launch.TaskLaunch, submission, err)
	}
	var receipt report.Receipt
	if err := json.Unmarshal(got[0].Response, &receipt); err != nil || !receipt.ForLaunch(launch.Issue, launch.Attempt, launch.Launch, launch.Session) ||
		receipt.Status != report.Accepted || receipt.Summary != handoffReportSummary || receipt.HandoffID == "" || receipt.HandoffVersion != 1 ||
		!receipt.Facts.SameAs(submission.Facts) {
		t.Fatalf("the native report did not receive its original accepted receipt: %+v (%v)", receipt, err)
	}
	return receipt
}

type nativeReceiptExchange func(method, path, requestKey string, body any) (int, []byte, error)

func signedNativeReceiptReader(t *testing.T, r *rig, origin string, launch store.SavedTaskLaunch) (func(string) report.Receipt, nativeReceiptExchange) {
	t.Helper()
	key, err := ecdsa.GenerateKey(elliptic.P256(), rand.Reader)
	if err != nil {
		t.Fatal(err)
	}
	token := sharedScratchBroker().mint(launch.Session, r.cfg.Project, false, keyThumbprint(t, key))
	client := &http.Client{Timeout: 10 * time.Second, Transport: cipherclient.NewDPoPTransport(key, http.DefaultTransport)}
	exchange := func(method, path, requestKey string, body any) (int, []byte, error) {
		return dispatchExchange(client, origin, method, path, body, func(req *http.Request) {
			req.Header.Set("Authorization", "DPoP "+token)
			if requestKey != "" {
				req.Header.Set(dispatch.IdempotencyKeyHeader, requestKey)
			}
		})
	}
	var reads []map[string]any
	return func(id string) report.Receipt {
		t.Helper()
		path := "/api/v2/issues/" + launch.Issue + "/runs/" + launch.Attempt + "/reports/" + id
		status, raw, err := exchange(http.MethodGet, path, "", nil)
		reads = append(reads, map[string]any{"path": path, "status": status, "response_bytes": raw})
		writeNativeReturnJSON(t, r, "signed-original-receipt-reads.json", reads)
		var receipt report.Receipt
		if err != nil || status != http.StatusOK || json.Unmarshal(raw, &receipt) != nil || receipt.ID != id {
			t.Fatalf("independent worker-authenticated GET %s = %d %s (%v)", path, status, raw, err)
		}
		return receipt
	}, exchange
}

func requireOneNativeAcceptance(t *testing.T, r *rig, receipt report.Receipt) scratchEvent {
	t.Helper()
	ctx := testwait.Context(t)
	pool, err := pgxpool.New(ctx, r.scratch.database)
	if err != nil {
		t.Fatal(err)
	}
	defer pool.Close()
	var count int
	var exact bool
	event := scratchEvent{Type: report.Event}
	err = pool.QueryRow(ctx, `select count(*) over (), id, seq, actor, payload,
		payload = jsonb_build_object('run', $3::text, 'receipt', $4::text)
		from events where issue_key=$1 and type=$2 and (payload->>'run'=$3 or payload->>'receipt'=$4)`,
		receipt.Issue, report.Event, receipt.Run, receipt.ID).Scan(&count, &event.ID, &event.Seq, &event.Actor, &event.Payload, &exact)
	if err != nil || count != 1 || event.ID == 0 || !exact || event.Actor != (scratchActor{Kind: "session", ID: receipt.Session}) {
		t.Fatalf("expected one exact Dispatch acceptance event from the native worker: count %d, event %+v (%v)", count, event, err)
	}
	return event
}

func writeNativeReturnJSON(t *testing.T, r *rig, name string, value any) {
	t.Helper()
	body, err := json.MarshalIndent(value, "", "  ")
	if err != nil {
		t.Fatal(err)
	}
	writeProofFile(t, filepath.Join(r.evidence, name), string(body)+"\n")
}

func reportDirectPaneEvent(t *testing.T, turn, words string) string {
	t.Helper()
	event := nativeReturnCardEvent(turn, words)
	if event == "" {
		t.Fatal("the returned report did not have one exact message event ID in the original pane")
	}
	return event
}

func nativeReturnCardEvent(turn, words string) string {
	var id, got string
	for line := range strings.SplitSeq(turn, "\n") {
		if line == "envoy:" {
			id = ""
		}
		if value, ok := strings.CutPrefix(line, "  id: "); ok {
			id = strings.Trim(value, `"'`)
		}
		if value, ok := strings.CutPrefix(line, "  message: "); ok {
			var message string
			if json.Unmarshal([]byte(value), &message) == nil && message == words {
				if id == "" || got != "" {
					return ""
				}
				got = id
			}
		}
	}
	return got
}

type reportDirectSend struct {
	Request        listenerwire.SendRequest  `json:"request"`
	Response       listenerwire.SendResponse `json:"listener_response"`
	ListenerStatus int                       `json:"listener_status"`
	DaemonStatus   int                       `json:"daemon_status"`
	RawReply       []byte                    `json:"raw_listener_reply_bytes"`
	BodyError      string                    `json:"listener_reply_decode_error,omitempty"`
}

type reportDirectSends struct {
	mu         sync.Mutex
	attempts   []reportDirectSend
	retry      chan struct{}
	resume     chan struct{}
	resumeOnce sync.Once
}

func (s *reportDirectSends) allowRetry() { s.resumeOnce.Do(func() { close(s.resume) }) }

func (s *reportDirectSends) snapshot() []reportDirectSend {
	s.mu.Lock()
	defer s.mu.Unlock()
	return append([]reportDirectSend(nil), s.attempts...)
}

func observeReportDirectSends(t *testing.T, r *rig) *reportDirectSends {
	t.Helper()
	s := &reportDirectSends{retry: make(chan struct{}, 1), resume: make(chan struct{})}
	listener := reportReverseProxy(t, r.cfg.EnvoyURL)
	front := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, req *http.Request) {
		if req.Method != http.MethodPost || req.URL.Path != "/v1/messages/send" {
			listener.ServeHTTP(w, req)
			return
		}
		var attempt reportDirectSend
		if err := readReportProxyBody(req, &attempt.Request); err != nil {
			t.Errorf("read Listener send: %v", err)
			http.Error(w, "cannot read the send", http.StatusBadRequest)
			return
		}
		if !strings.HasPrefix(attempt.Request.IdempotencyKey, "report-return:") {
			listener.ServeHTTP(w, req)
			return
		}
		isRetry := len(s.snapshot()) != 0
		if isRetry {
			select {
			case s.retry <- struct{}{}:
			default:
			}
			select {
			case <-s.resume:
			case <-req.Context().Done():
				return
			}
		}
		response := httptest.NewRecorder()
		listener.ServeHTTP(response, req)
		attempt.ListenerStatus = response.Code
		attempt.DaemonStatus = response.Code
		attempt.RawReply = bytes.Clone(response.Body.Bytes())
		if err := json.Unmarshal(attempt.RawReply, &attempt.Response); err != nil {
			t.Errorf("decode real Listener reply %d %q: %v", response.Code, attempt.RawReply, err)
			attempt.BodyError = err.Error()
		}
		if !isRetry && response.Code == http.StatusOK {
			attempt.DaemonStatus = http.StatusServiceUnavailable
		}
		s.mu.Lock()
		s.attempts = append(s.attempts, attempt)
		s.mu.Unlock()
		if attempt.DaemonStatus != response.Code {
			http.Error(w, "test withheld the successful Listener confirmation", attempt.DaemonStatus)
			return
		}
		for key, values := range response.Header() {
			w.Header()[key] = values
		}
		w.WriteHeader(response.Code)
		_, _ = w.Write(response.Body.Bytes())
	}))
	t.Cleanup(front.Close)
	t.Cleanup(s.allowRetry)
	r.cfg.EnvoyURL = front.URL
	return s
}

const currentNativeReturnListenerEnv = "RECOVERY81_NATIVE_RETURN_LISTENER"
const currentNativeReturnBuildEnv = "RECOVERY81_NATIVE_RETURN_BUILD"

func currentNativeReturnListener(t *testing.T) (string, map[string]string) {
	t.Helper()
	binary := os.Getenv(currentNativeReturnListenerEnv)
	if binary == "" {
		return "", nil
	}
	if !filepath.IsAbs(binary) {
		t.Fatalf("%s must name the absolute path of the private Listener: %q", currentNativeReturnListenerEnv, binary)
	}
	info, err := buildinfo.ReadFile(binary)
	if err != nil {
		t.Fatalf("read Listener build information from %q: %v", binary, err)
	}
	settings := make(map[string]string, len(info.Settings))
	for _, setting := range info.Settings {
		settings[setting.Key] = setting.Value
	}
	expected := strings.Fields(os.Getenv(currentNativeReturnBuildEnv))
	if len(expected) != 2 {
		t.Fatalf("%s must give the expected Git revision and modified state", currentNativeReturnBuildEnv)
	}
	if info.Path != "github.com/sjawhar/envoy/cmd/listener" || info.Main.Path != "github.com/sjawhar/envoy" ||
		settings["vcs"] != "git" || settings["vcs.revision"] != expected[0] || settings["vcs.modified"] != expected[1] {
		t.Fatalf("wrong Listener at %q: path %q, module %q, vcs %q, revision %q, modified %q", binary, info.Path,
			info.Main.Path, settings["vcs"], settings["vcs.revision"], settings["vcs.modified"])
	}
	return binary, map[string]string{"binary": binary, "path": info.Path, "module": info.Main.Path,
		"vcs": settings["vcs"], "revision": settings["vcs.revision"], "modified": settings["vcs.modified"]}
}

type nativeReturnRelayMessage struct {
	Subject string      `json:"subject"`
	Reply   string      `json:"reply,omitempty"`
	Headers nats.Header `json:"headers,omitempty"`
	Bytes   []byte      `json:"bytes"`
}

type nativeReturnTrace struct {
	topic, delivery, consumer string
	patterns                  []string
	stream                    jetstream.Stream
	start                     uint64
	before                    *jetstream.ConsumerInfo
	mu                        sync.Mutex
	frames, replies           []nativeReturnRelayMessage
}

func observeNativeReturnTrace(t *testing.T, r *rig, launch store.SavedTaskLaunch) *nativeReturnTrace {
	t.Helper()
	session := launch.Session
	trace := &nativeReturnTrace{topic: "notifications.agent." + session, delivery: "notifications.envoy.deliver." + session,
		consumer: "s-" + session, patterns: []string{"_INBOX.*." + session + ".>", "notifications.envoy.relayreply.*.*." + session + ".>"}}
	conn, err := nats.Connect(r.nats.fixtureURL, nats.Name("native-report-return passive capture"), nats.Timeout(10*time.Second))
	if err != nil {
		t.Fatalf("connect the passive relay capture to rig NATS: %v", err)
	}
	t.Cleanup(conn.Close)
	for _, subject := range append([]string{trace.delivery}, trace.patterns...) {
		if _, err := conn.Subscribe(subject, func(message *nats.Msg) {
			trace.mu.Lock()
			defer trace.mu.Unlock()
			copy := nativeReturnRelayMessage{Subject: message.Subject, Reply: message.Reply, Headers: message.Header, Bytes: bytes.Clone(message.Data)}
			if message.Subject == trace.delivery {
				trace.frames = append(trace.frames, copy)
			} else {
				trace.replies = append(trace.replies, copy)
			}
		}); err != nil {
			t.Fatalf("subscribe passive capture to %s: %v", subject, err)
		}
	}
	if err := conn.FlushTimeout(10 * time.Second); err != nil {
		t.Fatalf("flush the passive relay subscriptions: %v", err)
	}
	ctx, cancel := context.WithTimeout(testwait.Context(t), 10*time.Second)
	defer cancel()
	trace.stream, err = r.nats.js.Stream(ctx, "ENVOY_NOTIFICATIONS")
	if err != nil {
		t.Fatalf("read worker notification stream: %v", err)
	}
	trace.start = trace.stream.CachedInfo().State.LastSeq + 1
	before, err := trace.readConsumer(ctx)
	writeNativeReturnJSON(t, r, "original-return-subscription.json", map[string]any{"session": session, "topic": trace.topic,
		"delivery": trace.delivery, "consumer": trace.consumer, "info": before, "read_error": fmt.Sprint(err),
		"first_checked_sequence": trace.start, "reply_filters": trace.patterns})
	if err != nil || !nativeReturnConsumerFilters(before, trace.topic) {
		t.Fatalf("original worker's durable %s did not filter %s before restart: %+v (%v)", trace.consumer, trace.topic, before, err)
	}
	trace.before = before
	return trace
}

func (trace *nativeReturnTrace) readConsumer(ctx context.Context) (*jetstream.ConsumerInfo, error) {
	consumer, err := trace.stream.Consumer(ctx, trace.consumer)
	if err != nil {
		return nil, err
	}
	return consumer.CachedInfo(), nil
}

func nativeReturnConsumerFilters(info *jetstream.ConsumerInfo, subject string) bool {
	return info != nil && (info.Config.FilterSubject == subject || slices.Contains(info.Config.FilterSubjects, subject))
}

func (trace *nativeReturnTrace) readStored(ctx context.Context, key string) ([]*jetstream.RawStreamMsg, error) {
	var stored []*jetstream.RawStreamMsg
	for seq := trace.start; ; {
		message, err := trace.stream.GetMsg(ctx, seq, jetstream.WithGetMsgSubject(trace.topic))
		if errors.Is(err, jetstream.ErrMsgNotFound) {
			return stored, nil
		}
		if err != nil {
			return stored, err
		}
		if message.Sequence < seq || message.Subject != trace.topic {
			return stored, fmt.Errorf("out-of-scope message on %s at %d (asked for %s at or after %d)", message.Subject, message.Sequence, trace.topic, seq)
		}
		seq = message.Sequence + 1
		var event listenerwire.Envelope
		if err := json.Unmarshal(message.Data, &event); err != nil {
			return stored, err
		}
		if event.DedupeKey == key {
			stored = append(stored, message)
		}
	}
}

func (trace *nativeReturnTrace) observe(t *testing.T, r *rig, expectedKey string, sends *reportDirectSends, model *completionStandin, from int, correctionMarker string) {
	t.Helper()
	ctx, cancel := context.WithTimeout(context.Background(), 10*time.Second)
	defer cancel()
	consumer, consumerErr := trace.readConsumer(ctx)
	stored, storeErr := trace.readStored(ctx, expectedKey)
	var storedEvidence []map[string]any
	for _, message := range stored {
		storedEvidence = append(storedEvidence, map[string]any{"subject": message.Subject, "sequence": message.Sequence,
			"headers": message.Header, "bytes": message.Data})
	}
	trace.mu.Lock()
	frames, replies := slices.Clone(trace.frames), slices.Clone(trace.replies)
	trace.mu.Unlock()
	var matching []nativeReturnRelayMessage
	for _, frame := range frames {
		var event listenerwire.Envelope
		if json.Unmarshal(frame.Bytes, &event) == nil && event.DedupeKey == expectedKey {
			matching = append(matching, frame)
		}
	}
	writeNativeReturnJSON(t, r, "native-return-subscriber.json", map[string]any{"topic": trace.topic, "delivery": trace.delivery,
		"first_checked_sequence": trace.start, "before": trace.before, "after": consumer, "consumer_error": fmt.Sprint(consumerErr),
		"stored": storedEvidence, "store_error": fmt.Sprint(storeErr), "frames": matching, "replies": nativeReturnReplies(matching, replies),
		"all_original_session_frames_seen": len(frames), "all_original_session_replies_seen": len(replies), "attempts": sends.snapshot()})
	var eventIDs []string
	for _, attempt := range sends.snapshot() {
		if attempt.Response.EventID != "" {
			eventIDs = append(eventIDs, attempt.Response.EventID)
		}
	}
	writeNativeReturnJSON(t, r, "native-return-model-requests.json", nativeReturnModelRequests(model, from, correctionMarker, eventIDs))
}

func nativeReturnReplies(frames, replies []nativeReturnRelayMessage) []nativeReturnRelayMessage {
	var matching []nativeReturnRelayMessage
	for _, reply := range replies {
		if slices.ContainsFunc(frames, func(frame nativeReturnRelayMessage) bool { return frame.Reply == reply.Subject }) {
			matching = append(matching, reply)
		}
	}
	return matching
}

func (trace *nativeReturnTrace) delivered(ctx context.Context, message *jetstream.RawStreamMsg) (bool, error) {
	info, err := trace.readConsumer(ctx)
	if err != nil {
		return false, err
	}
	if !info.Created.Equal(trace.before.Created) || info.Name != trace.before.Name || !nativeReturnConsumerFilters(info, trace.topic) {
		return false, fmt.Errorf("worker durable changed across restart: before %+v, after %+v", trace.before, info)
	}
	if info.Delivered.Stream < message.Sequence || info.AckFloor.Stream < message.Sequence {
		return false, nil
	}
	trace.mu.Lock()
	defer trace.mu.Unlock()
	for _, frame := range trace.frames {
		if frame.Subject != trace.delivery || frame.Reply == "" || frame.Headers.Get("Envoy-Subject") != trace.topic ||
			frame.Headers.Get("Envoy-Stream-Seq") != strconv.FormatUint(message.Sequence, 10) ||
			frame.Headers.Get("Envoy-Stream-Id") == "" || !bytes.Equal(frame.Bytes, message.Data) {
			continue
		}
		if slices.ContainsFunc(trace.replies, func(reply nativeReturnRelayMessage) bool {
			return reply.Subject == frame.Reply && string(reply.Bytes) == "done" && reply.Headers.Get("Envoy-Relay-Withheld") != "true"
		}) {
			return true, nil
		}
	}
	return false, nil
}

func nativeReturnModelRequests(model *completionStandin, from int, marker string, eventIDs []string) map[string]any {
	model.modelStandin.mu.Lock()
	requests := slices.Clone(model.requests[from:])
	model.modelStandin.mu.Unlock()
	var matched []map[string]any
	for i, raw := range requests {
		var request messagesRequest
		if json.Unmarshal([]byte(raw), &request) != nil || len(request.Messages) == 0 {
			continue
		}
		turn := turnOf(request)
		text := blocksText(turn)
		toolResults := []string{}
		for _, block := range turn {
			if block.Type == "tool_result" {
				toolResults = append(toolResults, block.ToolUseID)
			}
		}
		containsCard := strings.Contains(text, marker)
		// Ignore request history when deciding whether the armed call could match this turn.
		if !containsCard && !strings.Contains(raw, marker) {
			continue
		}
		ids := []string{}
		for _, id := range eventIDs {
			if strings.Contains(text, id) && !slices.Contains(ids, id) {
				ids = append(ids, id)
			}
		}
		matched = append(matched, map[string]any{"request_index": from + i, "request_bytes": []byte(raw),
			"event_ids_in_current_turn": ids, "card_in_current_turn": containsCard,
			"tool_result_call_ids": toolResults, "blocked_by_tool_result": containsCard && len(toolResults) != 0,
			"offers_legion": model.legionAt(request) >= 0, "current_turn_text": text})
	}
	return map[string]any{"requests_since_original_turn": len(requests), "matched": matched}
}

func requireCurrentNativeReturnSends(t *testing.T, r *rig, trace *nativeReturnTrace, sends *reportDirectSends, receipt report.Receipt) *jetstream.RawStreamMsg {
	t.Helper()
	attempts := sends.snapshot()
	producer := dispatch.DaemonSession(r.cfg.Project)
	key := "report-return:" + receipt.ID
	dedupeKey := "agent." + receipt.Session + "." + key
	if len(attempts) != 2 {
		t.Fatalf("the daemon made %d Listener requests, want exactly two", len(attempts))
	}
	for i, attempt := range attempts {
		if attempt.ListenerStatus != http.StatusOK || attempt.DaemonStatus != []int{http.StatusServiceUnavailable, http.StatusOK}[i] ||
			len(attempt.RawReply) == 0 || attempt.BodyError != "" || attempt.Response.EventID == "" ||
			attempt.Response.EventID != attempts[0].Response.EventID || attempt.Response.Duplicate != (i == 1) ||
			attempt.Request.Source != "agent" || attempt.Request.SourceSession != producer || attempt.Request.TargetSession != receipt.Session ||
			attempt.Request.IdempotencyKey != key || attempt.Request.Handoff == nil || *attempt.Request.Handoff || attempt.Request.Role != "" ||
			attempt.Request.Message == "" || attempt.Request.Message != attempts[0].Request.Message ||
			attempt.Response.Recipient != receipt.Session || attempt.Response.SourceSession != producer || attempt.Response.Topic != trace.topic ||
			attempt.Response.DedupeKey != dedupeKey || attempt.Response.Payload != attempt.Request.Message {
			t.Fatalf("Listener reply %d did not reuse the original receipt-keyed event: %+v", i+1, attempt)
		}
	}
	ctx, cancel := context.WithTimeout(testwait.Context(t), 10*time.Second)
	defer cancel()
	stored, err := trace.readStored(ctx, dedupeKey)
	if err != nil || len(stored) != 1 {
		t.Fatalf("stored copies for the original receipt's key: %d, want one (%v)", len(stored), err)
	}
	var item listenerwire.Envelope
	if err := json.Unmarshal(stored[0].Data, &item); err != nil || item.EventID != attempts[0].Response.EventID || item.Payload != attempts[0].Request.Message {
		t.Fatalf("stored sequence %d did not hold the acknowledged return event: %+v (%v)", stored[0].Sequence, item, err)
	}
	return stored[0]
}

func checkNativeCorrectionRefusals(t *testing.T, r *rig, exchange nativeReceiptExchange, wire *nativeReportWire,
	original report.Receipt, launch store.SavedTaskLaunch, facts report.Facts) {
	t.Helper()
	for _, arm := range []struct{ name, after, message string }{
		{"missing", "", "this submission already holds different report facts"},
		{"wrong", "00000000-0000-4000-8000-000000000001", "a correction must identify the latest returned receipt for this launch"},
	} {
		if arm.after == original.ID {
			t.Fatal("the wrong receipt control aliases the fixture's original receipt")
		}
		input := report.Submission{Launch: launch.Launch, BindingID: launch.BindingID, AfterReceipt: arm.after, Facts: facts}
		key := "native-return-refusal:" + arm.name + ":" + original.ID
		status, raw, err := exchange(http.MethodPut, "/api/v2/issues/"+launch.Issue+"/runs/"+launch.Attempt+"/reports", key, input)
		var refusal struct{ Code, Error string }
		decodeErr := json.Unmarshal(raw, &refusal)
		if err != nil || status != http.StatusConflict || decodeErr != nil || refusal.Code != "RUN_REPORT_CONFLICT" || refusal.Error != arm.message {
			t.Errorf("%s receipt on the worker-authenticated correction: status %d raw %q, want 409 RUN_REPORT_CONFLICT (%v)", arm.name, status, raw, err)
		}
	}
	refusals := wire.refusalSnapshot()
	writeNativeReturnJSON(t, r, "worker-authenticated-correction-refusals.json", refusals)
	if len(refusals) != 2 || !refusals[0].Signed || !refusals[1].Signed || refusals[0].Key == refusals[1].Key {
		t.Fatalf("expected two separate signed refusal probes: %+v", refusals)
	}
	if t.Failed() {
		t.FailNow()
	}
}

type nativeReturnCard struct {
	event string
	words string
}

func requireNativeReturnCardAuthority(t *testing.T, sent listenerwire.SendResponse, saved store.SavedTaskLaunch, returned report.Receipt) nativeReturnCard {
	t.Helper()
	prefix, authority, found := strings.Cut(sent.Payload, "\n\n"+handoffReportMarker)
	var proof handoffReportIdentity
	binding, err := composedReportBinding(sent.Payload, composedWorkerStart{Issue: returned.Issue, Attempt: saved.Attempt, Launch: saved.Launch})
	if sent.EventID == "" || sent.Recipient != saved.Session || prefix != "Dispatch returned your report: "+returned.Reason ||
		!found || json.Unmarshal([]byte(authority), &proof) != nil || proof.Run != saved.Attempt || uint64(proof.Launch) != saved.Launch ||
		proof.BindingID != saved.BindingID || proof.AfterReceipt != returned.ID || binding != saved.BindingID || err != nil {
		t.Fatalf("the stored return card did not name the original launch and receipt: event %q, authority %q (%v)", sent.EventID, authority, err)
	}
	return nativeReturnCard{event: sent.EventID, words: sent.Payload}
}

func allowNativeReturnAfterPark(model *completionStandin, park, correction *paneCall) *atomic.Pointer[nativeReturnCard] {
	expected := &atomic.Pointer[nativeReturnCard]{}
	correction.matches = func(text string) bool {
		card := expected.Load()
		return card != nil && nativeReturnCardEvent(text, card.words) == card.event
	}
	model.terminalResultTurn = func(call *paneCall, result toolResult, turn []requestBlock) []requestBlock {
		if call != park || result.isError || !correction.matches(blocksText(turn)) {
			return nil
		}
		at := slices.IndexFunc(turn, func(block requestBlock) bool {
			return block.Type == "tool_result" && block.ToolUseID == park.id
		})
		if at < 0 {
			return nil
		}
		return slices.Delete(slices.Clone(turn), at, at+1)
	}
	return expected
}

func TestNativeReturnArchivedParkedTurn(t *testing.T) {
	t.Parallel()
	path := os.Getenv("RECOVERY81_NATIVE_RETURN_ARCHIVED_TURNS")
	if path == "" {
		t.Skip("no pinned archived native return model requests supplied")
	}
	raw, err := os.ReadFile(path)
	if err != nil {
		t.Fatal(err)
	}
	var archive struct {
		Active  []byte `json:"active_request_bytes"`
		History []byte `json:"history_request_bytes"`
		Event   string `json:"event_id"`
		Words   string `json:"card"`
		ParkID  string `json:"parked_call_id"`
		Receipt string `json:"returned_receipt"`
	}
	if err := json.Unmarshal(raw, &archive); err != nil || len(archive.Active) == 0 || len(archive.History) == 0 ||
		archive.Event == "" || archive.Words == "" || archive.ParkID == "" || archive.Receipt == "" ||
		!strings.Contains(archive.Words, `"after_receipt":"`+archive.Receipt+`"`) {
		t.Fatalf("incomplete archived requests and exact card: %v", err)
	}
	const marker = "requires a correction to this implementation report"
	unrelated := changeArchivedParkResult(t, archive.Active, archive.ParkID, "toolu_other_result", false)
	added := changeArchivedParkResult(t, archive.Active, archive.ParkID, "toolu_other_result", true)
	wrongEvent := bytes.ReplaceAll(archive.Active, []byte(archive.Event), []byte("00000000000000000000000000000001"))
	wrongReceipt := bytes.ReplaceAll(archive.Active, []byte(archive.Receipt), []byte("00000000-0000-4000-8000-000000000001"))
	if bytes.Equal(wrongEvent, archive.Active) || bytes.Equal(wrongReceipt, archive.Active) ||
		!bytes.Contains(archive.History, []byte(archive.Event)) {
		t.Fatal("the archived requests do not exercise the event, receipt and history mutations")
	}
	for _, row := range []struct {
		name       string
		body       []byte
		selected   bool
		correction bool
		parkResult bool
	}{
		{"unselected", archive.Active, false, false, true},
		{"exact-mixed-turn", archive.Active, true, true, true},
		{"unrelated-tool-result", unrelated, true, false, false},
		{"additional-tool-result", added, true, false, true},
		{"history-only", archive.History, true, false, false},
		{"wrong-event", wrongEvent, true, false, true},
		{"wrong-receipt", wrongReceipt, true, false, true},
	} {
		t.Run(row.name, func(t *testing.T) {
			model := &completionStandin{modelStandin: &modelStandin{name: rigModelProvider}, harness: runtime.BackendOmp}
			park := model.newCall("", map[string]any{"op": "read_record"}, false)
			park.id = archive.ParkID
			model.made = []*paneCall{park}
			correction := model.arm(marker, map[string]any{"op": "handoff_complete"}, false)
			if row.selected {
				gate := allowNativeReturnAfterPark(model, park, correction)
				gate.Store(&nativeReturnCard{event: archive.Event, words: archive.Words})
			}
			response := httptest.NewRecorder()
			model.ServeHTTP(response, httptest.NewRequest(http.MethodPost, "/v1/messages", bytes.NewReader(row.body)))
			select {
			case result := <-park.result:
				if !row.parkResult || result.isError || result.text == "" {
					t.Fatalf("unexpected terminal result: %+v", result)
				}
			default:
				if row.parkResult {
					t.Fatal("the terminal result was lost")
				}
			}
			armed := false
			select {
			case <-correction.reached:
				armed = true
			default:
			}
			if armed != row.correction || strings.Contains(response.Body.String(), correction.id) != row.correction {
				t.Fatalf("correction selected=%v, want %v (status=%d, output %q)", armed, row.correction, response.Code, response.Body.String())
			}
			if armed && nativeReturnCardEvent(correction.task, archive.Words) != archive.Event {
				t.Fatal("the selected correction lost the exact archived card")
			}
		})
	}
}

func changeArchivedParkResult(t *testing.T, body []byte, parkID, other string, add bool) []byte {
	t.Helper()
	var req messagesRequest
	if err := json.Unmarshal(body, &req); err != nil {
		t.Fatal(err)
	}
	start := 0
	for i, message := range req.Messages {
		if message.Role == "assistant" {
			start = i + 1
		}
	}
	for i := start; i < len(req.Messages); i++ {
		message := &req.Messages[i]
		blocks := contentBlocks(message.Content)
		for at, block := range blocks {
			if block.Type != "tool_result" || block.ToolUseID != parkID {
				continue
			}
			block.ToolUseID = other
			if add {
				blocks = append(blocks, block)
			} else {
				blocks[at] = block
			}
			encoded, err := json.Marshal(blocks)
			if err != nil {
				t.Fatal(err)
			}
			message.Content = encoded
			patched, err := json.Marshal(req)
			if err != nil {
				t.Fatal(err)
			}
			return patched
		}
	}
	t.Fatal("the exact archived terminal result was absent")
	return nil
}
