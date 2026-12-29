package daemon

import (
	"fmt"
	"testing"
	"time"

	"github.com/sjawhar/legion/daemon/internal/phase"
	"github.com/sjawhar/legion/daemon/internal/record"
)

func TestTrialASeededIssuesEvent(t *testing.T) {
	for _, variant := range []string{"plain root", "gated root", "gated root with its document held"} {
		for _, scoped := range []bool{true, false} {
			t.Run(fmt.Sprintf("%s scoped=%t", variant, scoped), func(t *testing.T) {
				r, _ := newScopedBusRig(t, "*")
				r.cfg.ScopedNATSIntake = scoped
				key := r.key(1)
				if variant == "plain root" {
					r.seedRoot(r.rootAt(key, phase.Admitted))
				} else {
					r.gatedRoot(key, "spec-"+key, 1)
				}
				r.boot()
				if variant != "plain root" {
					r.waitSeeded(record.OutboxKindGateSeed, key)
				}
				if variant == "gated root with its document held" {
					r.board.holdDocument("spec-" + key)
				}
				event := r.issueUpdated(key, "in_progress", 2)
				r.store(event)
				seq := r.publish(event)
				settled, processed := int64(-1), false
				for tick := range 300 {
					consumer, err := r.js.Consumer(t.Context(), "ENVOY_NOTIFICATIONS", "legion-go-"+r.cfg.Project+"-dispatch")
					if err != nil {
						t.Fatal(err)
					}
					processed = r.processed(event.ID)
					if consumer.CachedInfo().AckFloor.Stream >= seq {
						settled = int64(tick)
						break
					}
					time.Sleep(100 * time.Millisecond)
				}
				issue := r.recorded(key)
				t.Logf("TRIAL acknowledged after %d tenths of a second (-1: not in 30 s), processed_events=%t, recorded sequence %d status %s phase %s, reads of the event %v",
					settled, processed, issue.LastDispatchSeq, issue.DispatchStatus, issue.Phase, r.board.idReadsOf(event.ID))
				for _, line := range linesNaming(r.logs.String(), key) {
					if len(line) > 600 {
						line = line[:600]
					}
					t.Logf("LOG %s", line)
				}
				for _, line := range append(linesNaming(r.logs.String(), `"level":"WARN"`), linesNaming(r.logs.String(), `"level":"ERROR"`)...) {
					if len(line) > 400 {
						line = line[:400]
					}
					t.Logf("WARN %s", line)
				}
			})
		}
	}
}
