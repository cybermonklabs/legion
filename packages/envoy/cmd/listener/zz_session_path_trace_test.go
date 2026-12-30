//go:build testhooks

package main

import (
	"fmt"
	"strings"
	"testing"

	"github.com/sjawhar/envoy/internal/contracts"
)

// TestZZSessionPathTrace is a scratch trace for INFRA-9487 (not for delivery). It sweeps row 11's
// session and daemon publishes with a live holder, sized with the path's bytes, across the bound.
func TestZZSessionPathTrace(t *testing.T) {
	tr := newDeliveryTranscript("zz-session-path")
	const role = "corpus-route"
	topic := contracts.RoleTopicPrefix + role
	at := 0
	for _, kind := range []string{"session", "daemon"} {
		for off := -40; off <= 2; off++ {
			at++
			t.Run(fmt.Sprintf("%s%+d", kind, off), func(t *testing.T) {
				in := tr.input(at, fmt.Sprintf("%s with a live holder at path max%+d", kind, off))
				calibration, dispatch := transcriptPublishFields(in, kind, topic, "the calibration")
				route := newTranscriptRoute(t, in, "/v1/messages/publish", dispatch)
				route.holdDrain(t, role)
				claimRole(t, route.rig.deps, transcriptHolder, role)
				stored := route.calibrate(t, calibration, dispatch)
				overhead := transcriptAdmissionFrameOverhead(t, in, calibration, topic)
				admission := transcriptAdmissionOverhead(t, calibration, topic)
				fields, _ := transcriptPublishFields(in, kind, topic, "the input")
				fields["message"] = transcriptText(transcriptSize{path: true, off: off}, overhead)
				answer := route.send(t, fields, dispatch)
				t.Logf("TRACE %s off=%+d calibrated=%v limit=%d frame_overhead=%d admission_overhead=%d body=%d status=%d raw=%s",
					kind, off, stored, route.rig.harness.client.PayloadLimit(), overhead, admission, len(fields["message"].(string)), answer.status, strings.TrimSpace(answer.raw))
				if off == 0 {
					last := route.last(t, contracts.LegacyAgentSubject(transcriptHolder))
					t.Logf("TRACE %s calibration copy on the holder: msgid=%q data=%d stored=%d", kind, last.MsgID, len(last.Data), transcriptStoredBytes(last))
				}
			})
		}
	}
}
