package daemon

import (
	"fmt"
	"net/http"
	"strings"
	"testing"
	"time"

	"github.com/nats-io/nats.go/jetstream"

	"github.com/sjawhar/envoy/dispatchwire/report"
	"github.com/sjawhar/legion/daemon/internal/claim"
)

func TestZZRestartEventDiagnosis(t *testing.T) {
	t.Parallel()
	gate := &staleStartGate{parked: make(chan string, 1), resume: make(chan struct{}, 1), answer: make(chan int, 2)}
	r, client := newObservedAttestationRig(t, gate.install, nil)
	takeRefusalPlanGrant(r, client)
	block := "dispatch://" + r.key + "/artifact/plan-md#b-"
	artifact := publishRefusalPlan(r, refusalPlanWriter(r), "", 1, fmt.Sprintf(`:::plan_task{#inspect role="reviewer" merges="false"}
Inspect the starting revision.
:::

:::plan_task{#follow role="tester" needs=%q merges="false"}
Run the dependent checks.
:::

:::plan_task{#later role="reviewer" needs=%q merges="false"}
Read the dependent checks.
:::
`, block+"inspect", block+"follow"))
	if status, body := r.registerPlan(artifact, 1); status != http.StatusOK {
		t.Fatalf("select the plan: HTTP %d %s", status, body)
	}
	approveTypedPlan(r)
	head := r.repo.Head(t, "main")
	js := workflowJetStream(t, r.cfg.NatsURLs[0])
	dump := func(label string) {
		ctx := t.Context()
		stream, err := js.Stream(ctx, "ENVOY_NOTIFICATIONS")
		if err != nil {
			t.Logf("DIAG %s: stream: %v", label, err)
			return
		}
		info, _ := stream.Info(ctx)
		var subjects []string
		for seq := max(info.State.FirstSeq, info.State.LastSeq-6); seq <= info.State.LastSeq; seq++ {
			if msg, err := stream.GetMsg(ctx, seq); err == nil {
				i := strings.LastIndex(msg.Subject, r.key+".")
				subjects = append(subjects, fmt.Sprintf("%d:%s@%s", seq, msg.Subject[i+len(r.key)+1:], msg.Time.UTC().Format("05.000")))
			}
		}
		c, err := stream.Consumer(ctx, "legion-go-"+r.cfg.Project+"-dispatch")
		if err != nil {
			t.Logf("DIAG %s: last %d %v; dispatch consumer: %v", label, info.State.LastSeq, subjects, err)
			return
		}
		ci, _ := c.Info(ctx)
		t.Logf("DIAG %s: last %d %v; dispatch consumer delivered %d ackfloor %d pending %d ackpending %d created %s", label, info.State.LastSeq, subjects,
			ci.Delivered.Stream, ci.AckFloor.Stream, ci.NumPending, ci.NumAckPending, ci.Created.UTC().Format("05.000"))
		_ = jetstream.DeliverAllPolicy
	}
	inspect := takeAttestationTask(r, client, "inspect", claim.RoleReviewer, "", 0)
	gate.armed.Store(true)
	pass := inspect.submit(t, client, report.Facts{Summary: "The prerequisite passes", Commit: head, Verdict: "pass", Body: `{}`})
	inspect.worker.endTurn()
	held := <-gate.parked
	t.Logf("DIAG parked %s at %s", held, time.Now().UTC().Format(time.RFC3339Nano))
	dump("window1")
	gate.resume <- struct{}{}
	t.Logf("DIAG window1 answer %d", <-gate.answer)
	r.d.stop()
	r.restartAttestation()
	dependent := takeAttestationTask(r, client, "follow", claim.RoleTester, "", 0)
	t.Logf("DIAG follow took %s (pass %s)", dependent.start.Run, pass.Run)
	dump("after-restart")
	gate.armed.Store(true)
	receipt := dependent.submit(t, client, report.Facts{Summary: "The dependent checks pass", Commit: head, Verdict: "pass", Body: `{}`})
	t.Logf("DIAG follow reported %s at %s", receipt.ID, time.Now().UTC().Format(time.RFC3339Nano))
	dependent.worker.endTurn()
	select {
	case next := <-gate.parked:
		t.Logf("DIAG later parked %s", next)
	case <-time.After(20 * time.Second):
		t.Logf("DIAG later never parked")
	}
	dump("after-report")
	view := readTypedPlan(t, client, r.key)
	for _, id := range []string{"follow", "later"} {
		slot := typedPlanSlot(t, view, id)
		t.Logf("DIAG slot %s state %s ready %t launchReady %t attempt %q readiness %d", id, slot.State, slot.Ready, slot.LaunchReady, slot.Attempt, slot.ReadinessRevision)
		if slot.Attempt != "" {
			a := attestationAttempt(t, view, slot.Attempt)
			t.Logf("DIAG attempt %s current %t passStands %t decision %q report %+v launches %d", id, a.Current, a.PassStands, a.Decision, a.Report, len(a.Launches))
		}
	}
	t.Logf("DIAG revision %d", view.Revision)
	var lines []string
	for _, line := range strings.Split(r.logs.String(), "\n") {
		if strings.Contains(line, `"level":"WARN"`) || strings.Contains(line, `"level":"ERROR"`) || strings.Contains(line, "later") {
			lines = append(lines, line)
		}
	}
	for _, line := range lines[max(0, len(lines)-12):] {
		t.Logf("DIAG log %.300s", line)
	}
	t.Fail()
}
