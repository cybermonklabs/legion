//go:build e2e

package daemon

import (
	"encoding/json"
	"errors"
	"os/exec"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/nats-io/nats.go"
	"github.com/sjawhar/legion/daemon/internal/natsauth"
)

func init() { registerEngineContractCase("tap-control", testEngineTapControl) }

func testEngineTapControl(t *testing.T) {
	r := startEngineContract(t)
	r.startDispatch()
	tap := r.startTap(true)
	if !slices.Contains(r.nats.connections(), rigConnz{Name: "engine-tap", User: r.nats.engineMonitorPublic}) {
		t.Fatal("NATS did not see the engine tap authenticate as the monitor")
	}
	pub, err := natsauth.Connect([]string{r.nats.url}, r.nats.adminSeed, "engine tap control", nats.NoReconnect())
	if err != nil {
		t.Fatal(err)
	}
	defer pub.Close()

	const engine = "notifications.dispatch.engine.DEMO.DEMO-1.work.report_recorded"
	const leakedIssue = "notifications.dispatch.engine.X.X-1.work.report_recorded"
	const issue = "notifications.dispatch.issue.DEMO.DEMO-1.work.report_recorded"
	// The control's X subject is synthetic; the schema requires a longer project key in the body.
	body := `{"event_id":"dispatch-1","event_seq":1,"type":"work.report_recorded","issue_key":"DEMO-1","project":"DEMO","revision":7,"run_epoch":2,"mode":"a2","mode_epoch":3,"committed_at":"2026-01-01T00:00:00Z","payload":{"obligation_id":"00000000-0000-4000-8000-000000000001","request_id":"00000000-0000-4000-8000-000000000002","session_attempt":"00000000-0000-4000-8000-000000000003","outcome":"pass","work_round":2,"late":false}}`
	withEvidence := strings.TrimSuffix(body, "}}") + `,"evidence":{"link":"https://example.test/proof"}}}`
	publish := func(subject, raw string) {
		t.Helper()
		if err := pub.Publish(subject, []byte(raw)); err != nil {
			t.Fatal(err)
		}
		if err := pub.FlushTimeout(5 * time.Second); err != nil {
			t.Fatal(err)
		}
	}
	publish(engine, body)
	row := tap.await(engine, "dispatch-1")
	wantKeys := []string{"late", "obligation_id", "outcome", "request_id", "session_attempt", "work_round"}
	if row.EventSeq != 1 || row.Type != "work.report_recorded" || !slices.Equal(row.PayloadKeys, wantKeys) {
		t.Fatalf("valid report: got %+v, want event_seq=1 type=work.report_recorded payload_keys=%v", row, wantKeys)
	}
	publish(issue, withEvidence)
	if row := tap.await(issue, "dispatch-1"); !slices.Contains(row.PayloadKeys, "evidence") {
		t.Fatalf("issue subject did not retain its evidence: %+v", row)
	}
	publish(leakedIssue, withEvidence)
	requireTapRejection(t, tap, leakedIssue, "/payload/evidence")
	if n := tap.count(leakedIssue, "dispatch-1"); n != 1 {
		t.Fatalf("tap.jsonl has %d rejected reports, want 1", n)
	}

	wrappedTap := r.startTapAt(true, "tap-wrapper.jsonl")
	wrapped, err := json.Marshal(map[string]any{
		"event_id": "dispatch-1", "source": "dispatch", "topic": engine, "payload": body,
		"payload_summary": "synthetic answer text",
	})
	if err != nil {
		t.Fatal(err)
	}
	publish(engine, string(wrapped))
	requireTapRejection(t, wrappedTap, engine, "/payload_summary")
	if !slices.ContainsFunc(wrappedTap.readRows(), func(row engineTapRow) bool {
		return row.Subject == engine && row.EventID == "dispatch-1" && slices.Contains(row.EnvelopeKeys, "payload_summary")
	}) {
		t.Fatal("tap-wrapper.jsonl did not record the rejected wrapper's keys")
	}
	t.Log("tap-control: accepted valid reports and refused both the evidence field and the transport summary")
}

func requireTapRejection(t *testing.T, tap *engineTapProcess, subject, field string) {
	t.Helper()
	tap.waitForExit()
	var exit *exec.ExitError
	log := tap.log.String()
	if err := tap.err; !errors.As(err, &exit) || exit.ExitCode() != 1 || !strings.Contains(log, field) || !strings.Contains(log, subject) {
		t.Fatalf("invalid engine report: want exit 1 naming %s and %s, got %v: %s", subject, field, err, log)
	}
	t.Log(strings.TrimSpace(log))
}
