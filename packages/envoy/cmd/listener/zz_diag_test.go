package main

import (
	"fmt"
	"net/http"
	"strings"
	"testing"
	"time"

	"github.com/sjawhar/envoy/internal/contracts"
	"github.com/sjawhar/envoy/internal/id"
	"github.com/sjawhar/envoy/internal/testwait"
)

func TestDiagNextHolder(t *testing.T) {
	for _, row := range []struct {
		name              string
		off, stand, twice bool
		pause             time.Duration
	}{
		{name: "as it was"},
		{name: "as it was, and three seconds", pause: 3 * time.Second},
		{name: "relay off until the next claim, and three seconds", off: true, pause: 3 * time.Second},
		{name: "relay off until the next claim, no pause", off: true},
		{name: "read by a process, and three seconds", stand: true, pause: 3 * time.Second},
	} {
		t.Run(row.name, func(t *testing.T) {
			rig := newPassRig(t)
			var out strings.Builder
			show := func(when string) {
				state := "no consumer"
				if info, err := rig.consumers.Info(testwait.Context(t), passHolder); err != nil {
					state = "consumer: " + err.Error()
				} else {
					state = fmt.Sprintf("delivered %d, ack floor %d, ack pending %d, pending %d, start %d", info.Delivered.Stream, info.AckFloor.Stream, info.NumAckPending, info.NumPending, info.Config.OptStartSeq)
				}
				floor, known, err := rig.harness.client.SessionReadFloor(testwait.Context(t), passHolder)
				records, recordErr := rig.harness.client.TakeoverRecords(testwait.Context(t), passRole)
				fmt.Fprintf(&out, "%s %s: %s; floor %d known %t (%v); %d records (%v)\n", time.Now().Format("05.000"), when, state, floor, known, err, len(records), recordErr)
				for _, record := range records {
					fmt.Fprintf(&out, "    record %+v\n", record)
				}
			}
			key := "shared-" + id.New()
			if row.stand {
				startSessionStandIn(t, rig.url, passHolder, answerDone)
			}
			rig.claimed(t, passHolder, passRole, "INFRA")
			show("claimed")
			if row.off {
				rig.relays.setOwned(false)
			}
			rig.send(t, passOf(t, passSession(passOther, "INFRA"), passEnvelope(passRole, "agent", passOther, key, "the first sender's words"))).
				require(t, "the first sender's send", http.StatusOK)
			handed := rig.stored(t, contracts.LegacyAgentSubject(passHolder))
			fmt.Fprintf(&out, "the first message is at %d\n", handed[len(handed)-1].Sequence)
			show("sent")
			if row.stand {
				awaitAcked(t, rig.consumers, passHolder, handed[len(handed)-1].Sequence)
			}
			rig.released(t, passHolder, passRole)
			show("released")
			rig.claimed(t, "ses_pass_next", passRole, "INFRA")
			if row.off {
				rig.relays.setOwned(true)
			}
			show("next claimed")
			time.Sleep(row.pause)
			show("after the pause")
			for _, item := range rig.copies(t, contracts.LegacyAgentSubject("ses_pass_next")) {
				fmt.Fprintf(&out, "next holds %q under %s\n", item.PayloadSummary, item.DedupeKey)
			}
			for _, item := range rig.keptCopies(t, passRole) {
				fmt.Fprintf(&out, "kept lane holds %q under %s\n", item.PayloadSummary, item.DedupeKey)
			}
			for _, line := range strings.Split(rig.harness.logs.String(), "\n") {
				if strings.Contains(line, "takeover") || strings.Contains(line, "handover") || strings.Contains(line, "hand over") || strings.Contains(line, "relay") || strings.Contains(line, "kept") {
					fmt.Fprintf(&out, "log %.420s\n", line)
				}
			}
			t.Errorf("DIAG %s\n%s", row.name, out.String())
		})
	}
}
