package main

import (
	"encoding/json"
	"os"
	"strings"
	"testing"

	"github.com/cybermonklabs/legion/packages/envoy/listenerwire/native"
)

const dispatchRoleSendsFile = "testdata/dispatch-role-sends.json"

func TestThePassTakesEachRequestOfDispatchsSender(t *testing.T) {
	t.Parallel()
	var sent map[string]string
	data, err := os.ReadFile(dispatchRoleSendsFile)
	if err == nil {
		err = json.Unmarshal(data, &sent)
	}
	if err != nil {
		t.Fatalf("read %s: %v", dispatchRoleSendsFile, err)
	}
	// Each row is the attempt that the listener reads from the request of its name, 0 for one that it refuses.
	rows := map[string]int{
		"a post":                      1,
		"an event":                    1,
		"an event's small copy":       1,
		"an event that is kept again": 2,
		"a post that is kept again":   3,
		"the control: an event whose origin is no number": 0,
	}
	if len(sent) != len(rows) {
		t.Errorf("%s holds %d requests, want the %d of the rows", dispatchRoleSendsFile, len(sent), len(rows))
	}
	for name, attempt := range rows {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			body, held := sent[name]
			if !held {
				t.Fatalf("%s holds no request %q", dispatchRoleSendsFile, name)
			}
			request, err := native.DecodeRoleSendRequest([]byte(body))
			if err != nil {
				t.Fatalf("the role service cannot read %q: %v", body, err)
			}
			pass := native.RolePassRequest{
				PublicationID: request.PublicationID, Envelope: request.Envelope, DeliveryMode: request.DeliveryMode, Caller: passDispatch(),
			}
			envelope, lane, err := readPassedEnvelope(pass)
			if err != nil {
				t.Fatalf("the listener cannot read the envelope that Dispatch sends: %v", err)
			}
			_, vouched, err := readPassedSend(pass, envelope, lane)
			if attempt == 0 {
				if err == nil || !strings.Contains(err.Error(), "nor an event of an issue") {
					t.Fatalf("the listener answered %v, want a refusal of an event whose origin is no number", err)
				}
				return
			}
			if err != nil {
				t.Fatalf("the listener refuses what Dispatch sends: %v", err)
			}
			if vouched == nil || vouched.attempt != attempt {
				t.Fatalf("the listener reads %+v, want attempt %d", vouched, attempt)
			}
		})
	}
}
