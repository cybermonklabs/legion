//go:build testhooks

package main

import (
	"encoding/json"
	"strings"
	"testing"

	"github.com/nats-io/nats.go"

	"github.com/cybermonklabs/legion/packages/envoy/internal/contracts"
	"github.com/cybermonklabs/legion/packages/envoy/internal/testwait"
)

// A competing control of the same generation, applied by the intake between the command's check
// and its publish, leaves the command's own control parked as poison: the read-back finds the
// parked copy and the command exits 3 with its reason and error text.
// Mutants: the command stubbed to succeed (exit 0; fails); the read-back that succeeds once the CI
// cursor passes the message (exit 0; fails); the read-back that accepts another digest at the
// generation (exit 0; fails).
func TestCILaneReadBackReportsTheIntakesParkedControl(t *testing.T) {
	rig := newLaneRig(t)
	evidence := rig.evidenceFile(laneEvidence())
	if code, out, errOut := rig.lane("", "activate", "--generation", "1", "--id", "act-1", "--evidence", evidence); code != 0 {
		t.Fatalf("activate generation 1 exited %d:\n%s%s", code, out, errOut)
	}
	competing := laneSuspension(2, "susp-other")
	rig.beforePublish = func() {
		envelope, err := contracts.GithubLaneControlEnvelope(competing)
		if err != nil {
			t.Fatal(err)
		}
		data, err := json.Marshal(envelope)
		if err != nil {
			t.Fatal(err)
		}
		if _, err := rig.js.Publish(contracts.CILaneControlSubject(), data, nats.MsgId(competing.MessageID())); err != nil {
			t.Fatalf("publish the competing control: %v", err)
		}
		testwait.Until(t, "the intake to apply the competing control", func() (int, bool) {
			rows := rig.controls()
			return len(rows), len(rows) == 2
		})
	}

	code, out, errOut := rig.lane("", "suspend", "--generation", "2", "--id", "susp-mine")
	if code != 3 {
		t.Errorf("suspend generation 2 after a competing control applied exited %d, want 3:\n%s%s", code, out, errOut)
	}
	for _, part := range []string{"poison", "generation 2 holds another request"} {
		if !strings.Contains(errOut, part) {
			t.Errorf("the refusal does not name the parked reason and error %q:\n%s", part, errOut)
		}
	}
	rig.wantRows("after the competing control", laneActivation(1, "act-1", laneEvidence()), competing)
	rig.wantPublished("after the competing control and the command's own", 3)
}
