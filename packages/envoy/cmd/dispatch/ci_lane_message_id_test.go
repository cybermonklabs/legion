package main

import (
	"encoding/json"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/nats-io/nats.go"

	"github.com/cybermonklabs/legion/packages/envoy/internal/contracts"
	"github.com/cybermonklabs/legion/packages/envoy/testnatsstream"
)

func TestAKeyedLaneControlIsStoredOnceDespiteAMessageUnderItsPredictableID(t *testing.T) {
	t.Parallel()
	rig := &laneRig{backfillRig: newBackfillRig(t, time.Now().UTC())}
	rig.exec(`delete from ci_lane_controls`)
	rig.env["ENVOY_MESSAGE_ID_KEY_FILE"] = writeFile(t, "public-message-id-key", strings.Repeat("a", 64))
	const clearID = "lane-control:1:act-1"
	if _, err := rig.js.Publish(contracts.LegacyAgentSubject("ses_planted"), []byte(`{}`), nats.MsgId(clearID)); err != nil {
		t.Fatalf("store another program's message under %s: %v", clearID, err)
	}
	activate := []string{"activate", "--generation", "1", "--id", "act-1", "--evidence", rig.evidenceFile(laneEvidence())}

	for _, try := range []string{"the first try with no intake", "the same control again"} {
		code, out, errOut := rig.lane("", slices.Concat(activate, []string{"--wait", "1ms"})...)
		if code != 3 || !strings.Contains(errOut, "unknown") {
			t.Fatalf("%s exited %d, want 3 with the outcome unknown:\n%s%s", try, code, out, errOut)
		}
		rig.wantPublished("after "+try, 1)
	}
	stored, err := rig.js.GetLastMsg(testnatsstream.NotificationsStream, contracts.CILaneControlSubject())
	if err != nil {
		t.Fatalf("read the stored control: %v", err)
	}
	var item contracts.Envelope
	if err := json.Unmarshal(stored.Data, &item); err != nil {
		t.Fatalf("decode the stored control: %v", err)
	}
	if item.SourceEventID != clearID {
		t.Errorf("the stored control's source_event_id is %q, want %q", item.SourceEventID, clearID)
	}
	if id := stored.Header.Get(nats.MsgIdHdr); id == "" || strings.Contains(id, "act-1") {
		t.Errorf("the control is stored under %q, want an id that tells nothing of %q", id, clearID)
	}

	rig.startIntake()
	if code, out, errOut := rig.lane("", activate...); code != 0 {
		t.Fatalf("the control once the intake runs exited %d, want 0:\n%s%s", code, out, errOut)
	}
	rig.wantRows("once the intake runs", laneActivation(1, "act-1", laneEvidence()))
	rig.wantPublished("once the intake runs", 1)
}
