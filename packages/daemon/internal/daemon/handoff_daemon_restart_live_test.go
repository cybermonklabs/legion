//go:build e2e

package daemon

import (
	"bytes"
	"encoding/json"
	"fmt"
	"net/http"
	"net/http/httptest"
	"net/http/httputil"
	"net/url"
	"os"
	"path/filepath"
	"slices"
	"sync/atomic"
	"testing"
	"time"

	"github.com/cybermonklabs/legion/packages/envoy/dispatchwire/report"
	"github.com/cybermonklabs/legion/packages/envoy/eventline"
	"github.com/cybermonklabs/legion/packages/envoy/eventline/eventlinetest"
	"github.com/jackc/pgx/v5"
	"github.com/nats-io/nats.go/jetstream"

	"github.com/cybermonklabs/legion/packages/daemon/internal/claim"
	"github.com/cybermonklabs/legion/packages/daemon/internal/dispatch"
	"github.com/cybermonklabs/legion/packages/daemon/internal/fixtureenv"
	"github.com/cybermonklabs/legion/packages/daemon/internal/store"
	"github.com/cybermonklabs/legion/packages/daemon/internal/testwait"
)

//nolint:paralleltest // fixtureenv.Live changes the isolated test process's environment.
func TestHandoffRecordsAcrossDaemonRestart(t *testing.T) {
	fixtureenv.Live(t)
	ctx := t.Context()
	r := newHandoffRecordsLive(t)
	issue := r.a7
	upstream, err := url.Parse(r.dispatch.base)
	if err != nil {
		t.Fatal(err)
	}
	forward := httputil.NewSingleHostReverseProxy(upstream)
	var takePath atomic.Pointer[string]
	var holdTake atomic.Bool
	var withheld atomic.Int64
	holdTake.Store(true)
	proxy := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, req *http.Request) {
		path := takePath.Load()
		if path != nil && holdTake.Load() && req.Method == http.MethodPost && req.URL.EscapedPath() == *path {
			withheld.Add(1)
			http.Error(w, "wait for the replacement daemon", http.StatusServiceUnavailable)
			return
		}
		forward.ServeHTTP(w, req)
	}))
	t.Cleanup(proxy.Close)
	r.cfg.DispatchURL, r.dispatch.base = proxy.URL, proxy.URL
	r.bootHandoffWork()
	dispatchProcess := r.dispatch.command.Process.Pid

	tester := r.claimant(claim.RoleTester, issue, "ses_daemon_restart_tester")
	roleTest := dispatch.WorkflowTask{ID: "test", Role: "tester", Agent: "tester", Type: "testing",
		Merges: new(false), Needs: []string{}, Repository: liveRepo, PullRequest: r.testPull.number}
	roleReview := dispatch.WorkflowTask{ID: "review", Role: "reviewer", Agent: "reviewer", Type: "review",
		Merges: new(false), Needs: []string{"test"}, Attests: []string{"test"}}
	original := r.importHandoffWorker(tester, roleTest, roleReview)
	reviewSlot := typedPlanSlot(t, readTypedPlan(t, r.taskClient, issue), "review")
	path := "/api/v2/issues/" + url.PathEscape(issue) + "/tasks/" + url.PathEscape(reviewSlot.Key) + "/take"
	takePath.Store(&path)
	r.note("holding the imported reviewer task %s at POST %s", reviewSlot.Key, path)
	head := r.testPull.head
	r.testerCheck(tester, head, "pass")
	testwait.Eventually(t, "the tester's recorded check to pass at the pull head", func() bool {
		return handoffCheckPasses(readTypedPlan(t, r.taskClient, issue), head)
	})
	r.awaitImportedHandoffPrompt(tester, original)
	facts := report.Facts{Summary: "Keep this original test handoff across the daemon restart.",
		Verdict: "pass", Commit: head, Body: string(headBody(issue, "test", head))}
	r.stageImportedReport(tester, facts)
	tester.endTurn()
	receipt := r.awaitImportedReport(original, facts, "test", 1)
	db, err := pgx.Connect(ctx, r.dispatch.database)
	if err != nil {
		t.Fatal(err)
	}
	defer db.Close(ctx)
	var originalReply []byte
	if err := db.QueryRow(ctx, `select original_reply from workflow_run_report_acceptances where receipt_id = $1::uuid`,
		receipt.ID).Scan(&originalReply); err != nil {
		t.Fatalf("read the committed response to %s: %v", receipt.ID, err)
	}
	var accepted report.Receipt
	if err := json.Unmarshal(originalReply, &accepted); err != nil || accepted.Status != report.Accepted || !sameHandoffReceipt(accepted, receipt) {
		t.Fatalf("accepted pre-stop reply %s, want exact accepted receipt %+v: %v", originalReply, receipt, err)
	}
	keepRestartHandoff(t, "accepted-reply.json", originalReply)
	testwait.WithinPolling(t, 30*time.Second, 100*time.Millisecond,
		"the old daemon to want the review while its signed Take is held", func() bool { return withheld.Load() > 0 })
	before := readTypedPlan(t, r.taskClient, issue)
	if next := typedPlanSlot(t, before, "review"); !next.Ready || next.Attempt != "" || handoffReviewerStarts(r, issue) != 0 {
		t.Fatalf("before stop the sole next task must still be ready and unstarted: %+v", next)
	}

	stream, err := r.js.Stream(ctx, "ENVOY_NOTIFICATIONS")
	if err != nil {
		t.Fatal(err)
	}
	subject := "notifications.dispatch.issue." + r.cfg.Project + "." + issue + ".workflow.report.accepted"
	var eventID int64
	if err := db.QueryRow(ctx, `select id from events where issue_key = $1 and type = 'workflow.report.accepted' and payload->>'receipt' = $2`,
		issue, receipt.ID).Scan(&eventID); err != nil || eventID <= 0 {
		t.Fatalf("read the event committed with receipt %s: event %d, %v", receipt.ID, eventID, err)
	}
	var event *jetstream.RawStreamMsg
	testwait.WithinPolling(t, 30*time.Second, 100*time.Millisecond, "the real accepted-report publication in JetStream", func() bool {
		msg, err := stream.GetLastMsgForSubject(ctx, subject)
		if err != nil {
			return false
		}
		var envelope struct {
			Payload string `json:"payload"`
		}
		var published struct {
			ID      int64                    `json:"id"`
			Issue   string                   `json:"issue_key"`
			Type    string                   `json:"type"`
			Payload struct{ Receipt string } `json:"payload"`
		}
		if json.Unmarshal(msg.Data, &envelope) != nil || json.Unmarshal([]byte(envelope.Payload), &published) != nil ||
			published.ID != eventID || published.Issue != issue || published.Type != "workflow.report.accepted" || published.Payload.Receipt != receipt.ID {
			t.Fatalf("stored envelope on %s does not name committed event %d and receipt %s: %s", subject, eventID, receipt.ID, msg.Data)
		}
		event = msg
		return true
	})
	r.note("the signed Take was held on %s, before any reviewer started", path)
	old := r.d
	old.stop()
	if response, err := http.Get(old.base + "/healthz"); err == nil {
		response.Body.Close()
		t.Fatalf("the old daemon still answered healthz: %s", response.Status)
	}
	if r.dispatch.command.Process.Pid != dispatchProcess || handoffReviewerStarts(r, issue) != 0 {
		t.Fatal("the cut restarted Dispatch or started review before the daemon went down")
	}
	acks := eventlinetest.Install(t, eventline.Daemon, r.cfg.Project+"-replacement", time.Hour)
	duplicate, err := r.js.Publish(ctx, event.Subject, event.Data)
	if err != nil || duplicate.Duplicate || duplicate.Sequence <= event.Sequence {
		t.Fatalf("republish stored event %d while the daemon is down: %+v, %v", eventID, duplicate, err)
	}
	keepRestartHandoff(t, "accepted-event.json", event.Data)
	r.note("daemon stopped after report %s handoff %s committed; Dispatch pid %d stayed; original event %d stream sequence %d, exact body republished at %d",
		receipt.ID, receipt.HandoffID, dispatchProcess, eventID, event.Sequence, duplicate.Sequence)
	holdTake.Store(false)
	rebindHeldPorts(t, &r.cfg)
	r.boot()

	reviewer, successor, prompt := r.awaitNativeHandoff(issue, "review", claim.RoleReviewer, "reviewer", "")
	args := r.assertNativeHandoffInput(successor, prompt, accepted, "test")
	meta, body := r.readCLI(r.handoffReader(reviewer.session, reviewer.session), args...)
	if !cliHandoffMeta(meta, issue, "test", accepted.HandoffID, accepted.HandoffVersion, original.Session) || !bytes.Equal(body, []byte(facts.Body)) {
		t.Fatalf("the successor read %q and %q, want the original handoff %s and body", meta, body, accepted.HandoffID)
	}
	keepRestartHandoff(t, "reviewer-prompt.txt", []byte(prompt))
	replay, err := r.taskClient.SubmitRunReport(ctx, issue, original.Attempt, report.Submission{
		Launch: original.Launch, BindingID: original.BindingID, Session: original.Session, Facts: facts,
	})
	if err != nil || !sameAcceptedHandoff(replay, accepted) {
		t.Fatalf("repeated report = %+v, %v, want the same committed answer %+v", replay, err, accepted)
	}
	name := "legion-go-" + r.cfg.Project + "-dispatch"
	consumer, err := r.js.Consumer(ctx, "ENVOY_NOTIFICATIONS", name)
	if err != nil {
		t.Fatal(err)
	}
	stored, err := stream.GetMsg(ctx, duplicate.Sequence)
	if err != nil || stored.Sequence != duplicate.Sequence || !bytes.Equal(stored.Data, event.Data) {
		t.Fatalf("read back the exact republished stream sequence %d: %+v, %v", duplicate.Sequence, stored, err)
	}
	checkRestartSubjectExcluded(t, r, stream, stored, acks)
	var ack map[string]any
	testwait.Eventually(t, "the replacement daemon to acknowledge this exact stream message", func() bool {
		info, err := consumer.Info(ctx)
		if err != nil || info.AckFloor.Stream < duplicate.Sequence {
			return false
		}
		ack = restartHandoffAck(acks.Entries(t), name, subject, stored)
		return ack != nil
	})
	evidence, err := json.Marshal(struct {
		Subject string         `json:"subject"`
		Event   int64          `json:"event_id"`
		Ack     map[string]any `json:"ack"`
	}{stored.Subject, eventID, ack})
	if err != nil {
		t.Fatal(err)
	}
	keepRestartHandoff(t, "accepted-event-ack.json", evidence)
	r.assertHandoffDetail(accepted, "test")
	r.note("the replacement acknowledged %s at stream sequence %d and replay returned receipt %s", stored.Subject, stored.Sequence, replay.ID)

	handoffs := r.dispatch.handoffs(issue)
	for _, bad := range []struct {
		name  string
		items []handoffRecord
	}{
		{"dropped", nil},
		{"duplicated", append(slices.Clone(handoffs), handoffs...)},
	} {
		if err := observeRestartHandoff(bad.items, accepted); err == nil {
			t.Fatalf("observer accepted the %s handoff view", bad.name)
		} else {
			r.note("%s handoff control failed the original observer: %v", bad.name, err)
		}
	}
	if err := observeRestartHandoff(handoffs, accepted); err != nil {
		t.Fatal(err)
	}
	testwait.Holds(liveSettle, 100*time.Millisecond, func() bool {
		checkRestartSuccessor(t, r, db, original, accepted, successor)
		select {
		case extra := <-reviewer.prompts:
			t.Fatalf("a second reviewer prompt followed the original: %+v", extra)
		default:
		}
		return false
	})
	r.note("one reviewer %s launch %d binding %s, original receipt %s and handoff %s version %d; one report, launch and prompt after restart and both replays",
		successor.Attempt, successor.Launch, successor.BindingID, accepted.ID, accepted.HandoffID, accepted.HandoffVersion)
}

func restartHandoffAck(entries []map[string]any, consumer, subject string, msg *jetstream.RawStreamMsg) map[string]any {
	if msg.Subject != subject {
		return nil
	}
	at := slices.IndexFunc(entries, func(row map[string]any) bool {
		return row["event"] == "envoy.durable_ack" && row["durable"] == consumer &&
			row["stream_seq"] == float64(msg.Sequence) && row["outcome"] == string(eventline.AckAck) &&
			row["subject_family"] == eventline.SubjectFamily(subject)
	})
	if at < 0 {
		return nil
	}
	return entries[at]
}

func checkRestartSubjectExcluded(t *testing.T, r *handoffRecordsLive, stream jetstream.Stream, target *jetstream.RawStreamMsg, acks *eventlinetest.Lines) {
	t.Helper()
	ctx := t.Context()
	const markerSubject = "notifications.team.handoff_restart_control"
	controls := []struct {
		name, filter string
		consumer     jetstream.Consumer
	}{
		{name: "handoff-restart-unfiltered"},
		{name: "handoff-restart-excluded-subject", filter: markerSubject},
	}
	for i := range controls {
		control := &controls[i]
		consumer, err := stream.CreateConsumer(ctx, jetstream.ConsumerConfig{
			Durable: control.name, FilterSubject: control.filter, AckPolicy: jetstream.AckExplicitPolicy,
			DeliverPolicy: jetstream.DeliverByStartSequencePolicy, OptStartSeq: target.Sequence,
		})
		if err != nil {
			t.Fatalf("create %s: %v", control.name, err)
		}
		control.consumer = consumer
	}
	published, err := r.js.Publish(ctx, markerSubject, []byte("acknowledgement floor control"))
	if err != nil {
		t.Fatalf("publish the control marker on %s: %v", markerSubject, err)
	}
	marker, err := stream.GetMsg(ctx, published.Sequence)
	if err != nil || marker.Subject != markerSubject || marker.Sequence <= target.Sequence {
		t.Fatalf("read the control marker after the report at %d: %+v, %v", target.Sequence, marker, err)
	}
	for _, control := range controls {
		want := target
		if control.filter != "" {
			want = marker
		}
		msg, err := control.consumer.Next(jetstream.FetchMaxWait(5 * time.Second))
		if err != nil {
			t.Fatalf("%s did not receive %s at %d: %v", control.name, want.Subject, want.Sequence, err)
		}
		meta, err := msg.Metadata()
		if err != nil {
			t.Fatalf("read %s delivery metadata: %v", control.name, err)
		}
		if err := msg.DoubleAck(ctx); err != nil {
			t.Fatalf("acknowledge %s at %d: %v", control.name, meta.Sequence.Stream, err)
		}
		eventline.NewDurableAck(control.name, msg.Subject(), meta, eventline.AckAck).Write()
		entries := acks.Entries(t)
		sawReport := restartHandoffAck(entries, control.name, target.Subject, target) != nil
		if sawReport != (want == target) {
			t.Errorf("%s acknowledged %s at %d, report observer matched=%t, want %t for report %s at %d",
				control.name, msg.Subject(), meta.Sequence.Stream, sawReport, want == target, target.Subject, target.Sequence)
		}
		info, err := control.consumer.Info(ctx)
		if err != nil || info.Config.DeliverPolicy != jetstream.DeliverByStartSequencePolicy ||
			info.Config.OptStartSeq != target.Sequence || info.Config.FilterSubject != control.filter ||
			info.AckFloor.Stream != want.Sequence || msg.Subject() != want.Subject ||
			meta.Sequence.Stream != want.Sequence || !bytes.Equal(msg.Data(), want.Data) ||
			restartHandoffAck(entries, control.name, want.Subject, want) == nil {
			t.Errorf("%s received %s at %d and has consumer info %+v, want the exact %s at %d: %v",
				control.name, msg.Subject(), meta.Sequence.Stream, info, want.Subject, want.Sequence, err)
		}
		r.note("%s acknowledged %s at stream sequence %d, report observer matched=%t", control.name, msg.Subject(), meta.Sequence.Stream, sawReport)
	}
}

func observeRestartHandoff(items []handoffRecord, receipt report.Receipt) error {
	if len(items) != 1 {
		return fmt.Errorf("found %d handoff rows for %s, want one original %s", len(items), receipt.Issue, receipt.HandoffID)
	}
	if !matchesHandoffRecord(items[0], receipt, "test") {
		return fmt.Errorf("listed handoff %s does not match the original %s version %d session %s",
			items[0].ID, receipt.HandoffID, receipt.HandoffVersion, receipt.Session)
	}
	return nil
}

func handoffReviewerStarts(r *handoffRecordsLive, issue string) int {
	count := 0
	for _, call := range r.rt.Calls() {
		if (call.Method == "Spawn" || call.Method == "Resume") && call.Spec.Issue == issue && call.Spec.Role == claim.RoleReviewer {
			count++
		}
	}
	return count
}

func checkRestartSuccessor(t *testing.T, r *handoffRecordsLive, db *pgx.Conn, original store.SavedTaskLaunch, receipt report.Receipt, successor store.SavedTaskLaunch) {
	t.Helper()
	ctx := t.Context()
	view := readTypedPlan(t, r.taskClient, original.Issue)
	var reviews int
	for _, attempt := range view.Attempts {
		if attempt.TaskKey == successor.Task {
			reviews++
		}
	}
	a, found := taskAttemptOf(view, successor.Attempt)
	local, err := r.st.TaskLaunches(ctx, original.Issue, successor.Task)
	if !found || reviews != 1 || len(a.Launches) != 1 || a.Launches[0].Number != successor.Launch ||
		len(local) != 1 || local[0].TaskLaunch != successor.TaskLaunch || local[0].BindingID != successor.BindingID ||
		err != nil || handoffReviewerStarts(r, original.Issue) != 1 {
		t.Fatalf("review attempts=%d Dispatch=%+v local=%+v err=%v starts=%d, want only %+v",
			reviews, a.Launches, local, err, handoffReviewerStarts(r, original.Issue), successor)
	}
	source, found := taskAttemptOf(view, original.Attempt)
	if !found || len(source.Launches) != 1 || source.Launches[0].Number != original.Launch ||
		source.Launches[0].Session != original.Session || source.Report == nil || !sameHandoffReceipt(*source.Report, receipt) {
		t.Fatalf("the source attempt changed after restart: %+v, want the original launch %+v and report %s", source, original, receipt.ID)
	}
	var ids []string
	var events int
	err = db.QueryRow(ctx, `select
		(select coalesce(array_agg(id::text),'{}') from workflow_run_reports where issue_key = $1),
		(select count(*) from events where issue_key = $1 and type = 'workflow.report.accepted')`,
		original.Issue).Scan(&ids, &events)
	if err != nil || !slices.Equal(ids, []string{receipt.ID}) || events != 1 {
		t.Fatalf("reports %v and %d accepted events, %v, want only report %s and one event", ids, events, err, receipt.ID)
	}
	if err := observeRestartHandoff(r.dispatch.handoffs(original.Issue), receipt); err != nil {
		t.Fatal(err)
	}
}

func keepRestartHandoff(t *testing.T, name string, body []byte) {
	t.Helper()
	if log := os.Getenv(liveDaemonLogEnv); log != "" {
		if err := os.WriteFile(filepath.Join(filepath.Dir(log), name), body, 0o600); err != nil {
			t.Fatal(err)
		}
	}
}
