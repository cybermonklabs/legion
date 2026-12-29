package daemon

import (
	"fmt"
	"testing"
	"time"

	"github.com/sjawhar/legion/daemon/internal/record"
)

func TestTrialAnIssueEventWithAndWithoutTheScopedIntake(t *testing.T) {
	for _, scoped := range []bool{true, false} {
		for _, seeded := range []bool{false, true} {
			t.Run(fmt.Sprintf("scoped=%t seeded=%t", scoped, seeded), func(t *testing.T) {
				r, _ := newScopedBusRig(t, "*")
				r.cfg.ScopedNATSIntake = scoped
				key, status := r.key(1), "backlog"
				if seeded {
					status = "in_progress"
					r.gatedRoot(key, "spec-"+key, 1)
				}
				r.boot()
				if seeded {
					r.waitSeeded(record.OutboxKindGateSeed, key)
					r.board.holdDocument("spec-" + key)
				}
				event := r.issueUpdated(key, status, 2)
				r.store(event)
				seq := r.publish(event)
				r.handled(seq)
				processed := false
				for range 100 {
					if processed = r.processed(event.ID); processed {
						break
					}
					time.Sleep(100 * time.Millisecond)
				}
				consumer, err := r.js.Consumer(t.Context(), "ENVOY_NOTIFICATIONS", "legion-go-"+r.cfg.Project+"-dispatch")
				if err != nil {
					t.Fatal(err)
				}
				info := consumer.CachedInfo()
				state := "no issue seeded"
				if seeded {
					issue := r.recorded(key)
					state = fmt.Sprintf("recorded sequence %d, status %s", issue.LastDispatchSeq, issue.DispatchStatus)
				}
				t.Logf("TRIAL scopedIntakeLine=%d filters=%q%q event=dispatch-%d %s stream_seq=%d ack_floor=%d ack_pending=%d redelivered=%d processed_events=%t %s; reads of the event: %v",
					len(linesNaming(r.logs.String(), "legion daemon connects to NATS", `"scopedIntake":true`)), info.Config.FilterSubject, info.Config.FilterSubjects,
					event.ID, status, seq, info.AckFloor.Stream, info.NumAckPending, info.NumRedelivered, processed, state, r.board.idReadsOf(event.ID))
			})
		}
	}
}
