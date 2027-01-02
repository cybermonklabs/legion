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
		t.Logf("DIAG %s: stream first %d last %d msgs %d", label, info.State.FirstSeq, info.State.LastSeq, info.State.Msgs)
		for seq := info.State.FirstSeq; seq <= info.State.LastSeq; seq++ {
			msg, err := stream.GetMsg(ctx, seq)
			if err != nil {
				continue
			}
			if strings.Contains(msg.Subject, "dispatch.issue") {
				t.Logf("DIAG %s: seq %d %s at %s", label, seq, msg.Subject, msg.Time.UTC().Format(time.RFC3339Nano))
			}
		}
		for name := range stream.ConsumerNames(ctx).Name() {
			c, err := stream.Consumer(ctx, name)
			if err != nil {
				t.Logf("DIAG %s: consumer %s: %v", label, name, err)
				continue
			}
			ci := c.CachedInfo()
			if fresh, err := c.Info(ctx); err == nil {
				ci = fresh
			}
			t.Logf("DIAG %s: consumer %s filters %v policy %v delivered %d ackfloor %d pending %d ackpending %d waiting %d created %s",
				label, name, ci.Config.FilterSubjects, ci.Config.DeliverPolicy, ci.Delivered.Stream, ci.AckFloor.Stream,
				ci.NumPending, ci.NumAckPending, ci.NumWaiting, ci.Created.UTC().Format(time.RFC3339Nano))
		}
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
	t.Logf("DIAG revision %d later %+v", view.Revision, typedPlanSlot(t, view, "later"))
	var rows []string
	q, err := r.st.Pool().Query(t.Context(), `select source || ' ' || event_id || ' ' || processed_at::text from processed_events order by processed_at`)
	if err == nil {
		for q.Next() {
			var row string
			if q.Scan(&row) == nil {
				rows = append(rows, row)
			}
		}
		q.Close()
	}
	for _, row := range rows {
		t.Logf("DIAG processed %s", row)
	}
	t.Fail()
}
