//go:build multiprocess

package main

import (
	"testing"
	"time"

	"github.com/sjawhar/envoy/internal/testwait"
)

type resourceSuite struct {
	t        *testing.T
	e        *auditEvidence
	selected map[string]bool
	rigs     []*resourceRig
	// unfinished holds why the scenario has no judged outcome, whatever properties the run
	// selected. While it holds anything the driver records no scenario-complete receipt.
	unfinished []string
}

func (s *resourceSuite) incomplete(why string) { s.unfinished = append(s.unfinished, why) }

// finish stops every rig's readers and judges the live-client source premise of every relay that
// carried a source transaction, in every family this run started. Each head group selects both
// premise properties, so no family's source transactions go unjudged.
func (s *resourceSuite) finish() {
	for _, r := range s.rigs {
		for _, b := range r.brokers {
			if err := b.Stop(s.t); err != nil {
				resourceJudge(s.e, s.selected, "ordinary-releases-continue", "owned-reader-shutdown", false, "owned reader finishes shutdown", map[string]any{"stop_failed": true})
				s.incomplete("an owned reader did not finish shutdown: " + err.Error())
			}
		}
		if r.monitor == nil {
			continue
		}
		// The stops closed their readers' connections. Each such transaction gets its cleanup
		// bound, read by the 100-ms probes, before the monitor stops; none waits longer.
		_ = testwait.Holds(resourceCleanupBound, 100*time.Millisecond, func() bool {
			samples, probes, at := r.monitor.Samples(), r.monitor.Probes(), time.Now()
			for _, relay := range r.relays {
				if judgeResourcePremise(relay.Transactions(), relay.Connections(), samples, probes, at, false).Running > 0 {
					return false
				}
			}
			return true
		})
		r.monitor.Stop()
		samples, probes, at := r.monitor.Samples(), r.monitor.Probes(), time.Now()
		samplerErr := r.monitor.Err()
		for i, relay := range r.relays {
			// The last check that can observe these transactions: one still running is unproven.
			j := judgeResourcePremise(relay.Transactions(), relay.Connections(), samples, probes, at, true)
			if len(j.Checked) == 0 {
				continue
			}
			observed := map[string]any{"broker": i, "samples": len(samples), "sampler_error": samplerErr != nil, "premise": j}
			within, noXID := resourcePremiseVerdicts(len(j.Duration), len(j.Unobserved), len(j.XID), len(samples), samplerErr)
			resourceRecord(s.e, s.selected, "source-xact-within-premise", "all-resource-scenario-source-transactions", within, "the 100-ms backend sampler failed, or no probe showed how a transaction without a confirmed end ended", "every live source fill/discovery/sampler ends <=10s by COMMIT, ROLLBACK, or a closed connection whose backend is gone within the 5s cleanup bound; orphan exception uses the separately measured lifetime", observed)
			resourceRecord(s.e, s.selected, "source-xact-no-xid", "all-resource-scenario-source-transactions", noXID, "the 100-ms backend sampler failed or took no sample", "every source has its closed READ ONLY statement list and no 100ms backend_xid sample", observed)
		}
	}
}
