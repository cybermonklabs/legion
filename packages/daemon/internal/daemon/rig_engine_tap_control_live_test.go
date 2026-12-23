//go:build e2e

package daemon

import (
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

	const engine = "notifications.dispatch.engine.X.X-1.work.report_recorded"
	const issue = "notifications.dispatch.issue.X.X-1.work.report_recorded"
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
	publish(engine, withEvidence)
	tap.waitForExit()
	var exit *exec.ExitError
	if err := tap.err; !errors.As(err, &exit) || exit.ExitCode() != 1 || !strings.Contains(tap.log.String(), "evidence") || !strings.Contains(tap.log.String(), engine) {
		t.Fatalf("invalid engine report: want exit 1 naming %s and evidence, got %v: %s", engine, err, tap.log.String())
	}
	if n := tap.count(engine, "dispatch-1"); n != 2 {
		t.Fatalf("tap.jsonl has %d engine reports, want the valid and the rejected envelope", n)
	}
	t.Log(strings.TrimSpace(tap.log.String()))
	t.Logf("tap-control: accepted the valid engine report and recorded the issue report; refused the extra field evidence on %s (exit 1)", engine)
}
